// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestChronicleWindow(t *testing.T) {
	history := "Arannis rescued the envoy.\r\n\r\n" + strings.Repeat("Unrelated travel. ", 60) + "\r\n\r\nRecent companions crossed the bridge.\r\n\r\nThey reached the gate."
	prior, older := chronicleWindow(history, "arannis", 30)
	if prior != "Recent companions crossed the bridge.\n\nThey reached the gate." || older != "Arannis rescued the envoy." || chronicleWords(prior+"\n\n"+older) > 30 {
		t.Fatal(prior, older)
	}
	if prior, older := chronicleWindow(history, "Arannis", 200); len(chronicleParagraphs(prior)) != 4 || older != "" {
		t.Fatal("short history not retained")
	}
	if prior, older := chronicleWindow("A whole paragraph.\n\n"+strings.Repeat("long ", 50), "None", 10); prior != "" || older != "" {
		t.Fatal("oversized paragraph truncated", prior, older)
	}
}

func TestChronicleLargeWindow(t *testing.T) {
	const older = "# Arannis envoy\n\n# Bellara debt"
	const tail = "# Final gate\n\nLatest paragraph."
	history := older + "\n\n" + strings.Repeat("travel\n\n", 12000) + tail
	prior, relevant := chronicleWindow(history, "arannis", 10000, "bellara")
	if prior != strings.Repeat("travel\n\n", 9992)+tail || relevant != older || chronicleWords(prior)+chronicleWords(relevant) != 10000 {
		t.Fatal("large window lost tail, older matches or heading budget")
	}
	for _, tc := range []struct{ history, prior, older string }{
		{"Arannis returned.\n\n# " + strings.Repeat("word ", 11), "", ""},
		{"Arannis returned.\n\n# " + strings.Repeat("word ", 10), "# " + strings.Repeat("word ", 10), ""},
		{"Arannis rescued envoy.\n\n" + strings.Repeat("travel ", 20) + "\n\nLatest paragraph.", "Latest paragraph.", ""},
		{"# " + strings.Repeat("heading ", 10) + "\n\nLatest paragraph.", "Latest paragraph.", ""},
	} {
		if prior, relevant := chronicleWindow(tc.history, "Arannis", 10); prior != tc.prior || relevant != tc.older {
			t.Errorf("unexpected window: %q, %q", prior, relevant)
		}
	}
}

func TestChronicleAssembly(t *testing.T) {
	base := "A short tale.\r\n"
	if text, err := assembleChronicle(base, "A new chapter."); err != nil || text != base+"\r\nA new chapter." {
		t.Fatal("CRLF prefix changed", text, err)
	}
	if _, err := assembleChronicle(base, "A short tale.\n\nA new chapter."); err == nil {
		t.Fatal("accepted repeated complete history")
	}
	marker := "<!-- gm-chronicler:" + hash([]byte("synthetic")) + " -->"
	if _, err := assembleChronicle(base, marker+"\nPassage"); err == nil {
		t.Fatal("accepted internal marker in passage")
	}
	if text := visibleHistory(marker + "\nOld"); strings.Contains(text, "gm-chronicler") || !strings.Contains(text, "Old") {
		t.Fatal("internal marker visible", text)
	}
}

func TestChronicleConfigAndModes(t *testing.T) {
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected model call") })
	if m.chronicleContextWords() != 2000 || m.InitializeChronicle {
		t.Fatal("incorrect defaults")
	}
	for _, n := range []int{0, -1, 99, 10001} {
		m.ChronicleContextWords = &n
		if m.Validate() == nil {
			t.Fatal("accepted bad limit", n)
		}
	}
	if err := toml.Unmarshal([]byte("chronicle_context_words = 500\ninitialize_chronicle = true"), m); err != nil || m.Validate() != nil || m.chronicleContextWords() != 500 || !m.InitializeChronicle {
		t.Fatal("config not decoded", err)
	}
	data := RunData{Chronicle: &ChronicleBase{Path: chronicleName}}
	if mode, err := chronicleMode(data, m); mode != "initial" || err != nil {
		t.Fatal(mode, err)
	}
	data.Aggregate = "Earlier accepted session."
	if _, err := chronicleMode(data, &Models{}); err == nil {
		t.Fatal("silently initialized established aggregate")
	}
	if mode, err := chronicleMode(data, m); mode != "bootstrap" || err != nil {
		t.Fatal(mode, err)
	}
	data.Chronicle.Text = "Established chronicle."
	if mode, err := chronicleMode(data, m); mode != "continuation" || err != nil {
		t.Fatal("bootstrap overwrote history", mode, err)
	}
}

func TestChronicleRootDiscovery(t *testing.T) {
	vault := t.TempDir()
	root, err := os.OpenRoot(vault)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	base := "Campaign"
	frozen, err := freezeChronicle(root, base)
	if err != nil || frozen.Path != filepath.Join(base, chronicleName) || frozen.Hash != "" {
		t.Fatal(frozen, err)
	}
	if err := root.Mkdir(base, 0755); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(base, "Synthetic "+chronicleName)
	old := "Old tale.\r\n\r\nEarlier ending.\r\n"
	if err := root.WriteFile(name, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	frozen, err = freezeChronicle(root, base)
	if err != nil || frozen.Path != name || frozen.Text != old || frozen.Hash != hash([]byte(old)) {
		t.Fatal(frozen, err)
	}
	if err := root.WriteFile(filepath.Join(base, chronicleName), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := freezeChronicle(root, base); err == nil {
		t.Fatal("accepted ambiguous chronicle")
	}
	if err := root.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove(filepath.Join(base, chronicleName)); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(filepath.Join(t.TempDir(), "outside.md"), name); err != nil {
		t.Fatal(err)
	}
	if _, err := freezeChronicle(root, base); err == nil {
		t.Fatal("accepted dangling symlink")
	}
	if err := root.Symlink(base, "alias"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"alias", "../outside"} {
		if _, err := freezeChronicle(root, path); err == nil {
			t.Fatal("accepted unsafe path", path)
		}
	}
}

func TestChronicleModelInputs(t *testing.T) {
	const passage = "Arannis opened the gate."
	const old = "Arannis rescued the envoy.\n\n" + "The companions travelled."
	const aggregate = "# 1: Earlier\nAGGREGATE_ONLY"
	const private = "PRIVATE_BOUNDARIES"
	r := Run{Number: 3, Documents: []Document{{Kind: "full", Text: passage, State: "accepted"}}}
	data := RunData{Chronicle: &ChronicleBase{Text: old}, Aggregate: aggregate, AggregateHash: hash([]byte(aggregate)), Context: private + "\n--- Session Notes.md ---\n" + aggregate, Cast: []CastMember{{CharacterName: "Synthetic Hero"}}}
	setData(&r, data)
	d := Document{Kind: "campaign so far", Text: "Manual passage", Review: json.RawMessage(`{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"PRIVATE_REVIEW_DESCRIPTION","verified":true,"citations":[{"cue":1,"quote":"PRIVATE_CUE"}]}]}`)}
	cues := []SourceCue{{Number: 1, Text: "PRIVATE_CUE"}}
	ev := []Evidence{{Facts: []EvidenceFact{{Fact: "PRIVATE_EVIDENCE"}}}}
	calls := 0
	m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
		calls++
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		prompt, payload := in.Messages[0].Content, in.Messages[1].Content
		if !strings.Contains(prompt, "ONLY the new passage") || strings.Contains(payload, aggregate) || !strings.Contains(payload, "Arannis rescued the envoy") || !strings.Contains(payload, passage) {
			t.Error("wrong continuation input", payload)
		}
		if in.Model == "writer" {
			if strings.Contains(payload, "PRIVATE_") || strings.Contains(payload, "Synthetic Hero") {
				t.Error("writer private context", payload)
			}
			modelResponse(w, "New passage")
		} else {
			for _, want := range []string{private, "PRIVATE_CUE", "PRIVATE_EVIDENCE", "Synthetic Hero", "Manual passage"} {
				if !strings.Contains(payload, want) {
					t.Error("review missing", want)
				}
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		}
	})
	input := documentInput(r, d, cues, ev, m)
	if _, _, err := m.Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Review(context.Background(), input, d.Text); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("extra model calls", calls)
	}
	data.Chronicle.Text = ""
	setData(&r, data)
	m.InitializeChronicle = true
	input = documentInput(r, d, cues, ev, m)
	if input.ChronicleMode != "bootstrap" || input.Prior != "## Prior played session 1\n\nAGGREGATE_ONLY" || input.PriorRelevant != "" {
		t.Fatal("wrong bootstrap seed", input)
	}
}

func TestWholeChroniclePreSessionWindow(t *testing.T) {
	const older = "Arannis earned the silver quill."
	const recent = "The companions travelled onward."
	const aggregate = "# 1: Earlier\nUnrelated aggregate detail."
	const backbone = "Arannis opened the gate."
	r := Run{Number: 3, Documents: []Document{{Kind: "full", State: "accepted", Text: backbone}}}
	data := RunData{Analysis: &wholeAnalysis{Complete: true, Batches: []analysisBatch{{Initial: analysisResult{Queries: []string{"silver quill"}}}}}, Chronicle: &ChronicleBase{Text: older + "\n\n" + strings.Repeat("travel ", 110) + "\n\n" + recent}, Aggregate: aggregate, AggregateHash: hash([]byte(aggregate))}
	setData(&r, data)
	limit := 100
	calls := 0
	m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
		calls++
		var request struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(req.Body).Decode(&request) != nil {
			t.Error("bad model request")
			return
		}
		body := request.Messages[1].Content
		if !strings.Contains(body, older) || !strings.Contains(body, recent) || !strings.Contains(body, backbone) || strings.Contains(body, "Unrelated aggregate detail") {
			t.Error("wrong whole continuation sources", body)
		}
		if request.Model == "writer" {
			modelResponse(w, "The party opened the gate.")
		} else {
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		}
	})
	m.ChronicleContextWords = &limit
	d := Document{Kind: "campaign so far", Text: "The party opened the gate."}
	cues := []SourceCue{{Number: 1, Text: backbone}}
	input := documentInput(r, d, cues, nil, m)
	if input.Prior != recent || input.PriorRelevant != older || input.Backbone != backbone {
		t.Fatal("wrong accepted chronicle window", input)
	}
	if _, _, err := m.Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Review(context.Background(), input, d.Text); err != nil || calls != 2 {
		t.Fatal("wrong review", calls, err)
	}
	for _, currentOrLater := range []string{"# 3: Current\nPoison.", "# #4: Future\nPoison.", "## Session 5: Future\nPoison."} {
		for _, inChronicle := range []bool{false, true} {
			unsafe := data
			if inChronicle {
				unsafe.Chronicle = &ChronicleBase{Text: data.Chronicle.Text + "\n\n" + currentOrLater}
			} else {
				unsafe.Aggregate += "\n\n" + currentOrLater
				unsafe.AggregateHash = hash([]byte(unsafe.Aggregate))
			}
			setData(&r, unsafe)
			if in := documentInput(r, d, cues, nil, m); in.Prior != "" || in.PriorRelevant != "" || in.Backbone != backbone {
				t.Fatal("retrospective received unsafe history", in)
			}
		}
	}
	data.Chronicle = &ChronicleBase{}
	data.Aggregate += "\n# 3: Current\nPoison.\n# 4: Future\nPoison."
	data.AggregateHash = hash([]byte(data.Aggregate))
	setData(&r, data)
	m.InitializeChronicle = true
	if in := documentInput(r, d, cues, nil, m); in.ChronicleMode != "bootstrap" || in.Prior != "## Prior played session 1\n\nUnrelated aggregate detail." {
		t.Fatal("whole bootstrap lost aggregate cutoff", in)
	}
}

func TestSessionZeroWholeHistoryInputs(t *testing.T) {
	const played = "The party opened the gate."
	data := RunData{
		Analysis: &wholeAnalysis{Complete: true}, Chronicle: &ChronicleBase{},
		Aggregate: "# Unnumbered\nNot played history.\n# #0: Welcome\nPrivate setup.\n## Summary\n" + played +
			"\n### GM Notes\nPrivate notes.\n## Setup\nPrivate rules.\n# #1: Current\nCurrent event.\n# #2: Future\nFuture event.",
	}
	data.AggregateHash = hash([]byte(data.Aggregate))
	m := &Models{InitializeChronicle: true}
	for number, want := range []string{"", played} {
		r := Run{Number: number, Documents: []Document{{Kind: "full", State: "accepted", Text: "Accepted current recap."}}}
		setData(&r, data)
		in := documentInput(r, Document{Kind: "campaign so far"}, nil, nil, m)
		wantBootstrap := want
		if number == 1 {
			wantBootstrap = "## Prior played session 0\n\n" + played
		}
		if in.ChronicleMode != "bootstrap" || in.Prior != wantBootstrap || in.Backbone != "Accepted current recap." {
			t.Fatalf("session %d: wrong bootstrap input: %#v", number, in)
		}
		if got, err := analysisContext(data, m, number); err != nil || got.Prior != want {
			t.Fatalf("session %d: wrong analyst history %q (%v)", number, got.Prior, err)
		}
	}
}

func TestChronicleBootstrapSerializedSources(t *testing.T) {
	const aggregate = `# Archive
NOT_PLAYED
# 2: Turning Point
## Summary
The crew reached the harbor.
## GM-only: Plans
### Nested
NOT_PLAYED
## Setup
NOT_PLAYED
# #0: Departure
## Summary
The crew took the ferry.

The tide turned.
### Private notes
NOT_PLAYED
# 1: Bridge (Teaser)
NOT_PLAYED
# 1: Bridge (Private account)
NOT_PLAYED
# 3: Current
NOT_PLAYED
# 4: Later
NOT_PLAYED`
	const prior = "## Prior played session 0\n\nThe crew took the ferry.\n\nThe tide turned.\n\n## Prior played session 2\n\nThe crew reached the harbor."
	const full = "The crew chose to stay."
	const dialogue = "Let's stay here."
	if got := priorPlayed(aggregate, 3); got != "The crew took the ferry.\n\nThe tide turned.\n\nThe crew reached the harbor." {
		t.Fatalf("wrong unlabeled prior: %q", got)
	}
	for _, whole := range []bool{false, true} {
		data := RunData{Chronicle: &ChronicleBase{}, Aggregate: aggregate, Context: "RAW_RESEARCH", Consulted: []ContextNote{{Text: "RAW_RESEARCH"}}}
		if whole {
			data.Analysis = &wholeAnalysis{Complete: true}
		}
		r := Run{Number: 3, Documents: []Document{{Kind: "full", Text: full, State: "accepted"}}}
		setData(&r, data)
		calls := 0
		m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
			calls++
			var request struct {
				Model    string
				Messages []struct{ Content string }
			}
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
				t.Error("invalid bootstrap request", err)
				return
			}
			prompt, payload := request.Messages[0].Content, request.Messages[1].Content
			if strings.Contains(payload, "NOT_PLAYED") || strings.Contains(payload, "RAW_RESEARCH") || strings.Contains(prompt, "100–175 body words") || strings.Contains(prompt, "Prior history is context only") || strings.Contains(prompt, "factual corrections require actual supporting dialogue") {
				t.Error("bootstrap leaked rejected sources or inherited conflicting guidance")
			}
			for _, want := range []string{"roughly one paragraph per session", "field chronicle", "don't invent a resolution, identity", "sole source of new facts", "not a recap titled for one session", "historian's voice", "not invented narrator experiences", "no title or session headings"} {
				if !strings.Contains(prompt, want) {
					t.Errorf("missing bootstrap guidance: %q", want)
				}
			}
			var input DocumentInput
			switch request.Model {
			case "reviewer":
				var review struct {
					Input     DocumentInput
					Candidate string
				}
				if err := json.Unmarshal([]byte(payload), &review); err != nil || review.Candidate != full || !strings.Contains(payload, dialogue) {
					t.Error("reviewer lost candidate or independent dialogue", err)
				}
				input = review.Input
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			case "writer":
				if err := json.Unmarshal([]byte(payload), &input); err != nil {
					t.Error(err)
				}
				if len(input.Evidence)+len(input.Dialogue)+len(input.SourceCues) != 0 || strings.Contains(payload, dialogue) {
					t.Error("writer received other sources of current events")
				}
				modelResponse(w, full)
			default:
				t.Errorf("unexpected bootstrap model %q", request.Model)
			}
			if input.Title != "Campaign Summary So Far" || input.Prior != prior || input.PriorRelevant != "" || input.Backbone != full {
				t.Error("bootstrap lost titled session boundaries or accepted backbone", input)
			}
		})
		m.InitializeChronicle = true
		d := Document{Kind: "campaign so far"}
		in := documentInput(r, d, []SourceCue{{Number: 1, Text: dialogue}}, nil, m)
		if _, _, err := m.Write(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		if _, _, err := m.Review(context.Background(), in, full); err != nil {
			t.Fatal(err)
		}
		for _, unsafe := range []string{"# Welcome\n## Summary\nUnnumbered draft.", "# #0 : Welcome\n## Summary\nMalformed zero.", "# 3: Current\nNot prior.\n# 4: Later\nNot prior.", "# 1: A\nFirst.\n# 1: B\nDuplicate."} {
			data.Aggregate = unsafe
			setData(&r, data)
			in := documentInput(r, d, nil, nil, m)
			if _, _, err := m.Write(context.Background(), in); err == nil || !strings.Contains(err.Error(), "verified numbered prior") {
				t.Fatal("accepted unverified bootstrap history", err)
			}
		}
		if calls != 2 {
			t.Fatal("unexpected bootstrap model calls", calls)
		}
	}
}

func TestChronicleEditionPromptsAndLongerCorrections(t *testing.T) {
	for _, tc := range []struct {
		name, mode, marker string
		base               *ChronicleBase
		aggregate          string
		bounded            bool
	}{
		{"bootstrap", "bootstrap", "Explicit initial chronicle bootstrap", &ChronicleBase{}, "# 1: Earlier\nPlayed history.", false},
		{"legacy", "", "standalone historical summary", nil, "Played history.", false},
		{"legacy without history", "", "standalone historical summary", nil, "", false},
		{"continuation", "continuation", "ONLY the new passage", &ChronicleBase{Text: "Played history."}, "", true},
		{"initial", "initial", "no prior played history", &ChronicleBase{}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const full = "Accepted current recap."
			r := Run{Number: 3, Documents: []Document{{Kind: "full", Text: full, State: "accepted"}}}
			setData(&r, RunData{Chronicle: tc.base, Aggregate: tc.aggregate})
			d := Document{Kind: "campaign so far", Text: strings.Repeat("word ", 300) + "end.", Used: 1}
			candidate := strings.Replace(d.Text, "end.", "new end.", 1)
			m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string
					Messages []struct{ Content string }
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					t.Error(err)
					return
				}
				prompt, payload := in.Messages[0].Content, in.Messages[1].Content
				if !strings.Contains(prompt, tc.marker) || strings.Contains(prompt, "100–175 body words") != tc.bounded || strings.Contains(prompt, "around 300 words") != tc.bounded || strings.Contains(prompt, "no prior played history") != (tc.mode == "initial") || strings.Contains(prompt, "ONLY the new passage") != (tc.mode == "continuation") {
					t.Error("wrong edition rubric", prompt)
				}
				for _, guidance := range []string{"natural paragraph breaks when focus, location, or stakes shift", "Keep connected actions and consequences together", "A short, coherent passage may remain one paragraph"} {
					if strings.Contains(prompt, guidance) != tc.bounded {
						t.Errorf("wrong edition pacing guidance for %q: %s", guidance, prompt)
					}
				}
				if strings.Contains(prompt, "one or two paragraphs") {
					t.Error("obsolete paragraph target", prompt)
				}
				if !strings.Contains(payload, full) || (tc.aggregate != "" && !strings.Contains(payload, "Played history.")) {
					t.Error("missing historical or current source", payload)
				}
				if in.Model == "writer" {
					if !strings.Contains(prompt, "instead of a regenerated document") || strings.Contains(prompt, "Advisory replacement budget:") {
						t.Error("chronicle corrections must remain targeted without prose recap budgets")
					}
					modelResponse(w, `{"edits":[{"before":"end.","after":"new end."}]}`)
				} else {
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
				}
			})
			m.InitializeChronicle = true
			input := documentInput(r, d, nil, nil, m)
			wantPrior := tc.aggregate
			if tc.mode == "bootstrap" {
				wantPrior = "## Prior played session 1\n\nPlayed history."
			}
			if input.ChronicleMode != tc.mode || (tc.mode != "continuation" && input.Prior != wantPrior) {
				t.Fatal("wrong edition input", input)
			}
			got, _, err := m.Write(context.Background(), input)
			if err != nil || got != candidate {
				t.Fatal("longer chronicle edit rejected", err)
			}
			if _, _, err := m.Review(context.Background(), input, candidate); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestChronicleMissingHistoryHoldsOnlyOptional(t *testing.T) {
	var cumulativeCalls int
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
			return
		}
		switch in.Model {
		case "evidence":
			var cues []SourceCue
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &cues)
			modelResponse(w, validEvidenceJSON(cues))
		case "writer":
			var d DocumentInput
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
			switch {
			case d.Kind == "cumulative":
				cumulativeCalls++
			case d.Style == "limerick":
				if len(d.Stanzas) > 0 {
					modelResponse(w, `{"edits":[]}`)
				} else {
					modelResponse(w, "One\nTwo\nThree\nFour\nFive")
				}
			case d.Kind == "teaser":
				modelResponse(w, "Title\n\nInvitation")
			default:
				modelResponse(w, "Synthetic candidate")
			}
		case "reviewer":
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		}
	}, 1)
	data, _ := runData(r)
	data.Chronicle = &ChronicleBase{Path: chronicleName}
	data.Aggregate = "Established history."
	data.AggregateHash = hash([]byte(data.Aggregate))
	setData(&r, data)
	r.Status = "ready"
	if err := a.generate(&r); err != nil {
		t.Fatal(err)
	}
	d := findDoc(&r, "campaign so far")
	if d == nil || d.State != "held" || len(d.Findings) != 1 || !strings.Contains(d.Findings[0], "initialize_chronicle") || cumulativeCalls != 0 || !accepted(*findDoc(&r, "teaser")) {
		t.Fatal("missing chronicle prevented sibling work or called writer", d, cumulativeCalls)
	}
}

func TestChronicleInitialAndLegacyRelease(t *testing.T) {
	for _, mode := range []string{"initial", "bootstrap", "hold", "omitted", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			a, r := standalonePublicationFixture(t, "")
			data, _ := runData(r)
			base, _ := campaignPath(data.Settings.ObsidianFolder)
			dir := filepath.Join(a.cfg.Vault, base)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			rootPath := filepath.Join(dir, chronicleName)
			if mode != "initial" {
				if err := os.WriteFile(filepath.Join(dir, "Session Notes.md"), []byte("Earlier aggregate.\r\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "legacy" {
				if err := os.WriteFile(rootPath, []byte("Legacy root history."), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.vaultContext(&data); err != nil {
				t.Fatal(err)
			}
			if mode == "legacy" {
				data.Chronicle = nil
			}
			if mode == "bootstrap" {
				m, err := a.pinnedModelSettings(r)
				if err != nil {
					t.Fatal(err)
				}
				m.InitializeChronicle = true
				b, err := toml.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				r.ModelRevision = hash(b)
				if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, b, stamp()); err != nil {
					t.Fatal(err)
				}
			}
			setData(&r, data)
			d := Document{Kind: "campaign so far", State: "accepted", Text: "New edition."}
			if mode == "omitted" {
				d.State = "omitted"
			}
			r.Documents = append(r.Documents, d)
			err := a.prepareRelease(&r)
			if mode == "hold" {
				if err == nil || !strings.Contains(err.Error(), "initialize_chronicle") {
					t.Fatal("bootstrap not held", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, _ = runData(r)
			var plan ReleasePlan
			if err := json.Unmarshal(data.Plan, &plan); err != nil {
				t.Fatal(err)
			}
			if err := PublishRelease(a.cfg.State, plan); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(rootPath)
			switch mode {
			case "legacy":
				if err != nil || string(b) != "Legacy root history." {
					t.Fatal("legacy run replaced root", err)
				}
			case "omitted":
				if !os.IsNotExist(err) {
					t.Fatal("omitted chronicle released", err)
				}
			default:
				if err != nil || string(b) != d.Text {
					t.Fatal("missing root edition", err)
				}
			}
		})
	}
}

func TestChroniclePublication(t *testing.T) {
	a, r := standalonePublicationFixture(t, "")
	data, _ := runData(r)
	base, _ := campaignPath(data.Settings.ObsidianFolder)
	path := filepath.Join(a.cfg.Vault, base, "Synthetic "+chronicleName)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	old := strings.Repeat("The earlier adventure continued.\r\n\r\n", 80)
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.vaultContext(&data); err != nil {
		t.Fatal(err)
	}
	setData(&r, data)
	d := Document{Kind: "campaign so far", State: "accepted", Text: "Edited new passage.", Revision: 2}
	r.Documents = append(r.Documents, d)
	if err := a.save(&r, "review", "synthetic manual passage"); err != nil {
		t.Fatal(err)
	}
	want := old + d.Text
	if text, err := publicationText(r, d); err != nil || text != want {
		t.Fatal("assembled wrong edition", err)
	}
	attachments, err := releaseAttachments(r)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range attachments {
		if f.Filename == "campaign-so-far.pdf" {
			found = true
			if bytes.Count(f.Bytes, []byte("/Type /Page\n")) < 2 {
				t.Fatal("attachment missing history")
			}
		}
	}
	if !found {
		t.Fatal("chronicle attachment missing")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetPathValue("id", r.ID)
	req.SetPathValue("kind", d.Kind)
	w := httptest.NewRecorder()
	a.pdfHTTP(w, req)
	if w.Code != 200 || bytes.Count(w.Body.Bytes(), []byte("/Type /Page\n")) < 2 {
		t.Fatal("download missing history", w.Code)
	}
	if err := a.prepareRelease(&r); err != nil {
		t.Fatal(err)
	}
	data, _ = runData(r)
	var plan ReleasePlan
	if err := json.Unmarshal(data.Plan, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.ChroniclePath != data.Chronicle.Path {
		t.Fatal("wrong root target", plan.ChroniclePath)
	}
	if err := os.WriteFile(path, []byte(old+"External update"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := PublishRelease(a.cfg.State, plan); err == nil {
		t.Fatal("overwrote changed chronicle")
	}
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(path), chronicleName)
	if err := os.WriteFile(alias, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := PublishRelease(a.cfg.State, plan); err == nil {
		t.Fatal("published ambiguous target")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	for _, publish := range []func() error{func() error { return PublishRelease(a.cfg.State, plan) }, func() error { return RecoverRelease(a.cfg.State, r.ID) }, func() error { return VerifyRelease(plan) }} {
		if err := publish(); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Fatal("lost or duplicated frozen bytes", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "Session 2", d.Kind+".md")); !os.IsNotExist(err) {
		t.Fatal("wrote per-session chronicle")
	}
	if err := a.vaultContext(&data); err != nil {
		t.Fatal(err)
	}
	setData(&r, data)
	if err := a.prepareRelease(&r); err == nil || !strings.Contains(err.Error(), "canonical target already exists") {
		t.Fatal("duplicate session allowed with fresh base", err)
	}
}
