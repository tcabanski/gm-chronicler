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
	// File-only historical prompt preserved across role edits.
	Prompt string `toml:"prompt,omitempty"`
	// File-only credential binding preserved across role edits. Empty means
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
	StreamingModels           []string                `toml:"streaming_models,omitempty"`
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
	CreativeDrafting          *CreativeDraftingConfig `toml:"creative_drafting,omitempty"`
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
	if maxTokens < 1 || maxTokens > 128000 || contextTokens < 0 || (contextTokens != 0 && contextTokens <= maxTokens) {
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
		StreamingModels:           append([]string{}, rc.StreamingModels...),
		TimeoutSeconds:            rc.TimeoutSeconds,
		MaxResponseBytes:          rc.MaxResponseBytes,
		MaxRewrites:               rc.MaxRewrites,
		WholeInputBytes:           rc.WholeInputBytes,
		LegacyPlanner:             rc.LegacyPlanner,
		CreativeDrafting:          cloneCreativeDrafting(rc.CreativeDrafting),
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

func roleSettingsFromModels(m *Models) roleSettings {
	routeSetting := func(r ModelRoute) roleSetting {
		return roleSetting{Connection: r.Endpoint, Model: r.Model, ReasoningEffort: r.ReasoningEffort}
	}
	return roleSettings{Writing: routeSetting(m.Writer), AnalysisReview: routeSetting(m.Reviewer)}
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
