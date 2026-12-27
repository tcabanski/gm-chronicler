// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLinkedPrivateImport(t *testing.T) {
	a := localTestApp(t)
	a.cfg.Automation, a.cfg.AutoPublish = true, true
	a.cfg.AutoCampaigns = []string{"campaign-1"}
	a.cfg.FirstManagedDate = "2099-01-01" // Private imports need not be managed.
	a.loc = time.FixedZone("synthetic offset", 6*60*60)
	settings := CampaignSettings{Mode: "full", ObsidianFolder: "Linked", GuildID: "111", RecordingChannelID: "222", NotesDelivery: true, FoundryPosting: true}
	cast := []CastMember{{DiscordID: "333", CharacterName: "Synthetic GM", IsGM: true}, {DiscordID: "444", CharacterName: "Synthetic PC"}}
	settingsRaw, _ := json.Marshal(settings)
	castRaw, _ := json.Marshal(cast)
	wf := SchedulerWorkflow{Status: "active", Settings: settingsRaw, Cast: castRaw, Rules: json.RawMessage(`[]`)}
	one, zero := 1, 0
	slot := SchedulerSession{ID: "slot", Number: &one, StartsAt: "2026-06-01T20:00:00Z", Duration: 60, Content: SchedulerContent{Title: "Synthetic title"}, Processing: SchedulerProcessing{Status: "succeeded", Attempts: 2}}
	other := slot
	other.ID, other.Number, other.StartsAt = "earlier", &zero, "2026-05-01T20:00:00Z"
	skipped := slot
	skipped.ID, skipped.Skipped = "skipped", true
	future := slot
	future.ID, future.StartsAt = "future", time.Now().Add(24*time.Hour).Format(time.RFC3339)
	unnumbered := slot
	unnumbered.ID, unnumbered.Number = "unnumbered", nil
	var unavailable, inactive atomic.Bool
	scheduler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.Header.Get("Authorization") != "Bearer "+a.clientSecret {
			t.Error("unexpected scheduler access", req.Method, req.URL.Path)
			w.WriteHeader(403)
			return
		}
		if unavailable.Load() {
			w.WriteHeader(503)
			return
		}
		switch req.URL.Path {
		case "/campaigns":
			status := "active"
			if inactive.Load() {
				status = "archived"
			}
			json.NewEncoder(w).Encode([]SchedulerCampaign{{ID: "campaign-1", Name: "Synthetic linked campaign", Status: status}})
		case "/campaigns/campaign-1/workflow":
			json.NewEncoder(w).Encode(wf)
		case "/campaigns/campaign-1/sessions":
			switch req.URL.Query().Get("offset") {
			case "0":
				json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{other, skipped, future}, "more": true})
			case "3":
				json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{slot, unnumbered}, "more": false})
			default:
				t.Error("unexpected pagination", req.URL.RawQuery)
				w.WriteHeader(400)
			}
		default:
			t.Error("unexpected scheduler path", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer scheduler.Close()
	a.cfg.SchedulerURL, a.cfg.SchedulerTokenFile = scheduler.URL, a.cfg.DiscordClientSecretFile
	ctxPath := filepath.Join(a.cfg.Vault, "RPG", "Campaigns", settings.ObsidianFolder)
	if err := os.MkdirAll(ctxPath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctxPath, "Cast.md"), []byte("Frozen linked context"), 0600); err != nil {
		t.Fatal(err)
	}
	path := "/api/campaigns/campaign-1/sessions"
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	if w.Code != 401 {
		t.Fatal("sessions not authenticated", w.Code)
	}
	sessions := localResult[[]linkedSession](t, localRequest(a, "GET", path, nil, "", ""))
	if len(sessions) != 2 || sessions[0].ID != slot.ID || sessions[0].Number != one || sessions[0].Date != "2026-06-02" || sessions[0].Title != "Synthetic title" || sessions[1].ID != other.ID {
		t.Fatal(sessions)
	}
	archive := func(info string) []byte {
		b, err := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": info, "source.srt": fixtureSRT}))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	source := archive(fixtureInfo)
	for name, fields := range map[string]map[string]string{
		"partial":          {"linkedId": "campaign-1"},
		"empty linked":     {"linkedId": "", "linkedSlot": "", "campaign": "manual", "number": "1", "date": "2026-06-01"},
		"mixed standalone": {"linkedId": "campaign-1", "linkedSlot": "slot", "standaloneId": ""},
		"client number":    {"linkedId": "campaign-1", "linkedSlot": "slot", "number": "1"},
		"client route":     {"linkedId": "campaign-1", "linkedSlot": "slot", "recordingChannelId": "222"},
	} {
		t.Run(name, func(t *testing.T) {
			if w := localUpload(t, a, fields, source); w.Code != 400 {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot", "dramatic": "off", "privateTest": "true"}
	fields["linkedId"] = "wrong-campaign"
	if w := localUpload(t, a, fields, source); w.Code != 404 {
		t.Fatal("Wrong campaign admitted", w.Code)
	}
	fields["linkedId"] = "campaign-1"
	for name, b := range map[string][]byte{
		"subtitles":     []byte(fixtureSRT),
		"wrong guild":   archive(strings.Replace(fixtureInfo, "(111)", "(999)", 1)),
		"wrong channel": archive(strings.Replace(fixtureInfo, "(222)", "(999)", 1)),
		"wrong time":    archive(strings.Replace(fixtureInfo, "20:00:00", "22:00:00", 1)),
	} {
		t.Run(name, func(t *testing.T) {
			if w := localUpload(t, a, fields, b); w.Code < 400 || w.Code >= 500 {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	for _, id := range []string{"future", "skipped", "unnumbered", "missing"} {
		fields["linkedSlot"] = id
		if w := localUpload(t, a, fields, source); w.Code < 400 || w.Code >= 500 {
			t.Fatal(id, w.Code)
		}
	}
	fields["linkedSlot"] = "slot"
	inactive.Store(true)
	if sessions := localResult[[]linkedSession](t, localRequest(a, "GET", path, nil, "", "")); len(sessions) != 2 {
		t.Fatal("Archived campaign session lookup unavailable", sessions)
	}
	if w := localUpload(t, a, fields, source); w.Code != 409 {
		t.Fatal("Inactive linked campaign admitted", w.Code)
	}
	inactive.Store(false)
	unavailable.Store(true)
	if w := localRequest(a, "GET", path, nil, "", ""); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if w := localUpload(t, a, fields, source); w.Code != 503 {
		t.Fatal(w.Code)
	}
	if runs, err := a.runs(); err != nil || len(runs) != 0 {
		t.Fatal(runs, err)
	}
	if archives, err := filepath.Glob(filepath.Join(a.cfg.State, "*.zip")); err != nil || len(archives) != 0 {
		t.Fatal(archives, err)
	}
	unavailable.Store(false)
	// Existing live mapping may be reused without granting any live authority.
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = rememberMapping(tx, "campaign-1", map[string]Identity{"Alice": {Name: "alice#0", ID: "333"}, "Bobby": {Name: "bob#0", ID: "444"}}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	r := localResult[Run](t, localUpload(t, a, fields, source))
	if !r.Private || r.Standalone || r.Attempt != 0 || r.Campaign != "Synthetic linked campaign" || r.CampaignID == "campaign-1" || r.Slot != slot.ID || r.Number != one || r.Date != "2026-06-02" || r.Status != "ready" || r.Mapping["Bobby"] != "444" || !strings.Contains(r.Destination, "Private") || r.Internal != nil || len(r.Receipts) != 0 {
		t.Fatal(r)
	}
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	d, err := runData(stored)
	if err != nil || d.LinkedCampaignID != "campaign-1" || d.Settings != settings || len(d.Cast) != 2 || d.StartsAt != slot.StartsAt || d.Duration != slot.Duration || string(d.Rules) != "[]" || string(d.WorkflowSettings) != string(settingsRaw) || d.SourceHash != hash(source) || d.DriveID != "" || !d.Dramatic || !strings.Contains(d.Context, "Frozen linked context") {
		t.Fatal(d, err)
	}
	if err := a.verifySource(stored); err != nil {
		t.Fatal(err)
	}
	if w := localUpload(t, a, fields, source); w.Code != 409 {
		t.Fatal("duplicate linked upload", w.Code)
	}
	// Same Scheduler slot remains available to the separate managed namespace.
	managed := Run{ID: randomID(), CampaignID: "campaign-1", Slot: slot.ID, Status: "waiting"}
	if err := a.save(&managed, "test", "synthetic managed slot"); err != nil {
		t.Fatal(err)
	}
	unavailable.Store(true)
	if _, err := a.validateMapping(&stored, stored.Mapping); err != nil {
		t.Fatal("frozen mapping requires live scheduler", err)
	}
	if cues, err := a.cues(stored); err != nil || cues[0].Speaker != "GM (Synthetic GM)" || cues[1].Speaker != "Synthetic PC" {
		t.Fatal("private linked drafting lost frozen cast", cues, err)
	}
	var mappingBefore, mappingAfter string
	if err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("campaign-1")).Scan(&mappingBefore); err != nil {
		t.Fatal(err)
	}
	// Manual private confirmation must not write either live or private mappings.
	mapped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "map", Version: r.Version, ActionID: "linked-confirm", Mapping: map[string]string{"Alice": "444", "Bobby": "333"}}))
	if mapped.Mapping["Bobby"] != "333" {
		t.Fatal(mapped)
	}
	if err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("campaign-1")).Scan(&mappingAfter); err != nil || mappingBefore != mappingAfter {
		t.Fatal("Live mapping changed", err)
	}
	var count int
	if err := a.db.QueryRow(`SELECT count(*) FROM settings WHERE key=?`, mappingKey(r.CampaignID)).Scan(&count); err != nil || count != 0 {
		t.Fatal("Private mapping persisted", count, err)
	}
	unavailable.Store(false)
	fields["linkedSlot"] = other.ID
	// Changed recording track set cannot reuse mapping or bypass the roster.
	changed := strings.ReplaceAll(strings.ReplaceAll(fixtureInfo, "2026-06-01", "2026-05-01"), "(444)", "(555)")
	held := localResult[Run](t, localUpload(t, a, fields, archive(changed)))
	if held.Status != "held" || len(held.Mapping) != 0 || !held.Private {
		t.Fatal(held)
	}
	if w := localJSON(a, "/api/runs/"+held.ID+"/action", Action{Action: "map", Version: held.Version, ActionID: "invalid-linked-confirm", Mapping: map[string]string{"Alice": "333", "Bobby": "555"}}); w.Code != 409 {
		t.Fatal("Unrostered recording track accepted", w.Code)
	}
}
