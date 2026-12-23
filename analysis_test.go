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
	"testing"

	"github.com/pelletier/go-toml/v2"
)

const cleanVerification = `{"drop":[],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[]}`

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
	base := analysisInput{Context: []ContextNote{{Path: "Synthetic research", Text: strings.Repeat("reference ", 300)}}}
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
	if m.fits(m.Evidence, "version", "prompt", 4000) {
		t.Fatal("output reserve ignored")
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
	planner := m.Writer
	planner.Model = "planner"
	m.Planner = &planner
	if err := m.Validate(); err != nil || len(m.Routes()) != 5 {
		t.Fatalf("optional routes missing: %v", err)
	}
	planner.Endpoint = "https://example.invalid/v1/chat/completions"
	if m.Validate() == nil {
		t.Fatal("unallowlisted planner endpoint accepted")
	}
	planner.Endpoint = m.Writer.Endpoint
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
	const privateLead = "SYNTHETIC_PRIVATE_LEAD"
	const privateReview = "SYNTHETIC_PRIVATE_REVIEW"
	const invalid = "SYNTHETIC_REJECTED_ANALYSIS"
	analyses, fullReviews := 0, 0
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
		calls = append(calls, request.Model)
		if strings.Contains(body, privateLead) || strings.Contains(body, privateReview) || strings.Contains(body, invalid) {
			t.Error("private analysis or rejected response forwarded", request.Model)
		}
		switch request.Model {
		case "evidence":
			analyses++
			var input analysisInput
			if json.Unmarshal([]byte(body), &input) != nil || len(input.Dialogue) != 8 || input.Dialogue[7].Text != "Beat 8." || input.Dialogue[0].Speaker != "Speaker" {
				t.Error("analyst missing full dialogue")
			}
			if analyses == 1 {
				modelResponse(w, invalid)
				return
			}
			result := analysisResult{Facts: []EvidenceFact{}, Recap: []analysisCueRange{{1, 1}}, Queries: []string{"lantern"}, Memory: []analysisMemoryLead{{"thread", privateLead, []int{2}}}}
			for i := 2; i <= 7; i++ {
				result.Facts = append(result.Facts, EvidenceFact{fmt.Sprintf("Beat %d happened.", i), []Citation{{i, fmt.Sprintf("Beat %d.", i)}}})
			}
			b, _ := json.Marshal(result)
			modelResponse(w, string(b))
		case "verifier":
			var input analysisInput
			if json.Unmarshal([]byte(body), &input) != nil || len(input.Dialogue) != 8 || len(input.Facts) != 6 {
				t.Error("verifier missing full independent input")
			}
			modelResponse(w, `{"drop":[],"replace":[],"add":[{"fact":"Beat 8 happened.","citations":[{"cue":8,"quote":"Beat 8."}]}],"recap_add":[],"recap_remove":[],"memory":[{"kind":"state","text":"`+privateLead+`","cues":[8]}]}`)
		case "planner":
			var facts []outlineFact
			if json.Unmarshal([]byte(body), &facts) != nil || len(facts) != 7 {
				t.Error("planner did not receive verified facts only")
			}
			modelResponse(w, `{"scenes":[{"refs":[1,2],"weight":2},{"refs":[6,7],"weight":3}],"ending":7}`)
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer request")
			}
			if in.Kind == "full" {
				if len(in.Dialogue) != 8 || !in.Dialogue[0].Recap || len(in.SourceCues) != 0 {
					t.Error("full writer missing compact marked dialogue")
				}
				if in.Previous != "" {
					modelResponse(w, `{"edits":[{"before":"Extra line.","after":""}]}`)
					return
				}
				modelResponse(w, "The party left. Extra line.")
				return
			}
			if len(in.Dialogue) != 0 || len(in.Evidence) != 0 {
				t.Error("derived writer received unaccepted sources")
			}
			switch {
			case in.Style == "limerick":
				modelResponse(w, "One\nTwo\nThree\nFour\nFive")
			case in.Kind == "teaser":
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			default:
				modelResponse(w, "The party left.")
			}
		case "reviewer":
			var in struct {
				Input     DocumentInput
				Candidate string
			}
			if json.Unmarshal([]byte(body), &in) != nil || len(in.Input.Dialogue) != 8 || !in.Input.Dialogue[0].Recap || len(in.Input.SourceCues) != 0 || in.Input.Previous != "" || in.Input.Feedback != nil {
				t.Error("reviewer missing independent full compact dialogue")
			}
			if in.Input.Kind == "full" {
				fullReviews++
				if fullReviews == 1 {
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
	planner.Model = "planner"
	m.Verifier, m.Planner = &verifier, &planner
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
		fmt.Fprintf(&source, "%d\n00:00:00,000 --> 00:00:01,000\nSpeaker: Beat %d.\n\n", i, i)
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
	if !allAccepted(r) || analyses != 2 || fullReviews != 2 || len(calls) < 4 || !reflect.DeepEqual(calls[:4], []string{"evidence", "evidence", "verifier", "planner"}) {
		t.Fatalf("unexpected generation: %v", calls)
	}
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err = runData(stored)
	if err != nil || data.Analysis == nil || !data.Analysis.Complete || len(data.Analysis.Batches) != 1 || !strings.Contains(string(data.Memory), privateLead) {
		t.Fatal("private verification audit not durable", err)
	}
	if strings.Contains(string(stored.Internal), invalid) || strings.Contains(string(stored.Internal), privateReview) {
		t.Fatal("unsafe rejected or reviewer text retained")
	}
	events, err := a.events(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(events)
	for _, marker := range []string{privateLead, privateReview, invalid} {
		if strings.Contains(string(b), marker) {
			t.Fatal("private text leaked to event stream")
		}
	}
}
