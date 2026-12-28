// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ModelTokenizer is installation-only config for an explicitly installed
// llama.cpp tokenizer. It is never part of models.toml or pinned revisions.
type ModelTokenizer struct {
	Connection string `toml:"connection"`
	BaseURL    string `toml:"base_url"`
}

var errModelTokenizer = errors.New("installed model tokenizer unavailable or invalid; check [model_tokenizers] configuration")

var errContextTokens = errors.New("model request exceeds route context_tokens capacity")

const maxTokenizerResponseBytes = 64 << 20

type outboundMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func validTokenizerBaseURL(raw string) bool {
	if raw == "" || raw != strings.TrimSpace(raw) || strings.ContainsAny(raw, " \t\r\n\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawPath != "" || strings.Contains(raw, "#") || strings.ContainsAny(u.Path, "%") {
		return false
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func validateModelTokenizers(c Config) error {
	if len(c.ModelTokenizers) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(c.ModelEndpoints))
	for _, endpoint := range c.ModelEndpoints {
		if validEndpoint(endpoint) {
			allowed[endpoint] = true
		}
	}
	for model, spec := range c.ModelTokenizers {
		if strings.TrimSpace(model) == "" || model != strings.TrimSpace(model) {
			return errors.New("invalid model_tokenizers model name")
		}
		if !validEndpoint(spec.Connection) || !allowed[spec.Connection] {
			return errors.New("invalid model_tokenizers connection; must exactly match an allowed model_endpoints chat completions URL")
		}
		if !validTokenizerBaseURL(spec.BaseURL) {
			return errors.New("invalid model_tokenizers base_url; use HTTPS or loopback HTTP without userinfo, query or fragment")
		}
	}
	return nil
}

func tokenizerKey(model, connection string) string {
	return model + "\x00" + connection
}

func (m *Models) bindTokenizers(specs map[string]ModelTokenizer) {
	if len(specs) == 0 {
		return
	}
	bound := make(map[string]ModelTokenizer)
	for _, route := range m.Routes() {
		spec, ok := specs[route.Model]
		if !ok || spec.Connection != route.Endpoint {
			continue
		}
		bound[tokenizerKey(route.Model, route.Endpoint)] = spec
	}
	m.tokenizers = bound
}

func (m *Models) tokenizerFor(route ModelRoute) (ModelTokenizer, bool) {
	spec, ok := m.tokenizers[tokenizerKey(route.Model, route.Endpoint)]
	return spec, ok
}

type tokenizerTemplateRequest struct {
	Messages            []outboundMessage `json:"messages"`
	AddGenerationPrompt bool              `json:"add_generation_prompt"`
}

type tokenizerTemplateResponse struct {
	Prompt string `json:"prompt"`
}

type tokenizerTokenizeRequest struct {
	Content      string `json:"content"`
	AddSpecial   bool   `json:"add_special"`
	ParseSpecial bool   `json:"parse_special"`
}

type tokenizerTokenizeResponse struct {
	Tokens []int `json:"tokens"`
}

func tokenizerURL(baseURL, path string) string {
	return strings.TrimRight(baseURL, "/") + path
}

func tokenizerPost(ctx context.Context, client *http.Client, baseURL, path string, payload, target any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return errModelTokenizer
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenizerURL(baseURL, path), bytes.NewReader(body))
	if err != nil {
		return errModelTokenizer
	}
	req.Header.Set("Content-Type", "application/json")
	// Never forward model credentials, proxy headers or provider-specific auth.
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errModelTokenizer
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenizerResponseBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxTokenizerResponseBytes {
		return errModelTokenizer
	}
	if strictJSON(string(raw), target) != nil {
		return errModelTokenizer
	}
	return nil
}

// countRouteTokens asks the explicitly installed llama.cpp tokenizer to apply
// the route's chat template to the exact outbound messages, then tokenizes the
// returned prompt. No discovery or fallback heuristic is attempted.
func (m *Models) countRouteTokens(ctx context.Context, route ModelRoute, messages []outboundMessage) (int, error) {
	spec, ok := m.tokenizerFor(route)
	if !ok || spec.Connection != route.Endpoint || !validTokenizerBaseURL(spec.BaseURL) {
		return 0, errModelTokenizer
	}
	timeout := time.Duration(m.TimeoutSeconds) * time.Second
	tokenCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	fail := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errModelTokenizer
	}
	var templated tokenizerTemplateResponse
	if err := tokenizerPost(tokenCtx, client, spec.BaseURL, "/apply-template", tokenizerTemplateRequest{Messages: messages, AddGenerationPrompt: true}, &templated); err != nil {
		return 0, fail()
	}
	if templated.Prompt == "" {
		return 0, errModelTokenizer
	}
	var tokenized tokenizerTokenizeResponse
	if err := tokenizerPost(tokenCtx, client, spec.BaseURL, "/tokenize", tokenizerTokenizeRequest{Content: templated.Prompt, AddSpecial: true, ParseSpecial: true}, &tokenized); err != nil {
		return 0, fail()
	}
	if len(tokenized.Tokens) == 0 {
		return 0, errModelTokenizer
	}
	for _, token := range tokenized.Tokens {
		if token < 0 {
			return 0, errModelTokenizer
		}
	}
	return len(tokenized.Tokens), nil
}
