// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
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

func localInboxWorkflow() (SchedulerWorkflow, SchedulerSession) {
	settings := CampaignSettings{Mode: "full", ObsidianFolder: "Synthetic", GuildID: "111", RecordingChannelID: "222"}
	cast := []CastMember{{DiscordID: "333", IsGM: true, CharacterName: "GM"}, {DiscordID: "444", CharacterName: "PC"}, {DiscordID: "555", CharacterName: "Silent PC"}}
	sr, _ := json.Marshal(settings)
	cr, _ := json.Marshal(cast)
	wf := SchedulerWorkflow{Status: "active", Settings: sr, Cast: cr, Rules: json.RawMessage(`[]`)}
	one := 1
	slot := SchedulerSession{ID: "slot", Number: &one, StartsAt: "2026-06-01T20:00:00Z", Duration: 60, Processing: SchedulerProcessing{Status: "pending"}}
	return wf, slot
}

func localInboxScheduler(t *testing.T, campaigns []SchedulerCampaign, wf SchedulerWorkflow, slot SchedulerSession) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var claims, results atomic.Int32
	one := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v1/campaigns":
			json.NewEncoder(w).Encode(campaigns)
		case "GET /api/v1/campaigns/c/workflow":
			json.NewEncoder(w).Encode(wf)
		case "GET /api/v1/campaigns/c/sessions":
			json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{slot}, "more": false})
		case "POST /api/v1/campaigns/c/sessions/slot/processing/start":
			claims.Add(1)
			slot.Processing = SchedulerProcessing{Status: "processing", Attempts: 1}
			json.NewEncoder(w).Encode(SchedulerStart{ID: "slot", CampaignID: "c", Number: &one, ProcessStatus: "processing", Attempts: 1})
		case "PUT /api/v1/campaigns/c/sessions/slot/processing/result":
			results.Add(1)
			var result SchedulerResult
			if err := json.NewDecoder(req.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			w.WriteHeader(204)
		case "PUT /api/v1/campaigns/c/sessions/slot/processing/progress":
			w.WriteHeader(204)
		default:
			t.Error("unexpected scheduler request", req.Method, req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &claims, &results
}

func localInboxArchive(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "source.srt": fixtureSRT}))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeLocalInboxArchive(t *testing.T, dir string, b []byte) string {
	t.Helper()
	p := filepath.Join(dir, "source.zip")
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	return p
}

func localInboxApp(t *testing.T, allowed ...string) (*App, string) {
	t.Helper()
	a := localTestApp(t)
	inbox := filepath.Join(t.TempDir(), "inbox")
	if err := os.Mkdir(inbox, 0700); err != nil {
		t.Fatal(err)
	}
	a.cfg.LocalInbox, a.cfg.LocalCampaigns = inbox, allowed
	return a, inbox
}

func localInboxClient(t *testing.T, a *App, srv *httptest.Server) *SchedulerClient {
	t.Helper()
	a.cfg.SchedulerURL = srv.URL + "/api/v1"
	a.cfg.SchedulerTokenFile = a.cfg.DiscordClientSecretFile
	a.cfg.FirstManagedDate = "2026-01-01"
	sc, err := NewSchedulerClient(a.cfg.SchedulerURL, "synthetic", false)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func TestLocalInboxConfig(t *testing.T) {
	root := t.TempDir()
	inbox := filepath.Join(root, "inbox")
	if err := os.Mkdir(inbox, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(inbox, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"valid", Config{LocalInbox: inbox, LocalCampaigns: []string{"c"}}, true},
		{"campaigns without inbox", Config{LocalCampaigns: []string{"c"}}, false},
		{"relative inbox", Config{LocalInbox: "inbox", LocalCampaigns: []string{"c"}}, false},
		{"missing inbox", Config{LocalInbox: filepath.Join(root, "missing"), LocalCampaigns: []string{"c"}}, false},
		{"file inbox", Config{LocalInbox: file, LocalCampaigns: []string{"c"}}, false},
		{"symlink inbox", Config{LocalInbox: link, LocalCampaigns: []string{"c"}}, false},
		{"missing allowlist", Config{LocalInbox: inbox}, false},
		{"invalid allowlist id", Config{LocalInbox: inbox, LocalCampaigns: []string{"test-c"}}, false},
		{"duplicate allowlist id", Config{LocalInbox: inbox, LocalCampaigns: []string{"c", "c"}}, false},
		{"drive conflict", Config{LocalInbox: inbox, LocalCampaigns: []string{"c"}, DriveFolder: "folder"}, false},
		{"trash conflict", Config{LocalInbox: inbox, LocalCampaigns: []string{"c"}, TrashAfterDelivery: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateLocalConfig(tc.cfg); (err == nil) != tc.ok {
				t.Fatal("unexpected validation result", err)
			}
		})
	}
	a := &App{cfg: Config{LocalInbox: inbox, LocalCampaigns: []string{"c"}, FirstManagedDate: "not-a-date"}}
	if err := a.scan(); err == nil || !strings.Contains(err.Error(), "valid first managed date") {
		t.Fatal("invalid local managed date accepted", err)
	}
	if a.scanConfigured() {
		t.Fatal("invalid local managed date scan configured")
	}
	a.cfg.FirstManagedDate = ""
	if err := a.scan(); err == nil {
		t.Fatal("missing first managed date accepted")
	}
}

func TestLocalInboxUnsafeAndUnstableFiles(t *testing.T) {
	ctx := context.Background()
	valid := []byte("synthetic archive bytes")
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{"symlink", func(t *testing.T, dir string) {
			target := filepath.Join(t.TempDir(), "target.zip")
			if err := os.WriteFile(target, valid, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "source.zip")); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "source.zip"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"empty", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "source.zip"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversized", func(t *testing.T, dir string) {
			p := filepath.Join(dir, "source.zip")
			if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(p, driveArchiveLimit+1); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run("unsafe "+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(t, dir)
			root, err := openLocalInboxRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if _, err := (&localScanBackend{root: root}).list(ctx); err == nil {
				t.Fatal("unsafe local archive accepted")
			}
		})
	}
	t.Run("non-zip ignored", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		root, err := openLocalInboxRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		entries, err := (&localScanBackend{root: root}).list(ctx)
		if err != nil || len(entries) != 0 {
			t.Fatal("non-zip not ignored", entries, err)
		}
	})
	t.Run("changed between list and freeze", func(t *testing.T) {
		dir := t.TempDir()
		p := writeLocalInboxArchive(t, dir, valid)
		root, err := openLocalInboxRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		backend := &localScanBackend{root: root}
		entries, err := backend.list(ctx)
		if err != nil || len(entries) != 1 || !entries[0].Local {
			t.Fatal("local archive not listed", entries, err)
		}
		var dst bytes.Buffer
		if digest, err := backend.freeze(ctx, entries[0], &dst); err != nil || digest != hash(valid) || !bytes.Equal(dst.Bytes(), valid) {
			t.Fatal("stable local archive did not freeze", digest, err)
		}
		if err := os.WriteFile(p, []byte("changed archive bytes"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.freeze(ctx, entries[0], &bytes.Buffer{}); err == nil {
			t.Fatal("changed local archive frozen")
		}
	})
	t.Run("symlink after list", func(t *testing.T) {
		dir := t.TempDir()
		p := writeLocalInboxArchive(t, dir, valid)
		root, err := openLocalInboxRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		backend := &localScanBackend{root: root}
		entries, err := backend.list(ctx)
		if err != nil || len(entries) != 1 {
			t.Fatal("local archive not listed", entries, err)
		}
		target := filepath.Join(t.TempDir(), "target.zip")
		if err := os.WriteFile(target, valid, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		if _, err := backend.freeze(ctx, entries[0], &bytes.Buffer{}); err == nil {
			t.Fatal("swapped symlink frozen")
		}
	})
	t.Run("unsafe names", func(t *testing.T) {
		dir := t.TempDir()
		writeLocalInboxArchive(t, dir, valid)
		root, err := openLocalInboxRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		backend := &localScanBackend{root: root}
		entries, err := backend.list(ctx)
		if err != nil || len(entries) != 1 {
			t.Fatal("local archive not listed", entries, err)
		}
		for _, name := range []string{"", "..", "../escape.zip", "notes.txt"} {
			x := entries[0]
			x.Name = name
			if _, err := backend.freeze(ctx, x, &bytes.Buffer{}); err == nil {
				t.Fatal("unsafe local name frozen", name)
			}
		}
	})
	t.Run("unstable scan", func(t *testing.T) {
		dir := t.TempDir()
		b := localInboxArchive(t)
		if err := os.WriteFile(filepath.Join(dir, "source.zip"), b, 0600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != "GET" || req.URL.Path != "/api/v1/campaigns" {
				t.Error("unexpected scheduler request", req.Method, req.URL.Path)
				w.WriteHeader(404)
				return
			}
			json.NewEncoder(w).Encode([]SchedulerCampaign{})
		}))
		defer srv.Close()
		sc, err := NewSchedulerClient(srv.URL+"/api/v1", "synthetic", false)
		if err != nil {
			t.Fatal(err)
		}
		root, err := openLocalInboxRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		a := &App{cfg: Config{State: t.TempDir()}}
		if err := a.scanRecordings(ctx, sc, &localScanBackend{root: root}); err == nil || !strings.Contains(err.Error(), "stable local archives") {
			t.Fatal("unstable local archive accepted", err)
		}
	})
}

func TestLocalInboxDuplicatesHeld(t *testing.T) {
	wf, slot := localInboxWorkflow()
	archive := localInboxArchive(t)
	for _, tc := range []struct {
		name string
		data func(*Run) RunData
	}{
		{"digest", func(r *Run) RunData {
			r.Source.Recording = ""
			return RunData{SourceHash: hash(archive)}
		}},
		{"recording id", func(r *Run) RunData {
			r.Source.Recording = "xyz123"
			return RunData{SourceHash: hash([]byte("different source"))}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, inbox := localInboxApp(t, "c")
			writeLocalInboxArchive(t, inbox, archive)
			srv, claims, results := localInboxScheduler(t, []SchedulerCampaign{{ID: "c", Name: "Synthetic", Status: "active"}}, wf, slot)
			sc := localInboxClient(t, a, srv)
			prior := Run{ID: "prior", CampaignID: "c", Slot: "prior", Status: "completed"}
			setData(&prior, tc.data(&prior))
			if err := a.save(&prior, "admission", "synthetic prior"); err != nil {
				t.Fatal(err)
			}
			if err := a.scanSources(context.Background(), sc, nil); err != nil {
				t.Fatal(err)
			}
			runs, err := a.runs()
			if err != nil || len(runs) != 2 {
				t.Fatal("duplicate scan runs", runs, err)
			}
			var found *Run
			for i := range runs {
				if runs[i].Slot == "slot" {
					found = &runs[i]
				}
			}
			if found == nil || found.Status != "held" || !strings.Contains(found.Reason, "already assigned") {
				t.Fatal("duplicate local recording not held", found)
			}
			if claims.Load() != 0 || results.Load() != 0 {
				t.Fatal("duplicate scan caused scheduler side effects")
			}
		})
	}
}

func TestLocalInboxAllowlistAndTestMode(t *testing.T) {
	archive := localInboxArchive(t)
	wf, slot := localInboxWorkflow()
	t.Run("excluded campaign skipped", func(t *testing.T) {
		a, inbox := localInboxApp(t, "allowed")
		writeLocalInboxArchive(t, inbox, archive)
		srv, _, _ := localInboxScheduler(t, []SchedulerCampaign{{ID: "c", Name: "Synthetic", Status: "active"}}, wf, slot)
		sc := localInboxClient(t, a, srv)
		if err := a.scanSources(context.Background(), sc, nil); err != nil {
			t.Fatal(err)
		}
		if runs, err := a.runs(); err != nil || len(runs) != 0 {
			t.Fatal("non-allowlisted local campaign admitted", runs, err)
		}
	})
	t.Run("guards reject unlisted local run", func(t *testing.T) {
		a, _ := localInboxApp(t, "allowed")
		r := Run{ID: "r", CampaignID: "c"}
		data := RunData{LocalInbox: true, SourceHash: hash(archive)}
		setData(&r, data)
		if a.localManagedAllowed(r, data) || a.managedRecording(r, data) {
			t.Fatal("unlisted local run allowed")
		}
		if _, _, _, _, err := a.authorityState(r); err == nil || !strings.Contains(err.Error(), "not allowlisted") {
			t.Fatal("unlisted local authority allowed", err)
		}
		if err := a.claim(&r); err == nil || !strings.Contains(err.Error(), "not allowlisted") {
			t.Fatal("unlisted local claim allowed", err)
		}
		testRun := Run{ID: "test", CampaignID: "test-" + hash([]byte("allowed"))}
		if !a.localManagedAllowed(testRun, data) || !a.managedRecording(testRun, data) {
			t.Fatal("allowlisted test-mode campaign rejected")
		}
		a.cfg.LocalInbox = ""
		if a.localManagedAllowed(r, data) {
			t.Fatal("local run allowed without inbox config")
		}
	})
	t.Run("test mode rehearses privately", func(t *testing.T) {
		matchingArchive, err := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "source.srt": strings.Replace(fixtureSRT, "Bobby", "Bob", 1)}))
		if err != nil {
			t.Fatal(err)
		}
		a, inbox := localInboxApp(t, "c")
		a.cfg.TestMode = true
		p := writeLocalInboxArchive(t, inbox, matchingArchive)
		original, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		srv, claims, results := localInboxScheduler(t, []SchedulerCampaign{{ID: "c", Name: "Synthetic", Status: "active"}}, wf, slot)
		sc := localInboxClient(t, a, srv)
		if err := a.scanSources(context.Background(), sc, nil); err != nil {
			t.Fatal(err)
		}
		runs, err := a.runs()
		if err != nil || len(runs) != 1 {
			t.Fatal("test mode scan runs", runs, err)
		}
		r := runs[0]
		if !r.Private || r.CampaignID != "test-"+hash([]byte("c")) || r.Status != "ready" || len(r.Mapping) == 0 {
			t.Fatal("test mode local scan not private rehearsal", r)
		}
		data, err := runData(r)
		if err != nil || !data.LocalInbox || !a.localManagedAllowed(r, data) || !a.managedRecording(r, data) || a.automaticEnabled(r) {
			t.Fatal("test mode local run authorization invalid", data, err)
		}
		a.mu.Lock()
		busy := a.active[r.ID]
		a.mu.Unlock()
		if busy || claims.Load() != 0 || results.Load() != 0 {
			t.Fatal("test mode local scan caused live work or scheduler side effects", busy, claims.Load(), results.Load())
		}
		if err := a.publish(&r); err == nil {
			t.Fatal("test mode local run published")
		}
		info, err := os.Stat(p)
		got, readErr := os.ReadFile(p)
		if err != nil || readErr != nil || !info.ModTime().Equal(original.ModTime()) || !bytes.Equal(got, matchingArchive) {
			t.Fatal("test mode scan changed local original", err, readErr)
		}
	})
}
