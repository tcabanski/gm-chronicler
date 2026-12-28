// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func tokenizerTestModels(t *testing.T, endpoint, tokenizerBase string, contextTokens, wholeInputBytes int) *Models {
	t.Helper()
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	m := &Models{
		AllowedEndpoints: []string{endpoint},
		TimeoutSeconds:   2,
		MaxResponseBytes: 4096,
		WholeInputBytes:  wholeInputBytes,
		Evidence:         ModelRoute{Endpoint: endpoint, Model: "evidence", CredentialEnv: "CHRONICLER_TEST_KEY", MaxTokens: 1200},
		Writer:           ModelRoute{Endpoint: endpoint, Model: "writer", CredentialEnv: "CHRONICLER_TEST_KEY", MaxTokens: 1200, ContextTokens: contextTokens},
		Reviewer:         ModelRoute{Endpoint: endpoint, Model: "reviewer", CredentialEnv: "CHRONICLER_TEST_KEY", MaxTokens: 1200},
	}
	m.bindTokenizers(map[string]ModelTokenizer{"writer": {Connection: endpoint, BaseURL: tokenizerBase}})
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

func completeTokenizerCall(m *Models, title string) (string, error) {
	text, _, err := m.complete(context.Background(), "writer", "v1", m.Writer, "system prompt", DocumentInput{Kind: "full", Title: title}, false)
	return text, err
}

func TestTokenizerExactTemplateCountFits257KBPayload(t *testing.T) {
	var modelCalls, templateCalls, tokenizeCalls atomic.Int32
	var model *httptest.Server
	model = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		modelResponse(w, "tokenized ok")
	}))
	defer model.Close()
	var gotMessages []outboundMessage
	var tokenizeReq tokenizerTokenizeRequest
	tokenizer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-9Router-Token-Saver") != "" {
			t.Error("tokenizer received model credentials or provider headers")
		}
		switch r.URL.Path {
		case "/apply-template":
			templateCalls.Add(1)
			var req tokenizerTemplateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if !req.AddGenerationPrompt || len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Role != "user" {
				t.Errorf("unexpected template request: %+v", req)
			}
			gotMessages = req.Messages
			_ = json.NewEncoder(w).Encode(map[string]any{"prompt": "templated-outbound"})
		case "/tokenize":
			tokenizeCalls.Add(1)
			if err := json.NewDecoder(r.Body).Decode(&tokenizeReq); err != nil {
				t.Error(err)
				return
			}
			tokens := make([]int, 50000)
			_ = json.NewEncoder(w).Encode(map[string]any{"tokens": tokens})
		default:
			t.Errorf("unexpected tokenizer path %q", r.URL.Path)
		}
	}))
	defer tokenizer.Close()
	endpoint := model.URL + "/v1/chat/completions"
	m := tokenizerTestModels(t, endpoint, tokenizer.URL, 65536, 400000)
	payload := strings.Repeat("a", 257*1024)
	text, err := completeTokenizerCall(m, payload)
	if err != nil || text != "tokenized ok" {
		t.Fatalf("tokenized completion failed: %q %v", text, err)
	}
	if modelCalls.Load() != 1 || templateCalls.Load() != 1 || tokenizeCalls.Load() != 1 {
		t.Fatalf("unexpected calls model=%d template=%d tokenize=%d", modelCalls.Load(), templateCalls.Load(), tokenizeCalls.Load())
	}
	if len(gotMessages) != 2 || gotMessages[0].Content != "v1\nsystem prompt" || !strings.Contains(gotMessages[1].Content, payload) {
		t.Fatal("tokenizer did not receive the actual outbound messages")
	}
	if tokenizeReq.Content != "templated-outbound" || !tokenizeReq.AddSpecial || !tokenizeReq.ParseSpecial {
		t.Fatalf("unexpected tokenize request: %+v", tokenizeReq)
	}
}

func TestTokenizerReservesFullMaxTokensAndRejectsOverflow(t *testing.T) {
	var modelCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		modelResponse(w, "fits")
	}))
	defer model.Close()
	var tokenCount atomic.Int32
	tokenizer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apply-template":
			_ = json.NewEncoder(w).Encode(map[string]any{"prompt": "templated"})
		case "/tokenize":
			_ = json.NewEncoder(w).Encode(map[string]any{"tokens": make([]int, int(tokenCount.Load()))})
		default:
			t.Errorf("unexpected tokenizer path %q", r.URL.Path)
		}
	}))
	defer tokenizer.Close()
	endpoint := model.URL + "/v1/chat/completions"
	m := tokenizerTestModels(t, endpoint, tokenizer.URL, 262144, 400000)
	capacity := 262144 - m.Writer.MaxTokens
	tokenCount.Store(int32(capacity))
	if text, err := completeTokenizerCall(m, "small exact fit"); err != nil || text != "fits" || modelCalls.Load() != 1 {
		t.Fatalf("exact capacity fit rejected: %q %v calls=%d", text, err, modelCalls.Load())
	}
	modelCalls.Store(0)
	tokenCount.Store(int32(capacity + 1))
	if text, err := completeTokenizerCall(m, "small overflow"); !errors.Is(err, errContextTokens) || text != "" || modelCalls.Load() != 0 {
		t.Fatalf("token overflow not rejected before dispatch: %q %v calls=%d", text, err, modelCalls.Load())
	}
}

func TestTokenizerByteOverflowPrecedesTokenizer(t *testing.T) {
	var modelCalls, tokenizerCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		modelResponse(w, "unexpected")
	}))
	defer model.Close()
	tokenizer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenizerCalls.Add(1)
		t.Error("tokenizer called after byte overflow")
	}))
	defer tokenizer.Close()
	endpoint := model.URL + "/v1/chat/completions"
	for _, tc := range []struct {
		name    string
		whole   int
		payload int
		context int
	}{
		{"explicit byte ceiling", 5000, 6000, 262144},
		{"implicit 128000 byte ceiling", 0, 130 * 1024, 262144},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modelCalls.Store(0)
			tokenizerCalls.Store(0)
			m := tokenizerTestModels(t, endpoint, tokenizer.URL, tc.context, tc.whole)
			_, err := completeTokenizerCall(m, strings.Repeat("b", tc.payload))
			if err == nil || !strings.Contains(err.Error(), "input size limit") {
				t.Fatalf("byte overflow not rejected: %v", err)
			}
			if tokenizerCalls.Load() != 0 || modelCalls.Load() != 0 {
				t.Fatalf("request escaped byte check: tokenizer=%d model=%d", tokenizerCalls.Load(), modelCalls.Load())
			}
		})
	}
}

func TestTokenizerAbsentAndLegacyRemainUpstreamFit(t *testing.T) {
	var modelCalls, tokenizerCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		modelResponse(w, "upstream fit")
	}))
	defer model.Close()
	tokenizer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenizerCalls.Add(1)
		t.Error("tokenizer called when not installed")
	}))
	defer tokenizer.Close()
	endpoint := model.URL + "/v1/chat/completions"
	legacy := tokenizerTestModels(t, endpoint, tokenizer.URL, 0, 0)
	legacy.tokenizers = nil
	if text, err := completeTokenizerCall(legacy, strings.Repeat("c", 130*1024)); err != nil || text != "upstream fit" {
		t.Fatalf("legacy unguarded request failed: %q %v", text, err)
	}
	absent := tokenizerTestModels(t, endpoint, tokenizer.URL, 262144, 400000)
	absent.tokenizers = nil
	if text, err := completeTokenizerCall(absent, "small without tokenizer"); err != nil || text != "upstream fit" {
		t.Fatalf("route without installed tokenizer failed: %q %v", text, err)
	}
	if modelCalls.Load() != 2 || tokenizerCalls.Load() != 0 {
		t.Fatalf("unexpected calls model=%d tokenizer=%d", modelCalls.Load(), tokenizerCalls.Load())
	}
}

func TestTokenizerConfigBindingAndRedirectSafeguards(t *testing.T) {
	endpoint := "https://example.invalid/v1/chat/completions"
	var cfg Config
	if err := toml.Unmarshal([]byte(`model_endpoints = ["https://example.invalid/v1/chat/completions"]
[model_tokenizers."legacy-writer"]
connection = "https://example.invalid/v1/chat/completions"
base_url = "http://127.0.0.1:8080"
`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.ModelTokenizers["legacy-writer"].BaseURL != "http://127.0.0.1:8080" || validateModelTokenizers(cfg) != nil {
		t.Fatalf("invalid tokenizer config fixture: %+v %v", cfg.ModelTokenizers, validateModelTokenizers(cfg))
	}
	for _, base := range []string{"https://llama.example/prefix", "http://127.0.0.1:8080", "http://[::1]:8080/prefix"} {
		c := cfg
		c.ModelTokenizers = map[string]ModelTokenizer{"legacy-writer": {Connection: endpoint, BaseURL: base}}
		if validateModelTokenizers(c) != nil {
			t.Fatalf("rejected valid tokenizer base %q", base)
		}
	}
	for name, spec := range map[string]ModelTokenizer{
		"unlisted connection": {Connection: "https://other.invalid/v1/chat/completions", BaseURL: "https://llama.example"},
		"non-loopback HTTP":   {Connection: endpoint, BaseURL: "http://example.invalid:8080"},
		"userinfo":            {Connection: endpoint, BaseURL: "http://user:pass@127.0.0.1:8080"},
		"query":               {Connection: endpoint, BaseURL: "http://127.0.0.1:8080?x=1"},
		"fragment":            {Connection: endpoint, BaseURL: "http://127.0.0.1:8080#x"},
		"unclean path":        {Connection: endpoint, BaseURL: "https://llama.example/../tokenize"},
	} {
		t.Run(name, func(t *testing.T) {
			c := cfg
			c.ModelTokenizers = map[string]ModelTokenizer{"legacy-writer": spec}
			if validateModelTokenizers(c) == nil {
				t.Fatal("accepted invalid tokenizer mapping")
			}
		})
	}
	boundModels := &Models{
		Evidence: ModelRoute{Endpoint: endpoint, Model: "shared"},
		Writer:   ModelRoute{Endpoint: "https://other.invalid/v1/chat/completions", Model: "shared"},
		Reviewer: ModelRoute{Endpoint: endpoint, Model: "reviewer"},
	}
	boundModels.bindTokenizers(map[string]ModelTokenizer{"shared": {Connection: endpoint, BaseURL: "https://llama.example"}})
	if _, ok := boundModels.tokenizerFor(boundModels.Evidence); !ok {
		t.Fatal("exact model and connection not bound")
	}
	if _, ok := boundModels.tokenizerFor(boundModels.Writer); ok {
		t.Fatal("tokenizer bound to different connection")
	}
	legacyDoc, err := decodeModelTextForConfig([]byte(legacyFixture), Config{
		ModelEndpoints:   []string{endpoint},
		ModelCredentials: map[string]string{"/run/secrets/model_api_key": endpoint},
		ModelTokenizers:  map[string]ModelTokenizer{"legacy-writer": {Connection: endpoint, BaseURL: "https://llama.example"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := legacyDoc.Models.tokenizerFor(legacyDoc.Models.Writer); !ok {
		t.Fatal("legacy decode lost tokenizer binding")
	}
	if _, ok := legacyDoc.Models.tokenizerFor(legacyDoc.Models.Evidence); ok {
		t.Fatal("legacy decode bound unlisted model")
	}

	var sinkCalls, modelCalls atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkCalls.Add(1)
	}))
	defer sink.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		modelResponse(w, "unexpected")
	}))
	defer model.Close()
	for name, handler := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, sink.URL+"/leak", http.StatusTemporaryRedirect)
		},
		"backend error": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("PRIVATE_BACKEND_ERROR"))
		},
		"strict decode": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"prompt":"x","unexpected":1}`))
		},
		"negative token": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/apply-template" {
				_, _ = w.Write([]byte(`{"prompt":"x"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tokens":[-1]}`))
		},
		"null token": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/apply-template" {
				_, _ = w.Write([]byte(`{"prompt":"x"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tokens":[null]}`))
		},
		"non-integer token": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/apply-template" {
				_, _ = w.Write([]byte(`{"prompt":"x"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tokens":[1.5]}`))
		},
		"duplicate key": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/apply-template" {
				_, _ = w.Write([]byte(`{"prompt":"x"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tokens":[1],"tokens":[1]}`))
		},
		"invalid UTF-8": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("{\"prompt\":\"\xff\"}"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			sinkCalls.Store(0)
			modelCalls.Store(0)
			tokenizer := httptest.NewServer(handler)
			defer tokenizer.Close()
			endpoint := model.URL + "/v1/chat/completions"
			m := tokenizerTestModels(t, endpoint, tokenizer.URL, 262144, 400000)
			text, err := completeTokenizerCall(m, "small")
			if !errors.Is(err, errModelTokenizer) || text != "" || modelCalls.Load() != 0 || sinkCalls.Load() != 0 {
				t.Fatalf("tokenizer safeguard failed: %q %v model=%d sink=%d", text, err, modelCalls.Load(), sinkCalls.Load())
			}
			if strings.Contains(err.Error(), "PRIVATE_BACKEND_ERROR") {
				t.Fatal("backend error body leaked into error")
			}
		})
	}
}

func TestTokenizerPreservesCancellation(t *testing.T) {
	var modelCalls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
	}))
	defer model.Close()
	tokenizer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer tokenizer.Close()
	endpoint := model.URL + "/v1/chat/completions"
	m := tokenizerTestModels(t, endpoint, tokenizer.URL, 262144, 400000)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := m.complete(ctx, "writer", "v1", m.Writer, "system", DocumentInput{Kind: "full", Title: "cancelled"}, false)
	if !errors.Is(err, context.Canceled) || modelCalls.Load() != 0 {
		t.Fatalf("cancellation not preserved: %v calls=%d", err, modelCalls.Load())
	}
}
