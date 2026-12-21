// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestSchedulerIntegration(t *testing.T) {
	ctx := context.Background()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("missing auth")
		}
		var want map[string]any
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /campaigns":
			fmt.Fprint(w, `[{"id":"campaign","name":"Test"}]`)
		case "GET /campaigns/campaign/workflow":
			fmt.Fprint(w, `{"settings":{},"cast":[],"rules":[]}`)
		case "GET /campaigns/campaign/sessions?offset=0":
			fmt.Fprint(w, `{"rows":[{"id":"slot","number":0,"sessionZero":true,"startsAt":"2027-01-01T09:00:00Z","duration":120,"content":{"titleManual":true},"processing":{"status":"pending","attempts":0}}],"more":true}`)
		case "GET /campaigns/campaign/sessions?offset=1":
			fmt.Fprint(w, `{"rows":[{"id":"next","number":null}],"more":false}`)
		case "POST /campaigns/campaign/sessions/slot/processing/start":
			fmt.Fprint(w, `{"id":"slot","campaignId":"campaign","number":0,"processStatus":"processing","attempts":2}`)
		case "PUT /campaigns/campaign/sessions/slot/processing/progress":
			want = map[string]any{"attempt": float64(2), "sequence": float64(1), "stage": "review", "state": "waiting"}
		case "PUT /campaigns/campaign/sessions/slot/processing/result":
			want = map[string]any{"attempt": float64(2), "status": "succeeded"}
		case "PATCH /campaigns/campaign/next-content":
			want = map[string]any{"slotId": "next", "number": float64(2), "title": "A title"}
		default:
			t.Errorf("unexpected endpoint %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
		if want != nil {
			var got map[string]any
			if json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("unexpected body: %v", got)
			}
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	readOnly, err := NewSchedulerClient(srv.URL, "synthetic", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readOnly.StartProcessing(ctx, "campaign", "slot"); err == nil || calls != 0 {
		t.Fatal("read-only client made a write")
	}
	if v, err := readOnly.Campaigns(ctx); err != nil || len(v) != 1 {
		t.Fatal(v, err)
	}
	if _, err := readOnly.Workflow(ctx, "campaign"); err != nil {
		t.Fatal(err)
	}
	if v, err := readOnly.Sessions(ctx, "campaign"); err != nil || len(v) != 2 || v[1].ID != "next" || v[1].Number != nil || v[0].Number == nil || *v[0].Number != 0 || !v[0].SessionZero || !v[0].Content.TitleManual || v[0].CampaignID != "campaign" {
		t.Fatal(v, err)
	}
	s, err := NewSchedulerClient(srv.URL, "synthetic", true)
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.StartProcessing(ctx, "campaign", "slot")
	if err != nil || start.Attempts != 2 || start.Number == nil || *start.Number != 0 {
		t.Fatal(start, err)
	}
	if err = s.SetProgress(ctx, "campaign", "slot", SchedulerProgress{Attempt: start.Attempts, Sequence: 1, Stage: "review", State: "waiting"}); err != nil {
		t.Fatal(err)
	}
	if err = s.SetResult(ctx, "campaign", "slot", SchedulerResult{Attempt: start.Attempts, Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	title := "A title"
	if err = s.SetNextContent(ctx, "campaign", SchedulerNextContent{SlotID: "next", Number: 2, Title: &title}); err != nil {
		t.Fatal(err)
	}
}

func TestDriveRevisionIntegration(t *testing.T) {
	ctx := context.Background()
	data := []byte("synthetic source")
	digest := integrationDigest(data)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("missing auth")
		}
		switch r.URL.Path {
		case "/drive/v3/files":
			if r.URL.Query().Get("q") != "'folder' in parents and trashed = false" {
				t.Error("invalid folder query")
			}
			if r.URL.Query().Get("pageToken") == "" {
				fmt.Fprint(w, `{"files":[],"nextPageToken":"page2"}`)
				return
			}
			fmt.Fprintf(w, `{"files":[{"id":"file","name":"source.zip","parents":["folder"],"headRevisionId":"rev","sha256Checksum":%q,"size":%q}]}`, digest, fmt.Sprint(len(data)))
		case "/drive/v3/files/file/revisions/rev":
			if r.URL.Query().Get("alt") != "media" {
				t.Error("missing media query")
			}
			w.Write(data)
		default:
			t.Error("mutable or unexpected endpoint")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	d, err := NewDriveClient(srv.URL+"/drive/v3", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	files, err := d.ListFiles(ctx, "folder")
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	var frozen bytes.Buffer
	got, e := d.FreezeRevision(ctx, files[0], &frozen)
	if e != nil || got != digest || !bytes.Equal(frozen.Bytes(), data) {
		t.Fatal("stream verification", e)
	}
	for name, change := range map[string]func(*DriveFile){
		"no revision":    func(f *DriveFile) { f.HeadRevisionID = "" },
		"no SHA":         func(f *DriveFile) { f.SHA256Checksum = "" },
		"wrong SHA":      func(f *DriveFile) { f.SHA256Checksum = integrationDigest([]byte("wrong")) },
		"too large":      func(f *DriveFile) { f.Size = fmt.Sprint(int64(driveArchiveLimit) + 1) },
		"too small":      func(f *DriveFile) { f.Size = "1" },
		"short download": func(f *DriveFile) { f.Size = fmt.Sprint(len(data) + 1) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := files[0]
			change(&bad)
			frozen.Reset()
			if _, err := d.FreezeRevision(ctx, bad, &frozen); err == nil {
				t.Fatal("invalid download accepted")
			}
			if name == "too small" && frozen.Len() > 1 {
				t.Fatal("wrote beyond declared size")
			}
		})
	}
}

func TestFoundryQueuedAndSafeErrors(t *testing.T) {
	ctx := context.Background()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/update-session" {
			t.Error("unexpected endpoint")
			http.NotFound(w, r)
			return
		}
		var update FoundryUpdate
		if json.NewDecoder(r.Body).Decode(&update) != nil || update.World != "world" || update.Title != "title" || update.Teaser != "teaser" || update.Date != "2027-01-01" || update.Time != "09:00" {
			t.Error("wrong update")
		}
		if calls == 1 {
			w.WriteHeader(202)
			fmt.Fprint(w, `{"success":true}`)
			return
		}
		if calls == 2 {
			fmt.Fprint(w, `{"success":false}`)
			return
		}
		w.Header().Set("Location", "/secret-redirect")
		w.WriteHeader(307)
		fmt.Fprint(w, "secret body")
	}))
	defer srv.Close()
	f, err := NewFoundryClient(srv.URL, "secret auth")
	if err != nil {
		t.Fatal(err)
	}
	update := FoundryUpdate{World: "world", Title: "title", Teaser: "teaser", Date: "2027-01-01", Time: "09:00"}
	if r, err := f.QueueUpdate(ctx, update); err != nil || !r.Queued {
		t.Fatal(r, err)
	}
	if r, err := f.QueueUpdate(ctx, update); err == nil || r.Queued {
		t.Fatal("negative acknowledgement treated as queueing", r, err)
	}
	if r, err := f.QueueUpdate(ctx, update); err == nil || r.Queued || strings.Contains(err.Error(), "secret") || calls != 3 {
		t.Fatal("redirect not blocked or error leaked", r, err, calls)
	}
}
