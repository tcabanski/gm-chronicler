// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func fixtureOutlineResponse(t *testing.T, body string) string {
	t.Helper()
	var in outlineWireInput
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Errorf("invalid outline input: %v", err)
		return `{}`
	}
	beats := []outlineWireBeat{}
	seen := map[string]bool{}
	for _, fact := range in.VerifiedFacts {
		if seen[fact.Fact] || len(fact.Citations) == 0 {
			continue
		}
		seen[fact.Fact] = true
		beats = append(beats, outlineWireBeat{Beat: fact.Fact, Citations: []outlineWireCitation{{ID: fact.Citations[0].ID}}})
	}
	outline := outlineWireOutline{
		Version:       outlineVersion,
		Beats:         beats,
		Uncertainty:   []string{},
		StoppingPoint: "Verified play stops at the final cited point.",
	}
	b, _ := json.Marshal(outline)
	return string(b)
}

func outlineTestRun(t *testing.T, handler http.HandlerFunc) (*App, Run, *Models, []SourceCue, []Evidence) {
	t.Helper()
	a, r := evidenceTestRun(t, handler, 1)
	setup, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	source := []byte("1\n00:00:00,000 --> 00:00:01,000\nSpeaker: We leave. We’re taking the blue lantern. PRIVATE_RAW_CUE\n\n")
	if err := os.WriteFile(a.archivePath(r), source, 0600); err != nil {
		t.Fatal(err)
	}
	setup.SourceHash = hash(source)
	setData(&r, setup)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier := m.Reviewer
	verifier.Model = "verifier"
	m.Verifier = &verifier
	encoded, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r.ModelRevision = hash(encoded)
	if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encoded, stamp()); err != nil {
		t.Fatal(err)
	}
	cues, err := a.cues(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	data.Analysis = &wholeAnalysis{
		Complete: true, ResearchReady: true, CueHash: analysisCueHash(cues),
		VerifiedRanges: []analysisBatch{{Range: analysisCueRange{1, 1}, Verified: &analysisResult{}, Correction: &analysisVerification{}}},
	}
	evidence := []Evidence{{Coverage: []CueCoverage{{1, "evidence"}}, Facts: []EvidenceFact{{"The party left.", []Citation{{1, "We leave."}}}}}}
	data.Evidence, _ = json.Marshal(evidence)
	data.Context = "Player-visible boundary: stay with the party."
	setData(&r, data)
	r.Status = "ready"
	if err := a.save(&r, "test", "outline fixture ready"); err != nil {
		t.Fatal(err)
	}
	return a, r, m, cues, evidence
}

func TestOutlineReviewFixAndReuse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		review     func(int) string
		policy     string
		wantStatus string
		wantDraft  bool
		wantErr    bool
	}{
		{
			name: "rewrite accepts outline on separate counter",
			review: func(n int) string {
				if n == 1 {
					return `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"PRIVATE_OUTLINE_FINDING","verified":true,"citations":[{"cue":1}]}]}`
				}
				return `{"verdict":"clean","findings":[]}`
			},
			policy:     "hold",
			wantStatus: "accepted",
			wantDraft:  true,
		},
		{
			name: "invalid verdict holds without drafting",
			review: func(int) string {
				return `{"verdict":"minor","findings":[]}`
			},
			policy:     "accept_with_warnings",
			wantStatus: "held",
		},
		{
			name: "protected finding respected at cap",
			review: func(int) string {
				return `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"PRIVATE_OUTLINE_FINDING","verified":true,"citations":[]}]}`
			},
			policy:     "accept_with_warnings",
			wantStatus: "held",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := map[string]int{}
			var a *App
			var r Run
			var draftIDs []string
			a, r, _, _, _ = outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var request struct {
					Model    string
					Messages []struct{ Content string }
				}
				if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
					t.Error("invalid model request")
					return
				}
				prompt, body := request.Messages[0].Content, request.Messages[1].Content
				switch {
				case request.Model == "evidence" && strings.HasPrefix(prompt, outlineVersion+"\n"):
					var in outlineWireInput
					if json.Unmarshal([]byte(body), &in) != nil || len(in.VerifiedFacts) != 1 || len(in.Context) == 0 || len(in.VerifiedFacts[0].Citations) != 1 || in.VerifiedFacts[0].Citations[0].ID == "" || in.VerifiedFacts[0].Citations[0] != (outlineCatalogCitation{"c1", 1, "We leave."}) {
						t.Error("outline analyst did not receive annotated verified facts and controls", body)
					}
					ids := []string{in.VerifiedFacts[0].Citations[0].ID}
					if in.Previous == "" {
						calls["draft"]++
						draftIDs = ids
						modelResponse(w, fixtureOutlineResponse(t, body))
					} else {
						calls["rewrite"]++
						var previous outlineWireOutline
						if json.Unmarshal([]byte(in.Previous), &previous) != nil || previous.Version != outlineVersion || len(previous.Beats) != 1 || len(previous.Beats[0].Citations) != 1 || previous.Beats[0].Citations[0].ID != draftIDs[0] {
							t.Error("outline rewrite did not reuse catalog ids for previous outline", in.Previous)
						}
						if len(ids) != len(draftIDs) || ids[0] != draftIDs[0] {
							t.Error("outline rewrite changed catalog ids")
						}
						if in.Feedback == nil || len(in.Feedback.Findings) != 1 {
							t.Error("outline rewrite missing sanitized feedback")
						} else if f := in.Feedback.Findings[0]; len(f.Citations) != 0 || f.Severity != "major" || f.Code == "" || f.Description == "" {
							t.Error("outline rewrite lost or exposed feedback finding", f)
						}
						if strings.Contains(body, "PRIVATE_RAW_CUE") {
							t.Error("private raw cue reached outline rewrite", body)
						}
						modelResponse(w, fixtureOutlineResponse(t, body))
					}
				case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
					calls["review"]++
					var in struct {
						Input     outlineInput   `json:"input"`
						Candidate string         `json:"candidate"`
						Dialogue  []dialogueTurn `json:"dialogue"`
					}
					if json.Unmarshal([]byte(body), &in) != nil || in.Candidate == "" || len(in.Input.VerifiedFacts) != 1 || len(in.Dialogue) != 1 {
						t.Error("outline reviewer missing candidate or sources")
					}
					if strings.Contains(in.Candidate, `"id"`) || !strings.Contains(in.Candidate, `"cue":1`) || !strings.Contains(in.Candidate, `"quote":"We leave."`) {
						t.Error("outline reviewer did not receive resolved canonical candidate", in.Candidate)
					}
					modelResponse(w, tc.review(calls["review"]))
				default:
					t.Error("unexpected model call", request.Model, prompt[:min(len(prompt), 80)])
				}
			})
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			if tc.policy != "" {
				cap := 1
				m.Documents = map[string]DocumentModels{"full": {AcceptancePolicy: tc.policy, MaxRewrites: &cap}}
				encoded, _ := toml.Marshal(m)
				r.ModelRevision = hash(encoded)
				if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encoded, stamp()); err != nil {
					t.Fatal(err)
				}
				if err := a.save(&r, "test", "outline policy"); err != nil {
					t.Fatal(err)
				}
			}
			cues, err := a.cues(r)
			if err != nil {
				t.Fatal(err)
			}
			data, err := runData(r)
			if err != nil {
				t.Fatal(err)
			}
			ev, covered, err := evidencePrefix(data, cues)
			if err != nil || covered != len(cues) {
				t.Fatal(err)
			}
			if err := a.ensureOutline(&r, m, &data, cues, ev); (err != nil) != tc.wantErr {
				t.Fatal("unexpected outline error", err)
			}
			stored, err := a.load(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			frozen, err := runData(stored)
			if err != nil || frozen.Outline == nil {
				t.Fatal("outline state not durable", err)
			}
			state := frozen.Outline
			if state.Status != tc.wantStatus || state.Pending != "" || state.Candidate == "" {
				t.Fatalf("unexpected outline state: %+v", state)
			}
			if tc.wantStatus == "accepted" {
				if state.Accepted == nil || state.Attempt != 1 || state.Verdict == "" || len(state.Accepted.Beats) == 0 {
					t.Fatalf("accepted outline incomplete: %+v", state)
				}
				before := calls["draft"] + calls["review"] + calls["rewrite"]
				if err := a.ensureOutline(&r, m, &data, cues, ev); err != nil {
					t.Fatal(err)
				}
				if calls["draft"]+calls["review"]+calls["rewrite"] != before {
					t.Fatal("accepted outline was replayed")
				}
				for _, d := range []Document{{Kind: "full"}, {Kind: "snarky"}, {Kind: "campaign so far"}, {Kind: "teaser"}} {
					in := documentInput(r, d, cues, ev, m)
					if in.Outline == nil || in.Outline.Version != outlineCanonicalVersion || (d.Kind != "teaser" && len(in.Outline.Beats) != 1) {
						t.Fatal("document input missing accepted canonical outline", d.Kind)
					}
				}
				canonical, err := json.Marshal(state.Accepted)
				if err != nil || state.Accepted.Beats[0].Citations[0] != (Citation{1, "We leave."}) || !strings.Contains(string(canonical), `"cue":1`) || !strings.Contains(string(canonical), `"quote":"We leave."`) || strings.Contains(string(canonical), `"id"`) || strings.Contains(string(canonical), "PRIVATE_RAW_CUE") {
					t.Fatal("accepted outline was not resolved to canonical citations", err, string(canonical))
				}
				events, err := a.events(0, 1000)
				if err != nil {
					t.Fatal(err)
				}
				encoded, _ := json.Marshal(events)
				if strings.Contains(string(encoded), "PRIVATE_OUTLINE_FINDING") {
					t.Fatal("raw outline review finding leaked into events")
				}
				for _, stage := range []string{"outline draft", "outline review", "outline rewrite", "outline ready"} {
					found := false
					for _, e := range events {
						found = found || e.Stage == stage && e.Detail != ""
					}
					if !found {
						t.Fatal("missing sanitized outline stage", stage)
					}
				}
			} else {
				if state.Accepted != nil {
					t.Fatal("held outline became accepted")
				}
				if tc.name == "invalid verdict holds without drafting" {
					if state.Verdict != "" {
						t.Fatal("rejected review text was saved as verdict", state.Verdict)
					}
					if calls["review"] != 3 {
						t.Fatal("invalid verdict did not receive corrective review retry", calls["review"])
					}
				}
				if tc.name == "protected finding respected at cap" {
					if state.Verdict == "" {
						t.Fatal("valid protected verdict was not saved")
					}
					if state.Attempt != 1 {
						t.Fatal("protected finding did not use separate outline rewrite counter", state.Attempt)
					}
				}
			}
			if tc.wantDraft && len(stored.Documents) != 0 {
				t.Fatal("outline-only helper unexpectedly drafted documents")
			}
			if len(stored.Documents) != 0 {
				t.Fatal("held outline drafted documents")
			}
		})
	}
}

func TestOutlineWireFeedbackStripsCitationsWithoutMutatingReview(t *testing.T) {
	feedback := &Review{Verdict: "major", Findings: []ReviewFinding{{Severity: "major", Code: "omission", Description: "Restore the exact action.", Verified: true, Citations: []Citation{{1, "PRIVATE_RAW_CUE"}}}}}
	wire := outlineWireInputFor(outlineInput{Feedback: feedback}, outlineCatalog{})
	if wire.Feedback == nil || len(wire.Feedback.Findings) != 1 || len(wire.Feedback.Findings[0].Citations) != 0 || wire.Feedback.Findings[0].Severity != "major" || wire.Feedback.Findings[0].Code != "omission" || wire.Feedback.Findings[0].Description != "Restore the exact action." {
		t.Fatalf("outline rewrite feedback not stripped or sanitized: %+v", wire.Feedback)
	}
	if len(feedback.Findings[0].Citations) != 1 || feedback.Findings[0].Citations[0] != (Citation{1, "PRIVATE_RAW_CUE"}) {
		t.Fatal("outline wire input mutated stored review citation", feedback.Findings[0])
	}
}

func TestOutlineSchemaAndAcceptedWarnings(t *testing.T) {
	t.Run("short outline omits echoed facts and boundaries", func(t *testing.T) {
		_, _, _, cues, ev := outlineTestRun(t, func(http.ResponseWriter, *http.Request) {})
		valid := `{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave."}`
		resolved, err := validateOutline(valid, cues, ev)
		if err != nil {
			t.Fatal("minimal short outline rejected", err)
		}
		if resolved.Version != outlineCanonicalVersion || len(resolved.Beats) != 1 || len(resolved.Beats[0].Citations) != 1 || resolved.Beats[0].Citations[0] != (Citation{1, "We leave."}) {
			t.Fatalf("outline v2 did not resolve canonical citations: %+v", resolved)
		}
		for _, bad := range []string{
			`{"version":"outline-v2","beats":[],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1","quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"citation_id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"citation_ids":["c1"]}]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":["c1"]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave.","verified_facts":[],"boundaries":[]}`,
		} {
			if _, err := validateOutline(bad, cues, ev); err == nil {
				t.Fatalf("invalid outline accepted: %s", bad)
			}
		}
		legacy := `{"version":"outline-v1","beats":[{"beat":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`
		if resolved, err := validateOutline(legacy, cues, ev); err != nil || resolved.Version != outlineCanonicalVersion || resolved.Beats[0].Citations[0] != (Citation{1, "We leave."}) {
			t.Fatalf("legacy canonical outline no longer accepted: %+v %v", resolved, err)
		}
	})

	t.Run("v2 catalog rejects unknown recap invalid duplicate and quote payloads", func(t *testing.T) {
		cues := []SourceCue{{Number: 1, Text: "We leave."}, {Number: 2, Text: "Previously we hid.", Recap: true}, {Number: 3, Text: "The gate opened."}}
		evidence := []Evidence{{
			Coverage: []CueCoverage{{1, "evidence"}, {2, "recap"}, {3, "evidence"}},
			Facts: []EvidenceFact{
				{Fact: "The party left.", Citations: []Citation{{1, "We leave."}, {2, "Previously we hid."}, {3, "wrong"}}},
				{Fact: "The gate opened.", Citations: []Citation{{3, "The gate opened."}}},
			},
		}}
		catalog, err := buildOutlineCatalog(evidence, cues)
		if err != nil {
			t.Fatal(err)
		}
		again, err := buildOutlineCatalog(evidence, cues)
		if err != nil {
			t.Fatal(err)
		}
		firstJSON, _ := json.Marshal(catalog.facts)
		secondJSON, _ := json.Marshal(again.facts)
		if string(firstJSON) != string(secondJSON) || len(catalog.ids) != 2 || catalog.ids["c1"] != (Citation{1, "We leave."}) || catalog.ids["c2"] != (Citation{3, "The gate opened."}) || len(catalog.facts[0].Citations) != 1 || catalog.facts[0].Citations[0].ID != "c1" || len(catalog.facts[1].Citations) != 1 || catalog.facts[1].Citations[0].ID != "c2" {
			t.Fatalf("catalog not deterministic or included ineligible citation: %s %+v", firstJSON, catalog.ids)
		}
		valid := `{"version":"outline-v2","beats":[{"beat":"The party left and the gate opened.","citations":[{"id":"c1"},{"id":"c2"}]}],"uncertainty":[],"stopping_point":"At the gate."}`
		resolved, err := validateOutline(valid, cues, evidence)
		if err != nil || len(resolved.Beats) != 1 || len(resolved.Beats[0].Citations) != 2 || resolved.Beats[0].Citations[0] != (Citation{1, "We leave."}) || resolved.Beats[0].Citations[1] != (Citation{3, "The gate opened."}) {
			t.Fatalf("v2 catalog resolution wrong: %+v %v", resolved, err)
		}
		for _, tc := range []struct{ body, want string }{
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c99"}]}],"uncertainty":[],"stopping_point":"They leave."}`, "citation: unknown citation ID at beat 0"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c0"}]}],"uncertainty":[],"stopping_point":"They leave."}`, "citation: invalid citation ID at beat 0"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1","quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`, "malformed/schema: invalid outline JSON"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`, "malformed/schema: invalid outline JSON"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"citation_id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave."}`, "malformed/schema: invalid outline JSON"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"citation_ids":["c1"]}]}],"uncertainty":[],"stopping_point":"They leave."}`, "malformed/schema: invalid outline JSON"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":["c1"]}],"uncertainty":[],"stopping_point":"They leave."}`, "malformed/schema: invalid outline JSON"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1"},{"id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave."}`, "citation: duplicate citation ID at beat 0"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[]}],"uncertainty":[],"stopping_point":"They leave."}`, "citation: missing beat citations at beat 0"},
			{`{"version":"outline-v2","beats":[{"beat":"","citations":[{"id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave."}`, "malformed/schema: empty beat at beat 0"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1"}]}],"stopping_point":"They leave."}`, "malformed/schema: incomplete outline at field uncertainty"},
			{`{"version":"outline-v2","beats":[{"beat":"The party left.","citations":[{"id":"c1"}]}],"uncertainty":[],"stopping_point":"They leave.","scope":"extra"}`, "malformed/schema: invalid outline JSON"},
			{`{"version":"outline-v1","beats":[{"beat":"The party hid.","citations":[{"cue":2,"quote":"Previously we hid."}]}],"uncertainty":[],"stopping_point":"They hid."}`, "citation: invalid beat citation at cue 2"},
		} {
			if _, err := validateOutline(tc.body, cues, evidence); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error %v, want contains %q for %s", err, tc.want, tc.body)
			}
		}
		if _, err := validateOutlineV2WithCatalog(`{"version":"outline-v1","beats":[{"beat":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`, catalog); err == nil || !strings.Contains(err.Error(), "malformed/schema: invalid outline JSON") {
			t.Fatalf("legacy reply accepted as fresh v2 model output: %v", err)
		}
	})

	t.Run("accepted warning stays visible but not a fact", func(t *testing.T) {
		const warning = "OUTLINE_WARNING_ONLY"
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.HasPrefix(prompt, outlineVersion+"\n"):
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"`+warning+`","verified":true,"citations":[{"cue":1}]}]}`)
			default:
				t.Error("unexpected outline model call", request.Model)
			}
		})
		cap := 1
		m.Documents = map[string]DocumentModels{"full": {AcceptancePolicy: "accept_with_warnings", MaxRewrites: &cap}}
		encoded, _ := toml.Marshal(m)
		r.ModelRevision = hash(encoded)
		if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encoded, stamp()); err != nil {
			t.Fatal(err)
		}
		if err := a.save(&r, "test", "outline warning policy"); err != nil {
			t.Fatal(err)
		}
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); err != nil {
			t.Fatal(err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Accepted == nil || frozen.Outline.Status != "accepted" {
			t.Fatalf("warning outline not accepted: %+v %v", frozen.Outline, err)
		}
		outline := frozen.Outline.Accepted
		if len(outline.Warnings) != 1 || !strings.Contains(outline.Warnings[0], warning) {
			t.Fatalf("accepted warning missing: %+v", outline.Warnings)
		}
		encodedOutline, _ := json.Marshal(outline.Beats)
		if strings.Contains(string(encodedOutline), warning) {
			t.Fatal("accepted warning was fed as an outline beat")
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		} else {
			encodedEvents, _ := json.Marshal(events)
			if strings.Contains(string(encodedEvents), warning) {
				t.Fatal("raw accepted warning leaked into events")
			}
		}
		detail := documentInput(r, Document{Kind: "full"}, cues, ev, m)
		if detail.Outline == nil || len(detail.Outline.Warnings) != 1 {
			t.Fatal("accepted warning not visible to writers")
		}
	})
}

func TestOutlineRetryRecoveryAndExhaustion(t *testing.T) {
	t.Run("draft malformed then bad citation then valid outline recovers", func(t *testing.T) {
		calls := map[string]int{}
		var firstInput string
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.Contains(prompt, outlinePrompt):
				calls["draft"]++
				if calls["draft"] == 1 {
					firstInput = body
				} else if body != firstInput {
					t.Error("outline draft retry changed trusted input")
				}
				switch calls["draft"] {
				case 1:
					modelResponse(w, `{"version":"outline-v1","PROVIDER_OUTLINE_MALFORMED":`)
				case 2:
					if !strings.Contains(prompt, "Previous completed outline failed local validation: malformed/schema: invalid outline JSON") || strings.Contains(prompt, "PROVIDER_OUTLINE_MALFORMED") {
						t.Error("malformed outline correction not sanitized")
					}
					modelResponse(w, `{"version":"outline-v2","beats":[{"beat":"PROVIDER_OUTLINE_CITATION","citations":[{"id":"c99"}]}],"uncertainty":[],"stopping_point":"They leave."}`)
				case 3:
					if !strings.Contains(prompt, "Previous completed outline failed local validation: citation: unknown citation ID at beat 0") || strings.Contains(prompt, "PROVIDER_OUTLINE_CITATION") || strings.Contains(prompt, "c99") {
						t.Error("citation outline correction not sanitized")
					}
					modelResponse(w, fixtureOutlineResponse(t, body))
				default:
					t.Error("outline draft retry exceeded bound", calls["draft"])
					http.Error(w, "extra", 500)
				}
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				calls["review"]++
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			default:
				t.Error("unexpected outline model call", request.Model)
			}
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); err != nil {
			t.Fatal(err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Status != "accepted" || frozen.Outline.Accepted == nil || frozen.Outline.Candidate == "" || frozen.Outline.Attempt != 0 {
			t.Fatalf("outline recovery failed: %+v %v", frozen.Outline, err)
		}
		if calls["draft"] != 3 || calls["review"] != 1 {
			t.Fatalf("wrong outline retry counts: %+v", calls)
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		usage, reserves, rejected := 0, 0, 0
		reasons := map[string]bool{}
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
			if e.Detail == "Outline corrective draft reserved" {
				reserves++
			}
			if e.Stage == "outline draft" && strings.HasPrefix(e.Detail, outlineRejectedPrefix) {
				rejected++
				reasons[e.Detail] = true
			}
		}
		if usage != 4 || reserves != 2 || rejected != 2 || !reasons[outlineRejectedDetail(1, "malformed/schema: invalid outline JSON")] || !reasons[outlineRejectedDetail(2, "citation: unknown citation ID at beat 0")] {
			t.Fatal("missing sanitized outline retry reasons", usage, reserves, rejected, reasons)
		}
	})

	t.Run("review malformed then bad citation then valid review recovers", func(t *testing.T) {
		calls := map[string]int{}
		var firstBody string
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.Contains(prompt, outlinePrompt):
				calls["draft"]++
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				calls["review"]++
				if calls["review"] == 1 {
					firstBody = body
				} else if body != firstBody {
					t.Error("outline review retry changed candidate or sources")
				}
				switch calls["review"] {
				case 1:
					modelResponse(w, `{"verdict":"clean","PROVIDER_OUTLINE_REVIEW":`)
				case 2:
					if !strings.Contains(prompt, "Previous review failed local validation: malformed/schema: invalid review JSON") || strings.Contains(prompt, "PROVIDER_OUTLINE_REVIEW") {
						t.Error("malformed outline review correction not sanitized")
					}
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_OUTLINE_FINDING","verified":true,"citations":[{"cue":99}]}]}`)
				case 3:
					if !strings.Contains(prompt, "Previous review failed local validation: unsupported citation: unknown cue 99 at finding index 0") || strings.Contains(prompt, "PROVIDER_OUTLINE_FINDING") || strings.Contains(prompt, "PROVIDER_OUTLINE_QUOTE") {
						t.Error("citation outline review correction not sanitized")
					}
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
				default:
					t.Error("outline review retry exceeded bound", calls["review"])
					http.Error(w, "extra", 500)
				}
			default:
				t.Error("unexpected outline model call", request.Model)
			}
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); err != nil {
			t.Fatal(err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Status != "accepted" || frozen.Outline.Accepted == nil || frozen.Outline.Candidate == "" || frozen.Outline.Attempt != 0 {
			t.Fatalf("outline review recovery failed: %+v %v", frozen.Outline, err)
		}
		if calls["draft"] != 1 || calls["review"] != 3 {
			t.Fatalf("wrong outline review retry counts: %+v", calls)
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		usage, reserves := 0, 0
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
			if e.Detail == "Outline corrective review reserved" {
				reserves++
			}
		}
		if usage != 4 || reserves != 2 {
			t.Fatal("missing outline review retry usage or reservations", usage, reserves)
		}
	})

	t.Run("draft exhaustion holds without accepting outline", func(t *testing.T) {
		calls := map[string]int{}
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt := request.Messages[0].Content
			if request.Model != "evidence" || !strings.Contains(prompt, outlinePrompt) {
				t.Error("unexpected outline model call", request.Model)
				return
			}
			calls["draft"]++
			if calls["draft"] > 3 {
				t.Error("outline draft retry exceeded bound")
				http.Error(w, "extra", 500)
				return
			}
			modelResponse(w, `{"version":"outline-v1","PROVIDER_OUTLINE_RETRY":`)
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); err != nil {
			t.Fatal(err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Status != "held" || frozen.Outline.Pending != "" || frozen.Outline.Accepted != nil || frozen.Outline.Candidate != "" || calls["draft"] != 3 {
			t.Fatalf("outline draft exhaustion did not hold: %+v calls=%+v %v", frozen.Outline, calls, err)
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		usage, rejected := 0, map[string]bool{}
		encodedEvents, _ := json.Marshal(events)
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
			if e.Stage == "outline draft" && strings.HasPrefix(e.Detail, outlineRejectedPrefix) {
				rejected[e.Detail] = true
			}
		}
		if usage != 3 || !rejected[outlineRejectedDetail(1, "malformed/schema: invalid outline JSON")] || !rejected[outlineRejectedDetail(2, "malformed/schema: invalid outline JSON")] || !rejected[outlineRejectedDetail(3, "malformed/schema: invalid outline JSON")] {
			t.Fatal("missing terminal draft validation reason", usage, rejected)
		}
		if strings.Contains(string(encodedEvents), "PROVIDER_OUTLINE_RETRY") {
			t.Fatal("raw rejected outline leaked into events")
		}
	})

	t.Run("review exhaustion holds saved candidate", func(t *testing.T) {
		calls := map[string]int{}
		var candidate string
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.Contains(prompt, outlinePrompt):
				calls["draft"]++
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				calls["review"]++
				if calls["review"] > 3 {
					t.Error("outline review retry exceeded bound")
					http.Error(w, "extra", 500)
					return
				}
				var in struct {
					Candidate string `json:"candidate"`
				}
				if json.Unmarshal([]byte(body), &in) != nil || in.Candidate == "" {
					t.Error("outline review missing saved candidate")
				}
				if candidate == "" {
					candidate = in.Candidate
				} else if in.Candidate != candidate {
					t.Error("outline review retry changed saved candidate")
				}
				if strings.Contains(prompt, "PROVIDER_OUTLINE_RETRY") {
					t.Error("rejected outline review leaked into correction")
				}
				switch calls["review"] {
				case 1:
					modelResponse(w, `{"verdict":"clean","PROVIDER_OUTLINE_RETRY":`)
				case 2:
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_OUTLINE_RETRY","verified":true,"citations":[{"cue":99}]}]}`)
				case 3:
					modelResponse(w, `{"verdict":"clean","PROVIDER_OUTLINE_RETRY":`)
				}
			default:
				t.Error("unexpected outline model call", request.Model)
			}
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); err != nil {
			t.Fatal(err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Status != "held" || frozen.Outline.Pending != "" || frozen.Outline.Accepted != nil || frozen.Outline.Candidate != candidate || frozen.Outline.Verdict != "" || frozen.Outline.Attempt != 0 || calls["draft"] != 1 || calls["review"] != 3 {
			t.Fatalf("outline review exhaustion did not hold candidate: %+v calls=%+v %v", frozen.Outline, calls, err)
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		usage, rejected := 0, map[string]bool{}
		encodedEvents, _ := json.Marshal(events)
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
			if e.Stage == "outline review" && strings.HasPrefix(e.Detail, outlineRejectedPrefix) {
				rejected[e.Detail] = true
			}
		}
		if usage != 4 || !rejected[outlineRejectedDetail(1, "malformed/schema: invalid review JSON")] || !rejected[outlineRejectedDetail(2, "unsupported citation: unknown cue 99 at finding index 0")] || !rejected[outlineRejectedDetail(3, "malformed/schema: invalid review JSON")] {
			t.Fatal("missing terminal review validation reason", usage, rejected)
		}
		if strings.Contains(string(encodedEvents), "PROVIDER") || strings.Contains(string(encodedEvents), "PROVIDER_OUTLINE_RETRY") || strings.Contains(string(encodedEvents), "invented") {
			t.Fatal("raw rejected review leaked into events")
		}
	})
}

func TestOutlinePendingReconciliationAndTeaserDisclosure(t *testing.T) {
	t.Run("uncertain request stays pending and blocks replay", func(t *testing.T) {
		calls := 0
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			calls++
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			if strings.HasPrefix(prompt, outlineVersion+"\n") {
				modelResponse(w, fixtureOutlineResponse(t, body))
				return
			}
			if strings.HasPrefix(prompt, outlineReviewVersion) {
				http.Error(w, "synthetic provider failure", http.StatusServiceUnavailable)
				return
			}
			t.Error("unexpected model call", request.Model)
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); err == nil {
			t.Fatal("uncertain outline review did not fail")
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Pending != "review" || !frozen.Outline.InFlight || frozen.Outline.Candidate == "" {
			t.Fatalf("pending outline request not durable: %+v", frozen.Outline)
		}
		if !unknownDocument(stored) {
			t.Fatal("pending outline request not treated as unknown work")
		}
		before := calls
		if err := a.generate(&stored); err == nil || calls != before {
			t.Fatal("pending outline request was replayed")
		}
		if len(stored.Documents) != 0 {
			t.Fatal("pending outline investigation drafted documents")
		}
	})

	t.Run("old v1 pending candidate is reviewed on resume without replay", func(t *testing.T) {
		const legacy = `{"version":"outline-v1","beats":[{"beat":"Legacy party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`
		reviews := 0
		a, r, _, _, _ := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			if request.Model != "reviewer" || !strings.HasPrefix(request.Messages[0].Content, outlineReviewVersion) {
				t.Error("old pending candidate unexpectedly replayed draft", request.Model)
				return
			}
			var payload struct {
				Input     outlineWireInput `json:"input"`
				Candidate string           `json:"candidate"`
			}
			if json.Unmarshal([]byte(request.Messages[1].Content), &payload) != nil || payload.Candidate != legacy || len(payload.Input.VerifiedFacts) != 1 || len(payload.Input.VerifiedFacts[0].Citations) != 1 || payload.Input.VerifiedFacts[0].Citations[0].ID != "c1" {
				t.Error("old pending candidate or annotated input changed", request.Messages[1].Content)
				return
			}
			reviews++
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		data.Outline = &outlineState{Status: "pending", Pending: "review", Candidate: legacy}
		setData(&r, data)
		if err := a.save(&r, "test", "seed old pending outline"); err != nil {
			t.Fatal(err)
		}
		if err := a.resumeOutline(&r); err != nil {
			t.Fatal("old pending outline resume failed", err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Accepted == nil || frozen.Outline.Status != "accepted" || frozen.Outline.Accepted.Version != outlineCanonicalVersion || len(frozen.Outline.Accepted.Beats) != 1 || frozen.Outline.Accepted.Beats[0].Citations[0] != (Citation{1, "We leave."}) || frozen.Outline.Candidate != legacy {
			t.Fatalf("old pending candidate not accepted compatibly: %+v %v", frozen.Outline, err)
		}
		if reviews != 1 {
			t.Fatal("old pending candidate review count wrong", reviews)
		}
	})

	t.Run("old v1 pending rewrite preserves old verdict and uses v2 catalog", func(t *testing.T) {
		const legacy = `{"version":"outline-v1","beats":[{"beat":"Legacy party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`
		const oldVerdict = `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Restore the exact action.","verified":true,"citations":[{"cue":1,"quote":"We leave."}]}]}`
		rewrites, reviews := 0, 0
		a, r, _, _, _ := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.HasPrefix(prompt, outlineVersion+"\n"):
				rewrites++
				var in outlineWireInput
				var previous outlineWireOutline
				if json.Unmarshal([]byte(body), &in) != nil || json.Unmarshal([]byte(in.Previous), &previous) != nil || previous.Version != outlineVersion || len(previous.Beats) != 1 || previous.Beats[0].Citations[0].ID != "c1" || in.Feedback == nil || len(in.Feedback.Findings) != 1 || len(in.Feedback.Findings[0].Citations) != 0 || in.Feedback.Findings[0].Severity != "major" || in.Feedback.Findings[0].Code != "fact" || in.Feedback.Findings[0].Description != "Restore the exact action." {
					t.Error("old rewrite did not preserve sanitized verdict or catalog ids", body)
				}
				if strings.Contains(body, "PRIVATE_RAW_CUE") {
					t.Error("old rewrite exposed raw cue", body)
				}
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				reviews++
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			default:
				t.Error("unexpected model call", request.Model)
			}
		})
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		data.Outline = &outlineState{Status: "pending", Pending: "rewrite", Candidate: legacy, Verdict: oldVerdict, Attempt: 1}
		setData(&r, data)
		if err := a.save(&r, "test", "seed old pending rewrite"); err != nil {
			t.Fatal(err)
		}
		if err := a.resumeOutline(&r); err != nil {
			t.Fatal("old pending rewrite resume failed", err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Accepted == nil || frozen.Outline.Accepted.Version != outlineCanonicalVersion || rewrites != 1 || reviews != 1 {
			t.Fatalf("old pending rewrite did not resolve canonically: %+v %v %d %d", frozen.Outline, err, rewrites, reviews)
		}
	})

	t.Run("teaser writer omits outline and review findings", func(t *testing.T) {
		var bodies []DocumentInput
		var prompts []string
		m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 || request.Model != "writer" {
				t.Error("invalid writer request")
				return
			}
			var in DocumentInput
			if json.Unmarshal([]byte(request.Messages[1].Content), &in) != nil {
				t.Error("invalid writer input")
				return
			}
			bodies = append(bodies, in)
			prompts = append(prompts, request.Messages[0].Content)
			if in.Kind == "teaser" {
				modelResponse(w, "Next Road\n\nA new road opens.")
			} else {
				modelResponse(w, "The party left.")
			}
		})
		outline := &storyOutline{
			Version:     outlineCanonicalVersion,
			Beats:       []outlineBeat{{Beat: "The party left.", Citations: []Citation{{1, "We leave."}}}},
			Uncertainty: []string{}, StoppingPoint: "They leave.",
		}
		for _, kind := range []struct{ kind, style string }{{"full", ""}, {"variant", "snarky"}, {"cumulative", ""}, {"teaser", ""}} {
			in := DocumentInput{Kind: kind.kind, Style: kind.style, Title: "Session 1", Backbone: "The party left.", Evidence: []Evidence{{}}, Outline: outline}
			if _, _, err := m.Write(context.Background(), in); err != nil {
				t.Fatal(err)
			}
		}
		if len(bodies) != 4 {
			t.Fatal("missing writer requests", len(bodies))
		}
		for i, in := range bodies {
			if in.Kind == "teaser" {
				if in.Outline != nil || strings.Contains(prompts[i], "supplied outline is a factual backbone only") || strings.Contains(prompts[i], "PRIVATE_OUTLINE_FINDING") {
					t.Fatal("teaser writer received outline or review findings")
				}
			} else if in.Outline == nil || !strings.Contains(prompts[i], "supplied outline is a factual backbone only") {
				t.Fatal(fmt.Sprintf("writer %s missing labeled factual backbone", in.Kind))
			}
		}
	})
}

func TestOutlineStopResumeInFlightAndCompletedCheckpoints(t *testing.T) {
	t.Run("in-flight stopped outline refuses resume", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		var enteredOnce, releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		reviews := 0
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.HasPrefix(prompt, outlineVersion+"\n"):
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				reviews++
				enteredOnce.Do(func() { close(entered) })
				<-release
				http.Error(w, "SYNTHETIC_OUTLINE_DETAIL", http.StatusServiceUnavailable)
			default:
				t.Error("unexpected model call", request.Model)
			}
		})
		r.Status, r.Reason = "running", "Working on generate"
		if err := a.save(&r, "test", "running outline"); err != nil {
			t.Fatal(err)
		}
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- a.ensureOutline(&r, m, &data, cues, ev) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("outline review did not start")
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		stopped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: stored.Version}))
		if stopped.Status != "stopped" || stopped.CanResume || !stopped.ResumeBlocked {
			t.Fatal("in-flight outline stop advertised resume", stopped.Status, stopped.CanResume, stopped.ResumeBlocked)
		}
		unblock()
		if err := <-done; err == nil || strings.Contains(err.Error(), "SYNTHETIC_OUTLINE_DETAIL") {
			t.Fatal("in-flight outline failure not reported safely", err)
		}
		stored, err = a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || !frozen.Outline.InFlight {
			t.Fatalf("uncertain outline request lost in-flight marker: %+v %v", frozen.Outline, err)
		}
		if pub := a.publicRun(stored); pub.CanResume || !pub.ResumeBlocked {
			t.Fatal("in-flight outline request remained resumable", pub.CanResume, pub.ResumeBlocked)
		}
		if w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: stored.Version}); w.Code != 409 {
			t.Fatal("in-flight outline resume accepted", w.Code, w.Body.String())
		}
		if err := a.resumeOutline(&stored); err == nil {
			t.Fatal("direct outline resume replayed in-flight request")
		}
		stored.Status = "running"
		if err := a.generate(&stored); err == nil {
			t.Fatal("direct generation replayed in-flight outline request")
		}
		if reviews != 1 {
			t.Fatal("in-flight outline review was replayed", reviews)
		}
	})

	t.Run("completed draft checkpoint resumes review without replay", func(t *testing.T) {
		calls := map[string]int{}
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.HasPrefix(prompt, outlineVersion+"\n"):
				calls["draft"]++
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				calls["review"]++
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			default:
				t.Error("unexpected model call", request.Model)
			}
		})
		if _, err := a.db.Exec(`CREATE TRIGGER stop_after_outline_candidate AFTER INSERT ON events
			WHEN NEW.stage='outline draft' AND NEW.detail='Outline candidate saved'
			BEGIN UPDATE runs SET body=json_set(CAST(body AS TEXT), '$.status', 'stopping', '$.reason', 'Stop requested; finishing current model operation') WHERE id=NEW.run; END`); err != nil {
			t.Fatal(err)
		}
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); !errors.Is(err, errRunStopped) {
			t.Fatal("safe stop after draft did not stop cleanly", err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Pending != "review" || frozen.Outline.InFlight || frozen.Outline.Candidate == "" {
			t.Fatalf("completed draft checkpoint wrong: %+v %v", frozen.Outline, err)
		}
		if pub := a.publicRun(stored); !pub.CanResume || pub.ResumeBlocked {
			t.Fatal("safe stopped outline not resumable", pub.CanResume, pub.ResumeBlocked)
		}
		if calls["draft"] != 1 {
			t.Fatal("draft did not complete before stop", calls)
		}
		stored.Status, stored.Reason = "running", "Resuming outline"
		if err := a.save(&stored, "test", "resuming outline"); err != nil {
			t.Fatal(err)
		}
		if err := a.resumeOutline(&stored); err != nil {
			t.Fatal("safe outline resume failed", err)
		}
		stored, err = a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err = runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Accepted == nil || frozen.Outline.Status != "accepted" || frozen.Outline.Pending != "" || frozen.Outline.InFlight {
			t.Fatalf("resumed outline not accepted: %+v %v", frozen.Outline, err)
		}
		if calls["draft"] != 1 || calls["review"] != 1 {
			t.Fatal("safe resume replayed completed draft or skipped review", calls)
		}
	})

	t.Run("completed review checkpoint preserves rewrite budget", func(t *testing.T) {
		calls := map[string]int{}
		a, r, m, cues, ev := outlineTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
				t.Error("invalid model request")
				return
			}
			prompt, body := request.Messages[0].Content, request.Messages[1].Content
			switch {
			case request.Model == "evidence" && strings.HasPrefix(prompt, outlineVersion+"\n"):
				var in outlineInput
				if json.Unmarshal([]byte(body), &in) != nil {
					t.Error("invalid outline input")
					return
				}
				if in.Previous == "" {
					calls["draft"]++
				} else {
					calls["rewrite"]++
				}
				modelResponse(w, fixtureOutlineResponse(t, body))
			case request.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
				calls["review"]++
				if calls["review"] == 1 {
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"Synthetic omission.","verified":true,"citations":[{"cue":1}]}]}`)
				} else {
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
				}
			default:
				t.Error("unexpected model call", request.Model)
			}
		})
		cap := 1
		m.Documents = map[string]DocumentModels{"full": {AcceptancePolicy: "hold", MaxRewrites: &cap}}
		encoded, _ := toml.Marshal(m)
		r.ModelRevision = hash(encoded)
		if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encoded, stamp()); err != nil {
			t.Fatal(err)
		}
		if err := a.save(&r, "test", "outline rewrite policy"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`CREATE TRIGGER stop_after_outline_review AFTER INSERT ON events
			WHEN NEW.stage='outline review' AND NEW.detail='Outline review saved'
			BEGIN UPDATE runs SET body=json_set(CAST(body AS TEXT), '$.status', 'stopping', '$.reason', 'Stop requested; finishing current model operation') WHERE id=NEW.run; END`); err != nil {
			t.Fatal(err)
		}
		data, err := runData(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.ensureOutline(&r, m, &data, cues, ev); !errors.Is(err, errRunStopped) {
			t.Fatal("safe stop after review did not stop cleanly", err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err := runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Pending != "rewrite" || frozen.Outline.Attempt != 1 || frozen.Outline.InFlight || frozen.Outline.Verdict == "" {
			t.Fatalf("completed review checkpoint wrong: %+v %v", frozen.Outline, err)
		}
		if pub := a.publicRun(stored); !pub.CanResume || pub.ResumeBlocked {
			t.Fatal("safe stopped rewrite not resumable", pub.CanResume, pub.ResumeBlocked)
		}
		stored.Status, stored.Reason = "running", "Resuming outline"
		if err := a.save(&stored, "test", "resuming outline"); err != nil {
			t.Fatal(err)
		}
		if err := a.resumeOutline(&stored); err != nil {
			t.Fatal("safe rewrite resume failed", err)
		}
		stored, err = a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		frozen, err = runData(stored)
		if err != nil || frozen.Outline == nil || frozen.Outline.Accepted == nil || frozen.Outline.Status != "accepted" || frozen.Outline.Attempt != 1 || frozen.Outline.InFlight {
			t.Fatalf("resumed rewrite lost budget or acceptance: %+v %v", frozen.Outline, err)
		}
		if calls["draft"] != 1 || calls["rewrite"] != 1 || calls["review"] != 2 {
			t.Fatal("safe rewrite resume replayed calls", calls)
		}
	})
}
