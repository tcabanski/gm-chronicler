// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"net/http"
	"sort"
	"strings"
)

var preferenceFormats = []string{"full", "snarky", "dramatic", "limerick", "cumulative", "teaser"}

func preferenceDocKey(format string) string {
	if format == "cumulative" {
		return "campaign so far"
	}
	return format
}

func (a *App) approvedConnections() []string {
	var out []string
	seen := map[string]bool{}
	for _, endpoint := range a.cfg.ModelEndpoints {
		if seen[endpoint] || !validEndpoint(endpoint) || len(authorizedCredentialRefs(a.cfg, endpoint)) == 0 {
			continue
		}
		seen[endpoint] = true
		out = append(out, endpoint)
	}
	sort.Strings(out)
	return out
}

func selectionFromTier(tc *TierConfig) tierSelection {
	sel := tierSelection{Tiers: map[string]tierSetting{}}
	connections := make([]string, 0, len(tierNames))
	for _, name := range tierNames {
		t := tc.Tiers[name]
		connection := tierConnection(tc, t)
		sel.Tiers[name] = tierSetting{Connection: connection, Model: t.Model, ReasoningEffort: t.ReasoningEffort}
		connections = append(connections, connection)
	}
	sel.Connection = commonConnection(connections)
	return sel
}

type modelSettingsRequest struct {
	Revision   string                 `json:"revision"`
	Confirm    bool                   `json:"confirm"`
	Migration  bool                   `json:"migrate,omitempty"`
	Connection string                 `json:"connection"`
	Tiers      map[string]tierSetting `json:"tiers"`
	Models     *roleSettings          `json:"models,omitempty"`
}

type modelsReadResponse struct {
	Revision    string                 `json:"revision"`
	Format      string                 `json:"format"`
	Connection  string                 `json:"connection,omitempty"`
	Tiers       map[string]tierSetting `json:"tiers,omitempty"`
	Models      *roleSettings          `json:"models,omitempty"`
	Connections []string               `json:"connections"`
	Overrides   []ModelOverride        `json:"overrides,omitempty"`
	Conversion  *migrationPreview      `json:"conversion,omitempty"`
}

func (a *App) getModels(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	doc, e := decodeModelTextForConfig(b, a.cfg)
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	resp := modelsReadResponse{Revision: rev, Format: doc.format(), Connections: a.approvedConnections(),
		Connection: doc.Connection, Overrides: doc.Overrides}
	switch {
	case doc.Role != nil:
		ms := roleSettingsFromConfig(doc.Role)
		resp.Models = &ms
	case doc.Legacy:
		sel := derivedTierSelection(doc.Models)
		resp.Connection, resp.Tiers = sel.Connection, sel.Tiers
	default:
		sel := selectionFromTier(doc.Tier)
		resp.Connection, resp.Tiers = sel.Connection, sel.Tiers
	}
	respond(w, resp)
}

func (a *App) previewModels(w http.ResponseWriter, r *http.Request) {
	var in modelSettingsRequest
	if decode(w, r, &in) != nil {
		problem(w, 400, "Invalid model settings preview request")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	if in.Revision != "" && in.Revision != rev {
		problem(w, 409, "Model file changed; compare current revision")
		return
	}
	doc, e := decodeModelTextForConfig(b, a.cfg)
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	if in.Tiers != nil && doc.Role == nil {
		preview, _, _, e := prepareTierUpdate(b, doc, tierSelection{Connection: in.Connection, Tiers: in.Tiers}, a.cfg)
		if e != nil {
			problem(w, 400, "Invalid model configuration or unapproved connection")
			return
		}
		preview.Revision = rev
		respond(w, preview)
		return
	}
	if doc.Role != nil {
		problem(w, 400, "Preview is only available for legacy model migration")
		return
	}
	preview, _, _, e := prepareRoleMigration(doc, a.cfg, in.Models)
	if e != nil {
		problem(w, 400, "Invalid model configuration or unapproved connection")
		return
	}
	preview.Revision = rev
	respond(w, preview)
}

func (a *App) putModels(w http.ResponseWriter, r *http.Request) {
	var in modelSettingsRequest
	if decode(w, r, &in) != nil {
		problem(w, 400, "Invalid model configuration request")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, e := a.currentModels()
	if e != nil || rev != in.Revision {
		problem(w, 409, "Model file changed; compare current revision")
		return
	}
	doc, e := decodeModelTextForConfig(b, a.cfg)
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	if doc.Role != nil {
		if in.Models == nil || in.Tiers != nil {
			problem(w, 400, "Invalid model configuration request")
			return
		}
		if err := validateRoleSettings(*in.Models); err != nil {
			problem(w, 400, err.Error())
			return
		}
		if roleSettingsFromConfig(doc.Role) == *in.Models {
			respond(w, map[string]any{"revision": rev, "converted": false, "changes": []modelChange{}, "overrides": doc.Overrides})
			return
		}
		rc := *doc.Role
		applyRoleModels(&rc, *in.Models)
		filterRoleBypass(&rc)
		next, _, err := resolveRoleConfig(&rc, a.cfg, true)
		if err != nil {
			problem(w, 400, "Invalid model configuration or unapproved connection")
			return
		}
		encoded, err := encodeRoleConfig(&rc)
		if err != nil || validateModelText(encoded, a.cfg) != nil {
			problem(w, 400, "Invalid model configuration or unapproved connection")
			return
		}
		if err = atomicFile(a.cfg.Models, encoded); err != nil {
			problem(w, 500, "Model file could not be replaced")
			return
		}
		_, newRev, err := a.currentModels()
		if err != nil {
			problem(w, 500, "New file written; refresh to confirm revision")
			return
		}
		a.event("", "models", "Operator activated model revision "+newRev)
		nextDoc := &modelDocument{Models: next, Role: &rc, Overrides: roleOverrides(&rc)}
		respond(w, map[string]any{"revision": newRev, "converted": false,
			"changes": compareModels(doc.Models, next), "overrides": nextDoc.Overrides})
		return
	}
	if in.Tiers == nil {
		if !in.Confirm {
			problem(w, 400, "Confirm model configuration migration")
			return
		}
		preview, rc, _, e := prepareRoleMigration(doc, a.cfg, in.Models)
		if e != nil {
			problem(w, 400, "Invalid model configuration or unapproved connection")
			return
		}
		if !preview.Convertible {
			problem(w, 409, preview.Reason)
			return
		}
		encoded, e := encodeRoleConfig(rc)
		if e != nil || validateModelText(encoded, a.cfg) != nil {
			problem(w, 400, "Invalid model configuration or unapproved connection")
			return
		}
		if e = atomicFile(a.cfg.Models, encoded); e != nil {
			problem(w, 500, "Model file could not be replaced")
			return
		}
		_, newRev, e := a.currentModels()
		if e != nil {
			problem(w, 500, "New file written; refresh to confirm revision")
			return
		}
		a.event("", "models", "Operator activated model revision "+newRev)
		respond(w, map[string]any{"revision": newRev, "converted": true,
			"changes": preview.Changes, "overrides": preview.Overrides})
		return
	}
	if !in.Confirm {
		problem(w, 400, "Confirm model configuration")
		return
	}
	preview, tc, _, e := prepareTierUpdate(b, doc, tierSelection{Connection: in.Connection, Tiers: in.Tiers}, a.cfg)
	if e != nil {
		problem(w, 400, "Invalid model configuration or unapproved connection")
		return
	}
	if !preview.Convertible {
		problem(w, 409, preview.Reason)
		return
	}
	encoded, e := encodeTierConfig(tc)
	if e != nil || validateModelText(encoded, a.cfg) != nil {
		problem(w, 400, "Invalid model configuration or unapproved connection")
		return
	}
	if e = atomicFile(a.cfg.Models, encoded); e != nil {
		problem(w, 500, "Model file could not be replaced")
		return
	}
	_, newRev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "New file written; refresh to confirm revision")
		return
	}
	a.event("", "models", "Operator activated model revision "+newRev)
	respond(w, map[string]any{"revision": newRev, "converted": preview.Required,
		"changes": preview.Changes, "overrides": preview.Overrides})
}

func (a *App) testModelConnection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Connection string                 `json:"connection"`
		Revision   string                 `json:"revision"`
		Confirm    bool                   `json:"confirm"`
		Tiers      map[string]tierSetting `json:"tiers"`
		Models     *roleSettings          `json:"models,omitempty"`
	}
	if decode(w, r, &in) != nil {
		problem(w, 400, "Select an approved connection")
		return
	}
	type connectionCheck struct {
		connection string
		tiers      []string
		roles      []string
	}
	var checks []connectionCheck
	index := map[string]int{}
	add := func(connection, tier string) {
		if at, ok := index[connection]; ok {
			if tier != "" {
				checks[at].tiers = append(checks[at].tiers, tier)
			}
			return
		}
		index[connection] = len(checks)
		var tiers []string
		if tier != "" {
			tiers = append(tiers, tier)
		}
		checks = append(checks, connectionCheck{connection: connection, tiers: tiers})
	}
	addRole := func(connection, role string) {
		if at, ok := index[connection]; ok {
			checks[at].roles = append(checks[at].roles, role)
			return
		}
		index[connection] = len(checks)
		checks = append(checks, connectionCheck{connection: connection, roles: []string{role}})
	}
	if in.Models != nil {
		if err := validateRoleSettings(*in.Models); err != nil {
			problem(w, 400, "Select an approved connection for Writing model and Analysis & review model")
			return
		}
		addRole(in.Models.Writing.Connection, "Writing model")
		addRole(in.Models.AnalysisReview.Connection, "Analysis & review model")
	} else if in.Tiers != nil {
		for _, name := range tierNames {
			t, ok := in.Tiers[name]
			if !ok {
				problem(w, 400, "Select an approved connection")
				return
			}
			connection := t.Connection
			if strings.TrimSpace(connection) == "" {
				connection = in.Connection
			}
			if strings.TrimSpace(connection) == "" {
				problem(w, 400, "Select an approved connection")
				return
			}
			add(connection, name)
		}
	} else {
		if strings.TrimSpace(in.Connection) == "" {
			problem(w, 400, "Select an approved connection")
			return
		}
		add(in.Connection, "")
	}
	labelFor := func(check connectionCheck) string {
		if len(check.roles) > 0 {
			return " for " + strings.Join(check.roles, " and ")
		}
		if len(check.tiers) == 0 {
			return ""
		}
		labels := make([]string, 0, len(check.tiers))
		for _, name := range check.tiers {
			labels = append(labels, strings.ToUpper(name[:1])+name[1:])
		}
		if len(labels) == 1 {
			return " for " + labels[0] + " tier"
		}
		return " for " + strings.Join(labels, ", ") + " tiers"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	if in.Revision != "" && in.Revision != rev {
		problem(w, 409, "Model file changed; compare current revision")
		return
	}
	approvedList := a.approvedConnections()
	for _, check := range checks {
		if !validEndpoint(check.connection) {
			problem(w, 400, "Select an approved connection"+labelFor(check))
			return
		}
		approved := false
		for _, connection := range approvedList {
			if connection == check.connection {
				approved = true
				break
			}
		}
		if !approved {
			problem(w, 400, "Connection is not approved or credential-bound"+labelFor(check))
			return
		}
		env, file, e := bindTierCredential(a.cfg, check.connection, true)
		if e != nil {
			problem(w, 400, "Connection configuration or credential unavailable"+labelFor(check))
			return
		}
		route := ModelRoute{Endpoint: check.connection, Model: "validation-only", CredentialEnv: env, CredentialFile: file, MaxTokens: 1}
		if _, e := credential(route); e != nil {
			problem(w, 400, "Connection configuration or credential unavailable"+labelFor(check))
			return
		}
	}
	if in.Tiers != nil || in.Models != nil {
		doc, err := decodeModelTextForConfig(b, a.cfg)
		if err != nil {
			problem(w, 500, "Model file unavailable")
			return
		}
		if in.Models != nil {
			if doc.Role != nil {
				rc := *doc.Role
				applyRoleModels(&rc, *in.Models)
				filterRoleBypass(&rc)
				if _, _, err = resolveRoleConfig(&rc, a.cfg, true); err != nil {
					problem(w, 400, "Model configuration or connection is invalid")
					return
				}
			} else {
				preview, _, _, err := prepareRoleMigration(doc, a.cfg, in.Models)
				if err != nil || !preview.Convertible {
					problem(w, 400, "Model configuration or connection is invalid")
					return
				}
			}
		} else {
			preview, _, _, err := prepareTierUpdate(b, doc, tierSelection{Connection: in.Connection, Tiers: in.Tiers}, a.cfg)
			if err != nil || !preview.Convertible {
				problem(w, 400, "Model configuration or connection is invalid")
				return
			}
		}
	}
	connections := make([]string, 0, len(checks))
	for _, check := range checks {
		connections = append(connections, check.connection)
	}
	response := map[string]any{"ok": true, "mode": "validation-only", "inference": false, "connections": connections,
		"message": "Connection configuration and credential availability validated; no inference request was sent."}
	if len(connections) == 1 {
		response["connection"] = connections[0]
	}
	respond(w, response)
}

type writingPreferencesResponse struct {
	Revision    string            `json:"revision"`
	Format      string            `json:"format"`
	Writable    bool              `json:"writable"`
	Preferences map[string]string `json:"preferences"`
	Inherited   map[string]string `json:"inherited"`
	Message     string            `json:"message,omitempty"`
}

func preferencesResponse(m *Models, rev, format string, message string) writingPreferencesResponse {
	resp := writingPreferencesResponse{Revision: rev, Format: format, Writable: format != "legacy",
		Preferences: map[string]string{}, Inherited: map[string]string{}, Message: message}
	for _, format := range preferenceFormats {
		key := preferenceDocKey(format)
		resp.Preferences[format] = m.Documents[key].Prompt
		if cat := category(key); cat != key {
			if prompt := m.Documents[cat].Prompt; prompt != "" {
				resp.Inherited[format] = prompt
			}
		}
	}
	return resp
}

func (a *App) getModelPreferences(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	doc, e := decodeModelTextForConfig(b, a.cfg)
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	respond(w, preferencesResponse(doc.Models, rev, doc.format(), ""))
}

func (a *App) putModelPreferences(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision    string             `json:"revision"`
		Confirm     bool               `json:"confirm"`
		Preferences map[string]*string `json:"preferences"`
	}
	if decode(w, r, &in) != nil || len(in.Preferences) == 0 {
		problem(w, 400, "Invalid writing preferences request")
		return
	}
	for format, value := range in.Preferences {
		known := false
		for _, allowed := range preferenceFormats {
			if format == allowed {
				known = true
				break
			}
		}
		if !known {
			problem(w, 400, "Unknown writing preference format")
			return
		}
		if value != nil && len(strings.TrimSpace(*value)) > 4000 {
			problem(w, 400, "Writing preference is too long")
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b, rev, e := a.currentModels()
	if e != nil || in.Revision != rev {
		problem(w, 409, "Model file changed; compare current revision")
		return
	}
	doc, e := decodeModelTextForConfig(b, a.cfg)
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	if doc.Legacy {
		problem(w, 409, "Convert model settings before editing writing preferences")
		return
	}
	var docs map[string]TierDocument
	var tc *TierConfig
	var encoded []byte
	if doc.Role != nil {
		if doc.Role.Documents == nil {
			doc.Role.Documents = map[string]TierDocument{}
		}
		docs = doc.Role.Documents
	} else {
		tc, e = decodeTierConfig(b)
		if e != nil {
			problem(w, 500, "Model file unavailable")
			return
		}
		if tc.Documents == nil {
			tc.Documents = map[string]TierDocument{}
		}
		docs = tc.Documents
	}
	var reset []string
	for format, value := range in.Preferences {
		key := preferenceDocKey(format)
		td := docs[key]
		if value == nil || strings.TrimSpace(*value) == "" {
			reset = append(reset, format)
			td.Prompt = ""
		} else {
			td.Prompt = strings.TrimSpace(*value)
		}
		if td.MaxRewrites == nil && td.AcceptancePolicy == "" && td.Prompt == "" && td.Writer == nil && td.Reviewer == nil && len(td.WriterEscalation) == 0 {
			delete(docs, key)
		} else {
			docs[key] = td
		}
	}
	if doc.Role != nil {
		encoded, e = encodeRoleConfig(doc.Role)
	} else {
		tc.Documents = docs
		encoded, e = encodeTierConfig(tc)
	}
	if e != nil || validateModelText(encoded, a.cfg) != nil {
		problem(w, 400, "Invalid writing preferences")
		return
	}
	if e = atomicFile(a.cfg.Models, encoded); e != nil {
		problem(w, 500, "Model file could not be replaced")
		return
	}
	_, newRev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "New file written; refresh to confirm revision")
		return
	}
	next, e := decodeModelTextForConfig(encoded, a.cfg)
	if e != nil {
		problem(w, 500, "Model file unavailable")
		return
	}
	resp := preferencesResponse(next.Models, newRev, next.format(), "")
	sort.Strings(reset)
	var notices []string
	for _, format := range reset {
		if res := resp.Inherited[format]; res != "" {
			cat := category(preferenceDocKey(format))
			notices = append(notices, format+" reset; inherited "+cat+" preference still applies")
		}
	}
	if len(notices) > 0 {
		resp.Message = strings.Join(notices, ". ") + "."
	}
	a.event("", "models", "Operator activated model revision "+newRev)
	respond(w, resp)
}
