// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestApplyEdits(t *testing.T) {
	for _, tc := range []struct {
		name, original, response, want string
	}{
		{"original offsets", "  Alpha Beta\n\nKeep me.\n", `{"edits":[{"before":"Beta","after":"Gamma"},{"before":"Alpha","after":"Beta"}]}`, "  Beta Gamma\n\nKeep me.\n"},
		{"empty list", "  Keep me.\n\nExactly.\n", `{"edits":[]}`, "  Keep me.\n\nExactly.\n"},
		{"delete", "Keep.\n\nRemove me.\n", `{"edits":[{"before":"\n\nRemove me.","after":""}]}`, "Keep.\n"},
		{"adjacent", "OneTwoThree", `{"edits":[{"before":"One","after":"1"},{"before":"Two","after":"2"}]}`, "12Three"},
		{"single paragraph", "Old", `{"edits":[{"before":"Old","after":"New"}]}`, "New"},
		{"fence and CRLF", "Heading\r\n\r\nOld\r\nline.\r\n", "```JSON\r\n" + `{"edits":[{"before":"Old\nline.","after":"New\nline."}]}` + "\r\n```", "Heading\r\n\r\nNew\r\nline.\r\n"},
		{"LF", "Keep\n\nOld\nline.", `{"edits":[{"before":"Old\r\nline.","after":"New\r\nline."}]}`, "Keep\n\nNew\nline."},
		{"unicode", "🗝️ First\n\nKeep café.", `{"edits":[{"before":"First","after":"Second"}]}`, "🗝️ Second\n\nKeep café."},
		{"unicode escapes", "a", `{"edits":[{"before":"a","after":"\ud83d\ude00 \ufffd \\ud800"}]}`, `😀 � \ud800`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := applyEdits(tc.original, tc.response, 4096)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestRejectEdits(t *testing.T) {
	for _, tc := range []struct{ name, original, response string }{
		{"raw", "Original", "New document"},
		{"missing array", "Original", `{}`},
		{"null array", "Original", `{"edits":null}`},
		{"unknown root", "Original", `{"edits":[],"text":"New"}`},
		{"duplicate root", "Original", `{"edits":[],"edits":[]}`},
		{"wrong case", "Original", `{"Edits":[]}`},
		{"trailing content", "Original", `{"edits":[]} {}`},
		{"outer prose", "Original", "Here are edits:\n```json\n{\"edits\":[]}\n```"},
		{"missing before", "Original", `{"edits":[{"after":"New"}]}`},
		{"empty before", "Original", `{"edits":[{"before":"","after":"New"}]}`},
		{"missing after", "Original", `{"edits":[{"before":"Original"}]}`},
		{"null after", "Original", `{"edits":[{"before":"Original","after":null}]}`},
		{"wrong type", "Original", `{"edits":[{"before":"Original","after":1}]}`},
		{"unknown edit key", "Original", `{"edits":[{"before":"Original","after":"New","extra":1}]}`},
		{"duplicate edit key", "Original", `{"edits":[{"before":"Original","after":"New","after":"Other"}]}`},
		{"absent", "Original", `{"edits":[{"before":"Missing","after":"New"}]}`},
		{"ambiguous", "One One", `{"edits":[{"before":"One","after":"Two"}]}`},
		{"self-overlapping", "aaa", `{"edits":[{"before":"aa","after":"b"}]}`},
		{"overlap", "OneTwoThree", `{"edits":[{"before":"TwoThree","after":"A"},{"before":"OneTwo","after":"B"}]}`},
		{"duplicate span", "Original", `{"edits":[{"before":"Original","after":"New"},{"before":"Original","after":"Other"}]}`},
		{"cascade/partial failure", "Original", `{"edits":[{"before":"Original","after":"New"},{"before":"New","after":"Other"}]}`},
		{"wholesale", "  First.\n\nSecond.\n", `{"edits":[{"before":"First.\n\nSecond.","after":"New"}]}`},
		{"split wholesale", "First.\n \nSecond.", `{"edits":[{"before":"First.","after":"New"},{"before":"Second.","after":"More"}]}`},
		{"empty result", " Original \n", `{"edits":[{"before":"Original","after":""}]}`},
		{"ambiguous CRLF", "One\r\nTwo\r\nOne\r\nTwo", `{"edits":[{"before":"One\nTwo","after":"New"}]}`},
		{"split CRLF", "One\r\nTwo", `{"edits":[{"before":"One\r","after":"New"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := applyEdits(tc.original, tc.response, 4096); err == nil || got != "" {
				t.Fatalf("accepted invalid edits: %q, %v", got, err)
			}
		})
	}
	if got, err := applyEdits("12345", `{"edits":[{"before":"5","after":"678"}]}`, 6); err == nil || got != "" {
		t.Fatal("accepted oversized result", got, err)
	}
}

func TestWriterEditDiagnostics(t *testing.T) {
	for _, tc := range []struct{ response, want string }{
		{`{"edits":[{"before":"PRIVATE_EDIT`, "invalid writer edits JSON syntax or encoding"},
		{"{\"edits\":[]}\xff", "invalid writer edits JSON syntax or encoding"},
		{`{"edits":[{"before":"x","after":"\ud800"}]}`, "invalid writer edits JSON syntax or encoding"},
		{`{"edits":[]} {}`, "invalid writer edits JSON syntax or encoding"},
		{`{"edits":[],"Edits":[]}`, "invalid writer edits JSON contract"},
		{`{"edits":[null]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"before":"x","after":null}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"before":"x","after":1}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"before":"x"}]}`, "incomplete writer edit"},
		{`{"edits":[{"after":"PRIVATE_EDIT"}]}`, "incomplete writer edit"},
		{`{"edits":[{"before":"PRIVATE_EDIT","after":"y"}]}`, "writer edit anchor unmatched"},
		{`{"edits":[{"before":"x","after":"y"}]}`, "writer edit anchor ambiguous"},
	} {
		got, err := applyWriterEdits("x x", tc.response, 4096, false, false)
		if got != "" || err != rejectedEdit(tc.want) {
			t.Errorf("got %q, %v; want rejection %q", got, err, tc.want)
		}
	}
}

func TestLimerickIndexedEdits(t *testing.T) {
	const original = "One\r\nTwo\r\nThree\r\nFour\r\nFive\r\n \r\n\r\n" + "One\r\nTwo\r\nThree\r\nFour\r\nFive\r\n"
	const replacement = "K\r\nL\r\nM\r\nN\r\nO"
	got, err := applyWriterEdits(original, `{"edits":[{"stanza":2,"lines":["K","L","M","N","O"]}]}`, 4096, false, true)
	if want := "One\r\nTwo\r\nThree\r\nFour\r\nFive\r\n \r\n\r\n" + replacement + "\r\n"; err != nil || got != want {
		t.Fatalf("identical stanzas were selected by index or bytes changed: %q, %v", got, err)
	}
	got, err = applyWriterEdits(original, "```JSON\r\n"+`{"edits":[{"stanza":2,"lines":["K","L","M","N","O"]},{"stanza":1,"lines":["P","Q","R","S","T"]}]}`+"\r\n```", 4096, false, true)
	if want := "P\r\nQ\r\nR\r\nS\r\nT\r\n \r\n\r\n" + replacement + "\r\n"; err != nil || got != want {
		t.Fatalf("original stanza order or separators changed: %q, %v", got, err)
	}
	got, err = applyWriterEdits("One\nTwo\nThree\nFour\nFive\n\nSix\nTwo\nThree\nFour\nFive", `{"edits":[{"stanza":1,"lines":["A","B","C","D","E"]}]}`, 4096, false, true)
	if want := "A\nB\nC\nD\nE\n\nSix\nTwo\nThree\nFour\nFive"; err != nil || got != want {
		t.Fatalf("different original stanza bytes were not preserved: %q, %v", got, err)
	}
	for _, response := range []string{`{"edits":[]}`, "```\n{\"edits\":[]}\n```"} {
		if got, err := applyWriterEdits(original, response, 4096, false, true); err != nil || got != original {
			t.Fatalf("empty edits were not unchanged: %q, %v", got, err)
		}
	}
	for _, tc := range []struct{ response, want string }{
		{`{"edits":[{"before":"Five","after":"Six"}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E"],"extra":1}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[],"text":"x"}`, "invalid writer edits JSON contract"},
		{`{"edits":[],"edits":[]}`, "invalid writer edits JSON contract"},
		{`{"edits":null}`, "invalid writer edits JSON contract"},
		{`{"edits":[null]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"stanza":"1","lines":["A","B","C","D","E"]}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"stanza":1,"lines":null}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"stanza":1}]}`, "limerick edits require exactly five nonempty plain lines per stanza"},
		{`{"edits":[{"lines":["A","B","C","D","E"]}]}`, "missing limerick stanza number"},
		{`{"edits":[{"stanza":null,"lines":["A","B","C","D","E"]}]}`, "invalid writer edits JSON contract"},
		{`{"edits":[{"stanza":0,"lines":["A","B","C","D","E"]}]}`, "limerick stanza number out of range"},
		{`{"edits":[{"stanza":3,"lines":["A","B","C","D","E"]}]}`, "limerick stanza number out of range"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E"]},{"stanza":1,"lines":["P","Q","R","S","T"]}]}`, "duplicate limerick stanza edit"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D"]}]}`, "limerick edits require exactly five nonempty plain lines per stanza"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E","F"]}]}`, "limerick edits require exactly five nonempty plain lines per stanza"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D",""]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","   "]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E\nF"]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E\rF"]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E\tF"]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","# Heading"]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","- list"]}]}`, "invalid limerick edit line"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","\ud800"]}]}`, "invalid writer edits JSON syntax or encoding"},
		{`{"edits":[{"stanza":1,"lines":["A","B","C","D","E"]}`, "invalid writer edits JSON syntax or encoding"},
		{"{\"edits\":[]}\xff", "invalid writer edits JSON syntax or encoding"},
	} {
		got, err := applyWriterEdits(original, tc.response, 4096, false, true)
		if got != "" || err != rejectedEdit(tc.want) {
			t.Errorf("response %s: got %q, %v; want %q", tc.response, got, err, tc.want)
		}
	}
	if got, err := applyWriterEdits("Original", `{"edits":[{"stanza":1,"lines":["A","B","C","D","E"]}]}`, 4096, false, true); got != "" || err != rejectedEdit("invalid limerick original format") {
		t.Fatalf("malformed original: %q, %v", got, err)
	}
	if got, err := applyWriterEdits(original, `{"edits":[{"stanza":1,"lines":["A","B","C","D","X"]}]}`, 5, false, true); err != rejectedEdit("writer edits exceed document size limit") || got != "" {
		t.Fatalf("oversized result: %q, %v", got, err)
	}
}

func TestCompressionPassageBounds(t *testing.T) {
	const original = "# Title\n\n## Arrival\n\nThey tried twice. They departed."
	for _, bad := range []string{
		`{"edits":[{"before":"They tried twice. They departed.","after":"They left."}]}`,
		`{"edits":[{"before":"## Arrival","after":"## Ending"}]}`,
		`{"edits":[{"before":"They tried twice.","after":"## Injected"}]}`,
		`{"edits":[{"before":"They tried twice.","after":"[x](link)"}]}`,
		`{"edits":[{"before":"They tried twice.","after":"  "}]}`,
		`{"edits":[{"before":"They tried twice.","after":""},{"before":"They departed.","after":""}]}`,
	} {
		if got, err := applyEdits(original, bad, 4096, true); err == nil || got != "" {
			t.Errorf("allowed bad compression %s", bad)
		}
	}
}

func TestCompressionPassageParagraphs(t *testing.T) {
	const original = "They tried again.\r\nBefore dawn.\r\n \r\nThey left."
	for _, bad := range []string{
		`{"edits":[{"before":"again.\nBefore dawn.\n \nThey","after":"again. They"}]}`,
		`{"edits":[{"before":"\n \nThey left.","after":"Gone."}]}`,
		`{"edits":[{"before":"Before dawn.\n \n","after":"Dawn."}]}`,
		`{"edits":[{"before":"They tried again.\nBefore dawn.","after":"Retry.\n\nDawn."}]}`,
	} {
		if got, err := applyEdits(original, bad, 4096, true); err == nil || got != "" {
			t.Errorf("allowed paragraph boundary in %s", bad)
		}
	}
	const good = `{"edits":[{"before":"They tried again.\nBefore dawn.","after":"They retried before dawn."}]}`
	if got, err := applyEdits(original, good, 4096, true); err != nil || got != "They retried before dawn.\r\n \r\nThey left." {
		t.Fatalf("wrapped paragraph: %q, %v", got, err)
	}
}

func TestSectionReplacements(t *testing.T) {
	const original = "# Title\r\n\r\n## One\r\n\r\n Old original one. \r\n\r\n## Two\n\n untouched text.  \r\n\r\n## Three\r\n\r\nOld original three.\r\n"
	const valid = `{"sections":[{"id":3,"body":"New third."},{"id":1,"body":"New first."}]}`
	want := strings.NewReplacer("Old original one.", "New first.", "Old original three.", "New third.").Replace(original)
	if got, ids, err := applySectionEdits(original, valid, 4096); err != nil || got != want || !slices.Equal(ids, []int{1, 3}) {
		t.Fatalf("replacement changed unauthorized bytes: %q, %v", got, err)
	}
	for _, bad := range []string{
		`{"sections":null}`,
		`{"sections":[{"id":1,"body":"First."},{"id":1,"body":"Repeated."}]}`,
		`{"sections":[{"id":1,"body":"First."},{"id":2,"body":"Second."},{"id":3,"body":"Third."}]}`,
		strings.Replace(valid, `"id":3`, `"id":4`, 1),
		strings.Replace(valid, `"New third."`, `"  \n "`, 1),
		strings.Replace(valid, `"New third."`, `"Old original three."`, 1),
		strings.Replace(valid, `"New third."`, `"New paragraph.\n  ## Injected heading"`, 1),
		strings.Replace(valid, `"New third."`, `"Injected heading\n---"`, 1),
		strings.Replace(valid, `"New third."`, `"<h2>Injected heading</h2>"`, 1),
		strings.Replace(valid, `"New third."`, `"[ref]: https://example.invalid"`, 1),
		strings.Replace(valid, `"New third."`, `"New.\rUnterminated"`, 1),
		strings.Replace(valid, `"New third."`, `"New.","heading":"Injected"`, 1),
		`{"edits":[{"before":"Old one.","after":"New."}]}`,
	} {
		if got, _, err := applySectionEdits(original, bad, 4096); err == nil || got != "" {
			t.Errorf("allowed bad replacement %s", bad)
		}
	}
	if got, _, err := applySectionEdits(original, valid, 16); err == nil || got != "" {
		t.Fatal("bypassed byte limit")
	}
}

func TestTargetedWriterRequests(t *testing.T) {
	for _, kind := range []string{"full", "variant", "cumulative", "teaser"} {
		t.Run(kind, func(t *testing.T) {
			const original = "Heading\n\nThe party fled.\n\n  Keep this verbatim.\n"
			const corrected = "Heading\n\nThe party left.\n\n  Keep this verbatim.\n"
			calls := 0
			input := DocumentInput{Kind: kind, Title: "Synthetic", Backbone: "Accepted player text", Previous: original, Prior: "Played history", Rewrite: 1,
				Evidence: []Evidence{{Facts: []EvidenceFact{{Fact: "The party left."}}}}, SourceCues: []SourceCue{{Text: "PRIVATE source"}},
				Context:  []ContextNote{{Path: "GM", Text: "PRIVATE context"}, {Path: "Operator correction directions", Text: "Correct the action only."}},
				Feedback: &Review{Verdict: "major", Findings: []ReviewFinding{{Severity: "major", Code: "fact", Description: "Replace fled with left.", Verified: true, Citations: []Citation{}}}}}
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req struct {
					Model          string
					MaxTokens      int `json:"max_tokens"`
					Messages       []struct{ Content string }
					ResponseFormat map[string]string `json:"response_format"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 {
					t.Error("bad request")
					return
				}
				if req.MaxTokens != 1200 || req.Model != "writer" {
					t.Error("writer route changed")
				}
				system, data := req.Messages[0].Content, req.Messages[1].Content
				var d DocumentInput
				if json.Unmarshal([]byte(data), &d) != nil || len(d.SourceCues) != 0 || d.Backbone != input.Backbone || !strings.Contains(system, WriterPromptVersion) {
					t.Error("writer source boundaries or provenance changed")
				}
				if kind == "teaser" {
					if req.ResponseFormat != nil || d.Previous != "" || d.Feedback != nil || len(d.Context) != 0 || len(d.Evidence) != 0 || d.Prior != "" || !strings.Contains(system, "more conservative hook") || strings.Contains(system, editPrompt) {
						t.Error("unsafe teaser rewrite")
					}
					modelResponse(w, "Next road\n\nThe party has left.")
					return
				}
				if req.ResponseFormat["type"] != "json_object" || !strings.Contains(system, editPrompt) || !strings.Contains(system, "literal JSON object") || !strings.Contains(system, "Escape newlines and quotes") || d.Previous != original || d.Feedback == nil || d.Feedback.Findings[0].Description != input.Feedback.Findings[0].Description {
					t.Error("missing targeted rewrite contract")
				}
				if kind == "cumulative" {
					if len(d.Evidence) != 0 || len(d.Context) != 1 || d.Prior != input.Prior || strings.Contains(data, "PRIVATE") {
						t.Error("cumulative boundaries changed")
					}
				} else if len(d.Evidence) != 1 || len(d.Context) != 2 {
					t.Error("missing supported writer input")
				}
				if !strings.Contains(data, "Correct the action only.") {
					t.Error("operator correction lost")
				}
				modelResponse(w, `{"edits":[{"before":"fled","after":"left"}]}`)
			})
			got, receipt, err := m.Write(context.Background(), input)
			want := corrected
			if kind == "teaser" {
				want = "Next road\n\nThe party has left."
			}
			if err != nil || got != want || calls != 1 || receipt.TotalTokens == nil || *receipt.TotalTokens != 80 || !strings.HasPrefix(receipt.PromptVersion, WriterPromptVersion+"-") {
				t.Fatalf("writer result %q, calls %d, receipt %+v, error %v", got, calls, receipt, err)
			}
		})
	}
}

func TestTargetedWriterRejection(t *testing.T) {
	for _, response := range []string{"Raw regeneration", `{"edits":[{"before":"missing","after":"new"}]}`, `{"edits":[{"before":"PLACEHOLDER","after":"secret"}]}`} {
		t.Run(response, func(t *testing.T) {
			calls := 0
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				modelResponse(w, response)
			})
			input := DocumentInput{Kind: "full", Title: "Synthetic", Previous: "Keep synthetic-PLACEHOLDER.", Rewrite: 1, Evidence: []Evidence{{}}}
			got, receipt, err := m.Write(context.Background(), input)
			if err == nil || got != "" || calls != 1 || receipt.TotalTokens == nil || *receipt.TotalTokens != 80 || strings.Contains(err.Error(), response) || strings.Contains(err.Error(), "synthetic-secret") {
				t.Fatalf("invalid response handling: %q, calls %d, usage %+v, error %v", got, calls, receipt, err)
			}
		})
	}
}
