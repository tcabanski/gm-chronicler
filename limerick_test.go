// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func fixtureSelectLimerick(w http.ResponseWriter, prompt string) bool {
	if !strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
		return false
	}
	modelResponse(w, `{"winner":1}`)
	return true
}

func stanzaPatch(before, after string) string {
	b, _ := json.Marshal(map[string]any{"edits": []map[string]string{{"before": before, "after": after}}})
	return string(b)
}

func TestLimerickAdvisory(t *testing.T) {
	for _, code := range []string{"meter", "rhyme", "rhythm", "wording", "voice", "humor", "humour", "pacing", "cadence"} {
		for _, tc := range []struct {
			name, severity string
			verified       bool
			citations      []Citation
			want           bool
		}{
			{name: "verified uncited minor", severity: "minor", verified: true, want: true},
			{name: "major", severity: "major", verified: true},
			{name: "suggestion", severity: "suggestion", verified: true},
			{name: "unverified", severity: "minor"},
			{name: "evidence-linked", severity: "minor", verified: true, citations: []Citation{{Cue: 1, Quote: "We leave."}}},
		} {
			t.Run(code+"/"+tc.name, func(t *testing.T) {
				f := ReviewFinding{Code: code, Severity: tc.severity, Verified: tc.verified, Citations: tc.citations}
				if got := limerickAdvisory(f); got != tc.want {
					t.Fatalf("limerickAdvisory = %t, want %t", got, tc.want)
				}
			})
		}
	}
}

func TestGenerateLimerickSelection(t *testing.T) {
	const full = "The party left with the blue lantern."
	const stanza = "They gathered their things by the gate\nAnd stole the lamp as their freight\nWith one final look\nAt the lamp that they took\nThey left with their light and their fate"
	const other = "The road\nOut\nWas\nLit\nBlue"
	const winner = stanza + "\n \n" + other
	fixedStanza := strings.Replace(stanza, "stole the lamp", "took their lamp", 1)
	fixed := fixedStanza + "\n \n" + other
	const loser = "LOSING_DRAFT\nB\nC\nD\nE"
	const malformed = "# MALFORMED_DRAFT\nB\nC\nD\nE"
	const awkward = `{"verdict":"minor","findings":[{"severity":"minor","code":"style","description":"Fix the awkward rhyme in the first stanza.","verified":true,"citations":[]}]}`
	meter := strings.Replace(awkward, `"code":"style"`, `"code":"meter"`, 1)
	const factual = `{"severity":"major","code":"accuracy","description":"Remove the invented theft.","verified":true,"citations":[]}`
	const style = `{"severity":"suggestion","code":"style","description":"Optional smoother rhyme.","verified":true,"citations":[]}`
	const mixed = `{"verdict":"major","findings":[` + factual + `,` + style + `]}`
	const clean = `{"verdict":"clean","findings":[]}`
	const adopt = `{"adopt":true,"verdict":"clean","findings":[]}`
	const reject = `{"adopt":false,"verdict":"clean","findings":[]}`
	const winnerDecision = `{"winner":2}`
	patch := stanzaPatch(stanza, fixedStanza)
	for _, tc := range []struct {
		name, decision, review, edit, comparison, state string
		whole, zero, locked                             bool
	}{
		{name: "legacy adoption", decision: winnerDecision, review: mixed, edit: patch, comparison: adopt, state: "accepted"},
		{name: "whole adoption", decision: winnerDecision, review: mixed, edit: patch, comparison: adopt, state: "accepted", whole: true},
		{name: "whole dialogue", decision: winnerDecision, review: clean, state: "accepted", whole: true},
		{name: "minor style", decision: winnerDecision, review: awkward, state: "accepted with warnings"},
		{name: "minor meter", decision: winnerDecision, review: meter, state: "accepted with warnings"},
		{name: "unknown minor", decision: winnerDecision, review: strings.Replace(awkward, `"style"`, `"unknown"`, 1), edit: patch, comparison: reject, state: "held"},
		{name: "unverified minor", decision: winnerDecision, review: strings.Replace(awkward, `"verified":true`, `"verified":false`, 1), edit: patch, comparison: reject, state: "held"},
		{name: "evidence-linked minor", decision: winnerDecision, review: strings.Replace(awkward, `"citations":[]`, `"citations":[{"cue":1,"quote":"We leave."}]`, 1), edit: patch, comparison: reject, state: "held"},
		{name: "zero cap", decision: winnerDecision, review: mixed, state: "accepted with warnings", zero: true},
		{name: "protected hold", decision: winnerDecision, review: strings.Replace(mixed, `"accuracy"`, `"spoiler"`, 1), state: "held", whole: true},
		{name: "worse", decision: winnerDecision, review: mixed, edit: patch, comparison: reject, state: "held"},
		{name: "unresolved", decision: winnerDecision, review: mixed, edit: patch, comparison: `{"adopt":true,"verdict":"major","findings":[` + factual + `]}`, state: "held"},
		{name: "no affirmative", decision: winnerDecision, review: mixed, edit: patch, comparison: clean, state: "held"},
		{name: "invalid comparison", decision: winnerDecision, review: mixed, edit: patch, comparison: `{"adopt":false,"adopt":true,"verdict":"clean","findings":[]}`, state: "held"},
		{name: "unchanged edit", decision: winnerDecision, review: mixed, edit: `{"edits":[]}`, state: "held"},
		{name: "invalid edit", decision: winnerDecision, review: mixed, edit: stanzaPatch(stanza, fixedStanza+"\n\n"+other), state: "held"},
		{name: "comparison transport", decision: winnerDecision, review: mixed, edit: patch, comparison: "HTTP failure", state: "revising", locked: true},
		{name: "unsafe comparison", decision: winnerDecision, review: mixed, edit: patch, comparison: `{"adopt":true,"verdict":"synthetic\u002dpassword-only","findings":[]}`, state: "revising", locked: true},
		{name: "unsafe edit", decision: winnerDecision, review: mixed, edit: stanzaPatch(stanza, fixedStanza+"synthetic-password-only"), state: "revising", locked: true},
		{name: "ineligible slot", decision: `{"winner":1}`},
		{name: "invalid decision", decision: `{"winner":2,"findings":"UNSAVED_FINDING"}`},
		{name: "duplicate winner", decision: `{"winner":1,"winner":2}`},
		{name: "all ineligible"},
		{name: "unsafe candidate"},
		{name: "transport failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var angles []string
			var firstInput string
			choices, reviews, fixes, comparisons, manual := 0, 0, 0, 0, false
			var prior Document
			cap, wantCap := 5, 1
			if tc.zero {
				cap, wantCap = 0, 0
			}
			var a *App
			var r Run
			a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var call struct {
					Model    string
					Messages []struct{ Content string }
					Format   map[string]string `json:"response_format"`
				}
				if json.NewDecoder(req.Body).Decode(&call) != nil || len(call.Messages) != 2 {
					t.Error("invalid request")
					return
				}
				prompt, body := call.Messages[0].Content, call.Messages[1].Content
				if strings.Contains(body, "MALFORMED_DRAFT") || strings.Contains(body, "LOSING_DRAFT") && !strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
					t.Error("rejected draft leaked into another request")
				}
				switch {
				case strings.HasPrefix(prompt, limerickCandidateVersion+"\n"):
					_, angle, ok := strings.Cut(prompt, "\nCreative angle: ")
					if !ok || strings.Contains(strings.Join(angles, "\n"), angle) || !strings.Contains(prompt, "Compose the punchline first") || !strings.Contains(prompt, "So much for a pie in the sky.") {
						t.Error("missing distinct angle or verse craft guidance")
					}
					angles = append(angles, angle)
					if len(angles) == 1 {
						firstInput = body
					}
					var in DocumentInput
					if call.Model != "verse-writer" || call.Format != nil || body != firstInput || json.Unmarshal([]byte(body), &in) != nil || in.Backbone != full || in.Previous != "" || in.Feedback != nil || len(in.Dialogue)+len(in.SourceCues)+len(in.Context)+len(in.Evidence) != 0 {
						t.Error("initial writers did not receive isolated, identical grounding on the pinned route")
					}
					stored, err := a.load(r.ID)
					if d := findDoc(&stored, "limerick"); err != nil || d == nil || d.State != "drafting" || d.Text != "" || d.Used != 0 || d.Max != wantCap {
						t.Error("competition not reserved without using rewrite slots")
					}
					if len(angles) == 2 && tc.name == "unsafe candidate" {
						modelResponse(w, strings.Replace(winner, "stole", `stole synthetic\u002dpassword-only`, 1))
					} else if len(angles) == 2 && tc.name == "transport failure" {
						w.WriteHeader(http.StatusBadGateway)
					} else if tc.name == "all ineligible" {
						modelResponse(w, malformed)
					} else if len(angles) <= 3 {
						modelResponse(w, []string{malformed, winner, loser}[len(angles)-1])
					}
				case strings.HasPrefix(prompt, limerickSelectionVersion+"\n"):
					choices++
					var in struct {
						Full       string
						Candidates []limerickCandidate
					}
					if call.Model != "verse-reviewer" || call.Format["type"] != "json_object" || strictJSON(body, &in) != nil || in.Full != full || len(in.Candidates) != 2 || in.Candidates[0] != (limerickCandidate{2, winner}) || in.Candidates[1] != (limerickCandidate{3, loser}) {
						t.Error("selector inputs missing eligible original slots or full recap")
					}
					modelResponse(w, tc.decision)
				case strings.HasPrefix(prompt, limerickComparisonVersion+"\n"):
					comparisons++
					var in struct {
						Input    DocumentInput
						Original string `json:"original_reviewed"`
						Proposed string `json:"proposed_correction"`
						Issues   []ReviewFinding
					}
					if call.Model != "verse-reviewer" || call.Format["type"] != "json_object" || json.Unmarshal([]byte(body), &in) != nil || in.Original != winner || in.Proposed != fixed || in.Input.Backbone != full || in.Input.Previous != "" || in.Input.Feedback != nil || len(in.Input.Evidence) == 0 || len(in.Input.Dialogue)+len(in.Input.SourceCues) != 2 || len(in.Issues) != 1 || !strings.Contains(body, "We’re taking the blue lantern.") || !strings.Contains(prompt, "degradation of humor, rhyme, rhythm or voice") {
						t.Error("comparison lacked intact poems, full review context, pinned route or explicit craft check")
					}
					stored, err := a.load(r.ID)
					if d := findDoc(&stored, "limerick"); err != nil || d == nil || d.Text != winner || d.Revision != 1 || d.State != "revising" || d.Used != 1 || string(d.Review) != string(prior.Review) {
						t.Error("tentative correction replaced the durable reviewed winner")
					}
					if tc.comparison == "HTTP failure" {
						w.WriteHeader(http.StatusBadGateway)
					} else {
						modelResponse(w, tc.comparison)
					}
				case call.Model == "verse-reviewer":
					reviews++
					var in struct {
						Input     DocumentInput
						Candidate string
					}
					want := winner
					if manual && tc.comparison == adopt {
						want = fixed
					}
					if json.Unmarshal([]byte(body), &in) != nil || in.Candidate != want || in.Input.Previous != "" || in.Input.Feedback != nil || in.Input.Backbone != full || !strings.Contains(prompt, limerickReviewPrompt) || strings.Contains(prompt, reviewPromptSeverity) || !strings.Contains(body, "We’re taking the blue lantern.") || tc.whole && len(in.Input.Dialogue) != 2 || !tc.whole && len(in.Input.SourceCues) != 2 {
						t.Error("normal review did not isolate the winner with the lighter rubric and all dialogue")
					}
					if manual {
						modelResponse(w, clean)
					} else {
						modelResponse(w, tc.review)
					}
				case call.Model == "verse-writer":
					fixes++
					var in DocumentInput
					if json.Unmarshal([]byte(body), &in) != nil || in.Previous != winner || in.Feedback == nil || len(in.Feedback.Findings) != 1 || strings.Contains(body, "Optional smoother rhyme") || !strings.Contains(prompt, limerickEditPrompt) || strings.Contains(prompt, editPrompt) || strings.Contains(prompt, shortVariantPrompt) {
						t.Error("correction received advisory feedback or wrong patch contract")
					}
					stored, err := a.load(r.ID)
					if d := findDoc(&stored, "limerick"); err != nil || d == nil || d.Text != winner || d.State != "revising" || d.Used != 1 || len(d.Review) == 0 {
						t.Error("correction did not reserve the original reviewed winner")
					} else {
						prior = *d
					}
					modelResponse(w, tc.edit)
				case call.Model == "evidence" && tc.whole:
					modelResponse(w, `{"facts":[{"fact":"The party left with a lantern.","citations":[{"cue":1}]}],"recap":[],"queries":[],"memory":[]}`)
				case call.Model == "evidence":
					var cues []SourceCue
					if json.Unmarshal([]byte(body), &cues) != nil {
						t.Error("invalid evidence cues")
					}
					modelResponse(w, validEvidenceJSON(cues))
				case call.Model == "verifier":
					modelResponse(w, `{"drop":[],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[]}`)
				case compressionNoop(t, w, prompt, body):
				case call.Model == "writer":
					var in DocumentInput
					_ = json.Unmarshal([]byte(body), &in)
					if in.Kind == "teaser" {
						modelResponse(w, "A Lantern\n\nThe road awaits.")
					} else {
						modelResponse(w, full)
					}
				case call.Model == "reviewer":
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
				default:
					t.Error("unexpected model route", call.Model)
				}
			}, 2)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			w, v := m.Writer, m.Reviewer
			w.Model, v.Model = "verse-writer", "verse-reviewer"
			m.Documents = map[string]DocumentModels{"limerick": {Writer: &w, Reviewer: &v, MaxRewrites: &cap}}
			if tc.whole {
				verifier := m.Reviewer
				verifier.Model = "verifier"
				m.Verifier = &verifier
			}
			b, err := toml.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			r.ModelRevision, r.Status = hash(b), "ready"
			if _, err = a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
				t.Fatal(err)
			}
			err = a.generate(&r)
			stored, loadErr := a.load(r.ID)
			d := findDoc(&stored, "limerick")
			if loadErr != nil || d == nil {
				t.Fatal("missing persisted limerick reservation", err, loadErr)
			}
			success := tc.decision == `{"winner":2}`
			wantWriters, wantChoices := 3, 1
			if tc.decision == "" {
				wantChoices = 0
				if tc.name != "all ineligible" {
					wantWriters = 2
				}
			}
			if (err == nil) != (success && !tc.locked) || len(angles) != wantWriters || choices != wantChoices {
				t.Fatalf("unexpected outcome: %v, writers=%d, selectors=%d", err, len(angles), choices)
			}
			if err != nil && (strings.Contains(err.Error(), "UNSAVED_FINDING") || strings.Contains(err.Error(), "synthetic-password-only")) {
				t.Fatal("unsafe error")
			}
			if !success {
				if d.State != "drafting" || d.Text != "" || d.Revision != 0 || len(d.History) != 0 || fixes+reviews != 0 {
					t.Fatal("failed selection saved or reviewed a draft", d.State)
				}
			} else {
				wantFixes, wantComparisons := 0, 0
				if tc.edit != "" {
					wantFixes = 1
				}
				if tc.comparison != "" {
					wantComparisons = 1
				}
				if d.State != tc.state || d.Max != wantCap || d.Used != wantFixes || reviews != 1 || fixes != wantFixes || comparisons != wantComparisons {
					t.Fatalf("unexpected editorial outcome: state=%s max=%d used=%d reviews=%d fixes=%d comparisons=%d", d.State, d.Max, d.Used, reviews, fixes, comparisons)
				}
				if tc.comparison == adopt {
					if d.Text != fixed || d.Revision != 2 || len(d.History) != 1 || d.History[0].Text != winner || d.History[0].State != "held" || string(d.Review) != `{"verdict":"suggestion","findings":[`+style+`]}` {
						t.Fatalf("approved edit or verified suggestion not committed together: %+v", d)
					}
				} else if d.Text != winner || d.Revision != 1 || len(d.History) != 0 || (fixes > 0 && (string(d.Review) != string(prior.Review) || !slices.Equal(d.Findings, prior.Findings))) || ((tc.review == awkward || tc.review == meter) && string(d.Review) != tc.review) {
					t.Fatalf("original candidate, verdict or findings changed: %+v", d)
				}
			}
			priorCalls := [3]int{reviews, fixes, comparisons}
			if err := a.generate(&stored); (err == nil) != (success && !tc.locked) || len(angles) != wantWriters || choices != wantChoices || [3]int{reviews, fixes, comparisons} != priorCalls {
				t.Fatal("generate replayed competition, review or correction", err)
			}
			if success && !tc.locked {
				manual = true
				d.State = "in review"
				if err := a.documentWork(&stored, "review", Action{Kind: "limerick"}); err != nil || len(angles) != wantWriters || choices != wantChoices {
					t.Fatal("manual review replayed competition", err)
				}
			}
			encoded, _ := json.Marshal(stored)
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			selectionSaved, writerUsage, selectorUsage, comparisonUsage := false, 0, 0, 0
			for _, e := range events {
				if e.Stage == "limerick selection" {
					selectionSaved = selectionSaved || e.Detail == "requested=3 eligible=2 rejected=1 winner=2; review reserved"
					if strings.Contains(e.Detail, "awkward rhyme") || strings.Contains(e.Detail, "gathered their things") {
						t.Fatal("selection Activity leaked draft or findings")
					}
				}
				if e.Stage == "model usage" {
					var u UsageReceipt
					_ = json.Unmarshal([]byte(e.Detail), &u)
					switch u.PromptVersion {
					case limerickCandidateVersion:
						writerUsage++
					case limerickSelectionVersion:
						selectorUsage++
					case limerickComparisonVersion:
						comparisonUsage++
						if u.Role != "reviewer" || u.Model != "verse-reviewer" || (u.HTTPStatus == http.StatusOK && (u.TotalTokens == nil || *u.TotalTokens != 80)) {
							t.Fatal("missing pinned comparison usage", u)
						}
						continue
					default:
						continue
					}
					if u.RequestID != "" || u.EffectiveModel != "" || u.HTTPStatus == http.StatusOK && (u.TotalTokens == nil || *u.TotalTokens != 80) {
						t.Fatal("competition usage lost tokens or retained provider labels")
					}
				}
			}
			logged, _ := json.Marshal(events)
			for _, bad := range []string{"LOSING_DRAFT", "MALFORMED_DRAFT", "UNSAVED_FINDING", "synthetic-password-only"} {
				if strings.Contains(string(encoded), bad) || strings.Contains(string(logged), bad) {
					t.Fatal("rejected material persisted")
				}
			}
			if selectionSaved != success || writerUsage != wantWriters || selectorUsage != wantChoices || comparisonUsage != comparisons {
				t.Fatal("missing selection or per-request usage records")
			}
		})
	}
}

func TestWholeStanzaEdits(t *testing.T) {
	const first = "A\r\nB\r\nC\r\nD\r\nEnd"
	const second = "Foxtrot\r\nG\r\nH\r\nI\r\nJ"
	const original = " \r\n" + first + "\r\n \r\n\r\n" + second + "\r\n"
	const replacement = "K\nL\nM\nN\nO"
	got, err := applyWriterEdits(original, stanzaPatch(second, replacement), 4096, false, true)
	if want := strings.Replace(original, second, strings.ReplaceAll(replacement, "\n", "\r\n"), 1); err != nil || got != want {
		t.Fatalf("lost untouched bytes: %q, %v", got, err)
	}
	for i, pair := range [][2]string{
		{"A", replacement},
		{strings.TrimPrefix(second, "F"), replacement},
		{strings.TrimSuffix(first, "d"), replacement},
		{first + "\r\n \r\n\r\n" + second, replacement},
		{first, ""},
		{first, "K\nL\nM\nN"},
		{first, replacement + "\nP"},
		{first, replacement + "\n\n" + second},
		{first, "# Heading\nL\nM\nN\nO"},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if got, err := applyWriterEdits(original, stanzaPatch(pair[0], pair[1]), 4096, false, true); got != "" || err == nil {
				t.Fatal("accepted partial, expanded or invalid stanza edit")
			}
		})
	}
}
