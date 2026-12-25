// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestFinalLongerCorrectionGetsIndependentReview(t *testing.T) {
	const fact = "Mira held the gate while the party escaped."
	original := strings.Repeat("word ", 274) + "They fled."
	corrected := strings.Replace(original, "They fled.", fact, 1)
	calls := 0
	var a *App
	var r Run
	a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Error("invalid model request", err)
			return
		}
		calls++
		prompt, payload := request.Messages[0].Content, request.Messages[1].Content
		switch calls {
		case 1:
			if request.Model != "writer" {
				t.Error("expected initial writer")
			}
			modelResponse(w, original)
		case 3:
			var in DocumentInput
			if request.Model != "writer" || json.Unmarshal([]byte(payload), &in) != nil || in.Previous != original || in.Feedback == nil || !strings.Contains(prompt, "reduction of 66 toward 210 words") {
				t.Error("final targeted writer lost candidate, findings or advisory budget")
			}
			modelResponse(w, `{"edits":[{"before":"They fled.","after":"`+fact+`"}]}`)
		case 2, 4:
			var in struct {
				Input     DocumentInput
				Candidate string
			}
			want, revision := original, 1
			readTime := "Estimated read-aloud time: 138 seconds"
			if calls == 4 {
				want, revision = corrected, 2
				readTime = "Estimated read-aloud time: 141 seconds"
			}
			if !strings.Contains(prompt, readTime) {
				t.Error("review did not measure its own candidate")
			}
			if request.Model != "reviewer" || json.Unmarshal([]byte(payload), &in) != nil || in.Candidate != want || in.Input.Previous != "" || in.Input.Feedback != nil || in.Input.Backbone != fact || len(in.Input.SourceCues) != 1 || strings.Contains(prompt, "Advisory replacement budget:") {
				t.Error("independent reviewer did not get the correct candidate and sources")
			}
			stored, err := a.load(r.ID)
			if d := findDoc(&stored, "snarky"); err != nil || d == nil || d.Text != want || d.Revision != revision || d.State != "in review" {
				t.Error("candidate not saved before review", err)
			}
			if calls == 2 {
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Restore Mira's essential tactical agency.","verified":true,"citations":[{"cue":1,"quote":"`+fact+`"}]}]}`)
			} else {
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			}
		default:
			t.Error("unexpected model call")
		}
	}, 1)
	r.Documents = []Document{{Kind: "full", Text: fact, State: "accepted"}, {Kind: "snarky", State: "drafting", Max: 1}}
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	cues := []SourceCue{{Number: 1, Text: fact}}
	ev := []Evidence{{Facts: []EvidenceFact{{Fact: fact, Citations: []Citation{{Cue: 1, Quote: fact}}}}}}
	d := findDoc(&r, "snarky")
	if err := a.writeAndReview(&r, d, m, cues, ev, ""); err != nil {
		t.Fatal(err)
	}
	if calls != 4 || d.Text != corrected || d.State != "accepted" || d.Used != 1 || d.Revision != 2 || len(d.History) != 1 || d.History[0].Text != original || d.History[0].Revision != 1 || r.Approved {
		t.Fatal("longer final correction lost or incorrectly accounted for", d, calls)
	}
	events, err := a.events(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	usage := 0
	for _, e := range events {
		if e.Stage == "edit rejected" {
			t.Fatal("valid longer correction rejected")
		}
		if e.Stage == "model usage" {
			var receipt UsageReceipt
			if json.Unmarshal([]byte(e.Detail), &receipt) != nil || receipt.TotalTokens == nil || *receipt.TotalTokens != 80 {
				t.Fatal("missing completed usage receipt")
			}
			usage++
		}
	}
	if usage != 4 {
		t.Fatalf("got %d usage receipts, want 4", usage)
	}
}
