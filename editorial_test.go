// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"github.com/pelletier/go-toml/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDurableEditorialWorkflow(t *testing.T) {
	writerCalls := map[string]int{}
	reviewCalls := map[string]int{}
	var mu sync.Mutex
	count := func(m map[string]int, kind string) int {
		mu.Lock()
		defer mu.Unlock()
		return m[kind]
	}
	snapshot := func(m map[string]int) map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Error("bad model input")
			return
		}
		if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
			return
		}
		switch in.Model {
		case "evidence":
			modelResponse(w, `{"coverage":[{"cue":1,"status":"evidence"}],"facts":[{"fact":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}]}`)
		case "writer", "stronger-writer":
			var d DocumentInput
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
			kind := d.Kind
			if d.Style != "" && kind == "variant" {
				kind = d.Style
			}
			mu.Lock()
			writerCalls[kind]++
			writerCall := writerCalls[kind]
			mu.Unlock()
			if (in.Model == "stronger-writer") != (kind == "full" && writerCall == 2) {
				t.Error("wrong writer escalation", kind, in.Model)
			}
			if kind == "teaser" || kind == "cumulative" {
				if len(d.Evidence) != 0 || len(d.SourceCues) != 0 || len(d.Context) != 0 || d.Backbone != "The party left." {
					t.Error("derived writer received private or unaccepted context", kind, d)
				}
				if kind == "cumulative" && d.Prior != "Played history" || kind == "teaser" && d.Prior != "" {
					t.Error("wrong prior context", kind, d.Prior)
				}
			}
			if d.Style == "limerick" && len(d.Stanzas) > 0 {
				lines := append([]string(nil), d.Stanzas[0].Lines...)
				lines[0] = "Left"
				modelResponse(w, stanzaPatch(1, strings.Join(lines, "\n")))
				return
			}
			if d.Previous != "" && kind != "teaser" {
				modelResponse(w, `{"edits":[{"before":"prepared to leave","after":"left"}]}`)
				return
			}
			switch kind {
			case "full":
				modelResponse(w, "The party prepared to leave.")
			case "limerick":
				modelResponse(w, "One\nTwo\nThree\nFour\nFive")
			case "teaser":
				modelResponse(w, "A new road\n\nThe party has left.")
			default:
				modelResponse(w, "The party left.")
			}
		case "reviewer":
			var d struct {
				Input DocumentInput `json:"input"`
			}
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
			kind := d.Input.Kind
			mu.Lock()
			reviewCalls[kind]++
			reviewCall := reviewCalls[kind]
			mu.Unlock()
			if kind == "full" && reviewCall == 1 {
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"Check ending","verified":true,"citations":[{"cue":1}]}]}`)
			} else if kind == "full" {
				modelResponse(w, `{"verdict":"minor","findings":[{"severity":"minor","code":"grammar","description":"Harmless grammar issue","verified":true,"citations":[]}]}`)
			} else {
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			}
		}
	})
	stronger := m.Writer
	stronger.Model, stronger.ReasoningEffort = "stronger-writer", "high"
	m.Documents = map[string]DocumentModels{"full": {AcceptancePolicy: "accept_minor", WriterEscalation: []WriterEscalation{{FromRewrite: 1, Route: stronger}}}}
	dir := t.TempDir()
	modelPath := filepath.Join(dir, "models.toml")
	vault := filepath.Join(dir, "vault")
	_ = os.Mkdir(vault, 0700)
	b, e := toml.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(modelPath, b, 0600); e != nil {
		t.Fatal(e)
	}
	a, e := openApp(testAuthConfig(t, dir, Config{State: filepath.Join(dir, "state"), Vault: vault, Models: modelPath, TestMode: true, ModelEndpoints: m.AllowedEndpoints, ModelCredentials: map[string]string{"CHRONICLER_TEST_KEY": m.Writer.Endpoint}}))
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	_, rev, e := a.currentModels()
	if e != nil {
		t.Fatal(e)
	}
	r := Run{ID: randomID(), Campaign: "Synthetic", CampaignID: "private", Slot: "one", Private: true, Mapping: map[string]string{"Speaker": "1"}, ModelRevision: rev, Status: "ready"}
	setData(&r, RunData{Format: ".srt", Dramatic: true, Context: "Private GM plans", Aggregate: "Played history"})
	if e = os.WriteFile(a.archivePath(r), []byte("1\n00:00:00,000 --> 00:00:01,000\nSpeaker: We leave.\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = a.save(&r, "test", "checkpoint"); e != nil {
		t.Fatal(e)
	}
	if e = a.generate(&r); e != nil {
		t.Fatal(e)
	}
	if !allAccepted(r) || len(r.Documents) != 6 {
		t.Fatalf("not accepted: %+v", r.Documents)
	}
	full := findDoc(&r, "full")
	if full.Used != 1 || full.Revision != 2 || count(writerCalls, "full") != 2 || full.State != "accepted with warnings" || len(full.Findings) != 1 {
		t.Fatalf("rewrite accounting: %+v, %v", full, snapshot(writerCalls))
	}
	if e = a.generate(&r); e != nil {
		t.Fatal(e)
	}
	if count(writerCalls, "full") != 2 || count(writerCalls, "snarky") != 1 {
		t.Fatal("accepted artifacts rewritten")
	}
	stored, e := a.load(r.ID)
	if e != nil || !allAccepted(stored) || !strings.Contains(string(stored.Internal), "coverage") {
		t.Fatal("checkpoint not durable", e)
	}
	if full := findDoc(&stored, "full"); full.State != "accepted with warnings" || len(full.Findings) != 1 || len(full.Review) == 0 {
		t.Fatal("warnings not durable", full)
	}
}

func TestAutoAcceptanceAtCap(t *testing.T) {
	for _, tc := range []struct {
		code                      FindingCode
		severity                  string
		verified, minor, eligible bool
	}{
		{"spelling", "minor", true, true, true},
		{"style", "minor", true, false, true},
		{"grammar", "minor", false, false, false},
		{"spelling", "major", true, false, false},
		{"fact", "minor", true, false, false},
		{"boundary", "minor", true, false, false},
		{"spoiler", "minor", true, false, false},
		{"mechanical", "minor", true, false, false},
		{"unknown", "minor", true, false, false},
	} {
		v := Review{Verdict: tc.severity, Findings: []ReviewFinding{{Code: tc.code, Severity: tc.severity, Description: "Test finding", Verified: tc.verified, Citations: []Citation{}}}}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		d := Document{Kind: "full", State: "held", Text: "Candidate", Used: 2, Max: 3, Review: b, Findings: []string{"Test finding"}}
		if autoAccept(d, "accept_minor") || autoAccept(d, "accept_eligible") {
			t.Fatal("accepted before cap", tc)
		}
		d.Used++
		if autoAccept(d, "hold") || autoAccept(d, "accept_minor") != tc.minor || autoAccept(d, "accept_eligible") != tc.eligible {
			t.Error("wrong cap decision", tc)
		}
		// An advisory style preference must not change any legacy cap decision.
		v.Findings = append(v.Findings, ReviewFinding{Severity: "suggestion", Code: "style", Description: "Optional wording", Verified: true, Citations: []Citation{}})
		d.Review, err = json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		d.Findings = append(d.Findings, "suggestion / style: Optional wording")
		if autoAccept(d, "hold") || autoAccept(d, "accept_minor") != tc.minor || autoAccept(d, "accept_eligible") != tc.eligible {
			t.Error("suggestion changed legacy cap decision", tc)
		}
		d.Kind = "limerick"
		if autoAccept(d, "accept_eligible") {
			t.Error("accepted invalid limerick", tc)
		}
		d.Kind = "teaser"
		if autoAccept(d, "accept_eligible") {
			t.Error("accepted invalid teaser", tc)
		}
	}
	if !fiveLines("A\nB\nC\nD\nE\n \nF\nG\nH\nI\nJ") || fiveLines("A\nB\n \nC\nD\nE") {
		t.Fatal("incorrect stanza count")
	}
}
