// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
)

const creativeRoleFixture = `timeout_seconds = 240
max_response_bytes = 2097152
whole_input_bytes = 400000

[models.writing]
connection = "https://example.invalid/v1/chat/completions"
model = "creative-writer"
reasoning_effort = "medium"
max_tokens = 16000
context_tokens = 512000

[models.analysis_review]
connection = "https://example.invalid/v1/chat/completions"
model = "creative-reviewer"
reasoning_effort = "high"
max_tokens = 16000
context_tokens = 512000

[verifier]

[reviewer]
max_tokens = 8000
`

func TestCreativeDraftingSchemaAndValidation(t *testing.T) {
	valid := "\n[creative_drafting]\nreasoning_effort = \"low\"\ntemperature = 0.65\n"
	for name, content := range map[string]string{
		"role":   creativeRoleFixture + valid,
		"tier":   tierFixture + valid,
		"legacy": legacyFixture + valid,
	} {
		m, err := resolveStandaloneModelText([]byte(content))
		if err != nil {
			t.Fatalf("%s rejected valid creative_drafting: %v", name, err)
		}
		if m.CreativeDrafting == nil || m.CreativeDrafting.ReasoningEffort != "low" ||
			m.CreativeDrafting.Temperature == nil || *m.CreativeDrafting.Temperature != 0.65 {
			t.Fatalf("%s lost creative_drafting: %+v", name, m.CreativeDrafting)
		}
		if route := m.creativeDraftRoute("full"); route.ReasoningEffort != "low" || route.temperature == nil || *route.temperature != 0.65 {
			t.Fatalf("%s effective draft route wrong: %+v", name, route)
		}
		if route := m.writerRoute("full", 0); route.ReasoningEffort != "medium" || route.temperature != nil {
			t.Fatalf("%s normal writer mutated: %+v", name, route)
		}
		for _, route := range m.Routes() {
			if route.temperature != nil {
				t.Fatalf("%s exposed config-only draft route: %+v", name, route)
			}
		}
	}
	for _, table := range []string{
		"[creative_drafting]\nreasoning_effort = \"extreme\"\n",
		"[creative_drafting]\ntemperature = -0.01\n",
		"[creative_drafting]\ntemperature = 2.01\n",
		"[creative_drafting]\ntemperature = nan\n",
		"[creative_drafting]\ntemperature = inf\n",
		"[creative_drafting]\nseed = 1\n",
	} {
		if _, err := resolveStandaloneModelText([]byte(creativeRoleFixture + "\n" + table)); err == nil {
			t.Fatalf("accepted invalid creative_drafting: %s", table)
		}
	}
	for _, temp := range []float64{0, 2} {
		v := temp
		if err := validateCreativeDrafting(&CreativeDraftingConfig{Temperature: &v}); err != nil {
			t.Fatalf("rejected boundary temperature %v: %v", temp, err)
		}
	}
	for _, temp := range []float64{-0.01, 2.01, math.NaN(), math.Inf(1), math.Inf(-1)} {
		v := temp
		if validateCreativeDrafting(&CreativeDraftingConfig{Temperature: &v}) == nil {
			t.Fatalf("accepted invalid temperature %v", temp)
		}
	}
}

func TestCreativeDraftingDefaultTemperature(t *testing.T) {
	legacy, err := resolveStandaloneModelText([]byte(legacyFixture))
	if err != nil {
		t.Fatal(err)
	}
	if legacy.CreativeDrafting != nil {
		t.Fatal("legacy TOML gained creative_drafting settings")
	}
	if route := legacy.creativeDraftRoute("full"); route.ReasoningEffort != "medium" || route.temperature == nil || *route.temperature != defaultCreativeDraftTemperature {
		t.Fatalf("legacy effective draft route wrong: %+v", route)
	}
	if normal := legacy.writerRoute("full", 0); normal.temperature != nil {
		t.Fatalf("legacy normal writer gained temperature: %+v", normal)
	}

	zero := 0.0
	for _, tc := range []struct {
		name            string
		config          *CreativeDraftingConfig
		wantEffort      string
		wantTemperature float64
	}{
		{"missing config", nil, "medium", defaultCreativeDraftTemperature},
		{"nil temperature override", &CreativeDraftingConfig{ReasoningEffort: "low"}, "low", defaultCreativeDraftTemperature},
		{"explicit zero", &CreativeDraftingConfig{Temperature: &zero}, "medium", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]json.RawMessage
			m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				if err := json.Unmarshal(data, &raw); err != nil {
					t.Error(err)
					return
				}
				modelResponse(w, "Synthetic creation.")
			})
			m.Writer.ReasoningEffort = "medium"
			m.CreativeDrafting = tc.config
			initial := DocumentInput{Kind: "full", Title: "Synthetic", Evidence: []Evidence{{}}}
			_, receipt, err := m.Write(context.Background(), initial)
			if err != nil || receipt.ReasoningEffort != tc.wantEffort || receipt.Temperature == nil || *receipt.Temperature != tc.wantTemperature {
				t.Fatalf("initial receipt wrong: %+v %v", receipt, err)
			}
			var got float64
			if rawTemp, ok := raw["temperature"]; !ok || json.Unmarshal(rawTemp, &got) != nil || got != tc.wantTemperature {
				t.Fatalf("initial request temperature wrong: %s", raw["temperature"])
			}
		})
	}
}

func TestCreativeDraftingAPIContractAndWrites(t *testing.T) {
	endpoint := tierTestEndpoint
	t.Setenv("CREATIVE_KEY", "synthetic-secret")
	content := creativeRoleFixture + "\n[creative_drafting]\nreasoning_effort = \"low\"\ntemperature = 0.5\n"
	a, path := modelSettingsApp(t, content, []string{endpoint}, map[string]string{"CREATIVE_KEY": endpoint})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	read := modelCall(t, a, "GET", "/api/models", "")
	var got modelsReadResponse
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &got) != nil ||
		got.CreativeDrafting.ReasoningEffort != "low" || got.CreativeDrafting.Temperature == nil || *got.CreativeDrafting.Temperature != 0.5 {
		t.Fatalf("unexpected creative read: %d %s", read.Code, read.Body.String())
	}
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	models := roleSettings{
		Writing:        roleSetting{Connection: endpoint, Model: "creative-writer", ReasoningEffort: "medium"},
		AnalysisReview: roleSetting{Connection: endpoint, Model: "creative-reviewer", ReasoningEffort: "high"},
	}
	// Omitted creativeDrafting preserves the existing override and no-op revision.
	noOpBody, _ := json.Marshal(map[string]any{"revision": rev, "models": models})
	noOp := modelCall(t, a, "PUT", "/api/models", string(noOpBody))
	var noOpResp struct {
		Revision         string                   `json:"revision"`
		CreativeDrafting creativeDraftingSettings `json:"creativeDrafting"`
	}
	if noOp.Code != 200 || json.Unmarshal(noOp.Body.Bytes(), &noOpResp) != nil || noOpResp.Revision != rev ||
		noOpResp.CreativeDrafting.ReasoningEffort != "low" || noOpResp.CreativeDrafting.Temperature == nil || *noOpResp.CreativeDrafting.Temperature != 0.5 {
		t.Fatalf("unexpected creative no-op: %d %s", noOp.Code, noOp.Body.String())
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("creative no-op rewrote model file")
	}
	for _, invalid := range []any{
		map[string]any{"reasoningEffort": "extreme"},
		map[string]any{"temperature": -0.01},
		map[string]any{"temperature": 2.01},
		map[string]any{"temperature": "hot"},
		map[string]any{"reasoningEffort": "low", "seed": 1},
	} {
		body, _ := json.Marshal(map[string]any{"revision": rev, "models": models, "creativeDrafting": invalid})
		if w := modelCall(t, a, "PUT", "/api/models", string(body)); w.Code != 400 {
			t.Fatalf("accepted invalid creativeDrafting %v: %d %s", invalid, w.Code, w.Body.String())
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Fatal("rejected creative save rewrote model file")
		}
	}
	// Set an explicit override.
	setBody, _ := json.Marshal(map[string]any{"revision": rev, "models": models, "creativeDrafting": map[string]any{"reasoningEffort": "high", "temperature": 0.75}})
	set := modelCall(t, a, "PUT", "/api/models", string(setBody))
	if set.Code != 200 {
		t.Fatalf("creative set failed: %d %s", set.Code, set.Body.String())
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := decodeModelTextForConfig(written, a.cfg)
	if err != nil || doc.Role == nil || doc.Role.CreativeDrafting == nil ||
		doc.Role.CreativeDrafting.ReasoningEffort != "high" || doc.Role.CreativeDrafting.Temperature == nil || *doc.Role.CreativeDrafting.Temperature != 0.75 {
		t.Fatalf("creative override not written: %v %+v", err, doc)
	}
	_, rev, err = a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	// An omitted creativeDrafting preserves the override across a role edit.
	models.Writing.Model = "creative-writer-2"
	preserveBody, _ := json.Marshal(map[string]any{"revision": rev, "models": models})
	preserve := modelCall(t, a, "PUT", "/api/models", string(preserveBody))
	if preserve.Code != 200 {
		t.Fatalf("creative preserve save failed: %d %s", preserve.Code, preserve.Body.String())
	}
	written, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err = decodeModelTextForConfig(written, a.cfg)
	if err != nil || doc.Models.Writer.Model != "creative-writer-2" || doc.Role.CreativeDrafting == nil ||
		doc.Role.CreativeDrafting.ReasoningEffort != "high" || doc.Role.CreativeDrafting.Temperature == nil || *doc.Role.CreativeDrafting.Temperature != 0.75 {
		t.Fatalf("omitted creativeDrafting did not preserve override: %v %+v", err, doc)
	}
	_, rev, err = a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	clearBody, _ := json.Marshal(map[string]any{"revision": rev, "models": models, "creativeDrafting": map[string]any{"reasoningEffort": "", "temperature": nil}})
	clear := modelCall(t, a, "PUT", "/api/models", string(clearBody))
	if clear.Code != 200 {
		t.Fatalf("creative clear failed: %d %s", clear.Code, clear.Body.String())
	}
	written, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, err = decodeModelTextForConfig(written, a.cfg)
	if err != nil || doc.Role.CreativeDrafting != nil || doc.Models.CreativeDrafting != nil || bytes.Contains(written, []byte("creative_drafting")) {
		t.Fatalf("creative clear retained override: %v %s", err, written)
	}
	read = modelCall(t, a, "GET", "/api/models", "")
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &got) != nil ||
		got.CreativeDrafting.ReasoningEffort != "" || got.CreativeDrafting.Temperature != nil {
		t.Fatalf("unexpected cleared creative read: %d %s", read.Code, read.Body.String())
	}
}

func TestCreativeDraftingCapturedRequests(t *testing.T) {
	type captured struct {
		raw      map[string]json.RawMessage
		model    string
		effort   string
		messages []struct{ Content string }
	}
	var requests []captured
	m := modelFixture(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body captured
		if err := json.Unmarshal(data, &body.raw); err != nil {
			t.Error(err)
			return
		}
		_ = json.Unmarshal(body.raw["model"], &body.model)
		_ = json.Unmarshal(body.raw["reasoning_effort"], &body.effort)
		_ = json.Unmarshal(body.raw["messages"], &body.messages)
		requests = append(requests, body)
		if body.raw["response_format"] != nil {
			modelResponse(w, `{"edits":[]}`)
		} else {
			modelResponse(w, "Synthetic creation.")
		}
	})
	temp := 0.7
	m.Writer.ReasoningEffort = "medium"
	m.Reviewer.ReasoningEffort = "high"
	m.CreativeDrafting = &CreativeDraftingConfig{ReasoningEffort: "low", Temperature: &temp}
	initial := DocumentInput{Kind: "full", Title: "Synthetic", Evidence: []Evidence{{}}}
	_, receipt, err := m.Write(context.Background(), initial)
	if err != nil || receipt.ReasoningEffort != "low" || receipt.Temperature == nil || *receipt.Temperature != 0.7 {
		t.Fatalf("initial creative receipt: %+v %v", receipt, err)
	}
	variant := DocumentInput{Kind: "variant", Style: "snarky", Title: "Synthetic", Backbone: "Synthetic creation.", Evidence: []Evidence{{}}, Rewrite: 1}
	if _, receipt, err = m.Write(context.Background(), variant); err != nil || receipt.ReasoningEffort != "medium" || receipt.Temperature != nil {
		t.Fatalf("non-initial rewrite receipt: %+v %v", receipt, err)
	}
	targeted := DocumentInput{Kind: "full", Title: "Synthetic", Previous: "Synthetic creation.", Rewrite: 1, Evidence: []Evidence{{}}}
	if _, receipt, err = m.Write(context.Background(), targeted); err != nil || receipt.ReasoningEffort != "medium" || receipt.Temperature != nil {
		t.Fatalf("targeted rewrite receipt: %+v %v", receipt, err)
	}
	if len(requests) != 3 {
		t.Fatalf("unexpected writer request count: %d", len(requests))
	}
	check := func(i int, wantEffort string, wantTemp *float64) {
		t.Helper()
		r := requests[i]
		if r.model != "writer" || r.effort != wantEffort {
			t.Fatalf("request %d model/effort wrong: %+v", i, r)
		}
		rawTemp, hasTemp := r.raw["temperature"]
		if wantTemp == nil {
			if hasTemp {
				t.Fatalf("request %d unexpectedly carried temperature %s", i, rawTemp)
			}
			return
		}
		var gotTemp float64
		if !hasTemp || json.Unmarshal(rawTemp, &gotTemp) != nil || gotTemp != *wantTemp {
			t.Fatalf("request %d temperature wrong: %s", i, rawTemp)
		}
	}
	check(0, "low", &temp)
	check(1, "medium", nil)
	check(2, "medium", nil)

	// Limerick candidates use the creative route; selector does not.
	var limerickRequests []captured
	var limerickMu sync.Mutex
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		data, _ := io.ReadAll(req.Body)
		var body captured
		_ = json.Unmarshal(data, &body.raw)
		_ = json.Unmarshal(body.raw["model"], &body.model)
		_ = json.Unmarshal(body.raw["reasoning_effort"], &body.effort)
		_ = json.Unmarshal(body.raw["messages"], &body.messages)
		limerickMu.Lock()
		limerickRequests = append(limerickRequests, body)
		limerickMu.Unlock()
		if len(body.messages) != 2 || strings.HasPrefix(body.messages[0].Content, limerickSelectionVersion+"\n") {
			modelResponse(w, `{"winner":99}`)
			return
		}
		if !strings.HasPrefix(body.messages[0].Content, limerickCandidateVersion+"\n") {
			t.Error("unexpected limerick request")
			return
		}
		modelResponse(w, "They gathered their things by the gate\nAnd stole the lamp as their freight\nWith one final look\nAt the lamp that they took\nThey left with their light and their fate")
	}, 1)
	lim, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	lim.Writer.ReasoningEffort, lim.Reviewer.ReasoningEffort = "medium", "high"
	lim.CreativeDrafting = &CreativeDraftingConfig{ReasoningEffort: "low", Temperature: &temp}
	r.Documents = []Document{{Kind: "full", State: "accepted", Text: "The party left with the blue lantern.", Revision: 1}, {Kind: "limerick", State: "drafting", Max: 1}}
	d := findDoc(&r, "limerick")
	_ = a.selectLimerick(&r, d, lim, nil, nil)
	limerickMu.Lock()
	limerickGot := append([]captured(nil), limerickRequests...)
	limerickMu.Unlock()
	if len(limerickGot) != 4 {
		t.Fatalf("unexpected limerick request count: %d", len(limerickGot))
	}
	for i := 0; i < 3; i++ {
		r := limerickGot[i]
		if r.model != "writer" || r.effort != "low" {
			t.Fatalf("limerick candidate %d route wrong: %+v", i, r)
		}
		var gotTemp float64
		if raw, ok := r.raw["temperature"]; !ok || json.Unmarshal(raw, &gotTemp) != nil || gotTemp != 0.7 {
			t.Fatalf("limerick candidate %d temperature wrong: %s", i, raw)
		}
	}
	selector := limerickGot[3]
	if selector.model != "reviewer" || selector.effort != "high" || selector.raw["temperature"] != nil {
		t.Fatalf("limerick selector inherited creative route: %+v", selector)
	}
}
