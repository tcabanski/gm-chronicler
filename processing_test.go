// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

var processingStageOrder = []string{"input", "evidence-research", "verify", "outline", "full-writing", "compression-comparison", "derivatives", "operator-correction", "pdfs"}

func getWorkflow(t *testing.T, a *App) (workflowResponse, string) {
	t.Helper()
	w := modelCall(t, a, "GET", "/api/workflow", "")
	if w.Code != http.StatusOK {
		t.Fatalf("workflow status %d: %s", w.Code, w.Body.String())
	}
	var wf workflowResponse
	if err := json.Unmarshal(w.Body.Bytes(), &wf); err != nil {
		t.Fatal(err)
	}
	return wf, w.Body.String()
}

func getProcessing(t *testing.T, a *App, path string) (processingResponse, string) {
	t.Helper()
	w := modelCall(t, a, "GET", path, "")
	if w.Code != http.StatusOK {
		t.Fatalf("processing status %d: %s", w.Code, w.Body.String())
	}
	var out processingResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out, w.Body.String()
}

func findWorkflowStage(t *testing.T, wf workflowResponse, id string) workflowStage {
	t.Helper()
	for _, stage := range wf.Stages {
		if stage.ID == id {
			return stage
		}
	}
	t.Fatalf("workflow stage %q not found", id)
	return workflowStage{}
}

func findWorkflowDocument(t *testing.T, wf workflowResponse, kind string) workflowDocument {
	t.Helper()
	for _, stage := range wf.Stages {
		for _, doc := range stage.Documents {
			if doc.Kind == kind {
				return doc
			}
		}
	}
	t.Fatalf("workflow document %q not found", kind)
	return workflowDocument{}
}

func insertProcessingRun(t *testing.T, a *App, run Run) {
	t.Helper()
	if run.CampaignID == "" {
		run.CampaignID = run.ID
	}
	if run.Slot == "" {
		run.Slot = "Synthetic slot"
	}
	body, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.Exec(`INSERT INTO runs(id,campaign,slot,body) VALUES(?,?,?,?)`, run.ID, run.CampaignID, run.Slot, body); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowEffectiveRequiresAuthAndDescribesConfiguredRoutes(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	a, _ := modelSettingsApp(t, tierFixture, []string{endpoint}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})

	unauth := httptest.NewRecorder()
	a.routes().ServeHTTP(unauth, httptest.NewRequest("GET", "/api/workflow", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated workflow status %d", unauth.Code)
	}

	wf, raw := getWorkflow(t, a)
	if wf.Scope != "effective" || wf.Format != "tiers" || wf.Revision == "" || wf.Limits.DefaultMaxRewrites != 2 {
		t.Fatalf("unexpected effective workflow: %+v", wf)
	}
	var order []string
	for _, stage := range wf.Stages {
		order = append(order, stage.ID)
	}
	if !slices.Equal(order, processingStageOrder) {
		t.Fatalf("workflow order %v, want %v", order, processingStageOrder)
	}
	if !slices.ContainsFunc(wf.FileOnlyOverrides, func(o ModelOverride) bool { return o.Scope == "documents.teaser.writer" && o.Tier == "standard" }) {
		t.Fatalf("file-only override missing: %+v", wf.FileOnlyOverrides)
	}
	full := findWorkflowDocument(t, wf, "full")
	if full.Writer.Model != "standard-old" || full.Writer.Endpoint != endpoint || full.Writer.MaxTokens != 16000 || full.Writer.ContextTokens == nil || *full.Writer.ContextTokens != 512000 {
		t.Fatalf("full writer route wrong: %+v", full.Writer)
	}
	teaser := findWorkflowDocument(t, wf, "teaser")
	if teaser.Writer.Model != "teaser-override" || teaser.Writer.MaxTokens != 4000 || teaser.RewriteLimit != 1 || teaser.AcceptancePolicy != "hold" {
		t.Fatalf("teaser override wrong: %+v", teaser)
	}
	dramatic := findWorkflowDocument(t, wf, "dramatic")
	if dramatic.Required || !dramatic.Conditional {
		t.Fatalf("dramatic document condition wrong: %+v", dramatic)
	}
	derivatives := findWorkflowStage(t, wf, "derivatives")
	for _, id := range []string{"limerick-candidates", "limerick-selection"} {
		if !slices.ContainsFunc(derivatives.Steps, func(step workflowStep) bool { return step.ID == id }) {
			t.Fatalf("derivative step %q missing", id)
		}
	}
	if verify := findWorkflowStage(t, wf, "verify"); !verify.Enabled || !verify.Conditional {
		t.Fatalf("configured verifier stage wrong: %+v", verify)
	}
	outline := findWorkflowStage(t, wf, "outline")
	if !outline.Enabled || !outline.Conditional || outline.Order != 4 || len(outline.Steps) != 3 {
		t.Fatalf("configured outline stage wrong: %+v", outline)
	}
	for _, id := range []string{"outline-draft", "outline-review", "outline-rewrite"} {
		if !slices.ContainsFunc(outline.Steps, func(step workflowStep) bool { return step.ID == id && step.Enabled && step.Conditional }) {
			t.Fatalf("outline step %q missing or unconditional: %+v", id, outline.Steps)
		}
	}
	writing := findWorkflowStage(t, wf, "full-writing")
	for _, id := range []string{"full-writer", "full-edit-writer", "full-reviewer"} {
		if !slices.ContainsFunc(writing.Steps, func(step workflowStep) bool { return step.ID == id && step.Enabled }) {
			t.Fatalf("writing step %q missing: %+v", id, writing.Steps)
		}
	}
	if !strings.Contains(outline.Description, "not retrospective") {
		t.Fatalf("outline stage did not disclaim retrospective execution: %+v", outline)
	}
	if correction := findWorkflowStage(t, wf, "operator-correction"); !correction.Enabled || !correction.Conditional {
		t.Fatalf("configured correction stage wrong: %+v", correction)
	}
	if !strings.Contains(raw, endpoint) {
		t.Fatal("workflow omitted configured connection URL")
	}
	for _, forbidden := range []string{"synthetic-secret", "CHRONICLER_TEST_KEY", "allowed_endpoints", "credential"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("workflow leaked %q", forbidden)
		}
	}
}

func TestWorkflowShowsCreativeWritingTemperatureAndStandardEditRoute(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CREATIVE_KEY", "synthetic-secret")
	content := creativeRoleFixture + "\n[creative_drafting]\nreasoning_effort = \"low\"\ntemperature = 0.65\n"
	a, _ := modelSettingsApp(t, content, []string{endpoint}, map[string]string{"CREATIVE_KEY": endpoint})
	wf, raw := getWorkflow(t, a)
	writing := findWorkflowStage(t, wf, "full-writing")
	var initial, edit workflowStep
	for _, step := range writing.Steps {
		switch step.ID {
		case "full-writer":
			initial = step
		case "full-edit-writer":
			edit = step
		}
	}
	if initial.Route == nil || initial.Route.ReasoningEffort != "low" || initial.Route.Temperature == nil || *initial.Route.Temperature != 0.65 {
		t.Fatalf("initial creative writing route wrong: %+v", initial)
	}
	if edit.Route == nil || edit.Route.ReasoningEffort != "medium" || edit.Route.Temperature != nil {
		t.Fatalf("standard edit route wrong: %+v", edit)
	}
	full := findWorkflowDocument(t, wf, "full")
	if full.Writer.ReasoningEffort != "low" || full.Writer.Temperature == nil || *full.Writer.Temperature != 0.65 {
		t.Fatalf("full document initial writer route wrong: %+v", full.Writer)
	}
	if !strings.Contains(raw, `"temperature":0.65`) {
		t.Fatal("workflow omitted initial writing temperature")
	}
}

func TestWorkflowLegacyStylePreferenceSafety(t *testing.T) {
	endpoint := tierTestEndpoint
	creds := map[string]string{"/run/secrets/model_api_key": endpoint}
	a, _ := modelSettingsApp(t, legacyFixture, []string{endpoint}, creds)
	wf, raw := getWorkflow(t, a)
	if wf.Scope != "effective" || wf.Format != "legacy" {
		t.Fatalf("unexpected legacy workflow: %+v", wf)
	}
	teaser := findWorkflowDocument(t, wf, "teaser")
	if teaser.Writer.Model != "legacy-writer" || teaser.Writer.Endpoint != endpoint || !teaser.StylePreference || teaser.RewriteLimit != 1 || teaser.AcceptancePolicy != "hold" {
		t.Fatalf("legacy teaser document wrong: %+v", teaser)
	}
	if wf.AdministratorStylePreferences["teaser"] != "Keep teaser short." {
		t.Fatalf("safe style preference missing: %+v", wf.AdministratorStylePreferences)
	}
	correction := findWorkflowStage(t, wf, "operator-correction")
	if !correction.Enabled || !correction.Conditional || !strings.Contains(correction.Condition, "Writing model") || !strings.Contains(correction.Description, "Writing model") {
		t.Fatalf("legacy correction stage did not explain Writing model fallback: %+v", correction)
	}
	if len(correction.Steps) != 1 || !correction.Steps[0].Enabled || correction.Steps[0].Role != "writer" ||
		correction.Steps[0].Route == nil || correction.Steps[0].Route.Model != "legacy-writer" ||
		!strings.Contains(correction.Steps[0].Description, "Writing model") {
		t.Fatalf("legacy correction step shown unavailable or without Writing model route: %+v", correction.Steps)
	}
	for _, forbidden := range []string{"/run/secrets/model_api_key", "model_api_key", "credential_file", "allowed_endpoints"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("legacy workflow leaked %q", forbidden)
		}
	}

	unsafe := strings.Replace(legacyFixture, "Keep teaser short.", "Keep teaser short. "+testClientSecret, 1)
	b, _ := modelSettingsApp(t, unsafe, []string{endpoint}, creds)
	blocked, blockedRaw := getWorkflow(t, b)
	if _, ok := blocked.AdministratorStylePreferences["teaser"]; ok || !slices.Contains(blocked.OmittedStylePreferences, "teaser") {
		t.Fatalf("unsafe style preference was not omitted: %+v", blocked)
	}
	if strings.Contains(blockedRaw, testClientSecret) {
		t.Fatal("unsafe style preference leaked")
	}
}

func TestProcessingPinnedHistoricalRevisionAndUnavailable(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	a, path := modelSettingsApp(t, tierFixture, []string{endpoint}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
	_, oldRev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	effective, _ := getWorkflow(t, a)
	if effective.Revision != oldRev {
		t.Fatalf("initial effective revision %q, want %q", effective.Revision, oldRev)
	}

	updated := strings.ReplaceAll(tierFixture, "standard-old", "standard-new")
	updated = strings.ReplaceAll(updated, "teaser-override", "teaser-new")
	if err = os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	effective, effectiveRaw := getWorkflow(t, a)
	if effective.Revision == oldRev {
		t.Fatal("effective revision did not change")
	}
	if findWorkflowDocument(t, effective, "full").Writer.Model != "standard-new" || findWorkflowDocument(t, effective, "teaser").Writer.Model != "teaser-new" {
		t.Fatalf("updated effective workflow wrong: %+v", effective)
	}
	for _, forbidden := range []string{"synthetic-secret", "CHRONICLER_TEST_KEY", "allowed_endpoints"} {
		if strings.Contains(effectiveRaw, forbidden) {
			t.Fatalf("effective workflow leaked %q", forbidden)
		}
	}

	runID := "synthetic-pinned"
	insertProcessingRun(t, a, Run{
		ID: runID, Campaign: "Synthetic Campaign", CampaignID: "synthetic-campaign", Slot: "Friday", Date: "2026-12-18", Number: 7,
		Status: "held", Reason: "Review the local draft", ModelRevision: oldRev,
		Documents: []Document{{Kind: "full", State: "held", Revision: 2, Used: 1, Max: 3, Findings: []string{"Synthetic hold"}}},
	})
	pinned, pinnedRaw := getProcessing(t, a, "/api/runs/"+runID+"/processing")
	if pinned.Configuration.Status != "available" || pinned.Configuration.Revision != oldRev ||
		pinned.Configuration.CurrentRevision != effective.Revision || pinned.Configuration.MatchesCurrent {
		t.Fatalf("pinned configuration wrong: %+v", pinned.Configuration)
	}
	if pinned.Configuration.Workflow == nil || pinned.Configuration.Workflow.Scope != "run-pinned" ||
		findWorkflowDocument(t, *pinned.Configuration.Workflow, "full").Writer.Model != "standard-old" ||
		findWorkflowDocument(t, *pinned.Configuration.Workflow, "teaser").Writer.Model != "teaser-override" {
		t.Fatalf("historical pinned workflow did not stay on old revision: %+v", pinned.Configuration.Workflow)
	}
	if len(pinned.Run.Documents) != 1 {
		t.Fatalf("document summary missing: %+v", pinned.Run)
	}
	doc := pinned.Run.Documents[0]
	if doc.Kind != "full" || doc.State != "held" || doc.Revision != 2 || doc.UsedRewrites != 1 || doc.MaxRewrites != 3 || !slices.Equal(doc.Findings, []string{"Synthetic hold"}) {
		t.Fatalf("document summary wrong: %+v", doc)
	}
	if len(pinned.Timeline.Events) != 0 {
		t.Fatalf("unexpected timeline events: %+v", pinned.Timeline)
	}
	for _, forbidden := range []string{"synthetic-secret", "CHRONICLER_TEST_KEY", "allowed_endpoints"} {
		if strings.Contains(pinnedRaw, forbidden) {
			t.Fatalf("pinned processing leaked %q", forbidden)
		}
	}

	unknownID := "synthetic-unknown-revision"
	insertProcessingRun(t, a, Run{ID: unknownID, Campaign: "Synthetic Campaign", Date: "2026-12-19", Number: 8, Status: "held", ModelRevision: strings.Repeat("0", 64)})
	unknown, _ := getProcessing(t, a, "/api/runs/"+unknownID+"/processing")
	if unknown.Configuration.Status != "unavailable" || unknown.Configuration.Workflow != nil ||
		!strings.Contains(unknown.Configuration.UnavailableReason, "unavailable") ||
		unknown.Configuration.CurrentRevision != effective.Revision {
		t.Fatalf("unknown pinned revision handling wrong: %+v", unknown.Configuration)
	}

	if w := modelCall(t, a, "GET", "/api/runs/missing-run/processing", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing run status %d", w.Code)
	}

	if err = os.WriteFile(path, []byte("not valid model configuration"), 0600); err != nil {
		t.Fatal(err)
	}
	degraded, _ := getProcessing(t, a, "/api/runs/"+runID+"/processing")
	if !degraded.Configuration.CurrentUnavailable || degraded.Configuration.CurrentRevision != "" ||
		degraded.Configuration.Status != "available" || degraded.Configuration.Workflow == nil ||
		findWorkflowDocument(t, *degraded.Configuration.Workflow, "full").Writer.Model != "standard-old" {
		t.Fatalf("pinned workflow unavailable when current is invalid: %+v", degraded.Configuration)
	}
}

func TestProcessingTimelineRunScopedPaginationAndSafeUnknowns(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	a, _ := modelSettingsApp(t, tierFixture, []string{endpoint}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
	runA, runB := "synthetic-run-a", "synthetic-run-b"
	insertProcessingRun(t, a, Run{ID: runA, Campaign: "Synthetic Campaign", Date: "2026-12-18", Number: 1, Status: "held", Reason: "Review the local draft", ModelRevision: "a", Documents: []Document{{Kind: "full", State: "held", Revision: 2, Used: 1, Max: 3, Findings: []string{"Synthetic hold"}}}})
	insertProcessingRun(t, a, Run{ID: runB, Campaign: "Synthetic Campaign", Date: "2026-12-18", Number: 2, Status: "ready", ModelRevision: "b"})

	legacyRaw, err := json.Marshal(UsageReceipt{
		Role: "writer", Model: "standard-old", Endpoint: "https://private.invalid/secret", PromptVersion: "writer-v1",
		RequestID: "request-private-id", OutputTokens: intPointer(12), HTTPStatus: 200,
		EffectiveModel: "provider-model-1", ElapsedMS: 120, ReasoningEffort: "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	temperature := 0.65
	correlatedRaw, err := json.Marshal(UsageReceipt{
		Role: "reviewer", Model: "premium-old", Endpoint: "https://private.invalid/secret", PromptVersion: "review-v3",
		RequestID: "request-private-id", PromptTokens: intPointer(100), OutputTokens: intPointer(40), TotalTokens: intPointer(140),
		HTTPStatus: 200, EffectiveModel: "provider-model-2", ElapsedMS: 340, ReasoningEffort: "high", Temperature: &temperature,
		Operation: "review", DocumentKind: "full", DocumentRevision: intPointer(3), RewriteAttempt: intPointer(2),
	})
	if err != nil {
		t.Fatal(err)
	}
	a.event(runA, "model usage", string(legacyRaw))
	a.event(runB, "review", "Editorial checks complete; review release separately")
	a.event(runA, "edit rejected", "teaser revision 1 attempt 2: unchanged candidate; prior candidate retained")
	a.event(runA, "attention", "SENSITIVE-TRANSCRIPT-DO-NOT-ECHO")
	a.event(runA, "model usage", string(correlatedRaw))

	unauth := httptest.NewRecorder()
	a.routes().ServeHTTP(unauth, httptest.NewRequest("GET", "/api/runs/"+runA+"/processing", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated processing status %d", unauth.Code)
	}
	for _, path := range []string{
		"/api/runs/" + runA + "/processing?after=-1",
		"/api/runs/" + runA + "/processing?limit=0",
		"/api/runs/" + runA + "/processing?limit=201",
	} {
		if w := modelCall(t, a, "GET", path, ""); w.Code != http.StatusBadRequest {
			t.Fatalf("%s status %d", path, w.Code)
		}
	}

	first, firstRaw := getProcessing(t, a, "/api/runs/"+runA+"/processing?limit=2")
	if len(first.Timeline.Events) != 2 || !first.Timeline.HasMore || !first.Timeline.Truncated || first.Timeline.Limit != 2 || first.Timeline.After != 0 {
		t.Fatalf("first page metadata wrong: %+v", first.Timeline)
	}
	if first.Timeline.NextAfter != first.Timeline.Events[1].Sequence {
		t.Fatalf("next cursor %d, want %d", first.Timeline.NextAfter, first.Timeline.Events[1].Sequence)
	}
	usageEvent := first.Timeline.Events[0]
	if usageEvent.Stage != "model usage" || usageEvent.Category != "usage" || !usageEvent.LegacyReceipt ||
		usageEvent.Operation != "" || usageEvent.DocumentKind != "" || usageEvent.DocumentRevision != nil || usageEvent.RewriteAttempt != nil ||
		usageEvent.PromptVersion != "writer-v1" || usageEvent.Usage == nil {
		t.Fatalf("legacy receipt projection wrong: %+v", usageEvent)
	}
	if usageEvent.Usage.ConfiguredModel != "standard-old" || usageEvent.Usage.ProviderReportedModel != "provider-model-1" ||
		usageEvent.Usage.ReasoningEffort != "medium" || usageEvent.Usage.Temperature != nil || usageEvent.Usage.PromptTokens != nil ||
		usageEvent.Usage.OutputTokens == nil || *usageEvent.Usage.OutputTokens != 12 || usageEvent.Usage.TotalTokens != nil ||
		usageEvent.Usage.HTTPStatus != 200 || usageEvent.Usage.ElapsedMS != 120 {
		t.Fatalf("legacy receipt usage wrong: %+v", usageEvent.Usage)
	}
	if !strings.Contains(usageEvent.Outcome, "later stage diagnostics") || strings.Contains(strings.ToLower(usageEvent.Outcome), "success") {
		t.Fatalf("HTTP 200 receipt implied success: %q", usageEvent.Outcome)
	}
	if !strings.Contains(strings.Join(usageEvent.Unavailable, " "), "older receipt") {
		t.Fatalf("legacy receipt unavailable note missing: %+v", usageEvent.Unavailable)
	}
	rejected := first.Timeline.Events[1]
	if rejected.Stage != "edit rejected" || rejected.Category != "failure" || rejected.DocumentKind != "teaser" ||
		rejected.DocumentRevision == nil || *rejected.DocumentRevision != 1 || rejected.RewriteAttempt == nil || *rejected.RewriteAttempt != 2 ||
		rejected.Detail != "unchanged candidate" || !strings.Contains(rejected.Outcome, "Edit rejected") {
		t.Fatalf("rejected edit projection wrong: %+v", rejected)
	}
	if strings.Contains(firstRaw, `"temperature"`) {
		t.Fatalf("receipt without temperature exposed one: %s", firstRaw)
	}
	for _, leaked := range []string{"private.invalid", "request-private-id", "allowed_endpoints", "synthetic-secret", "CHRONICLER_TEST_KEY"} {
		if strings.Contains(firstRaw, leaked) {
			t.Fatalf("first page leaked %q", leaked)
		}
	}

	secondPath := fmt.Sprintf("/api/runs/%s/processing?after=%d&limit=2", runA, first.Timeline.NextAfter)
	second, secondRaw := getProcessing(t, a, secondPath)
	if len(second.Timeline.Events) != 2 || second.Timeline.HasMore || second.Timeline.Truncated || second.Timeline.NextAfter != 0 || second.Timeline.After != first.Timeline.NextAfter {
		t.Fatalf("second page metadata wrong: %+v", second.Timeline)
	}
	attention := second.Timeline.Events[0]
	if attention.Stage != "attention" || attention.Category != "failure" || attention.Detail != "" ||
		!strings.Contains(attention.Outcome, "Work stopped or held") || !strings.Contains(strings.Join(attention.Unavailable, " "), "not copied") {
		t.Fatalf("attention projection wrong: %+v", attention)
	}
	correlated := second.Timeline.Events[1]
	if correlated.Stage != "model usage" || correlated.LegacyReceipt || correlated.Operation != "review" ||
		correlated.DocumentKind != "full" || correlated.DocumentRevision == nil || *correlated.DocumentRevision != 3 ||
		correlatedAttempt(correlated) != 2 || correlated.PromptVersion != "review-v3" || correlated.Usage == nil {
		t.Fatalf("correlated receipt projection wrong: %+v", correlated)
	}
	if correlated.Usage.ConfiguredModel != "premium-old" || correlated.Usage.ProviderReportedModel != "provider-model-2" ||
		correlated.Usage.ReasoningEffort != "high" || correlated.Usage.Temperature == nil || *correlated.Usage.Temperature != 0.65 || correlated.Usage.PromptTokens == nil || *correlated.Usage.PromptTokens != 100 ||
		correlated.Usage.OutputTokens == nil || *correlated.Usage.OutputTokens != 40 ||
		correlated.Usage.TotalTokens == nil || *correlated.Usage.TotalTokens != 140 ||
		correlated.Usage.HTTPStatus != 200 || correlated.Usage.ElapsedMS != 340 {
		t.Fatalf("correlated usage wrong: %+v", correlated.Usage)
	}
	if !strings.Contains(secondRaw, `"temperature":0.65`) {
		t.Fatalf("receipt temperature missing: %s", secondRaw)
	}
	for _, leaked := range []string{"private.invalid", "request-private-id", "SENSITIVE-TRANSCRIPT-DO-NOT-ECHO", "synthetic-secret", "CHRONICLER_TEST_KEY"} {
		if strings.Contains(secondRaw, leaked) {
			t.Fatalf("second page leaked %q", leaked)
		}
	}

	other, _ := getProcessing(t, a, "/api/runs/"+runB+"/processing")
	if len(other.Timeline.Events) != 1 || other.Timeline.Events[0].Stage != "review" || other.Timeline.Events[0].Outcome != "Editorial checks complete; review release separately" {
		t.Fatalf("second run events wrong: %+v", other.Timeline)
	}
}

func TestProcessingOutlineValidationDiagnosticsSafe(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CHRONICLER_TEST_KEY", "synthetic-secret")
	a, _ := modelSettingsApp(t, tierFixture, []string{endpoint}, map[string]string{"CHRONICLER_TEST_KEY": endpoint})
	runID := "synthetic-run-outline-diagnostics"
	insertProcessingRun(t, a, Run{ID: runID, Campaign: "Synthetic Campaign", Date: "2026-12-18", Number: 1, Status: "held", Reason: "Outline held", ModelRevision: "a"})
	safe := outlineRejectedDetail(2, "citation: unknown citation ID at beat 1")
	a.event(runID, "outline draft", safe)
	a.event(runID, "outline draft", outlineRejectedPrefix+" at attempt 1: PROVIDER_RAW_OUTPUT")
	processing, raw := getProcessing(t, a, "/api/runs/"+runID+"/processing")
	if len(processing.Timeline.Events) != 2 || processing.Timeline.Events[0].Outcome != safe {
		t.Fatalf("safe outline diagnostic not projected: %+v", processing.Timeline.Events)
	}
	if strings.Contains(raw, "PROVIDER_RAW_OUTPUT") || processing.Timeline.Events[1].Outcome == outlineRejectedPrefix+" at attempt 1: PROVIDER_RAW_OUTPUT" {
		t.Fatalf("unsafe outline diagnostic leaked: %s", raw)
	}
}

func correlatedAttempt(event processingEvent) int {
	if event.RewriteAttempt == nil {
		return -1
	}
	return *event.RewriteAttempt
}
