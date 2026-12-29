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

// Per-tier model identity and reasoning effort. Per-role budgets remain on the
// resolved routes and are preserved independently of tier edits.
type TierSettings struct {
	Connection      string `toml:"connection,omitempty"`
	Model           string `toml:"model"`
	ReasoningEffort string `toml:"reasoning_effort,omitempty"`
	MaxTokens       int    `toml:"max_tokens,omitempty"`
	ContextTokens   int    `toml:"context_tokens,omitempty"`
}

// RouteOverride is a file-only advanced override. Omitted fields inherit the
// assigned tier route; pointers distinguish omitted from explicit empty values.
type RouteOverride struct {
	Endpoint        *string `toml:"endpoint,omitempty"`
	Model           *string `toml:"model,omitempty"`
	CredentialEnv   *string `toml:"credential_env,omitempty"`
	CredentialFile  *string `toml:"credential_file,omitempty"`
	MaxTokens       *int    `toml:"max_tokens,omitempty"`
	Prompt          *string `toml:"prompt,omitempty"`
	ReasoningEffort *string `toml:"reasoning_effort,omitempty"`
	ContextTokens   *int    `toml:"context_tokens,omitempty"`
}

type TierEscalation struct {
	FromRewrite int           `toml:"from_rewrite"`
	Route       RouteOverride `toml:"route"`
}

type TierDocument struct {
	MaxRewrites      *int             `toml:"max_rewrites,omitempty"`
	AcceptancePolicy string           `toml:"acceptance_policy,omitempty"`
	Writer           *RouteOverride   `toml:"writer,omitempty"`
	Reviewer         *RouteOverride   `toml:"reviewer,omitempty"`
	WriterEscalation []TierEscalation `toml:"writer_escalation,omitempty"`
	Prompt           string           `toml:"prompt,omitempty"`
}

type TierConfig struct {
	Connection                string                  `toml:"connection,omitempty"`
	NineRouterBypassEndpoints []string                `toml:"nine_router_bypass_endpoints,omitempty"`
	StreamingModels           []string                `toml:"streaming_models,omitempty"`
	TimeoutSeconds            int                     `toml:"timeout_seconds"`
	MaxResponseBytes          int64                   `toml:"max_response_bytes"`
	MaxRewrites               *int                    `toml:"max_rewrites,omitempty"`
	WholeInputBytes           int                     `toml:"whole_input_bytes,omitempty"`
	ChronicleContextWords     *int                    `toml:"chronicle_context_words,omitempty"`
	InitializeChronicle       bool                    `toml:"initialize_chronicle,omitempty"`
	Tiers                     map[string]TierSettings `toml:"tiers"`
	Evidence                  *RouteOverride          `toml:"evidence,omitempty"`
	Verifier                  *RouteOverride          `toml:"verifier,omitempty"`
	LegacyPlanner             *ModelRoute             `toml:"planner,omitempty"`
	Correction                *RouteOverride          `toml:"correction,omitempty"`
	Writer                    *RouteOverride          `toml:"writer,omitempty"`
	Reviewer                  *RouteOverride          `toml:"reviewer,omitempty"`
	CreativeDrafting          *CreativeDraftingConfig `toml:"creative_drafting,omitempty"`
	Documents                 map[string]TierDocument `toml:"documents,omitempty"`
}

type ModelOverride struct {
	Scope  string   `json:"scope"`
	Tier   string   `json:"tier"`
	Fields []string `json:"fields"`
}

type modelDocument struct {
	Models    *Models
	Tier      *TierConfig
	Role      *RoleConfig
	TierBases []ModelRoute
	RoleBases []ModelRoute
	Legacy    bool
	Overrides []ModelOverride
}

var tierNames = []string{"premium", "standard", "economy"}

func hasTierConfig(data []byte) (bool, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return false, err
	}
	_, tiers := raw["tiers"]
	_, connection := raw["connection"]
	return tiers || connection, nil
}

func decodeTierConfig(data []byte) (*TierConfig, error) {
	var tc TierConfig
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&tc); err != nil {
		return nil, errors.New("invalid model configuration TOML")
	}
	return &tc, nil
}

func routeCredentialRef(r ModelRoute) string {
	if r.CredentialFile != "" {
		return r.CredentialFile
	}
	return r.CredentialEnv
}

type modelBinding struct {
	endpoint string
	refHash  string
}

func collectModelBindings(routes []ModelRoute) []modelBinding {
	seen := map[modelBinding]bool{}
	var out []modelBinding
	for _, route := range routes {
		v := modelBinding{route.Endpoint, hash([]byte(routeCredentialRef(route)))}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].endpoint != out[j].endpoint {
			return out[i].endpoint < out[j].endpoint
		}
		return out[i].refHash < out[j].refHash
	})
	return out
}

func modelBindings(doc *modelDocument) []modelBinding {
	routes := append([]ModelRoute{}, doc.Models.Routes()...)
	routes = append(routes, doc.TierBases...)
	routes = append(routes, doc.RoleBases...)
	return collectModelBindings(routes)
}

func routeOnlyModelBindings(doc *modelDocument) []modelBinding {
	return collectModelBindings(doc.Models.Routes())
}

func bindingsMatch(actual map[modelBinding]bool, expected []modelBinding) bool {
	if len(actual) != len(expected) {
		return false
	}
	for _, binding := range expected {
		if !actual[binding] {
			return false
		}
	}
	return true
}

func tierHasExplicitConnections(tc *TierConfig) bool {
	if tc == nil {
		return false
	}
	for _, name := range tierNames {
		if tc.Tiers[name].Connection != "" {
			return true
		}
	}
	return false
}

func credentialBinding(ref string) (env, file string) {
	if strings.HasPrefix(ref, "/run/secrets/") {
		return "", ref
	}
	return ref, ""
}

func authorizedCredentialRefs(c Config, endpoint string) []string {
	var refs []string
	for ref, mapped := range c.ModelCredentials {
		if mapped != endpoint {
			continue
		}
		if validSecretPath(ref) || credentialName.MatchString(ref) {
			refs = append(refs, ref)
		}
	}
	sort.Strings(refs)
	return refs
}

func bindTierCredential(c Config, endpoint string, install bool) (string, string, error) {
	if !validEndpoint(endpoint) {
		return "", "", errors.New("invalid model connection endpoint")
	}
	if install {
		allowlisted := false
		for _, e := range c.ModelEndpoints {
			if e == endpoint {
				allowlisted = true
				break
			}
		}
		if !allowlisted {
			return "", "", errors.New("Model endpoint is not in installation allowlist")
		}
		refs := authorizedCredentialRefs(c, endpoint)
		if len(refs) == 0 {
			return "", "", errors.New("Credential reference not authorized for model endpoint")
		}
		env, file := credentialBinding(refs[0])
		return env, file, nil
	}
	if refs := authorizedCredentialRefs(c, endpoint); len(refs) > 0 {
		env, file := credentialBinding(refs[0])
		return env, file, nil
	}
	// Standalone LoadModels has no installation config. Structural validation
	// still needs a valid reference shape; app paths always bind from Config.
	return "", "/run/secrets/model_api_key", nil
}

func defaultTierTokens(t TierSettings) (int, error) {
	maxTokens, contextTokens := t.MaxTokens, t.ContextTokens
	if maxTokens == 0 {
		maxTokens = 16000
	}
	if maxTokens < 1 || maxTokens > 128000 || contextTokens < 0 || (contextTokens != 0 && contextTokens <= maxTokens) {
		return 0, errors.New("invalid model route, credential reference endpoint not allowlisted")
	}
	return maxTokens, nil
}

func applyRouteOverride(base ModelRoute, ov *RouteOverride, c Config, install bool) (ModelRoute, error) {
	if ov == nil {
		return base, nil
	}
	r := base
	if ov.Endpoint != nil {
		r.Endpoint = *ov.Endpoint
		if ov.CredentialEnv == nil && ov.CredentialFile == nil {
			r.CredentialEnv, r.CredentialFile = "", ""
			env, file, err := bindTierCredential(c, r.Endpoint, install)
			if err != nil {
				return ModelRoute{}, err
			}
			r.CredentialEnv, r.CredentialFile = env, file
		}
	}
	if ov.CredentialEnv != nil {
		r.CredentialEnv = *ov.CredentialEnv
		if ov.CredentialFile == nil {
			r.CredentialFile = ""
		}
	}
	if ov.CredentialFile != nil {
		r.CredentialFile = *ov.CredentialFile
		if ov.CredentialEnv == nil {
			r.CredentialEnv = ""
		}
	}
	if ov.Model != nil {
		r.Model = *ov.Model
	}
	if ov.ReasoningEffort != nil {
		r.ReasoningEffort = *ov.ReasoningEffort
	}
	if ov.MaxTokens != nil {
		r.MaxTokens = *ov.MaxTokens
	}
	if ov.ContextTokens != nil {
		r.ContextTokens = *ov.ContextTokens
	}
	if ov.Prompt != nil {
		r.Prompt = *ov.Prompt
	}
	return r, nil
}

func tierConnection(tc *TierConfig, t TierSettings) string {
	if t.Connection != "" {
		return t.Connection
	}
	return tc.Connection
}

func resolveTierConfig(tc *TierConfig, c Config, install bool) (*Models, []ModelRoute, error) {
	if len(tc.Tiers) != len(tierNames) {
		return nil, nil, errors.New("invalid model configuration TOML")
	}
	base := func(name string) (ModelRoute, error) {
		t, ok := tc.Tiers[name]
		if !ok {
			return ModelRoute{}, errors.New("invalid model configuration TOML")
		}
		if strings.TrimSpace(t.Model) == "" || t.Model != strings.TrimSpace(t.Model) {
			return ModelRoute{}, errors.New("invalid model route, credential reference endpoint not allowlisted")
		}
		switch t.ReasoningEffort {
		case "", "low", "medium", "high":
		default:
			return ModelRoute{}, errors.New("invalid reasoning effort")
		}
		maxTokens, err := defaultTierTokens(t)
		if err != nil {
			return ModelRoute{}, err
		}
		endpoint := tierConnection(tc, t)
		env, file, err := bindTierCredential(c, endpoint, install)
		if err != nil {
			return ModelRoute{}, err
		}
		return ModelRoute{Endpoint: endpoint, Model: t.Model, CredentialEnv: env, CredentialFile: file,
			MaxTokens: maxTokens, ContextTokens: t.ContextTokens, ReasoningEffort: t.ReasoningEffort}, nil
	}
	premium, err := base("premium")
	if err != nil {
		return nil, nil, err
	}
	standard, err := base("standard")
	if err != nil {
		return nil, nil, err
	}
	economy, err := base("economy")
	if err != nil {
		return nil, nil, err
	}
	bases := []ModelRoute{premium, standard, economy}
	m := &Models{ChronicleContextWords: tc.ChronicleContextWords, InitializeChronicle: tc.InitializeChronicle,
		NineRouterBypassEndpoints: tc.NineRouterBypassEndpoints, StreamingModels: append([]string{}, tc.StreamingModels...),
		TimeoutSeconds:   tc.TimeoutSeconds,
		MaxResponseBytes: tc.MaxResponseBytes, MaxRewrites: tc.MaxRewrites, WholeInputBytes: tc.WholeInputBytes,
		LegacyPlanner: tc.LegacyPlanner, CreativeDrafting: cloneCreativeDrafting(tc.CreativeDrafting),
		Documents: map[string]DocumentModels{}}
	if m.Evidence, err = applyRouteOverride(premium, tc.Evidence, c, install); err != nil {
		return nil, nil, err
	}
	if m.Writer, err = applyRouteOverride(standard, tc.Writer, c, install); err != nil {
		return nil, nil, err
	}
	if m.Reviewer, err = applyRouteOverride(premium, tc.Reviewer, c, install); err != nil {
		return nil, nil, err
	}
	if tc.Verifier != nil {
		r, err := applyRouteOverride(standard, tc.Verifier, c, install)
		if err != nil {
			return nil, nil, err
		}
		m.Verifier = &r
	}
	if tc.Correction != nil {
		r, err := applyRouteOverride(economy, tc.Correction, c, install)
		if err != nil {
			return nil, nil, err
		}
		m.Correction = &r
	}
	for kind, td := range tc.Documents {
		dm := DocumentModels{MaxRewrites: td.MaxRewrites, AcceptancePolicy: td.AcceptancePolicy, Prompt: td.Prompt}
		baseWriter, baseReviewer := m.Writer, m.Reviewer
		if cat := category(kind); cat != kind {
			if cov := tc.Documents[cat].Writer; cov != nil {
				if baseWriter, err = applyRouteOverride(baseWriter, cov, c, install); err != nil {
					return nil, nil, err
				}
			}
			if cov := tc.Documents[cat].Reviewer; cov != nil {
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
	allowed := map[string]bool{}
	if validEndpoint(tc.Connection) {
		allowed[tc.Connection] = true
	}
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
				return nil, nil, errors.New("Model endpoint is not in installation allowlist")
			}
			if c.ModelCredentials[routeCredentialRef(r)] != r.Endpoint {
				return nil, nil, errors.New("Credential reference not authorized for model endpoint")
			}
		}
	}
	return m, bases, nil
}

func decodeModelDocument(data []byte, c Config, install bool) (*modelDocument, error) {
	if err := validateModelTokenizers(c); err != nil {
		return nil, err
	}
	doc, err := decodeModelDocumentBase(data, c, install)
	if err != nil {
		return nil, err
	}
	doc.Models.bindTokenizers(c.ModelTokenizers)
	return doc, nil
}

func decodeModelDocumentBase(data []byte, c Config, install bool) (*modelDocument, error) {
	role, err := hasRoleConfig(data)
	if err != nil {
		return nil, errors.New("invalid model configuration TOML")
	}
	if role {
		rc, err := decodeRoleConfig(data)
		if err != nil {
			return nil, err
		}
		m, bases, err := resolveRoleConfig(rc, c, install)
		if err != nil {
			return nil, err
		}
		return &modelDocument{Models: m, Role: rc, RoleBases: bases, Overrides: roleOverrides(rc)}, nil
	}
	tier, err := hasTierConfig(data)
	if err != nil {
		return nil, errors.New("invalid model configuration TOML")
	}
	if tier {
		tc, err := decodeTierConfig(data)
		if err != nil {
			return nil, err
		}
		m, bases, err := resolveTierConfig(tc, c, install)
		if err != nil {
			return nil, err
		}
		return &modelDocument{Models: m, Tier: tc, TierBases: bases, Overrides: tierOverrides(tc)}, nil
	}
	var m Models
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&m); err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if install {
		for _, endpoint := range m.AllowedEndpoints {
			ok := false
			for _, allowed := range c.ModelEndpoints {
				if endpoint == allowed {
					ok = true
					break
				}
			}
			if !ok {
				return nil, errors.New("Model endpoint is not in installation allowlist")
			}
		}
		for _, route := range m.Routes() {
			if c.ModelCredentials[routeCredentialRef(route)] != route.Endpoint {
				return nil, errors.New("Credential reference not authorized for model endpoint")
			}
		}
	}
	return &modelDocument{Models: &m, Legacy: true}, nil
}

func tierOverrides(tc *TierConfig) []ModelOverride {
	if tc == nil {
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
	add := func(scope, tier string, ov *RouteOverride) {
		if f := fields(ov); len(f) > 0 {
			out = append(out, ModelOverride{Scope: scope, Tier: tier, Fields: f})
		}
	}
	add("evidence", "premium", tc.Evidence)
	add("verifier", "standard", tc.Verifier)
	add("correction", "economy", tc.Correction)
	add("writer", "standard", tc.Writer)
	add("reviewer", "premium", tc.Reviewer)
	keys := make([]string, 0, len(tc.Documents))
	for kind := range tc.Documents {
		keys = append(keys, kind)
	}
	sort.Strings(keys)
	for _, kind := range keys {
		td := tc.Documents[kind]
		add("documents."+kind+".writer", "standard", td.Writer)
		add("documents."+kind+".reviewer", "premium", td.Reviewer)
		for _, step := range td.WriterEscalation {
			add("documents."+kind+".writer_escalation["+strconv.Itoa(step.FromRewrite)+"]", "standard", &step.Route)
		}
	}
	return out
}

func decodeModelTextForConfig(data []byte, c Config) (*modelDocument, error) {
	return decodeModelDocument(data, c, true)
}

// Compatibility wrapper used by tests and non-installation callers.
func resolveStandaloneModelText(data []byte) (*Models, error) {
	doc, err := decodeModelDocument(data, Config{}, false)
	if err != nil {
		return nil, err
	}
	return doc.Models, nil
}

func intPointer(v int) *int          { return &v }
func stringPointer(v string) *string { return &v }
