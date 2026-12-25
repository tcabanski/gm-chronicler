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
	for _, tc := range []struct{ kind, style, rubric, marker string }{
		{"full", "", "Full:", "quiet roleplay"},
		{"variant", "", "Variant:", "stand-alone prose"},
		{"variant", "snarky", "Snarky:", "sustained affectionate"},
		{"variant", "dramatic", "Dramatic:", "earned stakes"},
		{"variant", "limerick", "Limerick:", "AABBA"},
		{"cumulative", "", "Cumulative:", "carry forward open obligations"},
		{"teaser", "", "Teaser:", "spoiler-free short hook"},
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
				version += "-limerick-v1"
			case short:
				version += "-prose-v1"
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
				if req.Messages[0].Role != "system" || req.Messages[1].Role != "user" || !strings.Contains(system, tc.marker) {
					t.Error("missing role separation or format rubric")
				}
				for _, phrase := range []string{"natural, idiomatic human language", "No em or en dashes", "relationships, clue chains and payoffs", "hero points", "An attempt or promise is not its fulfillment", "actual resumption point", "Length alone never warrants a finding, rewrite or hold", "Compress routine combat exchanges", "individual spell effects unless pivotal", "When tactics are the story, give them space", "preserve consequential choices, their sequence, named agency, stakes and outcomes", "strongest supported image", "Delete any weaker trailing sentence", "administrative healing footers", "Request specific cuts or compressions", "Never discard, weaken or postpone an essential correction"} {
					if strings.Contains(system, phrase) != (tc.style != "limerick" || phrase == "An attempt or promise is not its fulfillment") {
						t.Errorf("missing story-first guidance: %s", phrase)
					}
				}
				for _, obsolete := range []string{"Vary endings", "Compress entire combats", "never rounds of combat", "weary correspondent", "distinct comic angle"} {
					if strings.Contains(system, obsolete) {
						t.Errorf("conflicting editorial guidance: %s", obsolete)
					}
				}
				for _, check := range []struct{ rubric, phrase string }{
					{"Full:", "Judge completeness by changes to the story"},
					{"Snarky:", "a sustained affectionate roast a player can perform aloud"},
					{"Snarky:", "let the real consequences puncture it"},
					{"Snarky:", "escalate through linked decisions, and call back to earlier setups"},
					{"Snarky:", "short punchlines at sentence or paragraph ends"},
					{"Snarky:", "Never mock players or sensitive subjects, invent events or dialogue, or pad for a joke"},
					{"Snarky:", "Synthetic craft contrasts only, not campaign facts"},
					{"Snarky:", "Setup/reversal."},
					{"Snarky:", "Escalation."},
					{"Snarky:", "Callback."},
					{"Snarky:", "never borrow these lines or details in an output"},
					{"Snarky:", "Sustain fact-anchored setups and payoffs through the story"},
					{"Snarky:", "For actual voice failures in review"},
					{"Snarky:", "In targeted edits, replace those weak passages in place rather than adding a joke appendix"},
					{"Dramatic:", "concrete previously-on opener"},
					{"Limerick:", "normally 5 stanzas and 150–165 body words"},
					{"Limerick:", "natural 3/3/2/2/3 spoken stresses"},
					{"Limerick:", "genuine AABBA end rhyme by ear"},
					{"Limerick:", "funny fifth line earned by real action"},
					{"Snarky:", "Full synthetic snark example (voice and pacing only, not campaign facts):"},
					{"Snarky:", "All synthetic names, events and wording are teaching material only"},
					{"Cumulative:", "standalone historical summary"},
					{"Cumulative:", "Brondar Vellumdelve of Absalom"},
					{"Cumulative:", "continuation length targets do not apply"},
					{"Teaser:", "50–80 body words, flexible up to 100"},
					{"Teaser:", "meaningful decision to anticipate"},
					{"Teaser:", "distinct evocative plain subtitle only"},
					{"Teaser:", "Never include Session N, #N, or a campaign prefix"},
				} {
					if strings.Contains(system, check.phrase) != (check.rubric == tc.rubric) {
						t.Errorf("incorrect format-specific guidance: %s", check.phrase)
					}
				}
				for _, label := range []string{"Full:", "Variant:", "Snarky:", "Dramatic:", "Limerick:", "Cumulative:", "Teaser:"} {
					if strings.Contains(system, label) != (label == tc.rubric) {
						t.Errorf("unexpected rubric presence: %s", label)
					}
				}
				for _, phrase := range []string{"sole factual backbone", "never add details from source cues, evidence or context that are absent from it", "Players choose ONE version to read aloud, not multiple perspectives", "same story with the same emphasis as the accepted full", "preserve key decisions, named agency, stakes, consequences and actual resumption point", "Adapt compression, tone, rhythm and form, not story priorities", "Never seek different information, spotlight or ending just for variety", "the same payoff or exact quote across formats is a strength", "omitted secondary beats are not defects", "do not demand extra beats"} {
					want := short && (tc.style != "limerick" || phrase == "sole factual backbone" || strings.HasPrefix(phrase, "never add details"))
					if strings.Contains(system, phrase) != want {
						t.Errorf("incorrect short variant guidance: %s", phrase)
					}
				}
				prose := short && tc.style != "limerick"
				for _, phrase := range []string{"190–210", "one selective spoken arc", "2–4 short paragraphs"} {
					if strings.Contains(system, phrase) != prose {
						t.Errorf("incorrect prose guidance: %s", phrase)
					}
				}
				restrained := prose || tc.kind == "full"
				for _, check := range []struct {
					phrase string
					want   bool
				}{
					{"900–1100 narrative body words", tc.kind == "full" && calls == 1},
					{"Silently budget roughly 1000 words", tc.kind == "full" && calls == 1},
					{"150 for setup, 650 across key scenes, 200 for aftermath", tc.kind == "full" && calls == 1},
					{"not every ledger fact", tc.kind == "full" && calls == 1},
					{"last confirmed player-visible state against the final verified facts", tc.kind == "full"},
					{"time to rest or heal from actual recovery", tc.kind == "full"},
					{"proposed from completed exchanges", tc.kind == "full"},
					{"examination from identification", tc.kind == "full"},
					{"unresolved choice or pause", tc.kind == "full"},
					{"Flag only material end-state omissions or inaccuracies", tc.kind == "full" && calls > 2},
					{"Do not present actions already completed in the accepted full recap as ongoing or pending", tc.kind == "teaser"},
					{"Omit rather than invent; no new events or required coverage", tc.kind == "teaser"},
					{"Compress sequences, not individual sentences.", tc.kind == "full" && calls == 1},
					{"Keep the decision, reversal, and outcome.", tc.kind == "full" && calls == 1},
					{"Preserve quiet roleplay and relationship changes", tc.kind == "full" && calls == 1},
					{"45 words for the conflict, 95 for the turning point and key choice, and 60 for the outcome", prose && calls == 1},
					{"single selective narrative", prose && calls == 1},
					{"Credit who proposed the idea separately from who acted on it", restrained},
					{"Give quiet stories, aftermath, recovery and the next actual choice room", restrained},
					{"Slim incidental shopping", restrained},
					{"2–3 genuinely funny", false},
					{"Minor is ONLY for actual nonmaterial defects needing correction", restrained && calls > 2},
					{"Minor is ONLY for actionable nonmaterial defects", !restrained && tc.style != "limerick" && calls > 2},
					{"A missing fact is material only if without it listeners would misunderstand", prose && calls > 2},
					{"Still correct actively wrong claims precisely", prose && calls > 2},
					{"Do not demand equal spotlight, every attack or spell, every rescue, how each foe fell", prose && calls > 2},
					{"name concrete expendable passages to cut or shorter replacements of roughly equivalent length", prose && calls > 2},
					{"even if not separately flagged", restrained && calls == 2},
					{"new claims, dangling pronouns, and false geographical or temporal links", restrained && calls == 2},
					{"If there is no safe cut, make the essential correction anyway", restrained && calls == 2},
					{"pair it with a concrete optional cut or economical substitution", restrained && calls > 2},
				} {
					if strings.Contains(system, check.phrase) != check.want || strings.Contains(data, check.phrase) {
						t.Errorf("incorrect stage-specific prose guidance: %s", check.phrase)
					}
				}
				for _, phrase := range []string{"150–165", "5 stanzas", "exactly five nonempty lines"} {
					if strings.Contains(system, phrase) != (tc.style == "limerick") {
						t.Errorf("incorrect verse guidance: %s", phrase)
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
					if !strings.Contains(system, fmt.Sprintf("Measured body word count: %d ", words)) || !strings.Contains(system, "not story facts") || !strings.Contains(system, "balance necessary additions with cuts") || !strings.Contains(system, "Measured "+blockLabel+" count: 2 ") {
						t.Error("wrong local measurements or edit budget")
					}
				}
				for _, synthetic := range []string{"Neri", "Fen tried", "Ivo swam", "Ada bought", "emergency was arithmetic", "Quembrix", "Vossindle", "Pellivane", "This time nobody offered one to the bell."} {
					if strings.Contains(system, synthetic) != (tc.style == "snarky") || strings.Contains(data, synthetic) {
						t.Errorf("synthetic craft example crossed format or message boundary: %s", synthetic)
					}
				}
				for _, phrase := range []string{
					"Challenge each material interpretation against the wider dialogue and later consequences",
					"Distinguish intent, claim, location, actual target and outcome",
					"Preserve unknown identities as anonymous",
					"Unexpected or improvised events established in play take precedence over printed rules",
					"factual corrections require actual supporting dialogue or explicit authoritative GM direction",
					"request removal or qualification rather than a guessed replacement",
					"Non-public directives may constrain accuracy or visibility but must never be narrated or exposed",
					"neither GM direction nor dialogue overrides player-knowledge, safety or backbone boundaries",
				} {
					if !strings.Contains(system, phrase) || strings.Contains(data, phrase) {
						t.Errorf("missing or misplaced shared accuracy guidance: %s", phrase)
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
						modelResponse(w, stanzaPatch(stanza, strings.Replace(stanza, "Waited", "Stayed", 1)))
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
				for _, phrase := range []string{"material loss of an essential beat", "Do not downgrade factual or safety problems", "privacy, spoiler, boundary, safety, personal_info, secret", "exact non-recap cue quotes", "Clean requires no findings", "Minor is ONLY"} {
					want := tc.style != "limerick" || (phrase != "material loss of an essential beat" && phrase != "Minor is ONLY")
					if strings.Contains(system, phrase) != want {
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
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"OLD_PROVIDER_OUTPUT","verified":true,"citations":[{"cue":99,"quote":"invented"}]}]}`)
				} else {
					if data != firstReviewData || !strings.Contains(system, "unsupported citation: unknown cue 99") || strings.Contains(system, "OLD_PROVIDER_OUTPUT") {
						t.Error("incorrect corrective review")
					}
					if tc.style == "snarky" {
						modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"voice","description":"Flat passage 'They stayed there.': replace it with a payoff to the door opening that emphasizes going nowhere.","verified":true,"citations":[]}]}`)
					} else {
						modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Synthetic factual defect","verified":true,"citations":[{"cue":2,"quote":"We opened the first door"}]}]}`)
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

func TestSyntheticSnarkExample(t *testing.T) {
	prompt := formatPrompt("snarky", "")
	contrasts, example, ok := strings.Cut(prompt, "Full synthetic snark example (voice and pacing only, not campaign facts):\n\n")
	if !ok {
		t.Fatal("missing full synthetic snark example")
	}
	example, remainder, ok := strings.Cut(example, "\n\nEnd of synthetic example.")
	if !ok {
		t.Fatal("missing end of synthetic example")
	}
	words, paragraphs := bodyMeasures(example)
	if words < 165 || words > 195 || paragraphs != 3 {
		t.Errorf("example: got %d words in %d paragraphs; want about 180 words in three paragraphs", words, paragraphs)
	}
	for _, name := range []string{"Quembrix", "Vossindle", "Pellivane"} {
		if !strings.Contains(example, name) || strings.Contains(contrasts, name) || strings.Contains(remainder, name) {
			t.Errorf("name %q is not exclusive to the full example", name)
		}
	}
	for _, name := range []string{"Neri", "Fen", "Ivo", "Ada"} {
		if strings.Contains(example, name) {
			t.Errorf("example reused contrast name %q", name)
		}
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
		words, seconds  int
		budget, example string
	}{
		{190, 95, "zero net growth", "at most X back"},
		{210, 105, "zero net growth", "at most X back"},
		{211, 106, "reduction of 1 toward 210 words", "X - 1 words back"},
		{276, 138, "reduction of 66 toward 210 words", "X - 66 words back"},
	} {
		document := "# Excluded title\n\n" + strings.Repeat("word ", tc.words)
		prompt := shortMeasurePrompt("snarky", document, true)
		for _, want := range []string{tc.budget, tc.example, fmt.Sprintf("Estimated read-aloud time: %d seconds", tc.seconds)} {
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
				modelResponse(w, string(patch))
			})
			m.MaxResponseBytes = 32768
			in := DocumentInput{Kind: tc.kind, Style: tc.style, Title: "Synthetic", Backbone: "Mira held the gate while the others escaped.", Evidence: []Evidence{{}}, Previous: tc.original, Rewrite: 2}
			if tc.kind == "cumulative" {
				in.ChronicleMode = "continuation"
			}
			got, receipt, err := m.Write(context.Background(), in)
			if err != nil || got != strings.Replace(tc.original, tc.before, tc.after, 1) || calls != 1 || receipt.TotalTokens == nil || *receipt.TotalTokens != 80 {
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
