// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"database/sql"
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

func runtimeTestModeConfig(t *testing.T, dir string, testMode bool) Config {
	t.Helper()
	vault := filepath.Join(dir, "vault")
	if err := os.MkdirAll(vault, 0700); err != nil {
		t.Fatal(err)
	}
	return testAuthConfig(t, dir, Config{
		State:    filepath.Join(dir, "state"),
		Vault:    vault,
		Models:   "models.example.toml",
		TestMode: testMode,
		ModelEndpoints: []string{"https://example.invalid/v1/chat/completions"},
		ModelCredentials: map[string]string{
			"/run/secrets/model_api_key": "https://example.invalid/v1/chat/completions",
		},
	})
}

func openRuntimeTestModeApp(t *testing.T, cfg Config) *App {
	t.Helper()
	a, err := openApp(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func testModeRequest(a *App, body, csrf string) *httptest.ResponseRecorder {
	req := testAuthRequest(a, httptest.NewRequest(http.MethodPut, "/api/settings/test-mode", strings.NewReader(body)), csrf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	return w
}

func testModeSnapshot(t *testing.T, a *App) (bool, string) {
	t.Helper()
	w := localRequest(a, http.MethodGet, "/api/snapshot", nil, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("snapshot status %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		TestMode        bool   `json:"testMode"`
		TestModeBlocked string `json:"testModeBlocked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.TestMode, out.TestModeBlocked
}

func storedTestMode(t *testing.T, a *App) (string, bool) {
	t.Helper()
	var value string
	err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, testModeSettingKey).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return value, true
}

func testModeEvents(t *testing.T, a *App) int {
	t.Helper()
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE stage='test mode'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTestModeRuntimeSettingAuthValidationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfg := runtimeTestModeConfig(t, dir, true)
	a := openRuntimeTestModeApp(t, cfg)
	if !a.testModeEnabled() || a.cfg.TestMode != true {
		t.Fatal("TOML bootstrap default was not used")
	}
	if mode, blocked := testModeSnapshot(t, a); !mode || blocked != "" {
		t.Fatalf("unexpected initial snapshot: %v %q", mode, blocked)
	}

	// Guarded route: session and CSRF are required before any mutation.
	unauthenticated := httptest.NewRecorder()
	a.routes().ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodPut, "/api/settings/test-mode", strings.NewReader("false")))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status %d: %s", unauthenticated.Code, unauthenticated.Body.String())
	}
	if w := testModeRequest(a, "false", "wrong-csrf"); w.Code != http.StatusForbidden {
		t.Fatalf("wrong CSRF status %d: %s", w.Code, w.Body.String())
	}
	crossSite := testAuthRequest(a, httptest.NewRequest(http.MethodPut, "/api/settings/test-mode", strings.NewReader("false")), testCSRF)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, crossSite)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site status %d: %s", w.Code, w.Body.String())
	}
	for _, body := range []string{"", `"false"`, "0", "null", "{}", `{"testMode":false}`, "false true"} {
		if w := testModeRequest(a, body, testCSRF); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %q status %d: %s", body, w.Code, w.Body.String())
		}
	}
	if value, ok := storedTestMode(t, a); ok || testModeEvents(t, a) != 0 || !a.testModeEnabled() {
		t.Fatal("rejected requests changed saved or effective Test mode", value, ok)
	}

	if w := testModeRequest(a, "false", testCSRF); w.Code != http.StatusOK {
		t.Fatalf("save false status %d: %s", w.Code, w.Body.String())
	}
	if a.testModeEnabled() || a.cfg.TestMode != true {
		t.Fatal("runtime override did not apply without changing bootstrap config")
	}
	if value, ok := storedTestMode(t, a); !ok || value != "false" {
		t.Fatal("stored override", value, ok)
	}
	if testModeEvents(t, a) != 1 {
		t.Fatal("test mode activity event was not persisted")
	}
	if mode, blocked := testModeSnapshot(t, a); mode || blocked != "" {
		t.Fatalf("snapshot did not reflect saved state: %v %q", mode, blocked)
	}
	a.close()

	// Saved override survives restart and still takes precedence over TOML.
	b := openRuntimeTestModeApp(t, cfg)
	if b.testModeEnabled() || b.cfg.TestMode != true {
		t.Fatal("runtime override did not survive restart")
	}
	if w := testModeRequest(b, "true", testCSRF); w.Code != http.StatusOK {
		t.Fatalf("save true status %d: %s", w.Code, w.Body.String())
	}
	b.close()
	cfg.TestMode = false
	c := openRuntimeTestModeApp(t, cfg)
	defer c.close()
	if !c.testModeEnabled() || c.cfg.TestMode != false {
		t.Fatal("stored override did not take precedence over changed TOML default")
	}
}

func TestTestModeInvalidStoredValueFailsClosed(t *testing.T) {
	dir := t.TempDir()
	cfg := runtimeTestModeConfig(t, dir, false)
	a := openRuntimeTestModeApp(t, cfg)
	if a.testModeEnabled() {
		t.Fatal("false bootstrap default was not used")
	}
	if _, err := a.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, testModeSettingKey, "invalid"); err != nil {
		t.Fatal(err)
	}
	a.close()

	b := openRuntimeTestModeApp(t, cfg)
	defer b.close()
	if !b.testModeEnabled() {
		t.Fatal("invalid stored Test mode did not fail closed")
	}
	if w := testModeRequest(b, "false", testCSRF); w.Code != http.StatusOK || b.testModeEnabled() {
		t.Fatalf("valid save did not repair invalid stored value: %d %s", w.Code, w.Body.String())
	}
	if value, ok := storedTestMode(t, b); !ok || value != "false" {
		t.Fatal("repaired stored value", value, ok)
	}
}

func TestTestModeBusyGuardsRejectWithoutChanges(t *testing.T) {
	cfg := runtimeTestModeConfig(t, t.TempDir(), false)
	a := openRuntimeTestModeApp(t, cfg)
	defer a.close()
	reject := func(reason string) {
		t.Helper()
		if mode, blocked := testModeSnapshot(t, a); mode || blocked != reason {
			t.Fatalf("snapshot before busy toggle: mode=%v blocked=%q want=%q", mode, blocked, reason)
		}
		events := testModeEvents(t, a)
		w := testModeRequest(a, "true", testCSRF)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), reason) {
			t.Fatalf("busy toggle status %d: %s", w.Code, w.Body.String())
		}
		if a.testModeEnabled() || a.cfg.TestMode {
			t.Fatal("rejected busy toggle changed effective mode")
		}
		if value, ok := storedTestMode(t, a); ok {
			t.Fatal("rejected busy toggle stored override", value)
		}
		if testModeEvents(t, a) != events {
			t.Fatal("rejected busy toggle wrote activity event")
		}
	}

	a.mu.Lock()
	a.scanning = true
	a.mu.Unlock()
	reject(testModeScanBusy)
	a.mu.Lock()
	a.scanning = false
	a.mu.Unlock()

	a.mu.Lock()
	a.markActiveLocked("live-run", true)
	a.mu.Unlock()
	reject(testModeWorkBusy)
	a.mu.Lock()
	a.clearActiveLocked("live-run")
	a.mu.Unlock()

	a.progressMu.Lock()
	a.progressPending = map[string]SchedulerProgress{"live-run": {Sequence: 1}}
	a.progressMu.Unlock()
	reject(testModeProgressBusy)
	a.progressMu.Lock()
	a.progressPending = nil
	a.progressMu.Unlock()

	// Private run work does not block activation and stays private.
	a.mu.Lock()
	a.markActiveLocked("private-run", false)
	a.mu.Unlock()
	if w := testModeRequest(a, "true", testCSRF); w.Code != http.StatusOK || !a.testModeEnabled() {
		t.Fatalf("private work blocked toggle: %d %s", w.Code, w.Body.String())
	}
	a.mu.Lock()
	a.clearActiveLocked("private-run")
	a.mu.Unlock()
	if mode, blocked := testModeSnapshot(t, a); !mode || blocked != "" {
		t.Fatalf("snapshot after toggle: %v %q", mode, blocked)
	}
}

func TestLinkedImportRetriesWhenTestModeChangesDuringFreeze(t *testing.T) {
	_, _, wf := manualLinkedWorkflow()
	slot := manualLinkedSlot()
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /campaigns":
			_ = json.NewEncoder(w).Encode([]SchedulerCampaign{{ID: "campaign-1", Name: "Synthetic linked campaign", Status: "active"}})
		case "GET /campaigns/campaign-1/workflow":
			_ = json.NewEncoder(w).Encode(wf)
		case "GET /campaigns/campaign-1/sessions":
			enteredOnce.Do(func() { close(entered) })
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{slot}, "more": false})
		default:
			t.Error("unexpected scheduler request", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := localTestApp(t)
	a.cfg.SchedulerURL = srv.URL
	a.cfg.SchedulerTokenFile = a.cfg.DiscordClientSecretFile
	a.cfg.FirstManagedDate = "2026-01-01"
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- localUpload(t, a, map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}, source)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("linked import did not reach Scheduler freeze")
	}
	if w := testModeRequest(a, "true", testCSRF); w.Code != http.StatusOK {
		t.Fatalf("toggle during remote freeze: %d %s", w.Code, w.Body.String())
	}
	unblock()
	select {
	case w := <-done:
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Test mode changed during import") {
			t.Fatalf("linked import accepted across mode change: %d %s", w.Code, w.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("linked import did not finish")
	}
	if runs, err := a.runs(); err != nil || len(runs) != 0 {
		t.Fatal("rejected linked import created run", runs, err)
	}
	if !a.testModeEnabled() {
		t.Fatal("test mode change was not applied")
	}
}

func TestRuntimeTestModeGovernsLinkedPrivateAndNextLiveImport(t *testing.T) {
	a, m := manualLinkedTestApp(t, true)
	source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
	fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot"}
	if w := testModeRequest(a, "true", testCSRF); w.Code != http.StatusOK {
		t.Fatalf("enable test mode: %d %s", w.Code, w.Body.String())
	}
	privateRun := localResult[Run](t, localUpload(t, a, fields, source))
	if !privateRun.Private || privateRun.CampaignID == "campaign-1" || privateRun.Attempt != 0 {
		t.Fatal("runtime test mode did not force linked import private", privateRun)
	}
	if data, err := runData(privateRun); err != nil || data.ManualUpload {
		t.Fatal("forced private linked import had live provenance", data, err)
	}
	if claims, results := m.counts(); claims != 0 || results != 0 {
		t.Fatal("forced private linked import wrote to Scheduler", claims, results)
	}
	if w := testModeRequest(a, "false", testCSRF); w.Code != http.StatusOK {
		t.Fatalf("disable test mode: %d %s", w.Code, w.Body.String())
	}
	liveRun := localResult[Run](t, localUpload(t, a, fields, source))
	if liveRun.Private || liveRun.CampaignID != "campaign-1" || liveRun.ID == privateRun.ID {
		t.Fatal("next linked import did not follow saved runtime mode", liveRun)
	}
	stored := waitManualWork(t, a, liveRun.ID)
	if stored.Private || stored.CampaignID != "campaign-1" {
		t.Fatal("live linked work changed privacy", stored)
	}
	if claims, _ := m.counts(); claims == 0 {
		t.Fatal("live linked import did not claim Scheduler")
	}
	prior, err := a.load(privateRun.ID)
	if err != nil || !prior.Private || prior.CampaignID == "campaign-1" {
		t.Fatal("existing private run changed after disabling test mode", prior, err)
	}
}
