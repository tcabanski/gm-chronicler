// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func fixtureOutlineResponse(t *testing.T, body string) string {
	t.Helper()
	var in outlineInput
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		t.Errorf("invalid outline input: %v", err)
		return `{}`
	}
	beats := []outlineBeat{}
	seen := map[string]bool{}
	for _, fact := range in.VerifiedFacts {
		if seen[fact.Fact] || len(fact.Citations) == 0 {
			continue
		}
		seen[fact.Fact] = true
		beats = append(beats, outlineBeat{Beat: fact.Fact, Citations: []Citation{fact.Citations[0]}})
	}
	outline := storyOutline{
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
					return `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"PRIVATE_OUTLINE_FINDING","verified":true,"citations":[{"cue":1,"quote":"We leave."}]}]}`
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
					var in outlineInput
					if json.Unmarshal([]byte(body), &in) != nil || len(in.VerifiedFacts) != 1 || len(in.Context) == 0 {
						t.Error("outline analyst did not receive verified facts and controls")
					}
					if in.Previous == "" {
						calls["draft"]++
						modelResponse(w, fixtureOutlineResponse(t, body))
					} else {
						calls["rewrite"]++
						if in.Feedback == nil || len(in.Feedback.Findings) != 1 || in.Feedback.Findings[0].Citations == nil {
							t.Error("outline rewrite missing sanitized feedback")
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
					if in.Outline == nil || in.Outline.Version != outlineVersion {
						t.Fatal("document input missing accepted outline", d.Kind)
					}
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

func TestOutlineSchemaAndAcceptedWarnings(t *testing.T) {
	t.Run("short outline omits echoed facts and boundaries", func(t *testing.T) {
		_, _, _, cues, ev := outlineTestRun(t, func(http.ResponseWriter, *http.Request) {})
		valid := `{"version":"outline-v1","beats":[{"beat":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave."}`
		if _, err := validateOutline(valid, cues, ev); err != nil {
			t.Fatal("minimal short outline rejected", err)
		}
		for _, bad := range []string{
			`{"version":"outline-v1","beats":[],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v1","beats":[{"beat":"The party left.","citations":[]}],"uncertainty":[],"stopping_point":"They leave."}`,
			`{"version":"outline-v1","beats":[{"beat":"The party left.","citations":[{"cue":1,"quote":"We leave."}]}],"uncertainty":[],"stopping_point":"They leave.","verified_facts":[],"boundaries":[]}`,
		} {
			if _, err := validateOutline(bad, cues, ev); err == nil {
				t.Fatalf("invalid outline accepted: %s", bad)
			}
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
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"`+warning+`","verified":true,"citations":[{"cue":1,"quote":"We leave."}]}]}`)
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
					modelResponse(w, `{"version":"outline-v1","beats":[{"beat":"PROVIDER_OUTLINE_CITATION","citations":[{"cue":1,"quote":"Not present"}]}],"uncertainty":[],"stopping_point":"They leave."}`)
				case 3:
					if !strings.Contains(prompt, "Previous completed outline failed local validation: citation: invalid beat citation at cue 1") || strings.Contains(prompt, "PROVIDER_OUTLINE_CITATION") || strings.Contains(prompt, "Not present") {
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
		usage, reserves := 0, 0
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
			if e.Detail == "Outline corrective draft reserved" {
				reserves++
			}
		}
		if usage != 4 || reserves != 2 {
			t.Fatal("missing outline retry usage or reservations", usage, reserves)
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
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_OUTLINE_FINDING","verified":true,"citations":[{"cue":99,"quote":"PROVIDER_OUTLINE_QUOTE"}]}]}`)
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
		usage := 0
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
		}
		if usage != 3 {
			t.Fatal("missing usage for exhausted outline draft", usage)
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
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_OUTLINE_RETRY","verified":true,"citations":[{"cue":99,"quote":"invented"}]}]}`)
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
		usage := 0
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
		}
		if usage != 4 {
			t.Fatal("missing usage for exhausted outline review", usage)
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
			Version: outlineVersion,
			Beats:   []outlineBeat{{Beat: "The party left.", Citations: []Citation{{1, "We leave."}}}},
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
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"Synthetic omission.","verified":true,"citations":[{"cue":1,"quote":"We leave."}]}]}`)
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
