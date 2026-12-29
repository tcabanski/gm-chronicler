// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestEditorialAggregateContext(t *testing.T) {
	const marker = "\n--- Session Notes.md ---\n"
	const aggregate = "Earlier played events.\n--- Glossary.md ---\nHistory within the aggregate.\n"
	const other = "Roster\n--- Cast.md ---\nCast\n--- Glossary.md ---\nNames\n--- Corrections.md ---\nFacts\n--- Boundaries.md ---\nLimits"
	digest := hash([]byte(aggregate))
	for _, tc := range []struct{ name, context, digest, want string }{
		{"exact", other + marker + aggregate, digest, other},
		{"only aggregate", marker + aggregate, digest, ""},
		{"earlier similar marker", other + marker + "Other note" + marker + aggregate, digest, other + marker + "Other note"},
		{"no hash", other + marker + aggregate, "", other + marker + aggregate},
		{"bad hash", other + marker + aggregate, "bad", other + marker + aggregate},
		{"no marker", other + "\n" + aggregate, digest, other + "\n" + aggregate},
		{"partial", other + marker + "Earlier played events.", digest, other + marker + "Earlier played events."},
		{"not final section", other + marker + aggregate + "\n--- Boundaries.md ---\nMore limits", digest, other + marker + aggregate + "\n--- Boundaries.md ---\nMore limits"},
		{"not line delimiter", other + strings.TrimPrefix(marker, "\n") + aggregate, digest, other + strings.TrimPrefix(marker, "\n") + aggregate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Run{Documents: []Document{{Kind: "full", State: "accepted", Text: "Accepted backbone"}}}
			setData(&r, RunData{Context: tc.context, Aggregate: aggregate, AggregateHash: tc.digest})
			frozen := string(r.Internal)
			cues := []SourceCue{{Number: 1, Text: "First"}, {Number: 2, Text: "Last"}}
			ev := []Evidence{{Coverage: []CueCoverage{{Cue: 1, Status: "evidence"}, {Cue: 2, Status: "evidence"}}, Facts: []EvidenceFact{{Fact: "All facts", Citations: []Citation{{Cue: 1, Quote: "First"}, {Cue: 2, Quote: "Last"}}}}}}
			for _, kind := range []string{"full", "snarky", "campaign so far", "teaser"} {
				in := documentInput(r, Document{Kind: kind}, cues, ev)
				if len(in.Context) != 1 || in.Context[0].Text != tc.want || !reflect.DeepEqual(in.SourceCues, cues) || !reflect.DeepEqual(in.Evidence, ev) || string(r.Internal) != frozen {
					t.Fatal("context removal changed other input or frozen data", kind, in.Context)
				}
				if kind == "campaign so far" && in.Prior != aggregate || kind != "campaign so far" && in.Prior != "" {
					t.Fatal("wrong aggregate routing", kind)
				}
			}
		})
	}
}

// The fixture uses the same synthetic source, local HTTP model and SQLite setup as evidence tests.
func TestEditorialReviewRecovery(t *testing.T) {
	const rejected = `{"verdict":"PRIVATE_REJECTED","findings":[]}`
	const clean = `{"verdict":"clean","findings":[]}`
	writers, reviews := map[string]int{}, map[string]int{}
	versions := map[string]int{}
	var mu sync.Mutex
	var a *App
	var r Run
	a, r = evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var payload struct {
			Model    string
			Messages []struct{ Content string }
		}
		if json.NewDecoder(req.Body).Decode(&payload) != nil || len(payload.Messages) != 2 {
			t.Error("bad payload")
			return
		}
		prompt, body := payload.Messages[0].Content, payload.Messages[1].Content
		if compressionNoop(t, w, prompt, body) || fixtureSelectLimerick(w, prompt) {
			return
		}
		if strings.Contains(prompt+body, "PRIVATE_REJECTED") {
			t.Error("rejected review fed back")
		}
		if payload.Model == "evidence" {
			var cues []SourceCue
			_ = json.Unmarshal([]byte(body), &cues)
			modelResponse(w, validEvidenceJSON(cues))
			return
		}
		var input DocumentInput
		if payload.Model == "writer" {
			_ = json.Unmarshal([]byte(body), &input)
		} else {
			var review struct {
				Input     DocumentInput
				Candidate string
			}
			_ = json.Unmarshal([]byte(body), &review)
			input = review.Input
			if review.Candidate == "" {
				t.Error("missing candidate")
			}
		}
		kind := input.Kind
		if kind == "variant" {
			kind = input.Style
		} else if kind == "cumulative" {
			kind = "campaign so far"
		}
		if payload.Model == "writer" {
			mu.Lock()
			writers[kind]++
			candidate := writers[kind]
			mu.Unlock()
			text := fmt.Sprintf("Candidate %s %d", kind, candidate)
			if len(input.Stanzas) > 0 && kind == "limerick" {
				lines := append([]string(nil), input.Stanzas[0].Lines...)
				lines[0] = fmt.Sprintf("Candidate %s %d", kind, candidate)
				modelResponse(w, stanzaPatch(1, strings.Join(lines, "\n")))
				return
			}
			if input.Previous != "" && kind != "teaser" {
				modelResponse(w, fmt.Sprintf(`{"edits":[{"before":"%d","after":"%d"}]}`, candidate-1, candidate))
				return
			}
			switch kind {
			case "limerick":
				text = "A\nB\nC\nD\nE"
			case "teaser":
				text = "Title\n\nInvitation"
			}
			modelResponse(w, text)
			return
		}
		mu.Lock()
		reviews[kind]++
		review := reviews[kind]
		mu.Unlock()
		stored, err := a.load(r.ID)
		mu.Lock()
		stale := err != nil || stored.Version <= versions[kind]
		versions[kind] = stored.Version
		mu.Unlock()
		if stale {
			t.Error("review not durably reserved", kind, err)
		} else if d := findDoc(&stored, kind); d == nil || d.State != "in review" {
			t.Error("review not reserved on candidate", kind)
		}
		if kind == "full" && review == 1 || kind == "snarky" && review <= 9 {
			modelResponse(w, rejected)
		} else {
			modelResponse(w, clean)
		}
	}, 2)
	count := func(m map[string]int, kind string) int {
		mu.Lock()
		defer mu.Unlock()
		return m[kind]
	}
	snapshotCounts := func(m map[string]int) map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]int, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	r.Status = "ready"
	if err := a.generate(&r); err != nil {
		t.Fatal(err)
	}
	if len(r.Documents) != 5 || !accepted(*findDoc(&r, "full")) || !accepted(*findDoc(&r, "teaser")) || allAccepted(r) || cleanEdition(r) {
		t.Fatal("held optional sibling prevented independent work or allowed publication")
	}
	snarky := findDoc(&r, "snarky")
	if snarky.State != "held" || len(snarky.Review) != 0 || len(snarky.Findings) != 1 || !strings.Contains(snarky.Findings[0], "review") || eligibleException(*snarky) || snarky.Used != 0 || snarky.Revision != 1 || count(writers, "snarky") != 1 || count(reviews, "snarky") != 3 || count(writers, "full") != 1 || count(reviews, "full") != 2 {
		t.Fatal("wrong first recovery", snarky, snapshotCounts(writers), snapshotCounts(reviews))
	}
	// Generating again leaves accepted, omitted and held candidates untouched.
	findDoc(&r, "limerick").State = "omitted"
	if err := a.save(&r, "test", "omitted fixture"); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(r.Documents)
	if err := a.generate(&r); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(r.Documents)
	if string(before) != string(after) || count(reviews, "snarky") != 3 || count(writers, "limerick") != 3 {
		t.Fatal("generate changed locked candidates")
	}
	// Simulate interrupted explicit review with stale accepted review data. The
	// existing review action is the only replay authorization, not generate.
	snarky.State = "in review"
	snarky.Review = json.RawMessage(`{"verdict":"minor","findings":[{"severity":"minor","code":"grammar","description":"Old finding","verified":true,"citations":[]}]}`)
	r.Status = "interrupted"
	if err := a.save(&r, "test", "interrupted fixture"); err != nil {
		t.Fatal(err)
	}
	path := "/api/runs/" + r.ID + "/action"
	if w := localJSON(a, path, Action{Action: "generate", ActionID: randomID(), Version: r.Version}); w.Code != 409 {
		t.Fatal("interrupted generation replayed", w.Code)
	}
	act := func(action, reason string) {
		t.Helper()
		d := findDoc(&r, "snarky")
		in := Action{Action: action, ActionID: randomID(), Version: r.Version, Revision: d.Revision, Kind: d.Kind, Reason: reason}
		if w := localJSON(a, path, in); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		r = waitEvidenceWork(t, a, r.ID)
		if w := localJSON(a, path, in); w.Code != 200 {
			t.Fatal("duplicate action", w.Code)
		}
		in.ActionID = randomID()
		if w := localJSON(a, path, in); w.Code != 409 {
			t.Fatal("stale version", w.Code)
		}
	}
	act("review", "")
	snarky = findDoc(&r, "snarky")
	if snarky.State != "held" || len(snarky.Review) != 0 || eligibleException(*snarky) || snarky.Revision != 1 || snarky.Used != 0 || count(reviews, "snarky") != 6 || count(writers, "snarky") != 1 {
		t.Fatal("stale review or candidate changed", snarky)
	}
	act("rewrite", "Try another draft")
	snarky = findDoc(&r, "snarky")
	if snarky.State != "held" || snarky.Used != 1 || snarky.Revision != 2 || len(snarky.History) != 1 || snarky.History[0].Text != "Candidate snarky 1" || count(reviews, "snarky") != 9 || count(writers, "snarky") != 2 {
		t.Fatal("review recovery consumed a rewrite or changed history", snarky)
	}
	act("review", "")
	if !allAccepted(r) || findDoc(&r, "snarky").State != "accepted" || count(reviews, "snarky") != 10 || count(writers, "snarky") != 2 || r.Approved || len(r.Receipts) != 0 {
		t.Fatal("explicit review did not recover the candidate without delivery")
	}
	files, err := filepath.Glob(filepath.Join(a.cfg.State, "review-rejected-*.txt"))
	if err != nil || len(files) != 10 {
		t.Fatal("incorrect artifact count", files, err)
	}
	for _, file := range files {
		st, err := os.Stat(file)
		b, readErr := os.ReadFile(file)
		_, body, split := strings.Cut(string(b), "\n")
		if err != nil || readErr != nil || st.Mode().Perm() != 0600 || !split || body != rejected || !strings.Contains(string(b), `"category":"schema_mismatch"`) || !strings.Contains(filepath.Base(file), hash([]byte(r.ID))) {
			t.Fatal("invalid private artifact", err, readErr)
		}
	}
	var usage, failures int
	if err := a.db.QueryRow(`SELECT count(*) FROM events WHERE run=? AND stage='model usage'`, r.ID).Scan(&usage); err != nil || usage != 26 {
		t.Fatal("missing per-attempt usage", usage, err)
	}
	if err := a.db.QueryRow(`SELECT count(*) FROM events WHERE run=? AND stage='review failure'`, r.ID).Scan(&failures); err != nil || failures != 10 {
		t.Fatal("missing failure events", failures, err)
	}
	snapshot := localRequest(a, "GET", "/api/snapshot", nil, "", "").Body.String()
	if strings.Contains(snapshot, "PRIVATE_REJECTED") || strings.Contains(snapshot, "review-rejected-") {
		t.Fatal("rejected review exposed in API")
	}
}

func TestFindingCodeControlsAcrossSessions(t *testing.T) {
	for i, session := range []struct {
		kind, source, candidate, severity, code, state, malformed, diagnostic string
	}{
		{"full", "We diverted the flood into a reservoir.", "The flood reached the village.", "major", "fact", "accepted with warnings", `"code":"grammar+PROVIDER_CODE",`, invalidFindingCode},
		{"snarky", "We paid the ferryman with a button.", "A button bought a crossing.", "suggestion", "style", "accepted", `"code":"style","code":"privacy",`, "malformed/schema: invalid review JSON"},
		{"limerick", "The choir woke the guard.", "The choir began\nThe guard dropped a pan\nHe rose with a start\nHand over heart\nAnd out of the doorway he ran", "minor", "style", "accepted with warnings", `"code":"privacy",`, invalidFindingCode},
	} {
		t.Run(session.kind, func(t *testing.T) {
			for _, valid := range []bool{true, false} {
				calls := 0
				var originalInput string
				a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
					calls++
					var payload struct{ Messages []struct{ Content string } }
					if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 {
						t.Error("invalid reviewer request", err)
						return
					}
					prompt, input := payload.Messages[0].Content, payload.Messages[1].Content
					if !strings.Contains(prompt, findingCodeInstructions()) || !strings.Contains(input, session.source) || strings.Contains(prompt+input, "PROVIDER_") {
						t.Error("review lost its code contract or source, or echoed rejected output")
					}
					if calls == 1 {
						originalInput = input
					} else if input != originalInput || !strings.Contains(prompt, "Previous review failed local validation:") {
						t.Error("correction is not an independent retry of the same input")
					}
					code, description := fmt.Sprintf(`"code":%q,`, session.code), "Independent reason"
					if !valid {
						code, description = session.malformed, "PROVIDER_REASON"
					}
					modelResponse(w, fmt.Sprintf(`{"verdict":%q,"findings":[{"severity":%q,%s"description":%q,"verified":true,"citations":[]}]}`, session.severity, session.severity, code, description))
				}, 1)
				r.Number = i + 10
				if session.kind != "full" {
					r.Documents = append(r.Documents, Document{Kind: "full", Text: session.source, State: "accepted"})
				}
				r.Documents = append(r.Documents, Document{Kind: session.kind, Text: session.candidate, Revision: 1, State: "in review"})
				d := findDoc(&r, session.kind)
				m, err := a.pinnedModels(r)
				if err != nil {
					t.Fatal(err)
				}
				cue := SourceCue{Number: 1, Text: session.source}
				evidence := Evidence{Facts: []EvidenceFact{{Fact: session.source, Citations: []Citation{{1, session.source}}}}}
				if err := a.reviewCandidate(&r, d, m, []SourceCue{cue}, []Evidence{evidence}); err != nil {
					t.Fatal(err)
				}
				if valid {
					if calls != 1 || d.State != session.state || !strings.Contains(string(d.Review), "Independent reason") {
						t.Fatalf("valid classification did not retain its reason and decision: %d calls, %+v", calls, d)
					}
				} else {
					if calls != 3 || d.State != "held" || len(d.Review) != 0 || len(d.Findings) != 1 || !strings.Contains(d.Findings[0], session.diagnostic) || accepted(*d) || eligibleException(*d, r) || autoAccept(*d, "accept_with_warnings", r) {
						t.Fatalf("malformed classification escaped the hold: %d calls, %+v", calls, d)
					}
					if files, err := filepath.Glob(filepath.Join(a.cfg.State, "review-rejected-*.txt")); err != nil || len(files) != 0 {
						t.Fatalf("malformed classification was retained: %v, %v", files, err)
					}
				}
			}
		})
	}
}

func TestReviewRetryRecoveryAndExhaustion(t *testing.T) {
	const source = "We leave. The party carries the lantern."
	const candidate = "The party leaves with the lantern."
	t.Run("malformed then bad citation then valid review recovers", func(t *testing.T) {
		calls := 0
		var firstInput string
		var prompts []string
		a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			calls++
			var call struct {
				Model    string
				Messages []struct{ Content string }
			}
			if err := json.NewDecoder(req.Body).Decode(&call); err != nil || len(call.Messages) != 2 || call.Model != "reviewer" {
				t.Error("unexpected review route", call.Model, err)
				return
			}
			prompt, input := call.Messages[0].Content, call.Messages[1].Content
			prompts = append(prompts, prompt)
			if calls == 1 {
				firstInput = input
			} else if input != firstInput {
				t.Error("retry changed saved candidate or review input")
			}
			switch calls {
			case 1:
				modelResponse(w, `{"verdict":"clean","findings":[{"severity":"minor","code":"style","description":"PROVIDER_MALFORMED","verified":true,"citations":[]}`)
			case 2:
				if !strings.Contains(prompt, "Previous review failed local validation: malformed/schema: invalid review JSON") || strings.Contains(prompt, "PROVIDER_MALFORMED") {
					t.Error("malformed review correction not sanitized")
				}
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_CITATION","verified":true,"citations":[{"cue":99}]}]}`)
			case 3:
				if !strings.Contains(prompt, "Previous review failed local validation: unsupported citation: unknown cue 99 at finding index 0") || strings.Contains(prompt, "PROVIDER_CITATION") || strings.Contains(prompt, "invented") {
					t.Error("citation review correction not sanitized")
				}
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			default:
				t.Error("extra review retry", calls)
				http.Error(w, "extra", 500)
			}
		}, 1)
		r.Documents = append(r.Documents, Document{Kind: "full", Text: candidate, Revision: 2, Used: 0, Max: 2, State: "in review"})
		d := findDoc(&r, "full")
		m, err := a.pinnedModels(r)
		if err != nil {
			t.Fatal(err)
		}
		cue := SourceCue{Number: 1, Text: source}
		evidence := Evidence{Facts: []EvidenceFact{{Fact: source, Citations: []Citation{{1, source}}}}}
		if err := a.reviewCandidate(&r, d, m, []SourceCue{cue}, []Evidence{evidence}); err != nil {
			t.Fatal(err)
		}
		if calls != 3 || d.State != "accepted" || d.Text != candidate || d.Revision != 2 || d.Used != 0 || !strings.Contains(string(d.Review), `"verdict":"clean"`) {
			t.Fatalf("correction did not recover valid review: calls=%d %+v", calls, d)
		}
		if len(prompts) != 3 || strings.Contains(prompts[0], "Previous review failed local validation:") {
			t.Fatal("incorrect review correction prompts")
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		usage, reserves := 0, 0
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
			if e.Stage == "review" && strings.Contains(e.Detail, "corrective review reserved") {
				reserves++
			}
		}
		if usage != 3 || reserves != 2 {
			t.Fatal("missing retry usage or reservations", usage, reserves)
		}
	})
	t.Run("exhaustion holds saved candidate", func(t *testing.T) {
		calls := 0
		var firstInput string
		responses := []string{
			`{"verdict":"clean","findings":[{"severity":"minor","code":"style","description":"PROVIDER_RETRY","verified":true,"citations":[]}`,
			`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_RETRY","verified":true,"citations":[{"cue":99}]}]}`,
			`{"verdict":"clean","findings":[{"severity":"minor","code":"style","description":"PROVIDER_RETRY","verified":true,"citations":[]}`,
		}
		a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
			calls++
			var call struct {
				Model    string
				Messages []struct{ Content string }
			}
			if err := json.NewDecoder(req.Body).Decode(&call); err != nil || len(call.Messages) != 2 || call.Model != "reviewer" {
				t.Error("unexpected review route", call.Model, err)
				return
			}
			prompt, input := call.Messages[0].Content, call.Messages[1].Content
			if strings.Contains(prompt, "PROVIDER_RETRY") {
				t.Error("rejected review content leaked into correction")
			}
			if calls == 1 {
				firstInput = input
			} else if input != firstInput {
				t.Error("retry changed saved candidate or review input")
			}
			if calls > len(responses) {
				t.Error("review retry exceeded bound", calls)
				http.Error(w, "extra", 500)
				return
			}
			modelResponse(w, responses[calls-1])
		}, 1)
		r.Documents = append(r.Documents, Document{Kind: "full", Text: candidate, Revision: 2, Used: 0, Max: 2, State: "in review"})
		d := findDoc(&r, "full")
		m, err := a.pinnedModels(r)
		if err != nil {
			t.Fatal(err)
		}
		cue := SourceCue{Number: 1, Text: source}
		evidence := Evidence{Facts: []EvidenceFact{{Fact: source, Citations: []Citation{{1, source}}}}}
		if err := a.reviewCandidate(&r, d, m, []SourceCue{cue}, []Evidence{evidence}); err != nil {
			t.Fatal(err)
		}
		if calls != 3 || d.State != "held" || d.Text != candidate || d.Revision != 2 || d.Used != 0 || len(d.Review) != 0 || len(d.Findings) != 1 || !strings.Contains(d.Findings[0], "rejected three times") || !strings.Contains(d.Findings[0], "invalid review JSON") || accepted(*d) {
			t.Fatalf("review retry exhaustion did not hold candidate: calls=%d %+v", calls, d)
		}
		events, err := a.events(0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		usage := 0
		for _, e := range events {
			if e.Stage == "model usage" {
				usage++
			}
		}
		if usage != 3 {
			t.Fatal("missing usage for exhausted review attempts", usage)
		}
	})
}

func TestProtectedReviewStaysHeldAndOutOfWriterFeedback(t *testing.T) {
	const source, candidate = "We closed the shutters.", "They closed the shutters."
	const private = "PROVIDER_PRIVATE_DESCRIPTION"
	writes := 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		var call struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&call); err != nil || len(call.Messages) != 2 {
			t.Error("invalid model request", err)
			return
		}
		if call.Model == "reviewer" {
			modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"`+private+`","verified":true,"citations":[]},{"severity":"minor","code":"writing","description":"Tighten the opening.","verified":true,"citations":[]}]}`)
			return
		}
		writes++
		var in DocumentInput
		system, payload := call.Messages[0].Content, call.Messages[1].Content
		if err := json.Unmarshal([]byte(payload), &in); err != nil || !strings.HasPrefix(system, WriterPromptVersion+"-") || strings.Contains(system+payload, private) {
			t.Error("unexpected or unredacted writer request")
		}
		if writes == 1 {
			if in.Feedback == nil || in.Feedback.Verdict != "minor" || len(in.Feedback.Findings) != 1 || in.Feedback.Findings[0].Code != "writing" || !strings.Contains(system, "retain only player-visible facts") {
				t.Error("writer did not receive only ordinary feedback and a generic privacy instruction")
			}
		} else if in.Feedback != nil {
			t.Error("writer received malformed feedback")
		}
		modelResponse(w, `{"edits":[]}`)
	}, 1)
	r.Documents = append(r.Documents, Document{Kind: "full", Text: candidate, Revision: 1, State: "in review"})
	d := findDoc(&r, "full")
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	cues := []SourceCue{{Number: 1, Text: source}}
	evidence := []Evidence{{Facts: []EvidenceFact{{Fact: source, Citations: []Citation{{1, source}}}}}}
	if err := a.reviewCandidate(&r, d, m, cues, evidence); err != nil {
		t.Fatal(err)
	}
	if d.State != "held" || len(d.Findings) != 2 || !strings.Contains(d.Findings[0], "privacy") || strings.Contains(string(d.Review)+strings.Join(d.Findings, ""), private) {
		t.Fatalf("protected finding was not held and redacted: %+v", d)
	}
	d.Used = 1
	in := documentInput(r, *d, cues, evidence, m)
	if _, _, err := m.Write(context.Background(), in); err != nil || writes != 1 {
		t.Fatal("writer was not called", err)
	}
	in.Feedback.Findings[0].Code = "writing+privacy"
	if _, _, err := m.Write(context.Background(), in); err != nil || writes != 2 {
		t.Fatal("writer was not called after discarding malformed feedback", err)
	}
}

func TestEditorialStopsOnUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name, role, category   string
		corrective, checkpoint bool
	}{
		{"writer auth", "writer", "authentication", false, false},
		{"review refusal", "reviewer", "refusal", false, false},
		{"review password", "reviewer", "unsafe output", false, false},
		{"incomplete correction", "reviewer", "incomplete finish", true, false},
		{"failed correction reservation", "reviewer", "reservation", true, true},
		{"failed verdict checkpoint", "reviewer", "verdict", false, true},
		{"full held", "reviewer", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writers, reviews := 0, 0
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string
					Messages []struct{ Content string }
				}
				_ = json.NewDecoder(req.Body).Decode(&in)
				switch in.Model {
				case "evidence":
					var cues []SourceCue
					_ = json.Unmarshal([]byte(in.Messages[1].Content), &cues)
					modelResponse(w, validEvidenceJSON(cues))
				case "writer":
					writers++
					if tc.role == "writer" {
						http.Error(w, "PRIVATE_PROVIDER_ERROR", http.StatusUnauthorized)
					} else {
						modelResponse(w, "Saved candidate")
					}
				case "reviewer":
					reviews++
					if tc.corrective && reviews == 1 || tc.name == "full held" {
						modelResponse(w, `{`)
					} else if tc.corrective {
						fmt.Fprint(w, `{"choices":[{"finish_reason":"length","message":{"content":"PRIVATE_PROVIDER_ERROR"}}]}`)
					} else if tc.checkpoint {
						modelResponse(w, `{"verdict":"clean","findings":[]}`)
					} else if tc.name == "review password" {
						modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"synthetic-password-only","verified":true,"citations":[]}]}`)
					} else {
						fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"refusal":"PRIVATE_PROVIDER_ERROR"}}]}`)
					}
				}
			}, 1)
			r.Status = "ready"
			if tc.checkpoint {
				when := "NEW.stage='verdict'"
				if tc.corrective {
					when = "NEW.stage='review' AND NEW.detail LIKE '%corrective review reserved'"
				}
				if _, err := a.db.Exec(`CREATE TRIGGER fail_checkpoint BEFORE INSERT ON events WHEN ` + when + ` BEGIN SELECT RAISE(ABORT,'PRIVATE_PROVIDER_ERROR'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.save(&r, "test", "ready fixture"); err != nil {
				t.Fatal(err)
			}
			a.runWork(r.ID, "generate", Action{})
			r, err := a.load(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantReviews := 1
			if tc.role == "writer" {
				wantReviews = 0
			} else if tc.name == "full held" {
				wantReviews = 3
			} else if tc.corrective && !tc.checkpoint {
				wantReviews = 2
			}
			if writers != 1 || reviews != wantReviews || len(r.Documents) != 1 || r.Documents[0].Used != 0 || len(r.Documents[0].Review) != 0 || r.Approved || len(r.Receipts) != 0 || allAccepted(r) {
				t.Fatal("unexpected retries, derivatives or acceptance", writers, reviews, r.Documents)
			}
			if tc.name == "full held" {
				if r.Status != "held" || r.Documents[0].State != "held" {
					t.Fatal("exhausted full review not held", r)
				}
			} else if r.Status != "interrupted" || !strings.Contains(r.Reason, tc.category) || strings.Contains(r.Reason, "PRIVATE_PROVIDER_ERROR") {
				t.Fatal("uncertainty not safely reported", r.Status, r.Reason)
			}
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			for _, event := range events {
				if event.Review != nil {
					t.Fatal("failed review left completed verdict history", event)
				}
			}
			_ = a.generate(&r)
			if writers != 1 || reviews != wantReviews {
				t.Fatal("generate replayed held or uncertain full")
			}
		})
	}
}

func TestEditorialFrozenEvidencePreflight(t *testing.T) {
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		t.Error("model called without valid full frozen evidence")
		w.WriteHeader(500)
	}, 2)
	for _, raw := range []string{
		`[{"coverage":[{"cue":1,"status":"no_event"}],"facts":[]}]`,
		`[{"coverage":[{"cue":2,"status":"no_event"}],"facts":[]},{"coverage":[{"cue":1,"status":"no_event"}],"facts":[]}]`,
		`[{"coverage":[{"cue":1,"status":"evidence"},{"cue":2,"status":"no_event"}],"facts":[{"fact":"invented","citations":[{"cue":1,"quote":"not in the source"}]}]}]`,
	} {
		data, _ := runData(r)
		data.Evidence = json.RawMessage(raw)
		setData(&r, data)
		for _, work := range []string{"review", "rewrite"} {
			state := "in review"
			if work == "rewrite" {
				state = "revising"
			}
			r.Documents = []Document{{Kind: "full", State: state, Text: "Candidate", Revision: 1}}
			if err := a.documentWork(&r, work, Action{Kind: "full", Revision: 1}); err == nil || !strings.Contains(err.Error(), "Frozen evidence") {
				t.Fatal("bad evidence allowed", raw, err)
			}
		}
	}
}

func TestEditorialRejectedRetention(t *testing.T) {
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) { t.Error("unexpected request") }, 1)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	name := "review-rejected-synthetic.txt"
	path := filepath.Join(a.cfg.State, name)
	large := strings.Repeat("x", 65<<10)
	for _, secret := range []string{`synthetic\u002dsecret`, a.clientSecret} {
		a.retainRejected(r, m, "review", name, large+secret)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("secret beyond retention limit was not screened", err)
		}
	}
	a.retainRejected(r, m, "review", name, large)
	a.retainRejected(r, m, "review", name, "replacement")
	b, err := os.ReadFile(path)
	if err != nil || string(b) != large[:64<<10] {
		t.Fatal("retention not capped or overwritten", err)
	}
}
