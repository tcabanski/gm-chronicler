// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
)

func standalonePublicationFixture(t *testing.T, foundryURL string) (*App, Run) {
	t.Helper()
	dir := t.TempDir()
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0700); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(dir, "password")
	if err := os.WriteFile(pw, []byte("synthetic-password-only"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := openApp(Config{State: filepath.Join(dir, "state"), Vault: vault, Models: "models.example.toml", Operator: "operator", PasswordFile: pw, ModelEndpoints: []string{"https://example.invalid/v1/chat/completions"}, ModelCredentials: map[string]string{"/run/secrets/model_api_key": "https://example.invalid/v1/chat/completions"}, FoundryURL: foundryURL, FoundryTimezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	var c struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	input := map[string]any{"name": "Synthetic table", "obsidianFolder": "Synthetic", "roster": "Alice: GM\nBob: Hero"}
	if foundryURL != "" {
		input["foundryWorld"] = "world"
		input["foundryPosting"] = true
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	standalonePublicationRequest(t, a, "/api/campaigns", "application/json", bytes.NewReader(raw), &c)
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	fields := map[string]string{"standaloneId": c.ID, "standaloneRevision": strconv.Itoa(c.Revision), "date": "2026-01-01", "number": "2"}
	if foundryURL != "" {
		fields["nextAt"] = "2027-01-02T20:00:00-05:00"
	}
	for k, v := range fields {
		if err := m.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	f, err := m.CreateFormFile("file", "synthetic.srt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(f, "1\n00:00:00,000 --> 00:00:03,000\nAlice: A synthetic turn.\n"); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	var imported Run
	standalonePublicationRequest(t, a, "/api/import", m.FormDataContentType(), &b, &imported)
	r, err := a.load(imported.ID)
	if err != nil || !r.Standalone || r.Private || r.Attempt != 0 {
		t.Fatal("invalid standalone admission", err)
	}
	r.Documents = []Document{{Kind: "full", State: "accepted", Text: "Synthetic full", Revision: 1}, {Kind: "teaser", State: "accepted", Text: "Title\n\nTeaser", Revision: 1}}
	r.OperatorAssisted = true
	if err = a.save(&r, "review", "Synthetic accepted edition"); err != nil {
		t.Fatal(err)
	}
	return a, r
}

func standalonePublicationRequest(t *testing.T, a *App, path, contentType string, body io.Reader, result any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.SetBasicAuth("operator", "synthetic-password-only")
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-CSRF-Token", a.csrf)
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	if w.Code < 200 || w.Code >= 300 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneVaultPublication(t *testing.T) {
	a, r := standalonePublicationFixture(t, "")
	// No Scheduler or Drive connection is configured. Approval must remain local.
	raw, err := json.Marshal(Action{Action: "approve", Version: r.Version, ActionID: "synthetic-local-approve"})
	if err != nil {
		t.Fatal(err)
	}
	var approved Run
	standalonePublicationRequest(t, a, "/api/runs/"+r.ID+"/action", "application/json", bytes.NewReader(raw), &approved)
	r, err = a.load(r.ID)
	if err != nil || !r.Approved || r.Status != "approved" {
		t.Fatal("approval failed", err, r.Status)
	}
	if err := a.publish(&r); err != nil {
		t.Fatal(err)
	}
	if r.Status != "completed" || r.Attempt != 0 || receiptState(r, "Vault") != "verified" || receiptState(r, localDiscordReceiptName) != "skipped" || receiptState(r, "Foundry") != "skipped" || len(r.Receipts) != 3 {
		t.Fatal("wrong completion", r.Status, r.Receipts)
	}
	base := filepath.Join(a.cfg.Vault, "RPG", "Campaigns", "Synthetic")
	full, err := os.ReadFile(filepath.Join(base, "Session 2", "Full.md"))
	if err != nil || string(full) != "Synthetic full" {
		t.Fatal(string(full), err)
	}
	// Simulate resume after vault journal completion but before its verified receipt.
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored.Receipts = []Receipt{{"Vault", "local journal", "Canonical writes reserved"}}
	if err = a.publish(&stored); err != nil || stored.Status != "completed" {
		t.Fatal("resume failed", err)
	}
	aggregate, err := os.ReadFile(filepath.Join(base, "Session Notes.md"))
	if err != nil || bytes.Count(aggregate, full) != 1 {
		t.Fatal("aggregate duplicated", err)
	}
	if err = a.verifySource(stored); err != nil {
		t.Fatal("manual source must remain", err)
	}
}

func TestStandaloneFoundryPublication(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var update FoundryUpdate
		if req.Method != http.MethodPost || req.URL.Path != "/update-session" || json.NewDecoder(req.Body).Decode(&update) != nil || update.World != "world" || update.Title != "#3: Title" || update.Teaser != "Teaser" || update.Date != "2027-01-03" || update.Time != "01:00" {
			t.Error("wrong Foundry handoff", update)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"success":true}`)
	}))
	defer srv.Close()
	a, r := standalonePublicationFixture(t, srv.URL)
	if err := a.prepareRelease(&r); err != nil {
		t.Fatal(err)
	}
	r.Approved = true
	if err := a.publish(&r); err != nil || receiptState(r, "Foundry") != "queued" || r.Status != "completed" {
		t.Fatal("queue failed", err, r.Receipts)
	}
	if err := a.publish(&r); err != nil || calls.Load() != 1 {
		t.Fatal("queue repeated", calls.Load(), err)
	}
}

func TestStandalonePublicationFailsClosed(t *testing.T) {
	for name, change := range map[string]func(*App, *Run){
		"private":         func(a *App, r *Run) { r.Private = true },
		"test mode":       func(a *App, r *Run) { a.cfg.TestMode = true },
		"unapproved":      func(a *App, r *Run) { r.Approved = false },
		"unaccepted":      func(a *App, r *Run) { r.Documents[0].State = "held" },
		"legacy":          func(a *App, r *Run) { r.Standalone = false },
		"claim":           func(a *App, r *Run) { r.Attempt = 1 },
		"uncertain":       func(a *App, r *Run) { r.Receipts = []Receipt{{localDiscordReceiptName, "intent", "synthetic"}} },
		"foreign receipt": func(a *App, r *Run) { r.Receipts = []Receipt{{schedulerResultDestination, "verified", "synthetic"}} },
		"missing plan":    func(a *App, r *Run) { d, _ := runData(*r); d.Plan = nil; setData(r, d) },
		"stale revision":  func(a *App, r *Run) { d, _ := runData(*r); d.LocalRevision++; setData(r, d) },
	} {
		t.Run(name, func(t *testing.T) {
			a, r := standalonePublicationFixture(t, "")
			if err := a.prepareRelease(&r); err != nil {
				t.Fatal(err)
			}
			r.Approved = true
			change(a, &r)
			if err := a.publish(&r); err == nil {
				t.Fatal("unsafe publication accepted")
			}
			if entries, err := os.ReadDir(a.cfg.Vault); err != nil || len(entries) != 0 {
				t.Fatal("vault modified", err)
			}
		})
	}
	t.Run("stale revision at approval", func(t *testing.T) {
		a, r := standalonePublicationFixture(t, "")
		d, _ := runData(r)
		d.LocalRevision++
		setData(&r, d)
		if a.prepareRelease(&r) == nil {
			t.Fatal("stale local revision approved")
		}
	})
	t.Run("changed source at approval and release", func(t *testing.T) {
		a, r := standalonePublicationFixture(t, "")
		if err := a.prepareRelease(&r); err != nil {
			t.Fatal(err)
		}
		r.Approved = true
		if err := os.WriteFile(a.archivePath(r), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		if a.prepareRelease(&r) == nil || a.publish(&r) == nil {
			t.Fatal("changed source accepted")
		}
	})
}
