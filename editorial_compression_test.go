// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestFullEditorialCompressionWorkflow(t *testing.T) {
	const title = "# Synthetic recap\r\n\r\n"
	const setup = "## The spillway\r\n\r\n"
	const detail = "Nara tried the jammed lever three times."
	const ending = "\r\n \r\n## The spillway\r\n\r\nNara and Vedo reached\r\nthe dam road."
	const original = title + setup + "Nara took the lever. " + detail + " Vedo found a bypass." + ending
	const replacement = `{"sections":[{"id":1,"body":"Nara found the lever jammed, but Vedo found a bypass."}]}`
	const compressed = title + setup + "Nara found the lever jammed, but Vedo found a bypass." + ending
	const clean = `{"verdict":"clean","findings":[]}`
	const compression = `{"severity":"minor","code":"scene_compression","description":"Section 1: collapse the repeated lever attempts into the jam; keep Vedo finding the bypass.","verified":true,"citations":[],"sections":[{"section":1,"passage":"` + detail + `","reason":"routine_sequence"}]}`
	const minor = `{"verdict":"minor","findings":[` + compression + `]}`
	const safety = `{"severity":"major","code":"privacy","description":"Remove private or unsafe material.","verified":true,"citations":[]}`
	const major = `{"verdict":"major","findings":[` + safety + `,` + compression + `]}`
	long := strings.Repeat("Story beat. ", 901)
	for _, tc := range []struct {
		name, draft, review, edit, rereview, want, state string
		compression, interrupted                         bool
	}{
		{"compress", original, minor, replacement, clean, compressed, "accepted", true, false},
		{"whole compression", original, minor, replacement, clean, compressed, "accepted", true, false},
		{"clean over plan", title + setup + long + ending, clean, "", "", title + setup + long + ending, "accepted", false, false},
		{"mixed prioritizes safety", original, major, `{"edits":[{"before":"Nara took the lever.","after":"Nara tested the lever."}]}`, clean, strings.Replace(original, "took", "tested", 1), "accepted", false, false},
		{"restore unselected fact despite length", title + setup + long + original[len(title+setup):], `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"Restore Synthetic beat 4.","verified":true,"citations":[]}]}`, `{"edits":[{"before":"Vedo found a bypass.","after":"Vedo found a bypass. Synthetic beat 4."}]}`, clean, title + setup + long + strings.Replace(original[len(title+setup):], "Vedo found a bypass.", "Vedo found a bypass. Synthetic beat 4.", 1), "accepted", false, false},
		{"out of scope", original, minor, `{"sections":[{"id":2,"body":"They departed."}]}`, "", original, "held", true, false},
		{"unsafe response", original, minor, `{"sections":[{"id":1,"body":"synthetic-password-only"}]}`, "", original, "revising", true, true},
		{"new safety finding holds at cap", original, minor, replacement, `{"verdict":"major","findings":[` + safety + `]}`, compressed, "held", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var a *App
			var r Run
			whole := tc.name == "whole compression"
			ev := syntheticOutlineEvidence(6)
			ledger := ev
			var cues, reviewCues []SourceCue
			var turns []dialogueTurn
			a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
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
				var review struct {
					Input     DocumentInput
					Candidate string
				}
				var in DocumentInput
				stage := ""
				switch {
				case strings.HasPrefix(prompt, outlineVersion+"\n"):
					stage = "plan"
					modelResponse(w, goodOutline)
				case payload.Model == "reviewer":
					stage = "review"
					if json.Unmarshal([]byte(data), &review) != nil || !reflect.DeepEqual(review.Input.SourceCues, reviewCues) || !reflect.DeepEqual(review.Input.Dialogue, turns) || !reflect.DeepEqual(review.Input.Evidence, ledger) || review.Input.Previous != "" || review.Input.Feedback != nil || strings.Contains(data, "scene_plan") || strings.Contains(prompt, "Synthetic full recap before/after") || strings.Contains(prompt, "Measured body word count") || !strings.Contains(prompt, fullReviewSectionsPrompt) {
						t.Error("independent review lost grounding or received writer controls")
					}
					want, result, revision := tc.draft, tc.review, 1
					if len(calls) == 4 {
						want, result, revision = tc.want, tc.rereview, 2
					}
					stored, err := a.load(r.ID)
					d := findDoc(&stored, "full")
					if err != nil || d == nil || d.Text != want || d.State != "in review" || d.Revision != revision || review.Candidate != want {
						t.Error("review did not get exact saved candidate", err)
					}
					modelResponse(w, result)
				default:
					if json.Unmarshal([]byte(data), &in) != nil || !reflect.DeepEqual(in.Evidence, ledger) || len(in.SourceCues) != 0 || !reflect.DeepEqual(in.Dialogue, turns) || (!whole && strings.Contains(data, "blue lantern")) {
						t.Error("writer lost its ledger or violated the dialogue boundary")
					}
					if in.Previous == "" {
						stage = "draft"
						if !strings.Contains(prompt, "Synthetic full recap before/after") || !strings.Contains(prompt, "one ## heading per planned scene") || !strings.Contains(data, "scene_plan") {
							t.Error("missing full draft editorial instructions")
						}
						modelResponse(w, tc.draft)
					} else {
						stage = "edit"
						if tc.edit == "" || in.Previous != tc.draft || payload.Format["type"] != "json_object" || strings.Contains(prompt, fullCompressionPrompt) != tc.compression || strings.Contains(prompt, editPrompt) == tc.compression || strings.Contains(data, sceneCompressionCode) != tc.compression || strings.Contains(data, "scene_plan") || strings.Contains(prompt, "Synthetic full recap before/after") {
							t.Error("wrong bounded edit mode or payload")
						}
						if tc.review == major && (in.Feedback == nil || len(in.Feedback.Findings) != 1 || in.Feedback.Findings[0].Code != "privacy") {
							t.Error("mixed review lost the protected correction")
						}
						modelResponse(w, tc.edit)
					}
				}
				calls = append(calls, stage)
			}, 7)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			cues, err = a.cues(r)
			if err != nil {
				t.Fatal(err)
			}
			reviewCues = cues
			if whole {
				data, err := runData(r)
				if err != nil {
					t.Fatal(err)
				}
				data.Analysis = &wholeAnalysis{Complete: true}
				setData(&r, data)
				// Distinct synthetic turns catch clipping, reordering and lost recap markers.
				for i := range cues {
					cues[i].Text += fmt.Sprintf(" Synthetic turn %d.", i+1)
				}
				turns = dialogue(cues)
				turns[0].Recap = true
				ledger, reviewCues = compactEvidence(ev), nil
			}
			r.Documents = []Document{{Kind: "full", State: "drafting", Max: 1}}
			d := &r.Documents[0]
			if err := a.writeAndReview(&r, d, m, cues, ev, ""); (err != nil) != tc.interrupted || err != nil && strings.Contains(err.Error(), "synthetic-password-only") {
				t.Fatalf("unexpected workflow error: %v", err)
			}
			wantCalls := []string{"plan", "draft", "review"}
			if tc.edit != "" {
				wantCalls = append(wantCalls, "edit")
			}
			revs := 1
			if tc.rereview != "" {
				wantCalls = append(wantCalls, "review")
				revs++
			}
			if !reflect.DeepEqual(calls, wantCalls) || d.Text != tc.want || d.State != tc.state || d.Revision != revs || len(d.History) != revs-1 || d.Used != len(wantCalls)-3-(revs-1) {
				t.Fatalf("unexpected calls %v or state %s, revision %d, rewrite %d", calls, d.State, d.Revision, d.Used)
			}
			if revs == 2 && d.History[0].Text != tc.draft || revs == 1 && tc.edit != "" && len(d.Review) == 0 {
				t.Fatal("prior candidate or verdict not retained")
			}
			events, err := a.events(0, 100)
			if err != nil {
				t.Fatal(err)
			}
			var metrics, audits int
			for _, e := range events {
				switch e.Stage {
				case "scene compression":
					audits++
					if !strings.Contains(e.Detail, "sections [1]") {
						t.Fatal("missing compression audit scope")
					}
				case "full draft metrics":
					metrics++
					if !strings.Contains(e.Detail, fmt.Sprintf(`"revision":%d`, metrics)) || !strings.Contains(e.Detail, `"section_mismatch":false`) || !strings.Contains(e.Detail, `"section":1,"words":`) || !strings.Contains(e.Detail, `"target_words":380`) || strings.Contains(e.Detail, "Nara") {
						t.Fatalf("unexpected diagnostics: %s", e.Detail)
					}
				}
			}
			if metrics != revs || (audits == 1) != tc.compression {
				t.Fatalf("missing or extra metrics/audit: %d/%d", metrics, audits)
			}
		})
	}
}
