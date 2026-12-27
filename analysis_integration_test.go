// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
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
			if strings.HasPrefix(request.Messages[0].Content, researchSelectionVersion) {
				var input struct{ Candidates []ContextNote }
				if json.Unmarshal([]byte(body), &input) != nil || !strings.Contains(body, correction) || !strings.Contains(body, ruling) {
					t.Error("selection lacks mandatory controls")
				}
				var ids []int
				for i, note := range input.Candidates {
					if note.Text == book || note.Text == history {
						ids = append(ids, i+1)
					}
				}
				out, _ := json.Marshal(map[string]any{"select": ids, "follow_up": []string{}})
				modelResponse(w, string(out))
				return
			}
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
	if err := a.wholeSession(&r, m, &data, cues); err != nil || calls != 3 {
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

func TestSemanticResearchAcrossThreeSessions(t *testing.T) {
	const original = "The Warden sealed it; see the basalt register."
	const decoy = "The meridian vessel was a scale model, not the sealed craft."
	const reference = "Basalt register: the seal records an inspection, not a transfer."
	const outside = "Meridian vessel: restricted, other campaign, or not yet played."
	const correction = "Use current dialogue for all current outcomes."
	const current = "We repaired the meridian vessel."
	const played = "The harbor reopened."
	calls, attempts := 0, 0
	var app *App
	var runID string
	var inFlight Run
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		calls++
		saved, err := app.load(runID)
		if err != nil || saved.Status != "running" {
			t.Error("live request did not keep run running", saved.Status, err)
		}
		reserved, err := runData(saved)
		if err != nil || reserved.Analysis == nil || reserved.Analysis.ResearchResume {
			t.Error("live request retained a resumable checkpoint", err)
		}
		body := request.Messages[1].Content
		if !strings.Contains(body, played) || !strings.Contains(body, correction) {
			t.Error("required played context or controlling note missing")
		}
		if strings.Contains(body, outside) || strings.Contains(body, "Invented transfer") {
			t.Error("ineligible or unsupported material reached a model")
		}
		switch {
		case strings.HasPrefix(request.Messages[0].Content, researchSelectionVersion):
			var input researchInput
			if err := json.Unmarshal([]byte(body), &input); err != nil || strings.Contains(body, `"dialogue"`) || !strings.Contains(body, correction) {
				t.Error("selector lost independent controls or received dialogue", err)
			}
			if input.FollowUpAllowed {
				attempts++
				if !strings.Contains(body, decoy) || strings.Contains(body, reference) {
					t.Error("bad initial candidate pool")
				}
				id := slices.IndexFunc(input.Candidates, func(note ContextNote) bool {
					return strings.HasPrefix(note.Path, "Private lookup hint") && strings.Contains(note.Text, original)
				}) + 1
				if id == 0 {
					t.Error("missing cue-backed lead without a lexical hit")
				}
				if attempts == 1 {
					id = len(input.Candidates) + 1 // unsupported local ID must never be accepted
				}
				out, _ := json.Marshal(researchDecision{Select: []int{id}, FollowUp: []string{"basalt register"}})
				modelResponse(w, string(out))
				return
			}
			inFlight = saved
			id := slices.IndexFunc(input.Candidates, func(note ContextNote) bool { return note.Text == reference }) + 1
			if id == 0 || !slices.Contains(input.Topics, "basalt register") || len(input.Earlier) != 1 || !strings.Contains(input.Earlier[0].Text, original) {
				t.Error("follow-up failed to recover fresh evidence")
			}
			out, _ := json.Marshal(researchDecision{Select: []int{id}, FollowUp: []string{}})
			modelResponse(w, string(out))
		case request.Model == "evidence":
			modelResponse(w, `{"facts":[{"fact":"The party repaired the vessel.","citations":[{"cue":1}]}],"recap":[],"queries":["meridian vessel"],"memory":[]}`)
		case request.Model == "verifier":
			var input analysisInput
			if err := json.Unmarshal([]byte(body), &input); err != nil || len(input.Research) != 2 || !strings.Contains(body, original) || !strings.Contains(body, reference) || !strings.Contains(body, correction) || strings.Contains(body, decoy) {
				t.Error("verifier did not receive exactly selected evidence and controls", err)
			}
			modelResponse(w, cleanVerification)
		default:
			t.Error("unexpected model", request.Model)
		}
	}, 1)
	app, runID = a, r.ID
	c := libraryTestCampaign(t, a, "Three-session semantic control")
	part := func(heading, text string, n int) SourcePart {
		return SourcePart{Heading: heading, Text: text, Locator: heading, Start: n, End: n}
	}
	libraryTestSource(t, a, c.ID, "correction", "current", 0, "", part("GM", correction, 1))
	for i, text := range []string{original, decoy} {
		prior := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Number: i + 1, Status: "completed", Mapping: r.Mapping, Source: r.Source}
		raw := []byte("1\n00:20:00,000 --> 00:20:02,000\nSpeaker: " + text + "\n\n")
		mem, _ := json.Marshal([]libraryLead{{Kind: "state", Text: "Invented transfer", Cues: []int{1}}})
		data := RunData{Settings: c.settings(), Format: ".srt", SourceHash: hash(raw), Memory: mem}
		if err := a.freezeResearch(prior, &data); err != nil {
			t.Fatal(err)
		}
		setData(&prior, data)
		if err := os.WriteFile(a.archivePath(prior), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.cues(prior); err != nil {
			t.Fatal(err)
		}
		if err := a.rememberSession(prior, data); err != nil {
			t.Fatal(err)
		}
	}
	ref := libraryTestSource(t, a, c.ID, "reference", "current", 0, "Closed", part("Open", reference, 1), part("Closed", outside, 2))
	libraryTestSource(t, a, c.ID, "history", "previous", 3, "", part("Open", outside, 1))
	other := libraryTestCampaign(t, a, "Other semantic control")
	libraryTestSource(t, a, other.ID, "reference", "current", 0, "", part("Open", outside, 1))
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier := m.Reviewer
	verifier.Model = "verifier"
	m.Verifier = &verifier
	r.CampaignID, r.Number, r.Status, r.Standalone = c.ID, 3, "ready", true
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	data.Settings = c.settings()
	const older = "The charts listed a meridian vessel."
	const tail = "They set a new course."
	data.Chronicle = &ChronicleBase{Text: older + "\n\n" + strings.Repeat("passage ", 120) + "\n\n" + tail}
	limit := 100
	m.ChronicleContextWords = &limit
	data.Aggregate = "# 2: Harbor\n" + played
	data.AggregateHash = hash([]byte(data.Aggregate))
	raw := []byte("1\n00:20:00,000 --> 00:20:02,000\nSpeaker: " + current + "\n\n")
	data.SourceHash = hash(raw)
	setData(&r, data)
	if err := os.WriteFile(a.archivePath(r), raw, 0600); err != nil {
		t.Fatal(err)
	}
	cues, err := a.cues(r)
	if err != nil {
		t.Fatal(err)
	}
	encodedModels, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r.ModelRevision = hash(encodedModels)
	if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encodedModels, stamp()); err != nil {
		t.Fatal(err)
	}

	// Stop at a durable research boundary, before a second selector can spend.
	if _, err := a.db.Exec(`CREATE TRIGGER stop_follow_up BEFORE INSERT ON events
		WHEN NEW.stage='evidence' AND NEW.detail='analyst request 1 reserved'
		AND EXISTS (SELECT 1 FROM events WHERE detail='Private research selection saved')
		BEGIN SELECT RAISE(ABORT, 'synthetic checkpoint failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.wholeSession(&r, m, &data, cues); err == nil || calls != 3 {
		t.Fatalf("expected initial analyst and two selector attempts only: calls=%d err=%v topics=%v pin=%s consulted=%+v", calls, err, analysisResearchTopics(data.Analysis), data.Research, data.Consulted)
	}
	if _, err := a.db.Exec(`DROP TRIGGER stop_follow_up`); err != nil {
		t.Fatal(err)
	}
	boundary, err := a.load(r.ID)
	if err != nil || boundary.Status != "running" {
		t.Fatal("research boundary exposed ready before restart", boundary.Status, err)
	}
	ref.Scope = "disabled"
	edit, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": ref.librarySource})
	if w := localRequest(a, "PUT", "/api/library", bytes.NewReader(edit), "application/json", testCSRF); w.Code != 200 {
		t.Fatal("could not revise the catalog after pinning", w.Code, w.Body.String())
	}
	restart := func() {
		t.Helper()
		a.close()
		a, err = openApp(a.cfg)
		if err != nil {
			t.Fatal(err)
		}
		app = a
		t.Cleanup(a.close)
	}
	restart()
	stored, err := a.load(r.ID)
	if err != nil || stored.Status != "ready" {
		t.Fatal("no safe resume boundary", stored.Status, err)
	}
	data, err = runData(stored)
	if err != nil || !data.Analysis.ResearchResume || data.Analysis.ResearchReady || len(data.Analysis.ResearchSelected) != 1 {
		t.Fatal("initial decision not checkpointed", err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER stop_verifier BEFORE INSERT ON events
		WHEN NEW.stage='evidence' AND NEW.detail='verifier request 1 reserved'
		BEGIN SELECT RAISE(ABORT, 'synthetic checkpoint failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := a.wholeSession(&stored, m, &data, cues); err == nil || calls != 4 {
		t.Fatal("expected only the pending follow-up", calls, err)
	}
	if _, err := a.db.Exec(`DROP TRIGGER stop_verifier`); err != nil {
		t.Fatal(err)
	}
	restart()
	stored, err = a.load(r.ID)
	if err != nil || stored.Status != "ready" {
		t.Fatal("no safe verification boundary", stored.Status, err)
	}
	data, err = runData(stored)
	if err != nil || !data.Analysis.canResumeResearch(cues) || !data.Analysis.ResearchReady {
		t.Fatal("follow-up selection not checkpointed", err)
	}
	if err := a.wholeSession(&stored, m, &data, cues); err != nil || calls != 5 || !finishedAnalysis(data, cues) {
		t.Fatal("resume replayed completed selection or missed verification", calls, err)
	}
	var usage int
	if err := a.db.QueryRow(`SELECT count(*) FROM events WHERE run=? AND stage='model usage'`, r.ID).Scan(&usage); err != nil || usage != calls {
		t.Fatal("research usage not recorded", usage, err)
	}
	stored.Documents = []Document{{Kind: "full", State: "accepted", Text: "The party repaired the vessel."}}
	in := documentInput(stored, Document{Kind: "campaign so far"}, cues, nil, m)
	encoded, _ := json.Marshal(in)
	if in.Prior != tail || in.PriorRelevant != older {
		t.Fatal("analyst concept did not select older accepted history", in.Prior, in.PriorRelevant)
	}
	for _, private := range []string{original, decoy, reference, outside, "basalt register", "Invented transfer"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("private research reached a player input", private)
		}
	}
	// Simulate a crash after the follow-up reservation reached the provider.
	if err := a.save(&inFlight, "test", "restore in-flight snapshot"); err != nil {
		t.Fatal(err)
	}
	restart()
	stored, err = a.load(r.ID)
	if err != nil || stored.Status != "interrupted" {
		t.Fatal("uncertain research call reopened after restart", stored.Status, err)
	}
	if err := a.generate(&stored); err == nil || calls != 5 {
		t.Fatal("uncertain research call was replayed", calls, err)
	}
}

func TestMalformedHistoryHoldsBeforeModel(t *testing.T) {
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid history reached a model")
		w.WriteHeader(http.StatusBadRequest)
	}, 1)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Number = 6
	r.Status = "running"
	r.Documents = []Document{{Kind: "full", State: "accepted", Text: "Current session recap."}}
	m.InitializeChronicle = true
	data := RunData{Chronicle: &ChronicleBase{}, Aggregate: "# 1: Earlier\nThey returned.\n# 1: Sensitive heading\nHidden body."}
	data.AggregateHash = hash([]byte(data.Aggregate))
	cues := []SourceCue{{Number: 1, Text: "Current dialogue."}}
	version := r.Version
	if err := a.wholeSession(&r, m, &data, cues); !errors.Is(err, errHistoryHold) || data.Analysis != nil || len(data.Research) != 0 || r.Status == "interrupted" {
		t.Fatalf("expected a pre-model history hold, got %v (%s)", err, r.Status)
	}
	if stored, err := a.load(r.ID); err != nil || stored.Version != version {
		t.Fatal("invalid history saved a partial analysis", stored.Version, err)
	}
	setData(&r, data)
	if err := chronicleHistoryReady(data, m, r.Number); !errors.Is(err, errHistoryHold) {
		t.Fatal("bootstrap was not held:", err)
	}
	in := documentInput(r, Document{Kind: "campaign so far"}, cues, nil, m)
	if _, _, err := m.Write(context.Background(), in); !errors.Is(err, errHistoryHold) {
		t.Fatal("bootstrap writer was not held:", err)
	}
	if _, _, err := m.Review(context.Background(), in, "Candidate."); !errors.Is(err, errHistoryHold) {
		t.Fatal("bootstrap reviewer was not held:", err)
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
