// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// The canonical format exposes exactly two editable role bindings. Optional
// route tables below them are file-only compatibility exceptions for existing
// installations and are never edited through the two-row UI.
type RoleBinding struct {
	Connection      string `toml:"connection,omitempty"`
	Model           string `toml:"model"`
	ReasoningEffort string `toml:"reasoning_effort,omitempty"`
	MaxTokens       int    `toml:"max_tokens,omitempty"`
	ContextTokens   int    `toml:"context_tokens,omitempty"`
	// Historical prompt preservation during migration.
	Prompt string `toml:"prompt,omitempty"`
	// Historical credential binding preservation during migration. Empty means
	// bind the deterministic authorized credential for Connection.
	CredentialEnv  string `toml:"credential_env,omitempty"`
	CredentialFile string `toml:"credential_file,omitempty"`
}

type RoleModelSet struct {
	Writing        RoleBinding `toml:"writing"`
	AnalysisReview RoleBinding `toml:"analysis_review"`
}

type RoleConfig struct {
	NineRouterBypassEndpoints []string                `toml:"nine_router_bypass_endpoints,omitempty"`
	TimeoutSeconds            int                     `toml:"timeout_seconds"`
	MaxResponseBytes          int64                   `toml:"max_response_bytes"`
	MaxRewrites               *int                    `toml:"max_rewrites,omitempty"`
	WholeInputBytes           int                     `toml:"whole_input_bytes,omitempty"`
	ChronicleContextWords     *int                    `toml:"chronicle_context_words,omitempty"`
	InitializeChronicle       bool                    `toml:"initialize_chronicle,omitempty"`
	Models                    RoleModelSet            `toml:"models"`
	Evidence                  *RouteOverride          `toml:"evidence,omitempty"`
	Verifier                  *RouteOverride          `toml:"verifier,omitempty"`
	LegacyPlanner             *ModelRoute             `toml:"planner,omitempty"`
	Writer                    *RouteOverride          `toml:"writer,omitempty"`
	Reviewer                  *RouteOverride          `toml:"reviewer,omitempty"`
	Documents                 map[string]TierDocument `toml:"documents,omitempty"`
}

func hasRoleConfig(data []byte) (bool, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return false, err
	}
	_, models := raw["models"]
	return models, nil
}

func decodeRoleConfig(data []byte) (*RoleConfig, error) {
	var rc RoleConfig
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&rc); err != nil {
		return nil, errors.New("invalid model configuration TOML")
	}
	return &rc, nil
}

func encodeRoleConfig(rc *RoleConfig) ([]byte, error) {
	return toml.Marshal(rc)
}

func (d *modelDocument) format() string {
	switch {
	case d == nil:
		return ""
	case d.Role != nil:
		return "models"
	case d.Tier != nil:
		return "tiers"
	default:
		return "legacy"
	}
}

func resolveRoleBinding(rb RoleBinding, c Config, install bool) (ModelRoute, error) {
	if !validEndpoint(rb.Connection) || strings.TrimSpace(rb.Connection) != rb.Connection {
		return ModelRoute{}, errors.New("invalid model connection endpoint")
	}
	if strings.TrimSpace(rb.Model) == "" || rb.Model != strings.TrimSpace(rb.Model) {
		return ModelRoute{}, errors.New("invalid model route, credential reference or endpoint not allowlisted")
	}
	switch rb.ReasoningEffort {
	case "", "low", "medium", "high":
	default:
		return ModelRoute{}, errors.New("invalid reasoning effort")
	}
	maxTokens, contextTokens := rb.MaxTokens, rb.ContextTokens
	if maxTokens == 0 {
		maxTokens = 16000
	}
	if maxTokens < 1 || maxTokens > 128000 || contextTokens < 0 || (contextTokens != 0 && contextTokens <= maxTokens+1024) {
		return ModelRoute{}, errors.New("invalid model route, credential reference or endpoint not allowlisted")
	}
	var env, file string
	if rb.CredentialEnv != "" || rb.CredentialFile != "" {
		ref := rb.CredentialEnv
		if rb.CredentialFile != "" {
			ref = rb.CredentialFile
		}
		validRef := (rb.CredentialEnv != "" && rb.CredentialFile == "" && credentialName.MatchString(rb.CredentialEnv)) ||
			(rb.CredentialEnv == "" && validSecretPath(rb.CredentialFile))
		if !validRef {
			return ModelRoute{}, errors.New("invalid model route, credential reference or endpoint not allowlisted")
		}
		if install {
			ok := false
			for _, endpoint := range c.ModelEndpoints {
				if endpoint == rb.Connection {
					ok = true
					break
				}
			}
			if !ok {
				return ModelRoute{}, errors.New("Model endpoint is not in installation allowlist")
			}
			if c.ModelCredentials[ref] != rb.Connection {
				return ModelRoute{}, errors.New("Credential reference not authorized for model endpoint")
			}
		}
		env, file = rb.CredentialEnv, rb.CredentialFile
	} else {
		var err error
		env, file, err = bindTierCredential(c, rb.Connection, install)
		if err != nil {
			return ModelRoute{}, err
		}
	}
	return ModelRoute{Endpoint: rb.Connection, Model: rb.Model, CredentialEnv: env, CredentialFile: file,
		MaxTokens: maxTokens, ContextTokens: contextTokens, ReasoningEffort: rb.ReasoningEffort, Prompt: rb.Prompt}, nil
}

func resolveRoleConfig(rc *RoleConfig, c Config, install bool) (*Models, []ModelRoute, error) {
	writingBase, err := resolveRoleBinding(rc.Models.Writing, c, install)
	if err != nil {
		return nil, nil, err
	}
	analysisBase, err := resolveRoleBinding(rc.Models.AnalysisReview, c, install)
	if err != nil {
		return nil, nil, err
	}
	bases := []ModelRoute{writingBase, analysisBase}
	m := &Models{
		ChronicleContextWords:     rc.ChronicleContextWords,
		InitializeChronicle:       rc.InitializeChronicle,
		NineRouterBypassEndpoints: append([]string{}, rc.NineRouterBypassEndpoints...),
		TimeoutSeconds:            rc.TimeoutSeconds,
		MaxResponseBytes:          rc.MaxResponseBytes,
		MaxRewrites:               rc.MaxRewrites,
		WholeInputBytes:           rc.WholeInputBytes,
		LegacyPlanner:             rc.LegacyPlanner,
		Documents:                 map[string]DocumentModels{},
	}
	if m.Writer, err = applyRouteOverride(writingBase, rc.Writer, c, install); err != nil {
		return nil, nil, err
	}
	if m.Evidence, err = applyRouteOverride(analysisBase, rc.Evidence, c, install); err != nil {
		return nil, nil, err
	}
	if m.Reviewer, err = applyRouteOverride(analysisBase, rc.Reviewer, c, install); err != nil {
		return nil, nil, err
	}
	if rc.Verifier != nil {
		r, err := applyRouteOverride(writingBase, rc.Verifier, c, install)
		if err != nil {
			return nil, nil, err
		}
		m.Verifier = &r
	}
	// The canonical format has no dedicated correction stage: GM-directed
	// rewrites use the normal per-document writer routes.
	m.Correction = nil
	for kind, td := range rc.Documents {
		dm := DocumentModels{MaxRewrites: td.MaxRewrites, AcceptancePolicy: td.AcceptancePolicy, Prompt: td.Prompt}
		baseWriter, baseReviewer := m.Writer, m.Reviewer
		if cat := category(kind); cat != kind {
			if cov := rc.Documents[cat].Writer; cov != nil {
				if baseWriter, err = applyRouteOverride(baseWriter, cov, c, install); err != nil {
					return nil, nil, err
				}
			}
			if cov := rc.Documents[cat].Reviewer; cov != nil {
				if baseReviewer, err = applyRouteOverride(baseReviewer, cov, c, install); err != nil {
					return nil, nil, err
				}
			}
		}
		docWriter := baseWriter
		if td.Writer != nil {
			if docWriter, err = applyRouteOverride(baseWriter, td.Writer, c, install); err != nil {
				return nil, nil, err
			}
			r := docWriter
			dm.Writer = &r
		}
		if td.Reviewer != nil {
			docReviewer, err := applyRouteOverride(baseReviewer, td.Reviewer, c, install)
			if err != nil {
				return nil, nil, err
			}
			r := docReviewer
			dm.Reviewer = &r
		}
		for _, step := range td.WriterEscalation {
			route, err := applyRouteOverride(docWriter, &step.Route, c, install)
			if err != nil {
				return nil, nil, err
			}
			dm.WriterEscalation = append(dm.WriterEscalation, WriterEscalation{FromRewrite: step.FromRewrite, Route: route})
		}
		m.Documents[kind] = dm
	}
	allowedBindings := map[string]bool{
		routeBindingKey(writingBase):  true,
		routeBindingKey(analysisBase): true,
	}
	for _, r := range m.Routes() {
		if !allowedBindings[routeBindingKey(r)] {
			return nil, nil, errors.New("model route exception must use the Writing or Analysis & review connection and credential binding")
		}
	}
	allowed := map[string]bool{}
	for _, r := range bases {
		allowed[r.Endpoint] = true
	}
	for _, r := range m.Routes() {
		allowed[r.Endpoint] = true
	}
	for endpoint := range allowed {
		m.AllowedEndpoints = append(m.AllowedEndpoints, endpoint)
	}
	sort.Strings(m.AllowedEndpoints)
	if err := m.Validate(); err != nil {
		return nil, nil, err
	}
	if install {
		for _, r := range m.Routes() {
			ok := false
			for _, endpoint := range c.ModelEndpoints {
				if endpoint == r.Endpoint {
					ok = true
					break
				}
			}
			if !ok {
				return nil, nil, errors.New("Model endpoint not in installation allowlist")
			}
			if c.ModelCredentials[routeCredentialRef(r)] != r.Endpoint {
				return nil, nil, errors.New("Credential reference not authorized for model endpoint")
			}
		}
	}
	return m, bases, nil
}

func roleOverrides(rc *RoleConfig) []ModelOverride {
	if rc == nil {
		return nil
	}
	fields := func(ov *RouteOverride) []string {
		if ov == nil {
			return nil
		}
		var out []string
		if ov.Endpoint != nil {
			out = append(out, "endpoint")
		}
		if ov.CredentialEnv != nil || ov.CredentialFile != nil {
			out = append(out, "credential")
		}
		if ov.Model != nil {
			out = append(out, "model")
		}
		if ov.ReasoningEffort != nil {
			out = append(out, "reasoning_effort")
		}
		if ov.MaxTokens != nil {
			out = append(out, "max_tokens")
		}
		if ov.ContextTokens != nil {
			out = append(out, "context_tokens")
		}
		if ov.Prompt != nil {
			out = append(out, "prompt")
		}
		return out
	}
	var out []ModelOverride
	add := func(scope, role string, ov *RouteOverride) {
		if f := fields(ov); len(f) > 0 {
			out = append(out, ModelOverride{Scope: scope, Tier: role, Fields: f})
		}
	}
	add("evidence", "analysis review", rc.Evidence)
	add("writer", "writing", rc.Writer)
	add("reviewer", "analysis review", rc.Reviewer)
	add("verifier", "writing", rc.Verifier)
	if rc.Models.Writing.Prompt != "" {
		out = append(out, ModelOverride{Scope: "models.writing", Tier: "writing", Fields: []string{"prompt"}})
	}
	if rc.Models.AnalysisReview.Prompt != "" {
		out = append(out, ModelOverride{Scope: "models.analysis_review", Tier: "analysis review", Fields: []string{"prompt"}})
	}
	keys := make([]string, 0, len(rc.Documents))
	for kind := range rc.Documents {
		keys = append(keys, kind)
	}
	sort.Strings(keys)
	for _, kind := range keys {
		td := rc.Documents[kind]
		add("documents."+kind+".writer", "writing", td.Writer)
		add("documents."+kind+".reviewer", "analysis review", td.Reviewer)
		for _, step := range td.WriterEscalation {
			add("documents."+kind+".writer_escalation["+strconv.Itoa(step.FromRewrite)+"]", "writing", &step.Route)
		}
	}
	return out
}

func roleConfigEndpoints(rc *RoleConfig) map[string]bool {
	used := map[string]bool{}
	if rc == nil {
		return used
	}
	if rc.Models.Writing.Connection != "" {
		used[rc.Models.Writing.Connection] = true
	}
	if rc.Models.AnalysisReview.Connection != "" {
		used[rc.Models.AnalysisReview.Connection] = true
	}
	add := func(ov *RouteOverride) {
		if ov != nil && ov.Endpoint != nil && *ov.Endpoint != "" {
			used[*ov.Endpoint] = true
		}
	}
	add(rc.Evidence)
	add(rc.Verifier)
	add(rc.Writer)
	add(rc.Reviewer)
	for _, td := range rc.Documents {
		add(td.Writer)
		add(td.Reviewer)
		for _, step := range td.WriterEscalation {
			r := step.Route
			add(&r)
		}
	}
	return used
}

func filterRoleBypass(rc *RoleConfig) {
	if rc == nil || len(rc.NineRouterBypassEndpoints) == 0 {
		return
	}
	used := roleConfigEndpoints(rc)
	kept := make([]string, 0, len(rc.NineRouterBypassEndpoints))
	for _, endpoint := range rc.NineRouterBypassEndpoints {
		if used[endpoint] {
			kept = append(kept, endpoint)
		}
	}
	rc.NineRouterBypassEndpoints = kept
}

func routeBindingKey(r ModelRoute) string {
	return r.Endpoint + "\x00" + routeCredentialRef(r)
}

func roleBindingFor(route ModelRoute, c Config) (RoleBinding, error) {
	env, file, err := bindTierCredential(c, route.Endpoint, true)
	if err != nil {
		return RoleBinding{}, err
	}
	if c.ModelCredentials[routeCredentialRef(route)] != route.Endpoint {
		return RoleBinding{}, errors.New("Credential reference not authorized for model endpoint")
	}
	rb := RoleBinding{Connection: route.Endpoint, Model: route.Model, ReasoningEffort: route.ReasoningEffort,
		MaxTokens: route.MaxTokens, ContextTokens: route.ContextTokens, Prompt: route.Prompt}
	if route.CredentialEnv != env || route.CredentialFile != file {
		rb.CredentialEnv, rb.CredentialFile = route.CredentialEnv, route.CredentialFile
	}
	return rb, nil
}

func exactRouteOverride(old, _ ModelRoute) *RouteOverride {
	ov := &RouteOverride{Endpoint: stringPointer(old.Endpoint)}
	setCredentialOverride(ov, old)
	ov.Model = stringPointer(old.Model)
	ov.ReasoningEffort = stringPointer(old.ReasoningEffort)
	ov.MaxTokens = intPointer(old.MaxTokens)
	ov.ContextTokens = intPointer(old.ContextTokens)
	ov.Prompt = stringPointer(old.Prompt)
	return ov
}

func diffRouteOverride(old, base ModelRoute) *RouteOverride {
	ov := &RouteOverride{}
	if old.Endpoint != base.Endpoint {
		ov.Endpoint = stringPointer(old.Endpoint)
	}
	if old.Endpoint != base.Endpoint || old.CredentialEnv != base.CredentialEnv || old.CredentialFile != base.CredentialFile {
		setCredentialOverride(ov, old)
	}
	if old.Model != base.Model {
		ov.Model = stringPointer(old.Model)
	}
	if old.ReasoningEffort != base.ReasoningEffort {
		ov.ReasoningEffort = stringPointer(old.ReasoningEffort)
	}
	if old.MaxTokens != base.MaxTokens {
		ov.MaxTokens = intPointer(old.MaxTokens)
	}
	if old.ContextTokens != base.ContextTokens {
		ov.ContextTokens = intPointer(old.ContextTokens)
	}
	if old.Prompt != base.Prompt {
		ov.Prompt = stringPointer(old.Prompt)
	}
	if overrideEmpty(ov) {
		return nil
	}
	return ov
}

func sameRoleIdentity(a, b ModelRoute) bool {
	return routeBindingKey(a) == routeBindingKey(b) && a.Model == b.Model
}

func technicalRoleOverride(old ModelRoute, bases ...ModelRoute) *RouteOverride {
	ov := &RouteOverride{}
	for _, base := range bases {
		if old.MaxTokens != base.MaxTokens {
			ov.MaxTokens = intPointer(old.MaxTokens)
		}
		if old.ContextTokens != base.ContextTokens {
			ov.ContextTokens = intPointer(old.ContextTokens)
		}
		if old.Prompt != base.Prompt {
			ov.Prompt = stringPointer(old.Prompt)
		}
	}
	if overrideEmpty(ov) {
		return nil
	}
	return ov
}

func roleRouteWithTechnical(base, old ModelRoute) ModelRoute {
	base.MaxTokens, base.ContextTokens, base.Prompt = old.MaxTokens, old.ContextTokens, old.Prompt
	return base
}

func deriveRoleConfig(old *Models, c Config) (*RoleConfig, error) {
	if old == nil {
		return nil, errors.New("model configuration unavailable")
	}
	writingBinding := routeBindingKey(old.Writer)
	analysisBinding := routeBindingKey(old.Evidence)
	allowed := map[string]bool{writingBinding: true, analysisBinding: true}
	for _, r := range old.Routes() {
		if !allowed[routeBindingKey(r)] {
			return nil, errors.New("This configuration needs a third endpoint or credential connection for an essential stage. Edit the model file so every stage uses the Writing or Analysis & review connection, then try again.")
		}
	}
	if old.Correction != nil && routeBindingKey(*old.Correction) != writingBinding {
		return nil, errors.New("The dedicated correction route uses a different endpoint or credential from the Writing connection. Set it to the Writing connection or edit the model file manually before converting.")
	}
	writing, err := roleBindingFor(old.Writer, c)
	if err != nil {
		return nil, err
	}
	analysis, err := roleBindingFor(old.Evidence, c)
	if err != nil {
		return nil, err
	}
	rc := &RoleConfig{
		TimeoutSeconds:        old.TimeoutSeconds,
		MaxResponseBytes:      old.MaxResponseBytes,
		MaxRewrites:           old.MaxRewrites,
		WholeInputBytes:       old.WholeInputBytes,
		ChronicleContextWords: old.ChronicleContextWords,
		InitializeChronicle:   old.InitializeChronicle,
		LegacyPlanner:         old.LegacyPlanner,
		Models:                RoleModelSet{Writing: writing, AnalysisReview: analysis},
		Documents:             map[string]TierDocument{},
	}
	if ov := diffRouteOverride(old.Reviewer, old.Evidence); ov != nil {
		rc.Reviewer = ov
	}
	if old.Verifier != nil {
		ov := diffRouteOverride(*old.Verifier, old.Writer)
		if ov == nil {
			ov = &RouteOverride{}
		}
		rc.Verifier = ov
	}
	keys := make([]string, 0, len(old.Documents))
	exists := map[string]bool{}
	for kind := range old.Documents {
		keys = append(keys, kind)
		exists[kind] = true
	}
	sort.Strings(keys)
	ordered := make([]string, 0, len(keys))
	for _, categoryKey := range []string{"variant", "cumulative"} {
		if exists[categoryKey] {
			ordered = append(ordered, categoryKey)
		}
	}
	for _, kind := range keys {
		if kind != "variant" && kind != "cumulative" {
			ordered = append(ordered, kind)
		}
	}
	// A stored escalation schedule serves its own kind and any exact kinds that
	// inherit it. Only drop a step when it changes reasoning effort alone for
	// every one of those writers.
	logicalKinds := []string{"full", "variant", "snarky", "limerick", "dramatic", "cumulative", "campaign so far", "teaser"}
	scheduleUsers := map[string][]string{}
	for _, kind := range logicalKinds {
		source := kind
		if old.Documents[kind].WriterEscalation == nil {
			source = category(kind)
		}
		scheduleUsers[source] = append(scheduleUsers[source], kind)
	}
	resolvedWriter := map[string]ModelRoute{"variant": old.Writer, "cumulative": old.Writer}
	for _, kind := range ordered {
		dm := old.Documents[kind]
		td := TierDocument{MaxRewrites: dm.MaxRewrites, AcceptancePolicy: dm.AcceptancePolicy, Prompt: dm.Prompt}
		docWriter, _ := old.documentRoutes(kind)
		baseWriter := old.Writer
		if cat := category(kind); cat != kind {
			if route, ok := resolvedWriter[cat]; ok {
				baseWriter = route
			}
		}
		// Same-identity document writers inherit model and effort from their
		// assigned role; only technical and prompt differences stay file-only.
		if dm.Writer != nil && sameRoleIdentity(*dm.Writer, baseWriter) {
			td.Writer = technicalRoleOverride(*dm.Writer, baseWriter)
			resolvedWriter[kind] = roleRouteWithTechnical(baseWriter, *dm.Writer)
		} else if dm.Writer != nil {
			td.Writer = exactRouteOverride(*dm.Writer, baseWriter)
			resolvedWriter[kind] = *dm.Writer
		} else {
			resolvedWriter[kind] = baseWriter
		}
		if dm.Reviewer != nil {
			td.Reviewer = exactRouteOverride(*dm.Reviewer, old.Reviewer)
		}
		users := scheduleUsers[kind]
		userWriters := make([]ModelRoute, 0, len(users))
		for _, user := range users {
			userWriter, _ := old.documentRoutes(user)
			userWriters = append(userWriters, userWriter)
		}
		for _, step := range dm.WriterEscalation {
			pureForAll := len(userWriters) > 0
			for _, userWriter := range userWriters {
				if !pureEffortEscalation(userWriter, step.Route) {
					pureForAll = false
					break
				}
			}
			if pureForAll {
				continue
			}
			sameIdentityForAll := len(userWriters) > 0
			for _, userWriter := range userWriters {
				if !sameRoleIdentity(userWriter, step.Route) {
					sameIdentityForAll = false
					break
				}
			}
			var ov *RouteOverride
			if sameIdentityForAll {
				ov = technicalRoleOverride(step.Route, userWriters...)
				if ov == nil {
					continue
				}
			} else {
				ov = exactRouteOverride(step.Route, docWriter)
			}
			td.WriterEscalation = append(td.WriterEscalation, TierEscalation{FromRewrite: step.FromRewrite, Route: *ov})
		}
		if td.MaxRewrites != nil || td.AcceptancePolicy != "" || td.Prompt != "" || td.Writer != nil || td.Reviewer != nil || len(td.WriterEscalation) > 0 {
			rc.Documents[kind] = td
		}
	}
	// Keep bypass entries only for endpoints used by the converted configuration.
	withoutBypass := *rc
	withoutBypass.NineRouterBypassEndpoints = nil
	probe, _, err := resolveRoleConfig(&withoutBypass, c, true)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, endpoint := range probe.AllowedEndpoints {
		used[endpoint] = true
	}
	for _, endpoint := range old.NineRouterBypassEndpoints {
		if used[endpoint] {
			rc.NineRouterBypassEndpoints = append(rc.NineRouterBypassEndpoints, endpoint)
		}
	}
	next, _, err := resolveRoleConfig(rc, c, true)
	if err != nil {
		return nil, err
	}
	if !verifyRoleConversion(old, next) {
		return nil, errors.New("Conversion could not preserve configured routes, prompts or limits safely. Keep the file unchanged or edit it manually.")
	}
	return rc, nil
}

func sameRoute(a, b ModelRoute) bool {
	return a == b
}

func verifyRoleConversion(old, next *Models) bool {
	if !sameRoute(old.Evidence, next.Evidence) || !sameRoute(old.Writer, next.Writer) || !sameRoute(old.Reviewer, next.Reviewer) {
		return false
	}
	if (old.Verifier == nil) != (next.Verifier == nil) {
		return false
	}
	if old.Verifier != nil && !sameRoute(*old.Verifier, *next.Verifier) {
		return false
	}
	if next.Correction != nil {
		return false
	}
	if old.TimeoutSeconds != next.TimeoutSeconds || old.MaxResponseBytes != next.MaxResponseBytes || old.WholeInputBytes != next.WholeInputBytes {
		return false
	}
	if (old.MaxRewrites == nil) != (next.MaxRewrites == nil) || (old.MaxRewrites != nil && *old.MaxRewrites != *next.MaxRewrites) {
		return false
	}
	if old.chronicleContextWords() != next.chronicleContextWords() || old.InitializeChronicle != next.InitializeChronicle {
		return false
	}
	for _, endpoint := range old.NineRouterBypassEndpoints {
		found := false
		for _, ep := range next.AllowedEndpoints {
			if ep == endpoint {
				found = true
				break
			}
		}
		if found {
			found = false
			for _, ep := range next.NineRouterBypassEndpoints {
				if ep == endpoint {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	kinds := map[string]bool{"full": true, "variant": true, "snarky": true, "limerick": true, "dramatic": true, "cumulative": true, "campaign so far": true, "teaser": true}
	for kind := range old.Documents {
		kinds[kind] = true
	}
	for kind := range next.Documents {
		kinds[kind] = true
	}
	for kind := range kinds {
		ow, or := old.documentRoutes(kind)
		nw, nr := next.documentRoutes(kind)
		if !sameRoute(or, nr) {
			return false
		}
		if !sameRoute(ow, nw) && !pureEffortEscalation(ow, nw) {
			return false
		}
		oldSteps, newSteps := old.writerEscalations(kind), next.writerEscalations(kind)
		newByFrom := map[int]ModelRoute{}
		for _, step := range newSteps {
			newByFrom[step.FromRewrite] = step.Route
		}
		for _, step := range oldSteps {
			if nextRoute, ok := newByFrom[step.FromRewrite]; ok {
				if !pureEffortEscalation(step.Route, nextRoute) {
					return false
				}
			} else if !pureEffortEscalation(ow, step.Route) {
				return false
			}
		}
		if len(newSteps) > len(oldSteps) {
			return false
		}
		for _, step := range newSteps {
			found := false
			for _, oldStep := range oldSteps {
				if oldStep.FromRewrite == step.FromRewrite {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	if old.acceptancePolicy("full") != next.acceptancePolicy("full") {
		return false
	}
	for _, kind := range []string{"full", "variant", "snarky", "limerick", "dramatic", "cumulative", "campaign so far", "teaser"} {
		if old.RewriteLimit(kind) != next.RewriteLimit(kind) || old.documentPrompt(kind) != next.documentPrompt(kind) || old.acceptancePolicy(kind) != next.acceptancePolicy(kind) {
			return false
		}
	}
	return true
}

type roleSetting struct {
	Connection      string `json:"connection"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

type roleSettings struct {
	Writing        roleSetting `json:"writing"`
	AnalysisReview roleSetting `json:"analysisReview"`
}

func roleSettingsFromConfig(rc *RoleConfig) roleSettings {
	return roleSettings{
		Writing:        roleSetting{Connection: rc.Models.Writing.Connection, Model: rc.Models.Writing.Model, ReasoningEffort: rc.Models.Writing.ReasoningEffort},
		AnalysisReview: roleSetting{Connection: rc.Models.AnalysisReview.Connection, Model: rc.Models.AnalysisReview.Model, ReasoningEffort: rc.Models.AnalysisReview.ReasoningEffort},
	}
}

func validateRoleSettings(in roleSettings) error {
	check := func(s roleSetting) error {
		if !validEndpoint(s.Connection) || strings.TrimSpace(s.Connection) != s.Connection {
			return errors.New("Invalid model configuration or unapproved connection")
		}
		if strings.TrimSpace(s.Model) == "" || s.Model != strings.TrimSpace(s.Model) {
			return errors.New("Invalid model configuration or unapproved connection")
		}
		switch s.ReasoningEffort {
		case "", "low", "medium", "high":
		default:
			return errors.New("Invalid model configuration or unapproved connection")
		}
		return nil
	}
	if err := check(in.Writing); err != nil {
		return err
	}
	return check(in.AnalysisReview)
}

func prepareRoleMigration(doc *modelDocument, c Config, models *roleSettings) (*migrationPreview, *RoleConfig, *modelDocument, error) {
	if doc == nil || doc.Models == nil {
		return nil, nil, nil, errors.New("Model file unavailable")
	}
	preview := &migrationPreview{Required: doc.Role == nil, Changes: []modelChange{}}
	rc, err := deriveRoleConfig(doc.Models, c)
	if err != nil {
		preview.Reason = err.Error()
		preview.Overrides = doc.Overrides
		return preview, nil, nil, nil
	}
	if models != nil {
		if err := validateRoleSettings(*models); err != nil {
			return nil, nil, nil, err
		}
		applyRoleModels(rc, *models)
		filterRoleBypass(rc)
	}
	next, _, err := resolveRoleConfig(rc, c, true)
	if err != nil {
		if doc.Role == nil {
			preview.Reason = err.Error()
			preview.Overrides = doc.Overrides
			return preview, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	nextDoc := &modelDocument{Models: next, Role: rc, Connection: commonConnection([]string{rc.Models.Writing.Connection, rc.Models.AnalysisReview.Connection}), Overrides: roleOverrides(rc)}
	preview.Convertible = true
	preview.Changes = compareModels(doc.Models, next)
	preview.Overrides = nextDoc.Overrides
	return preview, rc, nextDoc, nil
}

func applyRoleModels(rc *RoleConfig, models roleSettings) {
	apply := func(rb *RoleBinding, setting roleSetting) {
		if setting.Connection != rb.Connection {
			rb.Connection = setting.Connection
			rb.CredentialEnv, rb.CredentialFile = "", ""
		}
		rb.Model = setting.Model
		rb.ReasoningEffort = setting.ReasoningEffort
	}
	apply(&rc.Models.Writing, models.Writing)
	apply(&rc.Models.AnalysisReview, models.AnalysisReview)
}
