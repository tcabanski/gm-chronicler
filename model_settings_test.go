// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tierTestEndpoint = "https://example.invalid/v1/chat/completions"

func modelSettingsApp(t *testing.T, content string, endpoints []string, credentials map[string]string) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "models.toml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := openApp(testAuthConfig(t, dir, Config{State: filepath.Join(dir, "state"), Vault: vault, Models: path, TestMode: true,
		ModelEndpoints: endpoints, ModelCredentials: credentials}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	return a, path
}

func modelCall(t *testing.T, a *App, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := testAuthRequest(a, httptest.NewRequest(method, path, bytes.NewBufferString(body)), testCSRF)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	return w
}

func hasModelChange(changes []modelChange, scope, field, action, from, to string) bool {
	for _, c := range changes {
		if c.Scope == scope && c.Field == field && c.Action == action &&
			(from == "*" || c.From == from) && (to == "*" || c.To == to) {
			return true
		}
	}
	return false
}

const legacyConversionFixture = `allowed_endpoints = ["https://example.invalid/v1/chat/completions"]
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[evidence]
endpoint = "https://example.invalid/v1/chat/completions"
model = "legacy-premium"
credential_file = "/run/secrets/model_api_key"
max_tokens = 16000
context_tokens = 512000
reasoning_effort = "high"

[writer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "legacy-writer"
credential_file = "/run/secrets/model_api_key"
max_tokens = 16000
context_tokens = 512000
reasoning_effort = "medium"

[reviewer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "legacy-reviewer"
credential_file = "/run/secrets/model_api_key"
max_tokens = 8000
context_tokens = 512000
reasoning_effort = "low"

[documents.teaser]
max_rewrites = 1
acceptance_policy = "hold"
prompt = "Keep teaser short."
`

func TestLegacyModelConversionPreviewHoldAndPinnedIsolation(t *testing.T) {
	endpoint := tierTestEndpoint
	creds := map[string]string{"/run/secrets/model_api_key": endpoint}
	a, path := modelSettingsApp(t, legacyConversionFixture, []string{endpoint}, creds)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	oldRev := hash(before)
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 {
		t.Fatal(read.Code, read.Body.String())
	}
	if bytes.Contains(read.Body.Bytes(), []byte("credential_file")) || bytes.Contains(read.Body.Bytes(), []byte("model_api_key")) {
		t.Fatal("safe read exposed credential reference")
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Format != "legacy" || got.Conversion == nil || !got.Conversion.Required || !got.Conversion.Convertible {
		t.Fatalf("unexpected legacy read: %+v", got)
	}
	if !hasModelChange(got.Conversion.Changes, "role.reviewer", "model", "changed", "legacy-reviewer", "legacy-premium") ||
		!hasModelChange(got.Conversion.Changes, "role.reviewer", "reasoning_effort", "changed", "low", "high") ||
		!hasModelChange(got.Conversion.Changes, "documents.teaser", "max_rewrites", "retained", "1", "1") ||
		!hasModelChange(got.Conversion.Changes, "optional_stage.verifier", "stage", "retained", "disabled", "disabled") ||
		!hasModelChange(got.Conversion.Changes, "optional_stage.correction", "stage", "retained", "disabled", "disabled") {
		t.Fatalf("preview missing exact conversion changes: %+v", got.Conversion.Changes)
	}
	afterRead, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterRead) {
		t.Fatal("read rewrote legacy model file")
	}
	previewBody, _ := json.Marshal(map[string]any{"revision": oldRev, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	preview := modelCall(t, a, "POST", "/api/models/preview", string(previewBody))
	if preview.Code != 200 {
		t.Fatal(preview.Code, preview.Body.String())
	}
	var pv migrationPreview
	if err := json.Unmarshal(preview.Body.Bytes(), &pv); err != nil || !pv.Convertible || !pv.Required {
		t.Fatalf("preview failed: %v %+v", err, pv)
	}
	if !hasModelChange(pv.Changes, "role.writer", "model", "changed", "legacy-writer", "new-standard") ||
		!hasModelChange(pv.Changes, "documents.teaser.writer", "model", "changed", "legacy-writer", "new-standard") {
		t.Fatalf("preview missed collapsed document identities: %+v", pv.Changes)
	}
	afterPreview, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterPreview) {
		t.Fatal("preview rewrote legacy model file")
	}
	saveBody, _ := json.Marshal(map[string]any{"revision": "stale-revision", "confirm": true, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	stale := modelCall(t, a, "PUT", "/api/models", string(saveBody))
	if stale.Code != 409 {
		t.Fatalf("unexpected stale save status: %d %s", stale.Code, stale.Body.String())
	}
	saveBody, _ = json.Marshal(map[string]any{"revision": oldRev, "confirm": true, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	saved := modelCall(t, a, "PUT", "/api/models", string(saveBody))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	var saveResp struct {
		Revision  string `json:"revision"`
		Converted bool   `json:"converted"`
	}
	if err := json.Unmarshal(saved.Body.Bytes(), &saveResp); err != nil || !saveResp.Converted || saveResp.Revision == "" || saveResp.Revision == oldRev {
		t.Fatalf("unexpected save response: %s %v", saved.Body.String(), err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := decodeModelTextForConfig(written, a.cfg)
	if err != nil || next.Legacy {
		t.Fatalf("converted config invalid: %v", err)
	}
	if next.Tier.Verifier != nil || next.Tier.Correction != nil {
		t.Fatal("conversion enabled absent legacy optional stages")
	}
	if next.Models.Reviewer.Model != "new-premium" || next.Models.Reviewer.MaxTokens != 8000 ||
		next.Models.Writer.Model != "new-standard" || next.Models.Writer.ReasoningEffort != "high" {
		t.Fatalf("converted routes wrong: %+v %+v", next.Models.Reviewer, next.Models.Writer)
	}
	teaser := next.Models.Documents["teaser"]
	if teaser.MaxRewrites == nil || *teaser.MaxRewrites != 1 || teaser.AcceptancePolicy != "hold" || teaser.Prompt != "Keep teaser short." {
		t.Fatalf("teaser technical settings lost: %+v", teaser)
	}
	r := Run{ModelRevision: oldRev}
	pinned, err := a.pinnedModelSettings(r)
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Reviewer.Model != "legacy-reviewer" || pinned.Writer.ReasoningEffort != "medium" || pinned.Verifier != nil {
		// historical pin stays on the exact legacy revision despite conversion
		t.Fatalf("historical pinned settings changed: %+v", pinned)
	}
}

func TestLegacyConversionRefusesMultipleConnections(t *testing.T) {
	endpoint := tierTestEndpoint
	other := "https://other.invalid/v1/chat/completions"
	content := strings.ReplaceAll(legacyConversionFixture, `allowed_endpoints = ["https://example.invalid/v1/chat/completions"]`,
		`allowed_endpoints = ["https://example.invalid/v1/chat/completions", "https://other.invalid/v1/chat/completions"]`)
	content = strings.Replace(content, "[writer]\nendpoint = \"https://example.invalid/v1/chat/completions\"\nmodel = \"legacy-writer\"\ncredential_file = \"/run/secrets/model_api_key\"",
		"[writer]\nendpoint = \""+other+"\"\nmodel = \"legacy-writer\"\ncredential_env = \"OTHER_KEY\"", 1)
	a, path := modelSettingsApp(t, content, []string{endpoint, other}, map[string]string{"/run/secrets/model_api_key": endpoint, "OTHER_KEY": other})
	before, _ := os.ReadFile(path)
	body, _ := json.Marshal(map[string]any{"connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	preview := modelCall(t, a, "POST", "/api/models/preview", string(body))
	var pv migrationPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &pv) != nil || pv.Convertible || pv.Reason == "" {
		t.Fatalf("expected nonconvertible preview: %d %s", preview.Code, preview.Body.String())
	}
	_, rev, _ := a.currentModels()
	body, _ = json.Marshal(map[string]any{"revision": rev, "confirm": true, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	saved := modelCall(t, a, "PUT", "/api/models", string(body))
	if saved.Code != 409 {
		t.Fatalf("nonconvertible save status %d %s", saved.Code, saved.Body.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("nonconvertible legacy file was rewritten")
	}
}

const tierFixture = `connection = "https://example.invalid/v1/chat/completions"
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[tiers.premium]
model = "premium-old"
reasoning_effort = "high"
max_tokens = 16000
context_tokens = 512000

[tiers.standard]
model = "standard-old"
reasoning_effort = "medium"
max_tokens = 16000
context_tokens = 512000

[tiers.economy]
model = "economy-old"
reasoning_effort = "low"
max_tokens = 16000
context_tokens = 512000

[verifier]
[correction]
[reviewer]
max_tokens = 8000

[documents.teaser]
max_rewrites = 1
acceptance_policy = "hold"

[documents.teaser.writer]
model = "teaser-override"
reasoning_effort = "medium"
max_tokens = 4000
`

func TestTierSettingsReplaceRoutesPreserveBudgetsAndOverrides(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	creds := map[string]string{"CHRONICLER_TEST_KEY": endpoint}
	a, path := modelSettingsApp(t, tierFixture, []string{endpoint}, creds)
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 {
		t.Fatal(read.Code, read.Body.String())
	}
	if bytes.Contains(read.Body.Bytes(), []byte("CHRONICLER_TEST_KEY")) || bytes.Contains(read.Body.Bytes(), []byte("synthetic-secret")) {
		t.Fatal("safe read exposed credential reference or value")
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Format != "tiers" || got.Connection != endpoint || len(got.Overrides) == 0 {
		t.Fatalf("unexpected tier read: %+v", got)
	}
	foundOverride := false
	for _, o := range got.Overrides {
		if o.Scope == "documents.teaser.writer" && o.Tier == "standard" {
			foundOverride = true
		}
	}
	if !foundOverride {
		t.Fatalf("file-only override not reported: %+v", got.Overrides)
	}
	raw, _ := os.ReadFile(path)
	doc, err := decodeModelTextForConfig(raw, a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Models.Evidence.Model != "premium-old" || doc.Models.Reviewer.Model != "premium-old" || doc.Models.Reviewer.MaxTokens != 8000 {
		t.Fatalf("premium routes wrong: %+v %+v", doc.Models.Evidence, doc.Models.Reviewer)
	}
	if doc.Models.Writer.Model != "standard-old" || doc.Models.Writer.ReasoningEffort != "medium" || doc.Models.Verifier == nil || doc.Models.Verifier.Model != "standard-old" {
		t.Fatal("standard routes wrong")
	}
	if doc.Models.Correction == nil || doc.Models.Correction.Model != "economy-old" {
		t.Fatal("economy correction route wrong")
	}
	teaserWriter := doc.Models.writerRoute("teaser", 0)
	if teaserWriter.Model != "teaser-override" || teaserWriter.ReasoningEffort != "medium" || teaserWriter.MaxTokens != 4000 || doc.Models.writerRoute("limerick", 0).Model != "standard-old" {
		t.Fatalf("teaser override or standard default wrong: %+v", teaserWriter)
	}
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	saved := modelCall(t, a, "PUT", "/api/models", string(body))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	after, _ := os.ReadFile(path)
	next, err := decodeModelTextForConfig(after, a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if next.Models.Evidence.Model != "new-premium" || next.Models.Reviewer.Model != "new-premium" ||
		next.Models.Writer.Model != "new-standard" || next.Models.Verifier.Model != "new-standard" ||
		next.Models.Correction.Model != "new-economy" {
		t.Fatal("tier replacement did not update all roles distinctly")
	}
	if next.Models.Reviewer.MaxTokens != 8000 || next.Models.writerRoute("teaser", 0).MaxTokens != 4000 ||
		next.Models.writerRoute("teaser", 0).Model != "teaser-override" || next.Models.writerRoute("teaser", 0).ReasoningEffort != "medium" {
		t.Fatal("tier edit lost budgets or file override")
	}
	if next.Models.Evidence.ReasoningEffort != "high" || next.Models.Writer.ReasoningEffort != "high" ||
		next.Models.Correction.ReasoningEffort != "high" || next.Models.Verifier.Model == next.Models.Evidence.Model {
		t.Fatal("high reasoning was confused with Premium route identity")
	}
	staleBody, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "stale-premium", "reasoningEffort": "low"},
			"standard": map[string]string{"model": "stale-standard", "reasoningEffort": "low"},
			"economy":  map[string]string{"model": "stale-economy", "reasoningEffort": "low"},
		}})
	if w := modelCall(t, a, "PUT", "/api/models", string(staleBody)); w.Code != 409 {
		t.Fatalf("stale revision accepted: %d", w.Code)
	}
	unchanged, _ := os.ReadFile(path)
	if !bytes.Equal(after, unchanged) {
		t.Fatal("stale save rewrote model file")
	}
}

func TestTierConnectionAllowlistAndValidationOnlyCheck(t *testing.T) {
	hit := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(500)
	}))
	defer server.Close()
	endpoint := server.URL + "/v1/chat/completions"
	other := "https://other.invalid/v1/chat/completions"
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	content := strings.ReplaceAll(tierFixture, tierTestEndpoint, endpoint)
	a, path := modelSettingsApp(t, content, []string{endpoint, other}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
	before, _ := os.ReadFile(path)
	read := modelCall(t, a, "GET", "/api/models", "")
	var got modelsReadResponse
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &got) != nil {
		t.Fatal(read.Code, read.Body.String())
	}
	if len(got.Connections) != 1 || got.Connections[0] != endpoint {
		t.Fatalf("unapproved or credential-free connection surfaced: %v", got.Connections)
	}
	if bytes.Contains(read.Body.Bytes(), []byte("CHRONICLER_TEST_KEY")) || bytes.Contains(read.Body.Bytes(), []byte("synthetic-secret")) {
		t.Fatal("connection list exposed credential")
	}
	_, rev, _ := a.currentModels()
	testBody, _ := json.Marshal(map[string]any{"connection": endpoint, "revision": rev})
	test := modelCall(t, a, "POST", "/api/models/test-connection", string(testBody))
	if test.Code != 200 || hit {
		t.Fatalf("validation-only check failed or made inference request: %d %s hit=%v", test.Code, test.Body.String(), hit)
	}
	var result struct {
		OK        bool   `json:"ok"`
		Mode      string `json:"mode"`
		Inference bool   `json:"inference"`
	}
	if err := json.Unmarshal(test.Body.Bytes(), &result); err != nil || !result.OK || result.Mode != "validation-only" || result.Inference {
		t.Fatalf("unexpected connection check response: %s %v", test.Body.String(), err)
	}
	badTest, _ := json.Marshal(map[string]any{"connection": other, "revision": rev})
	if w := modelCall(t, a, "POST", "/api/models/test-connection", string(badTest)); w.Code != 400 {
		t.Fatalf("credential-free connection validated: %d", w.Code)
	}
	badSave, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true, "connection": other,
		"tiers": map[string]any{
			"premium":  map[string]string{"model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"model": "new-economy", "reasoningEffort": "high"},
		}})
	if w := modelCall(t, a, "PUT", "/api/models", string(badSave)); w.Code != 400 {
		t.Fatalf("unapproved connection saved: %d %s", w.Code, w.Body.String())
	}
	t.Setenv("CHRONICLER_TEST_KEY", "")
	if w := modelCall(t, a, "POST", "/api/models/test-connection", string(testBody)); w.Code != 400 {
		t.Fatalf("missing credential validated: %d", w.Code)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("rejected save rewrote model file")
	}
}

func TestWritingPreferencesIsolationInheritanceAndPinning(t *testing.T) {
	endpoint := tierTestEndpoint
	content := tierFixture + `
[documents.variant]
prompt = "Variant house style."

[documents.cumulative]
prompt = "Cumulative house style."
`
	a, path := modelSettingsApp(t, content, []string{endpoint}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
	get := modelCall(t, a, "GET", "/api/models/preferences", "")
	if get.Code != 200 {
		t.Fatal(get.Code, get.Body.String())
	}
	var prefs writingPreferencesResponse
	if err := json.Unmarshal(get.Body.Bytes(), &prefs); err != nil {
		t.Fatal(err)
	}
	if !prefs.Writable || prefs.Preferences["full"] != "" || prefs.Inherited["snarky"] != "Variant house style." ||
		prefs.Inherited["cumulative"] != "Cumulative house style." {
		t.Fatalf("unexpected initial preferences: %+v", prefs)
	}
	before, _ := os.ReadFile(path)
	staleBody, _ := json.Marshal(map[string]any{"revision": "stale", "preferences": map[string]string{"full": "Ignored."}})
	if w := modelCall(t, a, "PUT", "/api/models/preferences", string(staleBody)); w.Code != 409 {
		t.Fatalf("stale preferences accepted: %d", w.Code)
	}
	afterStale, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterStale) {
		t.Fatal("stale preferences rewrote model file")
	}
	body, _ := json.Marshal(map[string]any{"revision": prefs.Revision, "preferences": map[string]string{
		"full": "Keep full concise.", "snarky": "Snarky note.", "limerick": "Limerick note.", "cumulative": "Campaign note."}})
	saved := modelCall(t, a, "PUT", "/api/models/preferences", string(body))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	var first writingPreferencesResponse
	if err := json.Unmarshal(saved.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Preferences["full"] != "Keep full concise." || first.Preferences["snarky"] != "Snarky note." ||
		first.Preferences["limerick"] != "Limerick note." || first.Preferences["cumulative"] != "Campaign note." ||
		first.Inherited["snarky"] != "Variant house style." || first.Revision == prefs.Revision {
		t.Fatalf("preferences not stored in new revision: %+v", first)
	}
	raw, _ := os.ReadFile(path)
	doc, err := decodeModelTextForConfig(raw, a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Models.Documents["campaign so far"].Prompt != "Campaign note." || doc.Models.Documents["cumulative"].Prompt != "Cumulative house style." ||
		doc.Models.Documents["variant"].Prompt != "Variant house style." || doc.Models.Documents["snarky"].Prompt != "Snarky note." {
		t.Fatal("preferences isolation or inherited prompt preservation failed")
	}
	if doc.Models.Documents["teaser"].MaxRewrites == nil || *doc.Models.Documents["teaser"].MaxRewrites != 1 {
		t.Fatal("preferences update lost document technical limits")
	}
	pinnedRun := Run{ModelRevision: first.Revision}
	secondBody, _ := json.Marshal(map[string]any{"revision": first.Revision, "preferences": map[string]any{
		"full": "New full note.", "snarky": "", "cumulative": nil}})
	second := modelCall(t, a, "PUT", "/api/models/preferences", string(secondBody))
	if second.Code != 200 {
		t.Fatal(second.Code, second.Body.String())
	}
	var next writingPreferencesResponse
	if err := json.Unmarshal(second.Body.Bytes(), &next); err != nil {
		t.Fatal(err)
	}
	if next.Preferences["full"] != "New full note." || next.Preferences["snarky"] != "" || next.Preferences["cumulative"] != "" ||
		!strings.Contains(next.Message, "inherited variant preference still applies") ||
		!strings.Contains(next.Message, "inherited cumulative preference still applies") {
		t.Fatalf("reset or inheritance notice wrong: %+v", next)
	}
	raw, _ = os.ReadFile(path)
	nextDoc, err := decodeModelTextForConfig(raw, a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := nextDoc.Tier.Documents["snarky"]; ok {
		t.Fatal("reset did not remove per-format preference")
	}
	if _, ok := nextDoc.Tier.Documents["campaign so far"]; ok {
		t.Fatal("cumulative reset did not remove exact preference")
	}
	if nextDoc.Models.Documents["variant"].Prompt != "Variant house style." || nextDoc.Models.Documents["cumulative"].Prompt != "Cumulative house style." {
		t.Fatal("reset removed inherited generic prompt")
	}
	pinned, err := a.pinnedModelSettings(pinnedRun)
	if err != nil || pinned.documentPrompt("full") != "Keep full concise." || pinned.documentPrompt("snarky") != "Snarky note." {
		t.Fatalf("pinned writing preferences changed: %v %+v", err, pinned)
	}
	if nextDoc.Models.documentPrompt("snarky") != "Variant house style." || nextDoc.Models.documentPrompt("campaign so far") != "Cumulative house style." {
		t.Fatal("reset did not fall back to inherited preference")
	}
}

func TestCurrentModelsAtomicBindingsAndKnownRevisionSelectionDrift(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_ALT_KEY", "synthetic-alt-secret")
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	a, path := modelSettingsApp(t, tierFixture, []string{endpoint}, map[string]string{
		"CHRONICLER_ALT_KEY":  endpoint,
		"CHRONICLER_TEST_KEY": endpoint,
	})
	_, initialRev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	var refHash string
	if err = a.db.QueryRow(`SELECT ref_hash FROM model_bindings WHERE revision=?`, initialRev).Scan(&refHash); err != nil {
		t.Fatal(err)
	}
	if refHash != hash([]byte("CHRONICLER_ALT_KEY")) {
		t.Fatal("multiple credential refs were not selected deterministically")
	}
	updated := strings.ReplaceAll(tierFixture, "standard-old", "standard-new")
	if err = os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	updatedRev := hash([]byte(updated))
	if _, err = a.db.Exec(`CREATE TRIGGER fail_model_bindings BEFORE INSERT ON model_bindings BEGIN SELECT RAISE(ABORT, 'synthetic binding failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.currentModels(); err == nil {
		t.Fatal("expected credential-binding persistence failure")
	}
	var count int
	if err = a.db.QueryRow(`SELECT COUNT(*) FROM model_versions WHERE revision=?`, updatedRev).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("tier revision persisted without its credential bindings")
	}
	if _, err = a.db.Exec(`DROP TRIGGER fail_model_bindings`); err != nil {
		t.Fatal(err)
	}
	if _, rev, err := a.currentModels(); err != nil || rev != updatedRev {
		t.Fatalf("binding persistence retry failed: %v rev=%q", err, rev)
	}
	if _, err = a.db.Exec(`UPDATE model_bindings SET ref_hash=? WHERE revision=?`, hash([]byte("CHRONICLER_TEST_KEY")), updatedRev); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.currentModels(); err == nil {
		t.Fatal("known tier revision with drifted pinned credential binding was accepted")
	}
}
