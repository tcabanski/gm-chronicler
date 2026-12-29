// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestNewEvidenceQuoteRecovery(t *testing.T) {
	for _, tc := range []struct{ name, source, quote, want string }{
		{"exact", "Go! Go!", "Go!", "Go!"},
		{"spacing and typography", "Before: We’re  taking\n“the lantern” home…", "we're taking \"the lantern\" home.", "We’re  taking\n“the lantern” home"},
		{"cue start completion", "have a fresh map i’m unfolding it here...", "I have a fresh map I’m unfolding it here", "have a fresh map i’m unfolding it here"},
		{"later completion", "they have a fresh map i’m unfolding it here...", "I have a fresh map I’m unfolding it here", ""},
		{"short completion", "have a map", "I have a map", ""},
		{"other pronoun", "have a fresh map i’m unfolding it here", "We have a fresh map I’m unfolding it here", ""},
		{"repeated completion", "have a fresh map i’m unfolding it here; have a fresh map I’m unfolding it here", "I have a fresh map I’m unfolding it here", ""},
		{"repeated span", "We take the bridge. We  take the bridge…", "we take the bridge.", ""},
		{"overlap", "march march march march", "March march march.", ""},
		{"word start", "Someone took the silver key", "One took the silver key", ""},
		{"word end", "We take the bridgekeeper", "we take the bridge", ""},
		{"negation", "We can't open the gate", "We can open the gate", ""},
		{"name", "Mara opens the silver gate", "Maria opens the silver gate", ""},
		{"number", "We gained 12 silver coins", "We gained 13 silver coins", ""},
		{"decimal", "We gained 12.5", "we gained 12", ""},
		{"sign", "-12 silver coins remain", "12 silver coins remain.", ""},
		{"word order", "We take the silver key", "We take the key silver", ""},
		{"internal punctuation", "We take, the silver key", "we take the silver key", ""},
		{"question", "We take the silver key?", "we take the silver key.", ""},
		{"leading dot decimal", ".5 silver pieces", "5 silver pieces.", ""},
		{"currency symbol", "£5 silver pieces", "5 silver pieces.", ""},
		{"fraction end", "we spent 1/2 gold coin", "We spent 1.", ""},
		{"fraction start", "we spent 1/2 gold coin", "2 gold coin.", ""},
		{"unicode fraction end", "we spent 1⁄2 gold coin", "We spent 1.", ""},
		{"unicode fraction start", "we spent 1⁄2 gold coin", "2 gold coin.", ""},
		{"ratio end", "we rolled 1:2 odds today", "We rolled 1.", ""},
		{"ratio start", "we rolled 1:2 odds today", "2 odds today.", ""},
		{"whole fraction", "we spent 1/2 gold coin", "We spent 1/2.", "we spent 1/2"},
		{"spaced question", "we opened the first door ?", "We opened the first door.", ""},
		{"spaced exclamation", "we opened the first door\t!", "We opened the first door...", ""},
		{"mixed suffix", "we opened the first door", "We opened the first door...…", ""},
		{"reverse mixed suffix", "we opened the first door", "We opened the first door…...", ""},
		{"spaced mixed suffix", "we opened the first door", "We opened the first door… .", ""},
		{"two dots", "we opened the first door", "We opened the first door..", ""},
		{"four dots", "we opened the first door", "We opened the first door....", ""},
		{"double ellipsis", "we opened the first door", "We opened the first door……", ""},
		{"spaced dots", "we opened the first door", "We opened the first door. . .", ""},
		{"three dots", "we opened the first door", "We opened the first door...", "we opened the first door"},
		{"unicode ellipsis", "we opened the first door", "We opened the first door…", "we opened the first door"},
		{"exact mixed suffix", "we opened the first door...…", "we opened the first door...…", "we opened the first door...…"},
		{"short anchor", "Yes", "yes.", ""},
		{"numeric anchor", "1 234 567 890", "1 234 567 890.", ""},
		{"fraction", "We gained 12/15", "we gained 12", ""},
		{"leading decimal", "We gained .5 silver coins", "5 silver coins.", ""},
		{"cue isolation", "We take the silver", "We take the silver key", ""},
		{"credential reintroduced", "We say synthetic-secret aloud", "We say SYNTHETIC-SECRET aloud", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cues := []SourceCue{{Number: 1, Text: tc.source}, {Number: 2, Text: "key"}}
			e := Evidence{Coverage: []CueCoverage{{1, "evidence"}, {2, "no_event"}}, Facts: []EvidenceFact{{"A fact", []Citation{{1, tc.quote}}}}}
			if tc.want != "" {
				// Another fact and citation must survive the repair unchanged.
				e.Coverage[1].Status = "evidence"
				e.Facts = append(e.Facts, EvidenceFact{"Another fact", []Citation{{2, "key"}}})
			}
			m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) { modelResponse(w, mustEvidenceJSON(e)) })
			got, _, err := m.Extract(context.Background(), cues)
			if tc.name == "spacing and typography" && err == nil {
				// A corrective response uses the same ingestion path.
				got, _, err = m.extract(context.Background(), cues, "citation: non-verbatim quote")
			}
			if tc.want == "" {
				if tc.name == "credential reintroduced" {
					if err == nil || err.Error() != "unsafe model output" {
						t.Fatal("expected unsafe output rejection", err)
					}
				} else if _, ok := err.(*rejectedEvidence); !ok {
					t.Fatalf("expected rejection, got %v", err)
				}
				return
			}
			if err != nil || ValidateEvidence(got, cues) != nil {
				t.Fatalf("unexpected evidence: %+v, %v", got, err)
			}
			want := e
			want.Facts = append([]EvidenceFact(nil), e.Facts...)
			want.Facts[0].Citations = []Citation{{1, tc.want}}
			if mustEvidenceJSON(got) != mustEvidenceJSON(want) {
				t.Fatal("repair changed evidence beyond quote", got)
			}
			// The persisted prefix accepts repaired evidence, never the noisy original.
			data, _ := json.Marshal([]Evidence{got})
			if _, count, err := evidencePrefix(RunData{Evidence: data}, cues); err != nil || count != len(cues) {
				t.Fatal("repaired checkpoint rejected", err)
			}
			if tc.quote != tc.want {
				data, _ = json.Marshal([]Evidence{e})
				if _, _, err := evidencePrefix(RunData{Evidence: data}, cues); err == nil {
					t.Fatal("noisy frozen data accepted")
				}
			}
		})
	}
}

func TestNewReviewCueResolution(t *testing.T) {
	for _, tc := range []struct {
		name, source, ledger, want string
		recap                      bool
		extraCue                   bool
	}{
		{"source text attached", "We’re  crossing the old bridge", "crossing old bridge", "We’re  crossing the old bridge", false, false},
		{"ledger first excerpt", "", "We’re crossing the old bridge", "We’re crossing the old bridge", false, false},
		{"recap excluded", "We’re crossing the old bridge", "We’re crossing the old bridge", "", true, false},
		{"ledger outside source rejected", "We leave.", "We opened the door.", "", false, true},
		{"credential reintroduced", "We say synthetic-secret aloud", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := DocumentInput{Kind: "full", Title: "Synthetic", Evidence: []Evidence{{Facts: []EvidenceFact{{"A fact", []Citation{{1, tc.ledger}}}}}}}
			if tc.source != "" {
				input.whole = true
				input.SourceCues = []SourceCue{{Number: 1, Text: tc.source, Recap: tc.recap}}
			}
			if tc.extraCue {
				input.Evidence[0].Facts = append(input.Evidence[0].Facts, EvidenceFact{"Another fact", []Citation{{2, tc.ledger}}})
			}
			m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				cue := 1
				if tc.extraCue {
					cue = 2
				}
				modelResponse(w, fmt.Sprintf(`{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"A finding","verified":true,"citations":[{"cue":%d}]}]}`, cue))
			})
			got, _, err := m.Review(context.Background(), input, "Draft")
			if tc.want == "" {
				if err == nil {
					t.Fatal("accepted unsupported review")
				}
				if tc.name == "credential reintroduced" && err.Error() != "unsafe model output" {
					t.Fatalf("expected unsafe output rejection, got %v", err)
				}
				return
			}
			if err != nil || got.Findings[0].Citations[0] != (Citation{1, tc.want}) || got.Findings[0].Description != "A finding" {
				t.Fatalf("unexpected review: %+v, %v", got, err)
			}
			if decision, err := EvaluateReview(got); err != nil || decision != ReviewRewrite {
				t.Fatal("review severity changed", err)
			}
		})
	}
	t.Run("ledger only restricts to supplied citations", func(t *testing.T) {
		input := DocumentInput{Kind: "full", Title: "Synthetic", SourceCues: []SourceCue{{Number: 1, Text: "We leave."}}, Evidence: []Evidence{{Coverage: []CueCoverage{{1, "no_event"}}}}}
		m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"A finding","verified":true,"citations":[{"cue":1}]}]}`)
		})
		if _, _, err := m.Review(context.Background(), input, "Draft"); err == nil {
			t.Fatal("accepted cue outside supplied ledger citations")
		}
	})
	t.Run("old quote wire rejected", func(t *testing.T) {
		m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"omission","description":"A finding","verified":true,"citations":[{"cue":1,"quote":"We leave."}]}]}`)
		})
		input := DocumentInput{Kind: "full", Title: "Synthetic", SourceCues: []SourceCue{{Number: 1, Text: "We leave."}}, Evidence: []Evidence{{Facts: []EvidenceFact{{"A fact", []Citation{{1, "We leave."}}}}}}}
		_, _, err := m.Review(context.Background(), input, "Draft")
		if rejected, ok := err.(*rejectedReview); !ok || rejected.detail != "malformed/schema: invalid review JSON" {
			t.Fatalf("old quote wire not rejected locally: %v", err)
		}
	})
}
