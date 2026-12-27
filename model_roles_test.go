// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type modelSaveTestResponse struct {
	Revision  string          `json:"revision"`
	Overrides []ModelOverride `json:"overrides"`
}

func TestCanonicalRoleSettingsReadNoOpSaveAndPinIsolation(t *testing.T) {
	endpoint := tierTestEndpoint
	other := "https://other.invalid/v1/chat/completions"
	t.Setenv("ROLE_A_KEY", "synthetic-a-secret")
	t.Setenv("ROLE_B_KEY", "synthetic-b-secret")
	content := `timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000
nine_router_bypass_endpoints = ["https://example.invalid/v1/chat/completions"]

[models.writing]
connection = "https://example.invalid/v1/chat/completions"
model = "role-writer"
reasoning_effort = "medium"
max_tokens = 16000
context_tokens = 512000

[models.analysis_review]
connection = "https://example.invalid/v1/chat/completions"
model = "role-analyst"
reasoning_effort = "high"
max_tokens = 16000
context_tokens = 512000

[verifier]

[reviewer]
max_tokens = 8000

[documents.teaser]
max_rewrites = 1
acceptance_policy = "hold"
prompt = "Keep teaser short."
`
	a, path := modelSettingsApp(t, content, []string{endpoint, other}, map[string]string{"ROLE_A_KEY": endpoint, "ROLE_B_KEY": other})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	read := modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 {
		t.Fatal(read.Code, read.Body.String())
	}
	if bytes.Contains(read.Body.Bytes(), []byte("ROLE_A_KEY")) || bytes.Contains(read.Body.Bytes(), []byte("synthetic-a-secret")) {
		t.Fatal("canonical read exposed credential reference or value")
	}
	var got modelsReadResponse
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Format != "models" || got.Models == nil || got.Models.Writing.Model != "role-writer" ||
		got.Models.AnalysisReview.Model != "role-analyst" || got.Models.Writing.Connection != endpoint ||
		got.Connections[0] != endpoint || len(got.Connections) != 2 {
		t.Fatalf("unexpected canonical read: %+v", got)
	}
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := decodeModelTextForConfig(before, a.cfg)
	if err != nil || doc.Role == nil || doc.Models.Verifier == nil || doc.Models.Correction != nil ||
		doc.Models.Reviewer.MaxTokens != 8000 || doc.Models.writerRoute("teaser", 0).ReasoningEffort != "medium" {
		t.Fatalf("canonical resolution wrong: %v %+v", err, doc)
	}
	if doc.Models.writerRoute("teaser", 0).Model != "role-writer" || doc.Models.RewriteLimit("teaser") != 1 || doc.Models.documentPrompt("teaser") != "Keep teaser short." {
		t.Fatalf("canonical document settings lost: %+v", doc.Models.Documents)
	}
	sameModels := roleSettings{
		Writing:        roleSetting{Connection: endpoint, Model: "role-writer", ReasoningEffort: "medium"},
		AnalysisReview: roleSetting{Connection: endpoint, Model: "role-analyst", ReasoningEffort: "high"},
	}
	noOpBody, _ := json.Marshal(map[string]any{"revision": rev, "models": sameModels})
	noOp := modelCall(t, a, "PUT", "/api/models", string(noOpBody))
	if noOp.Code != 200 {
		t.Fatal(noOp.Code, noOp.Body.String())
	}
	var noOpResp modelSaveTestResponse
	if err := json.Unmarshal(noOp.Body.Bytes(), &noOpResp); err != nil || noOpResp.Revision != rev ||
		strings.Contains(noOp.Body.String(), "converted") || strings.Contains(noOp.Body.String(), "changes") {
		t.Fatalf("no-op save changed revision or returned conversion payload: %s %v", noOp.Body.String(), err)
	}
	afterNoOp, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterNoOp) {
		t.Fatal("no-op canonical save rewrote model file")
	}
	staleBody, _ := json.Marshal(map[string]any{"revision": "stale", "models": sameModels})
	if w := modelCall(t, a, "PUT", "/api/models", string(staleBody)); w.Code != 409 {
		t.Fatalf("stale canonical save accepted: %d", w.Code)
	}
	bad := roleSettings{
		Writing:        roleSetting{Connection: "https://third.invalid/v1/chat/completions", Model: "role-writer", ReasoningEffort: "high"},
		AnalysisReview: sameModels.AnalysisReview,
	}
	badBody, _ := json.Marshal(map[string]any{"revision": rev, "models": bad})
	if w := modelCall(t, a, "PUT", "/api/models", string(badBody)); w.Code != 400 {
		t.Fatalf("unapproved canonical connection accepted: %d %s", w.Code, w.Body.String())
	}
	if afterBad, _ := os.ReadFile(path); !bytes.Equal(before, afterBad) {
		t.Fatal("rejected canonical save rewrote model file")
	}
	updated := roleSettings{
		Writing:        roleSetting{Connection: other, Model: "role-writer-new", ReasoningEffort: "high"},
		AnalysisReview: roleSetting{Connection: other, Model: "role-analyst", ReasoningEffort: "low"},
	}
	saveBody, _ := json.Marshal(map[string]any{"revision": rev, "models": updated})
	saved := modelCall(t, a, "PUT", "/api/models", string(saveBody))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	var savedResp modelSaveTestResponse
	if err := json.Unmarshal(saved.Body.Bytes(), &savedResp); err != nil || savedResp.Revision == "" || savedResp.Revision == rev ||
		strings.Contains(saved.Body.String(), "converted") || strings.Contains(saved.Body.String(), "changes") {
		t.Fatalf("unexpected canonical save: %s %v", saved.Body.String(), err)
	}
	written, _ := os.ReadFile(path)
	if bytes.Contains(written, []byte("tiers.")) || bytes.Contains(written, []byte("[correction]")) {
		t.Fatal("canonical save serialized old format shape")
	}
	next, err := decodeModelTextForConfig(written, a.cfg)
	if err != nil || next.Role == nil || next.Models.Writer.Endpoint != other || next.Models.Writer.CredentialEnv != "ROLE_B_KEY" ||
		next.Models.Writer.Model != "role-writer-new" || next.Models.Reviewer.MaxTokens != 8000 ||
		next.Models.Reviewer.Model != "role-analyst" || next.Models.Reviewer.Endpoint != other || next.Models.documentPrompt("teaser") != "Keep teaser short." {
		t.Fatalf("canonical save lost fields: %v %+v", err, next)
	}
	if len(next.Models.NineRouterBypassEndpoints) != 0 {
		t.Fatalf("unused old connection bypass retained after switch: %v", next.Models.NineRouterBypassEndpoints)
	}
	pinnedOld, err := a.pinnedModelSettings(Run{ModelRevision: rev})
	if err != nil || pinnedOld.Writer.Model != "role-writer" || pinnedOld.Writer.Endpoint != endpoint || pinnedOld.Verifier == nil {
		t.Fatalf("old canonical pin changed after save: %v %+v", err, pinnedOld)
	}
	pinnedNew, err := a.pinnedModelSettings(Run{ModelRevision: savedResp.Revision})
	if err != nil || pinnedNew.Writer.Endpoint != other || pinnedNew.Reviewer.Endpoint != other || pinnedNew.Reviewer.MaxTokens != 8000 {
		t.Fatalf("new canonical pin unavailable: %v %+v", err, pinnedNew)
	}
}

func TestCanonicalPreferencesWritableAndPreservePrompts(t *testing.T) {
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
max_rewrites = 2

[documents.teaser]
max_rewrites = 1
prompt = "Keep teaser short."
`
	a, path := modelSettingsApp(t, content, []string{endpoint}, map[string]string{"PREF_KEY": endpoint})
	get := modelCall(t, a, "GET", "/api/models/preferences", "")
	var prefs writingPreferencesResponse
	if get.Code != 200 || json.Unmarshal(get.Body.Bytes(), &prefs) != nil || prefs.Format != "models" || !prefs.Writable || prefs.Inherited["snarky"] != "Variant house style." {
		t.Fatalf("canonical preferences read wrong: %d %s", get.Code, get.Body.String())
	}
	body, _ := json.Marshal(map[string]any{"revision": prefs.Revision, "preferences": map[string]string{"snarky": "Snarky note.", "teaser": "Short teaser."}})
	saved := modelCall(t, a, "PUT", "/api/models/preferences", string(body))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	raw, _ := os.ReadFile(path)
	doc, err := decodeModelTextForConfig(raw, a.cfg)
	if err != nil || doc.Role == nil {
		t.Fatal(err)
	}
	if doc.Models.Documents["snarky"].Prompt != "Snarky note." || doc.Models.Documents["variant"].Prompt != "Variant house style." ||
		doc.Models.Documents["teaser"].Prompt != "Short teaser." || doc.Models.Documents["teaser"].MaxRewrites == nil || *doc.Models.Documents["teaser"].MaxRewrites != 1 {
		t.Fatalf("canonical preferences lost inherited prompts or limits: %+v", doc.Models.Documents)
	}
}
