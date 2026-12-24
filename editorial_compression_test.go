// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// Opt into an explicit no-op in fixtures focused on other editorial behavior.
func compressionNoop(t *testing.T, w http.ResponseWriter, prompt, body string) bool {
	t.Helper()
	if !strings.HasPrefix(prompt, compressorVersion+"\n") {
		return false
	}
	var in DocumentInput
	if json.Unmarshal([]byte(body), &in) != nil || in.Kind != "full" || in.Previous == "" || in.Feedback != nil {
		t.Error("invalid final compressor request")
	}
	if strings.Contains(prompt, sceneCompressionPrompt) {
		modelResponse(w, `{"sections":[]}`)
	} else {
		modelResponse(w, `{"edits":[]}`)
	}
	return true
}

func TestFullEditorialCompressionWorkflow(t *testing.T) {
	const opening = "# Tolls\r\n\r\n## At the gate\r\n\r\n"
	const routine = "Nara asked to pay tomorrow. The keeper said no twice before Nara asked a third time."
	const bargain = `Vedo offered his ring for 3 nights. “Keep it safe,” Nara told the keeper. The keeper took the ring, not the money, and let them pass.`
	const ending = "\r\n \r\n## Across the water\r\n\r\nThey stopped at the broken bridge."
	const draft = opening + routine + " " + bargain + ending
	const compressed = opening + "The keeper refused deferred payment. " + bargain + ending
	const single = opening + routine + " " + bargain + " They stopped at the broken bridge."
	const freeform = routine + " " + bargain + " They stopped at the broken bridge."
	const clean = `{"verdict":"clean","findings":[]}`
	const privacy = `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"Remove private material.","verified":true,"citations":[]}]}`
	const pacing = `{"verdict":"minor","findings":[{"severity":"minor","code":"pacing","description":"Tighten repeated refusals.","verified":true,"citations":[]}]}`
	const noop = `{"sections":[]}`
	const transport = "drop connection"
	const duplicateFinish = `{"choices":[{"finish_reason":"length","FINISH_REASON":"stop","message":{"content":"{\"sections\":[]}"}}]}`
	const providerError = `{"error":{"message":"REJECTED_PROVIDER_TEXT"},"choices":[{"finish_reason":"stop","message":{"content":"{\"sections\":[]}"}}]}`
	encode := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	scene := encode(map[string]any{"sections": []map[string]any{{"id": 1, "body": "The keeper refused deferred payment. " + bargain}}})
	passage := encode(map[string]any{"edits": []map[string]string{{"before": routine, "after": "The keeper refused deferred payment."}}})
	for _, tc := range []struct {
		name, draft, first, rewrite, final, patch, review, state, want string
		cap                                                            int
	}{
		{"quiet negotiation", draft, clean, "", "", scene, clean, "accepted", compressed, 0},
		{"early clean after regular correction", strings.Replace(draft, "broken", "wooden", 1), pacing, `{"edits":[{"before":"wooden bridge","after":"broken bridge"}]}`, clean, scene, clean, "accepted", compressed, 2},
		{"clean no-op", draft, clean, "", "", noop, "", "accepted", draft, 2},
		{"long no-op", opening + strings.Repeat("Routine beat. ", 700) + ending, clean, "", "", noop, "", "accepted", opening + strings.Repeat("Routine beat. ", 700) + ending, 0},
		{"exhausted safety hold", draft, privacy, `{"edits":[]}`, privacy, scene, clean, "held", draft, 1},
		{"strict policy hold", draft, pacing, "", "", scene, clean, "held", draft, 0},
		{"warnings no-op", draft, pacing, "", "", noop, "", "accepted with warnings", draft, 0},
		{"warnings not exchanged", draft, pacing, "", "", scene, strings.Replace(pacing, "Tighten repeated refusals.", "Clarify the refusal.", 1), "accepted with warnings", draft, 0},
		{"warnings cleaned", draft, pacing, "", "", scene, clean, "accepted", compressed, 0},
		{"new safety finding rolls back", draft, clean, "", "", scene, privacy, "accepted", draft, 0},
		{"invalid rereview rolls back", draft, clean, "", "", scene, "REJECTED_REVIEW_TEXT", "accepted", draft, 0},
		{"invalid edits", draft, clean, "", "", `{"sections":[{"id":3,"body":"REJECTED_EDIT_TEXT"}]}`, "", "accepted", draft, 0},
		{"unsafe output", draft, clean, "", "", `{"sections":[{"id":1,"body":"synthetic-password-only"}]}`, "", "revising", draft, 0},
		{"uncertain compressor", draft, clean, "", "", transport, "", "revising", draft, 0},
		{"duplicate finish", draft, clean, "", "", duplicateFinish, "", "revising", draft, 0},
		{"provider error with choice", draft, clean, "", "", providerError, "", "revising", draft, 0},
		{"uncertain rereview", draft, clean, "", "", scene, transport, "revising", draft, 0},
		{"verdict save fails", draft, clean, "", "", scene, clean, "revising", draft, 0},
		{"missing valid normal review", draft, "REJECTED_REVIEW_TEXT", "", "", "", "", "held", draft, 0},
		{"one section", single, clean, "", "", passage, clean, "accepted", strings.Replace(single, routine, "The keeper refused deferred payment.", 1), 0},
		{"freeform", freeform, clean, "", "", passage, clean, "accepted", strings.Replace(freeform, routine, "The keeper refused deferred payment.", 1), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			observed := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(calls)
			}
			var a *App
			var r Run
			reviews := 0
			reviewed := tc.draft
			if tc.rewrite != "" && tc.final == clean {
				reviewed = draft
			}
			respond := func(w http.ResponseWriter, result string) {
				if result == duplicateFinish || result == providerError {
					_, _ = w.Write([]byte(result))
					return
				}
				if result == transport {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				modelResponse(w, result)
			}
			a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var payload struct {
					Model    string
					Messages []struct{ Content string }
					Format   map[string]string `json:"response_format"`
				}
				if json.NewDecoder(req.Body).Decode(&payload) != nil || len(payload.Messages) != 2 {
					t.Error("bad model request")
					return
				}
				prompt, data := payload.Messages[0].Content, payload.Messages[1].Content
				var in DocumentInput
				switch {
				case payload.Model == "evidence":
					var cues []SourceCue
					_ = json.Unmarshal([]byte(data), &cues)
					modelResponse(w, validEvidenceJSON(cues))
				case strings.HasPrefix(prompt, compressorVersion+"\n"):
					calls = append(calls, "compress")
					if json.Unmarshal([]byte(data), &in) != nil || in.Previous != reviewed || len(in.SourceCues) != 0 || len(in.Dialogue) != 0 || len(in.Evidence) != 1 || in.Feedback != nil || strings.Contains(data, "scene_plan") || payload.Model != "full-writer" || payload.Format["type"] != "json_object" {
						t.Error("compressor did not receive final reviewed copy and legacy ledger on pinned full writer")
					}
					stored, err := a.load(r.ID)
					d := findDoc(&stored, "full")
					if err != nil || d == nil || d.State != "revising" || d.Text != reviewed || len(d.Review) == 0 {
						t.Error("compressor reservation was not saved with prior verdict")
					}
					respond(w, tc.patch)
				case payload.Model == "reviewer":
					var v struct {
						Input     DocumentInput
						Candidate string
					}
					_ = json.Unmarshal([]byte(data), &v)
					if v.Input.Kind != "full" {
						modelResponse(w, clean)
						return
					}
					calls = append(calls, "review")
					reviews++
					if v.Input.Previous != "" || v.Input.Feedback != nil || len(v.Input.SourceCues) != 1 || len(v.Input.Evidence) != 1 || strings.Contains(prompt, fullCompressionPrompt) {
						t.Error("review was not independent and grounded")
					}
					if slices.Contains(calls, "compress") {
						stored, err := a.load(r.ID)
						d := findDoc(&stored, "full")
						if err != nil || d == nil || d.Text != reviewed || d.State != "revising" || stored.Approved {
							t.Error("tentative compression was not isolated from the durable prior copy")
						}
						want := compressed
						if tc.patch == passage {
							want = tc.want
						}
						if v.Candidate != want {
							t.Error("review did not receive changed candidate")
						}
						respond(w, tc.review)
					} else if reviews == 1 || tc.final == "" {
						respond(w, tc.first)
					} else {
						respond(w, tc.final)
					}
				default:
					_ = json.Unmarshal([]byte(data), &in)
					if in.Kind == "full" {
						if in.Previous == "" {
							calls = append(calls, "draft")
							modelResponse(w, tc.draft)
						} else {
							calls = append(calls, "rewrite")
							if payload.Model != "rewrite-writer" || !strings.Contains(prompt, editPrompt) {
								t.Error("regular rewrite did not use ordinary edits")
							}
							respond(w, tc.rewrite)
						}
						return
					}
					calls = append(calls, routeKind(in))
					if in.Backbone != tc.want || len(in.Dialogue) != 0 || len(in.SourceCues) != 0 || strings.Contains(prompt, fullCompressionPrompt) || strings.Contains(data, "scene_plan") {
						t.Error("derivative did not receive only the final accepted backbone and its own inputs")
					}
					if in.Style == "limerick" {
						modelResponse(w, "One\nTwo\nThree\nFour\nFive")
					} else if in.Kind == "teaser" {
						modelResponse(w, "The Bridge\n\nThe party reached a broken bridge.")
					} else {
						modelResponse(w, "The party reached the bridge.")
					}
				}
			}, 1)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			fullWriter, rewriteWriter := m.Writer, m.Writer
			fullWriter.Model, rewriteWriter.Model = "full-writer", "rewrite-writer"
			full := DocumentModels{MaxRewrites: &tc.cap, Writer: &fullWriter}
			if tc.cap > 0 {
				full.WriterEscalation = []WriterEscalation{{FromRewrite: 1, Route: rewriteWriter}}
			}
			if tc.name == "strict policy hold" {
				full.AcceptancePolicy = "hold"
			}
			m.Documents = map[string]DocumentModels{"full": full}
			b, err := toml.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			r.ModelRevision = hash(b)
			if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
				t.Fatal(err)
			}
			if tc.name == "verdict save fails" {
				if _, err := a.db.Exec(`CREATE TRIGGER reject_compression_verdict BEFORE INSERT ON events
					WHEN NEW.stage = 'verdict' AND json_extract(NEW.detail, '$.review.revision') = 2
					BEGIN SELECT RAISE(ABORT, 'synthetic checkpoint failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			r.Status = "ready"
			err = a.generate(&r)
			if (err != nil) != (tc.state == "revising") || err != nil && strings.Contains(err.Error(), "synthetic-password-only") {
				t.Fatalf("unexpected workflow error: %v (%v)", err, observed())
			}
			d := findDoc(&r, "full")
			used, revision := 0, 1
			wantCalls := []string{"draft", "review"}
			if tc.rewrite != "" {
				used, revision = 1, 2
				wantCalls = append(wantCalls, "rewrite", "review")
			}
			if tc.patch == "" {
				wantCalls = append(wantCalls, "review")
			} else {
				wantCalls = append(wantCalls, "compress")
			}
			if tc.review != "" {
				wantCalls = append(wantCalls, "review")
			}
			if tc.want != reviewed {
				revision++
			}
			if accepted(*d) {
				wantCalls = append(wantCalls, "snarky", "limerick", "campaign so far", "teaser")
			}
			if calls := observed(); !slices.Equal(calls, wantCalls) || d.Used != used || d.Revision != revision || len(d.History) != revision-1 || d.State != tc.state || d.Text != tc.want {
				t.Fatalf("calls %v (want %v), full %+v", calls, wantCalls, d)
			}
			if tc.want != reviewed && d.History[len(d.History)-1].Text != reviewed {
				t.Fatal("reviewed predecessor missing from history")
			}
			stored, loadErr := a.load(r.ID)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if err := a.generate(&stored); (err != nil) != (tc.state == "revising") || !slices.Equal(observed(), wantCalls) {
				t.Fatalf("resume replayed editorial work: %v %v", observed(), err)
			}
			events, err := a.events(0, 100)
			if err != nil {
				t.Fatal(err)
			}
			reservations, outcomes, usage, verdicts := 0, 0, 0, 0
			saved := findDoc(&stored, "full")
			if saved == nil || saved.Revision != revision || saved.State != tc.state || saved.Text != tc.want || (tc.patch != "" && len(saved.Review) == 0) {
				t.Fatalf("wrong saved full revision: %+v", saved)
			}
			for _, e := range events {
				if e.Run == r.ID && e.Review != nil && e.Review.Kind == "full" {
					verdicts++
					if e.Review.Revision > saved.Revision {
						t.Fatalf("verdict for unsaved revision: %+v", e.Review)
					}
					if tc.want != reviewed && e.Review.Revision == saved.Revision && (e.Stage != "verdict" || e.Review.State != saved.State || e.Review.Highest != "clean") {
						t.Fatalf("wrong compressed verdict: %+v", e.Review)
					}
				}
				if e.Stage == "scene compression" {
					if strings.Contains(e.Detail, "writer reserved") {
						reservations++
					} else if !strings.Contains(e.Detail, "review reserved") {
						outcomes++
					}
					if !strings.Contains(e.Detail, "words before=") || !strings.Contains(e.Detail, "after=") || !strings.Contains(e.Detail, "sections [") || strings.Contains(e.Detail, "REJECTED_") || strings.Contains(e.Detail, "synthetic-password-only") {
						t.Error("unsafe or incomplete activity")
					}
				}
				if e.Stage == "model usage" && strings.Contains(e.Detail, `"prompt_version":"compressor-v1"`) {
					usage++
				}
			}
			wantVerdicts := revision
			if tc.patch == "" {
				wantVerdicts = 0
			}
			if verdicts != wantVerdicts {
				t.Fatalf("structured full verdicts: got %d, want %d", verdicts, wantVerdicts)
			}
			wantActivity := 1
			if tc.patch == "" {
				wantActivity = 0
			}
			if reservations != wantActivity || outcomes != wantActivity || usage != wantActivity {
				t.Fatalf("activity %d/%d, usage %d", reservations, outcomes, usage)
			}
		})
	}
}
