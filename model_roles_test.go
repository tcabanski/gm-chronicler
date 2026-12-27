// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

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
	var noOpResp modelSaveResponse
	if err := json.Unmarshal(noOp.Body.Bytes(), &noOpResp); err != nil || noOpResp.Revision != rev || noOpResp.Converted {
		t.Fatalf("no-op save changed revision: %s %v", noOp.Body.String(), err)
	}
	afterNoOp, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterNoOp) {
		t.Fatal("no-op canonical save rewrote model file")
	}
	staleBody, _ := json.Marshal(map[string]any{"revision": "stale", "models": sameModels})
	if w := modelCall(t, a, "PUT", "/api/models", string(staleBody)); w.Code != 409 {
		t.Fatalf("stale canonical save accepted: %d", w.Code)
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
	var savedResp modelSaveResponse
	if err := json.Unmarshal(saved.Body.Bytes(), &savedResp); err != nil || savedResp.Revision == "" || savedResp.Revision == rev || savedResp.Converted {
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

type modelSaveResponse struct {
	Revision  string        `json:"revision"`
	Converted bool          `json:"converted"`
	Changes   []modelChange `json:"changes"`
}

func TestExplicitRoleMigrationPreviewNoRetainedRowsAndCorrectionNormalizes(t *testing.T) {
	endpoint := tierTestEndpoint
	content := legacyConversionFixture + `
[correction]
endpoint = "https://example.invalid/v1/chat/completions"
model = "legacy-correction"
credential_file = "/run/secrets/model_api_key"
max_tokens = 16000
context_tokens = 512000
reasoning_effort = "low"
`
	a, path := modelSettingsApp(t, content, []string{endpoint}, map[string]string{"/run/secrets/model_api_key": endpoint})
	before, _ := os.ReadFile(path)
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	previewBody, _ := json.Marshal(map[string]any{"revision": rev})
	preview := modelCall(t, a, "POST", "/api/models/preview", string(previewBody))
	if preview.Code != 200 {
		t.Fatal(preview.Code, preview.Body.String())
	}
	var pv migrationPreview
	if err := json.Unmarshal(preview.Body.Bytes(), &pv); err != nil || !pv.Required || !pv.Convertible {
		t.Fatalf("migration preview unavailable: %s %v", preview.Body.String(), err)
	}
	for _, change := range pv.Changes {
		if change.Action == "retained" {
			t.Fatalf("migration summary retained unchanged rows: %+v", pv.Changes)
		}
	}
	if !hasModelChange(pv.Changes, "role.correction", "stage", "removed", "enabled", "disabled") {
		t.Fatalf("correction normalization not summarized: %+v", pv.Changes)
	}
	afterPreview, _ := os.ReadFile(path)
	if !bytes.Equal(before, afterPreview) {
		t.Fatal("preview rewrote old file")
	}
	unconfirmed, _ := json.Marshal(map[string]any{"revision": rev})
	if w := modelCall(t, a, "PUT", "/api/models", string(unconfirmed)); w.Code != 400 {
		t.Fatalf("migration saved without explicit confirm: %d", w.Code)
	}
	confirm, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true})
	saved := modelCall(t, a, "PUT", "/api/models", string(confirm))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	written, _ := os.ReadFile(path)
	if bytes.Contains(written, []byte("[correction]")) || bytes.Contains(written, []byte("[tiers.")) || !bytes.Contains(written, []byte("[models.writing]")) || !bytes.Contains(written, []byte("[models.analysis_review]")) {
		t.Fatalf("migration produced wrong format:\n%s", written)
	}
	next, err := decodeModelTextForConfig(written, a.cfg)
	if err != nil || next.Role == nil {
		t.Fatal(err)
	}
	if next.Models.Correction != nil || next.Models.Verifier != nil {
		t.Fatal("unexpected optional stage after migration")
	}
	if next.Models.Writer.Model != "legacy-writer" || next.Models.Reviewer.Model != "legacy-reviewer" ||
		next.Models.Reviewer.MaxTokens != 8000 || next.Models.Reviewer.ReasoningEffort != "low" ||
		next.Models.RewriteLimit("teaser") != 1 || next.Models.documentPrompt("teaser") != "Keep teaser short." {
		t.Fatalf("migration lost route or document behavior: %+v", next.Models)
	}
	correctionInput := DocumentInput{Kind: "full", Title: "Synthetic", Previous: "Old.", Rewrite: 1, Evidence: []Evidence{{Facts: []EvidenceFact{{Fact: "New."}}}}, Context: []ContextNote{{Path: "Operator correction directions", Text: "Correct old wording."}}}
	writer, role := next.Models.assignedWriter(correctionInput)
	if role != "writer" || writer.Model != "legacy-writer" {
		t.Fatalf("GM-directed rewrite was not routed through normal document writer: %+v %s", writer, role)
	}
	oldPin, err := a.pinnedModelSettings(Run{ModelRevision: rev})
	if err != nil || oldPin.Correction == nil || oldPin.Correction.Model != "legacy-correction" || oldPin.Reviewer.Model != "legacy-reviewer" {
		t.Fatalf("old legacy pin changed after migration: %v %+v", err, oldPin)
	}
}

func TestRoleMigrationKeepsSameIdentityWriterTechnicalOverridesInherited(t *testing.T) {
	endpointA := tierTestEndpoint
	endpointB := "https://other.invalid/v1/chat/completions"
	t.Setenv("GENERIC_A_KEY", "synthetic-a")
	t.Setenv("GENERIC_B_KEY", "synthetic-b")
	content := `allowed_endpoints = ["https://example.invalid/v1/chat/completions", "https://other.invalid/v1/chat/completions"]
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[evidence]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-reviewer"
credential_env = "GENERIC_A_KEY"
max_tokens = 16000
context_tokens = 512000
reasoning_effort = "high"

[writer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-writer"
credential_env = "GENERIC_A_KEY"
max_tokens = 16000
context_tokens = 512000
reasoning_effort = "medium"

[reviewer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-reviewer"
credential_env = "GENERIC_A_KEY"
max_tokens = 16000
context_tokens = 512000
reasoning_effort = "high"

[documents.variant]
prompt = "Variant house style."

[documents.variant.writer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-writer"
credential_env = "GENERIC_A_KEY"
max_tokens = 4000
context_tokens = 512000
reasoning_effort = "medium"

[documents.snarky.writer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-writer"
credential_env = "GENERIC_A_KEY"
max_tokens = 4000
context_tokens = 512000
reasoning_effort = "high"

[documents.teaser]
max_rewrites = 2
acceptance_policy = "hold"
prompt = "Keep teaser concise."

[documents.teaser.writer]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-writer"
credential_env = "GENERIC_A_KEY"
max_tokens = 4000
context_tokens = 512000
reasoning_effort = "medium"

[[documents.teaser.writer_escalation]]
from_rewrite = 1

[documents.teaser.writer_escalation.route]
endpoint = "https://example.invalid/v1/chat/completions"
model = "generic-writer"
credential_env = "GENERIC_A_KEY"
max_tokens = 4000
context_tokens = 512000
reasoning_effort = "high"
`
	a, path := modelSettingsApp(t, content, []string{endpointA, endpointB}, map[string]string{"GENERIC_A_KEY": endpointA, "GENERIC_B_KEY": endpointB})
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	migration := roleSettings{
		Writing:        roleSetting{Connection: endpointA, Model: "generic-writer", ReasoningEffort: "high"},
		AnalysisReview: roleSetting{Connection: endpointA, Model: "generic-reviewer", ReasoningEffort: "high"},
	}
	confirmBody, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true, "models": migration})
	saved := modelCall(t, a, "PUT", "/api/models", string(confirmBody))
	if saved.Code != 200 {
		t.Fatal(saved.Code, saved.Body.String())
	}
	var savedResp modelSaveResponse
	if err := json.Unmarshal(saved.Body.Bytes(), &savedResp); err != nil || savedResp.Revision == "" {
		t.Fatalf("migration response invalid: %s %v", saved.Body.String(), err)
	}
	written, _ := os.ReadFile(path)
	next, err := decodeModelTextForConfig(written, a.cfg)
	if err != nil || next.Role == nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                            string
		model, effort, connection, cred string
	}{
		{"teaser", "generic-writer", "high", endpointA, "GENERIC_A_KEY"},
		{"variant", "generic-writer", "high", endpointA, "GENERIC_A_KEY"},
		{"snarky", "generic-writer", "high", endpointA, "GENERIC_A_KEY"},
	} {
		w := next.Models.writerRoute(tc.name, 0)
		if w.Model != tc.model || w.ReasoningEffort != tc.effort || w.MaxTokens != 4000 ||
			w.ContextTokens != 512000 || w.Endpoint != tc.connection || w.CredentialEnv != tc.cred {
			t.Fatalf("%s writer did not inherit shared role identity: %+v", tc.name, w)
		}
	}
	if escalation := next.Models.writerRoute("teaser", 1); escalation != next.Models.writerRoute("teaser", 0) {
		t.Fatalf("pure effort escalation was not removed: %+v", escalation)
	}
	if len(next.Role.Documents["teaser"].WriterEscalation) != 0 {
		t.Fatalf("pure effort escalation remained in role file: %+v", next.Role.Documents["teaser"].WriterEscalation)
	}
	teaserWriter := next.Role.Documents["teaser"].Writer
	if teaserWriter == nil || teaserWriter.MaxTokens == nil || *teaserWriter.MaxTokens != 4000 ||
		teaserWriter.ContextTokens != nil || teaserWriter.Prompt != nil ||
		teaserWriter.Model != nil || teaserWriter.ReasoningEffort != nil ||
		teaserWriter.Endpoint != nil || teaserWriter.CredentialEnv != nil || teaserWriter.CredentialFile != nil {
		t.Fatalf("teaser override pinned identity instead of technical difference only: %+v", teaserWriter)
	}
	edited := roleSettings{
		Writing:        roleSetting{Connection: endpointB, Model: "generic-writer-next", ReasoningEffort: "low"},
		AnalysisReview: roleSetting{Connection: endpointB, Model: "generic-reviewer-next", ReasoningEffort: "high"},
	}
	editBody, _ := json.Marshal(map[string]any{"revision": savedResp.Revision, "models": edited})
	updated := modelCall(t, a, "PUT", "/api/models", string(editBody))
	if updated.Code != 200 {
		t.Fatal(updated.Code, updated.Body.String())
	}
	editedFile, _ := os.ReadFile(path)
	final, err := decodeModelTextForConfig(editedFile, a.cfg)
	if err != nil || final.Role == nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"teaser", "variant", "snarky"} {
		w := final.Models.writerRoute(kind, 0)
		if w.Model != "generic-writer-next" || w.ReasoningEffort != "low" || w.MaxTokens != 4000 ||
			w.ContextTokens != 512000 || w.Endpoint != endpointB || w.CredentialEnv != "GENERIC_B_KEY" {
			t.Fatalf("%s writer did not inherit future role edits: %+v", kind, w)
		}
	}
	if final.Models.RewriteLimit("teaser") != 2 || final.Models.documentPrompt("teaser") != "Keep teaser concise." ||
		final.Models.documentPrompt("variant") != "Variant house style." {
		t.Fatalf("document preferences lost during migration or edit: %+v", final.Models.Documents)
	}
}

func TestRoleMigrationRejectsThirdEndpointOrCredentialWithoutWriting(t *testing.T) {
	endpointA := tierTestEndpoint
	endpointB := "https://other.invalid/v1/chat/completions"
	endpointC := "https://third.invalid/v1/chat/completions"
	t.Setenv("KEY_A", "secret-a")
	t.Setenv("KEY_B", "secret-b")
	t.Setenv("KEY_C", "secret-c")
	content := `allowed_endpoints = ["https://example.invalid/v1/chat/completions", "https://other.invalid/v1/chat/completions", "https://third.invalid/v1/chat/completions"]
timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[evidence]
endpoint = "https://example.invalid/v1/chat/completions"
model = "analysis"
credential_env = "KEY_A"
max_tokens = 16000

[writer]
endpoint = "https://other.invalid/v1/chat/completions"
model = "writing"
credential_env = "KEY_B"
max_tokens = 16000

[reviewer]
endpoint = "https://third.invalid/v1/chat/completions"
model = "reviewer-third"
credential_env = "KEY_C"
max_tokens = 16000
`
	a, path := modelSettingsApp(t, content, []string{endpointA, endpointB, endpointC}, map[string]string{"KEY_A": endpointA, "KEY_B": endpointB, "KEY_C": endpointC})
	before, _ := os.ReadFile(path)
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	previewBody, _ := json.Marshal(map[string]any{"revision": rev})
	preview := modelCall(t, a, "POST", "/api/models/preview", string(previewBody))
	var pv migrationPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &pv) != nil || pv.Convertible || !strings.Contains(strings.ToLower(pv.Reason), "third") {
		t.Fatalf("third connection migration was not clearly rejected: %d %s", preview.Code, preview.Body.String())
	}
	if strings.Contains(preview.Body.String(), "KEY_") || strings.Contains(preview.Body.String(), "secret-") {
		t.Fatal("migration rejection leaked credential reference or value")
	}
	confirm, _ := json.Marshal(map[string]any{"revision": rev, "confirm": true})
	if w := modelCall(t, a, "PUT", "/api/models", string(confirm)); w.Code != 409 {
		t.Fatalf("blocked migration saved: %d %s", w.Code, w.Body.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("blocked migration rewrote file")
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
