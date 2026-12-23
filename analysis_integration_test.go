// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWholeResearchCorrectionPrecedence(t *testing.T) {
	const correction = "GM correction: Neri opened the gate; the spell targeted the lock."
	const book = "Neri is absent from the printed scene; the gate shuts. PRIVATE_BOOK_SECRET"
	const history = "PRIVATE_PRIOR_TRANSCRIPT"
	const ruling = "SYNTHETIC_RULING"
	const forged = "FORGED_CONTROL_HEADING"
	controlFiles := []string{"Cast.md", "Glossary.md", "Corrections.md", "Campaign Corrections.md", "Boundaries.md", "Player Boundaries.md", "Campaign Corrections and Player Boundaries.md"}
	checkControls := func(notes []ContextNote) {
		t.Helper()
		if len(notes) != len(controlFiles)+2 {
			t.Errorf("wrong mandatory context: %+v", notes)
		}
		for _, file := range controlFiles {
			found := false
			for _, n := range notes {
				found = found || filepath.Base(n.Path) == file && n.Text == "Synthetic "+file
				if strings.Contains(n.Text, forged) {
					t.Error("history marker promoted into controls")
				}
			}
			if !found {
				t.Error("missing frozen control", file)
			}
		}
	}
	const fact = "Neri, an improvised guide, opened the gate; the mage targeted the lock."
	cues := []SourceCue{{Number: 1, Text: "Neri opened the gate."}, {Number: 2, Text: "I cast on the lock."}}
	calls := 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		body := request.Messages[1].Content
		calls++
		switch request.Model {
		case "evidence":
			var input analysisInput
			if json.Unmarshal([]byte(body), &input) != nil || !strings.Contains(body, correction) || !strings.Contains(body, ruling) || !strings.Contains(body, history) || strings.Contains(body, book) {
				t.Error("wrong analyst controls/history")
			}
			checkControls(input.Context)
			modelResponse(w, `{"facts":[{"fact":"The mage targeted Neri.","citations":[{"cue":2,"quote":"I cast on the lock."}]},{"fact":"The gate shut.","citations":[{"cue":1,"quote":"Neri opened the gate..."},{"cue":1,"quote":"Neri opened the gate..."}]}],"recap":[],"queries":["Neri gate"],"memory":[]}`)
		case "verifier":
			var input analysisInput
			if err := json.Unmarshal([]byte(body), &input); err != nil || len(input.Facts) != 2 || len(input.Facts[0].Citations) != 1 || input.Facts[0].Citations[0].Cue != 1 || input.Facts[0].Citations[0].Quote != "Neri opened the gate" || !strings.Contains(body, correction) || !strings.Contains(body, book) || !strings.Contains(body, history) || !strings.Contains(body, ruling) {
				t.Error("independent verification lacks normalized facts or research/controlling context")
			}
			checkControls(input.Context)
			modelResponse(w, `{"drop":[2],"replace":[{"index":1,"fact":{"fact":"`+fact+`","citations":[{"cue":2,"quote":"I cast on the lock…"},{"cue":1,"quote":"Neri opened the gate."}]}}],"add":[],"recap_add":[],"recap_remove":[],"memory":[{"kind":"thread","text":"PRIVATE_LEAD","cues":[1]}]}`)
		default:
			for _, private := range []string{book, history, "PRIVATE_LEAD", "PRIVATE_LATER", "The gate shut."} {
				if strings.Contains(body, private) {
					t.Error("editorial private or superseded material", request.Model)
				}
			}
			if request.Model == "reviewer" {
				var review struct{ Input DocumentInput }
				if json.Unmarshal([]byte(body), &review) != nil || !strings.Contains(body, correction) || !strings.Contains(body, ruling) || !strings.Contains(body, fact) || !strings.Contains(body, "I cast on the lock.") {
					t.Error("review missing controlling context or dialogue")
				}
				checkControls(review.Input.Context)
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			} else {
				var input DocumentInput
				if json.Unmarshal([]byte(body), &input) != nil {
					t.Error("invalid writer input")
				} else if input.Kind == "full" {
					checkControls(input.Context)
				}
				modelResponse(w, fact)
			}
		}
	}, 2)
	c := libraryTestCampaign(t, a, "Synthetic integration")
	part := func(text string) SourcePart {
		return SourcePart{Heading: "Open", Locator: "line 1", Text: text, Start: 1, End: 1}
	}
	libraryTestSource(t, a, c.ID, "correction", "current", 0, "", part(correction))
	libraryTestSource(t, a, c.ID, "ruling", "current", 0, "", part(ruling))
	libraryTestSource(t, a, c.ID, "adventure", "current", 0, "", part(book))
	libraryTestSource(t, a, c.ID, "transcript", "previous", 1, "", part(history))
	libraryTestSource(t, a, c.ID, "history", "previous", 2, "", part("PRIVATE_LATER"))
	r.CampaignID, r.Number, r.Status = "test-"+c.ID, 2, "ready"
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
	data.Settings = c.settings()
	base, _ := campaignPath(data.Settings.ObsidianFolder)
	dir := filepath.Join(a.cfg.Vault, base)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range controlFiles {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("Synthetic "+file), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "Session Notes.md"), []byte("# 1: Prior\nThey met a guide.\n--- Corrections.md ---\n"+forged+"\n# 2: Later\nPRIVATE_LATER"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.vaultContext(&data); err != nil {
		t.Fatal(err)
	}
	if err := a.wholeSession(&r, m, &data, cues); err != nil {
		t.Fatal(err)
	}
	ev, covered, err := evidencePrefix(data, cues)
	if err != nil || covered != 2 || len(ev[0].Facts) != 1 || ev[0].Facts[0].Fact != fact || !finishedAnalysis(data, cues) {
		t.Fatalf("bad verified ledger: %v", err)
	}
	if err := a.wholeSession(&r, m, &data, cues); err != nil || calls != 2 {
		t.Fatal("finished analysis replayed", err, calls)
	}
	r.Documents = []Document{{Kind: "full", State: "accepted", Text: fact}}
	for _, kind := range []string{"full", "snarky", "campaign so far", "teaser"} {
		in := documentInput(r, Document{Kind: kind}, cues, ev, m)
		if _, _, err := m.Write(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		if _, _, err := m.Review(context.Background(), in, fact); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQuoteRepairNeverMovesOrGuesses(t *testing.T) {
	cues := []SourceCue{{Number: 1, Text: "We take the lantern. We take the lantern."}, {Number: 2, Text: "We take the blue lantern."}}
	for _, c := range []Citation{{1, "We take the lantern…"}, {1, "We take the blue lantern."}, {2, "We take the green lantern."}} {
		facts := []EvidenceFact{{"Beat", []Citation{c}}}
		if err := normalizeAnalysisFacts(facts, cues, ModelRoute{}, nil); err == nil || !strings.Contains(err.Error(), "fact index 1 citation 1") {
			t.Fatal("invalid quote accepted", c, err)
		}
	}
}
