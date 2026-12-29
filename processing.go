// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type workflowLimits struct {
	TimeoutSeconds        int   `json:"timeoutSeconds"`
	MaxResponseBytes      int64 `json:"maxResponseBytes"`
	WholeInputBytes       int   `json:"wholeInputBytes"`
	DefaultMaxRewrites    int   `json:"defaultMaxRewrites"`
	ChronicleContextWords int   `json:"chronicleContextWords"`
}

type workflowRoute struct {
	Endpoint         string   `json:"endpoint,omitempty"`
	Model            string   `json:"model"`
	ReasoningEffort  string   `json:"reasoningEffort,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	MaxTokens        int      `json:"maxTokens"`
	ContextTokens    *int     `json:"contextTokens"`
	PromptCustomized bool     `json:"promptCustomized,omitempty"`
}

type workflowStep struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Role          string         `json:"role,omitempty"`
	Route         *workflowRoute `json:"route,omitempty"`
	PromptVersion string         `json:"promptVersion,omitempty"`
	Enabled       bool           `json:"enabled"`
	Conditional   bool           `json:"conditional,omitempty"`
	Condition     string         `json:"condition,omitempty"`
	Description   string         `json:"description,omitempty"`
}

type workflowEscalation struct {
	FromRewrite         int           `json:"fromRewrite"`
	Route               workflowRoute `json:"route"`
	WriterPromptVersion string        `json:"writerPromptVersion"`
}

type workflowDocument struct {
	Kind                  string               `json:"kind"`
	Label                 string               `json:"label"`
	Required              bool                 `json:"required"`
	Conditional           bool                 `json:"conditional,omitempty"`
	Condition             string               `json:"condition,omitempty"`
	Writer                workflowRoute        `json:"writer"`
	Reviewer              workflowRoute        `json:"reviewer"`
	WriterPromptVersion   string               `json:"writerPromptVersion"`
	ReviewerPromptVersion string               `json:"reviewerPromptVersion"`
	RewriteLimit          int                  `json:"rewriteLimit"`
	AcceptancePolicy      string               `json:"acceptancePolicy"`
	StylePreference       bool                 `json:"stylePreference,omitempty"`
	Escalations           []workflowEscalation `json:"writerEscalations,omitempty"`
}

type workflowStage struct {
	ID          string             `json:"id"`
	Label       string             `json:"label"`
	Order       int                `json:"order"`
	Description string             `json:"description,omitempty"`
	Enabled     bool               `json:"enabled"`
	Conditional bool               `json:"conditional,omitempty"`
	Condition   string             `json:"condition,omitempty"`
	Steps       []workflowStep     `json:"steps,omitempty"`
	Documents   []workflowDocument `json:"documents,omitempty"`
}

type workflowResponse struct {
	Scope                         string            `json:"scope"`
	Revision                      string            `json:"revision"`
	Format                        string            `json:"format"`
	Notice                        string            `json:"notice"`
	UsageNotice                   string            `json:"usageNotice"`
	Limits                        workflowLimits    `json:"limits"`
	Stages                        []workflowStage   `json:"stages"`
	FileOnlyOverrides             []ModelOverride   `json:"fileOnlyOverrides"`
	AdministratorStylePreferences map[string]string `json:"administratorStylePreferences,omitempty"`
	OmittedStylePreferences       []string          `json:"omittedStylePreferences,omitempty"`
}

type processingRun struct {
	ID            string               `json:"id"`
	Campaign      string               `json:"campaign"`
	Number        int                  `json:"number"`
	Date          string               `json:"date"`
	Status        string               `json:"status"`
	Reason        string               `json:"reason"`
	Approved      bool                 `json:"approved"`
	ModelRevision string               `json:"modelRevision"`
	Documents     []processingDocument `json:"documents"`
}

type processingDocument struct {
	Kind         string   `json:"kind"`
	State        string   `json:"state"`
	Revision     int      `json:"revision"`
	UsedRewrites int      `json:"usedRewrites"`
	MaxRewrites  int      `json:"maxRewrites"`
	Findings     []string `json:"findings,omitempty"`
}

type processingConfiguration struct {
	Scope              string            `json:"scope"`
	Revision           string            `json:"revision"`
	CurrentRevision    string            `json:"currentRevision,omitempty"`
	CurrentUnavailable bool              `json:"currentUnavailable,omitempty"`
	MatchesCurrent     bool              `json:"matchesCurrent"`
	Status             string            `json:"status"`
	UnavailableReason  string            `json:"unavailableReason,omitempty"`
	Workflow           *workflowResponse `json:"workflow,omitempty"`
}

type processingUsage struct {
	Role                  string   `json:"role"`
	Operation             string   `json:"operation,omitempty"`
	ConfiguredModel       string   `json:"configuredModel,omitempty"`
	ProviderReportedModel string   `json:"providerReportedModel,omitempty"`
	ReasoningEffort       string   `json:"reasoningEffort,omitempty"`
	Temperature           *float64 `json:"temperature,omitempty"`
	FinishReason          string   `json:"finishReason,omitempty"`
	MaxTokens             int      `json:"maxTokens,omitempty"`
	PromptVersion         string   `json:"promptVersion,omitempty"`
	PromptTokens          *int     `json:"promptTokens"`
	OutputTokens          *int     `json:"outputTokens"`
	TotalTokens           *int     `json:"totalTokens"`
	HTTPStatus            int      `json:"httpStatus,omitempty"`
	ElapsedMS             int64    `json:"elapsedMs"`
	DocumentKind          string   `json:"documentKind,omitempty"`
	DocumentRevision      *int     `json:"documentRevision,omitempty"`
	RewriteAttempt        *int     `json:"rewriteAttempt,omitempty"`
}

type processingEvent struct {
	Sequence         int64            `json:"sequence"`
	At               string           `json:"at"`
	Stage            string           `json:"stage"`
	Category         string           `json:"category"`
	Label            string           `json:"label"`
	Outcome          string           `json:"outcome,omitempty"`
	Detail           string           `json:"detail,omitempty"`
	Operation        string           `json:"operation,omitempty"`
	DocumentKind     string           `json:"documentKind,omitempty"`
	DocumentRevision *int             `json:"documentRevision,omitempty"`
	RewriteAttempt   *int             `json:"rewriteAttempt,omitempty"`
	PromptVersion    string           `json:"promptVersion,omitempty"`
	Usage            *processingUsage `json:"usage,omitempty"`
	Review           *EventReview     `json:"review,omitempty"`
	LegacyReceipt    bool             `json:"legacyReceipt,omitempty"`
	Unavailable      []string         `json:"unavailable,omitempty"`
}

type processingTimeline struct {
	Events    []processingEvent `json:"events"`
	After     int64             `json:"after"`
	Limit     int               `json:"limit"`
	NextAfter int64             `json:"nextAfter,omitempty"`
	HasMore   bool              `json:"hasMore"`
	Truncated bool              `json:"truncated"`
}

type processingResponse struct {
	Run           processingRun           `json:"run"`
	Configuration processingConfiguration `json:"configuration"`
	Timeline      processingTimeline      `json:"timeline"`
}

func routePromptVersion(base string, route ModelRoute) string {
	if route.Prompt != "" {
		return base + fmt.Sprintf("-%x", sha256.Sum256([]byte(route.Prompt)))
	}
	return base
}

func (a *App) workflowEndpoint(endpoint string, secrets []string) string {
	allowed := false
	for _, candidate := range a.cfg.ModelEndpoints {
		if candidate == endpoint {
			allowed = true
			break
		}
	}
	if !allowed {
		return ""
	}
	return safeWorkflowText(endpoint, secrets)
}

func (a *App) workflowRouteFor(route ModelRoute, secrets []string) workflowRoute {
	out := workflowRoute{Endpoint: a.workflowEndpoint(route.Endpoint, secrets), Model: route.Model, ReasoningEffort: route.ReasoningEffort, MaxTokens: route.MaxTokens, PromptCustomized: route.Prompt != ""}
	if route.temperature != nil && validCreativeTemperature(route.temperature) {
		out.Temperature = cloneTemperature(route.temperature)
	}
	if route.ContextTokens > 0 {
		out.ContextTokens = intPointer(route.ContextTokens)
	}
	return out
}

func (a *App) workflowDocumentFor(m *Models, kind string, required, conditional bool, condition string, secrets []string) workflowDocument {
	writer := m.creativeDraftRoute(kind)
	_, reviewer := m.documentRoutes(kind)
	doc := workflowDocument{
		Kind:                  kind,
		Label:                 strings.ToUpper(kind[:1]) + kind[1:],
		Required:              required,
		Conditional:           conditional,
		Condition:             condition,
		Writer:                a.workflowRouteFor(writer, secrets),
		Reviewer:              a.workflowRouteFor(reviewer, secrets),
		WriterPromptVersion:   routePromptVersion(WriterPromptVersion, writer),
		ReviewerPromptVersion: routePromptVersion(ReviewPromptVersion, reviewer),
		RewriteLimit:          m.RewriteLimit(kind),
		AcceptancePolicy:      m.acceptancePolicy(kind),
		StylePreference:       safeWorkflowText(m.documentPrompt(kind), nil) != "",
	}
	for _, step := range m.writerEscalations(kind) {
		doc.Escalations = append(doc.Escalations, workflowEscalation{
			FromRewrite:         step.FromRewrite,
			Route:               a.workflowRouteFor(step.Route, secrets),
			WriterPromptVersion: routePromptVersion(WriterPromptVersion, step.Route),
		})
	}
	return doc
}

func safeWorkflowText(value string, secrets []string) string {
	if value == "" || !utf8.ValidString(value) || len(value) > 4000 {
		return ""
	}
	for _, r := range value {
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			return ""
		}
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(value, secret) {
			return ""
		}
	}
	return value
}

func (a *App) workflowSecrets(m *Models) []string {
	out := []string{a.clientSecret}
	if m != nil {
		for _, route := range m.Routes() {
			if value, err := credential(route); err == nil && len(value) >= 4 {
				out = append(out, value)
			}
		}
	}
	return out
}

func (a *App) workflowResponse(doc *modelDocument, revision, scope, notice string) *workflowResponse {
	m := doc.Models
	resp := &workflowResponse{
		Scope:       scope,
		Revision:    revision,
		Format:      doc.format(),
		Notice:      notice,
		UsageNotice: "Configured workflow only. Model receipts in session processing show what a session actually requested and returned.",
		Limits: workflowLimits{
			TimeoutSeconds:        m.TimeoutSeconds,
			MaxResponseBytes:      m.MaxResponseBytes,
			WholeInputBytes:       m.WholeInputBytes,
			DefaultMaxRewrites:    m.RewriteLimit("full"),
			ChronicleContextWords: m.chronicleContextWords(),
		},
		FileOnlyOverrides: doc.Overrides,
	}
	if resp.FileOnlyOverrides == nil {
		resp.FileOnlyOverrides = []ModelOverride{}
	}
	if doc.Legacy {
		resp.Format = "legacy"
	}
	secrets := a.workflowSecrets(m)
	prefs := preferencesResponse(m, revision, doc.format(), "")
	effectivePrefs := map[string]string{}
	for _, format := range preferenceFormats {
		value := prefs.Preferences[format]
		if value == "" {
			value = prefs.Inherited[format]
		}
		if value == "" {
			continue
		}
		if safe := safeWorkflowText(value, secrets); safe != "" {
			effectivePrefs[format] = safe
		} else {
			resp.OmittedStylePreferences = append(resp.OmittedStylePreferences, format)
		}
	}
	if len(effectivePrefs) > 0 {
		resp.AdministratorStylePreferences = effectivePrefs
	}

	routeStep := func(id, name, role string, route ModelRoute, version string, enabled, conditional bool, condition, description string) workflowStep {
		r := a.workflowRouteFor(route, secrets)
		return workflowStep{ID: id, Name: name, Role: role, Route: &r, PromptVersion: version, Enabled: enabled, Conditional: conditional, Condition: condition, Description: description}
	}
	input := workflowStage{
		ID: "input", Label: "Input", Order: 1, Enabled: true,
		Description: "Recording import, transcript parsing and speaker mapping. No model request.",
		Steps: []workflowStep{{
			ID: "intake", Name: "Recording intake and speaker mapping", Enabled: true,
			Description: "Reads source cues and confirms speaker identities before drafting.",
		}},
	}
	evidence := workflowStage{
		ID: "evidence-research", Label: "Evidence & research", Order: 2, Enabled: true,
		Description: "Extract and check evidence before writing. Whole-session analysis and research selection run only when a verifier route is configured.",
		Steps: []workflowStep{
			routeStep("evidence-extraction", "Evidence window extraction", "evidence", m.Evidence, routePromptVersion(EvidencePromptVersion, m.Evidence), true, false, "", "Extracts facts and cue coverage from numbered dialogue."),
			routeStep("whole-analysis", "Whole-session analyst", "analyst", m.Evidence, routePromptVersion(analysisVersion, m.Evidence), m.Verifier != nil, true, "Whole-session verifier configured", "Builds the verified-session ledger from all cues."),
			routeStep("private-research", "Private scene research selection", "analyst", m.Evidence, routePromptVersion(researchSelectionVersion, m.Evidence), m.Verifier != nil, true, "Whole-session verifier configured and research candidates remain", "Selects or requests targeted private research excerpts; does not write recap content."),
		},
	}
	verify := workflowStage{ID: "verify", Label: "Verification", Order: 3, Enabled: m.Verifier != nil, Conditional: true,
		Condition: "Whole-session verifier route configured"}
	if m.Verifier != nil {
		verify.Steps = []workflowStep{
			routeStep("verify-ledger", "Independent ledger verification", "verifier", *m.Verifier, routePromptVersion(verifierVersion, *m.Verifier), true, false, "", "Checks the analyst ledger against dialogue and controls."),
			routeStep("reconcile-verification", "Global reconciliation", "verifier", *m.Verifier, routePromptVersion(verifierVersion+"-global", *m.Verifier), true, true, "Verification findings need reconciliation", "Reconciles disputed ledger findings before evidence is frozen."),
		}
	} else {
		verify.Condition = "Whole-session verifier not configured; per-window evidence validation still applies"
		verify.Steps = []workflowStep{{ID: "verify-unconfigured", Name: "Whole-session verification", Role: "verifier", Enabled: false, Conditional: true, Condition: "Configured verifier route required", Description: "Not configured; no verifier requests are made."}}
	}
	fullWriter := m.writerRoute("full", 0)
	fullDraftWriter := m.creativeDraftRoute("full")
	_, fullReviewer := m.documentRoutes("full")
	outlineEnabled := m.Verifier != nil
	outline := workflowStage{
		ID: "outline", Label: "Outline", Order: 4, Enabled: outlineEnabled, Conditional: true,
		Condition:   "Whole-session verifier route configured; applies to new whole-session runs only",
		Description: "Builds a citation-backed factual outline from verified evidence, independently reviews it and applies targeted fixes before full recap writing. Configured conditional steps are not retrospective execution evidence for older pinned runs.",
		Steps: []workflowStep{
			routeStep("outline-draft", "Outline draft", "analyst", m.Evidence, routePromptVersion(outlineVersion, m.Evidence), outlineEnabled, true, "Whole-session verifier route configured and no accepted outline exists", "Drafts the factual outline from verified facts and exact citations."),
			routeStep("outline-review", "Outline review", "reviewer", fullReviewer, routePromptVersion(outlineReviewVersion, fullReviewer), outlineEnabled, true, "Outline candidate saved", "Independently checks the outline against verified evidence, dialogue and exact source citations."),
			routeStep("outline-rewrite", "Outline targeted fix", "analyst", m.Evidence, routePromptVersion(outlineVersion, m.Evidence), outlineEnabled, true, "Outline review finds nonmaterial findings and full rewrite budget remains", "Applies targeted outline fixes against review findings, then re-reviews the candidate."),
		},
	}
	if !outlineEnabled {
		outline.Condition = "Whole-session verifier not configured; full writing begins without an outline"
	}
	writing := workflowStage{
		ID: "full-writing", Label: "Full writing, review & rewrites", Order: 5, Enabled: true,
		Description: "Writes the full recap, runs independent review and uses configured rewrite caps and escalations before derivatives.",
		Steps: []workflowStep{
			routeStep("full-writer", "Initial full recap writer", "writer", fullDraftWriter, routePromptVersion(WriterPromptVersion, fullDraftWriter), true, false, "", "Writes the initial full recap using the effective creative drafting route; standard edits and rewrites use the separate standard edit route."),
			routeStep("full-edit-writer", "Standard edit and rewrite writer", "writer", fullWriter, routePromptVersion(WriterPromptVersion, fullWriter), true, true, "Targeted edits, automatic rewrites or retry corrections are requested", "Applies standard targeted edits and rewrites without creative drafting overrides."),
			routeStep("full-reviewer", "Independent full review", "reviewer", fullReviewer, routePromptVersion(ReviewPromptVersion, fullReviewer), true, false, "", "Reviews each candidate against verified evidence and boundaries."),
		},
		Documents: []workflowDocument{a.workflowDocumentFor(m, "full", true, false, "", secrets)},
	}
	compression := workflowStage{
		ID: "compression-comparison", Label: "Compression & comparison", Order: 6, Enabled: true, Conditional: true,
		Condition:   "After an accepted full review when safe shortening is available",
		Description: "Attempts bounded tightening of the reviewed full recap, then independently compares the original and compressed copy.",
		Steps: []workflowStep{
			routeStep("full-compressor", "Full compression writer", "compressor", fullWriter, routePromptVersion(compressorVersion, fullWriter), true, true, "Reviewed full recap has accepted state and safe shortening may be available", "Returns bounded passage or section edits; prior copy stays locked until comparison."),
			routeStep("full-comparison", "Compression comparison", "reviewer", fullReviewer, routePromptVersion(fullComparisonVersion, fullReviewer), true, true, "Compression produced a changed candidate", "Independently decides whether to keep the compressed copy or retain the original."),
		},
	}
	limWriter, limReviewer := m.documentRoutes("limerick")
	limCandidateWriter := m.creativeDraftRoute("limerick")
	derivatives := workflowStage{
		ID: "derivatives", Label: "Derivatives", Order: 7, Enabled: true,
		Description: "Derivatives write from the accepted full backbone. Limerick candidates and limerick selection are separate calls.",
		Steps: []workflowStep{
			routeStep("limerick-candidates", "Limerick candidates", "writer", limCandidateWriter, routePromptVersion(limerickCandidateVersion, limCandidateWriter), true, false, "", "Three separate writer calls with distinct creative angles."),
			routeStep("limerick-selection", "Limerick selection", "reviewer", limReviewer, routePromptVersion(limerickSelectionVersion, limReviewer), true, false, "", "Independently selects one intact eligible candidate; no rewriting."),
			routeStep("limerick-correction-writer", "Limerick correction writer", "writer", limWriter, routePromptVersion(WriterPromptVersion, limWriter), true, true, "Held limerick has repairable findings and rewrites remain", "Attempts targeted limerick edits."),
			routeStep("limerick-comparison", "Limerick correction comparison", "reviewer", limReviewer, routePromptVersion(limerickComparisonVersion, limReviewer), true, true, "Limerick correction changed the candidate", "Independently accepts or declines the correction."),
		},
		Documents: []workflowDocument{
			a.workflowDocumentFor(m, "snarky", true, false, "", secrets),
			a.workflowDocumentFor(m, "limerick", true, false, "", secrets),
			a.workflowDocumentFor(m, "dramatic", false, true, "Session flagged as dramatic", secrets),
			a.workflowDocumentFor(m, "campaign so far", true, false, "", secrets),
			a.workflowDocumentFor(m, "teaser", true, false, "", secrets),
		},
	}
	correction := workflowStage{
		ID: "operator-correction", Label: "Operator correction", Order: 8, Enabled: true, Conditional: true,
		Condition:   "Operator correction directions are supplied",
		Description: "GM-directed rewrites use a dedicated correction route when the pinned configuration provides one; otherwise they use the Writing model and each document's writer route.",
	}
	if m.Correction != nil {
		correction.Condition = "Operator correction directions are supplied and a dedicated correction route is configured"
		correction.Steps = []workflowStep{routeStep("correction-writer", "Directed correction writer", "correction", *m.Correction, routePromptVersion(WriterPromptVersion, *m.Correction), true, true, "Operator correction directions supplied with a rewrite", "Applies GM correction directions without silently discarding verified facts.")}
	} else {
		correction.Condition = "Operator correction directions are supplied; GM-directed rewrites use the Writing model"
		correction.Steps = []workflowStep{routeStep("correction-writing-route", "GM-directed rewrite writer", "writer", m.Writer, routePromptVersion(WriterPromptVersion, m.Writer), true, true, "Operator correction directions supplied with a rewrite", "Uses the Writing model and each document's writer route because no dedicated correction route is configured.")}
	}
	pdfs := workflowStage{
		ID: "pdfs", Label: "PDFs", Order: 9, Enabled: true,
		Description: "On-demand PDF rendering and optional release after explicit approval. No model request is made for PDFs.",
		Steps: []workflowStep{
			{ID: "pdf-render", Name: "Document PDF rendering", Enabled: true, Description: "Renders accepted or reviewable document text locally on request."},
			{ID: "approval-release", Name: "Approval and release", Enabled: true, Conditional: true, Condition: "Explicit operator approval and release where publication is allowed", Description: "Private imports never publish; release receipts show destination outcomes."},
		},
	}
	resp.Stages = []workflowStage{input, evidence, verify, outline, writing, compression, derivatives, correction, pdfs}
	return resp
}

func (a *App) getWorkflowHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, err := a.currentModels()
	if err != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	doc, err := decodeModelTextForConfig(b, a.cfg)
	if err != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	respond(w, a.workflowResponse(doc, rev, "effective", "Effective configuration for new work today. It does not describe what any existing session used."))
}

func (a *App) runEvents(runID string, after int64, limit int) ([]Event, error) {
	rows, err := a.db.Query(`SELECT sequence,run,at,stage,detail FROM events WHERE run=? AND sequence>? ORDER BY sequence LIMIT ?`, runID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var event Event
		if err = rows.Scan(&event.Sequence, &event.Run, &event.At, &event.Stage, &event.Detail); err != nil {
			return nil, err
		}
		if event.Stage == "verdict" {
			var detail verdictDetail
			if json.Unmarshal([]byte(event.Detail), &detail) == nil && detail.Review != nil {
				event.Detail, event.Review = detail.Detail, detail.Review
			}
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

func validEventStage(stage string) bool {
	if stage == "" || len(stage) > 40 {
		return false
	}
	for _, r := range stage {
		if !(r == ' ' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

func safeDiagnostic(value string, secrets []string, max int) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > max || !utf8.ValidString(value) {
		return ""
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(value, secret) {
			return ""
		}
	}
	for _, r := range value {
		if r == '\n' || r == '\r' || r == '\t' {
			return ""
		}
		if unicode.IsControl(r) {
			return ""
		}
	}
	return value
}

func safeKind(value string) string {
	switch strings.TrimSpace(value) {
	case "full", "snarky", "limerick", "dramatic", "campaign so far", "teaser":
		return strings.TrimSpace(value)
	}
	return ""
}

func safeVersion(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 160 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return ""
		}
	}
	return value
}

func safeOperation(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 80 {
		return ""
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(" ._-", r)) {
			return ""
		}
	}
	return value
}

func safeModel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 160 {
		return ""
	}
	for i, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || (i > 0 && strings.ContainsRune("_.:/-", r)) {
			continue
		}
		return ""
	}
	return value
}

func safeCountPtr(value *int, limit int) *int {
	if value == nil || *value < 0 || *value > limit {
		return nil
	}
	return intPointer(*value)
}

func safeTokenPtr(value *int) *int {
	if value == nil || *value < 0 || *value > 1_000_000_000 {
		return nil
	}
	return intPointer(*value)
}

var (
	editRejectedPattern             = regexp.MustCompile(`^([A-Za-z ]{1,32}) revision ([0-9]{1,9}) attempt ([0-9]{1,9}): (.+); prior candidate retained$`)
	reviewFailedPattern             = regexp.MustCompile(`^([A-Za-z ]{1,32}) revision ([0-9]{1,9}) attempt ([0-9]{1,9}): (.+)$`)
	rewritePattern                  = regexp.MustCompile(`^([A-Za-z ]{1,32}): rewrite ([0-9]{1,9}) reserved(?:; prior candidate retained: (.+))?$`)
	retainedVerdictPattern          = regexp.MustCompile(`^(.+); (prior verdict retained|no valid prior verdict): (.+)$`)
	sceneCompressionPattern         = regexp.MustCompile(`^Full revision ([0-9]{1,9}), (passages|scenes): (.+); words before=([0-9]{1,9}) after=([0-9]{1,9}); sections [0-9 \[\]]*$`)
	limerickSelectionPattern        = regexp.MustCompile(`^(requested=([0-9]{1,9}) eligible=([0-9]{1,9}) rejected=([0-9]{1,9}))(?: winner=([0-9]{1,9}); review reserved)?$`)
	limerickAttemptPattern          = regexp.MustCompile(`^writer reserved; attempt ([0-9]{1,9})$`)
	responseDiagnosticPattern       = regexp.MustCompile(`^[A-Za-z ]{1,32}: (invalid_utf8|invalid_json_syntax|unicode_surrogate|schema_mismatch|patch_rejected|comparison_declined|comparison_rejected|selection_rejected)(?: at byte [0-9]{1,9}(?: of normalized JSON)?)?$`)
	evidenceCuesPattern             = regexp.MustCompile(`^Reading evidence cues ([0-9]{1,9})–([0-9]{1,9})$`)
	evidenceExcludedPattern         = regexp.MustCompile(`^(Analyst|Verifier|Reconciliation) excluded ([0-9]{1,9}) optional provisional leads$`)
	evidenceRequestPattern          = regexp.MustCompile(`^(analyst|verifier) request ([0-9]{1,9}) reserved$`)
	analysisCuesPattern             = regexp.MustCompile(`^(Analysis cues|Verified cues) ([0-9]{1,9})–([0-9]{1,9}) saved$`)
	evidenceFailurePattern          = regexp.MustCompile(`^Evidence cues ([0-9]{1,9})–([0-9]{1,9}) attempt ([0-9]{1,9}): (.+)$`)
	analysisFailurePattern          = regexp.MustCompile(`^(analyst|verifier): response rejected by local validation: (.+)$`)
	verdictDetailPattern            = regexp.MustCompile(`^([A-Za-z ]{1,32}): (accepted with warnings|accepted|held|revising|in review|drafting|omitted|reopened|draft)(?: \((accept_with_warnings|warn|advisory)\)| without stylistic rewrite \((accept_with_warnings|warn|advisory)\)| at rewrite cap \((accept_with_warnings|warn|advisory)\)| \(review validation failed (?:twice|three times)\))?(?: after compression comparison)?$`)
	compressionOutcomeSafe          = regexp.MustCompile(`^(writer reserved|unsafe input; prior copy locked|writer interrupted; prior copy locked|edits rejected; prior verdict retained|unsafe result; prior copy locked|no-op; prior verdict retained|independent comparison reserved|unsafe comparison input; prior copy locked|comparison interrupted; prior copy locked|verdict save failed; prior copy locked|original retained: (invalid comparison|prior hold or invalid acceptance|protected or format finding|mechanical check|[a-z_]+)|compressed adopted: (clean|suggestion|minor|major))$`)
	limerickCorrectionSafe          = regexp.MustCompile(`^(writer interrupted; original locked|unsafe comparison input; original locked|independent comparison reserved|comparison interrupted; original locked|correction adopted after independent comparison|retry feedback forwarded to writer)$`)
	limerickComparisonReasonPattern = regexp.MustCompile(`^comparison (declined|inconclusive|adopted): revision ([0-9]{1,9}) attempt ([0-9]{1,9}): (.+)$`)
	draftReservedPattern            = regexp.MustCompile(`^([A-Za-z ]{1,32}): (initial writer reserved|candidate saved, review reserved|corrective review reserved)$`)
	evidenceDiagnosticPattern       = regexp.MustCompile(`^(coverage: (missing cue [0-9]+; expected [0-9]+ entries, actual [0-9]+|expected [0-9]+ entries, actual [0-9]+|unknown or duplicate cue [0-9]+ at index [0-9]+|cue [0-9]+ at index [0-9]+ (must exclude opening recap|outside opening recap candidates)|unknown status for cue [0-9]+ at index [0-9]+)|citation: (fact index [0-9]+ expected at least 1 citation, actual 0|nonexistent cue [0-9]+ at fact index [0-9]+|cue [0-9]+ marked non-evidence at fact index [0-9]+|empty or non-verbatim quote for cue [0-9]+ at fact index [0-9]+|cue [0-9]+ expected at least 1 citation, actual 0)|malformed/schema: (missing facts array|invalid evidence JSON|empty fact at index [0-9]+|invalid model response envelope|invalid model token usage))$`)
	safeFailurePattern              = regexp.MustCompile(`^(timeout: model request failed|timeout: model response unreadable|transport: model request failed|transport: model response unreadable|model refusal|missing content|model response contains error|incomplete response: size limit exceeded|incomplete choice: tool/function call|model request exceeds input size limit|unsafe model output|invalid structured model output|empty evidence window|duplicate or oversized fact citation|invalid provisional lead|invalid provisional cue reference|invalid supplied quote|invalid analysis JSON|invalid research term|invalid verification JSON|invalid reconciliation JSON|missing full dialogue|missing analysis arrays or cues|facts out of cue order|invalid private research selection|invalid verifier correction)$|^model returned HTTP [0-9]{3}$|^incomplete choice: expected 1, actual [0-9]+$|^incomplete finish reason: (length|content_filter|tool_calls|function_call|missing|unknown)$|^fact index [0-9]+ citation [0-9]+ invalid (cue [0-9]+|exact quote at cue [0-9]+)$|^invalid recap range index [0-9]+ \([0-9]+–[0-9]+\)$|^invalid recap cue [0-9]+ in range index [0-9]+$|^invalid verifier (drop|replace) fact index [0-9]+$|^global replace fact index [0-9]+ cites unavailable excerpt at cue [0-9]+$`)
)

func (a *App) projectUsageEvent(event Event, secrets []string) processingEvent {
	out := processingEvent{
		Sequence: event.Sequence, At: event.At, Stage: "model usage", Category: "usage", Label: "Model call receipt",
	}
	var receipt UsageReceipt
	if json.Unmarshal([]byte(event.Detail), &receipt) != nil {
		out.LegacyReceipt = true
		out.Unavailable = []string{"Receipt could not be read", "Configured model, provider-reported model, effort, tokens, duration and prompt version unavailable"}
		out.Outcome = "Unreadable or older receipt"
		return out
	}
	out.Operation = safeOperation(receipt.Operation)
	out.DocumentKind = safeKind(receipt.DocumentKind)
	out.DocumentRevision = safeCountPtr(receipt.DocumentRevision, 1_000_000)
	out.RewriteAttempt = safeCountPtr(receipt.RewriteAttempt, 1_000_000)
	out.PromptVersion = safeVersion(receipt.PromptVersion)
	role := safeVersion(receipt.Role)
	configured := safeModel(receipt.Model)
	provider := safeModel(receipt.EffectiveModel)
	effort := safeVersion(receipt.ReasoningEffort)
	var temperature *float64
	if validCreativeTemperature(receipt.Temperature) && receipt.Temperature != nil {
		temperature = cloneTemperature(receipt.Temperature)
	}
	promptTokens := safeTokenPtr(receipt.PromptTokens)
	outputTokens := safeTokenPtr(receipt.OutputTokens)
	totalTokens := safeTokenPtr(receipt.TotalTokens)
	finishReason := safeFinishReason(receipt.FinishReason)
	if finishReason == "" {
		out.Unavailable = append(out.Unavailable, "Finish reason unavailable or not recognized safely")
	}
	maxTokens := 0
	if receipt.MaxTokens > 0 && receipt.MaxTokens <= 128000 {
		maxTokens = receipt.MaxTokens
	} else if receipt.MaxTokens != 0 {
		out.Unavailable = append(out.Unavailable, "Token limit invalid or unavailable")
	}
	status := receipt.HTTPStatus
	if status < 0 || status > 599 {
		status = 0
	}
	elapsed := receipt.ElapsedMS
	if elapsed < 0 {
		elapsed = 0
	}
	usage := &processingUsage{
		Role:                  role,
		Operation:             out.Operation,
		ConfiguredModel:       configured,
		ProviderReportedModel: provider,
		ReasoningEffort:       effort,
		Temperature:           temperature,
		FinishReason:          finishReason,
		MaxTokens:             maxTokens,
		PromptVersion:         out.PromptVersion,
		PromptTokens:          promptTokens,
		OutputTokens:          outputTokens,
		TotalTokens:           totalTokens,
		HTTPStatus:            status,
		ElapsedMS:             elapsed,
		DocumentKind:          out.DocumentKind,
		DocumentRevision:      out.DocumentRevision,
		RewriteAttempt:        out.RewriteAttempt,
	}
	out.Usage = usage
	// Old receipts remain structurally valid; never infer document fields or success from them.
	if receipt.Operation == "" && receipt.DocumentKind == "" && receipt.DocumentRevision == nil && receipt.RewriteAttempt == nil {
		out.LegacyReceipt = true
		out.Unavailable = append(out.Unavailable, "Operation and document correlation not recorded (older receipt)")
	}
	if receipt.Operation != "" && out.Operation == "" {
		out.Unavailable = append(out.Unavailable, "Operation not recorded safely")
	}
	if receipt.DocumentKind != "" && out.DocumentKind == "" {
		out.Unavailable = append(out.Unavailable, "Document kind not recorded safely")
	}
	if receipt.DocumentRevision != nil && out.DocumentRevision == nil {
		out.Unavailable = append(out.Unavailable, "Document revision invalid or unavailable")
	}
	if receipt.RewriteAttempt != nil && out.RewriteAttempt == nil {
		out.Unavailable = append(out.Unavailable, "Rewrite attempt invalid or unavailable")
	}
	if receipt.PromptVersion != "" && out.PromptVersion == "" {
		out.Unavailable = append(out.Unavailable, "Prompt version not recorded safely")
	}
	if receipt.Role != "" && role == "" {
		out.Unavailable = append(out.Unavailable, "Role not recorded safely")
	}
	if receipt.Model != "" && configured == "" {
		out.Unavailable = append(out.Unavailable, "Configured model not recorded safely")
	}
	if receipt.EffectiveModel != "" && provider == "" {
		out.Unavailable = append(out.Unavailable, "Provider-reported model not recorded safely")
	}
	if receipt.ReasoningEffort != "" && effort == "" {
		out.Unavailable = append(out.Unavailable, "Reasoning effort not recorded safely")
	}
	if (receipt.PromptTokens != nil && promptTokens == nil) || (receipt.OutputTokens != nil && outputTokens == nil) || (receipt.TotalTokens != nil && totalTokens == nil) {
		out.Unavailable = append(out.Unavailable, "Token counts invalid or unavailable")
	}
	if receipt.Model == "" && receipt.EffectiveModel == "" {
		out.Unavailable = append(out.Unavailable, "Model identity unavailable")
	}
	if receipt.HTTPStatus < 0 || receipt.HTTPStatus > 599 {
		out.Unavailable = append(out.Unavailable, "HTTP status invalid or unavailable")
	} else if receipt.HTTPStatus == 0 {
		out.Unavailable = append(out.Unavailable, "HTTP status not recorded")
	}
	if receipt.ElapsedMS < 0 {
		out.Unavailable = append(out.Unavailable, "Duration invalid or unavailable")
	}
	switch {
	case status == 200:
		out.Outcome = "HTTP 200 receipt recorded; later stage diagnostics determine acceptance"
	case status >= 300:
		out.Outcome = fmt.Sprintf("Model request returned HTTP %d; see stage diagnostics", status)
	case status > 0:
		out.Outcome = fmt.Sprintf("HTTP %d receipt recorded; see stage diagnostics", status)
	default:
		out.Outcome = "Receipt recorded; HTTP status unavailable"
	}
	return out
}

func (a *App) projectEvent(event Event, secrets []string) processingEvent {
	stage := event.Stage
	if !validEventStage(stage) {
		return processingEvent{Sequence: event.Sequence, At: event.At, Stage: "event", Category: "unknown", Label: "Unrecognized event", Outcome: "Details unavailable"}
	}
	if stage == "model usage" {
		return a.projectUsageEvent(event, secrets)
	}
	out := processingEvent{Sequence: event.Sequence, At: event.At, Stage: stage, Label: strings.ToUpper(stage[:1]) + stage[1:]}
	if event.Review != nil {
		out.Category = "verdict"
		out.Review = projectReview(event.Review, secrets)
		if out.Review.Kind != "" {
			out.DocumentKind = out.Review.Kind
		}
		if out.Review.Revision > 0 && out.Review.Revision <= 1_000_000 {
			out.DocumentRevision = intPointer(out.Review.Revision)
		}
		if out.Review.Kind == "" || out.Review.State == "" || out.Review.Highest == "" || out.Review.Revision <= 0 || out.Review.Revision > 1_000_000 || len(out.Review.Findings) < len(event.Review.Findings) {
			out.Unavailable = append(out.Unavailable, "Some review metadata was unavailable or not recognized safely")
		}
		if detail, ok := safeVerdictDetail(event.Detail, secrets); ok {
			out.Outcome = detail
			if revision, attempt, ok := limerickComparisonMetaFromDetail(detail); ok {
				out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
			}
		} else {
			out.Outcome = "Verdict checkpoint recorded"
			out.Unavailable = append(out.Unavailable, "Verdict detail unavailable or not recognized safely")
		}
		return out
	}
	detail := event.Detail
	switch stage {
	case "verdict":
		out.Category = "verdict"
		if detail, ok := safeVerdictDetail(detail, secrets); ok {
			out.Outcome = detail
			if revision, attempt, ok := limerickComparisonMetaFromDetail(detail); ok {
				out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
			}
		} else {
			out.Outcome = "Verdict checkpoint recorded"
			out.Unavailable = append(out.Unavailable, "Verdict detail unavailable or not recognized safely")
		}
	case "evidence", "draft", "review", "checkpoint", "outline draft", "outline review", "outline rewrite", "outline ready", "outline held":
		out.Category = "stage"
		recognized := false
		switch {
		case exactSafeStageDetail(detail):
			out.Outcome = detail
			recognized = true
		case safeOutlineRejectedDetail(detail):
			out.Outcome = detail
			recognized = true
		case evidenceCuesPattern.MatchString(detail), analysisCuesPattern.MatchString(detail), evidenceExcludedPattern.MatchString(detail), evidenceRequestPattern.MatchString(detail):
			out.Outcome = detail
			recognized = true
		default:
			if match := draftReservedPattern.FindStringSubmatch(detail); len(match) == 3 {
				kind := safeKind(match[1])
				allowed := stage == "draft" && match[2] == "initial writer reserved" ||
					stage == "review" && (match[2] == "candidate saved, review reserved" || match[2] == "corrective review reserved")
				if kind != "" && allowed {
					out.DocumentKind = kind
					out.Outcome = kind + ": " + match[2]
					recognized = true
				}
			}
		}
		if !recognized {
			out.Outcome = strings.ToUpper(stage[:1]) + stage[1:] + " checkpoint recorded"
			out.Unavailable = append(out.Unavailable, "Checkpoint detail unavailable or not recognized safely")
		}
	case "response diagnostic":
		out.Category = "failure"
		if responseDiagnosticPattern.MatchString(detail) {
			out.Outcome = "Structured response rejected: " + detail
			out.Detail = detail
		} else {
			out.Outcome = "Structured response rejected; diagnostic unavailable"
			out.Unavailable = append(out.Unavailable, "Response diagnostic unavailable or not recognized safely")
		}
	case "attention", "evidence failure", "review failure", "edit rejected":
		out.Category = "failure"
		out.Outcome = "Validation or work stopped this attempt"
		recognized := false
		switch stage {
		case "edit rejected":
			if match := editRejectedPattern.FindStringSubmatch(detail); len(match) == 5 {
				out.DocumentKind = safeKind(match[1])
				if n, err := strconv.Atoi(match[2]); err == nil {
					out.DocumentRevision = intPointer(n)
				}
				if n, err := strconv.Atoi(match[3]); err == nil {
					out.RewriteAttempt = intPointer(n)
				}
				out.Outcome = "Edit rejected by local validation; prior candidate retained"
				if reason, ok := safeReviewReason(match[4], secrets); ok {
					out.Detail = reason
					recognized = true
				}
			}
		case "review failure":
			if match := reviewFailedPattern.FindStringSubmatch(detail); len(match) == 5 {
				out.DocumentKind = safeKind(match[1])
				if n, err := strconv.Atoi(match[2]); err == nil {
					out.DocumentRevision = intPointer(n)
				}
				if n, err := strconv.Atoi(match[3]); err == nil {
					out.RewriteAttempt = intPointer(n)
				}
				out.Outcome = "Independent review rejected by local validation"
				if reason, ok := safeReviewReason(match[4], secrets); ok {
					out.Detail = reason
					recognized = true
				}
			}
		case "evidence failure":
			if match := evidenceFailurePattern.FindStringSubmatch(detail); len(match) == 5 {
				out.Outcome = fmt.Sprintf("Evidence cues %s–%s attempt %s did not succeed", match[1], match[2], match[3])
				if reason, ok := safeReviewReason(match[4], secrets); ok {
					out.Detail = reason
					recognized = true
				}
			} else if match := analysisFailurePattern.FindStringSubmatch(detail); len(match) == 3 {
				role := "Analyst"
				if match[1] == "verifier" {
					role = "Verifier"
				}
				out.Outcome = role + " response rejected by local validation"
				if reason, ok := safeReviewReason(match[2], secrets); ok {
					out.Detail = reason
					recognized = true
				}
			}
		case "attention":
			out.Outcome = "Work stopped or held; see session status and hold details"
			out.Unavailable = append(out.Unavailable, "Free-form attention detail is not copied into the processing timeline")
			recognized = true
		}
		if !recognized {
			out.Outcome = "Validation or work stopped this attempt; diagnostic unavailable"
			out.Unavailable = append(out.Unavailable, "Failure detail unavailable or not recognized safely")
		}
	case "rewrite":
		out.Category = "stage"
		out.Outcome = "Rewrite checkpoint recorded"
		if match := rewritePattern.FindStringSubmatch(detail); len(match) == 4 {
			out.DocumentKind = safeKind(match[1])
			if n, err := strconv.Atoi(match[2]); err == nil {
				out.RewriteAttempt = intPointer(n)
			}
			allowed := out.DocumentKind != ""
			if match[3] != "" {
				if reason, ok := safeReviewReason(match[3], secrets); ok {
					out.Detail = reason
					out.Outcome = "Rewrite reserved; prior candidate retained"
				} else {
					allowed = false
					out.Unavailable = append(out.Unavailable, "Retained-candidate diagnostic unavailable or not recognized safely")
				}
			}
			if out.DocumentKind != "" && allowed {
				if out.Outcome == "Rewrite checkpoint recorded" {
					out.Outcome = "Rewrite reserved"
				}
			} else {
				out.Outcome = "Rewrite checkpoint recorded"
				out.Unavailable = append(out.Unavailable, "Rewrite document kind or detail unavailable or not recognized safely")
			}
		} else {
			out.Unavailable = append(out.Unavailable, "Rewrite detail unavailable or not recognized safely")
		}
	case "scene compression":
		out.Category = "stage"
		out.DocumentKind = "full"
		out.Outcome = "Compression checkpoint recorded"
		if match := sceneCompressionPattern.FindStringSubmatch(detail); len(match) == 6 {
			if n, err := strconv.Atoi(match[1]); err == nil {
				out.DocumentRevision = intPointer(n)
			}
			outcome := strings.TrimSpace(match[3])
			if compressionOutcomeSafe.MatchString(outcome) && len(outcome) <= 120 {
				out.Outcome = "Compression " + match[2] + ": " + outcome
			} else {
				out.Unavailable = append(out.Unavailable, "Compression outcome unavailable or not recognized safely")
			}
		} else {
			out.Unavailable = append(out.Unavailable, "Compression detail unavailable or not recognized safely")
		}
	case "limerick selection":
		out.Category = "stage"
		out.DocumentKind = "limerick"
		if match := limerickSelectionPattern.FindStringSubmatch(detail); len(match) == 6 {
			out.Outcome = fmt.Sprintf("Candidates %s", match[1])
			if match[5] != "" {
				out.Outcome += "; selected candidate " + match[5] + "; review reserved"
			}
		} else {
			out.Outcome = "Limerick selection checkpoint recorded"
			out.Unavailable = append(out.Unavailable, "Limerick selection detail unavailable or not recognized safely")
		}
	case "limerick correction":
		out.Category = "stage"
		out.DocumentKind = "limerick"
		switch {
		case limerickCorrectionSafe.MatchString(detail):
			if detail == "correction adopted after independent comparison" {
				out.Outcome = "Correction adopted after independent comparison"
			} else if detail == limerickRetryForwarded {
				out.Outcome = "Retry feedback forwarded to writer"
			} else {
				out.Outcome = detail
			}
		case limerickAttemptPattern.MatchString(detail):
			match := limerickAttemptPattern.FindStringSubmatch(detail)
			if n, err := strconv.Atoi(match[1]); err == nil {
				out.RewriteAttempt = intPointer(n)
				out.Outcome = "Writer correction reserved"
			}
		case strings.HasSuffix(detail, "; original verdict retained"):
			base := strings.TrimSuffix(detail, "; original verdict retained")
			if reason, ok := safeReviewReason(base, secrets); ok {
				out.Outcome = "Original verdict retained: " + reason
				if revision, attempt, ok := parseLimerickComparisonReason(reason); ok {
					out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
				}
			} else if kind, revision, attempt, ok := parseLimerickComparisonHeader(base); ok {
				out.Outcome = fmt.Sprintf("Original verdict retained: comparison %s: revision %d attempt %d", kind, revision, attempt)
				out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
				out.Unavailable = append(out.Unavailable, "Concrete retained-verdict reason unavailable or not recognized safely")
			} else {
				out.Outcome = "Original verdict retained; diagnostic unavailable"
				out.Unavailable = append(out.Unavailable, "Retained-verdict diagnostic unavailable or not recognized safely")
			}
		case strings.HasPrefix(detail, "comparison adopted:"):
			if reason, ok := safeReviewReason(detail, secrets); ok {
				out.Outcome = "Correction adopted after independent comparison: " + reason
				if revision, attempt, ok := parseLimerickComparisonReason(reason); ok {
					out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
				}
			} else if _, revision, attempt, ok := parseLimerickComparisonHeader(detail); ok {
				out.Outcome = fmt.Sprintf("Correction adopted after independent comparison: comparison adopted: revision %d attempt %d", revision, attempt)
				out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
				out.Unavailable = append(out.Unavailable, "Adopted comparison concrete reason unavailable or not recognized safely")
			} else {
				out.Outcome = "Limerick correction checkpoint recorded"
				out.Unavailable = append(out.Unavailable, "Limerick correction detail unavailable or not recognized safely")
			}
		case limerickComparisonReasonPattern.MatchString(detail):
			if reason, ok := safeReviewReason(detail, secrets); ok {
				out.Outcome = "Comparison diagnostic: " + reason
				if revision, attempt, ok := parseLimerickComparisonReason(reason); ok {
					out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
				}
			} else if kind, revision, attempt, ok := parseLimerickComparisonHeader(detail); ok {
				out.Outcome = fmt.Sprintf("Comparison diagnostic: comparison %s: revision %d attempt %d", kind, revision, attempt)
				out.DocumentRevision, out.RewriteAttempt = intPointer(revision), intPointer(attempt)
				out.Unavailable = append(out.Unavailable, "Concrete comparison reason unavailable or not recognized safely")
			}
		default:
			out.Outcome = "Limerick correction checkpoint recorded"
			out.Unavailable = append(out.Unavailable, "Limerick correction detail unavailable or not recognized safely")
		}
	default:
		out.Category = "stage"
		out.Outcome = "Checkpoint recorded; technical detail not shown"
		out.Unavailable = append(out.Unavailable, "Stage detail is unavailable or not recognized safely")
	}
	if out.Outcome == "" {
		out.Outcome = "Diagnostic unavailable"
		out.Unavailable = append(out.Unavailable, "Stage outcome could not be validated safely")
	}
	return out
}

func projectReview(review *EventReview, secrets []string) *EventReview {
	if review == nil {
		return nil
	}
	out := &EventReview{Kind: safeKind(review.Kind), State: safeDocumentState(review.State), Highest: safeHighest(review.Highest), Findings: []EventFinding{}}
	if review.Revision >= 0 && review.Revision <= 1_000_000 {
		out.Revision = review.Revision
	}
	for _, finding := range review.Findings {
		severity := safeFindingSeverity(finding.Severity)
		code := safeFindingCode(finding.Code)
		description := safeDiagnostic(finding.Description, secrets, 240)
		if severity == "" || code == "" || description == "" {
			continue
		}
		out.Findings = append(out.Findings, EventFinding{Severity: severity, Code: code, Description: description})
	}
	return out
}

func safeDocumentState(value string) string {
	switch value = strings.TrimSpace(value); value {
	case "drafting", "revising", "in review", "held", "accepted", "accepted with warnings", "omitted", "reopened", "draft":
		return value
	}
	return ""
}

func safeHighest(value string) string {
	switch value = strings.TrimSpace(value); value {
	case "clean", "suggestion", "minor", "major":
		return value
	}
	return ""
}

func safeFindingSeverity(value string) string {
	switch value = strings.TrimSpace(value); value {
	case "suggestion", "minor", "major":
		return value
	}
	return ""
}

func safeFindingCode(value string) string {
	switch value = strings.TrimSpace(value); value {
	case "fact", "omission", "writing", "voice", "format", "spelling", "punctuation", "grammar", "formatting", "style",
		"privacy", "spoiler", "boundary", "safety", "personal_info", "secret", "mechanical",
		"accuracy", "agency", "causality", "editorial":
		return value
	}
	return ""
}

func safeVerdictDetail(detail string, secrets []string) (string, bool) {
	if detail == "" || len(detail) > 400 || safeDiagnostic(detail, secrets, 400) == "" {
		return "", false
	}
	base, suffix := detail, ""
	if match := retainedVerdictPattern.FindStringSubmatch(detail); len(match) == 4 {
		base = match[1]
		reason, ok := safeReviewReason(match[3], secrets)
		if !ok {
			return "", false
		}
		suffix = "; " + match[2] + ": " + reason
	}
	match := verdictDetailPattern.FindStringSubmatch(base)
	if len(match) == 0 || safeKind(match[1]) == "" {
		return "", false
	}
	return base + suffix, true
}

func exactSafeStageDetail(detail string) bool {
	switch detail {
	case "Outline draft reserved", "Outline corrective draft reserved", "Outline candidate saved", "Outline review reserved", "Outline corrective review reserved", "Outline review saved", "Outline rewrite reserved", "Outline corrective rewrite reserved", "Outline response rejected by local validation", "Outline accepted", "Outline accepted with warnings", "Outline held", "Outline request stopped before dispatch":
		return true
	}
	switch detail {
	case "Evidence window saved", "All cues covered and evidence frozen", "All cues covered; verified analysis frozen", "Evidence checkpoint saved", "Evidence reservation could not be saved",
		"Research pinned; whole analysis prepared", "Private research selection saved", "Private research fixed for independent verification",
		"Private research checkpoint saved; explicitly generate to continue",
		"Verified analysis saved; explicitly generate to continue with drafting",
		"Editorial checks complete; review release separately", "Editorial work remains; review or continue generation",
		"Recorded speakers matched against frozen Scheduler roster; ready to draft",
		"Recorded speakers matched; automatic editorial work started",
		"Automatic release approved: all independent reviews clean":
		return true
	}
	return false
}

func parseLimerickComparisonHeader(value string) (string, int, int, bool) {
	match := limerickComparisonReasonPattern.FindStringSubmatch(value)
	if len(match) != 5 {
		return "", 0, 0, false
	}
	revision, revisionErr := strconv.Atoi(match[2])
	attempt, attemptErr := strconv.Atoi(match[3])
	if revisionErr != nil || attemptErr != nil || revision < 1 || attempt < 1 {
		return "", 0, 0, false
	}
	return match[1], revision, attempt, true
}

func limerickPositiveNumber(value string) bool {
	n, err := strconv.Atoi(value)
	return err == nil && n > 0 && n <= 1_000_000_000
}

func limerickComparisonItemSafe(item string) bool {
	category, reason, hasReason := strings.Cut(item, ": ")
	if hasReason && !limerickConcreteSafe(reason) {
		return false
	}
	switch category {
	case "all original issues mistaken (no actual fix)", "additional items omitted", "no usable assessment":
		return true
	}
	if rest, ok := strings.CutPrefix(category, "issue "); ok {
		fields := strings.Fields(rest)
		if len(fields) < 2 || !limerickPositiveNumber(fields[0]) {
			return false
		}
		switch fields[1] {
		case "fixed", "mistaken", "uncertain":
			return len(fields) == 2
		case "still":
			if len(fields) == 3 {
				return fields[2] == "present"
			}
			return len(fields) == 6 && fields[2] == "present" && fields[3] == "in" && fields[4] == "stanza" && limerickPositiveNumber(fields[5])
		}
		return false
	}
	if rest, ok := strings.CutPrefix(category, "regression in stanza "); ok {
		fields := strings.Fields(rest)
		if len(fields) != 2 || !limerickPositiveNumber(fields[0]) || !strings.HasPrefix(fields[1], "(") || !strings.HasSuffix(fields[1], ")") {
			return false
		}
		code := FindingCode(strings.TrimSuffix(strings.TrimPrefix(fields[1], "("), ")"))
		return limerickRegressionCodeAllowed(code) && !(protectedFinding(code) && hasReason)
	}
	return false
}

func parseLimerickComparisonReason(value string) (int, int, bool) {
	_, revision, attempt, ok := parseLimerickComparisonHeader(value)
	if !ok {
		return 0, 0, false
	}
	match := limerickComparisonReasonPattern.FindStringSubmatch(value)
	detail := match[4]
	if len(detail) > 177 || !limerickConcreteSafe(detail) {
		return 0, 0, false
	}
	for _, item := range strings.Split(detail, "; ") {
		if !limerickComparisonItemSafe(item) {
			return 0, 0, false
		}
	}
	return revision, attempt, true
}

func limerickComparisonMetaFromDetail(detail string) (int, int, bool) {
	const marker = "; prior verdict retained: "
	if _, reason, ok := strings.Cut(detail, marker); ok {
		return parseLimerickComparisonReason(reason)
	}
	return 0, 0, false
}

func safeReviewReason(value string, secrets []string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 240 || safeDiagnostic(value, secrets, 240) == "" {
		return "", false
	}
	if _, _, ok := parseLimerickComparisonReason(value); ok {
		return value, true
	}
	// Reuse the runtime review correction allowlist so only safe, known
	// diagnostics from stored rejection events are projected.
	if reviewCorrection(value) == value {
		return value, true
	}
	// Edit rejection reasons are fixed local messages.
	switch value {
	case "unchanged candidate", "invalid writer edits JSON syntax or encoding", "invalid writer edits JSON contract", "invalid original draft encoding",
		"incomplete writer edit", "writer edit anchor unmatched", "writer edit anchor ambiguous", "writer edit splits line ending",
		"invalid compression passage", "limerick edits must replace one whole five-line stanza with one five-line stanza",
		"invalid limerick original format", "missing limerick stanza number", "limerick stanza number out of range",
		"duplicate limerick stanza edit", "limerick edits require exactly five nonempty plain lines per stanza", "invalid limerick edit line",
		"overlapping writer edits", "writer edits replace entire multi-paragraph draft", "writer edits exceed document size limit",
		"writer edits empty document", "compression must shorten prose without changing structure",
		"invalid scene replacements", "unauthorized or duplicate scene replacement", "scene replacement must be shorter, nonblank prose",
		"scene replacements exceed document size limit", "writer edit does not preserve limerick format",
		"invalid comparison", "comparison declined", "comparison did not clear correction", "invalid selection":
		return value, true
	}
	if safeFailurePattern.MatchString(value) {
		return value, true
	}
	// Evidence validation diagnostics are generated from fixed templates and indices only.
	if evidenceDiagnosticPattern.MatchString(value) {
		return value, true
	}
	return "", false
}

func (a *App) processingHTTP(w http.ResponseWriter, r *http.Request) {
	after := int64(0)
	limit := 100
	var err error
	if value := r.URL.Query().Get("after"); value != "" {
		after, err = strconv.ParseInt(value, 10, 64)
		if err != nil || after < 0 {
			problem(w, 400, "Invalid event cursor")
			return
		}
	}
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 200 {
			problem(w, 400, "Invalid event limit")
			return
		}
	}
	id := r.PathValue("id")
	a.mu.Lock()
	run, loadErr := a.load(id)
	if loadErr != nil {
		a.mu.Unlock()
		problem(w, 404, "Run not found")
		return
	}
	summary := processingRun{
		ID: run.ID, Campaign: run.Campaign, Number: run.Number, Date: run.Date,
		Status: run.Status, Reason: run.Reason, Approved: run.Approved, ModelRevision: run.ModelRevision,
		Documents: []processingDocument{},
	}
	for _, doc := range run.Documents {
		item := processingDocument{Kind: doc.Kind, State: doc.State, Revision: doc.Revision, UsedRewrites: doc.Used, MaxRewrites: doc.Max}
		item.Findings = append(item.Findings, doc.Findings...)
		summary.Documents = append(summary.Documents, item)
	}
	config := processingConfiguration{Scope: "run-pinned", Revision: run.ModelRevision, Status: "available"}
	var currentRev string
	var currentModel *Models
	if b, rev, currentErr := a.currentModels(); currentErr == nil {
		currentRev = rev
		config.CurrentRevision = rev
		if currentDoc, decodeErr := decodeModelTextForConfig(b, a.cfg); decodeErr == nil {
			currentModel = currentDoc.Models
		}
	} else {
		config.CurrentUnavailable = true
	}
	var pinnedModel *Models
	if run.ModelRevision == "" {
		config.Status = "unavailable"
		config.UnavailableReason = "Model revision was not recorded for this session."
	} else if doc, pinnedErr := a.pinnedModelDocument(run); pinnedErr != nil {
		config.Status = "unavailable"
		switch {
		case strings.Contains(pinnedErr.Error(), "changed"):
			config.UnavailableReason = "Stored pinned model revision failed integrity validation."
		case strings.Contains(pinnedErr.Error(), "unavailable"):
			config.UnavailableReason = "Pinned model revision is unavailable in stored model history."
		default:
			config.UnavailableReason = "Pinned model configuration could not be decoded or validated safely."
		}
	} else {
		pinnedModel = doc.Models
		config.MatchesCurrent = currentRev != "" && currentRev == run.ModelRevision
		config.Workflow = a.workflowResponse(doc, run.ModelRevision, "run-pinned", "Model configuration pinned to this session. It may differ from the effective configuration for new work today.")
	}
	a.mu.Unlock()

	events, eventErr := a.runEvents(id, after, limit+1)
	if eventErr != nil {
		problem(w, 500, "Processing events unavailable")
		return
	}
	hasMore := len(events) > limit
	if hasMore {
		events = events[:limit]
	}
	secrets := a.workflowSecrets(pinnedModel)
	if currentModel != nil {
		secrets = append(secrets, a.workflowSecrets(currentModel)...)
	}
	timeline := processingTimeline{Events: []processingEvent{}, After: after, Limit: limit, HasMore: hasMore, Truncated: hasMore}
	for _, event := range events {
		projected := a.projectEvent(event, secrets)
		timeline.Events = append(timeline.Events, projected)
	}
	if hasMore && len(timeline.Events) > 0 {
		timeline.NextAfter = timeline.Events[len(timeline.Events)-1].Sequence
	}
	respond(w, processingResponse{Run: summary, Configuration: config, Timeline: timeline})
}
