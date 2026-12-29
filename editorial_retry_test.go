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

func pinEditorialRetryModels(t *testing.T, a *App, r *Run, m *Models) {
	t.Helper()
	b, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r.ModelRevision = hash(b)
	if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
		t.Fatal(err)
	}
}

func TestWholeSessionTargetedRetry(t *testing.T) {
	for _, tc := range []struct {
		name, kind, source, draft, anchor, fix, firstEdit, policy, code, wantState string
		cap, writes, reviews                                                       int
	}{
		{"recap retries rejected patch", "full", "The pump restarted.", "They shut off the pump.", "shut off", "restarted", `{"edits":[{"before":"pump","after":"machine"},{"before":"UNMATCHED_PRIVATE_TEXT","after":"discard"}]}`, "hold", "fact", "accepted", 3, 3, 2},
		{"variant retries no-op", "snarky", "The parcel arrived empty.", "The parcel contained a brick.", "contained a brick", "arrived empty", `{"edits":[]}`, "hold", "fact", "accepted", 2, 3, 2},
		{"chronicle uses true verdict at cap", "campaign so far", "The ferry crossed the inlet.", "The ferry crossed the lake.", "lake", "inlet", `{"edits":[{"before":"lake","after":"lake"}]}`, "accept_with_warnings", "fact", "accepted with warnings", 1, 2, 1},
		{"strict hold skips compression", "full", "The gauge registered pressure.", "The gauge was flat.", "flat", "active", `{"edits":[]}`, "hold", "fact", "held", 2, 3, 1},
		{"protected hold skips compression", "full", "The doors closed.", "The doors stayed open.", "stayed open", "closed", `{"edits":[{"before":"UNMATCHED_PRIVATE_TEXT","after":"discard"}]}`, "accept_with_warnings", "privacy", "held", 2, 3, 1},
		{"operator rejection does not retry", "snarky", "The towline snapped.", "The towline held.", "held", "snapped", `{"edits":[{"before":"UNMATCHED_PRIVATE_TEXT","after":"discard"}]}`, "accept_with_warnings", "fact", "held", 2, 2, 1},
		{"operator no-op does not accept at cap", "dramatic", "The generator stalled.", "The generator started.", "started", "stalled", `{"edits":[]}`, "accept_with_warnings", "fact", "held", 1, 2, 1},
		{"unknown transport locks candidate", "full", "The valve leaked.", "The valve sealed.", "sealed", "leaked", "", "accept_with_warnings", "fact", "revising", 2, 2, 1},
		{"invalid review cannot authorize a rewrite", "full", "The meter stopped.", "The meter ran.", "", "", "", "accept_with_warnings", "invalid", "held", 2, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const direction = "Fix the outcome explicitly."
			const clean = `{"verdict":"clean","findings":[]}`
			const private = "UNMATCHED_PRIVATE_TEXT"
			operator := strings.HasPrefix(tc.name, "operator")
			fixed := strings.Replace(tc.draft, tc.anchor, tc.fix, 1)
			finding := fmt.Sprintf(`{"verdict":"major","findings":[{"severity":"major","code":%q,"description":"Correct the outcome.","verified":true,"citations":[{"cue":1,"quote":%q}]}]}`, tc.code, tc.source)
			reason := "unchanged candidate"
			if strings.Contains(tc.firstEdit, private) {
				reason = "writer edit anchor unmatched"
			}
			if tc.code == "privacy" {
				finding = strings.Replace(finding, "Correct the outcome.", private, 1)
			}
			var a *App
			var r Run
			var mu sync.Mutex
			var before Document
			writes, reviews, compressors := 0, 0, 0
			a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var call struct {
					Model    string
					Messages []struct{ Content string }
				}
				if json.NewDecoder(req.Body).Decode(&call) != nil || len(call.Messages) != 2 {
					t.Error("invalid model request")
					return
				}
				prompt, payload := call.Messages[0].Content, call.Messages[1].Content
				if strings.Contains(prompt+payload, private) {
					t.Error("private provider text leaked into request")
				}
				if compressionNoop(t, w, prompt, payload) {
					compressors++
					return
				}
				if fixtureSelectLimerick(w, prompt) {
					return
				}
				if strings.HasPrefix(prompt, outlineVersion+"\n") {
					modelResponse(w, fixtureOutlineResponse(t, payload))
					return
				}
				if strings.HasPrefix(prompt, outlineReviewVersion) {
					modelResponse(w, clean)
					return
				}
				if call.Model == "reviewer" {
					var in struct {
						Input     DocumentInput
						Candidate string
					}
					if json.Unmarshal([]byte(payload), &in) != nil || in.Input.Previous != "" || in.Input.Feedback != nil || strings.Contains(prompt, "previous edit left") {
						t.Error("review not independent")
					}
					if routeKind(in.Input) != tc.kind {
						modelResponse(w, clean)
						return
					}
					reviews++
					if len(in.Input.Dialogue) != 1 || in.Input.Dialogue[0].Text != tc.source {
						t.Error("review missing original dialogue")
					}
					if tc.code == "invalid" {
						if in.Candidate != tc.draft {
							t.Error("review recovery changed candidate")
						}
						modelResponse(w, `{"verdict":"major","findings":[]}`)
						return
					}
					if reviews == 1 && in.Candidate == tc.draft {
						modelResponse(w, finding)
						return
					}
					if in.Candidate != fixed {
						t.Error("reviewed unchanged or unexpected candidate")
					}
					modelResponse(w, clean)
					return
				}
				var in DocumentInput
				if call.Model != "writer" || json.Unmarshal([]byte(payload), &in) != nil {
					t.Error("unexpected model call", call.Model)
					return
				}
				if routeKind(in) != tc.kind {
					if tc.wantState != "accepted" {
						t.Error("held draft triggered dependent writer")
					}
					if in.Style == "limerick" {
						modelResponse(w, "A\nB\nC\nD\nE")
					} else {
						modelResponse(w, "Heading\n\nA synthetic invitation.")
					}
					return
				}
				writes++
				if writes == 1 {
					modelResponse(w, tc.draft)
					return
				}
				stored, err := a.load(r.ID)
				if err != nil {
					t.Error(err)
					return
				}
				d := findDoc(&stored, tc.kind)
				if d == nil || d.State != "revising" || d.Used != writes-1 || d.Text != tc.draft || d.Revision != 1 || !strings.Contains(string(d.Review), `"verdict":"major"`) || len(d.History) != 0 || in.Previous != tc.draft {
					t.Error("targeted edit lost the durably reserved reviewed draft", d)
					return
				}
				if tc.code == "privacy" {
					if in.Feedback != nil || !strings.Contains(prompt, "retain only player-visible facts") {
						t.Error("protected feedback was not replaced with generic guidance")
					}
				} else if in.Feedback == nil || in.Feedback.Verdict != "major" || len(in.Feedback.Findings) != 1 || len(in.Feedback.Findings[0].Citations) != 0 {
					t.Error("ordinary writer feedback lost or exposed source quotes")
				}
				if writes == 2 {
					before = *d
					if operator && !strings.Contains(payload, direction) {
						t.Error("operator direction missing")
					}
					if tc.firstEdit == "" {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = conn.Close()
						return
					}
					modelResponse(w, tc.firstEdit)
					return
				}
				if !reflect.DeepEqual(d.Review, before.Review) || !slices.Equal(d.Findings, before.Findings) {
					t.Error("retry replaced the prior verdict or findings")
				}
				events, err := a.events(0, 1000)
				if err != nil || !slices.ContainsFunc(events, func(e Event) bool {
					return e.Stage == "rewrite" && strings.Contains(e.Detail, reason) && strings.Contains(e.Detail, "rewrite 2 reserved")
				}) {
					t.Error("retry had no durable diagnostic reservation")
				}
				if !strings.Contains(prompt, "exact") || !strings.Contains(prompt, "previous edit left") || strings.Contains(payload, reason) {
					t.Error("retry lacks writer-only diagnostic")
				}
				if tc.wantState != "accepted" {
					modelResponse(w, `{"edits":[]}`)
					return
				}
				modelResponse(w, fmt.Sprintf(`{"edits":[{"before":%q,"after":%q}]}`, tc.anchor, tc.fix))
			}, 1)
			r.Number, r.Status = 12, "ready"
			data, _ := runData(r)
			source := []byte("1\n00:00:00,000 --> 00:00:01,000\nSpeaker: " + tc.source + "\n")
			if err := os.WriteFile(a.archivePath(r), source, 0600); err != nil {
				t.Fatal(err)
			}
			data.SourceHash = hash(source)
			setData(&r, data)
			cues, err := a.cues(r)
			if err != nil || len(cues) != 1 {
				t.Fatal(cues, err)
			}
			data.Analysis = &wholeAnalysis{
				Complete: true, ResearchReady: true, CueHash: analysisCueHash(cues),
				VerifiedRanges: []analysisBatch{{Range: analysisCueRange{1, 1}, Verified: &analysisResult{}, Correction: &analysisVerification{}}},
			}
			evidence := []Evidence{{Coverage: []CueCoverage{{1, "evidence"}}, Facts: []EvidenceFact{{tc.source, []Citation{{1, tc.source}}}}}}
			data.Evidence, _ = json.Marshal(evidence)
			setData(&r, data)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			m.Documents = map[string]DocumentModels{tc.kind: {AcceptancePolicy: tc.policy}}
			if tc.kind == "full" {
				m.Verifier = &m.Reviewer
				m.Documents[tc.kind] = DocumentModels{AcceptancePolicy: tc.policy, MaxRewrites: &tc.cap}
				pinEditorialRetryModels(t, a, &r, m)
				err = a.generate(&r)
			} else {
				if tc.kind != "full" {
					r.Documents = append(r.Documents, Document{Kind: "full", Text: tc.source, State: "accepted"})
				}
				r.Documents = append(r.Documents, Document{Kind: tc.kind, State: "drafting", Max: tc.cap})
				d := findDoc(&r, tc.kind)
				if operator {
					d.Max = 0
					m.Documents[tc.kind] = DocumentModels{AcceptancePolicy: "hold"}
				}
				err = a.writeAndReview(&r, d, m, cues, evidence, "")
				if operator && err == nil {
					d.Used, d.Max, d.State = 1, tc.cap, "revising"
					m.Documents[tc.kind] = DocumentModels{AcceptancePolicy: tc.policy}
					pinEditorialRetryModels(t, a, &r, m)
					if err = a.checkpoint(&r, "rewrite", "Operator rewrite reserved"); err != nil {
						t.Fatal(err)
					}
					err = a.documentWork(&r, "rewrite", Action{Kind: tc.kind, Reason: direction})
				}
			}
			if (err != nil) != (tc.wantState == "revising") || (err != nil && !strings.Contains(err.Error(), "transport failure")) {
				t.Fatalf("unexpected workflow error: %v", err)
			}
			d := findDoc(&r, tc.kind)
			wantCompressors := 0
			if tc.kind == "full" && tc.wantState == "accepted" {
				wantCompressors = 1
				if !allAccepted(r) {
					t.Fatal("accepted recap did not unblock dependent formats")
				}
			}
			// A disconnected request can return before the mock handler exits.
			mu.Lock()
			defer mu.Unlock()
			if writes != tc.writes || reviews != tc.reviews || compressors != wantCompressors || d == nil || d.Max != tc.cap || d.State != tc.wantState || d.Used != tc.writes-1 || r.Approved || len(r.Receipts) != 0 {
				t.Fatalf("unexpected editorial result: writers=%d reviews=%d compressors=%d document=%+v", writes, reviews, compressors, d)
			}
			stored, err := a.load(r.ID)
			if err != nil || !reflect.DeepEqual(d, findDoc(&stored, tc.kind)) {
				t.Fatal("candidate outcome was not saved", err)
			}
			if tc.wantState == "accepted" {
				if d.Text != fixed || d.Revision != 2 || len(d.History) != 1 || d.History[0].Text != tc.draft {
					t.Fatal("changed draft not saved after fresh review", d)
				}
			} else if d.Text != tc.draft || d.Revision != 1 || len(d.History) != 0 {
				t.Fatal("unchanged edit mutated the draft", d)
			} else if tc.code == "invalid" {
				if len(d.Review) != 0 || len(d.Findings) == 0 {
					t.Fatal("invalid review became a verdict or lost its diagnostic", d)
				}
			} else if !reflect.DeepEqual(d.Review, before.Review) || !slices.Equal(d.Findings, before.Findings) {
				t.Fatal("unchanged edit mutated the saved review", d)
			}
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			var last *EventReview
			for _, e := range events {
				if strings.Contains(e.Detail, private) || e.Detail == "" {
					t.Fatal("unsafe or empty event", e.Stage)
				}
				if e.Review != nil && e.Review.Kind == tc.kind {
					last = e.Review
				}
			}
			var verdict Review
			if tc.code == "invalid" {
				if last != nil {
					t.Fatal("invalid review emitted a structured verdict", last)
				}
			} else if tc.wantState != "revising" && (json.Unmarshal(d.Review, &verdict) != nil || last == nil || last.State != d.State || last.Revision != d.Revision || last.Highest != verdict.Verdict) {
				t.Fatalf("inconsistent final SSE verdict: %+v", last)
			}
		})
	}
}
