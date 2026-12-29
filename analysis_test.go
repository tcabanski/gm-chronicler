// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
)

const cleanVerification = `{"drop":[],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[]}`

func TestWholeCueReferences(t *testing.T) {
	t.Setenv("SYNTHETIC_CUE_KEY", "synthetic-secret-token")
	route := ModelRoute{CredentialEnv: "SYNTHETIC_CUE_KEY"}
	long := strings.Repeat("界", 200) + " The gate opened."
	cues := []SourceCue{
		{Number: 41, Opening: true, Text: "Previously we fled."},
		{Number: 42, Text: "  The mage takes the lantern.\n"},
		{Number: 43, Text: long},
		{Number: 44, Text: " \t "},
		{Number: 45, Text: "Old play.", Recap: true},
		{Number: 46, Text: "synthetic-secret-token"},
	}
	parse := func(citations string) (analysisResult, error) {
		var result analysisResult
		err := strictAnalysisJSON(`{"facts":[{"fact":"A beat.","citations":`+citations+`}],"queries":[],"recap":[{"start":41,"end":41}],"memory":[]}`, &result)
		return result, err
	}
	validate := func(result analysisResult, excerpts map[int][]string) error {
		if err := normalizeAnalysisFacts(result.Facts, cues, route, excerpts); err != nil {
			return err
		}
		_, err := analysisEvidence(result, cues)
		return err
	}
	result, err := parse(`[{"cue":43},{"cue":42},{"cue":42}]`)
	if err != nil || validate(result, nil) != nil {
		t.Fatal("valid cue references rejected", err)
	}
	got := result.Facts[0].Citations
	if len(got) != 2 || got[0] != (Citation{42, cues[1].Text}) || got[1] != (Citation{43, long[:510]}) || !utf8.ValidString(got[1].Quote) || cueAnchor(long) != got[1].Quote {
		t.Fatal("anchors not exact, bounded, or deterministic", got)
	}
	for _, invalid := range []string{
		`[]`, `[{"cue":0}]`, `[{"cue":40}]`, `[{"cue":44}]`, `[{"cue":45}]`, `[{"cue":46}]`,
		`[{"cue":42},{"cue":41}]`, `[{"cue":42},{"cue":45}]`, `[{"cue":42,"quote":""}]`,
		`[{"cue":42,"quote":"  "}]`, `[{"cue":42,"quote":null}]`, `[{"cue":42,"quote":false}]`, `[{"cue":42,"quote":"Old play."}]`,
		`[{"cue":42},{"cue":42,"quote":"false"}]`, `[{"cue":42,"cue":43}]`, `[{"cue":42,"extra":1}]`,
	} {
		result, err := parse(invalid)
		if err == nil && validate(result, nil) == nil {
			t.Fatalf("accepted invalid citations %s", invalid)
		}
	}
	for _, citations := range []string{`[{"cue":42}]`, `[{"cue":42,"quote":"lantern"}]`, `[{"cue":43,"quote":"The gate opened."}]`} {
		result, err := parse(citations)
		if err != nil || validate(result, map[int][]string{42: {"The mage takes the lantern."}}) == nil {
			t.Fatalf("global accepted unavailable excerpt %s", citations)
		}
	}
	result, _ = parse(`[{"cue":42,"quote":"The mage takes the lantern."}]`)
	if err := validate(result, map[int][]string{42: {"The mage takes the lantern."}}); err != nil {
		t.Fatal(err)
	}
	result, _ = parse(`[{"cue":42}]`)
	if _, err := analysisEvidence(result, cues); err == nil {
		t.Fatal("saved evidence accepted unresolved reference")
	}
	result.Facts[0].Fact = " "
	if validate(result, nil) == nil {
		t.Fatal("accepted blank fact")
	}
	base, _ := parse(`[{"cue":42}]`)
	if err := validate(base, nil); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		`[{"index":1,"fact":{"fact":"Beat","citations":[{"cue":42,"quote":""}]}}]`,
		`[{"index":1,"fact":{"fact":"Beat","citations":[{"cue":42,"quote":"Old play."}]}}]`,
		`[{"index":1,"fact":{"fact":"Beat","citations":[{"cue":41}]}}]`,
		`[{"index":42,"fact":{"fact":"Beat","citations":[{"cue":42}]}}]`,
	} {
		var patch analysisVerification
		text := strings.Replace(cleanVerification, `"replace":[]`, `"replace":`+invalid, 1)
		if strictAnalysisJSON(text, &patch) == nil && normalizeVerification(&patch, cues, route, nil) == nil {
			if _, err := applyVerification(base, patch, cues, false); err == nil {
				t.Fatalf("accepted invalid replacement %s", invalid)
			}
		}
	}
	for _, prompt := range []string{analystPrompt, verifierPrompt} {
		if strings.Contains(prompt, `"quote":`) || !strings.Contains(prompt, `{"cue":42} ONLY`) {
			t.Fatal("whole dialogue prompt does not request cue-only citations")
		}
	}
	if !strings.Contains(reconcilePrompt, `"quote":"exact supplied excerpt"`) || !strings.Contains(verifierPrompt, "entire numbered turn") {
		t.Fatal("missing excerpt or semantic support rules")
	}
}

func TestWholeAnalysisCoverageAndCorrections(t *testing.T) {
	cues := []SourceCue{{Number: 1, Opening: true, Speaker: "GM", Text: "Last time we fled."}, {Number: 2, Speaker: "Mage", Text: "I take the lantern."}, {Number: 3, Speaker: "GM", Text: "The gate opens."}, {Number: 4, Text: "Quiet pause."}}
	base := analysisResult{Facts: []EvidenceFact{{"The mage takes the lantern.", []Citation{{2, "take the lantern"}}}}, Recap: []analysisCueRange{{1, 1}}, Memory: []analysisMemoryLead{{"thread", "Provisional lead", []int{2}}}}
	var patch analysisVerification
	if err := strictJSON(`{"drop":[],"replace":[],"add":[{"fact":"The gate opens.","citations":[{"cue":3,"quote":"gate opens"}]}],"recap_add":[],"recap_remove":[],"memory":[{"kind":"state","text":"Possibility only","cues":[3]}]}`, &patch); err != nil {
		t.Fatal(err)
	}
	verified, err := applyVerification(base, patch, cues, false)
	if err != nil {
		t.Fatal(err)
	}
	e, err := analysisEvidence(verified, cues)
	if err != nil || !reflect.DeepEqual(e.Coverage, []CueCoverage{{1, "recap"}, {2, "evidence"}, {3, "evidence"}, {4, "no_event"}}) || len(e.Facts) != 2 || len(base.Facts) != 1 || verified.Memory[0].Text == base.Memory[0].Text {
		t.Fatalf("bad reconstructed evidence: %+v; %v", e, err)
	}
	for _, text := range []string{
		`{"drop":[1,1],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[]}`,
		`{"drop":[9],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[]}`,
		`{"drop":[],"replace":[],"add":[{"fact":"Invented","citations":[{"cue":3,"quote":"gate closes"}]}],"recap_add":[],"recap_remove":[],"memory":[]}`,
		`{"drop":[],"replace":[],"add":[{"fact":"Recap as play","citations":[{"cue":1,"quote":"we fled"}]}],"recap_add":[],"recap_remove":[],"memory":[]}`,
		`{"drop":[],"replace":[],"add":[],"recap_add":[{"start":3,"end":3}],"recap_remove":[],"memory":[]}`,
		`{"drop":[],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[{"kind":"state","text":"bad cue","cues":[0]}]}`,
	} {
		patch = analysisVerification{}
		if strictJSON(text, &patch) != nil {
			t.Fatal("bad test patch")
		}
		if _, err := applyVerification(base, patch, cues, false); err == nil {
			t.Fatalf("accepted unsafe patch %s", text)
		}
	}
}

func TestFreshOptionalMemoryOnly(t *testing.T) {
	cues := []SourceCue{{Number: 1, Opening: true, Text: "Earlier."}, {Number: 2, Text: "Current."}, {Number: 3, Text: " "}, {Number: 4, Text: "Recap.", Recap: true}}
	base := analysisResult{Facts: []EvidenceFact{}, Recap: []analysisCueRange{}, Memory: []analysisMemoryLead{}}
	var patch analysisVerification
	if err := strictJSON(cleanVerification, &patch); err != nil {
		t.Fatal(err)
	}
	patch.RecapAdd = []analysisCueRange{{1, 1}}
	patch.Memory = []analysisMemoryLead{{"state", "bad", []int{1, 2}}, {"state", "bad", []int{3}}, {"state", "bad", []int{4}}, {"state", "good", []int{2}}}
	if _, err := applyVerification(base, patch, cues, false); err == nil {
		t.Fatal("strict saved validation accepted invalid memory")
	}
	var excluded int
	result, err := applyVerificationWithMemory(base, patch, cues, false, &excluded)
	if err != nil || excluded != 3 || len(result.Memory) != 1 || result.Memory[0].Text != "good" || len(patch.Memory) != 4 {
		t.Fatal("fresh memory exclusion failed", result, excluded, err)
	}
	patch.Memory = nil
	if _, err := applyVerificationWithMemory(base, patch, cues, false, &excluded); err == nil {
		t.Fatal("missing required memory accepted")
	}
}

func TestWholeAnalysisOverlapAndBudget(t *testing.T) {
	m := &Models{WholeInputBytes: 9000, Evidence: ModelRoute{MaxTokens: 1000}, Verifier: &ModelRoute{MaxTokens: 1000}}
	var cues []SourceCue
	for i := 1; i <= 30; i++ {
		cues = append(cues, SourceCue{Number: i, Speaker: "GM", Text: strings.Repeat("dialogue ", 90)})
	}
	end := m.analysisEnd(analysisInput{}, cues, 0)
	if end < 2 || end >= len(cues) {
		t.Fatalf("expected bounded range, got %d", end)
	}
	start := end - min(8, end/2)
	if start >= end || m.analysisEnd(analysisInput{}, cues, start) <= end {
		t.Fatal("range failed to overlap and advance")
	}
	f := EvidenceFact{"A beat", []Citation{{end, "dialogue"}}}
	v := analysisResult{Facts: []EvidenceFact{f}, Recap: []analysisCueRange{}, Memory: []analysisMemoryLead{}}
	combined, _ := combineAnalysis([]analysisBatch{{Range: analysisCueRange{1, end}, Verified: &v}, {Range: analysisCueRange{start + 1, end + 1}, Verified: &v}}, cues)
	if len(combined.Facts) != 1 {
		t.Fatal("overlap counted as separate evidence")
	}
	var patch analysisVerification
	if strictJSON(cleanVerification, &patch) != nil {
		t.Fatal("bad fixture")
	}
	patch.Add = []EvidenceFact{{"Added globally", []Citation{{1, "dialogue"}}}}
	if _, err := applyVerification(combined, patch, cues, true); err == nil {
		t.Fatal("global reconciliation invented a new beat")
	}
	// Ranked research may force a second partition after the analyst has read
	// larger windows. Every cited span must still fit at least one verifier call.
	base := analysisInput{Context: []ContextNote{{Path: "Synthetic research", Text: strings.Repeat("reference ", 180)}}}
	batch := analysisBatch{Range: analysisCueRange{1, 30}, Initial: analysisResult{Facts: []EvidenceFact{{"Crossing beat", []Citation{{4, "dialogue"}, {6, "dialogue"}}}}, Recap: []analysisCueRange{}}}
	ranges, err := m.verificationRanges(base, batch, cues)
	if err != nil || len(ranges) < 2 || ranges[0].Range.Start != 1 || ranges[len(ranges)-1].Range.End != 30 {
		t.Fatalf("bad verifier split: %v %v", ranges, err)
	}
	found := false
	for i, r := range ranges {
		if i > 0 && r.Range.Start > ranges[i-1].Range.End {
			t.Fatal("missing verification overlap")
		}
		found = found || len(r.Initial.Facts) > 0
	}
	if !found {
		t.Fatal("fact lost across verifier split")
	}
	batch.Initial.Facts[0].Citations = []Citation{{1, "dialogue"}, {30, "dialogue"}}
	if _, err = m.verificationRanges(base, batch, cues); err == nil {
		t.Fatal("silently clipped an oversized fact span")
	}
	m.Evidence.ContextTokens = 10000
	m.Evidence.MaxTokens = 5000
	if !m.fits(m.Evidence, "version", "prompt", 4000) {
		t.Fatal("route context tokens mixed into byte budget")
	}
	m.WholeInputBytes = 5000
	if m.fits(m.Evidence, "version", "prompt", 5000) {
		t.Fatal("byte budget not enforced")
	}
}

func TestWholeOversizedReconciliation(t *testing.T) {
	analysts, verifiers, global := 0, 0, 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		var input analysisInput
		if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 || json.Unmarshal([]byte(request.Messages[1].Content), &input) != nil {
			t.Error("bad window request")
			return
		}
		if request.Model == "evidence" {
			analysts++
			out := analysisResult{Facts: []EvidenceFact{}, Recap: []analysisCueRange{}, Queries: []string{"lantern"}, Memory: []analysisMemoryLead{}}
			for _, turn := range input.Dialogue {
				if turn.Cue%5 == 0 {
					out.Facts = append(out.Facts, EvidenceFact{fmt.Sprintf("Beat %d.", turn.Cue), []Citation{{turn.Cue, "dialogue"}}})
				}
			}
			b, _ := json.Marshal(out)
			modelResponse(w, string(b))
			return
		}
		if len(input.Dialogue) == 0 {
			global++
			if len(input.Facts) != 6 {
				t.Error("global ledger did not deduplicate overlapping beats", len(input.Facts))
			}
		} else {
			verifiers++
		}
		modelResponse(w, cleanVerification)
	}, 30)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier := m.Reviewer
	verifier.Model = "verifier"
	m.Verifier = &verifier
	m.WholeInputBytes = 9000
	cues, err := a.cues(r)
	if err != nil {
		t.Fatal(err)
	}
	for i := range cues {
		cues[i].Text = strings.Repeat("dialogue ", 90)
	}
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Status = "ready"
	if err = a.wholeSession(&r, m, &data, cues); err != nil {
		t.Fatal(err)
	}
	e, covered, err := evidencePrefix(data, cues)
	if err != nil || covered != len(cues) || len(e) != 1 || len(e[0].Facts) != 6 || analysts < 2 || verifiers < 2 || global != 1 {
		t.Fatalf("incomplete global reconciliation: %d %d %d %d %v", analysts, verifiers, global, covered, err)
	}
}

func TestWholeModelRouteAndOversizedDocuments(t *testing.T) {
	calls := 0
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) { calls++; modelResponse(w, "unexpected") })
	verifier := m.Evidence
	m.Verifier = &verifier
	if m.Validate() == nil {
		t.Fatal("accepted self-verification")
	}
	verifier.Model = "verifier"
	verifier.ContextTokens = verifier.MaxTokens
	if m.Validate() == nil {
		t.Fatal("invalid verifier context accepted")
	}
	verifier.ContextTokens = 0
	m.WholeInputBytes = 5000
	in := DocumentInput{Kind: "full", Title: "Synthetic", whole: true, SourceCues: []SourceCue{{Number: 1, Text: strings.Repeat("never clip ", 1000)}}, Evidence: []Evidence{{Facts: []EvidenceFact{{"A beat", []Citation{{1, "never clip"}}}}}}}
	if _, _, err := m.Write(context.Background(), in); err == nil || !strings.Contains(err.Error(), "input size limit") {
		t.Fatalf("oversized writer: %v", err)
	}
	if _, _, err := m.Review(context.Background(), in, "Candidate"); err == nil || !strings.Contains(err.Error(), "input size limit") {
		t.Fatalf("oversized reviewer: %v", err)
	}
	if calls != 0 {
		t.Fatal("oversized request reached provider")
	}
}

func TestWholeConsultedRouting(t *testing.T) {
	const note = "SYNTHETIC_PRIVATE_REFERENCE"
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("bad request")
			return
		}
		body := req.Messages[1].Content
		if strings.Contains(body, note) || !strings.Contains(body, "Corrected name.") || !strings.Contains(body, "Earlier play.") {
			t.Error("wrong private research routing", req.Model)
		}
		if req.Model == "reviewer" {
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		} else {
			modelResponse(w, "The mage leaves.")
		}
	})
	verifier := m.Evidence
	verifier.Model = "verifier"
	m.Verifier = &verifier
	source := libraryEntry{librarySource: librarySource{ID: "synthetic-control", Name: "GM correction", Role: "correction", Scope: "current", Revision: 1}}
	control := libraryNote(source, libraryHit{Text: "Corrected name."})
	pin, _ := json.Marshal(libraryPin{Number: 2, Sources: []libraryEntry{source}})
	r := Run{Number: 2}
	setData(&r, RunData{Analysis: &wholeAnalysis{Complete: true}, Research: pin, Consulted: []ContextNote{control, {Path: "Reference", Text: note}}, Context: note, Aggregate: "# 1: Prior\nEarlier play.\n# 2: Later\n" + note})
	in := documentInput(r, Document{Kind: "full"}, []SourceCue{{Number: 1, Text: "I leave."}}, []Evidence{{Facts: []EvidenceFact{{"The mage leaves.", []Citation{{1, "leave"}}}}}}, m)
	if _, _, err := m.Write(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Review(context.Background(), in, "The mage leaves."); err != nil {
		t.Fatal(err)
	}
}

func TestWholeGenerate(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	const privateLead = "SYNTHETIC_PRIVATE_LEAD"
	const privateReview = "SYNTHETIC_PRIVATE_REVIEW"
	const privateSuggestion = "SYNTHETIC_PRIVATE_SUGGESTION"
	const invalid = "SYNTHETIC_REJECTED_ANALYSIS"
	const adjacent = "SYNTHETIC_PRIVATE_ADJACENT"
	const chatter = "SYNTHETIC_IRRELEVANT_CHATTER"
	const rejectedLead = "SYNTHETIC_INVALID_LEAD"
	analyses, fullReviews := 0, 0
	var fullReviewInput DocumentInput
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(req.Body).Decode(&request) != nil || len(request.Messages) != 2 {
			t.Error("bad request")
			return
		}
		body := request.Messages[1].Content
		prompt := request.Messages[0].Content
		call := request.Model
		switch {
		case request.Model == "writer" && strings.HasPrefix(prompt, compressorVersion+"\n"):
			call = "compressor"
		case request.Model == "reviewer" && strings.HasPrefix(prompt, fullComparisonVersion+"\n"):
			call = "compare"
		}
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		if strings.Contains(body, privateLead) || strings.Contains(body, privateReview) || strings.Contains(body, invalid) {
			t.Error("private analysis or rejected response forwarded", request.Model)
		}
		switch request.Model {
		case "evidence":
			if strings.HasPrefix(prompt, outlineVersion+"\n") {
				var in outlineInput
				if json.Unmarshal([]byte(body), &in) != nil || len(in.VerifiedFacts) != 7 {
					t.Error("outline analyst missing verified facts")
				}
				modelResponse(w, fixtureOutlineResponse(t, body))
				return
			}
			mu.Lock()
			analyses++
			analysisCalls := analyses
			mu.Unlock()
			var input analysisInput
			if json.Unmarshal([]byte(body), &input) != nil || len(input.Dialogue) != 8 || input.Dialogue[7].Text != "Beat 8." || input.Dialogue[0].Speaker != "Speaker" {
				t.Error("analyst missing full dialogue")
			}
			if analysisCalls == 1 {
				modelResponse(w, `{"facts":[{"fact":"Beat 2 happened.","citations":[{"cue":2,"quote":"`+invalid+`"}]}],"recap":[],"queries":[],"memory":[]}`)
				return
			}
			result := analysisResult{Facts: []EvidenceFact{}, Recap: []analysisCueRange{{1, 1}}, Queries: []string{"lantern"}, Memory: []analysisMemoryLead{{"thread", privateLead, []int{2}}, {"thread", privateLead, []int{2}}, {"thread", rejectedLead, []int{1, 2}}, {"state", rejectedLead, []int{2, 2}}, {"state", rejectedLead, []int{99}}, {"state", rejectedLead, []int{}}}}
			for i := 2; i <= 7; i++ {
				fact := fmt.Sprintf("Beat %d happened.", i)
				if i <= 3 {
					fact = fmt.Sprintf("Beat %d never happened.", i)
				}
				result.Facts = append(result.Facts, EvidenceFact{fact, []Citation{{i, ""}}})
			}
			b, _ := json.Marshal(result)
			modelResponse(w, strings.ReplaceAll(string(b), `,"quote":""`, ""))
		case "verifier":
			var input analysisInput
			if json.Unmarshal([]byte(body), &input) != nil || len(input.Dialogue) != 8 || len(input.Facts) != 6 {
				t.Error("verifier missing full independent input")
			}
			if !strings.Contains(input.Facts[0].Citations[0].Quote, adjacent) || !strings.Contains(input.Dialogue[2].Text, chatter) {
				t.Error("verifier missing literal anchors or adjacent dialogue")
			}
			modelResponse(w, `{"drop":[2],"replace":[{"index":1,"fact":{"fact":"Beat 2 happened.","citations":[{"cue":2}]}}],"add":[{"fact":"Beat 3 happened.","citations":[{"cue":3}]},{"fact":"Beat 8 happened.","citations":[{"cue":8}]}],"recap_add":[],"recap_remove":[],"memory":[{"kind":"state","text":"`+privateLead+`","cues":[8]},{"kind":"state","text":"`+privateLead+`","cues":[8]},{"kind":"state","text":"`+rejectedLead+`"},{"kind":"state","text":"`+rejectedLead+`","cues":[1]},{"kind":"state","text":"`+rejectedLead+`","cues":[9]}]}`)
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer request")
			}
			if in.Kind == "full" {
				if len(in.Dialogue) != 8 || !in.Dialogue[0].Recap || len(in.SourceCues) != 0 || len(in.Evidence) != 1 || len(in.Evidence[0].Facts) != 7 || in.Outline == nil || in.Outline.Version != outlineCanonicalVersion || strings.Contains(body, "scene_plan") {
					t.Error("full writer missing compact marked dialogue or outline backbone")
				}
				if strings.HasPrefix(request.Messages[0].Content, compressorVersion+"\n") {
					if in.Previous != "The party left. They left without delay." || in.Feedback != nil || in.Dialogue[7].Text != "Beat 8." || len(in.Evidence) != 1 || len(in.Evidence[0].Facts) != 7 || strings.Contains(body, "scene_plan") {
						t.Error("whole compressor lost verified evidence/dialogue or did not follow correction")
					}
					modelResponse(w, `{"edits":[{"before":" They left without delay.","after":""}]}`)
					return
				}
				if in.Previous != "" {
					modelResponse(w, `{"edits":[{"before":" Extra line.","after":""}]}`)
					return
				}
				modelResponse(w, "The party left. They left without delay. Extra line.")
				return
			}
			if in.Backbone != "The party left." || len(in.Dialogue) != 0 || len(in.Evidence) != 0 || strings.Contains(body, adjacent) || strings.Contains(body, chatter) {
				t.Error("derived writer received unaccepted sources")
			}
			if in.Kind == "teaser" && in.Outline != nil || in.Kind != "teaser" && (in.Outline == nil || in.Outline.Version != outlineCanonicalVersion) {
				t.Error("derived writer outline disclosure wrong", in.Kind)
			}
			switch {
			case in.Style == "limerick":
				if len(in.Stanzas) > 0 {
					modelResponse(w, `{"edits":[]}`)
				} else {
					modelResponse(w, "One\nTwo\nThree\nFour\nFive")
				}
			case in.Kind == "teaser":
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			default:
				modelResponse(w, "The party left.")
			}
		case "reviewer":
			if strings.HasPrefix(prompt, outlineReviewVersion) {
				var in struct {
					Input     outlineInput   `json:"input"`
					Candidate string         `json:"candidate"`
					Dialogue  []dialogueTurn `json:"dialogue"`
				}
				if json.Unmarshal([]byte(body), &in) != nil || in.Candidate == "" || len(in.Input.VerifiedFacts) != 7 || len(in.Dialogue) != 8 {
					t.Error("outline review missing candidate, verified facts or dialogue")
				}
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
				return
			}
			if fixtureSelectLimerick(w, request.Messages[0].Content) {
				return
			}
			if strings.HasPrefix(request.Messages[0].Content, fullComparisonVersion+"\n") {
				mu.Lock()
				prior := fullReviewInput
				mu.Unlock()
				var in compressionComparison
				if json.Unmarshal([]byte(body), &in) != nil || in.Original != "The party left. They left without delay." || in.Compressed != "The party left." || in.Input.Previous != "" || in.Input.Feedback != nil || len(in.Input.SourceCues) != 0 || len(in.Input.Dialogue) != 8 || !in.Input.Dialogue[0].Recap || in.Input.Dialogue[7].Text != "Beat 8." || len(in.Input.Evidence) != 1 || len(in.Input.Evidence[0].Facts) != 7 || len(in.Input.Evidence[0].Coverage) != 0 || !reflect.DeepEqual(in.Input.Dialogue, prior.Dialogue) || !reflect.DeepEqual(in.Input.Evidence, prior.Evidence) {
					t.Error("comparison must keep both texts and match the ordinary review's marked dialogue and compact evidence, including citations")
				} else {
					for i, turn := range in.Input.Dialogue {
						if turn.Cue != i+1 || turn.Recap != (i == 0) {
							t.Errorf("comparison changed turn number or recap marker at index %d", i)
						}
					}
					for _, fact := range in.Input.Evidence[0].Facts {
						if len(fact.Citations) != 1 || fact.Citations[0].Quote == "" {
							t.Error("comparison lost a verified citation")
						}
					}
				}
				modelResponse(w, `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"`+privateSuggestion+`","verified":true,"citations":[]}]}`)
				return
			}
			var in struct {
				Input     DocumentInput
				Candidate string
			}
			if json.Unmarshal([]byte(body), &in) != nil || len(in.Input.Dialogue) != 8 || !in.Input.Dialogue[0].Recap || len(in.Input.SourceCues) != 0 || in.Input.Previous != "" || in.Input.Feedback != nil {
				t.Error("reviewer missing independent full compact dialogue")
			}
			if in.Input.Kind == "full" {
				mu.Lock()
				fullReviewInput = in.Input
				fullReviews++
				reviewCalls := fullReviews
				mu.Unlock()
				if reviewCalls >= 2 {
					modelResponse(w, `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"`+privateSuggestion+`","verified":true,"citations":[]}]}`)
					return
				}
				if reviewCalls == 1 {
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"`+privateReview+`","verified":true,"citations":[]}]}`)
					return
				}
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model", request.Model)
		}
	}, 8)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier, planner := m.Reviewer, m.Writer
	verifier.Model = "verifier"
	planner.Model, planner.Endpoint, planner.CredentialEnv = "legacy-planner", "https://unused.invalid/v1/chat/completions", "SYNTHETIC_UNAVAILABLE_PLANNER_KEY"
	m.Verifier, m.LegacyPlanner = &verifier, &planner
	encoded, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r.ModelRevision = hash(encoded)
	if _, err = a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encoded, stamp()); err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	for i := 1; i <= 8; i++ {
		text := fmt.Sprintf("Beat %d.", i)
		if i == 2 {
			text += " " + adjacent
		}
		if i == 3 {
			text += " " + chatter
		}
		fmt.Fprintf(&source, "%d\n00:00:00,000 --> 00:00:01,000\nSpeaker: %s\n\n", i, text)
	}
	if err = os.WriteFile(a.archivePath(r), []byte(source.String()), 0600); err != nil {
		t.Fatal(err)
	}
	data, _ := runData(r)
	data.SourceHash = hash([]byte(source.String()))
	setData(&r, data)
	r.Status = "ready"
	if err = a.save(&r, "test", "v2 ready"); err != nil {
		t.Fatal(err)
	}
	if err = a.generate(&r); err != nil {
		t.Fatal(err)
	}
	wantCalls := []string{"evidence", "evidence", "verifier", "evidence", "reviewer", "writer", "reviewer", "writer", "reviewer", "compressor", "compare"}
	mu.Lock()
	observedAnalyses, observedFullReviews := analyses, fullReviews
	observedCalls := append([]string(nil), calls...)
	mu.Unlock()
	if !allAccepted(r) || observedAnalyses != 2 || observedFullReviews != 2 || findDoc(&r, "full").Used != 1 || len(observedCalls) < len(wantCalls) || !reflect.DeepEqual(observedCalls[:len(wantCalls)], wantCalls) {
		t.Fatalf("unexpected generation: %v", observedCalls)
	}
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err = runData(stored)
	if err != nil || data.Analysis == nil || !data.Analysis.Complete || len(data.Analysis.Batches) != 1 || !strings.Contains(string(data.Memory), privateLead) {
		t.Fatal("private verification audit not durable", err)
	}
	if data.Outline == nil || data.Outline.Accepted == nil || data.Outline.Attempt != 0 || data.Outline.Candidate == "" || data.Outline.Verdict == "" {
		t.Fatal("accepted outline not durable", data.Outline)
	}
	if data.Analysis.ExcludedLeads != 9 || len(data.Analysis.Batches[0].Initial.Memory) != 1 || len(data.Analysis.VerifiedRanges[0].Correction.Memory) != 1 {
		t.Fatal("optional leads were not excluded and counted", data.Analysis.ExcludedLeads)
	}
	if strings.Contains(string(stored.Internal), invalid) || strings.Contains(string(stored.Internal), privateReview) || strings.Contains(string(stored.Internal), rejectedLead) {
		t.Fatal("unsafe rejected or reviewer text retained")
	}
	events, err := a.events(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	full := findDoc(&stored, "full")
	matched := 0
	for _, e := range events {
		if e.Run == r.ID && e.Review != nil && e.Review.Kind == "full" && e.Review.Revision == full.Revision {
			matched++
			if e.Stage != "verdict" || e.Review.State != full.State || e.Review.Highest != "suggestion" || len(e.Review.Findings) != 1 || e.Review.Findings[0] != (EventFinding{Severity: "suggestion", Code: "editorial", Description: "See saved candidate review"}) {
				t.Fatalf("incorrect or unredacted compressed verdict: %+v", e.Review)
			}
		}
	}
	if full.Revision != 3 || matched != 1 {
		t.Fatalf("expected one verdict for compressed revision 3, got %d for revision %d", matched, full.Revision)
	}
	b, _ := json.Marshal(events)
	if !strings.Contains(string(b), "Analyst excluded 5 optional provisional leads") || !strings.Contains(string(b), "Verifier excluded 4 optional provisional leads") {
		t.Fatal("missing count-only exclusion events")
	}
	for _, marker := range []string{privateLead, privateReview, privateSuggestion, invalid, rejectedLead} {
		if strings.Contains(string(b), marker) {
			t.Fatal("private text leaked to event stream")
		}
	}
}
