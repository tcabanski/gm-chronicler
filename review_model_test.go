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

func reviewModelInput() DocumentInput {
	return DocumentInput{
		Kind: "full", Title: "Synthetic session", Rewrite: 2,
		Evidence:   []Evidence{{Coverage: []CueCoverage{{1, "recap"}, {2, "evidence"}}, Facts: []EvidenceFact{{"Opened door", []Citation{{2, "We opened the first door"}}}}}},
		SourceCues: []SourceCue{{Number: 1, Text: "Previously at the bridge"}, {Number: 2, Text: "We opened the first door"}, {Number: 3, Text: "Previously in town", Recap: true}},
		Context:    []ContextNote{{Text: "Synthetic boundaries"}}, Previous: "OLD_DRAFT", Feedback: &Review{Verdict: "OLD_FEEDBACK"},
	}
}

func TestReviewSceneCompressionAuthorization(t *testing.T) {
	const draft = "## One\n\nThey tried again.\n\n## Two\n\nThey left."
	const finding = `{"severity":"minor","code":"scene_compression","description":"Keep the failed attempt but omit the already described retry in section 1.","verified":true,"citations":[],"sections":[{"section":1,"passage":"They tried again.","reason":"repetition"}]}`
	for _, tc := range []struct{ kind, finding string }{
		{"variant", finding},
		{"full", strings.Replace(finding, `"section":1`, `"section":2`, 1)},
		{"full", strings.Replace(finding, `"section":1`, `"section":3`, 1)},
		{"full", strings.Replace(finding, `"repetition"`, `"over word count"`, 1)},
		{"full", strings.Replace(finding, `"scene_compression"`, `"detail"`, 1)},
		{"full", finding + "," + finding},
	} {
		m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
			var req struct{ Messages []struct{ Content string } }
			if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || strings.Contains(req.Messages[0].Content, "scene_compression") {
				t.Error("scene compression instructions escaped the full reviewer")
			}
			modelResponse(w, `{"verdict":"minor","findings":[`+tc.finding+`]}`)
		})
		in := reviewModelInput()
		in.Kind, in.Backbone = tc.kind, draft
		_, _, err := m.Review(context.Background(), in, draft)
		if _, ok := err.(*rejectedReview); !ok || err.Error() != "malformed/schema: invalid review JSON" {
			t.Fatalf("invalid compression finding got %v", err)
		}
	}
}

func TestReviewModelDiagnostics(t *testing.T) {
	finding := func(citation string) string {
		return `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"PROVIDER_TEXT","verified":true,"citations":` + citation + `}]}`
	}
	for _, tc := range []struct{ name, content, detail string }{
		{"malformed", `PROVIDER_TEXT`, "malformed/schema: invalid review JSON"},
		{"unknown field", `{"verdict":"clean","findings":[],"PROVIDER_TEXT":true}`, "malformed/schema: invalid review JSON"},
		{"duplicate field", `{"verdict":"major","verdict":"clean","findings":[]}`, "malformed/schema: invalid review JSON"},
		{"uppercase key", `{"Verdict":"clean","findings":[]}`, "malformed/schema: invalid review JSON"},
		{"null findings", `{"verdict":"clean","findings":null}`, "malformed/schema: invalid review JSON"},
		{"omitted findings", `{"verdict":"clean"}`, "malformed/schema: review findings missing"},
		{"trailing text", "```json\n{\"verdict\":\"clean\",\"findings\":[]}\n```\nPROVIDER_TEXT", "malformed/schema: invalid review JSON"},
		{"missing verification", strings.Replace(finding(`[]`), `"verified":true,`, "", 1), "review finding missing verification"},
		{"null verification", strings.Replace(finding(`[]`), `"verified":true`, `"verified":null`, 1), "malformed/schema: invalid review JSON"},
		{"missing citations", strings.Replace(finding(`[]`), `,"citations":[]`, "", 1), "malformed/schema: incomplete review finding"},
		{"null code", strings.Replace(finding(`[]`), `"code":"fact"`, `"code":null`, 1), "malformed/schema: invalid review JSON"},
		{"nonstring code", strings.Replace(finding(`[]`), `"code":"fact"`, `"code":["fact","style"]`, 1), "malformed/schema: invalid review JSON"},
		{"protected minor", strings.ReplaceAll(strings.Replace(finding(`[]`), `"code":"fact"`, `"code":"privacy"`, 1), `"major"`, `"minor"`), invalidFindingCode},
		{"inconsistent verdict", strings.Replace(finding(`[]`), `"verdict":"major"`, `"verdict":"clean"`, 1), "inconsistent review verdict"},
		{"unknown severity", strings.Replace(finding(`[]`), `"severity":"major"`, `"severity":"PROVIDER_TEXT"`, 1), "malformed/schema: unknown finding severity"},
		{"suggestion factual code", `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"fact","description":"PROVIDER_TEXT","verified":true,"citations":[]}]}`, "malformed/schema: invalid suggestion finding"},
		{"suggestion unverified", `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"PROVIDER_TEXT","verified":false,"citations":[]}]}`, "malformed/schema: invalid suggestion finding"},
		{"suggestion with citation", `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"PROVIDER_TEXT","verified":true,"citations":[{"cue":2}]}]}`, "malformed/schema: invalid suggestion finding"},
		{"recap ledger", finding(`[{"cue":1}]`), "unsupported citation: recap cue 1 at finding index 0"},
		{"recap flag", finding(`[{"cue":3}]`), "unsupported citation: recap cue 3 at finding index 0"},
		{"unknown cue", finding(`[{"cue":92}]`), "unsupported citation: unknown cue 92 at finding index 0"},
		{"invalid cue", finding(`[{"cue":0}]`), "unsupported citation: invalid cue 0 at finding index 0"},
		{"duplicate cue", finding(`[{"cue":2},{"cue":2}]`), "unsupported citation: duplicate cue 2 at finding index 0"},
		{"old quote wire", finding(`[{"cue":2,"quote":"PROVIDER_TEXT"}]`), "malformed/schema: invalid review JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) { modelResponse(w, tc.content) })
			v, receipt, err := m.Review(context.Background(), reviewModelInput(), "Candidate")
			rejected, ok := err.(*rejectedReview)
			if !ok || rejected.detail != tc.detail || rejected.Error() != tc.detail || rejected.content != tc.content || v.Findings != nil || receipt.TotalTokens == nil || *receipt.TotalTokens != 80 {
				t.Fatalf("unexpected rejection: %v, %+v", err, receipt)
			}
		})
	}
}

func TestReviewModelCorrectedPayload(t *testing.T) {
	input := reviewModelInput()
	var systems, users []string
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model          string              `json:"model"`
			MaxTokens      int                 `json:"max_tokens"`
			Effort         string              `json:"reasoning_effort"`
			Messages       []map[string]string `json:"messages"`
			ResponseFormat map[string]string   `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Model != "override-reviewer" || req.Effort != "high" || req.MaxTokens != 1000 || req.ResponseFormat["type"] != "json_object" || r.Header.Get("X-9Router-Token-Saver") != "off" || len(req.Messages) != 2 {
			t.Error("review route settings changed")
			return
		}
		systems = append(systems, req.Messages[0]["content"])
		users = append(users, req.Messages[1]["content"])
		if len(systems) == 1 {
			modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"OLD_PROVIDER_OUTPUT","verified":true,"citations":[{"cue":99}]}]}`)
			return
		}
		modelResponse(w, "```JSON\r\n"+`{"verdict":" MAJOR ","findings":[{"severity":" Major ","code":"spelling","description":"Observed issue","verified":false,"citations":[{"cue":2}]}]}`+"\r\n```")
	})
	route := m.Reviewer
	route.Model, route.ReasoningEffort, route.MaxTokens, route.Prompt = "override-reviewer", "high", 1000, "Operator preference"
	m.Documents = map[string]DocumentModels{"full": {Reviewer: &route}}
	m.NineRouterBypassEndpoints = []string{route.Endpoint}
	_, first, err := m.Review(context.Background(), input, "Candidate")
	if _, ok := err.(*rejectedReview); !ok {
		t.Fatalf("expected initial rejection: %v", err)
	}
	v, second, err := m.review(context.Background(), input, "Candidate", err.Error())
	if err != nil || v.Verdict != "major" || len(v.Findings) != 1 || v.Findings[0].Severity != "major" || v.Findings[0].Code != "spelling" || v.Findings[0].Verified || len(v.Findings[0].Citations) != 1 || v.Findings[0].Citations[0] != (Citation{2, "We opened the first door"}) {
		t.Fatalf("normalization changed meaning: %+v, %v", v, err)
	}
	if first.PromptVersion == second.PromptVersion || !strings.Contains(second.PromptVersion, "corrected") || second.TotalTokens == nil || *second.TotalTokens != 80 || len(systems) != 2 || users[0] != users[1] {
		t.Fatal("lost correction provenance or changed review input")
	}
	if !strings.Contains(systems[1], "unsupported citation: unknown cue 99 at finding index 0") || !strings.Contains(systems[1], "Operator preference") || strings.Contains(systems[1]+users[1], "OLD_PROVIDER_OUTPUT") {
		t.Fatal("correction did not use only safe diagnostics")
	}
	input.Previous, input.Feedback = "", nil
	want, _ := json.Marshal(struct {
		Input     DocumentInput `json:"input"`
		Candidate string        `json:"candidate"`
	}{input, "Candidate"})
	if users[1] != string(want) {
		t.Fatal("independent review context changed")
	}
	if _, _, err := m.review(context.Background(), input, "Candidate", strings.Repeat("synthetic-secret OLD_PROVIDER_OUTPUT\n", 1000)); err != nil || strings.Contains(systems[2], "synthetic-secret") || strings.Contains(systems[2], "OLD_PROVIDER_OUTPUT") || len(systems[2]) > len(systems[1])+100 {
		t.Fatal("untrusted correction entered prompt", err)
	}
}

func TestReviewModelNoUnsafeRetry(t *testing.T) {
	for _, tc := range []struct {
		name, envelope, detail string
		status                 int
	}{
		{"http", `synthetic-secret`, "model returned HTTP 503", 503},
		{"malformed envelope", `{"choices":`, "malformed/schema: invalid model response envelope", 200},
		{"no choice", `{"choices":[]}`, "incomplete choice", 200},
		{"missing finish", `{"choices":[{"message":{"content":"malformed"}}]}`, "incomplete finish reason: missing", 200},
		{"unknown finish", `{"choices":[{"finish_reason":"synthetic-secret","message":{"content":"malformed"}}]}`, "incomplete finish reason: unknown", 200},
		{"length finish", `{"choices":[{"finish_reason":"length","message":{"content":"malformed"}}]}`, "incomplete finish reason: length", 200},
		{"filter finish", `{"choices":[{"finish_reason":"content_filter","message":{"content":"malformed"}}]}`, "incomplete finish reason: content_filter", 200},
		{"refusal", `{"choices":[{"finish_reason":"stop","message":{"content":"malformed","refusal":"synthetic-secret"}}]}`, "model refusal", 200},
		{"tool call", `{"choices":[{"finish_reason":"stop","message":{"content":"malformed","tool_calls":[{}]}}]}`, "incomplete choice: tool/function call", 200},
		{"duplicate finish", `{"choices":[{"finish_reason":"length","FINISH_REASON":"stop","message":{"content":"malformed"}}]}`, "malformed/schema: invalid model response envelope", 200},
		{"provider error", `{"error":{"message":"synthetic-secret"},"choices":[{"finish_reason":"stop","message":{"content":"malformed"}}]}`, "model response contains error", 200},
		{"empty", `{"choices":[{"finish_reason":"stop","message":{"content":" "}}]}`, "missing content", 200},
		{"escaped credential", fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, `synthetic-\u0073ecret`), "unsafe model output", 200},
		{"raw credential", `{"choices":[{"finish_reason":"stop","message":{"content":"synthetic-secret"}}]}`, "unsafe model output", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.envelope))
			})
			_, _, err := m.Review(context.Background(), reviewModelInput(), "Candidate")
			if _, ok := err.(*rejectedReview); ok || err == nil || !strings.Contains(err.Error(), tc.detail) || strings.Contains(err.Error(), "synthetic-secret") {
				t.Fatalf("unsafe retry or diagnostic: %v", err)
			}
		})
	}
	m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) { modelResponse(w, `synthetic-\u0073ecret`) })
	if text, _, err := m.Write(context.Background(), reviewModelInput()); text != "" || err == nil || err.Error() != "unsafe model output" {
		t.Fatal("writer escaped credential not rejected", err)
	}
}
