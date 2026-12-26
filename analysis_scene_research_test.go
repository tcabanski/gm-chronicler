// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestResearchSceneFactsKeepsValidatedCurrentPlay(t *testing.T) {
	result := analysisResult{Facts: []EvidenceFact{}, Recap: []analysisCueRange{}, Memory: []analysisMemoryLead{}}
	var cues []SourceCue
	var want []researchSceneFact
	for i := 1; i <= 52; i++ {
		quote := fmt.Sprintf("Synthetic fact %d", i)
		text := quote
		if i == 17 {
			text += strings.Repeat(" é", 180)
		}
		cues = append(cues, SourceCue{Number: i, Text: text, Opening: i == 1})
		result.Facts = append(result.Facts, EvidenceFact{Fact: text, Citations: []Citation{{Cue: i, Quote: quote}}})
		if i != 1 {
			want = append(want, researchSceneFact{i, text})
		}
	}
	// The overlapping batch marks cue 1 as recap even though the first did not.
	overlap := analysisResult{Facts: result.Facts[1:2], Recap: []analysisCueRange{{1, 1}}, Memory: []analysisMemoryLead{}}
	if _, err := analysisEvidence(result, cues); err != nil {
		t.Fatal(err)
	}
	if _, err := analysisEvidence(overlap, cues[:2]); err != nil {
		t.Fatal(err)
	}
	if got := researchSceneFacts([]analysisBatch{{Initial: result}, {Initial: overlap}}); !slices.Equal(got, want) {
		t.Fatalf("got %d scene facts, want all %d non-recap facts in order", len(got), len(want))
	}
}

func TestSelectorSceneContextUsesRemainingBudget(t *testing.T) {
	var candidates []ContextNote
	for i := 0; i < 5; i++ {
		candidates = append(candidates, ContextNote{Path: fmt.Sprint(i), Text: strings.Repeat("x", 5999)})
	}
	candidates = append(candidates, ContextNote{Path: "5", Text: strings.Repeat("x", 1999)}) // Exactly 32,000 bytes.
	pool := append(slices.Clone(candidates), ContextNote{Path: "6", Text: "overflow"})
	scene := []researchSceneFact{{1, strings.Repeat("a", 3000)}, {2, strings.Repeat("b", 3000)}, {3, `é < & " \`}}
	for _, tc := range []struct {
		name  string
		start int
	}{{"all fit", 0}, {"ending fits exactly", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			want := researchInput{Topics: []string{"synthetic"},
				CurrentPlay: scene[tc.start:], Candidates: candidates, SelectionLimit: 8, FollowUpAllowed: true}
			calls := 0
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				calls++
				var request struct{ Messages []struct{ Content string } }
				if err := json.NewDecoder(req.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
					t.Error("invalid model request", err)
					return
				}
				var got researchInput
				if err := json.Unmarshal([]byte(request.Messages[1].Content), &got); err != nil {
					t.Error(err)
					return
				}
				if !slices.Equal(got.Candidates, want.Candidates) || !slices.Equal(got.CurrentPlay, want.CurrentPlay) {
					t.Errorf("wrong selector context: got %d/%d candidates and %d/%d scene facts", len(got.Candidates), len(want.Candidates), len(got.CurrentPlay), len(want.CurrentPlay))
				}
				modelResponse(w, `{"select":[],"follow_up":[]}`)
			}, 1)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			// Set the route context to the actual JSON size plus existing framing and retry headroom.
			m.Evidence.ContextTokens = len(encoded) + len(researchSelectionVersion) + len(researchSelectionPrompt) + len(m.Evidence.Prompt) + 256 + 512 + m.Evidence.MaxTokens + 1024
			data, err := runData(r)
			if err != nil {
				t.Fatal(err)
			}
			in := want
			in.Candidates, in.CurrentPlay = nil, scene
			if _, _, err := a.selectResearch(&r, m, &data, in, pool); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("selector calls = %d, want 1", calls)
			}
		})
	}
}

func TestSceneResearchFollowUp(t *testing.T) {
	const early = "The crew compares the pressure readings."
	const middle = "The exterior valve closes without a signal."
	const final = "A ceramic collar blocks the bypass; the inlet remains inaccessible."
	const decoy = "The training display shows a mock bypass."
	const reference = "Ceramic collar: the serial plate is beneath the flange."
	const adjacent = "SYNTHETIC_PRIVATE_ADJACENT"
	const recap = "SYNTHETIC_PRIOR_RECAP"
	const memory = "SYNTHETIC_PRIVATE_MEMORY"
	var calls []string
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Error("invalid model request", err)
			return
		}
		system, body := request.Messages[0].Content, request.Messages[1].Content
		if strings.HasPrefix(system, researchSelectionVersion+"\n") || strings.HasPrefix(system, researchSelectionVersion+"-corrected\n") {
			var in researchInput
			if err := json.Unmarshal([]byte(body), &in); err != nil {
				t.Error(err)
				return
			}
			if want := []researchSceneFact{{2, early}, {3, middle}, {5, final}}; !slices.Equal(in.CurrentPlay, want) {
				t.Error("selector did not receive chronological scene context through the stopping point", in.CurrentPlay)
			}
			for _, excluded := range []string{adjacent, recap, memory, `"dialogue"`, `"quote"`} {
				if strings.Contains(body, excluded) {
					t.Error("selector received excluded input", excluded)
				}
			}
			corrected := strings.HasPrefix(system, researchSelectionVersion+"-corrected\n")
			if in.FollowUpAllowed {
				calls = append(calls, "select")
				if len(in.Candidates) != 1 || in.Candidates[0].Text != decoy || in.SelectionLimit != 8 {
					t.Error("unexpected first pool", in)
				}
				if !corrected {
					modelResponse(w, `{"select":[],"follow_up":["BYPASS!"]}`) // normalized repeat of an initial topic
					return
				}
				modelResponse(w, `{"select":[],"follow_up":["ceramic collar"]}`)
				return
			}
			calls = append(calls, "follow-up")
			if len(in.Candidates) != 1 || in.Candidates[0].Text != reference || !slices.Contains(in.Topics, "ceramic collar") {
				t.Error("missing focused follow-up", in)
			}
			if !corrected {
				modelResponse(w, `{"select":[1],"follow_up":["serial plate"]}`) // a third search is forbidden
				return
			}
			modelResponse(w, `{"select":[1],"follow_up":[]}`)
			return
		}
		if request.Model == "verifier" {
			calls = append(calls, "verifier")
			var in analysisInput
			if err := json.Unmarshal([]byte(body), &in); err != nil || len(in.Research) != 1 || in.Research[0].Text != reference || strings.Contains(body, decoy) || strings.Contains(body, memory) {
				t.Error("verifier did not receive exactly the selected research", err)
			}
			modelResponse(w, cleanVerification)
			return
		}
		calls = append(calls, "analyst")
		var in analysisInput
		if err := json.Unmarshal([]byte(body), &in); err != nil || len(in.Dialogue) != 5 || in.Dialogue[4].Text != final {
			t.Error("analyst did not receive complete dialogue", err)
		}
		modelResponse(w, `{"facts":[{"fact":"`+early+`","citations":[{"cue":2}]},{"fact":"`+middle+`","citations":[{"cue":3}]},{"fact":"`+final+`","citations":[{"cue":4},{"cue":5}]}],"recap":[{"start":1,"end":1}],"queries":["pressure readings","exterior valve","bypass"],"memory":[{"kind":"state","text":"`+memory+`","cues":[4]}]}`)
	}, 5)
	campaign := libraryTestCampaign(t, a, "Synthetic scene research")
	for _, text := range []string{decoy, reference} {
		libraryTestSource(t, a, campaign.ID, "reference", "current", 0, "", SourcePart{Text: text, Locator: "Lines 1–1", Start: 1, End: 1})
	}
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier := m.Reviewer
	verifier.Model = "verifier"
	m.Verifier = &verifier
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	r.CampaignID, r.Number, r.Status, r.Standalone = campaign.ID, 2, "ready", true
	data.Settings = campaign.settings()
	cues := []SourceCue{{Number: 1, Text: recap, Opening: true}, {Number: 2, Text: early}, {Number: 3, Text: middle}, {Number: 4, Text: "We cannot enter here. " + adjacent}, {Number: 5, Text: final}}
	if err := a.wholeSession(&r, m, &data, cues); err != nil {
		t.Fatal(err)
	}
	if want := []string{"analyst", "select", "select", "follow-up", "follow-up", "verifier"}; !slices.Equal(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if len(data.Consulted) != 2 || len(data.Analysis.ResearchSelected) != 1 || !finishedAnalysis(data, cues) {
		t.Fatal("missing trace, selection or validated ledger")
	}
}
