// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func streamWriterCall(m *Models, structured bool) (string, UsageReceipt, error) {
	return m.complete(context.Background(), "writer", WriterPromptVersion, m.Writer, "Synthetic stream prompt", DocumentInput{Kind: "full", Title: "Synthetic"}, structured)
}

func sseModelFixture(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *Models {
	t.Helper()
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		handler(w, r)
	})
	m.Writer.Model = "kimi"
	m.StreamingModels = []string{"kimi"}
	return m
}

func TestStreamingRequestOptInDefaultAndJSONCompatibility(t *testing.T) {
	var requests []struct {
		Stream        *bool `json:"stream"`
		StreamOptions *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
		MaxTokens       int    `json:"max_tokens"`
		ReasoningEffort string `json:"reasoning_effort"`
		ResponseFormat  *struct {
			Type string `json:"type"`
		} `json:"response_format"`
	}
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream        *bool `json:"stream"`
			StreamOptions *struct {
				IncludeUsage bool `json:"include_usage"`
			} `json:"stream_options"`
			MaxTokens       int    `json:"max_tokens"`
			ReasoningEffort string `json:"reasoning_effort"`
			ResponseFormat  *struct {
				Type string `json:"type"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		modelResponse(w, "Synthetic compatibility")
	})
	m.Writer.Model = "kimi"
	m.Writer.MaxTokens = 1200
	m.Writer.ReasoningEffort = "high"
	for _, test := range []struct {
		models         []string
		stream         bool
		includeUsage   bool
		responseFormat string
	}{
		{nil, false, false, "json_object"},
		{[]string{"kimi"}, true, true, "json_object"},
		{[]string{"Kimi"}, false, false, "json_object"},
	} {
		m.StreamingModels = test.models
		text, _, err := streamWriterCall(m, true)
		if err != nil || text != "Synthetic compatibility" {
			t.Fatalf("stream opt-in %v: %q %v", test.models, text, err)
		}
		req := requests[len(requests)-1]
		if req.Stream == nil || *req.Stream != test.stream || req.MaxTokens != 1200 || req.ReasoningEffort != "high" ||
			req.ResponseFormat == nil || req.ResponseFormat.Type != test.responseFormat {
			t.Fatalf("request shape for %v: %+v", test.models, req)
		}
		if test.includeUsage {
			if req.StreamOptions == nil || !req.StreamOptions.IncludeUsage {
				t.Fatalf("missing include_usage: %+v", req)
			}
		} else if req.StreamOptions != nil {
			t.Fatalf("unexpected stream_options: %+v", req)
		}
	}
}

func TestStreamingSplitChunksReasoningAndUsageTrailer(t *testing.T) {
	m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, ": heartbeat\r\n\r\n")
		_, _ = io.WriteString(w, "event: message\r\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"model\":\"provider-kimi\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"ignore this\",\"reasoning\":\"and this\",\"content\":\"{\\\"edits\\\":\"}}]}\r\n\r\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"model\":\"provider-kimi\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"[]}\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(60 * time.Millisecond)
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"model\":\"provider-kimi\",\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8,\"total_tokens\":20}}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":null}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	started := time.Now()
	text, receipt, err := streamWriterCall(m, true)
	if err != nil || text != `{"edits":[]}` {
		t.Fatalf("streamed content: %q %v", text, err)
	}
	if receipt.RequestID != "chatcmpl-1" || receipt.EffectiveModel != "provider-kimi" ||
		receipt.PromptTokens == nil || *receipt.PromptTokens != 12 ||
		receipt.OutputTokens == nil || *receipt.OutputTokens != 8 ||
		receipt.TotalTokens == nil || *receipt.TotalTokens != 20 {
		t.Fatalf("streamed receipt: %+v", receipt)
	}
	if time.Since(started) < 60*time.Millisecond || receipt.ElapsedMS < 40 {
		t.Fatalf("elapsed stopped before body completion: %d elapsed, %v wall", receipt.ElapsedMS, time.Since(started))
	}
}

func TestStreamingReturnsAtDoneWhileBodyOpen(t *testing.T) {
	release := make(chan struct{})
	m := sseModelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Synthetic done\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"trailing outside protocol\"},\"finish_reason\":\"stop\"}]}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		case <-time.After(2 * time.Second):
		}
	})
	t.Cleanup(func() { close(release) })
	m.TimeoutSeconds = 1
	started := time.Now()
	text, receipt, err := streamWriterCall(m, false)
	if err != nil || text != "Synthetic done" {
		t.Fatalf("done stream: %q %v", text, err)
	}
	if time.Since(started) > 750*time.Millisecond || receipt.ElapsedMS > 750 {
		t.Fatalf("waited after [DONE]: %d elapsed, %v wall", receipt.ElapsedMS, time.Since(started))
	}
	if receipt.TotalTokens == nil || *receipt.TotalTokens != 3 {
		t.Fatalf("missing usage before [DONE]: %+v", receipt)
	}
}

func TestStreamingSanitizesIdentifiersAndSecretContent(t *testing.T) {
	m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: {\"id\":\"synthetic-secret\",\"model\":\"synthetic-secret\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Synthetic ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	text, receipt, err := streamWriterCall(m, false)
	if err != nil || text != "Synthetic ok" || receipt.RequestID != "" || receipt.EffectiveModel != "" {
		t.Fatalf("identifiers not sanitized: %q %+v %v", text, receipt, err)
	}
	leak := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"synthetic\\u002dsecret\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	if text, _, err := streamWriterCall(leak, false); err == nil || text != "" || !strings.Contains(err.Error(), "unsafe model output") {
		t.Fatalf("escaped secret accepted: %q %v", text, err)
	}
}

func TestStreamingRejectsIncompleteErrorsAndLimits(t *testing.T) {
	contentStop := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"
	done := "data: [DONE]\n\n"
	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"missing terminator", contentStop, "missing stream terminator"},
		{"incomplete event", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}", "incomplete stream event"},
		{"missing finish", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n" + done, "incomplete finish reason: missing"},
		{"length finish", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut\"},\"finish_reason\":\"length\"}]}\n\n" + done, "incomplete finish reason: length"},
		{"missing answer", "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" + done, "missing content"},
		{"malformed JSON", "data: {\"choices\":[\n\n" + done, "invalid model response envelope"},
		{"duplicate keys", "data: {\"id\":\"a\",\"ID\":\"b\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" + done, "invalid model response envelope"},
		{"invalid UTF8", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\xff\"},\"finish_reason\":\"stop\"}]}\n\n" + done, "invalid model response envelope"},
		{"error frame", "data: {\"error\":{\"message\":\"synthetic-secret\"}}\n\n" + done, "model response contains error"},
		{"refusal", "data: {\"choices\":[{\"index\":0,\"delta\":{\"refusal\":\"no\"},\"finish_reason\":\"stop\"}]}\n\n" + done, "model refusal"},
		{"tool call", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\",\"tool_calls\":[{}]},\"finish_reason\":\"stop\"}]}\n\n" + done, "tool/function call"},
		{"function call", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\",\"function_call\":{}},\"finish_reason\":\"stop\"}]}\n\n" + done, "tool/function call"},
		{"two choices", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"},{\"index\":1,\"delta\":{\"content\":\"b\"},\"finish_reason\":\"stop\"}]}\n\n" + done, "expected 1, actual 2"},
		{"nonzero index", "data: {\"choices\":[{\"index\":1,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" + done, "invalid stream choice index"},
		{"missing index", "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" + done, "invalid stream choice index"},
		{"content after finish", contentStop + "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"late\"}}]}\n\n" + done, "content after finish"},
		{"negative usage", "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":-1,\"completion_tokens\":2,\"total_tokens\":1}}\n\n" + done, "invalid model token usage"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				_, _ = io.WriteString(w, tc.raw)
			})
			text, _, err := streamWriterCall(m, false)
			if err == nil || text != "" || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %q %v, want %q", text, err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "synthetic-secret") || calls != 1 {
				t.Fatalf("unsafe error or automatic retry: %q calls=%d", err, calls)
			}
		})
	}
}

func TestStreamingContentTypeSizeAndNoPartialWrite(t *testing.T) {
	for _, test := range []struct {
		name        string
		contentType string
		wantErr     string
	}{
		{"JSON fallback", "application/json", ""},
		{"SSE mismatch", "text/plain", "unexpected model response content type"},
		{"missing content type", "", "unexpected model response content type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				if test.contentType != "" {
					w.Header().Set("Content-Type", test.contentType)
				}
				modelResponse(w, "Synthetic fallback")
			})
			m.Writer.Model = "kimi"
			m.StreamingModels = []string{"kimi"}
			text, _, err := streamWriterCall(m, false)
			if test.wantErr == "" {
				if err != nil || text != "Synthetic fallback" {
					t.Fatalf("JSON fallback failed: %q %v", text, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("content type accepted: %q %v", text, err)
			}
		})
	}

	t.Run("oversized", func(t *testing.T) {
		m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\""+strings.Repeat("x", 1200)+"\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		m.MaxResponseBytes = 1024
		if text, _, err := streamWriterCall(m, false); err == nil || text != "" || !strings.Contains(err.Error(), "size limit exceeded") {
			t.Fatalf("oversized stream accepted: %q %v", text, err)
		}
	})

	t.Run("overhead above wire cap", func(t *testing.T) {
		m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			for i := 0; i < 24; i++ {
				_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-synthetic\",\"model\":\"provider-kimi\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\""+strings.Repeat("r", 200)+"\",\"content\":\"x\"}}]}\n\n")
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Synthetic short\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		m.MaxResponseBytes = 1024
		text, _, err := streamWriterCall(m, false)
		if err != nil || text != strings.Repeat("x", 24)+"Synthetic short" {
			t.Fatalf("overhead rejected: %q %v", text, err)
		}
	})

	t.Run("delivered content limit", func(t *testing.T) {
		m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			for i := 0; i < 24; i++ {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\""+strings.Repeat("x", 50)+"\"}}]}\n\n")
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		m.MaxResponseBytes = 1024
		if text, _, err := streamWriterCall(m, false); err == nil || text != "" || !strings.Contains(err.Error(), "size limit exceeded") {
			t.Fatalf("overgrown content accepted: %q %v", text, err)
		}
	})

	t.Run("no partial write", func(t *testing.T) {
		calls := 0
		m := sseModelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			calls++
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Partial synthetic\"}}]}\n\n")
		})
		input := DocumentInput{Kind: "full", Title: "Synthetic", Evidence: []Evidence{{}}}
		text, _, err := m.Write(context.Background(), input)
		if err == nil || text != "" || calls != 1 {
			t.Fatalf("partial stream write: %q %v calls=%d", text, err, calls)
		}
	})
}

func TestStreamingModelsConfigPreserved(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("ROLE_A_KEY", "synthetic-a-secret")
	roleContent := `streaming_models = ["role-writer"]
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[models.writing]
connection = "https://example.invalid/v1/chat/completions"
model = "role-writer"
reasoning_effort = "medium"
max_tokens = 16000

[models.analysis_review]
connection = "https://example.invalid/v1/chat/completions"
model = "role-analyst"
reasoning_effort = "high"
max_tokens = 16000
`
	a, path := modelSettingsApp(t, roleContent, []string{endpoint}, map[string]string{"ROLE_A_KEY": endpoint})
	before, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 || strings.Contains(read.Body.String(), "ROLE_A_KEY") || strings.Contains(read.Body.String(), "synthetic-a-secret") {
		t.Fatalf("unsafe model read: %d %s", read.Code, read.Body.String())
	}
	doc, err := decodeModelTextForConfig(before, a.cfg)
	if err != nil || len(doc.Models.StreamingModels) != 1 || doc.Models.StreamingModels[0] != "role-writer" {
		t.Fatalf("role resolution lost streaming_models: %v %+v", err, doc)
	}
	models := roleSettings{
		Writing:        roleSetting{Connection: endpoint, Model: "role-writer-new", ReasoningEffort: "high"},
		AnalysisReview: roleSetting{Connection: endpoint, Model: "role-analyst", ReasoningEffort: "high"},
	}
	body, _ := json.Marshal(map[string]any{"revision": rev, "models": models})
	saved := modelCall(t, a, "PUT", "/api/models", string(body))
	if saved.Code != 200 || strings.Contains(saved.Body.String(), "synthetic-a-secret") || strings.Contains(saved.Body.String(), "ROLE_A_KEY") {
		t.Fatalf("role save failed: %d %s", saved.Code, saved.Body.String())
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	after, err := decodeModelTextForConfig(written, a.cfg)
	if err != nil || len(after.Models.StreamingModels) != 1 || after.Models.StreamingModels[0] != "role-writer" ||
		after.Models.Writer.Model != "role-writer-new" {
		t.Fatalf("role save lost streaming_models: %v %+v", err, after)
	}

	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-tier-secret")
	tierContent := strings.Replace(tierFixture, "max_response_bytes = 2097152\n", "max_response_bytes = 2097152\nstreaming_models = [\"standard-old\"]\n", 1)
	ta, _ := modelSettingsApp(t, tierContent, []string{endpoint}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
	tierRaw, _, err := ta.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	tierDoc, err := decodeModelTextForConfig(tierRaw, ta.cfg)
	if err != nil || len(tierDoc.Models.StreamingModels) != 1 || tierDoc.Models.StreamingModels[0] != "standard-old" {
		t.Fatalf("tier resolution lost streaming_models: %v %+v", err, tierDoc)
	}
	tierRead := modelCall(t, ta, "GET", "/api/models", "")
	if tierRead.Code != 200 || strings.Contains(tierRead.Body.String(), "synthetic-tier-secret") || strings.Contains(tierRead.Body.String(), "CHRONICLER_TEST_KEY") {
		t.Fatalf("unsafe tier read: %d %s", tierRead.Code, tierRead.Body.String())
	}

	m := modelFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("validation reached HTTP") })
	m.StreamingModels = []string{"kimi", "kimi"}
	if m.Validate() == nil {
		t.Fatal("accepted duplicate streaming_models")
	}
	m.StreamingModels = []string{" kimi"}
	if m.Validate() == nil {
		t.Fatal("accepted untrimmed streaming_models")
	}
}
