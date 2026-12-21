// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
)

func TestDriveCurrentMediaFallbackVerified(t *testing.T) {
	data := []byte("synthetic archive")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/file/revisions/rev":
			w.WriteHeader(403)
		case "/files/file":
			if r.URL.Query().Get("alt") != "media" {
				t.Error("missing media query")
			}
			_, _ = w.Write(data)
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client, err := NewDriveClient(server.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	file := DriveFile{ID: "file", HeadRevisionID: "rev", SHA256Checksum: hash(data), Size: strconv.Itoa(len(data))}
	var dst bytes.Buffer
	if digest, err := client.FreezeRevision(context.Background(), file, &dst); err != nil || digest != file.SHA256Checksum || !bytes.Equal(dst.Bytes(), data) {
		t.Fatal(digest, err)
	}
	file.SHA256Checksum = hash([]byte("other"))
	dst.Reset()
	if _, err := client.FreezeRevision(context.Background(), file, &dst); err == nil {
		t.Fatal("changed current media accepted")
	}
}

func TestDriveStreamAboveLegacyLimit(t *testing.T) {
	chunk := make([]byte, 1<<20)
	h := sha256.New()
	for range 33 {
		_, _ = h.Write(chunk)
	}
	file := DriveFile{ID: "file", HeadRevisionID: "revision", SHA256Checksum: fmt.Sprintf("%x", h.Sum(nil)), Size: strconv.Itoa(33 << 20)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 33 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	client, err := NewDriveClient(srv.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if digest, err := client.FreezeRevision(context.Background(), file, io.Discard); err != nil || digest != file.SHA256Checksum {
		t.Fatal(digest, err)
	}
}

func TestDriveTokenPath(t *testing.T) {
	state := t.TempDir()
	path, err := driveTokenPath(Config{State: state})
	if err != nil || path != filepath.Join(state, "drive-token.json") {
		t.Fatal(path, err)
	}
	for _, path := range []string{state, filepath.Join(state, "..", "elsewhere.json"), state + "-outside/token.json"} {
		if _, err := driveTokenPath(Config{State: state, DriveTokenFile: path}); err == nil {
			t.Fatal("unsafe token path accepted", path)
		}
	}
}

func TestDriveCleanupGate(t *testing.T) {
	r := Run{Approved: true, Attempt: 1, Receipts: []Receipt{
		{"Vault", "verified", ""},
		{schedulerResultDestination, "verified", ""},
		{schedulerNotesDestination, "verified", ""},
		{"Scheduler next content", "verified", ""},
		{"Foundry", "verified", ""},
	}}
	d := RunData{Settings: CampaignSettings{NotesDelivery: true, FoundryPosting: true}, Next: json.RawMessage(`{"id":"next"}`)}
	if !driveCleanupReady(r, d) {
		t.Fatal("verified deliveries rejected")
	}
	for i := range r.Receipts {
		old := r.Receipts[i].State
		r.Receipts[i].State = "intent"
		if driveCleanupReady(r, d) {
			t.Fatal("unverified delivery accepted", r.Receipts[i].Destination)
		}
		r.Receipts[i].State = old
	}
	d.Settings.UpdateNextTitle = true
	r.Receipts[3].State = "skipped"
	if driveCleanupReady(r, d) {
		t.Fatal("required next content skipped")
	}
	r.Receipts[3].State = "verified"
	r.Receipts[4].State = "queued"
	if driveCleanupReady(r, d) {
		t.Fatal("queue treated as applied")
	}
	r.Receipts[4].State = "skipped"
	if driveCleanupReady(r, d) {
		t.Fatal("enabled Foundry skipped")
	}
	d.Settings.FoundryPosting = false
	if !driveCleanupReady(r, d) {
		t.Fatal("disabled Foundry not allowed")
	}
	r.Receipts[2].State = "skipped"
	if driveCleanupReady(r, d) {
		t.Fatal("enabled notes skipped")
	}
	d.Settings.NotesDelivery = false
	if !driveCleanupReady(r, d) {
		t.Fatal("disabled notes not allowed")
	}
	r.Approved = false
	if driveCleanupReady(r, d) {
		t.Fatal("unapproved cleanup accepted")
	}
}
