// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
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

const legacyFixture = `allowed_endpoints = ["https://example.invalid/v1/chat/completions"]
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

func TestOldModelSettingsReadOnlyAndFailClosedWrites(t *testing.T) {
	endpoint := tierTestEndpoint
	creds := map[string]string{"/run/secrets/model_api_key": endpoint}
	a, path := modelSettingsApp(t, legacyFixture, []string{endpoint}, creds)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	oldRev := hash(before)
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 {
		t.Fatal(read.Code, read.Body.String())
	}
	if bytes.Contains(read.Body.Bytes(), []byte("credential_file")) || bytes.Contains(read.Body.Bytes(), []byte("model_api_key")) ||
		bytes.Contains(read.Body.Bytes(), []byte("legacy-premium")) {
		t.Fatal("safe read exposed credential reference or old tier fields")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(read.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"tiers", "connection", "conversion"} {
		if _, ok := raw[field]; ok {
			t.Fatalf("old-format read exposed %q: %s", field, read.Body.String())
		}
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Format != "legacy" || got.Models == nil || got.Models.Writing.Connection != endpoint ||
		got.Models.Writing.Model != "legacy-writer" || got.Models.Writing.ReasoningEffort != "medium" ||
		got.Models.AnalysisReview.Connection != endpoint || got.Models.AnalysisReview.Model != "legacy-reviewer" ||
		got.Models.AnalysisReview.ReasoningEffort != "low" || len(got.Connections) != 1 || got.Connections[0] != endpoint {
		t.Fatalf("unexpected legacy read: %+v", got)
	}
	afterRead, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterRead) {
		t.Fatal("read rewrote legacy model file")
	}
	for _, path := range []string{"/api/models/preview", "/api/models/test-connection"} {
		if w := modelCall(t, a, "POST", path, `{"revision":"`+oldRev+`"}`); w.Code != 404 {
			t.Fatalf("obsolete route %s still available: %d %s", path, w.Code, w.Body.String())
		}
	}
	canonicalBody, _ := json.Marshal(map[string]any{"revision": oldRev, "models": roleSettings{
		Writing:        roleSetting{Connection: endpoint, Model: "new-writer", ReasoningEffort: "high"},
		AnalysisReview: roleSetting{Connection: endpoint, Model: "new-analysis", ReasoningEffort: "high"},
	}})
	if w := modelCall(t, a, "PUT", "/api/models", string(canonicalBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("old-format model edit was not failed closed: %d %s", w.Code, w.Body.String())
	}
	legacyBody, _ := json.Marshal(map[string]any{"revision": oldRev, "confirm": true, "connection": endpoint,
		"tiers": map[string]any{"premium": map[string]string{"model": "new-premium", "reasoningEffort": "high"}}})
	if w := modelCall(t, a, "PUT", "/api/models", string(legacyBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("old legacy edit was not failed closed: %d %s", w.Code, w.Body.String())
	}
	afterWrites, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterWrites) {
		t.Fatal("rejected old-format writes rewrote model file")
	}
	getPrefs := modelCall(t, a, "GET", "/api/models/preferences", "")
	var prefs writingPreferencesResponse
	if getPrefs.Code != 200 || json.Unmarshal(getPrefs.Body.Bytes(), &prefs) != nil || prefs.Format != "legacy" || prefs.Writable {
		t.Fatalf("unexpected old preferences read: %d %s", getPrefs.Code, getPrefs.Body.String())
	}
	prefsBody, _ := json.Marshal(map[string]any{"revision": oldRev, "preferences": map[string]string{"full": "Ignored."}})
	if w := modelCall(t, a, "PUT", "/api/models/preferences", string(prefsBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("old-format preferences edit was not failed closed: %d %s", w.Code, w.Body.String())
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("rejected preferences write rewrote legacy model file")
	}
	pinned, err := a.pinnedModelSettings(Run{ModelRevision: oldRev})
	if err != nil || pinned.Reviewer.Model != "legacy-reviewer" || pinned.Writer.Model != "legacy-writer" ||
		pinned.Writer.ReasoningEffort != "medium" || pinned.Verifier != nil {
		t.Fatalf("historical pinned legacy settings changed: %v %+v", err, pinned)
	}
}

func TestLegacyMixedConnectionsReadOnlyAndPinned(t *testing.T) {
	endpoint := tierTestEndpoint
	other := "https://other.invalid/v1/chat/completions"
	content := strings.ReplaceAll(legacyFixture, `allowed_endpoints = ["https://example.invalid/v1/chat/completions"]`,
		`allowed_endpoints = ["https://example.invalid/v1/chat/completions", "https://other.invalid/v1/chat/completions"]`+"\n"+`nine_router_bypass_endpoints = ["https://example.invalid/v1/chat/completions", "https://other.invalid/v1/chat/completions"]`)
	content = strings.Replace(content, "[writer]\nendpoint = \"https://example.invalid/v1/chat/completions\"\nmodel = \"legacy-writer\"\ncredential_file = \"/run/secrets/model_api_key\"",
		"[writer]\nendpoint = \""+other+"\"\nmodel = \"legacy-writer\"\ncredential_env = \"OTHER_KEY\"", 1)
	content += `
[documents.teaser.writer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "legacy-teaser"
credential_file = "/run/secrets/model_api_key"
max_tokens = 4000
reasoning_effort = "medium"
`
	a, path := modelSettingsApp(t, content, []string{endpoint, other}, map[string]string{"/run/secrets/model_api_key": endpoint, "OTHER_KEY": other})
	before, _ := os.ReadFile(path)
	_, oldRev, _ := a.currentModels()
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 || bytes.Contains(read.Body.Bytes(), []byte("model_api_key")) || bytes.Contains(read.Body.Bytes(), []byte("OTHER_KEY")) {
		t.Fatalf("mixed legacy read failed or exposed credentials: %d %s", read.Code, read.Body.String())
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil || got.Models == nil ||
		got.Models.Writing.Connection != other || got.Models.Writing.Model != "legacy-writer" ||
		got.Models.AnalysisReview.Connection != endpoint || got.Models.AnalysisReview.Model != "legacy-reviewer" ||
		len(got.Connections) != 2 {
		t.Fatalf("mixed legacy read wrong: %v %s", err, read.Body.String())
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("mixed legacy read rewrote file")
	}
	putBody, _ := json.Marshal(map[string]any{"revision": oldRev, "models": got.Models})
	if w := modelCall(t, a, "PUT", "/api/models", string(putBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("mixed legacy edit not failed closed: %d %s", w.Code, w.Body.String())
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("mixed legacy write rewrote file")
	}
	pinned, err := a.pinnedModelSettings(Run{ModelRevision: oldRev})
	if err != nil || pinned.Writer.Endpoint != other || pinned.Writer.CredentialEnv != "OTHER_KEY" || pinned.Reviewer.Model != "legacy-reviewer" {
		t.Fatalf("historical pinned mixed legacy settings changed: %v %+v", err, pinned)
	}
	teaserWriter := pinned.writerRoute("teaser", 0)
	if teaserWriter.Endpoint != endpoint || teaserWriter.CredentialFile != "/run/secrets/model_api_key" ||
		teaserWriter.Model != "legacy-teaser" || teaserWriter.ReasoningEffort != "medium" {
		t.Fatalf("document endpoint/reference override lost: %+v", teaserWriter)
	}
	if len(pinned.NineRouterBypassEndpoints) != 2 || pinned.NineRouterBypassEndpoints[0] != endpoint || pinned.NineRouterBypassEndpoints[1] != other {
		t.Fatalf("exact per-endpoint bypass not preserved: %v", pinned.NineRouterBypassEndpoints)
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

func TestTierSettingsReadSavedRoutesAndFailClosedWrites(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	creds := map[string]string{"CHRONICLER_TEST_KEY": endpoint}
	a, path := modelSettingsApp(t, tierFixture, []string{endpoint}, creds)
	before, _ := os.ReadFile(path)
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 {
		t.Fatal(read.Code, read.Body.String())
	}
	if bytes.Contains(read.Body.Bytes(), []byte("CHRONICLER_TEST_KEY")) || bytes.Contains(read.Body.Bytes(), []byte("synthetic-secret")) ||
		bytes.Contains(read.Body.Bytes(), []byte("economy-old")) {
		t.Fatal("safe read exposed credential or old tier fields")
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Format != "tiers" || len(got.Overrides) == 0 || got.Models == nil ||
		got.Models.Writing.Connection != endpoint || got.Models.Writing.Model != "standard-old" || got.Models.Writing.ReasoningEffort != "medium" ||
		got.Models.AnalysisReview.Connection != endpoint || got.Models.AnalysisReview.Model != "premium-old" || got.Models.AnalysisReview.ReasoningEffort != "high" {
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
	if !bytes.Equal(before, raw) {
		t.Fatal("tier read rewrote model file")
	}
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
	canonicalBody, _ := json.Marshal(map[string]any{"revision": rev, "models": got.Models})
	if w := modelCall(t, a, "PUT", "/api/models", string(canonicalBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("tier model edit not failed closed: %d %s", w.Code, w.Body.String())
	}
	tierBody, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true, "connection": endpoint,
		"tiers": map[string]any{
			"premium":  map[string]string{"connection": endpoint, "model": "new-premium", "reasoningEffort": "high"},
			"standard": map[string]string{"connection": endpoint, "model": "new-standard", "reasoningEffort": "high"},
			"economy":  map[string]string{"connection": endpoint, "model": "new-economy", "reasoningEffort": "high"},
		}})
	if w := modelCall(t, a, "PUT", "/api/models", string(tierBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("tier edit not failed closed: %d %s", w.Code, w.Body.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("rejected tier edits rewrote model file")
	}
	getPrefs := modelCall(t, a, "GET", "/api/models/preferences", "")
	var prefs writingPreferencesResponse
	if getPrefs.Code != 200 || json.Unmarshal(getPrefs.Body.Bytes(), &prefs) != nil || prefs.Format != "tiers" || prefs.Writable {
		t.Fatalf("tier preferences read wrong: %d %s", getPrefs.Code, getPrefs.Body.String())
	}
	prefsBody, _ := json.Marshal(map[string]any{"revision": rev, "preferences": map[string]string{"full": "Ignored."}})
	if w := modelCall(t, a, "PUT", "/api/models/preferences", string(prefsBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("tier preferences edit not failed closed: %d %s", w.Code, w.Body.String())
	}
	if afterPrefs, _ := os.ReadFile(path); !bytes.Equal(before, afterPrefs) {
		t.Fatal("rejected tier preferences rewrote model file")
	}
}

func TestOldModelConnectionAllowlistReadOnly(t *testing.T) {
	endpoint := tierTestEndpoint
	other := "https://other.invalid/v1/chat/completions"
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	a, path := modelSettingsApp(t, tierFixture, []string{endpoint, other}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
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
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("read rewrote old model file")
	}
}

func TestCanonicalWritingPreferencesIsolationInheritanceAndPinning(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("PREF_KEY", "synthetic-secret")
	content := `timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[models.writing]
connection = "https://example.invalid/v1/chat/completions"
model = "writer"
reasoning_effort = "medium"
max_tokens = 16000

[models.analysis_review]
connection = "https://example.invalid/v1/chat/completions"
model = "analyst"
reasoning_effort = "high"
max_tokens = 16000

[documents.variant]
prompt = "Variant house style."

[documents.cumulative]
prompt = "Cumulative house style."

[documents.teaser]
max_rewrites = 1
`
	a, path := modelSettingsApp(t, content, []string{endpoint}, map[string]string{"PREF_KEY": endpoint})
	get := modelCall(t, a, "GET", "/api/models/preferences", "")
	if get.Code != 200 {
		t.Fatal(get.Code, get.Body.String())
	}
	var prefs writingPreferencesResponse
	if err := json.Unmarshal(get.Body.Bytes(), &prefs); err != nil {
		t.Fatal(err)
	}
	if prefs.Format != "models" || !prefs.Writable || prefs.Preferences["full"] != "" || prefs.Inherited["snarky"] != "Variant house style." ||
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
	if err != nil || doc.Role == nil {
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
	if err != nil || nextDoc.Role == nil {
		t.Fatal(err)
	}
	if _, ok := nextDoc.Role.Documents["snarky"]; ok {
		t.Fatal("reset did not remove per-format preference")
	}
	if _, ok := nextDoc.Role.Documents["campaign so far"]; ok {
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

func TestTierMixedConnectionsReadOnlyAndPinned(t *testing.T) {
	endpointA := tierTestEndpoint
	endpointB := "https://other.invalid/v1/chat/completions"
	t.Setenv("CONN_A_KEY", "synthetic-a-secret")
	t.Setenv("CONN_B_KEY", "synthetic-b-secret")
	content := strings.Replace(tierFixture, `connection = "https://example.invalid/v1/chat/completions"`,
		`connection = "https://example.invalid/v1/chat/completions"`+"\n"+`nine_router_bypass_endpoints = ["https://example.invalid/v1/chat/completions", "https://other.invalid/v1/chat/completions"]`, 1)
	content = strings.Replace(content, "[tiers.premium]\n", "[tiers.premium]\nconnection = \""+endpointA+"\"\n", 1)
	content = strings.Replace(content, "[tiers.standard]\n", "[tiers.standard]\nconnection = \""+endpointB+"\"\n", 1)
	content = strings.Replace(content, "[tiers.economy]\n", "[tiers.economy]\nconnection = \""+endpointA+"\"\n", 1)
	a, path := modelSettingsApp(t, content, []string{endpointA, endpointB}, map[string]string{"CONN_A_KEY": endpointA, "CONN_B_KEY": endpointB})
	before, _ := os.ReadFile(path)
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 || bytes.Contains(read.Body.Bytes(), []byte("CONN_A_KEY")) || bytes.Contains(read.Body.Bytes(), []byte("CONN_B_KEY")) ||
		bytes.Contains(read.Body.Bytes(), []byte("synthetic-")) {
		t.Fatalf("mixed tier read failed or leaked credentials: %d %s", read.Code, read.Body.String())
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil || got.Models == nil ||
		got.Models.Writing.Connection != endpointB || got.Models.Writing.Model != "standard-old" ||
		got.Models.AnalysisReview.Connection != endpointA || got.Models.AnalysisReview.Model != "premium-old" ||
		len(got.Connections) != 2 || len(got.Overrides) == 0 {
		t.Fatalf("mixed tier read wrong: %v %s", err, read.Body.String())
	}
	raw, _ := os.ReadFile(path)
	if !bytes.Equal(before, raw) {
		t.Fatal("mixed tier read rewrote file")
	}
	doc, err := decodeModelTextForConfig(raw, a.cfg)
	if err != nil || doc.Models.Writer.Endpoint != endpointB || doc.Models.Writer.CredentialEnv != "CONN_B_KEY" ||
		doc.Models.Verifier == nil || doc.Models.Verifier.Endpoint != endpointB || doc.Models.Verifier.CredentialEnv != "CONN_B_KEY" ||
		doc.Models.Evidence.Endpoint != endpointA || doc.Models.Correction.Endpoint != endpointA || doc.Models.Correction.CredentialEnv != "CONN_A_KEY" {
		t.Fatalf("mixed tier credentials did not bind distinctly: %v %+v", err, doc)
	}
	if len(doc.Models.NineRouterBypassEndpoints) != 2 || doc.Models.NineRouterBypassEndpoints[0] != endpointA || doc.Models.NineRouterBypassEndpoints[1] != endpointB {
		t.Fatalf("exact per-endpoint bypass not preserved: %v", doc.Models.NineRouterBypassEndpoints)
	}
	_, oldRev, _ := a.currentModels()
	pinned, err := a.pinnedModelSettings(Run{ModelRevision: oldRev})
	if err != nil || pinned.Writer.Endpoint != endpointB || pinned.Correction.Endpoint != endpointA {
		t.Fatalf("old mixed tier pin changed: %v %+v", err, pinned)
	}
	putBody, _ := json.Marshal(map[string]any{"revision": oldRev, "models": got.Models})
	if w := modelCall(t, a, "PUT", "/api/models", string(putBody)); w.Code != 409 || !strings.Contains(w.Body.String(), readOnlyModelSettingsMessage) {
		t.Fatalf("mixed tier edit not failed closed: %d %s", w.Code, w.Body.String())
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("mixed tier write rewrote file")
	}
}

func TestTierDisabledStageAndOverrideCredentialIsolationReadOnly(t *testing.T) {
	endpointA := tierTestEndpoint
	endpointB := "https://other.invalid/v1/chat/completions"
	t.Setenv("CONN_A_KEY", "synthetic-a-secret")
	t.Setenv("CONN_B_KEY", "synthetic-b-secret")
	content := `connection = "https://unused.invalid/v1/chat/completions"
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[tiers.premium]
connection = "https://example.invalid/v1/chat/completions"
model = "premium"
reasoning_effort = "high"
max_tokens = 8000
context_tokens = 64000

[tiers.standard]
connection = "https://other.invalid/v1/chat/completions"
model = "standard"
reasoning_effort = "medium"
max_tokens = 8000
context_tokens = 64000

[tiers.economy]
connection = "https://example.invalid/v1/chat/completions"
model = "economy"
reasoning_effort = "low"
max_tokens = 8000
context_tokens = 64000
`
	a, path := modelSettingsApp(t, content, []string{endpointA, endpointB}, map[string]string{"CONN_A_KEY": endpointA, "CONN_B_KEY": endpointB})
	// Removing the unused top-level connection must not affect this file.
	if err := os.WriteFile(path, []byte(strings.Replace(content, `connection = "https://unused.invalid/v1/chat/completions"`, "", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 || strings.Contains(read.Body.String(), "CONN_A_KEY") || strings.Contains(read.Body.String(), "CONN_B_KEY") || strings.Contains(read.Body.String(), "synthetic-") {
		t.Fatalf("unused top-level connection blocked valid tier read or leaked credentials: %d %s", read.Code, read.Body.String())
	}
	// An override endpoint without its own credential mapping must fail closed.
	override := strings.Replace(content, "[documents.teaser]\n", "", 1) + `
[documents.teaser.writer]
endpoint = "https://missing.invalid/v1/chat/completions"
model = "teaser"
reasoning_effort = "medium"
max_tokens = 4000
`
	if err := os.WriteFile(path, []byte(override), 0600); err != nil {
		t.Fatal(err)
	}
	if read := modelCall(t, a, "GET", "/api/models", ""); read.Code != 500 {
		t.Fatalf("override endpoint without own credential mapping was accepted: %d %s", read.Code, read.Body.String())
	}
	// Economy is bound even while correction is disabled: changing its URL to an
	// unapproved endpoint fails closed.
	disabled := strings.ReplaceAll(strings.Replace(content, `connection = "https://unused.invalid/v1/chat/completions"`, "", 1),
		"[tiers.economy]\nconnection = \"https://example.invalid/v1/chat/completions\"",
		"[tiers.economy]\nconnection = \"https://missing.invalid/v1/chat/completions\"")
	disabled = strings.Replace(disabled, `connection = "https://unused.invalid/v1/chat/completions"`+"\n", "", 1)
	if err := os.WriteFile(path, []byte(disabled), 0600); err != nil {
		t.Fatal(err)
	}
	if read := modelCall(t, a, "GET", "/api/models", ""); read.Code != 500 {
		t.Fatalf("disabled optional tier endpoint without mapping was accepted: %d %s", read.Code, read.Body.String())
	}
}

func TestOldSharedTierPinRouteOnlyBindingsCompatibilityAndDrift(t *testing.T) {
	endpointA := tierTestEndpoint
	endpointB := "https://other.invalid/v1/chat/completions"
	t.Setenv("CONN_A_KEY", "synthetic-a-secret")
	t.Setenv("CONN_B_KEY", "synthetic-b-secret")
	content := `connection = "https://example.invalid/v1/chat/completions"
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[tiers.premium]
model = "premium"
reasoning_effort = "high"
max_tokens = 8000
context_tokens = 64000

[tiers.standard]
model = "standard"
reasoning_effort = "medium"
max_tokens = 8000
context_tokens = 64000

[tiers.economy]
model = "economy"
reasoning_effort = "low"
max_tokens = 8000
context_tokens = 64000

[evidence]
endpoint = "https://other.invalid/v1/chat/completions"

[writer]
endpoint = "https://other.invalid/v1/chat/completions"

[reviewer]
endpoint = "https://other.invalid/v1/chat/completions"
`
	a, _ := modelSettingsApp(t, content, []string{endpointA, endpointB}, map[string]string{"CONN_A_KEY": endpointA, "CONN_B_KEY": endpointB})
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a historical route-only binding row that omitted the unused shared tier base.
	if _, err = a.db.Exec(`DELETE FROM model_bindings WHERE revision=? AND endpoint=?`, rev, endpointA); err != nil {
		t.Fatal(err)
	}
	if _, again, err := a.currentModels(); err != nil || again != rev {
		t.Fatalf("historical route-only tier pin rejected: %v rev=%q", err, again)
	}
	pinned, err := a.pinnedModelSettings(Run{ModelRevision: rev})
	if err != nil || pinned.Evidence.Endpoint != endpointB || pinned.Writer.Endpoint != endpointB || pinned.Reviewer.Endpoint != endpointB {
		t.Fatalf("historical route-only tier pin changed: %v %+v", err, pinned)
	}
	if _, err = a.db.Exec(`UPDATE model_bindings SET ref_hash=? WHERE revision=? AND endpoint=?`, hash([]byte("CONN_A_KEY")), rev, endpointB); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.currentModels(); err == nil {
		t.Fatal("historical tier revision accepted drifted credential binding")
	}
	if _, err = a.pinnedModelSettings(Run{ModelRevision: rev}); err == nil {
		t.Fatal("historical pinned tier accepted drifted credential binding")
	}
}

func TestMixedExplicitTierPinnedBindingsIncludeDisabledTierAndRejectDrift(t *testing.T) {
	endpointA := tierTestEndpoint
	endpointB := "https://other.invalid/v1/chat/completions"
	t.Setenv("CONN_A_KEY", "synthetic-a-secret")
	t.Setenv("CONN_B_KEY", "synthetic-b-secret")
	content := `timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[tiers.premium]
connection = "https://example.invalid/v1/chat/completions"
model = "premium"
reasoning_effort = "high"
max_tokens = 8000
context_tokens = 64000

[tiers.standard]
connection = "https://example.invalid/v1/chat/completions"
model = "standard"
reasoning_effort = "medium"
max_tokens = 8000
context_tokens = 64000

[tiers.economy]
connection = "https://other.invalid/v1/chat/completions"
model = "economy"
reasoning_effort = "low"
max_tokens = 8000
context_tokens = 64000
`
	a, _ := modelSettingsApp(t, content, []string{endpointA, endpointB}, map[string]string{"CONN_A_KEY": endpointA, "CONN_B_KEY": endpointB})
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = a.db.QueryRow(`SELECT COUNT(*) FROM model_bindings WHERE revision=?`, rev).Scan(&count); err != nil || count != 2 {
		t.Fatalf("mixed explicit tier bindings missing disabled tier: count=%d err=%v", count, err)
	}
	if pinned, err := a.pinnedModelSettings(Run{ModelRevision: rev}); err != nil || pinned.Evidence.Endpoint != endpointA || pinned.Writer.Endpoint != endpointA || pinned.Correction != nil {
		t.Fatalf("mixed explicit pin unavailable: %v %+v", err, pinned)
	}
	changed := strings.Replace(content, `model = "premium"`, `model = "premium-changed"`, 1)
	if err = os.WriteFile(a.cfg.Models, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	newRev := hash([]byte(changed))
	if _, _, err = a.currentModels(); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec(`DELETE FROM model_bindings WHERE revision=? AND endpoint=?`, newRev, endpointB); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.currentModels(); err == nil {
		t.Fatal("new explicit tier revision accepted missing disabled-tier credential binding")
	}
	if _, err = a.db.Exec(`INSERT INTO model_bindings VALUES(?,?,?)`, newRev, endpointB, hash([]byte("CONN_B_KEY"))); err != nil {
		t.Fatal(err)
	}
	if _, _, err = a.currentModels(); err != nil {
		t.Fatalf("restored mixed explicit revision rejected: %v", err)
	}
}
