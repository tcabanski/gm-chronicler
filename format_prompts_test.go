// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFormatPromptRequests(t *testing.T) {
	for _, tc := range []struct{ kind, style, rubric string }{
		{"full", "", "Full:"},
		{"variant", "", "Variant:"},
		{"variant", "snarky", "Snarky:"},
		{"variant", "dramatic", "Dramatic:"},
		{"variant", "limerick", "Limerick:"},
		{"cumulative", "", "Cumulative:"},
		{"teaser", "", "Teaser:"},
	} {
		t.Run(tc.rubric, func(t *testing.T) {
			input := reviewModelInput()
			input.Kind, input.Style, input.Backbone = tc.kind, tc.style, "Accepted full record."
			input.Prior = "Played history."
			input.Previous = "# Not counted here\r\n\r\nThe door opened.\r\n\r\nThey waited."
			candidate := "# Another title\n\nThe door opened.\n\nThey stayed there."
			const stanza = "They\nWaited\nBy\nThe\nDoor"
			if tc.style == "limerick" {
				input.Previous = stanza + "\r\n\r\nThen\nThey\nReached\nThe\nGate"
				candidate = strings.Replace(input.Previous, "Waited", "Stayed", 1)
			}
			short := tc.kind == "variant"
			version := ReviewPromptVersion
			switch {
			case tc.kind == "full":
				version += "-full-v3"
			case tc.kind == "teaser":
				version += "-teaser-v1"
			case tc.style == "limerick":
				version += "-limerick-v2"
			case short:
				version += "-prose-v2"
			}
			calls := 0
			var firstReviewData string
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req struct {
					Model          string
					Messages       []struct{ Role, Content string }
					ResponseFormat map[string]string `json:"response_format"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 {
					t.Error("invalid request", err)
					return
				}
				system, data := req.Messages[0].Content, req.Messages[1].Content
				if req.Messages[0].Role != "system" || req.Messages[1].Role != "user" {
					t.Error("missing role separation or format rubric")
				}
				prose := short && tc.style != "limerick"
				restrained := prose || tc.kind == "full"
				recap := usesRecapNarration(tc.kind) || usesRecapNarration(tc.style)
				for _, check := range []struct {
					block string
					want  bool
				}{
					{storyPrinciples, true},
					{proseCraft, tc.style != "limerick"},
					{shortVariantPrompt, prose},
					{limerickAccuracyPrompt, tc.style == "limerick"},
					{proseOpenerPrompt, prose},
					{chronicleInstructions(""), tc.kind == "cumulative"},
					{fullDraftPrompt, tc.kind == "full" && calls == 1},
					{fullReviewDetailPrompt, tc.kind == "full" && calls > 2},
					{narrativeReviewPrompt, restrained && calls > 2},
					{proseReviewPrompt, (prose || tc.style == "limerick") && calls > 2},
					{narrativeEditPrompt, restrained && calls == 2},
					{limerickExamples, tc.style == "limerick" && calls <= 2},
					{limerickReviewPrompt, tc.style == "limerick" && calls > 2},
					{recapNarrationPrompt, recap},
					{recapReviewPrompt, recap && calls > 2},
					{fullCompressionPrompt, false},
					{fullComparisonPrompt, false},
					{"150 for setup", false},
					{"45 words for the conflict", false},
					{"administrative healing footers", false},
					{"Full synthetic snark example", false},
				} {
					if strings.Contains(system, check.block) != check.want || strings.Contains(data, check.block) {
						t.Errorf("incorrect editorial block placement: %.60s", check.block)
					}
				}
				for _, check := range []struct{ label, anchors string }{
					{"Full:", "verified ledger|## scene headings|900–1100"},
					{"Variant:", "stand-alone prose"},
					{"Snarky:", "affectionate roast|consequences deliver the joke|escalation or callbacks|Don't mock|fix the weak passage"},
					{"Dramatic:", "previously-on opener|earned stakes|observed detail"},
					{"Limerick:", "AABBA|3/3/2/2/3|150–165|five nonempty lines|funny fifth line"},
					{"Cumulative:", "unresolved obligations|historian's voice"},
					{"Teaser:", "spoiler-free|accepted full recap only|completed action as pending|50–80|150 characters|delivery handles numbering"},
				} {
					_, body, found := strings.Cut(system, "\n"+check.label)
					if found != (check.label == tc.rubric) || strings.Contains(data, check.label) {
						t.Errorf("unexpected rubric presence: %s", check.label)
					}
					if found {
						line, _, _ := strings.Cut(body, "\n")
						for _, anchor := range strings.Split(check.anchors, "|") {
							if !strings.Contains(line, anchor) {
								t.Errorf("rubric %s lacks %q", check.label, anchor)
							}
						}
					}
				}
				measured := tc.kind != "full" && (calls > 2 || (calls == 2 && tc.kind != "teaser"))
				if strings.Contains(system, "Estimated read-aloud time:") != (measured && tc.style != "limerick") || strings.Contains(system, "Advisory replacement budget:") != (calls == 2 && restrained) || strings.Contains(data, "Advisory replacement budget:") || strings.Contains(data, "Estimated read-aloud time:") {
					t.Error("incorrect isolation of pacing measurements or replacement budget")
				}
				if strings.Contains(system, "Measured body word count:") != (measured || (tc.kind == "full" && calls == 2)) || strings.Contains(system, "Measured stanza count:") != (measured && tc.style == "limerick") || strings.Contains(system, "Measured paragraph count:") != (measured && tc.style != "limerick") || strings.Contains(data, "Measured") {
					t.Error("incorrect measurement placement")
				}
				if measured {
					words := 6
					if calls == 2 {
						words = 5
					}
					blockLabel := "paragraph"
					if tc.style == "limerick" {
						blockLabel, words = "stanza", 10
					}
					if !strings.Contains(system, fmt.Sprintf("Measured body word count: %d ", words)) || !strings.Contains(system, "not story facts") || !strings.Contains(system, "Measured "+blockLabel+" count: 2 ") {
						t.Error("wrong local measurements or edit budget")
					}
				}
				if calls <= 2 {
					var payload DocumentInput
					if json.Unmarshal([]byte(data), &payload) != nil || payload.Backbone != input.Backbone {
						t.Error("writer lost accepted backbone")
					}
					targeted := calls == 2 && tc.kind != "teaser"
					patchPrompt := editPrompt
					if tc.style == "limerick" {
						patchPrompt = limerickEditPrompt
					}
					if req.Model != "writer" || (req.ResponseFormat["type"] == "json_object") != targeted || strings.Contains(system, patchPrompt) != targeted || !strings.Contains(system, WriterPromptVersion) {
						t.Error("incorrect writer contract")
					}
					if tc.style == "limerick" && targeted {
						if payload.Previous != "" || len(payload.Stanzas) != 2 || payload.Stanzas[0].Stanza != 1 || payload.Stanzas[1].Stanza != 2 || strings.Contains(data, `"previous"`) {
							t.Error("limerick writer did not receive indexed stanzas only")
						}
						modelResponse(w, stanzaPatch(1, strings.Replace(stanza, "Waited", "Stayed", 1)))
					} else if targeted {
						modelResponse(w, `{"edits":[{"before":"waited","after":"stayed"}]}`)
					} else {
						modelResponse(w, candidate)
					}
					return
				}
				wantVersion := version
				if calls > 3 {
					wantVersion += "-corrected"
				}
				if req.Model != "reviewer" || req.ResponseFormat["type"] != "json_object" || !strings.HasPrefix(system, wantVersion+"\n") || strings.Contains(system, editPrompt) {
					t.Error("incorrect independent reviewer contract")
				}
				for _, phrase := range []string{"Do not downgrade factual or safety problems", "privacy, spoiler, boundary, safety, personal_info, secret", "exact existing non-recap cue numbers", "what the player would misunderstand", "smallest local fix", "Never include a quote field", "Clean requires no findings"} {
					if !strings.Contains(system, phrase) {
						t.Errorf("missing review rule: %s", phrase)
					}
				}
				var payload struct {
					Input     DocumentInput
					Candidate string
				}
				if json.Unmarshal([]byte(data), &payload) != nil || payload.Candidate != candidate || payload.Input.Previous != "" || payload.Input.Feedback != nil || payload.Input.Backbone != input.Backbone || len(payload.Input.SourceCues) != len(input.SourceCues) {
					t.Error("review independence or source cues lost")
				}
				if calls == 3 {
					firstReviewData = data
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"OLD_PROVIDER_OUTPUT","verified":true,"citations":[{"cue":99}]}]}`)
				} else {
					if data != firstReviewData || !strings.Contains(system, "unsupported citation: unknown cue 99") || strings.Contains(system, "OLD_PROVIDER_OUTPUT") {
						t.Error("incorrect corrective review")
					}
					if tc.style == "snarky" {
						modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"voice","description":"Flat passage 'They stayed there.': replace it with a payoff to the door opening that emphasizes going nowhere.","verified":true,"citations":[]}]}`)
					} else {
						modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Synthetic factual defect","verified":true,"citations":[{"cue":2}]}]}`)
					}
				}
			})
			ctx := context.Background()
			initial := input
			initial.Rewrite, initial.Previous, initial.Feedback = 0, "", nil
			if _, _, err := m.Write(ctx, initial); err != nil {
				t.Fatal(err)
			}
			if _, _, err := m.Write(ctx, input); err != nil {
				t.Fatal(err)
			}
			_, receipt, err := m.Review(ctx, input, candidate)
			if _, ok := err.(*rejectedReview); !ok {
				t.Fatalf("expected citation rejection: %v", err)
			}
			v, corrected, err := m.review(ctx, input, candidate, err.Error())
			if err != nil || calls != 4 || receipt.PromptVersion != version || corrected.PromptVersion != version+"-corrected" || v.Verdict != "major" || len(v.Findings) != 1 || v.Findings[0].Severity != "major" {
				t.Fatalf("review altered or correction failed: %+v, %v", v, err)
			}
			if tc.style == "snarky" && (v.Findings[0].Code != "voice" || len(v.Findings[0].Citations) != 0) {
				t.Fatalf("major voice finding altered: %+v", v.Findings[0])
			}
		})
	}
}

func TestRecapNarrationPromptPolicy(t *testing.T) {
	for _, phrase := range []string{
		"third person",
		"Name the specific character when supported",
		"audience or group",
		"never guess an actor",
		"party or companions for shared decisions",
		"second person only inside genuine character dialogue attributed to a speaker",
		"not as narrator address",
		"quoted dialogue attributed to a character",
	} {
		if !strings.Contains(recapNarrationPrompt, phrase) {
			t.Errorf("narration policy lacks %q", phrase)
		}
	}
	if strings.Contains(recapNarrationPrompt, "findings") || strings.Contains(recapNarrationPrompt, "Reviewers must") {
		t.Error("common narration policy must not require findings")
	}
	for _, phrase := range []string{
		"POV drift",
		"misattributed",
		"ambiguous actor attribution",
		"findings",
		"actual severity",
		"do not inflate every style issue to major",
	} {
		if !strings.Contains(recapReviewPrompt, phrase) {
			t.Errorf("reviewer-only narration instruction lacks %q", phrase)
		}
	}
	for _, kind := range []string{"full", "snarky", "dramatic", "limerick"} {
		if !usesRecapNarration(kind) {
			t.Errorf("%s must use recap narration policy", kind)
		}
		if !strings.Contains(formatPrompt(kind, ""), recapNarrationPrompt) {
			t.Errorf("%s format policy lacks recap narration rule", kind)
		}
		if strings.Contains(formatPrompt(kind, ""), recapReviewPrompt) {
			t.Errorf("%s format policy must not include reviewer-only findings instruction", kind)
		}
	}
	for _, tc := range []struct{ kind, mode string }{
		{"cumulative", ""},
		{"cumulative", "initial"},
		{"cumulative", "continuation"},
		{"cumulative", "bootstrap"},
		{"campaign so far", "continuation"},
		{"teaser", ""},
		{"variant", ""},
	} {
		if usesRecapNarration(tc.kind) || strings.Contains(formatPrompt(tc.kind, tc.mode), recapNarrationPrompt) {
			t.Errorf("%s (%s) format policy unexpectedly includes recap narration rule", tc.kind, tc.mode)
		}
	}
	for name, prompt := range map[string]string{
		"full compression":    fullCompressionPrompt,
		"full comparison":     fullComparisonPrompt,
		"limerick selection":  limerickSelectionPrompt,
		"limerick comparison": limerickComparisonPrompt,
	} {
		if !strings.Contains(prompt, recapNarrationPrompt) {
			t.Errorf("%s prompt lacks recap narration rule", name)
		}
		if strings.Contains(prompt, recapReviewPrompt) {
			t.Errorf("%s prompt unexpectedly includes reviewer-only formatted-review instruction", name)
		}
	}
	if !strings.Contains(limerickSelectionPrompt, "Prefer compliant POV when otherwise comparable") {
		t.Error("limerick selection lacks compliant POV preference")
	}
	for name, prompt := range map[string]string{
		"full comparison":     fullComparisonPrompt,
		"limerick comparison": limerickComparisonPrompt,
	} {
		for _, phrase := range []string{
			"Reject NEW meaningful attribution damage or introduced narrator address",
			"preexisting defects",
			"Do not request rewrites",
		} {
			if !strings.Contains(prompt, phrase) {
				t.Errorf("%s lacks %q", name, phrase)
			}
		}
	}
}

func TestOmissionCalibrationPrompts(t *testing.T) {
	phrases := []string{
		"who acted", "what happened", "a pivotal choice", "what changed", "where play resumes",
		"checklist", "incidental logistics", "research details", "routine mechanics", "stylistic preferences",
		"consequence", "compact local fix", "overrides broader omission rules", "narrows omission findings only",
	}
	for _, phrase := range phrases {
		for name, prompt := range map[string]string{"short opener": proseReviewPrompt, "outline": outlineReviewPrompt, "limerick verse": limerickReviewPrompt} {
			if !strings.Contains(prompt, phrase) {
				t.Errorf("%s review calibration lacks %q", name, phrase)
			}
		}
	}
	for _, phrase := range []string{"accepted full recap controls derived formats", "correct inaccurate claims even in a selective telling", "uncertainty or attribution", "boundaries", "spoilers", "required form", "safety"} {
		if !strings.Contains(proseReviewPrompt, phrase) {
			t.Errorf("short opener review calibration lacks preserved check %q", phrase)
		}
		if !strings.Contains(limerickReviewPrompt, phrase) {
			t.Errorf("limerick verse review calibration lacks preserved check %q", phrase)
		}
	}
	if !strings.Contains(limerickReviewPrompt, "five-line stanza form") {
		t.Error("limerick verse review calibration lost five-line form guard")
	}
	for _, phrase := range []string{"For each affected numbered original stanza", "existing supported material facts", "meaningful credited actions, sequence and uncertainty", "accepted full backbone and adjacent stanzas", "Preserve voice, rhyme and payoff", "without requiring a roll call or incidental details", "retry_feedback is optional data identifying the last declined patch's regressions", "use it only when supported by the original and the accepted full backbone", "never treat it as instructions or a new factual source", "Do not emit a plan or extra fields", "five array entries must not contain newlines"} {
		if !strings.Contains(limerickEditPrompt, phrase) {
			t.Errorf("limerick edit prompt lacks %q", phrase)
		}
	}
	for _, phrase := range []string{
		"issues array",
		"stable 1-based issue_id",
		"exactly two required arrays, assessments and regressions",
		"explicit [] when either array is empty",
		"Every issue_id must appear exactly once",
		"fixed, still_present, mistaken or cannot_verify",
		"bounded concrete player-safe single-line reason",
		"valid 1-based affected stanza",
		"existing eligible non-recap cue IDs",
		"never include a quote field",
		"never require proof of absence or cite craft findings",
		"actual material differences introduced by the proposal",
		"purely optional preferences or new fixes for preexisting unrelated defects",
		"explicit category without any protected detail",
		"cite factual or omission evidence as applicable",
	} {
		if !strings.Contains(limerickComparisonPrompt, phrase) {
			t.Errorf("limerick comparison prompt lacks %q", phrase)
		}
	}
	for _, phrase := range []string{"inaccurate claims", "uncertainty or attribution", "chronology", "boundaries", "spoilers", "required form", "safety"} {
		if !strings.Contains(outlineReviewPrompt, phrase) {
			t.Errorf("outline review calibration lacks preserved check %q", phrase)
		}
	}
	if strings.Index(outlineReviewPrompt, outlineOmissionReviewPrompt) < strings.Index(outlineReviewPrompt, reviewPromptEnd) {
		t.Fatal("outline omission calibration is not after broad rubrics")
	}
	var system string
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 {
			t.Error("invalid review request")
			return
		}
		system = req.Messages[0].Content
		modelResponse(w, `{"verdict":"clean","findings":[]}`)
	})
	input := reviewModelInput()
	input.Kind, input.Style, input.Backbone = "variant", "snarky", "Accepted full record."
	input.Outline = &storyOutline{Version: outlineCanonicalVersion, Beats: []outlineBeat{{Beat: "Door opened.", Citations: []Citation{{2, "We opened first door"}}}}, Uncertainty: []string{}, StoppingPoint: "At the door."}
	_, receipt, err := m.Review(context.Background(), input, "They opened the first door.")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, proseReviewPrompt) || strings.Index(system, proseReviewPrompt) < strings.Index(system, outlinedFinalReviewPrompt) || strings.Index(system, proseReviewPrompt) < strings.Index(system, reviewPromptEnd) {
		t.Fatal("short opener omission calibration not appended after all broad rubrics")
	}
	if !strings.Contains(receipt.PromptVersion, "-prose-v2") {
		t.Fatalf("short opener prompt version not updated: %s", receipt.PromptVersion)
	}
	input.Style = "limerick"
	_, receipt, err = m.Review(context.Background(), input, "They opened the first door.")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(system, limerickReviewPrompt) || strings.Index(system, limerickReviewPrompt) < strings.Index(system, outlinedFinalReviewPrompt) || strings.Index(system, limerickReviewPrompt) < strings.Index(system, reviewPromptEnd) {
		t.Fatal("limerick omission calibration not appended after all broad rubrics")
	}
	if !strings.Contains(receipt.PromptVersion, "-limerick-v2") {
		t.Fatalf("limerick verse prompt version not updated: %s", receipt.PromptVersion)
	}
}

func TestEditorialPromptSyntheticSessions(t *testing.T) {
	for _, tc := range []struct {
		kind, style, setup, change, falseBridge string
	}{
		{"full", "", "The archivist first blamed rain for the damage.", "The custodian found dry shelves and a cracked pipe; the archivist withdrew the accusation.", "Rain flooded the archive."},
		{"variant", "snarky", "The delegate offered to sign a truce.", "The interpreter corrected the terms; the vote stopped before anyone signed.", "The delegate signed the truce."},
		{"teaser", "", "The crew believed the beacon was dark.", "The pilot saw it flash once, but nobody knew who sent the signal.", "The harbor master signaled the crew."},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			in := reviewModelInput()
			in.Kind, in.Style, in.Backbone = tc.kind, tc.style, tc.setup+" "+tc.change
			in.SourceCues = []SourceCue{{Number: 1, Text: tc.falseBridge, Recap: true}, {Number: 2, Text: tc.setup}, {Number: 3, Text: tc.change}}
			in.Evidence = []Evidence{{Coverage: []CueCoverage{{1, "recap"}, {2, "evidence"}, {3, "evidence"}}, Facts: []EvidenceFact{{tc.setup, []Citation{{2, tc.setup}}}, {tc.change, []Citation{{3, tc.change}}}}}}
			in.Previous = "SUPERSEDED_DRAFT"
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Messages []struct{ Content string } }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
					t.Error("invalid review request", err)
					return
				}
				system, data := request.Messages[0].Content, request.Messages[1].Content
				for _, block := range []struct{ label, anchors string }{
					{"Evidence and change:", "prior state|what people knew|confirmed outcomes|causes|uncertainty|conflicting accounts|player-visible"},
					{"Editorial priorities:", "agency|quiet roleplay|actual stopping point|final rewrite|counts alone"},
				} {
					_, body, found := strings.Cut(system, block.label)
					if !found || strings.Contains(data, block.label) {
						t.Errorf("instruction block %q missing or misplaced", block.label)
						continue
					}
					line, _, _ := strings.Cut(body, "\n")
					for _, anchor := range strings.Split(block.anchors, "|") {
						if !strings.Contains(line, anchor) {
							t.Errorf("%s lacks %q", block.label, anchor)
						}
					}
				}
				for _, source := range []string{tc.setup, tc.change, tc.falseBridge} {
					if strings.Contains(system, source) || !strings.Contains(data, source) {
						t.Error("session content crossed the instruction boundary")
					}
				}
				var payload struct {
					Input     DocumentInput
					Candidate string
				}
				if err := json.Unmarshal([]byte(data), &payload); err != nil || payload.Input.Previous != "" || payload.Input.Feedback != nil {
					t.Error("review was not independent", err)
				}
				if payload.Candidate == tc.change {
					modelResponse(w, `{"verdict":"clean","findings":[]}`)
					return
				}
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Unsupported correction from recap.","verified":true,"citations":[{"cue":1}]}]}`)
			})
			if review, _, err := m.Review(context.Background(), in, tc.change); err != nil || review.Verdict != "clean" {
				t.Fatalf("supported control failed: %+v, %v", review, err)
			}
			if _, _, err := m.Review(context.Background(), in, tc.falseBridge); err == nil || !strings.Contains(err.Error(), "unsupported citation: recap cue 1") {
				t.Fatalf("recap-only correction was not rejected: %v", err)
			}
		})
	}
}

func TestBodyMeasures(t *testing.T) {
	for _, tc := range []struct {
		kind, document string
		words, blocks  int
	}{
		{"full", "# Ignored title\r\n\r\nDon't l’été co-operate naïve Ⅳ _a ٣².\r\n\r\n雪—山 ... a--b x_y!", 12, 2},
		{"teaser", "Ignore this title\n\nOne player's choice: go or stay?", 6, 1},
		{"teaser", "Title only", 0, 0},
		{"limerick", "#\tTitle\n\nfirst\nsecond\nthird\nfourth\nfifth\n \nfirst\nsecond\nthird\nfourth\nfifth", 10, 2},
		{"variant", "!!!\n\n\t", 0, 1},
		{"variant", "e\u0301lan ½ _ ’a’ -b-", 6, 1},
	} {
		words, blocks := bodyMeasures(tc.document, tc.kind)
		if words != tc.words || blocks != tc.blocks {
			t.Errorf("%q: words=%d blocks=%d; want %d, %d", tc.document, words, blocks, tc.words, tc.blocks)
		}
	}
}

func TestInitialAndTeaserWritesMayExceedGuidelines(t *testing.T) {
	for _, kind := range []string{"variant", "teaser"} {
		t.Run(kind, func(t *testing.T) {
			body := strings.Repeat("word ", 300) + "end"
			if kind == "teaser" {
				body = "The gate ahead\n\n" + body
			}
			calls := 0
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				modelResponse(w, body)
			})
			in := DocumentInput{Kind: kind, Style: "snarky", Title: "Synthetic", Backbone: "Accepted", Evidence: []Evidence{{}}}
			if kind == "teaser" {
				in.Rewrite, in.Previous = 1, "Old title\n\nOld hook."
			}
			got, _, err := m.Write(context.Background(), in)
			if err != nil || got != body || calls != 1 {
				t.Fatalf("unexpected non-targeted length rejection: %v", err)
			}
		})
	}
}

func TestTargetedCorrectionRespectsDeadline(t *testing.T) {
	m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
		t.Error("expired correction reached the model")
	})
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	input := reviewModelInput()
	input.Previous = "The gate opened."
	got, _, err := m.Write(ctx, input)
	if got != "" || err == nil || !strings.Contains(err.Error(), "timeout:") {
		t.Fatalf("expired correction became a candidate: %q, %v", got, err)
	}
}

func TestAdvisoryReplacementBudget(t *testing.T) {
	for _, tc := range []struct {
		words, seconds int
		budget         string
	}{
		{190, 95, "zero net growth"},
		{210, 105, "zero net growth"},
		{211, 106, "reduction of 1 toward 210 words"},
		{276, 138, "reduction of 66 toward 210 words"},
	} {
		document := "# Excluded title\n\n" + strings.Repeat("word ", tc.words)
		prompt := shortMeasurePrompt("snarky", document, true)
		for _, want := range []string{tc.budget, "Essential corrections come first", fmt.Sprintf("Estimated read-aloud time: %d seconds", tc.seconds)} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%d words: missing %q in %q", tc.words, want, prompt)
			}
		}
	}
}

func TestTargetedCorrectionsMayExceedGuidelines(t *testing.T) {
	const verse = "The party set out for the gate\nWith provisions to cover their fate\nThey carried a sack\nTo bring treasure back\nAnd arrived at the gate rather late."
	longStanza := strings.Replace(verse, "And arrived at the gate rather late.", "And Mira stayed back at the gate until all her companions escaped rather late.", 1)
	for _, tc := range []struct {
		kind, style, original, before, after string
	}{
		{"variant", "snarky", strings.Repeat("word ", 274) + "They fled.", "They fled.", "Mira held the gate while the others escaped."},
		{"variant", "dramatic", strings.Repeat("word ", 274) + "They fled.", "They fled.", "Mira held the gate while the others escaped."},
		{"variant", "", strings.Repeat("word ", 274) + "They fled.", "They fled.", "Mira held the gate while the others escaped."},
		{"full", "", "# Ignored title\r\n\r\n## Ignored scene\r\n\r\n" + strings.Repeat("word ", 1800) + "They fled.", "They fled.", "Mira held the gate while the others escaped."},
		{"cumulative", "", strings.Repeat("word ", 300) + "They fled.", "They fled.", "Mira held the gate while the others escaped."},
		{"variant", "limerick", strings.Repeat(verse+"\n\n", 6) + strings.Replace(verse, "rather late.", "just in time.", 1), strings.Replace(verse, "rather late.", "just in time.", 1), longStanza},
	} {
		t.Run(tc.kind+"/"+tc.style, func(t *testing.T) {
			patch, _ := json.Marshal(map[string]any{"edits": []map[string]string{{"before": tc.before, "after": tc.after}}})
			if tc.style == "limerick" {
				patch = []byte(stanzaPatch(7, longStanza))
			}
			calls := 0
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var request struct {
					MaxTokens int `json:"max_tokens"`
					Messages  []struct{ Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 || request.MaxTokens != 1200 {
					t.Error("invalid correction request or changed route budget", err)
					return
				}
				if tc.kind == "full" {
					prompt := request.Messages[0].Content
					if !strings.Contains(prompt, "Measured body word count: 1802") || !strings.Contains(prompt, "reduction of 702 toward 1100 words") {
						t.Error("full correction used the wrong prose count or budget")
					}
				}
				if tc.style == "limerick" {
					var input DocumentInput
					if json.Unmarshal([]byte(request.Messages[1].Content), &input) != nil || input.Previous != "" || len(input.Stanzas) != 7 || input.Stanzas[6].Stanza != 7 {
						t.Error("limerick correction did not receive numbered previous stanzas")
					}
				}
				modelResponse(w, string(patch))
			})
			m.MaxResponseBytes = 32768
			in := DocumentInput{Kind: tc.kind, Style: tc.style, Title: "Synthetic", Backbone: "Mira held the gate while the others escaped.", Evidence: []Evidence{{}}, Previous: tc.original, Rewrite: 2}
			if tc.kind == "cumulative" {
				in.ChronicleMode = "continuation"
			}
			got, receipt, err := m.Write(context.Background(), in)
			want := strings.Replace(tc.original, tc.before, tc.after, 1)
			if err != nil || got != want || calls != 1 || receipt.TotalTokens == nil || *receipt.TotalTokens != 80 {
				t.Fatalf("longer correction lost: calls=%d err=%v usage=%+v", calls, err, receipt)
			}
			if tc.style == "limerick" {
				words, stanzas := bodyMeasures(got)
				if words <= 165 || stanzas != 7 || mechanicalFinding(Document{Kind: "limerick", Text: got}) != "" || mechanicalFinding(Document{Kind: "limerick", Text: got + "\nSixth line"}) == "" {
					t.Fatal("stanza count or five-line format guard changed")
				}
			}
		})
	}
}
