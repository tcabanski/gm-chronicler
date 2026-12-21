// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func TestConfirmedMappingPersistenceAndExactReuse(t *testing.T) {
	a := publicationTestApp(t)
	a.cfg.TestMode = false
	a.cfg.State = t.TempDir()
	if _, err := a.db.Exec(`CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT); CREATE TABLE actions(id TEXT PRIMARY KEY,run TEXT,body_hash TEXT)`); err != nil {
		t.Fatal(err)
	}
	src := makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "conversation.srt": fixtureSRT})
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	r := Run{ID: "r", CampaignID: "c", Status: "held"}
	setData(&r, RunData{SourceHash: hash(b), Cast: []CastMember{{DiscordID: "333", IsGM: true}, {DiscordID: "444"}}})
	if err = os.WriteFile(a.archivePath(r), b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.save(&r, "admission", "synthetic"); err != nil {
		t.Fatal(err)
	}
	in := Action{Action: "map", ActionID: "synthetic-action-01", Version: r.Version, Mapping: map[string]string{"Alice": "333", "Bobby": "444"}}
	body, _ := json.Marshal(in)
	req := httptest.NewRequest("POST", "/api/runs/r/action", bytes.NewReader(body))
	req.SetPathValue("id", "r")
	w := httptest.NewRecorder()
	a.actionHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var raw string
	if err = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("c")).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var confirmed map[string]Identity
	if err = json.Unmarshal([]byte(raw), &confirmed); err != nil {
		t.Fatal(err)
	}
	if confirmed["Bobby"] != (Identity{Name: "bob#0", ID: "444"}) {
		t.Fatal("exact explicit track not persisted", confirmed)
	}
	if err = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("other")).Scan(&raw); err == nil {
		t.Fatal("confirmation leaked to another campaign")
	}
	s, err := LoadSource(src)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := reuseMapping(r, s, confirmed); err != nil || m["Bobby"] != "444" {
		t.Fatal(m, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Source)
	}{
		{"changed label", func(s *Source) { s.Cues[1].Speaker = "Bob" }},
		{"unlabeled", func(s *Source) { s.Cues[1].Speaker = "" }},
		{"changed track name", func(s *Source) { s.Info.Tracks[1].Name = "new#0" }},
		{"changed user", func(s *Source) { s.Info.Tracks[1].ID = "555" }},
		{"duplicate user", func(s *Source) { s.Info.Tracks[1].ID = s.Info.Tracks[0].ID }},
		{"duplicate name", func(s *Source) { s.Info.Tracks[1].Name = s.Info.Tracks[0].Name }},
		{"extra track", func(s *Source) { s.Info.Tracks = append(s.Info.Tracks, Identity{Name: "guest", ID: "666"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed, err := LoadSource(src)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(&changed)
			if _, err := reuseMapping(r, changed, confirmed); err == nil {
				t.Fatal("ambiguous or changed recording silently mapped")
			}
		})
	}
	if _, err := validateSourceMapping(r, s, map[string]string{"Alice": "333", "not Bobby": "444"}); err == nil {
		t.Fatal("implicit name lookup accepted")
	}
}

func TestFrozenAutomaticPolicy(t *testing.T) {
	r := Run{}
	settings := json.RawMessage(`{"mode":"full","notesDelivery":true}`)
	rules := json.RawMessage(`[{"id":"rule","duration":120,"pattern":"weekly","ordinal":null}]`)
	data := RunData{Settings: CampaignSettings{Mode: "full", NotesDelivery: true}, WorkflowSettings: settings, Rules: rules}
	setData(&r, data)
	if !frozenAutomaticPolicy(r, SchedulerWorkflow{Settings: settings, Rules: rules}) {
		t.Fatal("unchanged known policy held")
	}
	if frozenAutomaticPolicy(r, SchedulerWorkflow{Settings: settings, Rules: json.RawMessage(`[]`)}) {
		t.Fatal("changed recurrence policy accepted")
	}
	data.WorkflowSettings = json.RawMessage(`{"mode":"full","notesDelivery":true,"approvalRequired":true}`)
	if automaticPolicy(data) {
		t.Fatal("unknown approval policy interpreted as permission")
	}
	data.WorkflowSettings = settings
	data.Rules = json.RawMessage(`[{"manualApproval":true}]`)
	if automaticPolicy(data) {
		t.Fatal("unknown rule interpreted as permission")
	}
}

func TestUnattendedOptInAndCleanEdition(t *testing.T) {
	r := Run{CampaignID: "c"}
	a := &App{}
	if a.automaticEnabled(r) {
		t.Fatal("auto enabled by default")
	}
	a.cfg.Automation = true
	if a.automaticEnabled(r) {
		t.Fatal("nightly scheduling alone enabled editorial auto")
	}
	a.cfg.AutoCampaigns = []string{"c"}
	if !a.automaticEnabled(r) || a.cfg.AutoPublish {
		t.Fatal("campaign opt-in should not imply auto publication")
	}
	for _, other := range []Run{{CampaignID: "different"}, {CampaignID: "c", Private: true}, {CampaignID: "c", OperatorAssisted: true}} {
		if a.automaticEnabled(other) {
			t.Fatal("unattended ineligible run", other)
		}
	}
	a.cfg.TestMode = true
	if a.automaticEnabled(r) {
		t.Fatal("test mode unattended work")
	}
	for _, k := range []string{"full", "snarky", "limerick", "campaign so far", "teaser"} {
		r.Documents = append(r.Documents, Document{Kind: k, State: "accepted", Review: json.RawMessage(`{"verdict":"clean","findings":[]}`)})
	}
	if !cleanEdition(r) {
		t.Fatal("clean edition not accepted")
	}
	for _, state := range []string{"held", "accepted with warnings", "omitted", "drafting"} {
		r.Documents[1].State = state
		if cleanEdition(r) {
			t.Fatal("unclean state accepted", state)
		}
	}
	r.Documents[1].State = "accepted"
	r.Documents[1].Review = json.RawMessage(`{"verdict":"clean"}`)
	if cleanEdition(r) {
		t.Fatal("malformed review accepted")
	}
	r.Documents = r.Documents[:4]
	if cleanEdition(r) {
		t.Fatal("missing document accepted")
	}
}

func TestAutomaticLiveEdition(t *testing.T) {
	models := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		switch in.Model {
		case "evidence":
			modelResponse(w, `{"coverage":[{"cue":1,"status":"evidence"},{"cue":2,"status":"no_event"},{"cue":3,"status":"no_event"}],"facts":[{"fact":"Someone says hello.","citations":[{"cue":1,"quote":"Hello."}]}]}`)
		case "writer":
			var d DocumentInput
			if err := json.Unmarshal([]byte(in.Messages[1].Content), &d); err != nil {
				t.Error(err)
				return
			}
			switch {
			case d.Style == "limerick":
				modelResponse(w, "One\nTwo\nThree\nFour\nFive")
			case d.Kind == "teaser":
				modelResponse(w, "A greeting\n\nA synthetic tale.")
			default:
				modelResponse(w, "The party exchanged greetings.")
			}
		case "reviewer":
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model")
		}
	})
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	modelBytes, err := toml.Marshal(models)
	if err != nil {
		t.Fatal(err)
	}
	settings := CampaignSettings{Mode: "full", ObsidianFolder: "Synthetic", GuildID: "111", RecordingChannelID: "222"}
	cast := []CastMember{{DiscordID: "333", IsGM: true, CharacterName: "GM"}, {DiscordID: "444", CharacterName: "PC"}}
	settingsRaw, _ := json.Marshal(settings)
	castRaw, _ := json.Marshal(cast)
	rules := json.RawMessage(`[]`)
	wf := SchedulerWorkflow{Status: "active", Settings: settingsRaw, Cast: castRaw, Rules: rules}
	one := 1
	slot := SchedulerSession{ID: "slot", Number: &one, StartsAt: "2026-06-01T20:00:00Z", Duration: 60, Processing: SchedulerProcessing{Status: "pending"}}
	var mu sync.Mutex
	claims, results := 0, 0
	scheduler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v1/campaigns/c/workflow":
			json.NewEncoder(w).Encode(wf)
		case "GET /api/v1/campaigns/c/sessions":
			json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{slot}, "more": false})
		case "POST /api/v1/campaigns/c/sessions/slot/processing/start":
			claims++
			slot.Processing = SchedulerProcessing{Status: "processing", Attempts: 1}
			json.NewEncoder(w).Encode(SchedulerStart{ID: "slot", CampaignID: "c", Number: &one, ProcessStatus: "processing", Attempts: 1})
		case "PUT /api/v1/campaigns/c/sessions/slot/processing/result":
			results++
			var result SchedulerResult
			if err := json.NewDecoder(req.Body).Decode(&result); err != nil || result.Attempt != 1 || result.Status != "succeeded" {
				t.Error("bad result", err, result)
			}
			slot.Processing = SchedulerProcessing{Status: result.Status, Attempts: result.Attempt, Reason: result.Reason}
			w.WriteHeader(204)
		case "PUT /api/v1/campaigns/c/sessions/slot/processing/progress":
			w.WriteHeader(204)
		default:
			t.Error("unexpected scheduler request", req.Method, req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer scheduler.Close()
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0700); err != nil {
		t.Fatal(err)
	}
	a, err := openApp(Config{State: filepath.Join(dir, "state"), Vault: vault, Models: write("models.toml", modelBytes), Operator: "operator", PasswordFile: write("pw", []byte("synthetic-password-only")), Automation: true, AutoCampaigns: []string{"c"}, AutoPublish: true, FirstManagedDate: "2026-01-01", SchedulerURL: scheduler.URL + "/api/v1", SchedulerTokenFile: write("scheduler", []byte("synthetic")), ModelEndpoints: models.AllowedEndpoints, ModelCredentials: map[string]string{"CHRONICLER_TEST_KEY": models.Writer.Endpoint}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	archive := makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "source.srt": fixtureSRT})
	s, err := LoadSource(archive)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	r := Run{ID: randomID(), CampaignID: "c", Slot: "slot", Number: 1, Status: "held", Source: sourceView(s), ModelRevision: rev}
	setData(&r, RunData{Settings: settings, WorkflowSettings: settingsRaw, Rules: rules, Cast: cast, StartsAt: slot.StartsAt, Duration: slot.Duration, DriveID: "synthetic", DriveRevision: "rev", SourceHash: hash(b)})
	if err := os.WriteFile(a.archivePath(r), b, 0600); err != nil {
		t.Fatal(err)
	}
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := rememberMapping(tx, "c", map[string]Identity{"Alice": s.Info.Tracks[0], "Bobby": s.Info.Tracks[1]}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := a.save(&r, "admission", "synthetic"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	err = a.startAutomaticLocked(&r, s)
	a.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "running" {
		t.Fatal("automatic work was not admitted", r.Status, r.Reason)
	}
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		busy := a.active[r.ID]
		a.mu.Unlock()
		if !busy {
			break
		}
		select {
		case <-deadline:
			t.Fatal("automatic work did not finish")
		case <-ticker.C:
		}
	}
	stored, err := a.load(r.ID)
	if err != nil || stored.Status != "completed" || !stored.Approved || stored.OperatorAssisted || !cleanEdition(stored) || receiptState(stored, schedulerResultDestination) != "verified" {
		t.Fatal("automatic work not completed", stored.Status, stored.Reason, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if claims != 1 || results != 1 {
		t.Fatal("unexpected scheduler side effects", claims, results)
	}
	if _, err := os.Stat(filepath.Join(vault, "RPG", "Campaigns", "Synthetic", "Session 1", "Full.md")); err != nil {
		t.Fatal(err)
	}
}
