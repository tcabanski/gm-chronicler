// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

var preferenceFormats = []string{"full", "snarky", "dramatic", "limerick", "cumulative", "teaser"}

const readOnlyModelSettingsMessage = "Update models.toml on the server to edit these settings."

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

type modelSettingsRequest struct {
	Revision         string          `json:"revision"`
	Models           *roleSettings   `json:"models,omitempty"`
	CreativeDrafting json.RawMessage `json:"creativeDrafting,omitempty"`
}

type modelsReadResponse struct {
	Revision         string                   `json:"revision"`
	Format           string                   `json:"format"`
	Models           *roleSettings            `json:"models,omitempty"`
	CreativeDrafting creativeDraftingSettings `json:"creativeDrafting"`
	Connections      []string                 `json:"connections"`
	Overrides        []ModelOverride          `json:"overrides,omitempty"`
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
	var ms roleSettings
	if doc.Role != nil {
		ms = roleSettingsFromConfig(doc.Role)
	} else {
		ms = roleSettingsFromModels(doc.Models)
	}
	respond(w, modelsReadResponse{Revision: rev, Format: doc.format(), Models: &ms,
		CreativeDrafting: creativeDraftingFromConfig(doc.Models.CreativeDrafting),
		Connections: a.approvedConnections(), Overrides: doc.Overrides})
}

func (a *App) putModels(w http.ResponseWriter, r *http.Request) {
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
	if doc.Role == nil {
		problem(w, 409, readOnlyModelSettingsMessage)
		return
	}
	var in modelSettingsRequest
	if decode(w, r, &in) != nil {
		problem(w, 400, "Invalid model configuration request")
		return
	}
	if rev != in.Revision {
		problem(w, 409, "Model file changed; compare current revision")
		return
	}
	if in.Models == nil {
		problem(w, 400, "Invalid model configuration request")
		return
	}
	if err := validateRoleSettings(*in.Models); err != nil {
		problem(w, 400, err.Error())
		return
	}
	currentCreative := creativeDraftingFromConfig(doc.Role.CreativeDrafting)
	nextCreative := currentCreative
	creativePresent := len(in.CreativeDrafting) != 0
	if creativePresent {
		parsed, err := decodeCreativeDraftingJSON(in.CreativeDrafting)
		if err != nil {
			problem(w, 400, "Invalid model configuration request")
			return
		}
		if err := validateCreativeDraftingSettings(parsed); err != nil {
			problem(w, 400, err.Error())
			return
		}
		nextCreative = parsed
	}
	if roleSettingsFromConfig(doc.Role) == *in.Models && sameCreativeDrafting(currentCreative, nextCreative) {
		respond(w, map[string]any{"revision": rev, "overrides": doc.Overrides, "creativeDrafting": currentCreative})
		return
	}
	rc := *doc.Role
	applyRoleModels(&rc, *in.Models)
	if creativePresent {
		rc.CreativeDrafting = creativeDraftingConfigFromSettings(nextCreative)
	}
	filterRoleBypass(&rc)
	if _, _, err := resolveRoleConfig(&rc, a.cfg, true); err != nil {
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
	respond(w, map[string]any{"revision": newRev, "overrides": roleOverrides(&rc), "creativeDrafting": creativeDraftingFromConfig(rc.CreativeDrafting)})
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
	resp := writingPreferencesResponse{Revision: rev, Format: format, Writable: format == "models",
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
	if doc.Role == nil {
		problem(w, 409, readOnlyModelSettingsMessage)
		return
	}
	var in struct {
		Revision    string             `json:"revision"`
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
	if in.Revision != rev {
		problem(w, 409, "Model file changed; compare current revision")
		return
	}
	if doc.Role.Documents == nil {
		doc.Role.Documents = map[string]TierDocument{}
	}
	docs := doc.Role.Documents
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
	encoded, e := encodeRoleConfig(doc.Role)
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
