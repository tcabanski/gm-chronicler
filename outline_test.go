// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const firstAnchors = `[{"index":1,"priority":"essential"},{"index":3,"priority":"color"}]`
const goodOutline = `{"density":"typical","scenes":[{"anchors":` + firstAnchors + `,"purpose":"decision","weight":2},{"anchors":[{"index":5,"priority":"supporting"},{"index":6,"priority":"essential"}],"purpose":"resumption","weight":3}],"ending":6}`
const exceptionalOutline = `{"density":"exceptional","pivots":[1,2,3,6],"scenes":[{"anchors":[{"index":1,"priority":"essential"},{"index":2,"priority":"essential"}],"purpose":"decision","weight":2},{"anchors":[{"index":3,"priority":"essential"}],"purpose":"discovery","weight":4},{"anchors":[{"index":6,"priority":"essential"}],"purpose":"resumption","weight":1}],"ending":6}`

func syntheticOutlineEvidence(n int) []Evidence {
	e := Evidence{Coverage: []CueCoverage{{Cue: 1, Status: "recap"}}, Facts: []EvidenceFact{}}
	for i := 1; i <= n; i++ {
		e.Coverage = append(e.Coverage, CueCoverage{Cue: i + 1, Status: "evidence"})
		e.Facts = append(e.Facts, EvidenceFact{Fact: fmt.Sprintf("Synthetic beat %d", i), Citations: []Citation{{Cue: i + 1, Quote: "We leave."}}})
	}
	return []Evidence{e}
}

func TestOutlineControls(t *testing.T) {
	facts := outlineFacts(syntheticOutlineEvidence(6))
	plan := parseOutline(goodOutline, facts)
	if plan == nil || plan.Scenes[0].TargetWords != 380 || plan.Scenes[1].TargetWords != 570 || plan.Ending != 6 || plan.Density != "typical" || !reflect.DeepEqual(plan.Scenes[0].Anchors, []sceneAnchor{{1, "essential"}, {3, "color"}}) {
		t.Fatalf("wrong allocation: %+v", plan)
	}
	uneven := parseOutline(strings.Replace(goodOutline, `"weight":2`, `"weight":4`, 1), facts)
	if uneven == nil || uneven.Scenes[0].TargetWords+uneven.Scenes[1].TargetWords != outlineTarget || uneven.Scenes[0].TargetWords != 542 {
		t.Fatal("incorrect proportional rounding")
	}
	for tier, target := range map[string]int{"sparse": 650, "typical": 950, "dense": 1100, "exceptional": 1300} {
		input := strings.Replace(goodOutline, `"typical"`, `"`+tier+`"`, 1)
		if tier == "exceptional" {
			input = exceptionalOutline
		}
		plan := parseOutline(input, facts)
		if plan == nil || plan.TargetWords != target {
			t.Fatalf("wrong target for %s: %+v", tier, plan)
		}
	}
	for _, bad := range []string{
		`not JSON`, `null`, `{}`, goodOutline + ` {}`,
		`{"scenes":[{"refs":[1],"weight":1}],"ending":1}`,
		strings.Replace(goodOutline, firstAnchors, `[]`, 1),
		strings.Replace(goodOutline, `"index":1`, `"index":0`, 1),
		strings.Replace(goodOutline, `"index":3`, `"index":1`, 1),
		strings.Replace(goodOutline, `"index":1`, `"index":4`, 1),
		strings.Replace(goodOutline, `"index":3`, `"index":5`, 1),
		strings.Replace(goodOutline, `"index":6`, `"index":7`, 1),
		strings.Replace(goodOutline, `"decision"`, `"free prose"`, 1),
		strings.Replace(goodOutline, `"essential"`, `"incidental"`, 1),
		strings.Replace(goodOutline, `"essential"`, `"supporting"`, 1),
		strings.Replace(goodOutline, `"typical"`, `"exceptional"`, 1),
		strings.Replace(exceptionalOutline, `[1,2,3,6]`, `[1,2,3,4]`, 1),
		strings.Replace(exceptionalOutline, `[1,2,3,6]`, `[1,2,2,6]`, 1),
		strings.Replace(exceptionalOutline, `"exceptional"`, `"dense"`, 1),
		strings.Replace(goodOutline, `"ending":6`, `"ending":5`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":0`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":6`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":2.5`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":"2"`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":null`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":2,"weight":3`, 1),
		strings.Replace(goodOutline, `"weight":2`, `"weight":2,"narrative":"invented"`, 1),
		strings.Replace(goodOutline, `"ending":6`, `"ending":3`, 1),
		strings.Replace(goodOutline, `"ending":6`, `"ending":4`, 1),
		strings.Replace(goodOutline, `"ending":6`, `"Ending":6`, 1),
	} {
		if parseOutline(bad, facts) != nil {
			t.Errorf("accepted invalid controls: %s", bad)
		}
	}
	facts[2].cue = facts[5].cue + 1
	if parseOutline(goodOutline, facts) != nil {
		t.Fatal("accepted beats out of source chronology")
	}
}

func TestOutlineWorkflow(t *testing.T) {
	for _, tc := range []struct {
		name, response        string
		facts                 int
		wantPlan, wantFailure bool
	}{
		{"valid", goodOutline, 6, true, false},
		{"invalid", goodOutline[:len(goodOutline)-1] + `,"invented":"REJECTED_OUTLINE_TEXT"}`, 6, false, false},
		{"tiny", "", 5, false, false},
		{"unsafe", `{"invented":"synthetic-password-only"}`, 6, false, true},
		{"refused", "refused", 6, false, true},
		{"incomplete", "incomplete", 6, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := syntheticOutlineEvidence(tc.facts)
			var a *App
			var r Run
			var calls []string
			fullReviews := 0
			a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var payload struct {
					Model          string
					MaxTokens      int `json:"max_tokens"`
					Messages       []struct{ Content string }
					ResponseFormat map[string]string `json:"response_format"`
				}
				if json.NewDecoder(req.Body).Decode(&payload) != nil || len(payload.Messages) != 2 {
					t.Error("bad request")
					return
				}
				prompt, data := payload.Messages[0].Content, payload.Messages[1].Content
				if compressionNoop(t, w, prompt, data) {
					calls = append(calls, "compress")
					return
				}
				if strings.HasPrefix(prompt, outlineVersion+"\n") {
					calls = append(calls, "outline")
					if !strings.HasPrefix(prompt, "outline-v3\n") || !strings.Contains(prompt, "Compress routine combat into key reversals") || !strings.Contains(prompt, "Judge changes, not session duration, cue count, turns") || !strings.Contains(prompt, "No roll-by-roll logs") {
						t.Error("outline request missing updated combat guidance or version")
					}
					if payload.Model != "writer" || payload.MaxTokens != 1200 || payload.ResponseFormat["type"] != "json_object" {
						t.Error("wrong outline route/limits")
					}
					want, _ := json.Marshal(outlineFacts(ev))
					if data != string(want) || strings.Contains(prompt, "PRIVATE_CONTEXT") {
						t.Error("outline received more than frozen fact texts")
					}
					stored, err := a.load(r.ID)
					if err != nil || len(stored.Documents) != 1 || stored.Documents[0].State != "drafting" || stored.Documents[0].Revision != 0 || stored.Documents[0].Used != 0 {
						t.Error("outline not reserved before request", err)
					}
					events, err := a.events(0, 100)
					if err != nil || len(events) == 0 || events[len(events)-1].Stage != "outline" || events[len(events)-1].Detail != fmt.Sprintf("Full outline reserved: %d facts", tc.facts) {
						t.Error("missing durable outline reservation", err)
					}
					switch tc.response {
					case "refused":
						fmt.Fprint(w, `{"choices":[{"message":{"content":"hidden","refusal":"refused"},"finish_reason":"stop"}]}`)
					case "incomplete":
						fmt.Fprint(w, `{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`)
					default:
						modelResponse(w, tc.response)
					}
					return
				}
				if strings.Contains(data, "REJECTED_OUTLINE_TEXT") || strings.Contains(data, "Synthetic full recap before/after") {
					t.Error("raw outline leaked")
				}
				if payload.Model == "reviewer" {
					var in struct {
						Input     DocumentInput
						Candidate string
					}
					if json.Unmarshal([]byte(data), &in) != nil || strings.Contains(data, "scene_plan") || strings.Contains(prompt, "advisory scene budgets") || strings.Contains(prompt, "Synthetic full recap before/after") || strings.Contains(prompt, fullReviewDetailPrompt) != (in.Input.Kind == "full") {
						t.Error("review received plan")
					}
					calls = append(calls, "review:"+routeKind(in.Input))
					if in.Input.Kind == "full" {
						fullReviews++
						if fullReviews == 1 {
							modelResponse(w, `{"verdict":"minor","findings":[{"severity":"minor","code":"close","description":"Sharpen the ending","verified":true,"citations":[]}]}`)
							return
						}
					}
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
					return
				}
				var in struct {
					DocumentInput
					Plan *scenePlan `json:"scene_plan"`
				}
				if json.Unmarshal([]byte(data), &in) != nil {
					t.Error("invalid writer input")
				}
				kind := routeKind(in.DocumentInput)
				calls = append(calls, "write:"+kind)
				initialFull := kind == "full" && in.Previous == ""
				if (in.Plan != nil) != (initialFull && tc.wantPlan) || strings.Contains(prompt, "advisory scene budgets") != (initialFull && tc.wantPlan) || strings.Contains(prompt, "Synthetic full recap before/after") != initialFull || strings.Contains(prompt, fullReviewDetailPrompt) {
					t.Error("wrong plan routing")
				}
				if len(in.SourceCues) != 0 || len(in.Dialogue) != 0 || strings.Contains(data, "blue lantern") || strings.Contains(prompt, "Use full dialogue to corroborate") {
					t.Error("legacy writer received raw dialogue, source cues or full-dialogue instructions")
				}
				if kind == "full" && !reflect.DeepEqual(in.Evidence, ev) {
					t.Error("legacy full writer lost the frozen ledger")
				}
				if initialFull {
					if tc.wantPlan && !reflect.DeepEqual(in.Plan, parseOutline(goodOutline, outlineFacts(ev))) {
						t.Error("writer missing local budgets and anchors")
					}
					if tc.facts >= 6 {
						events, _ := a.events(0, 100)
						found := false
						for _, event := range events {
							if event.Stage == "draft" && strings.HasPrefix(event.Detail, "Full outline ") {
								found = true
							}
						}
						if !found {
							t.Error("outline completion not checkpointed before draft")
						}
					}
				}
				switch {
				case in.Previous != "" && kind == "full":
					modelResponse(w, `{"edits":[{"before":"waited","after":"departed"}]}`)
				case kind == "limerick":
					modelResponse(w, "One\nTwo\nThree\nFour\nFive")
				case kind == "teaser":
					modelResponse(w, "The Road\n\nTheir journey continues.")
				default:
					modelResponse(w, "The party waited.")
				}
			}, tc.facts+1)
			data, _ := runData(r)
			data.Context, data.Aggregate = "PRIVATE_CONTEXT", "PRIVATE_AGGREGATE"
			data.Cast = []CastMember{{DiscordName: "PRIVATE_ROSTER"}}
			data.Dramatic = true
			data.Evidence, _ = json.Marshal(ev)
			setData(&r, data)
			r.Status = "ready"
			if err := a.save(&r, "test", "frozen synthetic ledger"); err != nil {
				t.Fatal(err)
			}
			err := a.generate(&r)
			if tc.wantFailure {
				if err == nil || !reflect.DeepEqual(calls, []string{"outline"}) || !unknownDocument(r) || strings.Contains(err.Error(), "synthetic-password-only") {
					t.Fatalf("unsafe/uncertain work continued: %v %v", err, calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			full := findDoc(&r, "full")
			if !allAccepted(r) || full == nil || full.Revision != 2 || full.Used != 1 || full.Text != "The party departed." {
				t.Fatalf("unexpected acceptance or rewrite accounting: %v", calls)
			}
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			cues, err := a.cues(r)
			if err != nil {
				t.Fatal(err)
			}
			if err = a.reviewCandidate(&r, full, m, cues, ev); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, call := range calls {
				if call == "outline" {
					count++
				}
			}
			want := 1
			if tc.facts < 6 {
				want = 0
			}
			if count != want {
				t.Fatalf("wrong number of outline calls: %v", calls)
			}
			if i := slices.Index(calls, "compress"); i < 1 || i+1 >= len(calls) || calls[i-1] != "review:full" || calls[i+1] != "write:snarky" {
				t.Fatalf("compression not between full review and derivatives: %v", calls)
			}
			events, err := a.events(0, 200)
			if err != nil {
				t.Fatal(err)
			}
			count = 0
			var planDiagnostics, observations int
			for _, event := range events {
				switch event.Stage {
				case "full outline":
					planDiagnostics++
					if tc.wantPlan && (!strings.Contains(event.Detail, `"index":3,"priority":"color"`) || !strings.Contains(event.Detail, `"purpose":"decision","weight":2,"target_words":380`)) ||
						tc.name == "invalid" && !strings.Contains(event.Detail, `"status":"fallback"`) || tc.name == "tiny" && !strings.Contains(event.Detail, `"status":"not_requested"`) {
						t.Errorf("incorrect plan diagnostics: %s", event.Detail)
					}
				case "full draft metrics":
					observations++
					if !strings.Contains(event.Detail, fmt.Sprintf(`"section_mismatch":%t`, tc.wantPlan)) || !strings.Contains(event.Detail, `"body_words":3,"target_words":950,"word_delta":-947`) {
						t.Errorf("incorrect draft metrics: %s", event.Detail)
					}
				}
				if strings.Contains(event.Detail, "REJECTED_OUTLINE_TEXT") || strings.Contains(event.Detail, "Synthetic beat") || strings.Contains(event.Detail, "scene_plan") || strings.Contains(event.Detail, `"refs"`) {
					t.Error("outline leaked into activity")
				}
				var u UsageReceipt
				if event.Stage == "model usage" && json.Unmarshal([]byte(event.Detail), &u) == nil && u.PromptVersion == outlineVersion {
					count++
					if u.Role != "planner" || u.PromptTokens == nil || *u.PromptTokens != 50 {
						t.Error("wrong outline receipt")
					}
				}
			}
			if count != want || planDiagnostics != 1 || observations != 3 {
				t.Fatal("missing or duplicate outline receipts or private diagnostics", count, planDiagnostics, observations)
			}
			stored, err := a.load(r.ID)
			if err != nil || strings.Contains(string(stored.Internal), "scene_plan") || strings.Contains(string(stored.Internal), "REJECTED_OUTLINE_TEXT") {
				t.Fatal("outline persisted", err)
			}
		})
	}
}

func TestOutlineUsesInitialFullOverrideAndScreensCredentials(t *testing.T) {
	calls := 0
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "full-writer" || strings.Contains(req.Messages[0].Content, "PRIVATE_PROSE_PREF") {
			t.Error("incorrect initial full route")
		}
		modelResponse(w, `{"extra":"other-credential"}`)
	})
	t.Setenv("OUTLINE_REVIEW_KEY", "other-credential")
	m.Reviewer.CredentialEnv = "OUTLINE_REVIEW_KEY"
	route := m.Writer
	route.Model, route.Prompt = "full-writer", "PRIVATE_PROSE_PREF"
	m.Documents = map[string]DocumentModels{"full": {Writer: &route}}
	plan, u, err := m.outline(context.Background(), outlineFacts(syntheticOutlineEvidence(6)))
	if err == nil || err.Error() != "unsafe model output" || plan != nil || u.Model != "full-writer" || calls != 1 {
		t.Fatalf("wrong route or unsafe fallback: %v", err)
	}
}
