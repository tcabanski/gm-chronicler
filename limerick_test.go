// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func limerickTestAngleSlot(t *testing.T, angle string) int {
	t.Helper()
	switch {
	case strings.Contains(angle, "reversal"):
		return 0
	case strings.Contains(angle, "escalation"):
		return 1
	case strings.Contains(angle, "callback"):
		return 2
	}
	t.Errorf("unexpected limerick angle: %q", angle)
	return -1
}

const protectedRegression = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Keep the blue lantern with the party.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"privacy","difference":"PROTECTED_REGRESSION_DETAIL","citations":[]}]}`

func fixtureSelectLimerick(w http.ResponseWriter, prompt string) bool {
	if !strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
		return false
	}
	modelResponse(w, `{"winner":1}`)
	return true
}

func stanzaPatch(stanza int, lines string) string {
	b, _ := json.Marshal(map[string]any{"edits": []map[string]any{{"stanza": stanza, "lines": strings.Split(lines, "\n")}}})
	return string(b)
}

func TestLimerickAdvisory(t *testing.T) {
	for _, code := range []FindingCode{"spelling", "punctuation", "grammar"} {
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
			t.Run(string(code)+"/"+tc.name, func(t *testing.T) {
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
	meter := strings.Replace(awkward, `"severity":"minor","code":"style"`, `"severity":"suggestion","code":"style"`, 1)
	meter = strings.Replace(meter, `"verdict":"minor"`, `"verdict":"suggestion"`, 1)
	const factual = `{"severity":"major","code":"fact","description":"Remove the invented theft.","verified":true,"citations":[]}`
	const style = `{"severity":"suggestion","code":"style","description":"Optional smoother rhyme.","verified":true,"citations":[]}`
	const mixed = `{"verdict":"major","findings":[` + factual + `,` + style + `]}`
	const clean = `{"verdict":"clean","findings":[]}`
	const adopt = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"The invented theft is removed.","stanza":1,"citations":[]}],"regressions":[]}`
	const adoptTwo = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"The invented theft is removed.","stanza":1,"citations":[]},{"issue_id":2,"status":"fixed","rationale":"The carrier is named.","stanza":1,"citations":[]}],"regressions":[]}`
	const still = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"The invented theft remains in the first stanza.","stanza":1,"citations":[]}],"regressions":[]}`
	const reject = still
	const allMistaken = `{"assessments":[{"issue_id":1,"status":"mistaken","rationale":"The original finding was mistaken.","stanza":1,"citations":[]}],"regressions":[]}`
	const uncertain = `{"assessments":[{"issue_id":1,"status":"cannot_verify","rationale":"UNVERIFIED_RETRY_DETAIL","stanza":1,"citations":[]}],"regressions":[]}`
	const declineBrief = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Keep the blue lantern with the party.","stanza":1,"citations":[]}],"regressions":[]}`
	const declineCited = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Keep the blue lantern with the party.","stanza":1,"citations":[{"cue":1}]}],"regressions":[]}`
	const declineMultiline = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"MULTILINE_RETRY_DETAIL\nSECOND_LINE","stanza":1,"citations":[]}],"regressions":[]}`
	const declineLong = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"` + "LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL_LONG_RETRY_DETAIL" + `","stanza":1,"citations":[]}],"regressions":[]}`
	const craftRegression = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"The invented theft is removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"style","difference":"CRAFT_REGRESSION_DETAIL","citations":[]}]}`
	const factualRegression = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"The invented theft is removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"fact","difference":"Keep the blue lantern with the party.","citations":[{"cue":1}]}]}`
	const legacyNegative = `{"adopt":false,"verdict":"clean","findings":[]}`
	const legacyAdopt = `{"adopt":true,"verdict":"clean","findings":[]}`
	const factual2 = `{"severity":"major","code":"fact","description":"Name who carried the lantern.","verified":true,"citations":[]}`
	const mixedTwo = `{"verdict":"major","findings":[` + factual + `,` + factual2 + `,` + style + `]}`
	const partialUncertainty = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"The invented theft is removed.","stanza":1,"citations":[]},{"issue_id":2,"status":"cannot_verify","rationale":"UNVERIFIED_RETRY_DETAIL","stanza":1,"citations":[]}],"regressions":[]}`
	const declinePartial = `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Keep the blue lantern with the party.","stanza":1,"citations":[]},{"issue_id":2,"status":"cannot_verify","rationale":"UNVERIFIED_RETRY_DETAIL","stanza":1,"citations":[]}],"regressions":[]}`
	const missingArrays = `{"assessments":[]}`
	const duplicateIssue = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"First.","stanza":1,"citations":[]},{"issue_id":1,"status":"fixed","rationale":"Again.","stanza":1,"citations":[]}],"regressions":[]}`
	const disallowedRef = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"DISALLOWED_REF_DETAIL","stanza":1,"citations":[{"cue":99}]}],"regressions":[]}`
	const quoteRef = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"DISALLOWED_REF_DETAIL","stanza":1,"citations":[{"cue":1,"quote":"raw"}]}],"regressions":[]}`
	const compoundRegression = `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"The invented theft is removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"style+fact","difference":"DISALLOWED_REF_DETAIL","citations":[]}]}`
	const winnerDecision = `{"winner":2}`
	patch := stanzaPatch(1, fixedStanza)
	for _, tc := range []struct {
		name, decision, review, edit, comparison, state string
		whole, zero, locked, decline                    bool
		second, policy, outcome                         string
		brief, activity                                 []string
	}{
		{name: "successful solution", decision: winnerDecision, review: mixed, edit: patch, comparison: adopt, state: "accepted"},
		{name: "whole adoption", decision: winnerDecision, review: mixed, edit: patch, comparison: adopt, state: "accepted", whole: true},
		{name: "whole dialogue", decision: winnerDecision, review: clean, state: "accepted", whole: true},
		{name: "minor style", decision: winnerDecision, review: awkward, state: "accepted with warnings"},
		{name: "advisory meter", decision: winnerDecision, review: meter, state: "accepted"},
		{name: "unknown minor", decision: winnerDecision, review: strings.Replace(awkward, `"style"`, `"unknown"`, 1), state: "held"},
		{name: "unverified minor", decision: winnerDecision, review: strings.Replace(awkward, `"verified":true`, `"verified":false`, 1), edit: patch, comparison: reject, state: "accepted with warnings"},
		{name: "evidence-linked minor", decision: winnerDecision, review: strings.Replace(awkward, `"citations":[]`, `"citations":[{"cue":1}]`, 1), edit: patch, comparison: reject, state: "accepted with warnings"},
		{name: "zero cap", decision: winnerDecision, review: mixed, state: "accepted with warnings", zero: true},
		{name: "protected hold", decision: winnerDecision, review: strings.Replace(mixed, `"fact"`, `"spoiler"`, 1), state: "held", whole: true},
		{name: "still present", decision: winnerDecision, review: mixed, edit: patch, comparison: still, state: "accepted with warnings", outcome: "comparison declined", decline: true, activity: []string{"The invented theft remains in the first stanza."}},
		{name: "fixed plus craft regression", decision: winnerDecision, review: mixed, edit: patch, comparison: craftRegression, second: adopt, state: "accepted", outcome: "comparison declined", whole: true, decline: true, activity: []string{"CRAFT_REGRESSION_DETAIL"}},
		{name: "fixed plus factual regression", decision: winnerDecision, review: mixed, edit: patch, comparison: factualRegression, second: adopt, state: "accepted", outcome: "comparison declined", whole: true, decline: true, activity: []string{"Keep the blue lantern with the party."}},
		{name: "all mistaken", decision: winnerDecision, review: mixed, edit: patch, comparison: allMistaken, state: "accepted with warnings", outcome: "comparison declined", decline: true, activity: []string{"The original finding was mistaken."}},
		{name: "uncertain alone inconclusive", decision: winnerDecision, review: mixed, edit: patch, comparison: uncertain, state: "accepted with warnings", outcome: "comparison inconclusive", activity: []string{"UNVERIFIED_RETRY_DETAIL"}},
		{name: "partial uncertainty inconclusive", decision: winnerDecision, review: mixedTwo, edit: patch, comparison: partialUncertainty, state: "accepted with warnings", outcome: "comparison inconclusive", activity: []string{"UNVERIFIED_RETRY_DETAIL"}},
		{name: "decline with partial uncertainty", decision: winnerDecision, review: mixedTwo, edit: patch, comparison: declinePartial, second: adoptTwo, state: "accepted", outcome: "comparison declined", whole: true, decline: true, brief: []string{"Keep the blue lantern with the party."}, activity: []string{"Keep the blue lantern with the party.", "UNVERIFIED_RETRY_DETAIL"}},
		{name: "old empty negative inconclusive", decision: winnerDecision, review: mixed, edit: patch, comparison: legacyNegative, state: "accepted with warnings", outcome: "comparison inconclusive", activity: []string{"no usable assessment"}},
		{name: "old adopt true rejected", decision: winnerDecision, review: mixed, edit: patch, comparison: legacyAdopt, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "decline then adopt", decision: winnerDecision, review: mixed, edit: patch, comparison: declineCited, second: adopt, state: "accepted", outcome: "comparison declined", whole: true, decline: true, activity: []string{"Keep the blue lantern with the party."}},
		{name: "decline carries brief", decision: winnerDecision, review: mixed, edit: patch, comparison: declineBrief, second: adopt, state: "accepted", outcome: "comparison declined", whole: true, decline: true, brief: []string{"Keep the blue lantern with the party."}, activity: []string{"Keep the blue lantern with the party."}},
		{name: "decline protected no brief", decision: winnerDecision, review: mixed, edit: patch, comparison: protectedRegression, second: adopt, state: "accepted", outcome: "comparison declined", whole: true, decline: true},
		{name: "decline multiline invalid", decision: winnerDecision, review: mixed, edit: patch, comparison: declineMultiline, second: adopt, state: "accepted", outcome: "invalid comparison", whole: true},
		{name: "decline long invalid", decision: winnerDecision, review: mixed, edit: patch, comparison: declineLong, second: adopt, state: "accepted", outcome: "invalid comparison", whole: true},
		{name: "decline twice", decision: winnerDecision, review: mixed, edit: patch, comparison: still, second: still, state: "accepted with warnings", outcome: "comparison declined", decline: true, brief: []string{"The invented theft remains in the first stanza."}, activity: []string{"The invented theft remains in the first stanza."}},
		{name: "strict decline", decision: winnerDecision, review: mixed, edit: patch, comparison: still, state: "held", policy: "hold", outcome: "comparison declined", activity: []string{"The invented theft remains in the first stanza."}},
		{name: "no affirmative", decision: winnerDecision, review: mixed, edit: patch, comparison: clean, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "invalid comparison", decision: winnerDecision, review: mixed, edit: patch, comparison: `{"adopt":false,"adopt":true,"verdict":"clean","findings":[]}`, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "missing arrays", decision: winnerDecision, review: mixed, edit: patch, comparison: missingArrays, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "duplicate issue", decision: winnerDecision, review: mixed, edit: patch, comparison: duplicateIssue, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "disallowed ref", decision: winnerDecision, review: mixed, edit: patch, comparison: disallowedRef, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "raw quote ref", decision: winnerDecision, review: mixed, edit: patch, comparison: quoteRef, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "compound comparison code", decision: winnerDecision, review: mixed, edit: patch, comparison: compoundRegression, state: "accepted with warnings", outcome: "invalid comparison"},
		{name: "unchanged edit", decision: winnerDecision, review: mixed, edit: `{"edits":[]}`, state: "accepted with warnings"},
		{name: "invalid edit", decision: winnerDecision, review: mixed, edit: stanzaPatch(1, fixedStanza+"\n\n"+other), state: "accepted with warnings", outcome: "limerick edits require exactly five nonempty plain lines per stanza"},
		{name: "invalid JSON then decline", decision: winnerDecision, review: mixed, edit: `{"edits":UNSAVED_EDIT}`, second: still, state: "accepted with warnings", outcome: "invalid writer edits JSON syntax or encoding"},
		{name: "comparison transport", decision: winnerDecision, review: mixed, edit: patch, comparison: "HTTP failure", state: "revising", locked: true},
		{name: "unsafe comparison", decision: winnerDecision, review: mixed, edit: patch, comparison: `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"synthetic\u002dpassword-only","stanza":1,"citations":[]}],"regressions":[]}`, state: "revising", locked: true},
		{name: "unsafe edit", decision: winnerDecision, review: mixed, edit: stanzaPatch(1, fixedStanza+"synthetic-password-only"), state: "revising", locked: true},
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
			var fixtureMu sync.Mutex
			angleCount := func() int {
				fixtureMu.Lock()
				defer fixtureMu.Unlock()
				return len(angles)
			}
			choices, reviews, fixes, comparisons, manual := 0, 0, 0, 0, false
			var prior Document
			cap := 1
			if tc.second != "" || tc.locked || tc.name == "protected hold" {
				cap = 2
			}
			if tc.zero {
				cap = 0
			}
			adopted := tc.comparison == adopt || tc.second == adopt || tc.second == adoptTwo
			wantIssues := 1
			if tc.review == mixedTwo {
				wantIssues = 2
			}
			wantDescription := "Remove the invented theft."
			if strings.Contains(tc.review, "Fix the awkward rhyme") {
				wantDescription = "Fix the awkward rhyme in the first stanza."
			}
			forbiddenRetry := []string{"UNVERIFIED_RETRY_DETAIL", "PROTECTED_REGRESSION_DETAIL", "CRAFT_REGRESSION_DETAIL", "DISALLOWED_REF_DETAIL", "MULTILINE_RETRY_DETAIL", "SECOND_LINE", "LONG_RETRY_DETAIL"}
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
					_, rawAngle, ok := strings.Cut(prompt, "\nCreative angle: ")
					slot := -1
					if ok {
						slot = limerickTestAngleSlot(t, rawAngle)
					}
					fixtureMu.Lock()
					duplicate := slices.Contains(angles, rawAngle)
					if ok && slot >= 0 && !duplicate {
						angles = append(angles, rawAngle)
					}
					wantInput := firstInput
					if firstInput == "" {
						firstInput = body
						wantInput = body
					}
					fixtureMu.Unlock()
					if !ok || slot < 0 || duplicate {
						t.Error("unexpected or duplicate limerick angle", rawAngle)
					}
					if !strings.Contains(prompt, limerickExamples) || !strings.Contains(prompt, "AABBA") || !strings.Contains(prompt, recapNarrationPrompt) || strings.Contains(prompt, recapReviewPrompt) || strings.Contains(prompt, shortMeasurePrompt("limerick", full, false)) {
						t.Error("missing distinct angle or verse craft guidance")
					}
					var in DocumentInput
					if call.Model != "verse-writer" || call.Format != nil || body != wantInput || json.Unmarshal([]byte(body), &in) != nil || in.Backbone != full || in.Previous != "" || in.Feedback != nil || len(in.Dialogue)+len(in.SourceCues)+len(in.Context)+len(in.Evidence) != 0 {
						t.Error("initial writers did not receive isolated, identical grounding on the pinned route")
					}
					stored, err := a.load(r.ID)
					if d := findDoc(&stored, "limerick"); err != nil || d == nil || d.State != "drafting" || d.Text != "" || d.Used != 0 || d.Max != cap {
						t.Error("competition not reserved without using rewrite slots")
					}
					responses := []string{malformed, winner, loser}
					switch {
					case slot == 1 && tc.name == "unsafe candidate":
						modelResponse(w, strings.Replace(winner, "stole", `stole synthetic\u002dpassword-only`, 1))
					case slot == 1 && tc.name == "transport failure":
						w.WriteHeader(http.StatusBadGateway)
					case tc.name == "all ineligible":
						modelResponse(w, malformed)
					case slot >= 0 && slot < len(responses):
						modelResponse(w, responses[slot])
					}
				case strings.HasPrefix(prompt, limerickSelectionVersion+"\n"):
					choices++
					var in struct {
						Full       string
						Candidates []limerickCandidate
					}
					if call.Model != "verse-reviewer" || call.Format["type"] != "json_object" || !strings.Contains(prompt, recapNarrationPrompt) || !strings.Contains(prompt, "Prefer compliant POV when otherwise comparable") || strings.Contains(prompt, recapReviewPrompt) || strictJSON(body, &in) != nil || in.Full != full || len(in.Candidates) != 2 || in.Candidates[0] != (limerickCandidate{2, winner}) || in.Candidates[1] != (limerickCandidate{3, loser}) {
						t.Error("selector inputs missing eligible original slots or full recap")
					}
					modelResponse(w, tc.decision)
				case strings.HasPrefix(prompt, limerickComparisonVersion+"\n"):
					comparisons++
					if strings.Contains(prompt+body, "previous edit left") || strings.Contains(prompt+body, "UNSAVED_EDIT") {
						t.Error("writer diagnostics leaked into independent comparison")
					}
					var in struct {
						Input    DocumentInput
						Original string `json:"original_reviewed"`
						Proposed string `json:"proposed_correction"`
						Issues   []struct {
							IssueID     int         `json:"issue_id"`
							Severity    string      `json:"severity"`
							Code        FindingCode `json:"code"`
							Description string      `json:"description"`
							Verified    bool        `json:"verified"`
							Citations   []Citation  `json:"citations"`
						}
					}
					if call.Model != "verse-reviewer" || call.Format["type"] != "json_object" || !strings.Contains(prompt, recapNarrationPrompt) || !strings.Contains(prompt, "Reject NEW meaningful attribution damage or introduced narrator address") || strings.Contains(prompt, recapReviewPrompt) || json.Unmarshal([]byte(body), &in) != nil || in.Original != winner || in.Proposed != fixed || in.Input.Backbone != full || in.Input.Previous != "" || in.Input.Feedback != nil || len(in.Input.RetryFeedback) != 0 || len(in.Input.Evidence) == 0 || len(in.Input.Dialogue)+len(in.Input.SourceCues) != 2 || len(in.Issues) != wantIssues || in.Issues[0].IssueID != 1 || in.Issues[0].Description != wantDescription || !strings.Contains(body, "We’re taking the blue lantern.") || !strings.Contains(prompt, "degradation of humor, rhyme, rhythm or voice") || !strings.Contains(prompt, limerickComparisonPrompt) {
						t.Error("comparison lacked intact poems, full review context, pinned route, typed issue IDs or explicit craft check")
					}
					for _, note := range tc.brief {
						if strings.Contains(body, note) {
							t.Error("retry feedback reached independent comparison")
						}
					}
					for _, bad := range forbiddenRetry {
						if strings.Contains(prompt+body, bad) {
							t.Error("unsafe retry feedback reached independent comparison")
						}
					}
					stored, err := a.load(r.ID)
					if d := findDoc(&stored, "limerick"); err != nil || d == nil || d.Text != winner || d.Revision != 1 || d.State != "revising" || d.Used != fixes || string(d.Review) != string(prior.Review) {
						t.Error("tentative correction replaced the durable reviewed winner")
					}
					if tc.comparison == "HTTP failure" {
						w.WriteHeader(http.StatusBadGateway)
					} else {
						response := tc.comparison
						if fixes == 2 {
							response = tc.second
						}
						modelResponse(w, response)
					}
				case call.Model == "verse-reviewer":
					reviews++
					var in struct {
						Input     DocumentInput
						Candidate string
					}
					want := winner
					if manual && adopted {
						want = fixed
					}
					if json.Unmarshal([]byte(body), &in) != nil || in.Candidate != want || in.Input.Previous != "" || in.Input.Feedback != nil || len(in.Input.RetryFeedback) != 0 || in.Input.Backbone != full || !strings.Contains(prompt, limerickReviewPrompt) || !strings.Contains(prompt, recapNarrationPrompt) || !strings.Contains(prompt, recapReviewPrompt) || strings.Contains(prompt, reviewPromptSeverity) || !strings.Contains(body, "We’re taking the blue lantern.") || tc.whole && len(in.Input.Dialogue) != 2 || !tc.whole && len(in.Input.SourceCues) != 2 {
						t.Error("normal review did not isolate the winner with the lighter rubric and all dialogue")
					}
					for _, note := range tc.brief {
						if strings.Contains(body, note) {
							t.Error("retry feedback reached ordinary reviewer")
						}
					}
					for _, bad := range forbiddenRetry {
						if strings.Contains(prompt+body, bad) {
							t.Error("unsafe retry feedback reached ordinary reviewer")
						}
					}
					if manual {
						modelResponse(w, clean)
					} else {
						modelResponse(w, tc.review)
					}
				case call.Model == "verse-writer" || call.Model == "verse-escalated":
					fixes++
					if (call.Model == "verse-escalated") != (fixes == 2) {
						t.Error("wrong pinned verse writer for correction attempt", fixes)
					}
					var in DocumentInput
					if json.Unmarshal([]byte(body), &in) != nil || in.Previous != "" || len(in.Stanzas) != 2 || in.Stanzas[0].Stanza != 1 || in.Stanzas[1].Stanza != 2 || !slices.Equal(in.Stanzas[0].Lines, strings.Split(stanza, "\n")) || !slices.Equal(in.Stanzas[1].Lines, strings.Split(other, "\n")) || strings.Contains(body, `"previous"`) || in.Feedback == nil || len(in.Feedback.Findings) != wantIssues || strings.Contains(body, "Optional smoother rhyme") || !strings.Contains(prompt, limerickEditPrompt) || !strings.Contains(prompt, recapNarrationPrompt) || strings.Contains(prompt, recapReviewPrompt) || strings.Contains(prompt, editPrompt) || strings.Contains(prompt, shortVariantPrompt) || strings.Contains(prompt, "before") || strings.Contains(prompt, "anchor") {
						t.Error("correction received advisory feedback or wrong patch contract")
					}
					wantBrief := tc.brief
					if fixes != 2 {
						wantBrief = nil
					}
					if !slices.Equal(in.RetryFeedback, wantBrief) {
						t.Error("correction retry feedback mismatch")
					}
					for _, note := range tc.brief {
						if strings.Contains(prompt, note) {
							t.Error("retry feedback became a system instruction")
						}
					}
					for _, bad := range forbiddenRetry {
						if strings.Contains(prompt+body, bad) {
							t.Error("unsafe retry feedback reached writer")
						}
					}
					stored, err := a.load(r.ID)
					if d := findDoc(&stored, "limerick"); err != nil || d == nil || d.Text != winner || d.State != "revising" || d.Used != fixes || len(d.Review) == 0 || fixes > 1 && (string(d.Review) != string(prior.Review) || !slices.Equal(d.Findings, prior.Findings)) {
						t.Error("correction did not reserve the original reviewed winner")
					} else {
						prior = *d
					}
					if call.Format["type"] != "json_object" || !strings.Contains(prompt, "literal JSON object") || !strings.Contains(prompt, "Escape newlines and quotes") {
						t.Error("missing shared edit output contract")
					}
					wantHint := fixes == 2 && tc.comparison == ""
					if strings.Contains(prompt, "previous edit left") != wantHint || wantHint && !strings.Contains(prompt, tc.outcome) || strings.Contains(prompt+body, "UNSAVED_EDIT") || strings.Contains(body, "previous edit left") {
						t.Error("incorrect writer-only retry hint")
					}
					if wantHint {
						modelResponse(w, patch)
					} else {
						modelResponse(w, tc.edit)
					}
				case call.Model == "evidence" && tc.whole && strings.HasPrefix(prompt, outlineVersion+"\n"):
					modelResponse(w, fixtureOutlineResponse(t, body))
				case call.Model == "reviewer" && strings.HasPrefix(prompt, outlineReviewVersion):
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
				case call.Model == "evidence" && tc.whole:
					modelResponse(w, `{"facts":[{"fact":"The party left with a lantern.","citations":[{"cue":1}]}],"recap":[],"queries":[],"memory":[]}`)
				case call.Model == "evidence":
					var cues []SourceCue
					if json.Unmarshal([]byte(body), &cues) != nil {
						t.Error("invalid evidence cues")
					}
					if tc.name == "evidence-linked minor" {
						var e Evidence
						_ = json.Unmarshal([]byte(validEvidenceJSON(cues)), &e)
						e.Coverage[0].Status = "evidence"
						e.Facts = append(e.Facts, EvidenceFact{"The party left with a lantern.", []Citation{{cues[0].Number, cues[0].Text}}})
						modelResponse(w, mustEvidenceJSON(e))
					} else {
						modelResponse(w, validEvidenceJSON(cues))
					}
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
			verse := DocumentModels{Writer: &w, Reviewer: &v, MaxRewrites: &cap, AcceptancePolicy: tc.policy}
			if cap == 2 {
				stronger := w
				stronger.Model = "verse-escalated"
				verse.WriterEscalation = []WriterEscalation{{FromRewrite: 2, Route: stronger}}
			}
			m.Documents = map[string]DocumentModels{"limerick": verse}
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
			}
			if writers := angleCount(); (err == nil) != (success && !tc.locked) || writers != wantWriters || choices != wantChoices {
				t.Fatalf("unexpected outcome: %v, writers=%d, selectors=%d", err, writers, choices)
			}
			if err != nil && (strings.Contains(err.Error(), "UNSAVED_FINDING") || strings.Contains(err.Error(), "UNSAVED_EDIT") || strings.Contains(err.Error(), "synthetic-password-only")) {
				t.Fatal("unsafe error")
			}
			if !success {
				if d.State != "drafting" || d.Text != "" || d.Revision != 0 || len(d.History) != 0 || fixes+reviews != 0 {
					t.Fatal("failed selection saved or reviewed a draft", d.State)
				}
			} else {
				wantFixes, wantComparisons, wantReviews := 0, 0, 1
				if tc.name == "unknown minor" {
					wantReviews = 3
					if len(d.Review) != 0 || len(d.Findings) != 1 || !strings.Contains(d.Findings[0], "review rejected three times") {
						t.Fatalf("invalid review was saved or mistaken for repair feedback: %+v", d)
					}
				}
				if tc.edit != "" {
					wantFixes = 1
				}
				if tc.comparison != "" {
					wantComparisons = 1
				}
				if tc.second != "" {
					wantFixes, wantComparisons = 2, 2
					if tc.comparison == "" {
						wantComparisons = 1
					}
				}
				if d.State != tc.state || d.Max != cap || d.Used != wantFixes || reviews != wantReviews || fixes != wantFixes || comparisons != wantComparisons {
					t.Fatalf("unexpected editorial outcome: state=%s max=%d used=%d reviews=%d fixes=%d comparisons=%d", d.State, d.Max, d.Used, reviews, fixes, comparisons)
				}
				if adopted {
					if d.Text != fixed || d.Revision != 2 || len(d.History) != 1 || d.History[0].Text != winner || d.History[0].State != "held" || string(d.Review) != `{"verdict":"suggestion","findings":[`+style+`]}` {
						t.Fatalf("approved edit or verified suggestion not committed together: %+v", d)
					}
				} else if d.Text != winner || d.Revision != 1 || len(d.History) != 0 || (fixes > 0 && (string(d.Review) != string(prior.Review) || !slices.Equal(d.Findings, prior.Findings))) || ((tc.review == awkward || tc.review == meter) && string(d.Review) != tc.review) {
					t.Fatalf("original candidate, verdict or findings changed: %+v", d)
				}
			}
			if success && !tc.locked && fixes > 0 {
				events, err := a.events(0, 1000)
				var last *EventReview
				found, declined := tc.outcome == "", false
				for _, e := range events {
					if e.Review != nil && e.Review.Kind == d.Kind {
						last = e.Review
					}
					found = found || e.Stage == "limerick correction" && strings.Contains(e.Detail, tc.outcome)
					declined = declined || e.Stage == "limerick correction" && strings.HasPrefix(e.Detail, "comparison declined:")
				}
				var v Review
				wantDeclined := tc.outcome == "comparison declined" || tc.comparison == reject || tc.second == reject || tc.decline
				if err != nil || !found || declined != wantDeclined || json.Unmarshal(d.Review, &v) != nil || last == nil || last.State != d.State || last.Revision != d.Revision || last.Highest != v.Verdict {
					t.Fatalf("missing correction outcome or terminal verdict: %s, %+v", tc.outcome, last)
				}
			}
			priorCalls := [3]int{reviews, fixes, comparisons}
			if err := a.generate(&stored); (err == nil) != (success && !tc.locked) || angleCount() != wantWriters || choices != wantChoices || [3]int{reviews, fixes, comparisons} != priorCalls {
				t.Fatal("generate replayed competition, review or correction", err)
			}
			if success && !tc.locked {
				manual = true
				d.State = "in review"
				if err := a.documentWork(&stored, "review", Action{Kind: "limerick"}); err != nil || angleCount() != wantWriters || choices != wantChoices {
					t.Fatal("manual review replayed competition", err)
				}
			}
			encoded, _ := json.Marshal(stored)
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			selectionSaved, writerUsage, selectorUsage, comparisonUsage, retryForwarded := false, 0, 0, 0, 0
			var activity strings.Builder
			for _, e := range events {
				if e.Stage == "limerick correction" {
					projected := a.projectEvent(e, nil)
					activity.WriteString(projected.Outcome + "\n")
					if strings.Contains(projected.Outcome, "PROTECTED_REGRESSION_DETAIL") {
						t.Fatal("protected rationale reached Activity")
					}
				}
				if e.Stage == "limerick correction" && e.Detail == limerickRetryForwarded {
					retryForwarded++
					if projected := a.projectEvent(e, nil); projected.Category != "stage" || projected.DocumentKind != "limerick" || projected.Outcome != "Retry feedback forwarded to writer" {
						t.Fatalf("unsafe retry audit projection: %+v", projected)
					}
				}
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
			for _, want := range tc.activity {
				if !strings.Contains(activity.String(), want) {
					t.Fatalf("concrete comparison reason missing from Activity: %q in %q", want, activity.String())
				}
			}
			if adopted && !strings.Contains(activity.String(), "The invented theft is removed.") && !strings.Contains(activity.String(), "The carrier is named.") {
				t.Fatalf("validated positive fix explanation missing from Activity: %q", activity.String())
			}
			logged, _ := json.Marshal(events)
			for _, bad := range []string{"LOSING_DRAFT", "MALFORMED_DRAFT", "UNSAVED_FINDING", "UNSAVED_EDIT", "synthetic-password-only", "PROTECTED_REGRESSION_DETAIL", "DISALLOWED_REF_DETAIL", "MULTILINE_RETRY_DETAIL", "SECOND_LINE", "LONG_RETRY_DETAIL"} {
				if strings.Contains(string(encoded), bad) || strings.Contains(string(logged), bad) {
					t.Fatal("rejected material persisted")
				}
			}
			wantForwarded := 0
			if success && !tc.locked && len(tc.brief) != 0 {
				wantForwarded = 1
			}
			if retryForwarded != wantForwarded || selectionSaved != success || writerUsage != wantWriters || selectorUsage != wantChoices || comparisonUsage != comparisons {
				t.Fatal("missing selection, per-request usage or retry audit records")
			}
		})
	}
}

func TestLimerickCandidatesBoundedOverlapOutOfOrderResults(t *testing.T) {
	const p1 = "First line\nSecond line\nThird line\nFourth line\nFifth line"
	const p2 = "Alpha line\nBeta line\nGamma line\nDelta line\nEpsilon line"
	const p3 = "Red line\nGreen line\nBlue line\nGold line\nWhite line"
	poems := []string{p1, p2, p3}
	release := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	var releaseOnce [3]sync.Once
	releaseSlot := func(slot int) {
		releaseOnce[slot].Do(func() { close(release[slot]) })
	}
	defer func() {
		for slot := range release {
			releaseSlot(slot)
		}
	}()
	finished := []chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)}
	allEntered := make(chan struct{})
	var mu sync.Mutex
	active, maxActive, entered := 0, 0, 0
	var candidateAngles [3]string
	var order []int
	var selectorCandidates []limerickCandidate
	selectorCalls, reviewCalls := 0, 0
	reviewed := ""
	handler := func(w http.ResponseWriter, req *http.Request) {
		model, prompt, body := variantRequest(t, req)
		switch {
		case model == "writer" && strings.HasPrefix(prompt, limerickCandidateVersion+"\n"):
			_, angle, ok := strings.Cut(prompt, "\nCreative angle: ")
			if !ok {
				t.Error("missing limerick angle")
				return
			}
			slot := limerickTestAngleSlot(t, angle)
			if slot < 0 {
				return
			}
			mu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			entered++
			candidateAngles[slot] = angle
			if entered == 3 {
				close(allEntered)
			}
			mu.Unlock()
			<-release[slot]
			modelResponse(w, poems[slot])
			mu.Lock()
			active--
			order = append(order, slot)
			mu.Unlock()
			select {
			case finished[slot] <- struct{}{}:
			default:
			}
		case model == "reviewer" && strings.HasPrefix(prompt, limerickSelectionVersion+"\n"):
			var payload struct {
				Candidates []limerickCandidate `json:"candidates"`
			}
			if json.Unmarshal([]byte(body), &payload) != nil {
				t.Error("bad limerick selection payload")
			}
			mu.Lock()
			selectorCalls++
			selectorCandidates = slices.Clone(payload.Candidates)
			mu.Unlock()
			modelResponse(w, `{"winner":2}`)
		case model == "reviewer":
			var in struct {
				Input     DocumentInput `json:"input"`
				Candidate string        `json:"candidate"`
			}
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad limerick review payload")
			}
			mu.Lock()
			reviewCalls++
			reviewed = in.Candidate
			mu.Unlock()
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model request", model)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
	a, r := variantTestRun(t, handler, true, false)
	r.Documents = append(r.Documents, Document{Kind: "limerick", State: "drafting", Max: 1})
	if err := a.save(&r, "test", "limerick candidate fixture"); err != nil {
		t.Fatal(err)
	}
	m, err := a.pinnedModels(r)
	if err != nil {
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
	var evidence []Evidence
	if json.Unmarshal(data.Evidence, &evidence) != nil {
		t.Fatal("bad saved evidence")
	}
	d := findDoc(&r, "limerick")
	done := make(chan error, 1)
	go func() { done <- a.selectLimerick(&r, d, m, cues, evidence) }()
	waitVariantSignal(t, allEntered, "three limerick candidates did not overlap at barrier")
	mu.Lock()
	if active != 3 || maxActive != 3 {
		mu.Unlock()
		t.Fatalf("candidate overlap = %d/%d, want 3/3", active, maxActive)
	}
	mu.Unlock()
	for _, slot := range []int{2, 0, 1} {
		releaseSlot(slot)
		waitVariantSignal(t, finished[slot], "limerick candidate did not finish")
	}
	var selErr error
	select {
	case selErr = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("limerick selection did not finish")
	}
	if selErr != nil {
		t.Fatal(selErr)
	}
	mu.Lock()
	gotOrder := slices.Clone(order)
	gotCandidates := slices.Clone(selectorCandidates)
	gotAngles := candidateAngles
	gotSel, gotRev, gotReviewed := selectorCalls, reviewCalls, reviewed
	gotActive, gotMax := active, maxActive
	mu.Unlock()
	if !slices.Equal(gotOrder, []int{2, 0, 1}) {
		t.Fatalf("candidate completion order = %v, want [2 0 1]", gotOrder)
	}
	if gotActive != 0 || gotMax != 3 {
		t.Fatalf("bounded overlap ended active=%d max=%d", gotActive, gotMax)
	}
	for slot, want := range []string{"reversal", "escalation", "callback"} {
		if !strings.Contains(gotAngles[slot], want) {
			t.Fatalf("angle slot %d = %q, want %s", slot, gotAngles[slot], want)
		}
	}
	if gotSel != 1 || gotRev != 1 || gotReviewed != p2 {
		t.Fatalf("selector/review calls = %d/%d reviewed=%q", gotSel, gotRev, gotReviewed)
	}
	wantCandidates := []limerickCandidate{{1, p1}, {2, p2}, {3, p3}}
	if !slices.Equal(gotCandidates, wantCandidates) {
		t.Fatalf("selector candidates = %+v, want %+v", gotCandidates, wantCandidates)
	}
	if d.State != "accepted" || d.Text != p2 || d.Revision != 1 || d.Used != 0 || len(d.History) != 0 {
		t.Fatalf("winner-only state wrong: %+v", d)
	}
	encoded, _ := json.Marshal(r)
	for _, losing := range []string{p1, p3} {
		if strings.Contains(string(encoded), losing) {
			t.Fatal("losing poem persisted")
		}
	}
}

func limerickComparisonTestMaps() (map[int][]string, map[int]bool, map[int]bool) {
	known := map[int][]string{1: {"We leave."}, 2: {"Other."}}
	return known, map[int]bool{4: true}, map[int]bool{1: true, 2: true, 4: true}
}

func TestLimerickComparisonTypedOutcomes(t *testing.T) {
	known, recap, full := limerickComparisonTestMaps()
	one := []ReviewFinding{{Severity: "major", Code: "fact", Description: "Remove invented theft.", Verified: true, Citations: []Citation{}}}
	two := append(slices.Clone(one), ReviewFinding{Severity: "major", Code: "omission", Description: "Name carrier.", Verified: true, Citations: []Citation{}})
	for _, tc := range []struct {
		name     string
		text     string
		issues   []ReviewFinding
		want     limerickComparisonDecision
		detail   string
		feedback int
	}{
		{"solution", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[]}`, one, limerickComparisonAdopt, "issue 1 fixed: Removed.", 0},
		{"fixed plus craft regression", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"style","difference":"Meter got worse.","citations":[]}]}`, one, limerickComparisonDecline, "regression in stanza 1 (style): Meter got worse.", 0},
		{"fixed plus factual regression", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"fact","difference":"Keep the lantern.","citations":[{"cue":1}]}]}`, one, limerickComparisonDecline, "regression in stanza 1 (fact): Keep the lantern.", 0},
		{"fixed plus uncited factual regression", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"fact","difference":"Keep the lantern.","citations":[]}]}`, one, limerickComparisonDecline, "regression in stanza 1 (fact): Keep the lantern.", 1},
		{"still present", `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Theft stays.","stanza":1,"citations":[]}],"regressions":[]}`, one, limerickComparisonDecline, "issue 1 still present in stanza 1: Theft stays.", 1},
		{"still present cited assessment", `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Theft stays.","stanza":1,"citations":[{"cue":1}]}],"regressions":[]}`, one, limerickComparisonDecline, "issue 1 still present in stanza 1: Theft stays.", 0},
		{"still present cited issue", `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Theft stays.","stanza":1,"citations":[]}],"regressions":[]}`, []ReviewFinding{{Severity: "major", Code: "fact", Description: "Remove invented theft.", Verified: true, Citations: []Citation{{Cue: 1}}}}, limerickComparisonDecline, "issue 1 still present in stanza 1: Theft stays.", 0},
		{"fixed plus mistaken adopts", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]},{"issue_id":2,"status":"mistaken","rationale":"Not an issue.","stanza":1,"citations":[]}],"regressions":[]}`, two, limerickComparisonAdopt, "issue 1 fixed: Removed.", 0},
		{"all mistaken", `{"assessments":[{"issue_id":1,"status":"mistaken","rationale":"Not an issue.","stanza":1,"citations":[]}],"regressions":[]}`, one, limerickComparisonDecline, "all original issues mistaken (no actual fix): Not an issue.", 0},
		{"partial uncertainty", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]},{"issue_id":2,"status":"cannot_verify","rationale":"Cannot tell.","stanza":1,"citations":[]}],"regressions":[]}`, two, limerickComparisonInconclusive, "issue 2 uncertain: Cannot tell.", 0},
		{"blocking with uncertainty", `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Keep the lantern.","stanza":1,"citations":[]},{"issue_id":2,"status":"cannot_verify","rationale":"Cannot tell.","stanza":1,"citations":[]}],"regressions":[]}`, two, limerickComparisonDecline, "issue 1 still present in stanza 1: Keep the lantern.; issue 2 uncertain: Cannot tell.", 1},
		{"old negative empty", `{"adopt":false,"verdict":"clean","findings":[]}`, one, limerickComparisonInconclusive, "no usable assessment", 0},
		{"old adopt true", `{"adopt":true,"verdict":"clean","findings":[]}`, one, limerickComparisonInvalid, "", 0},
		{"missing regressions", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}]}`, one, limerickComparisonInvalid, "", 0},
		{"missing assessments", `{"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"missing citation array", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"duplicate issue id", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]},{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[]}`, two, limerickComparisonInvalid, "", 0},
		{"missing issue id", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]},{"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[]}`, two, limerickComparisonInvalid, "", 0},
		{"duplicate issue id", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]},{"issue_id":1,"status":"mistaken","rationale":"Not an issue.","stanza":1,"citations":[]}],"regressions":[]}`, two, limerickComparisonInvalid, "", 0},
		{"unknown issue id", `{"assessments":[{"issue_id":2,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"disallowed citation", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[{"cue":99}]}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"recap citation", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[{"cue":4}]}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"duplicate citation", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[{"cue":1},{"cue":1}]}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"raw quote citation", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[{"cue":1,"quote":"raw"}]}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"craft cited", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[{"cue":1}]}],"regressions":[]}`, []ReviewFinding{{Severity: "major", Code: "style", Description: "Craft.", Verified: true, Citations: []Citation{}}}, limerickComparisonInvalid, "", 0},
		{"bad stanza", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":2,"citations":[]}],"regressions":[]}`, one, limerickComparisonInvalid, "", 0},
		{"regression missing stanza", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"code":"style","difference":"Worse.","citations":[]}]}`, one, limerickComparisonInvalid, "", 0},
		{"regression missing difference", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"style","citations":[]}]}`, one, limerickComparisonInvalid, "", 0},
		{"regression missing citations", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"style","difference":"Worse."}]}`, one, limerickComparisonInvalid, "", 0},
		{"regression bad code", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"style+fact","difference":"Worse.","citations":[]}]}`, one, limerickComparisonInvalid, "", 0},
		{"protected regression", `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Removed.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"privacy","difference":"PROTECTED_DETAIL","citations":[]}]}`, one, limerickComparisonDecline, "regression in stanza 1 (privacy)", 0},
		{"protected regression suppresses feedback", `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"Keep the lantern.","stanza":1,"citations":[]}],"regressions":[{"stanza":1,"code":"privacy","difference":"PROTECTED_DETAIL","citations":[]}]}`, one, limerickComparisonDecline, "issue 1 still present in stanza 1: Keep the lantern.; regression in stanza 1 (privacy)", 0},
		{"protected issue hides rationale", `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"PROTECTED_DETAIL","stanza":1,"citations":[]}],"regressions":[]}`, []ReviewFinding{{Severity: "major", Code: "privacy", Description: "Private.", Verified: true, Citations: []Citation{}}}, limerickComparisonDecline, "issue 1 still present in stanza 1", 0},
		{"unknown field", `{"assessments":[],"regressions":[],"adopt":true}`, one, limerickComparisonInvalid, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := evaluateLimerickComparisonForTest(tc.text, tc.issues, known, recap, full)
			if got.Decision != tc.want || got.Detail != tc.detail || len(got.Feedback) != tc.feedback {
				t.Fatalf("got %+v, want decision %v detail %q feedback %d", got, tc.want, tc.detail, tc.feedback)
			}
			if strings.Contains(got.Detail, "PROTECTED_DETAIL") || strings.Contains(got.Detail, "PROTECTED_REGRESSION_DETAIL") {
				t.Fatal("protected detail surfaced")
			}
		})
	}
}

func evaluateLimerickComparisonForTest(text string, issues []ReviewFinding, known map[int][]string, recap, full map[int]bool) limerickComparisonResult {
	return evaluateLimerickComparison(text, issues, 1, known, recap, full)
}

func TestLimerickComparisonFeedbackSanitization(t *testing.T) {
	a := &App{}
	m := modelFixture(t, func(http.ResponseWriter, *http.Request) {})
	findings := []ReviewFinding{
		{Severity: "major", Code: "fact", Description: "Keep the blue lantern with the party.", Verified: true, Citations: []Citation{}},
		{Severity: "major", Code: "fact", Description: "Keep a cited lantern with the party.", Verified: true, Citations: []Citation{{Cue: 1}}},
		{Severity: "major", Code: "fact", Description: "Use cue 1 for this.", Verified: true, Citations: []Citation{}},
		{Severity: "major", Code: "fact", Description: `{"cue":1} raw reference`, Verified: true, Citations: []Citation{}},
		{Severity: "major", Code: "fact", Description: `Quoted "rejected verse" line.`, Verified: true, Citations: []Citation{}},
		{Severity: "major", Code: "fact", Description: "Quoted 'rejected verse' line.", Verified: true, Citations: []Citation{}},
		{Severity: "major", Code: "fact", Description: "They gathered their things by the gate.", Verified: true, Citations: []Citation{}},
		{Severity: "major", Code: "style", Description: "Optional craft preference.", Verified: true, Citations: []Citation{}},
	}
	got := a.limerickComparisonFeedback(m, findings, "They gathered their things by the gate.")
	if !slices.Equal(got, []string{"Keep the blue lantern with the party."}) {
		t.Fatalf("unsafe or craft feedback forwarded: %v", got)
	}
	protected := a.limerickComparisonFeedback(m, []ReviewFinding{{Severity: "major", Code: "privacy", Description: "PROTECTED_DETAIL", Verified: true, Citations: []Citation{}}}, "")
	if len(protected) != 0 {
		t.Fatalf("protected feedback forwarded: %v", protected)
	}
}

func TestLimerickComparisonActivitySafeProjection(t *testing.T) {
	a := &App{}
	reason := limerickComparisonReasonText("declined", 1, 2, "issue 1 still present in stanza 1: The invented theft remains.; regression in stanza 3 (fact): The blue lantern was lost.")
	projected := a.projectEvent(Event{Stage: "limerick correction", Detail: reason + "; original verdict retained"}, nil)
	if !strings.Contains(projected.Outcome, reason) || !strings.Contains(projected.Outcome, "The blue lantern was lost.") || projected.DocumentRevision == nil || *projected.DocumentRevision != 1 || projected.RewriteAttempt == nil || *projected.RewriteAttempt != 2 {
		t.Fatalf("safe comparison projection lacked concrete reason or revision/attempt: %+v", projected)
	}
	known, recap, full := limerickComparisonTestMaps()
	protected := evaluateLimerickComparisonForTest(protectedRegression, []ReviewFinding{{Severity: "major", Code: "fact", Description: "Remove invented theft.", Verified: true, Citations: []Citation{}}}, known, recap, full)
	if strings.Contains(protected.Detail, "PROTECTED_REGRESSION_DETAIL") {
		t.Fatalf("protected rationale surfaced: %q", protected.Detail)
	}
	protectedProjection := a.projectEvent(Event{Stage: "limerick correction", Detail: limerickComparisonReasonText("declined", 1, 2, protected.Detail) + "; original verdict retained"}, nil)
	if strings.Contains(protectedProjection.Outcome, "PROTECTED_REGRESSION_DETAIL") || !strings.Contains(protectedProjection.Outcome, "regression in stanza 1 (privacy)") {
		t.Fatalf("protected comparison projection wrong: %+v", protectedProjection)
	}
	unsafe := a.projectEvent(Event{Stage: "limerick correction", Detail: "comparison declined: revision 1 attempt 2: raw \"verse\" DETAIL"}, nil)
	if strings.Contains(unsafe.Outcome, "DETAIL") || !strings.Contains(unsafe.Outcome, "comparison declined") || unsafe.DocumentRevision == nil || *unsafe.DocumentRevision != 1 || unsafe.RewriteAttempt == nil || *unsafe.RewriteAttempt != 2 {
		t.Fatalf("unsafe comparison reason projected or lost neutral metadata: %+v", unsafe)
	}
	longReason := strings.Repeat("Keep the blue lantern with the party ", 5)
	long := evaluateLimerickComparisonForTest(fmt.Sprintf(`{"assessments":[{"issue_id":1,"status":"still_present","rationale":%q,"stanza":1,"citations":[]}],"regressions":[]}`, longReason), []ReviewFinding{{Severity: "major", Code: "fact", Description: "Remove invented theft.", Verified: true, Citations: []Citation{}}}, known, recap, full)
	if len(long.Detail) > 177 || !strings.Contains(long.Detail, "Keep the blue lantern") {
		t.Fatalf("long first comparison reason not bounded and usable: %q", long.Detail)
	}
	longProjection := a.projectEvent(Event{Stage: "limerick correction", Detail: limerickComparisonReasonText("declined", 1, 2, long.Detail) + "; original verdict retained"}, nil)
	if !strings.Contains(longProjection.Outcome, "Keep the blue lantern") || longProjection.DocumentRevision == nil || longProjection.RewriteAttempt == nil || strings.Contains(longProjection.Outcome, "diagnostic unavailable") {
		t.Fatalf("long first reason lost in projection: %+v", longProjection)
	}
	adopted := a.projectEvent(Event{Stage: "limerick correction", Detail: limerickComparisonReasonText("adopted", 1, 2, "issue 1 fixed: The invented theft is removed.")}, nil)
	if !strings.Contains(adopted.Outcome, "The invented theft is removed.") || adopted.DocumentRevision == nil || *adopted.DocumentRevision != 1 || adopted.RewriteAttempt == nil || *adopted.RewriteAttempt != 2 {
		t.Fatalf("adopted comparison projection lacked fix explanation: %+v", adopted)
	}
	verdict := a.projectEvent(Event{
		Stage:  "verdict",
		Detail: "limerick: accepted with warnings at rewrite cap (warn); prior verdict retained: " + reason,
		Review: &EventReview{Kind: "limerick", Revision: 1, State: "accepted with warnings", Highest: "major", Findings: []EventFinding{}},
	}, nil)
	if !strings.Contains(verdict.Outcome, reason) || !strings.Contains(verdict.Outcome, "The blue lantern was lost.") || verdict.DocumentRevision == nil || *verdict.DocumentRevision != 1 || verdict.RewriteAttempt == nil || *verdict.RewriteAttempt != 2 {
		t.Fatalf("terminal retained comparison projection lacked concrete reason or revision/attempt: %+v", verdict)
	}
}

func TestLimerickRetryAuditConfiguredCredentialDecline(t *testing.T) {
	const verse = "They gathered their things by the gate\nAnd took the lamp as their freight\nWith one final look\nAt the lamp that they took\nThey left with their light and their fate"
	calls := 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		calls++
		if req.Header.Get("Authorization") != "Bearer synthetic-secret" {
			t.Error("retry did not use configured credential")
		}
		var payload struct{ Messages []struct{ Content string } }
		if json.NewDecoder(req.Body).Decode(&payload) != nil || len(payload.Messages) != 2 ||
			!strings.Contains(payload.Messages[0].Content, "retry_feedback is optional data") ||
			!strings.Contains(payload.Messages[1].Content, "Keep the blue lantern with the party.") {
			t.Error("forwarded retry request lost prompt or retry_feedback")
		}
		modelResponse(w, `{"edits":[]}`)
	}, 1)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Documents = []Document{{Kind: "full", State: "accepted", Text: "The party left with the blue lantern."}}
	d := Document{Kind: "limerick", State: "revising", Text: verse, Used: 1}
	decline := Review{Verdict: "major", Findings: []ReviewFinding{{Severity: "major", Code: "fact", Description: "Keep the blue lantern with the party.", Verified: true, Citations: []Citation{}}}}
	feedback := a.limerickRetryFeedback(m, decline)
	if len(feedback) != 1 {
		t.Fatalf("decline produced no retry feedback: %v", feedback)
	}
	ev := []Evidence{{Coverage: []CueCoverage{{Cue: 1, Status: "evidence"}}}}
	if _, _, err := a.tryLimerickCorrection(&r, &d, m, nil, ev, decline, decline, "", feedback); err == nil {
		t.Fatal("unchanged retry patch accepted")
	}
	if calls != 1 {
		t.Fatalf("configured retry made %d model requests, want 1", calls)
	}
	events, err := a.events(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	forwarded := 0
	for _, e := range events {
		if e.Stage == "limerick correction" && e.Detail == limerickRetryForwarded {
			forwarded++
		}
	}
	if forwarded != 1 {
		t.Fatalf("configured decline handoff recorded %d retry audit markers, want 1", forwarded)
	}
	t.Setenv("UNSET_RETRY_AUDIT_KEY", "")
	m.Writer.CredentialEnv = "UNSET_RETRY_AUDIT_KEY"
	if _, _, err := a.tryLimerickCorrection(&r, &d, m, nil, ev, decline, decline, "", feedback); err == nil {
		t.Fatal("unconfigured retry request accepted")
	}
	events, err = a.events(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	forwarded = 0
	for _, e := range events {
		if e.Stage == "limerick correction" && e.Detail == limerickRetryForwarded {
			forwarded++
		}
	}
	if calls != 1 || forwarded != 1 {
		t.Fatalf("unconfigured retry recorded an audit marker or request: calls=%d markers=%d", calls, forwarded)
	}
}

func TestWholeStanzaEdits(t *testing.T) {
	const first = "A\r\nB\r\nC\r\nD\r\nEnd"
	const second = "Foxtrot\r\nG\r\nH\r\nI\r\nJ"
	const same = "One\nTwo\nThree\nFour\nFive"
	original := " \r\n" + first + "\r\n \r\n\r\n" + second + "\r\n"
	const replacement = "K\nL\nM\nN\nO"
	got, err := applyWriterEdits(original, stanzaPatch(2, replacement), 4096, false, true)
	if want := strings.Replace(original, second, strings.ReplaceAll(replacement, "\n", "\r\n"), 1); err != nil || got != want {
		t.Fatalf("lost untouched bytes: %q, %v", got, err)
	}
	identical := same + "\r\n \r\n\r\n" + same + "\r\n"
	got, err = applyWriterEdits(identical, stanzaPatch(2, replacement), 4096, false, true)
	if want := same + "\r\n \r\n\r\n" + replacement + "\r\n"; err != nil || got != want {
		t.Fatalf("identical stanzas were not selected by index: %q, %v", got, err)
	}
	got, err = applyWriterEdits(identical, `{"edits":[{"stanza":1,"lines":["K","L","M","N","O"]},{"stanza":2,"lines":["P","Q","R","S","T"]}]}`, 4096, false, true)
	if want := "K\nL\nM\nN\nO\r\n \r\n\r\nP\nQ\nR\nS\nT\r\n"; err != nil || got != want {
		t.Fatalf("indexed stanzas were reordered or cascaded: %q, %v", got, err)
	}
	for i, response := range []string{
		stanzaPatch(0, replacement),
		stanzaPatch(3, replacement),
		stanzaPatch(-1, replacement),
		`{"edits":[{"stanza":2,"lines":["K","L","M","N","O"]},{"stanza":2,"lines":["P","Q","R","S","T"]}]}`,
		`{"edits":[{"stanza":2,"lines":["K","L","M","N"]}]}`,
		`{"edits":[{"stanza":2,"lines":["K","L","M","N","O","P"]}]}`,
		`{"edits":[{"stanza":2,"lines":["K","L","M","N",""]}]}`,
		`{"edits":[{"stanza":2,"lines":["K","L","M","N","O\nP"]}]}`,
		`{"edits":[{"stanza":2,"lines":["K","L","M","N","# Heading"]}]}`,
		`{"edits":[{"before":"Placate","after":"Fix"}]}`,
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if got, err := applyWriterEdits(original, response, 4096, false, true); got != "" || err == nil {
				t.Fatal("accepted partial, expanded or invalid stanza edit")
			}
		})
	}
}
