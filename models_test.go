// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func modelFixture(t *testing.T, handler http.HandlerFunc) *Models {
	t.Helper()
	s := httptest.NewServer(handler)
	t.Cleanup(s.Close)
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	r := ModelRoute{Endpoint: s.URL + "/v1/chat/completions", Model: "writer", CredentialEnv: "CHRONICLER_TEST_KEY", MaxTokens: 1200}
	limit := 1
	m := &Models{AllowedEndpoints: []string{r.Endpoint}, TimeoutSeconds: 2, MaxResponseBytes: 4096, MaxRewrites: &limit, Evidence: r, Writer: r, Reviewer: r}
	m.Evidence.Model, m.Reviewer.Model = "evidence", "reviewer"
	return m
}

func modelResponse(w http.ResponseWriter, content string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "test-receipt", "choices": []any{map[string]any{"message": map[string]string{"content": content}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 50, "completion_tokens": 30, "total_tokens": 80}})
}

func TestModelWorkflow(t *testing.T) {
	t.Run("default", func(t *testing.T) { testModelWorkflow(t, false) })
	t.Run("9Router bypass", func(t *testing.T) { testModelWorkflow(t, true) })
}

func testModelWorkflow(t *testing.T, bypass bool) {
	var calls []string
	cues := []SourceCue{{Number: 1, Text: "Last week we travelled", Opening: true}, {Number: 2, Text: "I open the door"}, {Number: 3, Text: "Now we leave\n" + strings.Repeat(`{"detail":"雪 <&> \"quoted\""}`, 4096)}}
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-secret" || r.Method != http.MethodPost {
			t.Error("wrong HTTP request")
		}
		var req struct {
			Model    string              `json:"model"`
			Max      int                 `json:"max_tokens"`
			Effort   string              `json:"reasoning_effort"`
			Messages []map[string]string `json:"messages"`
			Stream   *bool               `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Max != 1200 || len(req.Messages) != 2 {
			t.Error("bad payload", err)
			return
		}
		if req.Stream == nil || *req.Stream {
			t.Error("stream must be explicitly false")
			return
		}
		calls = append(calls, req.Model)
		path := "/v1/chat/completions"
		if req.Model == "teaser-writer" {
			path = "/V1/chat/completions"
		}
		if r.URL.Path != path {
			t.Error("wrong endpoint", r.URL.Path)
		}
		values := r.Header.Values("X-9Router-Token-Saver")
		if bypass && req.Model != "teaser-writer" {
			if len(values) != 1 || values[0] != "off" {
				t.Error("missing bypass header", values)
			}
		} else if len(values) != 0 {
			t.Error("unexpected bypass header", values)
		}
		switch req.Model {
		case "evidence":
			if req.Effort != "low" {
				t.Error("missing evidence effort")
			}
			want, err := json.Marshal(cues)
			if err != nil || req.Messages[1]["content"] != string(want) {
				t.Error("evidence JSON input changed", err)
			}
			modelResponse(w, `{"coverage":[{"cue":1,"status":"recap"},{"cue":2,"status":"evidence"},{"cue":3,"status":"evidence"}],"facts":[{"fact":"Door opened.","citations":[{"cue":2,"quote":"open the door"}]},{"fact":"Party left.","citations":[{"cue":3,"quote":"we leave"}]}]}`)
		case "combo/writer", "combo/escalated", "teaser-writer":
			if req.Model == "combo/escalated" && req.Effort != "medium" {
				t.Error("missing escalated effort")
			}
			modelResponse(w, "Door opened and the party left.")
		case "reviewer":
			if req.Effort != "high" {
				t.Error("missing review effort")
			}
			if strings.Contains(req.Messages[1]["content"], "OLD_DRAFT") {
				t.Error("review exposed previous draft")
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model")
		}
	})
	if bypass {
		// Exercise the public TOML key, not just the Go field.
		if err := toml.Unmarshal([]byte(fmt.Sprintf("nine_router_bypass_endpoints = [%q]", m.Writer.Endpoint)), m); err != nil {
			t.Fatal(err)
		}
	}
	m.Writer.Model = "combo/writer"
	m.Evidence.ReasoningEffort, m.Reviewer.ReasoningEffort = "low", "high"
	e, u, err := m.Extract(context.Background(), cues)
	if err != nil || len(e.Facts) != 2 || u.TotalTokens == nil || *u.TotalTokens != 80 || u.PromptVersion != EvidencePromptVersion || u.ReasoningEffort != "low" {
		t.Fatalf("evidence / usage: %+v %+v %v", e, u, err)
	}
	input := DocumentInput{Kind: "full", Title: "Session 1", Evidence: []Evidence{e}, Previous: "OLD_DRAFT", SourceCues: cues}
	text, _, err := m.Write(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	review, receipt, err := m.Review(context.Background(), input, text)
	if err != nil || receipt.ReasoningEffort != "high" {
		t.Fatal(err, receipt)
	}
	if decision, err := EvaluateReview(review); decision != ReviewAccept || err != nil {
		t.Fatalf("review %s %v", decision, err)
	}
	stronger := m.Writer
	stronger.Model, stronger.ReasoningEffort = "combo/escalated", "medium"
	m.Documents = map[string]DocumentModels{"variant": {WriterEscalation: []WriterEscalation{{1, stronger}}}}
	variant := DocumentInput{Kind: "variant", Style: "snarky", Title: input.Title, Evidence: input.Evidence, Backbone: text, Rewrite: 1}
	if _, u, err := m.Write(context.Background(), variant); err != nil || u.Model != stronger.Model || u.ReasoningEffort != "medium" {
		t.Fatalf("variant rewrite: %+v %v", u, err)
	}
	input.Kind = "teaser"
	if _, _, err := m.Write(context.Background(), input); err == nil {
		t.Fatal("derived doc allowed before backbone")
	}
	input.Backbone = text
	limit := 0
	route := m.Writer
	route.Model, route.Prompt = "teaser-writer", "Keep it brief."
	// A different exact endpoint on the same host must not inherit the bypass.
	route.Endpoint = strings.Replace(route.Endpoint, "/v1/", "/V1/", 1)
	m.AllowedEndpoints = append(m.AllowedEndpoints, route.Endpoint)
	m.Documents = map[string]DocumentModels{"teaser": {MaxRewrites: &limit, Writer: &route}}
	if m.RewriteLimit("teaser") != 0 || m.RewriteLimit("full") != 1 {
		t.Fatal("rewrite cap")
	}
	if _, u, err := m.Write(context.Background(), input); err != nil || u.Model != route.Model || u.PromptVersion == WriterPromptVersion {
		t.Fatalf("override: %+v %v", u, err)
	}
	if fmt.Sprint(calls) != "[evidence combo/writer reviewer combo/escalated teaser-writer]" {
		t.Fatalf("calls %v", calls)
	}
}

func TestNineRouterBypassConfig(t *testing.T) {
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid bypass config reached HTTP transport")
	})
	for _, endpoint := range []string{strings.Replace(m.Writer.Endpoint, "/v1/", "/V1/", 1), m.Writer.Endpoint + " ", "https://other.invalid/v1/chat/completions", ""} {
		m.NineRouterBypassEndpoints = []string{endpoint}
		if m.Validate() == nil {
			t.Errorf("accepted unlisted bypass endpoint %q", endpoint)
		}
		if _, _, err := m.Write(context.Background(), DocumentInput{Kind: "full", Title: "Session", Evidence: []Evidence{{}}}); err == nil {
			t.Errorf("requested model with unlisted bypass endpoint %q", endpoint)
		}
	}
	m.NineRouterBypassEndpoints = []string{m.Writer.Endpoint}
	b, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{ModelCredentials: map[string]string{m.Writer.CredentialEnv: m.Writer.Endpoint}}
	if validateModelText(b, c) == nil {
		t.Fatal("bypass circumvented installation endpoint allowlist")
	}
	c.ModelEndpoints = m.AllowedEndpoints
	if err := validateModelText(b, c); err != nil {
		t.Fatal(err)
	}
	c.ModelCredentials = nil
	if validateModelText(b, c) == nil {
		t.Fatal("bypass circumvented installation credential allowlist")
	}
}

func TestModelTimeoutBounds(t *testing.T) {
	endpoint := "https://example.invalid/v1/chat/completions"
	c := Config{ModelEndpoints: []string{endpoint}, ModelCredentials: map[string]string{"/run/secrets/model_api_key": endpoint}}
	for _, tc := range []struct {
		seconds int
		accept  bool
	}{{600, true}, {1800, true}, {0, false}, {1801, false}} {
		content := fmt.Sprintf(`timeout_seconds = %d
max_response_bytes = 2097152

[models.writing]
connection = %q
model = "synthetic-writer"

[models.analysis_review]
connection = %q
model = "synthetic-reviewer"
`, tc.seconds, endpoint, endpoint)
		err := validateModelText([]byte(content), c)
		if (err == nil) != tc.accept {
			t.Errorf("timeout_seconds %d: err=%v, accepted=%v", tc.seconds, err, err == nil)
		}
	}
}

func TestModelTransportBoundaries(t *testing.T) {
	redirected := false
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { redirected = true }))
	defer sink.Close()
	mode := "redirect"
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "redirect":
			http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
		case "big":
			_, _ = w.Write([]byte(strings.Repeat("x", 4097)))
		case "secret":
			modelResponse(w, "synthetic-secret")
		}
	})
	m.NineRouterBypassEndpoints = []string{m.Writer.Endpoint}
	input := DocumentInput{Kind: "full", Title: "test", Evidence: []Evidence{{}}}
	for _, test := range []string{"redirect", "big", "secret"} {
		mode = test
		if text, _, err := m.Write(context.Background(), input); err == nil || text != "" {
			t.Fatalf("accepted %s response", mode)
		}
	}
	if redirected {
		t.Fatal("redirect followed")
	}
	m.Writer.Endpoint = sink.URL + "/v1/chat/completions"
	if err := m.Validate(); err == nil {
		t.Fatal("allowed unlisted endpoint")
	}
	for _, endpoint := range []string{"http://example.com/v1/chat/completions", "https://user:secret@example.com/v1/chat/completions", "https://example.com/v1/chat/completions?x=1", "https://example.com/../v1/chat/completions", "https://example.com/v1/chat/completions#"} {
		if validEndpoint(endpoint) {
			t.Errorf("accepted endpoint %s", endpoint)
		}
	}
	m, err := LoadModels("models.example.toml")
	if err != nil || m.RewriteLimit("variant") != 2 || m.Verifier == nil || m.LegacyPlanner != nil || m.Correction != nil {
		t.Fatalf("example config: %v", err)
	}
	for _, kind := range []string{"full", "snarky", "dramatic", "limerick", "campaign so far", "teaser"} {
		for _, rewrite := range []int{0, 1, 2} {
			if m.writerRoute(kind, rewrite).ReasoningEffort != "high" {
				t.Fatalf("wrong example writer effort: %s at %d", kind, rewrite)
			}
		}
	}
	for _, route := range []ModelRoute{m.Evidence, *m.Verifier, m.Reviewer} {
		if route.ReasoningEffort != "high" {
			t.Fatal("wrong example control effort", route.Model)
		}
	}
	if m.Evidence.Model != m.Reviewer.Model || m.Verifier.Model != m.Writer.Model ||
		m.Writer.Model != "writing-model-placeholder" || m.Evidence.Model != "analysis-review-model-placeholder" {
		t.Fatal("wrong example role assignment")
	}
}

func TestOperatorCorrectionRoute(t *testing.T) {
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "correction" || req.Effort != "high" {
			t.Error("incorrect correction assignment", req, err)
		}
		modelResponse(w, `{"edits":[{"before":"Old.","after":"New."}]}`)
	})
	route := m.Writer
	route.Model, route.ReasoningEffort = "correction", "high"
	m.Correction = &route
	input := DocumentInput{Kind: "full", Title: "Synthetic", Previous: "Old.", Rewrite: 1, Evidence: []Evidence{{Facts: []EvidenceFact{{Fact: "New."}}}}, Context: []ContextNote{{Path: "Operator correction directions", Text: "Correct old wording."}}}
	text, usage, err := m.Write(context.Background(), input)
	if err != nil || text != "New." || usage.Role != "correction" || usage.Model != route.Model || usage.ReasoningEffort != "high" {
		t.Fatal(text, usage, err)
	}
	route.Model = m.Reviewer.Model
	if m.Validate() == nil {
		t.Fatal("correction route can review itself")
	}
}

func TestEvidenceAndReviewPolicy(t *testing.T) {
	cues := []SourceCue{{Number: 1, Text: "earlier session", Recap: true}, {Number: 2, Text: "we leave"}}
	for _, invalid := range []string{
		`{"coverage":[{"cue":1,"status":"recap"}],"facts":[]}`,
		`{"coverage":[{"cue":1,"status":"recap"},{"cue":2,"status":"recap"}],"facts":[]}`,
		`{"coverage":[{"cue":1,"status":"recap"},{"cue":2,"status":"evidence"}],"facts":[]}`,
		`{"coverage":[{"cue":1,"status":"recap"},{"cue":2,"status":"evidence"}],"facts":[{"fact":"invented","citations":[{"cue":2,"quote":"made up"}]}]}`,
	} {
		var e Evidence
		if strictJSON(invalid, &e) == nil && ValidateEvidence(e, cues) == nil {
			t.Errorf("accepted invalid evidence: %s", invalid)
		}
	}
	for _, sample := range []struct {
		raw    string
		accept bool
	}{
		{`{"verdict":"clean","findings":[]}`, true},
		{`{"verdict":"minor","findings":[{"severity":"minor","code":"spelling","verified":true,"description":"Typo","citations":[]}]}`, true},
		{`{"verdict":"minor","findings":[{"severity":"minor","code":"spelling","verified":false,"description":"Typo","citations":[]}]}`, false},
		{`{"verdict":"minor","findings":[{"severity":"minor","code":"invented_detail","verified":true,"description":"Not sourced","citations":[]}]}`, false},
		{`{"verdict":"major","findings":[{"severity":"major","code":"spelling","verified":true,"description":"Named wrong character","citations":[]}]}`, false},
		{`{"verdict":"clean","findings":[],"verdict":"clean"}`, false},
		{`{"verdict":"clean","findings":null}`, false},
		{`{"verdict":"clean","findings":[],"extra":1}`, false},
		{`{"verdict":"clean","findings":[]} {}`, false},
		{`{"verdict":"clean","findings":[{"severity":"minor","code":"spelling","verified":true,"description":"Typo","citations":[]}]}`, false},
	} {
		var review Review
		err := strictJSON(sample.raw, &review)
		decision, evalErr := EvaluateReview(review)
		if (err == nil && evalErr == nil && decision == ReviewAccept) != sample.accept {
			t.Errorf("unexpected policy for %s: %s %v %v", sample.raw, decision, err, evalErr)
		}
	}
}

func TestSuggestionReviewPolicy(t *testing.T) {
	suggestion := ReviewFinding{Severity: "suggestion", Code: "style", Description: "Optional wording", Verified: true, Citations: []Citation{}}
	for _, tc := range []struct {
		severity string
		code     FindingCode
		decision ReviewDecision
	}{
		{"suggestion", "style", ReviewAccept},
		{"minor", "spelling", ReviewAccept},
		{"minor", "style", ReviewAccept},
		{"minor", "writing", ReviewRewrite},
		{"major", "fact", ReviewRewrite},
		{"major", "privacy", ReviewRewrite},
	} {
		other := ReviewFinding{Severity: tc.severity, Code: tc.code, Description: "Synthetic finding", Verified: true, Citations: []Citation{}}
		for _, findings := range [][]ReviewFinding{{suggestion, other}, {other, suggestion}} {
			if decision, err := EvaluateReview(Review{Verdict: tc.severity, Findings: findings}); err != nil || decision != tc.decision {
				t.Fatal("mixed severity order or decision changed", tc, decision, err)
			}
		}
	}
	invalid := []ReviewFinding{}
	for _, code := range []FindingCode{"fact", "factual", "omission", "privacy", "spoiler", "boundary", "safety", "personal_info", "secret", "mechanical", "unresolved_source", "unknown", "spelling", "formatting", ""} {
		f := suggestion
		f.Code = code
		invalid = append(invalid, f)
	}
	f := suggestion
	f.Verified = false
	invalid = append(invalid, f)
	f = suggestion
	f.Citations = []Citation{{Cue: 1, Quote: "A cue"}}
	invalid = append(invalid, f)
	f.Citations = nil
	invalid = append(invalid, f)
	f = suggestion
	f.Description = ""
	invalid = append(invalid, f)
	for _, f := range invalid {
		if decision, err := EvaluateReview(Review{Verdict: "suggestion", Findings: []ReviewFinding{f}}); err == nil || decision != ReviewRewrite {
			t.Fatal("invalid suggestion accepted", f)
		}
	}
	for _, v := range []Review{{Verdict: "clean", Findings: []ReviewFinding{suggestion}}, {Verdict: "minor", Findings: []ReviewFinding{suggestion}}, {Verdict: "suggestion", Findings: []ReviewFinding{}}, {Verdict: "suggestion", Findings: nil}} {
		if decision, err := EvaluateReview(v); err == nil || decision != ReviewRewrite {
			t.Fatal("inconsistent suggestion verdict accepted", v)
		}
	}
}

func TestReasoningEscalationAndDefaults(t *testing.T) {
	var requests []map[string]json.RawMessage
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		requests = append(requests, payload)
		modelResponse(w, "A recap")
	})
	m.MaxRewrites = nil
	for _, kind := range []string{"full", "snarky", "limerick", "dramatic", "teaser", "campaign so far"} {
		if m.RewriteLimit(kind) != 2 || m.acceptancePolicy(kind) != "accept_with_warnings" {
			t.Fatal("wrong defaults", kind)
		}
	}
	stronger := m.Writer
	stronger.Model, stronger.ReasoningEffort = "stronger", "medium"
	strongest := stronger
	strongest.ReasoningEffort = "high"
	cap := 3
	m.Documents = map[string]DocumentModels{"full": {MaxRewrites: &cap, Prompt: "FORMAT_PREFERENCE", WriterEscalation: []WriterEscalation{{2, stronger}, {3, strongest}}}}
	m.Writer.ReasoningEffort = "low"
	b, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Models
	if err := toml.NewDecoder(strings.NewReader(string(b))).DisallowUnknownFields().Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"low", "low", "medium", "high", "high"} {
		_, receipt, err := decoded.Write(context.Background(), DocumentInput{Kind: "full", Title: "Session", Evidence: []Evidence{{}}, Rewrite: i})
		if err != nil || receipt.ReasoningEffort != want || string(requests[i]["reasoning_effort"]) != fmt.Sprintf("%q", want) || !strings.Contains(string(requests[i]["messages"]), "FORMAT_PREFERENCE") {
			t.Fatalf("rewrite %d: %+v %v", i, receipt, err)
		}
	}
	decoded.Writer.ReasoningEffort = ""
	_, receipt, err := decoded.Write(context.Background(), DocumentInput{Kind: "full", Title: "Session", Evidence: []Evidence{{}}})
	if err != nil || receipt.ReasoningEffort != "" || requests[5]["reasoning_effort"] != nil {
		t.Fatal("empty effort not omitted", err)
	}
	// Even another allowlisted endpoint is forbidden for escalation.
	decoded.AllowedEndpoints = append(decoded.AllowedEndpoints, "https://other.invalid/v1/chat/completions")
	for _, mutate := range []func(*WriterEscalation){
		func(s *WriterEscalation) { s.FromRewrite = 0 },
		func(s *WriterEscalation) { s.FromRewrite = 4 },
		func(s *WriterEscalation) { s.FromRewrite = 3 },
		func(s *WriterEscalation) { s.Route.Model = decoded.Reviewer.Model },
		func(s *WriterEscalation) { s.Route.CredentialEnv = "OTHER_TEST_KEY" },
		func(s *WriterEscalation) { s.Route.Endpoint = "https://other.invalid/v1/chat/completions" },
		func(s *WriterEscalation) { s.Route.ReasoningEffort = "extreme" },
	} {
		steps := decoded.Documents["full"].WriterEscalation
		original := steps[0]
		mutate(&steps[0])
		if decoded.Validate() == nil {
			t.Error("accepted invalid escalation", steps[0])
		}
		steps[0] = original
	}
	if len(decoded.Routes()) != 5 {
		t.Fatal("missing escalation routes from installation checks")
	}
	decoded.Documents["teaser"] = DocumentModels{AcceptancePolicy: "always_accept"}
	if decoded.Validate() == nil {
		t.Fatal("accepted unknown policy")
	}
	delete(decoded.Documents, "teaser")
	decoded.Documents["variant"] = DocumentModels{AcceptancePolicy: "accept_eligible", WriterEscalation: []WriterEscalation{{2, stronger}}}
	decoded.Documents["limerick"] = DocumentModels{AcceptancePolicy: "hold"}
	if err := decoded.Validate(); err != nil || decoded.acceptancePolicy("snarky") != "accept_eligible" || decoded.acceptancePolicy("limerick") != "hold" || decoded.writerRoute("snarky", 2).Model != stronger.Model {
		t.Fatal("invalid inheritance", err)
	}
	if len(requests) != 6 {
		t.Fatal("unexpected provider requests")
	}
}

func TestTeaserWriterIsolation(t *testing.T) {
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		data := req.Messages[1].Content
		if strings.Contains(data, "PRIVATE") || !strings.Contains(data, "Accepted player text") {
			t.Error("unsafe teaser input", data)
		}
		modelResponse(w, "The road ahead\n\nWhat will the party choose?")
	})
	input := DocumentInput{Kind: "teaser", Title: "Session", Backbone: "Accepted player text", Evidence: []Evidence{{Facts: []EvidenceFact{{Fact: "PRIVATE evidence"}}}}, SourceCues: []SourceCue{{Text: "PRIVATE cue"}}, Context: []ContextNote{{Text: "PRIVATE GM note"}}, Prior: "PRIVATE history", Previous: "PRIVATE draft", Feedback: &Review{Findings: []ReviewFinding{{Description: "PRIVATE reviewer quote"}}}, Rewrite: 1}
	if _, _, err := m.Write(context.Background(), input); err != nil {
		t.Fatal(err)
	}
}
