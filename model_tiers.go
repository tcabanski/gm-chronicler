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
	Documents                 map[string]TierDocument `toml:"documents,omitempty"`
}

type ModelOverride struct {
	Scope  string   `json:"scope"`
	Tier   string   `json:"tier"`
	Fields []string `json:"fields"`
}

type modelDocument struct {
	Models     *Models
	Tier       *TierConfig
	TierBases  []ModelRoute
	Legacy     bool
	Connection string
	Overrides  []ModelOverride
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

func encodeTierConfig(tc *TierConfig) ([]byte, error) {
	// Keep map/slice order stable for deterministic revisions and previews.
	return toml.Marshal(tc)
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
	if maxTokens < 1 || maxTokens > 128000 || contextTokens < 0 || (contextTokens != 0 && contextTokens <= maxTokens+1024) {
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
		NineRouterBypassEndpoints: tc.NineRouterBypassEndpoints, TimeoutSeconds: tc.TimeoutSeconds,
		MaxResponseBytes: tc.MaxResponseBytes, MaxRewrites: tc.MaxRewrites, WholeInputBytes: tc.WholeInputBytes,
		LegacyPlanner: tc.LegacyPlanner, Documents: map[string]DocumentModels{}}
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
		return &modelDocument{Models: m, Tier: tc, TierBases: bases, Connection: tc.Connection, Overrides: tierOverrides(tc)}, nil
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

type tierSelection struct {
	Connection string                 `json:"connection,omitempty"`
	Tiers      map[string]tierSetting `json:"tiers"`
}

type tierSetting struct {
	Connection      string `json:"connection"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

type modelChange struct {
	Scope  string `json:"scope"`
	Field  string `json:"field"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Action string `json:"action"`
}

type migrationPreview struct {
	Revision    string          `json:"revision,omitempty"`
	Required    bool            `json:"required"`
	Convertible bool            `json:"convertible"`
	Reason      string          `json:"reason,omitempty"`
	Changes     []modelChange   `json:"changes"`
	Overrides   []ModelOverride `json:"overrides,omitempty"`
}

func intPointer(v int) *int          { return &v }
func stringPointer(v string) *string { return &v }

func legacyCannotConvert(c Config, legacy *Models) string {
	for _, r := range legacy.Routes() {
		allowlisted := false
		for _, endpoint := range c.ModelEndpoints {
			if endpoint == r.Endpoint {
				allowlisted = true
				break
			}
		}
		if !validEndpoint(r.Endpoint) || !allowlisted {
			return "Legacy model configuration uses an endpoint not in the installation allowlist; keep the file unchanged or edit it manually."
		}
		if c.ModelCredentials[routeCredentialRef(r)] != r.Endpoint {
			return "Legacy model configuration uses a credential reference not authorized for its endpoint; keep the file unchanged or edit it manually."
		}
	}
	for kind := range legacy.Documents {
		docWriter, _ := legacy.documentRoutes(kind)
		for _, step := range legacy.Documents[kind].WriterEscalation {
			if step.Route.Endpoint != docWriter.Endpoint || step.Route.CredentialEnv != docWriter.CredentialEnv || step.Route.CredentialFile != docWriter.CredentialFile {
				return "Legacy writer escalation changes endpoint or credential from its document writer; keep the file unchanged or edit it manually."
			}
		}
	}
	return ""
}

func setCredentialOverride(ov *RouteOverride, route ModelRoute) {
	ov.CredentialEnv, ov.CredentialFile = nil, nil
	if route.CredentialEnv != "" {
		ov.CredentialEnv = stringPointer(route.CredentialEnv)
	}
	if route.CredentialFile != "" {
		ov.CredentialFile = stringPointer(route.CredentialFile)
	}
}

func overrideEmpty(ov *RouteOverride) bool {
	return ov == nil || (ov.Endpoint == nil && ov.CredentialEnv == nil && ov.CredentialFile == nil &&
		ov.Model == nil && ov.ReasoningEffort == nil && ov.MaxTokens == nil && ov.ContextTokens == nil && ov.Prompt == nil)
}

func preserveEndpointRef(ov *RouteOverride, old, base ModelRoute, c Config) error {
	if _, _, err := bindTierCredential(c, old.Endpoint, true); err != nil {
		return err
	}
	if c.ModelCredentials[routeCredentialRef(old)] != old.Endpoint {
		return errors.New("Credential reference not authorized for model endpoint")
	}
	if old.Endpoint == base.Endpoint && old.CredentialEnv == base.CredentialEnv && old.CredentialFile == base.CredentialFile {
		return nil
	}
	// A distinct endpoint or credential binding is an explicit exception from
	// the assigned tier: keep its provider-bound identity and anchor both
	// endpoint and credential so later tier changes cannot reuse them.
	ov.Endpoint = stringPointer(old.Endpoint)
	ov.Model = stringPointer(old.Model)
	ov.ReasoningEffort = stringPointer(old.ReasoningEffort)
	setCredentialOverride(ov, old)
	return nil
}

func sameEndpointRef(a, b ModelRoute) bool {
	return a.Endpoint == b.Endpoint && a.CredentialEnv == b.CredentialEnv && a.CredentialFile == b.CredentialFile
}

func verifyDerivedEndpoints(legacy, next *Models) bool {
	for _, pair := range [][2]ModelRoute{{legacy.Evidence, next.Evidence}, {legacy.Writer, next.Writer}, {legacy.Reviewer, next.Reviewer}} {
		if !sameEndpointRef(pair[0], pair[1]) {
			return false
		}
	}
	for _, optional := range []struct {
		old, new *ModelRoute
	}{{legacy.Verifier, next.Verifier}, {legacy.Correction, next.Correction}} {
		if (optional.old == nil) != (optional.new == nil) {
			return false
		}
		if optional.old != nil && !sameEndpointRef(*optional.old, *optional.new) {
			return false
		}
	}
	kinds := []string{"full", "variant", "snarky", "limerick", "dramatic", "cumulative", "campaign so far", "teaser"}
	seen := map[string]bool{}
	for _, kind := range kinds {
		seen[kind] = true
	}
	for kind := range legacy.Documents {
		seen[kind] = true
	}
	for kind := range seen {
		ow, or := legacy.documentRoutes(kind)
		nw, nr := next.documentRoutes(kind)
		if !sameEndpointRef(ow, nw) || !sameEndpointRef(or, nr) {
			return false
		}
		oldDocWriter, _ := legacy.documentRoutes(kind)
		nextRoutes := map[int]ModelRoute{}
		for _, step := range next.writerEscalations(kind) {
			nextRoutes[step.FromRewrite] = step.Route
		}
		for _, step := range legacy.writerEscalations(kind) {
			if pureEffortEscalation(oldDocWriter, step.Route) {
				nextWriter, _ := next.documentRoutes(kind)
				if !sameEndpointRef(step.Route, nextWriter) {
					return false
				}
				continue
			}
			r, ok := nextRoutes[step.FromRewrite]
			if !ok || !sameEndpointRef(step.Route, r) {
				return false
			}
		}
	}
	return true
}

func deriveTierConfig(legacy *Models, c Config) (*TierConfig, error) {
	premium := legacy.Evidence
	standard := legacy.Writer
	economy := legacy.Writer
	if legacy.Correction != nil {
		economy = *legacy.Correction
	}
	connections := []string{premium.Endpoint, standard.Endpoint, economy.Endpoint}
	tc := &TierConfig{
		Connection:          commonConnection(connections),
		TimeoutSeconds:      legacy.TimeoutSeconds,
		MaxResponseBytes:    legacy.MaxResponseBytes,
		WholeInputBytes:     legacy.WholeInputBytes,
		InitializeChronicle: legacy.InitializeChronicle,
		LegacyPlanner:       legacy.LegacyPlanner,
		Tiers: map[string]TierSettings{
			"premium":  {Connection: premium.Endpoint, Model: premium.Model, ReasoningEffort: premium.ReasoningEffort, MaxTokens: premium.MaxTokens, ContextTokens: premium.ContextTokens},
			"standard": {Connection: standard.Endpoint, Model: standard.Model, ReasoningEffort: standard.ReasoningEffort, MaxTokens: standard.MaxTokens, ContextTokens: standard.ContextTokens},
			"economy":  {Connection: economy.Endpoint, Model: economy.Model, ReasoningEffort: economy.ReasoningEffort, MaxTokens: economy.MaxTokens, ContextTokens: economy.ContextTokens},
		},
		Documents: map[string]TierDocument{},
	}
	if legacy.MaxRewrites != nil {
		tc.MaxRewrites = intPointer(*legacy.MaxRewrites)
	}
	if legacy.ChronicleContextWords != nil {
		tc.ChronicleContextWords = intPointer(*legacy.ChronicleContextWords)
	}
	baseRaw := func(endpoint string) (ModelRoute, error) {
		env, file, err := bindTierCredential(c, endpoint, true)
		if err != nil {
			return ModelRoute{}, err
		}
		return ModelRoute{Endpoint: endpoint, CredentialEnv: env, CredentialFile: file}, nil
	}
	premiumBase, err := baseRaw(premium.Endpoint)
	if err != nil {
		return nil, err
	}
	standardBase, err := baseRaw(standard.Endpoint)
	if err != nil {
		return nil, err
	}
	economyBase, err := baseRaw(economy.Endpoint)
	if err != nil {
		return nil, err
	}
	// Preserve advanced prompts and explicit endpoint/binding exceptions while
	// same-router model identities still collapse to their assigned tier.
	evidenceOV := &RouteOverride{}
	if legacy.Evidence.Prompt != "" {
		evidenceOV.Prompt = stringPointer(legacy.Evidence.Prompt)
	}
	if err := preserveEndpointRef(evidenceOV, legacy.Evidence, premiumBase, c); err != nil {
		return nil, err
	}
	if !overrideEmpty(evidenceOV) {
		tc.Evidence = evidenceOV
	}
	writerOV := &RouteOverride{}
	if legacy.Writer.Prompt != "" {
		writerOV.Prompt = stringPointer(legacy.Writer.Prompt)
	}
	if err := preserveEndpointRef(writerOV, legacy.Writer, standardBase, c); err != nil {
		return nil, err
	}
	if !overrideEmpty(writerOV) {
		tc.Writer = writerOV
	}
	reviewerOV := &RouteOverride{}
	if legacy.Reviewer.Prompt != "" {
		reviewerOV.Prompt = stringPointer(legacy.Reviewer.Prompt)
	}
	if legacy.Reviewer.MaxTokens != premium.MaxTokens {
		reviewerOV.MaxTokens = intPointer(legacy.Reviewer.MaxTokens)
	}
	if legacy.Reviewer.ContextTokens != premium.ContextTokens {
		reviewerOV.ContextTokens = intPointer(legacy.Reviewer.ContextTokens)
	}
	if err := preserveEndpointRef(reviewerOV, legacy.Reviewer, premiumBase, c); err != nil {
		return nil, err
	}
	if !overrideEmpty(reviewerOV) {
		tc.Reviewer = reviewerOV
	}
	if legacy.Verifier != nil {
		ov := &RouteOverride{}
		if legacy.Verifier.Prompt != "" {
			ov.Prompt = stringPointer(legacy.Verifier.Prompt)
		}
		if legacy.Verifier.MaxTokens != standard.MaxTokens {
			ov.MaxTokens = intPointer(legacy.Verifier.MaxTokens)
		}
		if legacy.Verifier.ContextTokens != standard.ContextTokens {
			ov.ContextTokens = intPointer(legacy.Verifier.ContextTokens)
		}
		if err := preserveEndpointRef(ov, *legacy.Verifier, standardBase, c); err != nil {
			return nil, err
		}
		tc.Verifier = ov
	}
	if legacy.Correction != nil {
		ov := &RouteOverride{}
		if legacy.Correction.Prompt != "" {
			ov.Prompt = stringPointer(legacy.Correction.Prompt)
		}
		if err := preserveEndpointRef(ov, *legacy.Correction, economyBase, c); err != nil {
			return nil, err
		}
		tc.Correction = ov
	}
	fullStandard := ModelRoute{Endpoint: standard.Endpoint, Model: standard.Model,
		CredentialEnv: standardBase.CredentialEnv, CredentialFile: standardBase.CredentialFile,
		MaxTokens: legacy.Writer.MaxTokens, ContextTokens: legacy.Writer.ContextTokens, ReasoningEffort: standard.ReasoningEffort}
	baseWriter, err := applyRouteOverride(fullStandard, tc.Writer, c, true)
	if err != nil {
		return nil, err
	}
	fullPremium := ModelRoute{Endpoint: premium.Endpoint, Model: premium.Model,
		CredentialEnv: premiumBase.CredentialEnv, CredentialFile: premiumBase.CredentialFile,
		MaxTokens: legacy.Evidence.MaxTokens, ContextTokens: legacy.Evidence.ContextTokens, ReasoningEffort: premium.ReasoningEffort}
	baseReviewer, err := applyRouteOverride(fullPremium, tc.Reviewer, c, true)
	if err != nil {
		return nil, err
	}
	docOverride := func(old *ModelRoute, base ModelRoute) (*RouteOverride, error) {
		if old == nil {
			return nil, nil
		}
		ov := &RouteOverride{}
		if old.Prompt != base.Prompt {
			ov.Prompt = stringPointer(old.Prompt)
		}
		if old.MaxTokens != base.MaxTokens {
			ov.MaxTokens = intPointer(old.MaxTokens)
		}
		if old.ContextTokens != base.ContextTokens {
			ov.ContextTokens = intPointer(old.ContextTokens)
		}
		if err := preserveEndpointRef(ov, *old, base, c); err != nil {
			return nil, err
		}
		if overrideEmpty(ov) {
			return nil, nil
		}
		return ov, nil
	}
	keys := make([]string, 0, len(legacy.Documents))
	for kind := range legacy.Documents {
		keys = append(keys, kind)
	}
	sort.Strings(keys)
	for _, kind := range keys {
		old := legacy.Documents[kind]
		td := TierDocument{MaxRewrites: nil, AcceptancePolicy: old.AcceptancePolicy, Prompt: old.Prompt}
		if old.MaxRewrites != nil {
			td.MaxRewrites = intPointer(*old.MaxRewrites)
		}
		if td.Writer, err = docOverride(old.Writer, baseWriter); err != nil {
			return nil, err
		}
		if td.Reviewer, err = docOverride(old.Reviewer, baseReviewer); err != nil {
			return nil, err
		}
		oldDocWriter, _ := legacy.documentRoutes(kind)
		for _, step := range old.WriterEscalation {
			r := step.Route
			if pureEffortEscalation(oldDocWriter, r) {
				continue
			}
			td.WriterEscalation = append(td.WriterEscalation, TierEscalation{FromRewrite: step.FromRewrite, Route: RouteOverride{
				Model: stringPointer(r.Model), ReasoningEffort: stringPointer(r.ReasoningEffort),
				MaxTokens: intPointer(r.MaxTokens), ContextTokens: intPointer(r.ContextTokens), Prompt: stringPointer(r.Prompt)}})
		}
		if td.MaxRewrites != nil || td.AcceptancePolicy != "" || td.Prompt != "" || td.Writer != nil || td.Reviewer != nil || len(td.WriterEscalation) > 0 {
			tc.Documents[kind] = td
		}
	}
	used := tierConfigEndpoints(tc)
	for _, endpoint := range legacy.NineRouterBypassEndpoints {
		if used[endpoint] {
			tc.NineRouterBypassEndpoints = append(tc.NineRouterBypassEndpoints, endpoint)
		}
	}
	next, _, err := resolveTierConfig(tc, c, true)
	if err != nil {
		return nil, err
	}
	if !verifyDerivedEndpoints(legacy, next) {
		return nil, errors.New("Conversion could not preserve distinct endpoints or credential references safely; keep the file unchanged or edit it manually.")
	}
	return tc, nil
}

func pureEffortEscalation(base, escalation ModelRoute) bool {
	return base.Endpoint == escalation.Endpoint &&
		base.Model == escalation.Model &&
		base.CredentialEnv == escalation.CredentialEnv &&
		base.CredentialFile == escalation.CredentialFile &&
		base.MaxTokens == escalation.MaxTokens &&
		base.Prompt == escalation.Prompt &&
		base.ContextTokens == escalation.ContextTokens
}

func commonConnection(connections []string) string {
	if len(connections) == 0 {
		return ""
	}
	for _, connection := range connections[1:] {
		if connection != connections[0] {
			return ""
		}
	}
	return connections[0]
}

func tierConfigEndpoints(tc *TierConfig) map[string]bool {
	used := map[string]bool{}
	for _, name := range tierNames {
		if t, ok := tc.Tiers[name]; ok {
			if endpoint := tierConnection(tc, t); endpoint != "" {
				used[endpoint] = true
			}
		}
	}
	add := func(ov *RouteOverride) {
		if ov != nil && ov.Endpoint != nil && *ov.Endpoint != "" {
			used[*ov.Endpoint] = true
		}
	}
	add(tc.Evidence)
	add(tc.Writer)
	add(tc.Reviewer)
	add(tc.Verifier)
	add(tc.Correction)
	for _, td := range tc.Documents {
		add(td.Writer)
		add(td.Reviewer)
		for _, step := range td.WriterEscalation {
			r := step.Route
			add(&r)
		}
	}
	return used
}

func applyTierSelection(tc *TierConfig, sel tierSelection) error {
	if len(sel.Tiers) != len(tierNames) {
		return errors.New("invalid model configuration selection")
	}
	connections := make([]string, 0, len(tierNames))
	for _, name := range tierNames {
		t, ok := sel.Tiers[name]
		if !ok {
			return errors.New("invalid model configuration selection")
		}
		connection := t.Connection
		if strings.TrimSpace(connection) == "" {
			connection = sel.Connection
		}
		if strings.TrimSpace(connection) == "" {
			return errors.New("invalid model configuration selection")
		}
		if connection != strings.TrimSpace(connection) {
			return errors.New("invalid model configuration selection")
		}
		cur := tc.Tiers[name]
		cur.Connection = connection
		cur.Model, cur.ReasoningEffort = t.Model, t.ReasoningEffort
		tc.Tiers[name] = cur
		connections = append(connections, connection)
	}
	tc.Connection = commonConnection(connections)
	used := tierConfigEndpoints(tc)
	var retained []string
	for _, endpoint := range tc.NineRouterBypassEndpoints {
		if used[endpoint] {
			retained = append(retained, endpoint)
		}
	}
	tc.NineRouterBypassEndpoints = retained
	return nil
}

func compareRoute(prefix string, old, new ModelRoute, changes *[]modelChange) {
	diff := func(field, a, b string) {
		if a != b {
			*changes = append(*changes, modelChange{Scope: prefix, Field: field, From: a, To: b, Action: "changed"})
		}
	}
	diff("model", old.Model, new.Model)
	diff("reasoning_effort", old.ReasoningEffort, new.ReasoningEffort)
	diff("connection", old.Endpoint, new.Endpoint)
	diff("max_tokens", strconv.Itoa(old.MaxTokens), strconv.Itoa(new.MaxTokens))
	diff("context_tokens", strconv.Itoa(old.ContextTokens), strconv.Itoa(new.ContextTokens))
}

func compareTierSelection(old, new tierSelection) []modelChange {
	changes := []modelChange{}
	for _, name := range tierNames {
		a, b := old.Tiers[name], new.Tiers[name]
		scope := "tiers." + name
		diff := func(field, from, to string) {
			if from != to {
				changes = append(changes, modelChange{Scope: scope, Field: field, From: from, To: to, Action: "changed"})
			}
		}
		diff("connection", a.Connection, b.Connection)
		diff("model", a.Model, b.Model)
		diff("reasoning_effort", a.ReasoningEffort, b.ReasoningEffort)
	}
	return changes
}

func compareModels(old, new *Models) []modelChange {
	changes := []modelChange{}
	compareRoute("role.evidence", old.Evidence, new.Evidence, &changes)
	compareRoute("role.writer", old.Writer, new.Writer, &changes)
	compareRoute("role.reviewer", old.Reviewer, new.Reviewer, &changes)
	stage := func(scope string, a, b *ModelRoute) {
		switch {
		case a == nil && b != nil:
			changes = append(changes, modelChange{Scope: scope, Field: "stage", From: "disabled", To: "enabled", Action: "added"})
		case a != nil && b == nil:
			changes = append(changes, modelChange{Scope: scope, Field: "stage", From: "enabled", To: "disabled", Action: "removed"})
		case a != nil && b != nil:
			compareRoute(scope, *a, *b, &changes)
		}
	}
	stage("role.verifier", old.Verifier, new.Verifier)
	stage("role.correction", old.Correction, new.Correction)
	kindSet := map[string]bool{"full": true, "variant": true, "snarky": true, "limerick": true, "dramatic": true,
		"cumulative": true, "campaign so far": true, "teaser": true}
	for kind := range old.Documents {
		kindSet[kind] = true
	}
	for kind := range new.Documents {
		kindSet[kind] = true
	}
	kinds := make([]string, 0, len(kindSet))
	for kind := range kindSet {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		ow, or := old.documentRoutes(kind)
		nw, nr := new.documentRoutes(kind)
		compareRoute("documents."+kind+".writer", ow, nw, &changes)
		compareRoute("documents."+kind+".reviewer", or, nr, &changes)
		for _, step := range old.writerEscalations(kind) {
			var match *ModelRoute
			for _, next := range new.writerEscalations(kind) {
				if next.FromRewrite == step.FromRewrite {
					r := next.Route
					match = &r
					break
				}
			}
			if match != nil {
				compareRoute("documents."+kind+".writer_escalation["+strconv.Itoa(step.FromRewrite)+"]", step.Route, *match, &changes)
			}
		}
	}
	return changes
}

func conversionRetainedChanges(old *Models) []modelChange {
	out := []modelChange{}
	stageState := func(scope string, enabled bool) {
		value := "disabled"
		if enabled {
			value = "enabled"
		}
		out = append(out, modelChange{Scope: scope, Field: "stage", From: value, To: value, Action: "retained"})
	}
	stageState("optional_stage.verifier", old.Verifier != nil)
	stageState("optional_stage.correction", old.Correction != nil)
	keys := make([]string, 0, len(old.Documents))
	for kind := range old.Documents {
		keys = append(keys, kind)
	}
	sort.Strings(keys)
	for _, kind := range keys {
		d := old.Documents[kind]
		if d.MaxRewrites != nil {
			v := strconv.Itoa(*d.MaxRewrites)
			out = append(out, modelChange{Scope: "documents." + kind, Field: "max_rewrites", From: v, To: v, Action: "retained"})
		}
		if d.AcceptancePolicy != "" {
			out = append(out, modelChange{Scope: "documents." + kind, Field: "acceptance_policy", From: d.AcceptancePolicy, To: d.AcceptancePolicy, Action: "retained"})
		}
		if d.Prompt != "" {
			out = append(out, modelChange{Scope: "documents." + kind, Field: "prompt", Action: "retained"})
		}
		if len(d.WriterEscalation) > 0 {
			baseWriter, _ := old.documentRoutes(kind)
			for _, step := range d.WriterEscalation {
				if !pureEffortEscalation(baseWriter, step.Route) {
					out = append(out, modelChange{Scope: "documents." + kind, Field: "writer_escalation", Action: "retained"})
					break
				}
			}
		}
	}
	return out
}

func prepareTierUpdate(raw []byte, doc *modelDocument, sel tierSelection, c Config) (*migrationPreview, *TierConfig, *modelDocument, error) {
	if doc.Legacy {
		preview := &migrationPreview{Required: true, Changes: []modelChange{}}
		if reason := legacyCannotConvert(c, doc.Models); reason != "" {
			preview.Reason = reason
			return preview, nil, nil, nil
		}
		tc, err := deriveTierConfig(doc.Models, c)
		if err != nil {
			preview.Reason = err.Error()
			return preview, nil, nil, nil
		}
		before := selectionFromTier(tc)
		if err := applyTierSelection(tc, sel); err != nil {
			return nil, nil, nil, err
		}
		encoded, err := encodeTierConfig(tc)
		if err != nil {
			return nil, nil, nil, err
		}
		next, err := decodeModelTextForConfig(encoded, c)
		if err != nil {
			return nil, nil, nil, err
		}
		preview.Convertible = true
		preview.Changes = append(preview.Changes, compareTierSelection(before, selectionFromTier(tc))...)
		preview.Changes = append(preview.Changes, compareModels(doc.Models, next.Models)...)
		preview.Changes = append(preview.Changes, conversionRetainedChanges(doc.Models)...)
		preview.Overrides = next.Overrides
		return preview, tc, next, nil
	}
	tc, err := decodeTierConfig(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	before := selectionFromTier(tc)
	if err := applyTierSelection(tc, sel); err != nil {
		return nil, nil, nil, err
	}
	encoded, err := encodeTierConfig(tc)
	if err != nil {
		return nil, nil, nil, err
	}
	next, err := decodeModelTextForConfig(encoded, c)
	if err != nil {
		return nil, nil, nil, err
	}
	changes := append(compareTierSelection(before, selectionFromTier(tc)), compareModels(doc.Models, next.Models)...)
	return &migrationPreview{Required: false, Convertible: true, Changes: changes, Overrides: next.Overrides}, tc, next, nil
}

func derivedTierSelection(legacy *Models) tierSelection {
	premium := legacy.Evidence
	standard := legacy.Writer
	economy := legacy.Writer
	if legacy.Correction != nil {
		economy = *legacy.Correction
	}
	sel := tierSelection{Tiers: map[string]tierSetting{}}
	urls := []string{premium.Endpoint, standard.Endpoint, economy.Endpoint}
	for i, name := range tierNames {
		var route ModelRoute
		switch name {
		case "premium":
			route = premium
		case "standard":
			route = standard
		default:
			route = economy
		}
		sel.Tiers[name] = tierSetting{Connection: urls[i], Model: route.Model, ReasoningEffort: route.ReasoningEffort}
	}
	sel.Connection = commonConnection(urls)
	return sel
}
