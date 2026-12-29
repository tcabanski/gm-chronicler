// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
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

func TestCompressionFindingVocabularyMatchesPrompt(t *testing.T) {
	_, tail, ok := strings.Cut(fullComparisonPrompt, "using a reason code ")
	listed, _, end := strings.Cut(tail, ".")
	if !ok || !end {
		t.Fatal("comparison prompt lacks its major finding vocabulary")
	}
	codes := strings.Split(strings.ReplaceAll(listed, " or ", ", "), ", ")
	for _, spec := range findingCodes {
		if slices.Contains(codes, string(spec.code)) != (spec.comparison && spec.code != findingStyle) {
			t.Fatalf("comparison prompt and validation disagree on %q", spec.code)
		}
	}
	for _, code := range codes {
		if _, allowed := FindingCode(code).classification(true); !allowed {
			t.Fatalf("comparison prompt advertises an unsupported code %q", code)
		}
	}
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
	beats := []string{"We reach the gate.", "Can I pay tomorrow?", "No. Not tomorrow.", "Take my ring for 3 nights.", "Keep it safe.", "They stop at the broken bridge."}
	const clean = `{"verdict":"clean","findings":[]}`
	const privacy = `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"Remove private material.","verified":true,"citations":[]}]}`
	const pacing = `{"verdict":"minor","findings":[{"severity":"minor","code":"writing","description":"Tighten repeated refusals.","verified":true,"citations":[]}]}`
	const warnings = `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Clarify the terms of the offer.","verified":true,"citations":[{"cue":4}]},{"severity":"minor","code":"writing","description":"Tighten the ending.","verified":false,"citations":[]}]}`
	const suggestion = `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"REJECTED_STYLE_TEXT","verified":true,"citations":[]}]}`
	material := func(code string) string {
		return `{"verdict":"major","findings":[{"severity":"major","code":"` + code + `","description":"REJECTED_MATERIAL_TEXT","verified":true,"citations":[]}]}`
	}
	const bridgeFix = `{"edits":[{"before":"wooden bridge","after":"broken bridge"}]}`
	const noop = `{"sections":[]}`
	const transport = "drop connection"
	const duplicateFinish = `{"choices":[{"finish_reason":"length","FINISH_REASON":"stop","message":{"content":"{\"sections\":[]}"}}]}`
	const providerError = `{"error":{"message":"REJECTED_PROVIDER_TEXT"},"choices":[{"finish_reason":"stop","message":{"content":"{\"sections\":[]}"}}]}`
	encode := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	scene := encode(map[string]any{"sections": []map[string]any{{"id": 1, "body": "The keeper refused deferred payment. " + bargain}}})
	lostBargain := strings.Replace(scene, bargain, "They passed through the gate.", 1)
	wrongSpeaker := strings.Replace(scene, "Vedo offered", "Nara offered", 1)
	passage := encode(map[string]any{"edits": []map[string]string{{"before": routine, "after": "The keeper refused deferred payment."}}})
	for _, tc := range []struct {
		name, draft, first, rewrite, final, patch, review, state, want string
		cap                                                            int
	}{
		{"quiet negotiation", draft, clean, "", "", scene, suggestion, "accepted", compressed, 0},
		{"material loss rolls back", draft, clean, "", "", lostBargain, material("omission"), "accepted", draft, 0},
		{"wrong attribution rolls back", draft, clean, "", "", wrongSpeaker, material("agency"), "accepted", draft, 0},
		{"early clean after regular correction", strings.Replace(draft, "broken", "wooden", 1), pacing, bridgeFix, clean, scene, clean, "accepted", compressed, 2},
		{"clean no-op", draft, clean, "", "", noop, "", "accepted", draft, 2},
		{"long no-op", opening + strings.Repeat("Routine beat. ", 700) + ending, clean, "", "", noop, "", "accepted", opening + strings.Repeat("Routine beat. ", 700) + ending, 0},
		{"exhausted safety hold", draft, privacy, `{"edits":[]}`, privacy, scene, clean, "held", draft, 3},
		{"strict policy hold", draft, pacing, "", "", scene, clean, "held", draft, 0},
		{"warnings no-op", draft, pacing, "", "", noop, "", "accepted with warnings", draft, 0},
		{"clean comparison preserves warnings", draft, pacing, "", "", scene, clean, "accepted with warnings", compressed, 0},
		{"warnings not exchanged", draft, pacing, "", "", scene, strings.Replace(pacing, "Tighten repeated refusals.", "Clarify the refusal.", 1), "accepted with warnings", draft, 0},
		{"adoption preserves full warnings after rewrite", strings.Replace(draft, "broken", "wooden", 1), pacing, bridgeFix, warnings, scene, suggestion, "accepted with warnings", compressed, 1},
		{"material loss preserves warnings and original", draft, warnings, "", "", lostBargain, material("omission"), "accepted with warnings", draft, 0},
		{"format warning blocks adoption", draft, material("format"), "", "", scene, clean, "accepted with warnings", draft, 0},
		{"new safety finding rolls back", draft, clean, "", "", scene, material("safety"), "accepted", draft, 0},
		{"invalid comparison rolls back", draft, clean, "", "", scene, "REJECTED_REVIEW_TEXT", "accepted", draft, 0},
		{"compound comparison code rolls back", draft, clean, "", "", scene, strings.Replace(suggestion, `"code":"style"`, `"code":"style+omission"`, 1), "accepted", draft, 0},
		{"inconsistent comparison", draft, clean, "", "", scene, strings.Replace(material("omission"), `"verdict":"major"`, `"verdict":"clean"`, 1), "accepted", draft, 0},
		{"unsafe comparison", draft, clean, "", "", scene, strings.Replace(suggestion, "REJECTED_STYLE_TEXT", "synthetic-password-only", 1), "revising", draft, 0},
		{"invalid edits", draft, clean, "", "", `{"sections":[{"id":3,"body":"REJECTED_EDIT_TEXT"}]}`, "", "accepted", draft, 0},
		{"unsafe output", draft, clean, "", "", `{"sections":[{"id":1,"body":"synthetic-password-only"}]}`, "", "revising", draft, 0},
		{"uncertain compressor", draft, clean, "", "", transport, "", "revising", draft, 0},
		{"duplicate finish", draft, clean, "", "", duplicateFinish, "", "revising", draft, 0},
		{"provider error with choice", draft, clean, "", "", providerError, "", "revising", draft, 0},
		{"uncertain comparison", draft, clean, "", "", scene, transport, "revising", draft, 0},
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
			if tc.rewrite == bridgeFix {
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
					var evidence Evidence
					for _, cue := range cues {
						evidence.Coverage = append(evidence.Coverage, CueCoverage{cue.Number, "evidence"})
						evidence.Facts = append(evidence.Facts, EvidenceFact{cue.Speaker + ": " + cue.Text, []Citation{{cue.Number, cue.Text}}})
					}
					modelResponse(w, encode(evidence))
				case strings.HasPrefix(prompt, compressorVersion+"\n"):
					calls = append(calls, "compress")
					if json.Unmarshal([]byte(data), &in) != nil || in.Previous != reviewed || len(in.SourceCues) != 0 || len(in.Dialogue) != 0 || len(in.Evidence) != 1 || in.Feedback != nil || strings.Contains(data, "scene_plan") || !strings.Contains(prompt, "900–1100 body words") || !strings.Contains(prompt, recapNarrationPrompt) || strings.Contains(prompt, recapReviewPrompt) || payload.Model != "full-writer" || payload.Format["type"] != "json_object" {
						t.Error("compressor did not receive final reviewed copy and legacy ledger on pinned full writer")
					}
					stored, err := a.load(r.ID)
					d := findDoc(&stored, "full")
					if err != nil || d == nil || d.State != "revising" || d.Text != reviewed || len(d.Review) == 0 {
						t.Error("compressor reservation was not saved with prior verdict")
					}
					respond(w, tc.patch)
				case strings.HasPrefix(prompt, fullComparisonVersion+"\n"):
					calls = append(calls, "compare")
					var v compressionComparison
					want := compressed
					switch tc.patch {
					case passage:
						want = tc.want
					case lostBargain:
						want = strings.Replace(compressed, bargain, "They passed through the gate.", 1)
					case wrongSpeaker:
						want = strings.Replace(compressed, "Vedo offered", "Nara offered", 1)
					}
					if json.Unmarshal([]byte(data), &v) != nil || v.Original != reviewed || v.Compressed != want || v.Input.Previous != "" || v.Input.Feedback != nil || len(v.Input.SourceCues) != 6 || v.Input.SourceCues[5].Text != beats[5] || len(v.Input.Evidence) != 1 || len(v.Input.Evidence[0].Facts) != 6 || payload.Model != "full-reviewer" || payload.Format["type"] != "json_object" || strings.Contains(prompt, reviewPrompt) || strings.Contains(prompt, fullReviewDetailPrompt) || !strings.Contains(prompt, fullComparisonPrompt) || !strings.Contains(prompt, recapNarrationPrompt) || !strings.Contains(prompt, "Reject NEW meaningful attribution damage or introduced narrator address") || strings.Contains(prompt, recapReviewPrompt) {
						t.Error("comparison missing both complete copies, isolated evidence, or comparison-only rubric")
					}
					stored, err := a.load(r.ID)
					d := findDoc(&stored, "full")
					if err != nil || d == nil || d.Text != reviewed || d.State != "revising" || stored.Approved {
						t.Error("tentative compression not isolated from durable prior copy")
					}
					respond(w, tc.review)
				case fixtureSelectLimerick(w, prompt):
				case payload.Model == "reviewer" || payload.Model == "full-reviewer":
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
					if v.Input.Previous != "" || v.Input.Feedback != nil || len(v.Input.SourceCues) != 6 || len(v.Input.Evidence) != 1 || strings.Contains(prompt, fullCompressionPrompt) || v.Candidate == "" || strings.Contains(data, "original_reviewed") {
						t.Error("ordinary review was not independent and grounded")
					}
					if reviews == 1 || tc.final == "" {
						respond(w, tc.first)
					} else {
						respond(w, tc.final)
					}
				default:
					_ = json.Unmarshal([]byte(data), &in)
					if in.Kind == "full" {
						if in.Previous == "" {
							calls = append(calls, "draft")
							if len(in.SourceCues) != 0 || len(in.Dialogue) != 0 || len(in.Evidence) != 1 || len(in.Evidence[0].Facts) != 6 || strings.Contains(data, "scene_plan") || !strings.Contains(prompt, fullDraftPrompt) || !strings.Contains(prompt, "900–1100 body words") {
								t.Error("legacy full writer did not draft directly from all frozen facts")
							}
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
			}, len(beats))
			var source strings.Builder
			for i, beat := range beats {
				speakers := [...]string{"Nara", "Nara", "Keeper", "Vedo", "Nara", "GM"}
				fmt.Fprintf(&source, "%d\n00:00:00,000 --> 00:00:01,000\n%s: %s\n\n", i+1, speakers[i], beat)
			}
			if err := os.WriteFile(a.archivePath(r), []byte(source.String()), 0600); err != nil {
				t.Fatal(err)
			}
			data, _ := runData(r)
			data.SourceHash = hash([]byte(source.String()))
			setData(&r, data)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			fullWriter, rewriteWriter := m.Writer, m.Writer
			fullWriter.Model, rewriteWriter.Model = "full-writer", "rewrite-writer"
			fullReviewer := m.Reviewer
			fullReviewer.Model = "full-reviewer"
			full := DocumentModels{MaxRewrites: &tc.cap, Writer: &fullWriter, Reviewer: &fullReviewer}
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
				used = 1
				if tc.name == "exhausted safety hold" {
					used = tc.cap
					for range used {
						wantCalls = append(wantCalls, "rewrite")
					}
				} else {
					revision++
					wantCalls = append(wantCalls, "rewrite", "review")
				}
			}
			if tc.patch == "" {
				wantCalls = append(wantCalls, "review")
				if tc.name == "missing valid normal review" {
					wantCalls = append(wantCalls, "review")
				}
			} else {
				wantCalls = append(wantCalls, "compress")
			}
			if tc.review != "" {
				wantCalls = append(wantCalls, "compare")
			}
			if tc.want != reviewed {
				revision++
			}
			if accepted(*d) {
				wantCalls = append(wantCalls, "snarky", "limerick", "limerick", "limerick", "campaign so far", "teaser")
			}
			if calls := observed(); !slices.Equal(calls, wantCalls) || d.Max != tc.cap || d.Used != used || d.Revision != revision || len(d.History) != revision-1 || d.State != tc.state || d.Text != tc.want {
				t.Fatalf("calls %v (want %v), full %+v", calls, wantCalls, d)
			}
			adopted := tc.want != reviewed
			if adopted && (d.History[len(d.History)-1].Text != reviewed || d.History[len(d.History)-1].State != d.State) {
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
			reservations, outcomes, usage, comparisons, verdicts := 0, 0, 0, 0, 0
			saved := findDoc(&stored, "full")
			if saved == nil || saved.Revision != revision || saved.State != tc.state || saved.Text != tc.want || saved.Used != used || saved.Max != tc.cap || (tc.patch != "" && len(saved.Review) == 0) || stored.Approved || len(stored.Receipts) != 0 {
				t.Fatalf("wrong saved full revision, rewrite budget, or release state: %+v", saved)
			}
			var savedReview, decision Review
			_ = json.Unmarshal(saved.Review, &savedReview)
			_ = json.Unmarshal([]byte(tc.review), &decision)
			wantAdoption := ""
			if adopted {
				wantAdoption = "compressed adopted: " + decision.Verdict
			}
			if adopted && saved.State == "accepted" {
				if savedReview.Verdict != decision.Verdict || strings.Contains(string(saved.Review), "REJECTED_") {
					t.Fatal("adopted copy was saved without its matching safe verdict")
				}
			} else if tc.patch != "" {
				ordinary := tc.first
				if tc.final != "" {
					ordinary = tc.final
				}
				var expected Review
				_ = json.Unmarshal([]byte(ordinary), &expected)
				for i := range expected.Findings {
					for j := range expected.Findings[i].Citations {
						citation := &expected.Findings[i].Citations[j]
						if citation.Quote == "" && citation.Cue >= 1 && citation.Cue <= len(beats) {
							citation.Quote = beats[citation.Cue-1]
						}
					}
				}
				if tc.name == "exhausted safety hold" {
					expected.Findings[0].Description = "Remove private or unsafe material; retain only player-visible facts."
				}
				if !reflect.DeepEqual(savedReview, expected) {
					t.Fatalf("original verdict or warnings changed: %+v", savedReview)
				}
				if saved.State == "accepted with warnings" {
					var findings []string
					for _, f := range expected.Findings {
						findings = append(findings, f.Severity+" / "+string(f.Code)+": "+f.Description)
					}
					if !slices.Equal(saved.Findings, findings) {
						t.Fatal("unresolved findings were lost")
					}
				}
			}
			for _, e := range events {
				if e.Run == r.ID && e.Review != nil && e.Review.Kind == "full" {
					verdicts++
					if e.Review.Revision > saved.Revision {
						t.Fatalf("verdict for unsaved revision: %+v", e.Review)
					}
					if adopted && e.Review.Revision == saved.Revision && (e.Stage != "verdict" || e.Review.State != saved.State || e.Review.Highest != savedReview.Verdict || len(e.Review.Findings) != len(savedReview.Findings)) {
						t.Fatalf("wrong compressed verdict: %+v", e.Review)
					}
				}
				if e.Stage == "scene compression" {
					if strings.Contains(e.Detail, "writer reserved") {
						reservations++
					} else if !strings.Contains(e.Detail, "comparison reserved") {
						outcomes++
						if adopted && !strings.Contains(e.Detail, wantAdoption+";") {
							t.Error("adoption did not record the independent comparison category")
						}
					}
					if !strings.Contains(e.Detail, "words before=") || !strings.Contains(e.Detail, "after=") || !strings.Contains(e.Detail, "sections [") || strings.Contains(e.Detail, "REJECTED_") || strings.Contains(e.Detail, "synthetic-password-only") {
						t.Error("unsafe or incomplete activity")
					}
				}
				if e.Stage == "model usage" && strings.Contains(e.Detail, `"prompt_version":"compressor-v2"`) {
					usage++
				}
				if e.Stage == "model usage" && strings.Contains(e.Detail, `"prompt_version":"`+fullComparisonVersion+`"`) {
					comparisons++
				}
				if e.Stage == "outline" || e.Stage == "full outline" || strings.Contains(e.Detail, "REJECTED_STYLE_TEXT") || strings.Contains(e.Detail, "REJECTED_MATERIAL_TEXT") {
					t.Error("unexpected planning or raw comparison text in Activity")
				}
			}
			if (comparisons == 1) != (tc.review != "") || comparisons > 1 {
				t.Fatal("wrong comparison usage count", comparisons)
			}
			wantVerdicts := revision
			if tc.name == "exhausted safety hold" {
				wantVerdicts++ // The held verdict is finalized on the original revision.
			}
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
