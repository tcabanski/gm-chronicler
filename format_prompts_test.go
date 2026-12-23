// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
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
			const candidate = "# Another title\n\nThe door opened.\n\nThey stayed there."
			short := tc.kind == "variant"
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
				for _, phrase := range []string{"natural, idiomatic human language", "No em or en dashes", "relationships, clue chains and payoffs", "hero points", "An attempt or promise is not its fulfillment", "actual resumption point", "Length alone is not grounds for a hard hold", "Compress routine combat exchanges", "individual spell effects unless pivotal", "When tactics are the story, give them space", "preserve consequential choices, their sequence, named agency, stakes and outcomes", "strongest supported image", "Delete any weaker trailing sentence", "administrative healing footers", "Request specific cuts or compressions", "Keep normal lengths even after edits"} {
					if !strings.Contains(system, phrase) {
						t.Errorf("missing story-first guidance: %s", phrase)
					}
				}
				for _, obsolete := range []string{"Vary endings", "Compress entire combats", "never rounds of combat", "weary correspondent", "distinct comic angle"} {
					if strings.Contains(system, obsolete) {
						t.Errorf("conflicting editorial guidance: %s", obsolete)
					}
				}
				for _, check := range []struct{ rubric, phrase string }{
					{"Full:", "900–1050 body words (aim 950)"},
					{"Full:", "up to 1800 words, including consequential tactical sequences when needed, not routine roll logs"},
					{"Snarky:", "a sustained affectionate roast a player can perform aloud"},
					{"Snarky:", "let the real consequences puncture it"},
					{"Snarky:", "escalate through linked decisions, and call back to earlier setups"},
					{"Snarky:", "short punchlines at sentence or paragraph ends"},
					{"Snarky:", "Never mock players or sensitive subjects, invent events or dialogue, or pad for a joke"},
					{"Snarky:", "Synthetic craft example only, not campaign facts. Before:"},
					{"Snarky:", "After: Mira's solution"},
					{"Snarky:", "never borrow these lines or details in an output"},
					{"Snarky:", "silently test the jokes as heard aloud"},
					{"Snarky:", "2–3 genuinely funny, fact-anchored setups and payoffs across separate paragraphs"},
					{"Snarky:", "Do not credit bare understatement, neutral combat laundry lists, stock asides or funny source quotes alone"},
					{"Snarky:", "A straight summary with wry bookends fails the required voice (major, code voice)"},
					{"Snarky:", "Locate flat passages and give precise actionable guidance"},
					{"Snarky:", "In targeted edits, replace those weak passages in place rather than adding a joke appendix"},
					{"Dramatic:", "concrete previously-on opener"},
					{"Limerick:", "normally 5 stanzas and 150–165 body words"},
					{"Limerick:", "one story beat and a witty fifth line"},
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
					if strings.Contains(system, phrase) != short {
						t.Errorf("incorrect short variant guidance: %s", phrase)
					}
				}
				for _, phrase := range []string{"190–210", "up to 275", "2–4 paragraphs"} {
					if strings.Contains(system, phrase) != (short && tc.style != "limerick") {
						t.Errorf("incorrect prose guidance: %s", phrase)
					}
				}
				for _, phrase := range []string{"150–165", "5 stanzas", "7 stanzas and 220 words", "exactly five nonempty lines"} {
					if strings.Contains(system, phrase) != (tc.style == "limerick") {
						t.Errorf("incorrect verse guidance: %s", phrase)
					}
				}
				measured := calls > 2 || (calls == 2 && tc.kind != "teaser")
				if strings.Contains(system, "Measured body word count:") != measured || strings.Contains(system, "Measured stanza count:") != (measured && tc.style == "limerick") || strings.Contains(system, "Measured paragraph count:") != (measured && tc.style != "limerick") || strings.Contains(data, "Measured") {
					t.Error("incorrect measurement placement")
				}
				if measured {
					words := 6
					if calls == 2 {
						words = 5
					}
					blockLabel := "paragraph"
					if tc.style == "limerick" {
						blockLabel = "stanza"
					}
					if !strings.Contains(system, fmt.Sprintf("Measured body word count: %d ", words)) || !strings.Contains(system, "not story facts") || !strings.Contains(system, "balance necessary additions with cuts") || !strings.Contains(system, "Measured "+blockLabel+" count: 2 ") {
						t.Error("wrong local measurements or edit budget")
					}
				}
				if strings.Contains(data, "Mira") || strings.Contains(data, "Dev uninstalled it") {
					t.Error("synthetic craft example leaked into story data")
				}
				if calls <= 2 {
					var payload DocumentInput
					if json.Unmarshal([]byte(data), &payload) != nil || payload.Backbone != input.Backbone {
						t.Error("writer lost accepted backbone")
					}
					targeted := calls == 2 && tc.kind != "teaser"
					if req.Model != "writer" || (req.ResponseFormat["type"] == "json_object") != targeted || strings.Contains(system, editPrompt) != targeted || !strings.Contains(system, WriterPromptVersion) {
						t.Error("incorrect writer contract")
					}
					if targeted {
						modelResponse(w, `{"edits":[{"before":"waited","after":"stayed"}]}`)
					} else {
						modelResponse(w, candidate)
					}
					return
				}
				if req.Model != "reviewer" || req.ResponseFormat["type"] != "json_object" || !strings.Contains(system, ReviewPromptVersion) || strings.Contains(system, editPrompt) {
					t.Error("incorrect independent reviewer contract")
				}
				for _, phrase := range []string{"material loss of an essential beat", "Do not downgrade factual or safety problems", "privacy, spoiler, boundary, safety, personal_info, secret", "exact non-recap cue quotes", "Clean requires no findings", "Minor is ONLY"} {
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
			if err != nil || calls != 4 || receipt.PromptVersion != "review-v7" || corrected.PromptVersion != "review-v7-corrected" || v.Verdict != "major" || len(v.Findings) != 1 || v.Findings[0].Severity != "major" {
				t.Fatalf("review altered or correction failed: %+v, %v", v, err)
			}
			if tc.style == "snarky" && (v.Findings[0].Code != "voice" || len(v.Findings[0].Citations) != 0) {
				t.Fatalf("major voice finding altered: %+v", v.Findings[0])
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

func TestInitialAndTeaserWritesHaveNoGrowthGate(t *testing.T) {
	for _, kind := range []string{"variant", "teaser"} {
		t.Run(kind, func(t *testing.T) {
			body := strings.Repeat("word ", 300) + "end"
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
				t.Fatalf("unexpected non-targeted growth gate: %v", err)
			}
		})
	}
}

func TestShortTargetedEditGrowth(t *testing.T) {
	for _, tc := range []struct {
		kind, style                          string
		oldWords, words, oldStanzas, stanzas int
		reject                               bool
	}{
		{"variant", "snarky", 240, 241, 1, 1, false},
		{"variant", "dramatic", 240, 275, 1, 1, false},
		{"variant", "snarky", 275, 276, 1, 1, true},
		{"variant", "dramatic", 280, 279, 1, 1, false},
		{"variant", "dramatic", 280, 280, 1, 1, false},
		{"variant", "", 279, 280, 1, 1, true},
		{"variant", "limerick", 180, 181, 6, 6, false},
		{"variant", "limerick", 180, 220, 6, 7, false},
		{"variant", "limerick", 220, 221, 6, 6, true},
		{"variant", "limerick", 180, 180, 7, 8, true},
		{"variant", "limerick", 230, 229, 9, 8, false},
		{"variant", "limerick", 230, 229, 8, 9, true},
		{"variant", "limerick", 230, 231, 9, 8, true},
		{"variant", "limerick", 230, 230, 8, 8, false},
		{"full", "", 1799, 1800, 1, 1, false},
		{"full", "", 1800, 1801, 1, 1, true},
		{"full", "", 1900, 1850, 1, 1, false},
		{"cumulative", "", 275, 300, 1, 1, false},
		{"cumulative", "", 300, 301, 1, 1, true},
		{"cumulative", "", 320, 310, 1, 1, false},
	} {
		t.Run(fmt.Sprintf("%s/%s/%d-%d/%d-%d", tc.kind, tc.style, tc.oldWords, tc.words, tc.oldStanzas, tc.stanzas), func(t *testing.T) {
			// Preserve title and one body word; patch the remaining unique passage.
			passage := func(words, stanzas int) string {
				return strings.Repeat(" word", words-stanzas) + strings.Repeat("\n\nword", stanzas-1)
			}
			before, after := passage(tc.oldWords, tc.oldStanzas), passage(tc.words, tc.stanzas)
			original := "# Ignored heading\n\nAnchor" + before
			patch, _ := json.Marshal(map[string]any{"edits": []map[string]string{{"before": before, "after": after}}})
			calls := 0
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) { calls++; modelResponse(w, string(patch)) })
			m.MaxResponseBytes = 32768
			in := DocumentInput{Kind: tc.kind, Style: tc.style, Title: "Synthetic", Backbone: "Accepted", Evidence: []Evidence{{}}, Previous: original, Rewrite: 1}
			if tc.kind == "cumulative" {
				in.ChronicleMode = "continuation"
			}
			got, receipt, err := m.Write(context.Background(), in)
			if calls != 1 || receipt.TotalTokens == nil {
				t.Fatal("lost completed edit receipt")
			}
			if tc.reject {
				if _, ok := err.(rejectedEdit); !ok || got != "" {
					t.Fatalf("expected safe growth rejection: %v", err)
				}
			} else if err != nil || got != "# Ignored heading\n\nAnchor"+after {
				t.Fatalf("unexpected edit rejection: %v", err)
			}
		})
	}
}
