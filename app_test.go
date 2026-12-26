// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func privateTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	if e := os.Mkdir(vault, 0700); e != nil {
		t.Fatal(e)
	}
	pw := filepath.Join(dir, "password")
	if e := os.WriteFile(pw, []byte("synthetic-password-only"), 0600); e != nil {
		t.Fatal(e)
	}
	a, e := openApp(Config{State: filepath.Join(dir, "state"), Vault: vault, Models: "models.example.toml", Operator: "operator", PasswordFile: pw, TestMode: true, ModelEndpoints: []string{"https://example.invalid/v1/chat/completions"}, ModelCredentials: map[string]string{"/run/secrets/model_api_key": "https://example.invalid/v1/chat/completions"}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(a.close)
	return a
}

func TestPrivateImportAndDecisions(t *testing.T) {
	a := privateTestApp(t)
	var e error
	handler := a.routes()
	call := func(method, path string, b []byte, ct, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.SetBasicAuth("operator", "synthetic-password-only")
		req.Header.Set("Content-Type", ct)
		req.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	if w := call("POST", "/api/scan", nil, "", ""); w.Code != 403 {
		t.Fatalf("CSRF status %d", w.Code)
	}
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range map[string]string{"campaign": "Synthetic table", "date": "2026-01-01", "number": "0"} {
		if e = m.WriteField(k, v); e != nil {
			t.Fatal(e)
		}
	}
	f, e := m.CreateFormFile("file", "synthetic.srt")
	if e != nil {
		t.Fatal(e)
	}
	_, _ = f.Write([]byte("1\n00:00:00,000 --> 00:00:03,000\nSpeaker: A synthetic turn.\n"))
	m.Close()
	w := call("POST", "/api/import", b.Bytes(), m.FormDataContentType(), a.csrf)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var r Run
	if e = json.Unmarshal(w.Body.Bytes(), &r); e != nil {
		t.Fatal(e)
	}
	if !r.Private || r.Number != 0 || r.Source.CueCount != 1 {
		t.Fatalf("unexpected run %+v", r)
	}
	in := Action{Action: "map", Version: r.Version, ActionID: "synthetic-action-1", Mapping: map[string]string{"Speaker": "1"}}
	raw, _ := json.Marshal(in)
	path := "/api/runs/" + r.ID + "/action"
	w = call("POST", path, raw, "application/json", a.csrf)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call("POST", path, raw, "application/json", a.csrf)
	if w.Code != 200 {
		t.Fatal("idempotent replay", w.Code)
	}
	in.ActionID = "synthetic-action-2"
	raw, _ = json.Marshal(in)
	w = call("POST", path, raw, "application/json", a.csrf)
	if w.Code != 409 {
		t.Fatal("stale decision", w.Code)
	}
	r, e = a.load(r.ID)
	if e != nil || r.Status != "ready" {
		t.Fatal(r, e)
	}
	if data, err := runData(r); err != nil || !data.Dramatic {
		t.Fatal("private import without dramatic field did not enable dramatic", err)
	}
	r.Documents = []Document{{Kind: "full", State: "accepted", Text: "Synthetic full", Revision: 1}, {Kind: "teaser", State: "accepted", Text: "Title\n\nTeaser", Revision: 1}}
	if e = a.save(&r, "test", "Synthetic checkpoint"); e != nil {
		t.Fatal(e)
	}
	in = Action{Action: "approve", Version: r.Version, ActionID: "synthetic-approve"}
	raw, _ = json.Marshal(in)
	w = call("POST", path, raw, "application/json", a.csrf)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	r, _ = a.load(r.ID)
	in = Action{Action: "release", Version: r.Version, ActionID: "synthetic-release"}
	raw, _ = json.Marshal(in)
	w = call("POST", path, raw, "application/json", a.csrf)
	if w.Code != 409 {
		t.Fatal("private release accepted", w.Code)
	}
	if w = call("GET", "/api/snapshot", nil, "", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w = call("GET", "/api/runs/"+r.ID+"/documents/full/pdf", nil, "", ""); w.Code != 200 || !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF")) {
		t.Fatal("PDF", w.Code)
	}
}
func TestScanConfig(t *testing.T) {
	a := privateTestApp(t)
	check := func(want bool) {
		t.Helper()
		w := localRequest(a, "GET", "/api/snapshot", nil, "", "")
		var snapshot struct {
			ScanConfigured *bool `json:"scanConfigured"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || snapshot.ScanConfigured == nil || *snapshot.ScanConfigured != want {
			t.Fatalf("scanConfigured=%t expected, got %d %s", want, w.Code, w.Body.String())
		}
		w = localRequest(a, "POST", "/api/scan", nil, "", a.csrf)
		if !want {
			if w.Code != 409 || !bytes.Contains(w.Body.Bytes(), []byte("Manual scan requires Scheduler")) || a.scanning {
				t.Fatalf("unconfigured scan: %d %s", w.Code, w.Body.String())
			}
		} else if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"existing":true`)) {
			t.Fatalf("configured scan: %d %s", w.Code, w.Body.String())
		}
	}
	check(false)
	a.cfg.SchedulerURL = "https://scheduler.invalid/api/v1"
	a.cfg.SchedulerTokenFile = filepath.Join(a.cfg.State, "missing-scheduler-token")
	a.cfg.FirstManagedDate = "2026-01-01"
	a.cfg.DriveFolder = "synthetic-folder"
	a.cfg.DriveClientFile = filepath.Join(a.cfg.State, "missing-drive-client")
	a.cfg.DriveTokenFile = filepath.Join(a.cfg.State, "missing-drive-token")
	for _, field := range []*string{&a.cfg.SchedulerURL, &a.cfg.SchedulerTokenFile, &a.cfg.FirstManagedDate, &a.cfg.DriveFolder, &a.cfg.DriveClientFile, &a.cfg.DriveTokenFile} {
		value := *field
		*field = ""
		check(false)
		*field = value
	}
	// Configuration alone is enough, even without credentials or reachable services.
	a.scanning = true // Exercise manual admission without starting a remote scan.
	check(true)
}

func TestEligibilityAndNightly(t *testing.T) {
	zero := 0
	s := SchedulerSession{Number: &zero, StartsAt: "2026-01-01T00:00:00Z", Duration: 60, Processing: SchedulerProcessing{Status: "pending"}}
	now := time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)
	if !eligibleSlot(s, now, "2026-01-01") {
		t.Fatal("session zero excluded")
	}
	if eligibleSlot(s, now.Add(-2*time.Hour), "2026-01-01") {
		t.Fatal("incomplete session admitted")
	}
	s.Skipped = true
	if eligibleSlot(s, now, "2026-01-01") {
		t.Fatal("skipped admitted")
	}
}
func TestProtectedReviewAndVerse(t *testing.T) {
	if fiveLines("one\ntwo\nthree\nfour") || !fiveLines("one\ntwo\nthree\nfour\nfive") {
		t.Fatal("verse shape")
	}
	if eligibleException(Document{Review: json.RawMessage(`{"verdict":"minor","findings":[{"severity":"minor","code":"fact","verified":true}]}`), Findings: []string{"invented fact"}}) {
		t.Fatal("material exception accepted")
	}
	if accepted(Document{Kind: "full", State: "omitted"}) {
		t.Fatal("full omitted")
	}
}
