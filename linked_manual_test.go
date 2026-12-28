// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type manualSchedulerMock struct {
	mu                             sync.Mutex
	server                         *httptest.Server
	slot, next                     SchedulerSession
	hasNext                        bool
	workflow                       SchedulerWorkflow
	claims, results, notes, patches int
	failStart, badStart            bool
}

var normalManualSRT = strings.Replace(fixtureSRT, "Bobby", "Bob", 1)

func manualLinkedWorkflow() (CampaignSettings, []CastMember, SchedulerWorkflow) {
	settings := CampaignSettings{Mode: "full", ObsidianFolder: "Linked", GuildID: "111", RecordingChannelID: "222"}
	cast := []CastMember{{DiscordID: "333", CharacterName: "GM", IsGM: true}, {DiscordID: "444", CharacterName: "PC"}}
	settingsRaw, _ := json.Marshal(settings)
	castRaw, _ := json.Marshal(cast)
	return settings, cast, SchedulerWorkflow{Status: "active", Settings: settingsRaw, Cast: castRaw, Rules: json.RawMessage(`[]`)}
}

func manualLinkedSlot() SchedulerSession {
	one := 1
	return SchedulerSession{ID: "slot", Number: &one, StartsAt: "2026-06-01T20:00:00Z", Duration: 60, Processing: SchedulerProcessing{Status: "pending"}}
}

func newManualSchedulerMock(t *testing.T, token string, workflow SchedulerWorkflow, slot SchedulerSession) *manualSchedulerMock {
	t.Helper()
	m := &manualSchedulerMock{workflow: workflow, slot: slot}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if req.Header.Get("Authorization") != "Bearer "+token {
			t.Error("wrong scheduler token")
			w.WriteHeader(403)
			return
		}
		switch req.Method + " " + req.URL.Path {
		case "GET /campaigns":
			_ = json.NewEncoder(w).Encode([]SchedulerCampaign{{ID: "campaign-1", Name: "Synthetic linked campaign", Status: "active"}})
		case "GET /campaigns/campaign-1/workflow":
			_ = json.NewEncoder(w).Encode(m.workflow)
		case "GET /campaigns/campaign-1/sessions":
			rows := []SchedulerSession{m.slot}
			if m.hasNext {
				rows = append(rows, m.next)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rows": rows, "more": false})
		case "PATCH /campaigns/campaign-1/next-content":
			m.patches++
			var patch SchedulerNextContent
			if err := json.NewDecoder(req.Body).Decode(&patch); err != nil || !m.hasNext || patch.SlotID != m.next.ID || m.next.Number == nil || patch.Number != *m.next.Number {
				t.Error("bad next content patch", err, patch)
				w.WriteHeader(400)
				return
			}
			if patch.Title != nil {
				m.next.Content.Title = *patch.Title
			}
			if patch.Teaser != nil {
				m.next.Content.Teaser = *patch.Teaser
			}
			w.WriteHeader(204)
		case "POST /campaigns/campaign-1/sessions/slot/processing/start":
			m.claims++
			if m.failStart {
				w.WriteHeader(500)
				return
			}
			if m.badStart {
				one := 1
				_ = json.NewEncoder(w).Encode(SchedulerStart{ID: "slot", CampaignID: "wrong", Number: &one, ProcessStatus: "processing", Attempts: 1})
				return
			}
			m.slot.Processing = SchedulerProcessing{Status: "processing", Attempts: 1}
			_ = json.NewEncoder(w).Encode(SchedulerStart{ID: "slot", CampaignID: "campaign-1", Number: m.slot.Number, ProcessStatus: "processing", Attempts: 1})
		case "PUT /campaigns/campaign-1/sessions/slot/processing/result":
			m.results++
			var result SchedulerResult
			if err := json.NewDecoder(req.Body).Decode(&result); err != nil || result.Attempt != 1 || result.Status != "succeeded" {
				t.Error("bad scheduler result", err, result)
				w.WriteHeader(400)
				return
			}
			m.slot.Processing = SchedulerProcessing{Status: result.Status, Attempts: result.Attempt, Reason: result.Reason}
			w.WriteHeader(204)
		case "PUT /campaigns/campaign-1/sessions/slot/processing/progress":
			w.WriteHeader(204)
		case "GET /campaigns/campaign-1/sessions/slot/notes":
			w.WriteHeader(404)
		case "POST /campaigns/campaign-1/sessions/slot/notes":
			m.notes++
			w.WriteHeader(500)
		default:
			t.Error("unexpected scheduler request", req.Method, req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *manualSchedulerMock) counts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claims, m.results
}

func manualLinkedApp(t *testing.T, autoPublish bool, m *manualSchedulerMock) *App {
	t.Helper()
	a := localTestApp(t)
	a.cfg.Automation, a.cfg.AutoCampaigns = false, nil
	a.cfg.AutoPublish = autoPublish
	a.cfg.FirstManagedDate = "2026-01-01"
	a.cfg.SchedulerURL = m.server.URL
	a.cfg.SchedulerTokenFile = a.cfg.DiscordClientSecretFile
	return a
}

func manualLinkedTestApp(t *testing.T, autoPublish bool) (*App, *manualSchedulerMock) {
	t.Helper()
	_, _, wf := manualLinkedWorkflow()
	m := newManualSchedulerMock(t, testClientSecret, wf, manualLinkedSlot())
	return manualLinkedApp(t, autoPublish, m), m
}

func manualLinkedArchive(t *testing.T, info string, srt string) []byte {
	t.Helper()
	b, err := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": info, "source.srt": srt}))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func waitManualWork(t *testing.T, a *App, id string) Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		busy := a.active[id]
		a.mu.Unlock()
		if !busy {
			r, err := a.load(id)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("manual automatic work did not finish")
	return Run{}
}

func TestLinkedManualUploadPrivateModes(t *testing.T) {
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	for i, extra := range []map[string]string{
		{},
		{"privateTest": "false"},
		{"privateTest": "true"},
	} {
		_, _, wf := manualLinkedWorkflow()
		slot := manualLinkedSlot()
		slot.ID = []string{"slot-a", "slot-b", "slot-c"}[i]
		m := newManualSchedulerMock(t, testClientSecret, wf, slot)
		a := localTestApp(t)
		a.cfg.Automation, a.cfg.AutoPublish, a.cfg.AutoCampaigns = true, true, []string{"campaign-1"}
		a.cfg.FirstManagedDate = "2099-01-01"
		a.cfg.TestMode = true
		a.cfg.SchedulerURL = m.server.URL
		a.cfg.SchedulerTokenFile = a.cfg.DiscordClientSecretFile
		fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": slot.ID}
		for k, v := range extra {
			fields[k] = v
		}
		r := localResult[Run](t, localUpload(t, a, fields, source))
		if !r.Private || r.Standalone || r.CampaignID == "campaign-1" || r.Attempt != 0 || !strings.Contains(r.Destination, "Private") {
			t.Fatal("test mode linked upload not private", r)
		}
		data, err := runData(r)
		if err != nil || data.ManualUpload {
			t.Fatal("test mode linked upload had live provenance", data, err)
		}
		if claims, results := m.counts(); claims != 0 || results != 0 {
			t.Fatal("test mode linked upload wrote to scheduler", claims, results)
		}
	}

	a, m := manualLinkedTestApp(t, true)
	for _, fields := range []map[string]string{
		{"linkedId": "campaign-1", "linkedSlot": "slot", "privateTest": "yes"},
		{"linkedId": "campaign-1", "linkedSlot": "slot", "privateTest": ""},
		{"campaign": "Synthetic table", "date": "2026-06-01", "number": "1", "privateTest": "true"},
	} {
		if w := localUpload(t, a, fields, source); w.Code != 400 {
			t.Fatal("invalid privateTest accepted", w.Code, w.Body.String())
		}
	}
	r := localResult[Run](t, localUpload(t, a, map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot", "privateTest": "true"}, source))
	if !r.Private || r.CampaignID == "campaign-1" || r.Status != "running" {
		t.Fatal("explicit private linked upload not private", r)
	}
	stored := waitManualWork(t, a, r.ID)
	if stored.Status == "running" || stored.Approved || stored.Attempt != 0 || len(stored.Receipts) != 0 {
		t.Fatal("private linked automatic drafting escaped isolation", stored.Status, stored.Receipts)
	}
	if claims, results := m.counts(); claims != 0 || results != 0 {
		t.Fatal("private linked upload wrote to scheduler", claims, results)
	}
}

func TestLinkedManualUploadLiveAutomaticAndReplay(t *testing.T) {
	a, m := manualLinkedTestApp(t, true)
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}

	// Terminal scheduler results and managed-date limits reject before admission.
	m.slot.Processing.Status = "succeeded"
	if w := localUpload(t, a, fields, source); w.Code != 409 {
		t.Fatal("terminal scheduler result admitted", w.Code, w.Body.String())
	}
	m.slot.Processing.Status = "pending"
	a.cfg.FirstManagedDate = "2027-01-01"
	if w := localUpload(t, a, fields, source); w.Code != 409 {
		t.Fatal("session before managed date admitted", w.Code, w.Body.String())
	}
	a.cfg.FirstManagedDate = "2026-01-01"
	if runs, err := a.runs(); err != nil || len(runs) != 0 {
		t.Fatal("rejected live upload created run", runs, err)
	}
	if archives, err := filepath.Glob(filepath.Join(a.cfg.State, "*.zip")); err != nil || len(archives) != 0 {
		t.Fatal("rejected live upload left archive", archives, err)
	}
	if claims, results := m.counts(); claims != 0 || results != 0 {
		t.Fatal("rejected live upload wrote to scheduler", claims, results)
	}

	r := localResult[Run](t, localUpload(t, a, fields, source))
	if r.Private || r.Standalone || r.CampaignID != "campaign-1" || r.Slot != "slot" || r.Number != 1 || r.Attempt != 0 {
		t.Fatal("live manual identity wrong", r)
	}
	stored := waitManualWork(t, a, r.ID)
	if stored.Status != "completed" || !stored.Approved || stored.OperatorAssisted || !cleanEdition(stored) || receiptState(stored, schedulerResultDestination) != "verified" {
		t.Fatal("live manual automatic work did not complete", stored.Status, stored.Reason, stored.Receipts)
	}
	data, err := runData(stored)
	if err != nil || !data.ManualUpload || data.LocalInbox || data.DriveID != "" || data.DriveParent != "" || data.DriveRevision != "" || data.SourceHash != hash(source) || receiptState(stored, driveTrashDestination) != "skipped" {
		t.Fatal("live manual provenance or cleanup wrong", data, stored.Receipts, err)
	}
	if claims, results := m.counts(); claims != 1 || results != 1 {
		t.Fatal("unexpected scheduler side effects", claims, results)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.Vault, "RPG", "Campaigns", "Linked", "Session 1", "Full.md")); err != nil {
		t.Fatal(err)
	}
	sourcePath := a.archivePath(stored)
	unchanged := func() {
		got, err := os.ReadFile(sourcePath)
		if err != nil || !bytes.Equal(got, source) {
			t.Fatal("manual upload source missing or changed", err)
		}
	}
	unchanged()
	if driveCleanupReady(stored, data) {
		t.Fatal("manual upload eligible for Drive cleanup")
	}
	version := stored.Version
	replay := localResult[Run](t, localUpload(t, a, fields, source))
	if replay.ID != stored.ID || replay.Version != version || replay.Status != "completed" {
		t.Fatal("exact same source replay did not return existing run", replay)
	}
	if claims, results := m.counts(); claims != 1 || results != 1 {
		t.Fatal("replay triggered scheduler work", claims, results)
	}
	different := manualLinkedArchive(t, strings.Replace(fixtureInfo, "xyz123", "different456", 1), normalManualSRT)
	if w := localUpload(t, a, fields, different); w.Code != 409 {
		t.Fatal("different recording accepted for same slot", w.Code)
	}
	different = manualLinkedArchive(t, fixtureInfo, strings.Replace(normalManualSRT, "Hello.", "Changed.", 1))
	if w := localUpload(t, a, fields, different); w.Code != 409 {
		t.Fatal("different source hash accepted for same slot", w.Code)
	}
	if runs, err := a.runs(); err != nil || len(runs) != 1 {
		t.Fatal("replay or conflict changed run catalog", runs, err)
	}
	a.cfg.LocalInbox, a.cfg.LocalCampaigns = "", nil
	a.cfg.DriveFolder, a.cfg.TrashAfterDelivery = "folder", true
	if err := a.trashAfterDelivery(&stored); err != nil || receiptState(stored, driveTrashDestination) != "skipped" {
		t.Fatal("manual upload cleanup after config switch", err, stored.Receipts)
	}
	unchanged()
}

func TestLinkedManualUploadUpdatesNextContentOnce(t *testing.T) {
	settings, cast, _ := manualLinkedWorkflow()
	settings.UpdateNextTitle, settings.UpdateNextTeaser = true, true
	settingsRaw, _ := json.Marshal(settings)
	castRaw, _ := json.Marshal(cast)
	wf := SchedulerWorkflow{Status: "active", Settings: settingsRaw, Cast: castRaw, Rules: json.RawMessage(`[]`)}
	m := newManualSchedulerMock(t, testClientSecret, wf, manualLinkedSlot())
	two := 2
	m.next = SchedulerSession{ID: "next-slot", Number: &two, StartsAt: "2099-01-01T20:00:00Z", Duration: 60, Content: SchedulerContent{Title: "Old title", Teaser: "Old teaser"}, Processing: SchedulerProcessing{Status: "pending"}}
	m.hasNext = true
	a := manualLinkedApp(t, true, m)
	fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	r := localResult[Run](t, localUpload(t, a, fields, source))
	stored := waitManualWork(t, a, r.ID)
	if stored.Status != "completed" || !stored.Approved || stored.OperatorAssisted || !cleanEdition(stored) || receiptState(stored, schedulerResultDestination) != "verified" || receiptState(stored, "Scheduler next content") != "verified" {
		t.Fatal("live manual next content work did not complete", stored.Status, stored.Reason, stored.Receipts)
	}
	data, err := runData(stored)
	var observed SchedulerSession
	if err != nil || json.Unmarshal(data.Next, &observed) != nil || observed.ID != "next-slot" || observed.Content.Title != "A greeting" || observed.Content.Teaser != "A synthetic tale." || observed.Content.TitleManual || observed.Content.TeaserManual {
		t.Fatal("next content readback not persisted", data, err)
	}
	m.mu.Lock()
	patches, next := m.patches, m.next
	m.mu.Unlock()
	if patches != 1 || next.Content.Title != "A greeting" || next.Content.Teaser != "A synthetic tale." || next.Content.TitleManual || next.Content.TeaserManual {
		t.Fatal("next content not updated once", patches, next.Content)
	}
	if claims, results := m.counts(); claims != 1 || results != 1 {
		t.Fatal("unexpected scheduler side effects", claims, results)
	}
	version := stored.Version
	replay := localResult[Run](t, localUpload(t, a, fields, source))
	if replay.ID != stored.ID || replay.Version != version || replay.Status != "completed" {
		t.Fatal("replay did not return completed run", replay)
	}
	m.mu.Lock()
	patches = m.patches
	m.mu.Unlock()
	if patches != 1 {
		t.Fatal("replay duplicated next content update", patches)
	}
	if claims, results := m.counts(); claims != 1 || results != 1 {
		t.Fatal("replay triggered scheduler work", claims, results)
	}
}

func TestLinkedManualUploadMappingConfirmationAndAutomaticPublish(t *testing.T) {
	a, m := manualLinkedTestApp(t, true)
	info := strings.NewReplacer("alice#0", "narr#0", "bob#0", "bystander#0").Replace(fixtureInfo)
	source := manualLinkedArchive(t, info, fixtureSRT)
	fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}
	r := localResult[Run](t, localUpload(t, a, fields, source))
	if r.Private || r.Status != "held" || len(r.Mapping) != 0 {
		t.Fatal("unmatched manual mapping not held", r)
	}
	duplicate := localResult[Run](t, localUpload(t, a, fields, source))
	if duplicate.ID != r.ID || duplicate.Version != r.Version || duplicate.Status != "held" {
		t.Fatal("exact duplicate changed held manual upload", duplicate, r)
	}
	a.mu.Lock()
	busy := a.active[r.ID]
	a.mu.Unlock()
	if busy {
		t.Fatal("held or duplicate manual upload launched work")
	}
	if claims, results := m.counts(); claims != 0 || results != 0 {
		t.Fatal("held manual upload wrote to scheduler", claims, results)
	}
	path := "/api/runs/" + r.ID + "/action"
	mapped := localResult[Run](t, localJSON(a, path, Action{Action: "map", Version: r.Version, ActionID: "manual-map-1", Mapping: map[string]string{"Alice": "333", "Bobby": "444"}}))
	if mapped.Status != "running" || mapped.OperatorAssisted {
		t.Fatal("mapping confirmation did not start unattended manual work", mapped)
	}
	stored := waitManualWork(t, a, r.ID)
	if stored.Status != "completed" || !stored.Approved || stored.OperatorAssisted || !cleanEdition(stored) || receiptState(stored, schedulerResultDestination) != "verified" {
		t.Fatal("mapping confirmation did not auto publish", stored.Status, stored.Reason, stored.Receipts)
	}
	if claims, results := m.counts(); claims != 1 || results != 1 {
		t.Fatal("unexpected scheduler side effects", claims, results)
	}
	// Exact duplicate returns the completed run without launching work.
	version := stored.Version
	replay := localResult[Run](t, localUpload(t, a, fields, source))
	if replay.ID != stored.ID || replay.Version != version || replay.Status != "completed" {
		t.Fatal("duplicate did not return existing run", replay)
	}
	// Viewing/reloading does not replay generation or publication.
	if w := localRequest(a, "GET", "/api/snapshot", nil, "", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	loaded, err := a.load(r.ID)
	if err != nil || loaded.Version != stored.Version || loaded.Status != "completed" {
		t.Fatal("view/reload replayed manual work", loaded, err)
	}
	if claims, results := m.counts(); claims != 1 || results != 1 {
		t.Fatal("view/reload/duplicate triggered scheduler work", claims, results)
	}
}

func TestLinkedManualUploadHonorsAutoPublishOptIn(t *testing.T) {
	a, m := manualLinkedTestApp(t, false)
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	r := localResult[Run](t, localUpload(t, a, map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}, source))
	stored := waitManualWork(t, a, r.ID)
	full := findDoc(&stored, "full")
	if stored.Private || stored.Approved || stored.Status != "review" || receiptState(stored, schedulerResultDestination) != "" || receiptState(stored, "Scheduler claim") != "" || full == nil || full.Text == "" {
		t.Fatal("manual upload released or claimed without AutoPublish opt-in", stored.Status, stored.Reason, stored.Receipts)
	}
	if claims, results := m.counts(); claims != 0 || results != 0 {
		t.Fatal("manual draft wrote scheduler without AutoPublish opt-in", claims, results)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.Vault, "RPG", "Campaigns", "Linked", "Session 1", "Full.md")); !os.IsNotExist(err) {
		t.Fatal("unapproved manual upload wrote vault", err)
	}
}

func TestLinkedManualUploadClaimReadbackUncertain(t *testing.T) {
	a, m := manualLinkedTestApp(t, true)
	m.mu.Lock()
	m.badStart = true
	m.mu.Unlock()
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	r := localResult[Run](t, localUpload(t, a, map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}, source))
	stored := waitManualWork(t, a, r.ID)
	if stored.Status != "interrupted" || stored.Approved || receiptState(stored, "Scheduler claim") != "intent" || len(stored.Receipts) != 1 {
		t.Fatal("uncertain claim was not held", stored.Status, stored.Reason, stored.Receipts)
	}
	if claims, results := m.counts(); claims != 1 || results != 0 {
		t.Fatal("uncertain claim side effects wrong", claims, results)
	}
	replay := localResult[Run](t, localUpload(t, a, map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}, source))
	if replay.ID != stored.ID || replay.Status != "interrupted" {
		t.Fatal("uncertain replay did not return existing run", replay)
	}
	if claims, results := m.counts(); claims != 1 || results != 0 {
		t.Fatal("uncertain replay retried claim", claims, results)
	}
	if _, err := os.Stat(a.archivePath(stored)); err != nil {
		t.Fatal("uncertain manual source missing", err)
	}
}
