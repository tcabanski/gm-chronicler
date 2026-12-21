// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func publicationTestApp(t *testing.T) *App {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec(`CREATE TABLE runs(id TEXT PRIMARY KEY,campaign TEXT,slot TEXT,body BLOB); CREATE TABLE events(sequence INTEGER PRIMARY KEY,run TEXT,at TEXT,stage TEXT,detail TEXT)`); err != nil {
		t.Fatal(err)
	}
	return &App{db: db, cfg: Config{TestMode: true}}
}

func TestNotesGETOnlyReconciliation(t *testing.T) {
	ctx := context.Background()
	a := publicationTestApp(t)
	r := Run{ID: "r", CampaignID: "campaign", Slot: "slot", Attempt: 2, Private: true}
	files := []SchedulerAttachment{{"full.pdf", []byte("%PDF-synthetic")}, {"limerick.pdf", []byte("%PDF-verse")}}
	want, err := notesDigests(files)
	if err != nil {
		t.Fatal(err)
	}
	posts, gets := 0, 0
	observed := SchedulerNotesReceipt{Status: "sending", Attachments: want}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer synthetic" || req.URL.Path != "/api/v1/campaigns/campaign/sessions/slot/notes" {
			t.Error("wrong endpoint or auth")
		}
		switch req.Method {
		case "POST":
			posts++
			saved, err := a.load(r.ID)
			if err != nil || receiptState(saved, schedulerNotesDestination) != "intent" {
				t.Error("notes POST before durable intent")
			}
			if req.ParseMultipartForm(1<<20) != nil {
				t.Error("multipart failed")
				w.WriteHeader(400)
				return
			}
			defer req.MultipartForm.RemoveAll()
			parts := req.MultipartForm.File["files"]
			if req.FormValue("attempt") != "2" || len(parts) != len(files) || len(req.MultipartForm.Value) != 1 || len(req.MultipartForm.File) != 1 {
				t.Error("wrong multipart fields")
			}
			for i, part := range parts {
				f, err := part.Open()
				if err != nil {
					t.Error(err)
					continue
				}
				b, err := io.ReadAll(f)
				f.Close()
				if err != nil || i >= len(want) || part.Filename != want[i].Filename || integrationDigest(b) != want[i].SHA256 {
					t.Error("wrong uploaded bytes")
				}
			}
			w.WriteHeader(502) // POST outcome uncertain, not permission to repost
		case "GET":
			gets++
			if req.URL.Query().Get("attempt") != "2" {
				t.Error("wrong attempt")
			}
			if observed.Status == "missing" {
				http.NotFound(w, req)
				return
			}
			json.NewEncoder(w).Encode(observed)
		default:
			t.Error("unexpected method")
		}
	}))
	defer srv.Close()
	sc, err := NewSchedulerClient(srv.URL+"/api/v1", "synthetic", true)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.deliverNotes(ctx, sc, &r, files); err == nil || posts != 1 || gets != 1 {
		t.Fatal("sending treated as success", err, posts, gets)
	}
	r, err = a.load(r.ID) // simulate a restarted worker
	if err != nil {
		t.Fatal(err)
	}
	observed.Status = "missing"
	if err = a.deliverNotes(ctx, sc, &r, nil); err == nil || posts != 1 || gets != 2 {
		t.Fatal("missing receipt triggered resend", err, posts, gets)
	}
	observed.Status = "uncertain"
	if err = a.deliverNotes(ctx, sc, &r, nil); err == nil || posts != 1 || gets != 3 {
		t.Fatal("uncertain receipt treated as verified", err, posts, gets)
	}
	observed.Status, observed.MessageID = "verified", "message"
	observed.Attachments = []SchedulerAttachmentDigest{want[0], want[0]}
	if err = a.deliverNotes(ctx, sc, &r, nil); err == nil || posts != 1 || gets != 4 {
		t.Fatal("duplicate attachment treated as verified", err, posts, gets)
	}
	observed.Attachments = []SchedulerAttachmentDigest{want[1], {Filename: want[0].Filename, SHA256: integrationDigest([]byte("different"))}}
	if err = a.deliverNotes(ctx, sc, &r, nil); err == nil || posts != 1 || gets != 5 {
		t.Fatal("wrong digest accepted", err, posts, gets)
	}
	observed.Attachments = []SchedulerAttachmentDigest{want[1], want[0]}
	if err = a.deliverNotes(ctx, sc, &r, nil); err != nil || posts != 1 || gets != 6 || receiptState(r, schedulerNotesDestination) != "verified" {
		t.Fatal("GET-only verification failed", err, posts, gets)
	}
}

func TestPublicationRejectsUnauthorizedAndLegacy(t *testing.T) {
	base := Run{Approved: true, Attempt: 1, Documents: []Document{{Kind: "full", State: "accepted"}, {Kind: "teaser", State: "accepted"}}, Receipts: []Receipt{{schedulerResultDestination, "verified", "old"}, {"Discord", "verified", "legacy"}}}
	for name, change := range map[string]func(*Run){
		"legacy":     func(r *Run) {},
		"private":    func(r *Run) { r.Private = true; r.Receipts = r.Receipts[:1] },
		"unapproved": func(r *Run) { r.Approved = false; r.Receipts = r.Receipts[:1] },
		"unaccepted": func(r *Run) { r.Documents = nil; r.Receipts = r.Receipts[:1] },
	} {
		t.Run(name, func(t *testing.T) {
			r := base
			change(&r)
			if err := (&App{}).publish(&r); err == nil {
				t.Fatal("publication guard bypassed on cleanup path")
			}
		})
	}
	base.Receipts = base.Receipts[:1]
	if err := (&App{cfg: Config{TestMode: true}}).publish(&base); err == nil {
		t.Fatal("test mode guard bypassed")
	}
}

func TestResultGETOnlyReconciliation(t *testing.T) {
	a := publicationTestApp(t)
	r := Run{ID: "r", CampaignID: "campaign", Slot: "slot", Attempt: 3, Private: true, Receipts: []Receipt{{schedulerResultDestination, "intent", "Final result reserved"}}}
	attempt := 2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.RequestURI() != "/campaigns/campaign/sessions?offset=0" {
			t.Error("unexpected result reconciliation write")
		}
		fmt.Fprintf(w, `{"rows":[{"id":"slot","processing":{"status":"succeeded","attempts":%d,"reason":%q}}],"more":false}`, attempt, schedulerResultReason)
	}))
	defer srv.Close()
	sc, err := NewSchedulerClient(srv.URL, "synthetic", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.confirmResult(context.Background(), sc, &r); err == nil || receiptState(r, schedulerResultDestination) == "verified" {
		t.Fatal("stale attempt accepted")
	}
	attempt = 3
	if err = a.confirmResult(context.Background(), sc, &r); err != nil || receiptState(r, schedulerResultDestination) != "verified" {
		t.Fatal("matching result not confirmed", err)
	}
}
