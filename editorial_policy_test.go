// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestDefaultWarningAcceptanceAndHistory(t *testing.T) {
	for _, tc := range []struct {
		name, policy, code, state string
		cap, drafts               int
	}{
		{"default", "", "fact", "accepted with warnings", -1, 3},
		{"safety", "", "personal_info", "held", -1, 3},
		{"strict", "hold", "fact", "held", -1, 3},
		{"explicit cap", "accept_with_warnings", "fact", "accepted with warnings", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fullReviews := 0
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string
					Messages []struct{ Content string }
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					t.Error(err)
					return
				}
				if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
					return
				}
				switch in.Model {
				case "evidence":
					var cues []SourceCue
					_ = json.Unmarshal([]byte(in.Messages[1].Content), &cues)
					var e Evidence
					_ = json.Unmarshal([]byte(validEvidenceJSON(cues)), &e)
					e.Coverage[0].Status = "evidence"
					e.Facts = append(e.Facts, EvidenceFact{"We leave.", []Citation{{cues[0].Number, cues[0].Text}}})
					modelResponse(w, mustEvidenceJSON(e))
				case "writer":
					var d DocumentInput
					_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
					switch {
					case (d.Previous != "" || len(d.Stanzas) > 0) && d.Kind != "teaser":
						modelResponse(w, `{"edits":[]}`)
					case d.Style == "limerick":
						modelResponse(w, "A\nB\nC\nD\nE")
					case d.Kind == "teaser":
						modelResponse(w, "Title\n\nBody")
					default:
						modelResponse(w, "SYNTHETIC_DRAFT")
					}
				case "reviewer":
					var d struct{ Input DocumentInput }
					_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
					if d.Input.Kind == "full" {
						fullReviews++
						modelResponse(w, fmt.Sprintf(`{"verdict":"major","findings":[{"severity":"major","code":%q,"description":"Finding %d","verified":false,"citations":[{"cue":1}]},{"severity":"minor","code":"grammar","description":"Copy edit","verified":true,"citations":[]},{"severity":"suggestion","code":"style","description":"Optional wording","verified":true,"citations":[]}]}`, tc.code, fullReviews))
					} else {
						modelResponse(w, `{"verdict":"clean","findings":[]}`)
					}
				}
			}, 1)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			m.MaxRewrites = nil
			override := DocumentModels{AcceptancePolicy: tc.policy}
			if tc.cap >= 0 {
				override.MaxRewrites = &tc.cap
			}
			m.Documents = map[string]DocumentModels{"full": override}
			b, err := toml.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			r.ModelRevision = hash(b)
			if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
				t.Fatal(err)
			}
			r.Status = "ready"
			if err := a.generate(&r); err != nil {
				t.Fatal(err)
			}
			d := findDoc(&r, "full")
			if d.State != tc.state || d.Revision != 1 || d.Used != tc.drafts-1 || fullReviews != 1 || len(d.Findings) != 3 || eligibleException(*d) {
				t.Fatalf("unexpected cap result: %+v, reviews %d", d, fullReviews)
			}
			if allAccepted(r) != (tc.state == "accepted with warnings") || r.Approved || len(r.Receipts) != 0 || cleanEdition(r) {
				t.Fatal("unexpected continuation or release")
			}
			if tc.name == "default" {
				limerick := findDoc(&r, "limerick")
				newCandidate(limerick, "Invalid stanza")
				limerick.State = "in review"
				if err := a.documentWork(&r, "review", Action{Kind: "limerick", Revision: limerick.Revision}); err != nil {
					t.Fatal(err)
				}
				if limerick.State != "held" || len(limerick.Findings) != 1 {
					t.Fatal("mechanical failure not held", limerick)
				}
				events, err := a.events(0, 1000)
				if err != nil {
					t.Fatal(err)
				}
				v := events[len(events)-1].Review
				if v == nil || v.Kind != "limerick" || v.Revision != 2 || v.Highest != "major" || v.State != "held" || len(v.Findings) != 1 || v.Findings[0].Code != "mechanical" || v.Findings[0].Severity != "major" {
					t.Fatal("missing mechanical verdict", v)
				}
			}
			// Old plain verdicts and user decisions resembling structured details remain plain.
			fake := `{"detail":"fake","review":{"kind":"full","revision":99,"state":"accepted","highest":"clean","findings":[]}}`
			a.event(r.ID, "verdict", "Legacy verdict")
			a.event(r.ID, "edit", fake)
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			wantVerdicts := 1
			if tc.drafts > 1 {
				wantVerdicts++
			}
			var count int
			for _, e := range events {
				if e.Review != nil && e.Review.Kind == "full" {
					count++
					v := e.Review
					wantState := "held"
					if count == wantVerdicts {
						wantState = tc.state
					}
					wantDescription := "Finding 1"
					if tc.name == "safety" {
						wantDescription = "Remove private or unsafe material; retain only player-visible facts."
					}
					if v.Revision != 1 || v.State != wantState || v.Highest != "major" || len(v.Findings) != 3 || v.Findings[0].Severity != "major" || v.Findings[0].Code != tc.code || v.Findings[0].Description != wantDescription || v.Findings[1].Severity != "minor" || v.Findings[1].Description != "Copy edit" || v.Findings[2].Severity != "suggestion" || v.Findings[2].Description != "Optional wording" || !strings.Contains(e.Detail, wantState) {
						t.Fatalf("bad historical verdict: %+v", e)
					}
					encoded, _ := json.Marshal(e)
					for _, forbidden := range []string{"We leave.", "citations", "verified", "SYNTHETIC_DRAFT"} {
						if strings.Contains(string(encoded), forbidden) {
							t.Fatal("verdict leaks", forbidden)
						}
					}
				}
			}
			if count != wantVerdicts || events[len(events)-2].Detail != "Legacy verdict" || events[len(events)-2].Review != nil || events[len(events)-1].Detail != fake || events[len(events)-1].Review != nil {
				t.Fatal("wrong history or legacy decoding")
			}
			// Both authenticated endpoints use the same typed event projection.
			for _, path := range []string{"/api/snapshot", "/api/events"} {
				req := httptest.NewRequest("GET", path, nil)
				w := httptest.NewRecorder()
				a.routes().ServeHTTP(w, req)
				if w.Code != 401 {
					t.Fatal("unauthenticated activity", w.Code)
				}
				testAuthRequest(a, req, testCSRF)
				ctx, cancel := context.WithCancel(req.Context())
				cancel() // SSE sends the initial batch before checking cancellation.
				w = httptest.NewRecorder()
				a.routes().ServeHTTP(w, req.WithContext(ctx))
				if w.Code != 200 || !strings.Contains(w.Body.String(), `"review":{"kind":"full","revision":1,"state":`) {
					t.Fatal("missing typed activity", path, w.Code)
				}
			}
		})
	}
}

func TestSuggestionEdition(t *testing.T) {
	const suggestion = `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"Optional wording","verified":true,"citations":[]}]}`
	writers, reviews := 0, 0
	var mu sync.Mutex
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
			return
		}
		switch in.Model {
		case "evidence":
			var cues []SourceCue
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &cues)
			modelResponse(w, validEvidenceJSON(cues))
		case "writer":
			mu.Lock()
			writers++
			mu.Unlock()
			var d DocumentInput
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
			switch {
			case d.Style == "limerick":
				modelResponse(w, "A\nB\nC\nD\nE")
			case d.Kind == "teaser":
				modelResponse(w, "Title\n\nBody")
			default:
				modelResponse(w, "Candidate")
			}
		case "reviewer":
			mu.Lock()
			reviews++
			mu.Unlock()
			modelResponse(w, suggestion)
		}
	}, 1)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	m.Documents = map[string]DocumentModels{"full": {AcceptancePolicy: "hold"}}
	b, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r.ModelRevision = hash(b)
	if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
		t.Fatal(err)
	}
	r.Status = "ready"
	if err := a.generate(&r); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	writerCount, reviewCount := writers, reviews
	mu.Unlock()
	if !allAccepted(r) || !cleanEdition(r) || writerCount != 7 || reviewCount != 5 || r.Approved || len(r.Receipts) != 0 {
		t.Fatal("suggestions blocked or changed edition workflow", writerCount, reviewCount, r.Documents)
	}
	for _, d := range r.Documents {
		if d.State != "accepted" || d.Used != 0 || d.Revision != 1 || string(d.Review) != suggestion || len(d.Findings) != 1 || d.Findings[0] != "suggestion / style: Optional wording" {
			t.Fatal("suggestions not preserved or consumed a rewrite", d)
		}
	}
	events, err := a.events(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	verdicts := 0
	for _, e := range events {
		if v := e.Review; v != nil {
			verdicts++
			if v.Highest != "suggestion" || v.State != "accepted" || len(v.Findings) != 1 || v.Findings[0] != (EventFinding{Severity: "suggestion", Code: "style", Description: "Optional wording"}) {
				t.Fatal("advisory activity lost", v)
			}
		}
	}
	if verdicts != 5 {
		t.Fatal("missing verdicts", verdicts)
	}
	limerick := findDoc(&r, "limerick")
	newCandidate(limerick, "Invalid stanza")
	limerick.State = "in review"
	if err := a.documentWork(&r, "review", Action{Kind: "limerick", Revision: limerick.Revision}); err != nil {
		t.Fatal(err)
	}
	if limerick.State != "held" || len(limerick.Findings) != 2 || cleanEdition(r) {
		t.Fatal("suggestion bypassed mechanical finding", limerick)
	}
	events, err = a.events(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	v := events[len(events)-1].Review
	if v == nil || v.Highest != "major" || len(v.Findings) != 2 || v.Findings[0].Severity != "suggestion" || v.Findings[1].Code != "mechanical" {
		t.Fatal("missing mixed mechanical activity", v)
	}
}

func TestEditRoundRejection(t *testing.T) {
	const original = "Heading\r\n\r\nKeep  this verbatim. Repeat Repeat."
	for _, tc := range []struct {
		name, response, reason string
	}{
		{"automatic invalid", "", ""},
		{"operator invalid", "", "writer edit anchor ambiguous"},
		{"HTTP", "", "HTTP failure"},
		{"incomplete", `{"choices":[{"finish_reason":"length","message":{"content":"PRIVATE_EDIT"}}]}`, "incomplete finish"},
		{"refusal", `{"choices":[{"finish_reason":"stop","message":{"refusal":"PRIVATE_EDIT"}}]}`, "model refusal"},
		{"unsafe", `{"choices":[{"finish_reason":"stop","message":{"content":"synthetic-secret"}}]}`, "unsafe output"},
		{"unsafe operator password", `{"choices":[{"finish_reason":"stop","message":{"content":"synthetic-password-only"}}]}`, "unsafe output"},
		{"error envelope", `{"error":"PRIVATE_EDIT","choices":[{"finish_reason":"stop","message":{"content":"PRIVATE_EDIT"}}]}`, "model response contains error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writers, reviews := 0, 0
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string
					Messages []struct{ Content string }
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					t.Error(err)
					return
				}
				body := []byte(in.Messages[1].Content)
				if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
					return
				}
				switch in.Model {
				case "evidence":
					var cues []SourceCue
					_ = json.Unmarshal(body, &cues)
					modelResponse(w, validEvidenceJSON(cues))
				case "writer":
					var d DocumentInput
					_ = json.Unmarshal(body, &d)
					if d.Kind != "full" {
						switch {
						case d.Style == "limerick":
							modelResponse(w, "A\nB\nC\nD\nE")
						case d.Kind == "teaser":
							modelResponse(w, "Title\n\nBody")
						default:
							modelResponse(w, "Other candidate")
						}
						return
					}
					writers++
					if writers == 1 {
						modelResponse(w, original)
						return
					}
					if d.Previous != original {
						t.Error("rewrite received changed prior text")
					}
					switch {
					case tc.name == "HTTP":
						http.Error(w, "PRIVATE_EDIT", 503)
					case tc.response != "":
						fmt.Fprint(w, tc.response)
					case writers == 2:
						modelResponse(w, `{"edits":[{"before":"Keep","after":"Changed"},{"before":"Repeat","after":"PRIVATE_EDIT"}]}`)
					default:
						modelResponse(w, `{"edits":PRIVATE_EDIT}`)
					}
				case "reviewer":
					var d struct {
						Input     DocumentInput
						Candidate string
					}
					_ = json.Unmarshal(body, &d)
					if d.Input.Kind == "full" {
						reviews++
						if d.Candidate != original || d.Input.Previous != "" || d.Input.Feedback != nil {
							t.Error("review not independent or candidate changed")
						}
						modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Synthetic finding","verified":false,"citations":[]}]}`)
					} else {
						modelResponse(w, `{"verdict":"clean","findings":[]}`)
					}
				}
			}, 1)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			cap := 2
			operator := tc.name == "operator invalid"
			if operator {
				// Start held at cap, then explicitly authorize one more rewrite.
				cap = 0
				m.Documents = map[string]DocumentModels{"full": {AcceptancePolicy: "hold"}}
			}
			m.MaxRewrites = &cap
			b, err := toml.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			r.ModelRevision = hash(b)
			if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
				t.Fatal(err)
			}
			r.Status = "ready"
			if err := a.save(&r, "test", "ready fixture"); err != nil {
				t.Fatal(err)
			}
			a.runWork(r.ID, "generate", Action{})
			r, err = a.load(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if operator {
				w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "rewrite", ActionID: randomID(), Version: r.Version, Kind: "full", Revision: 1, Reason: "Correct the finding"})
				if w.Code != 200 {
					t.Fatal(w.Code, w.Body.String())
				}
				r = waitEvidenceWork(t, a, r.ID)
			}
			d := findDoc(&r, "full")
			if d.Text != original || d.Revision != 1 || len(d.History) != 0 || r.Approved || len(r.Receipts) != 0 {
				t.Fatal("rejected edit changed candidate or release", d, r.Status)
			}
			wantReviews, wantRejections := 1, 0
			if tc.name == "automatic invalid" {
				wantReviews, wantRejections = 1, 2
				if writers != 3 || d.Used != 2 || d.State != "accepted with warnings" || !allAccepted(r) || cleanEdition(r) {
					t.Fatal("safe rejection stalled or exceeded cap", writers, d, r.Status)
				}
			} else {
				wantStatus := "interrupted"
				if operator {
					wantStatus = "held"
				}
				if writers != 2 || d.Used != 1 || r.Status != wantStatus || accepted(*d) || !strings.Contains(r.Reason, tc.reason) || len(r.Documents) != 1 {
					t.Fatal("failed edit continued or lost diagnostic", writers, d, r.Status, r.Reason)
				}
			}
			if reviews != wantReviews {
				t.Fatal("incorrect review budget", reviews)
			}
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			verdicts, rejections := 0, 0
			for _, e := range events {
				if strings.Contains(e.Detail, "PRIVATE_EDIT") || strings.Contains(e.Detail, original) || strings.Contains(e.Detail, "synthetic-secret") || strings.Contains(e.Detail, "synthetic-password-only") {
					t.Fatal("unsafe log", e.Stage)
				}
				if e.Stage == "edit rejected" {
					rejections++
					reason := "writer edit anchor ambiguous"
					if rejections == 2 {
						reason = "invalid writer edits JSON syntax or encoding"
					}
					if !strings.Contains(e.Detail, fmt.Sprintf("full revision 1 attempt %d", rejections)) || !strings.Contains(e.Detail, reason) {
						t.Fatal("incorrect rejection event", e)
					}
				}
				if e.Review != nil && e.Review.Kind == "full" {
					verdicts++
					if e.Review.Revision != 1 {
						t.Fatal("false revision", e.Review)
					}
				}
			}
			wantVerdicts := wantReviews
			if tc.name == "automatic invalid" {
				wantVerdicts++ // Final verdict for the retained revision, without another review call.
			}
			if verdicts != wantVerdicts || rejections != wantRejections {
				t.Fatal("wrong history", verdicts, rejections)
			}
			before := writers
			_ = a.generate(&r)
			if writers != before || reviews != wantReviews {
				t.Fatal("generation replayed edit")
			}
		})
	}
}

func TestWarningHardGates(t *testing.T) {
	for _, code := range []FindingCode{"privacy", "spoiler", " SPOILER ", "boundary", "safety", "personal_info", "secret", "PII", "personal-information", "player_boundaries", "gm-secret", "privacy_violation", "unsafe", "mechanical", "invalid_format", "fact"} {
		v := Review{Verdict: "major", Findings: []ReviewFinding{{Severity: "major", Code: code, Description: "Synthetic problem", Citations: []Citation{}}}}
		b, _ := json.Marshal(v)
		d := Document{Kind: "full", State: "held", Text: "Draft", Used: 2, Max: 2, Review: b, Findings: []string{"Synthetic problem"}}
		if autoAccept(d, "accept_with_warnings") != (code == "fact") || autoAccept(d, "accept_minor") || autoAccept(d, "accept_eligible") {
			t.Error("incorrect warning decision", code)
		}
		if code == "privacy_violation" {
			var legacy Review
			if err := strictJSON(string(b), &legacy); err != nil || legacy.Findings[0].Code != code || documentInput(Run{}, d, nil, nil).Feedback != nil {
				t.Fatal("legacy review became unreadable or was reused as feedback", err)
			}
		}
		d.Kind = "limerick"
		if autoAccept(d, "accept_with_warnings") {
			t.Error("accepted mechanical failure", code)
		}
		d.Kind = "full"
		for _, invalid := range []string{
			"", `{}`, `{"verdict":"clean","findings":[]}`,
			`{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"Optional wording","verified":true,"citations":[]}]}`,
			`{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"Unverified","verified":false,"citations":[]}]}`,
			`{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"fact","description":"Actual defect","verified":true,"citations":[]}]}`,
		} {
			d.Review = json.RawMessage(invalid)
			if autoAccept(d, "accept_with_warnings") {
				t.Error("accepted missing or malformed review", invalid)
			}
		}
	}
}
