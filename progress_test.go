// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOwnedClaimProgress(t *testing.T) {
	r := Run{Attempt: 2, Version: 17, Status: "running", Receipts: []Receipt{{Destination: "Scheduler claim", State: "claimed"}}}
	p, ok := progressFor(r, "draft")
	if !ok || p.Stage != "writing" || p.State != "running" || p.Attempt != 2 || p.Sequence != 17 {
		t.Fatalf("progress: %+v %v", p, ok)
	}
	if p, ok := progressFor(r, "scene compression"); !ok || p.Stage != "writing" {
		t.Fatalf("compression progress: %+v %v", p, ok)
	}
	r.Version++
	r.Status = "review"
	q, ok := progressFor(r, "checkpoint")
	if !ok || q.Sequence <= p.Sequence || q.Stage != "review" || q.State != "waiting" {
		t.Fatalf("review progress: %+v %v", q, ok)
	}
	r.Private = true
	if _, ok := progressFor(r, "review"); ok {
		t.Fatal("private progress")
	}
	r.Private = false
	r.Receipts = append(r.Receipts, Receipt{Destination: "Scheduler result", State: "intent"})
	if _, ok := progressFor(r, "cleanup"); ok {
		t.Fatal("progress after result intent")
	}
}

func TestOutlineProgressUsesWritingAndReviewStages(t *testing.T) {
	r := Run{Attempt: 1, Version: 1, Status: "running", Receipts: []Receipt{{Destination: "Scheduler claim", State: "claimed"}}}
	for _, stage := range []string{"outline draft", "outline rewrite"} {
		if p, ok := progressFor(r, stage); !ok || p.Stage != "writing" {
			t.Fatalf("%s progress: %+v %v", stage, p, ok)
		}
	}
	for _, stage := range []string{"outline review", "outline ready", "outline held"} {
		if p, ok := progressFor(r, stage); !ok || p.Stage != "review" {
			t.Fatalf("%s progress: %+v %v", stage, p, ok)
		}
	}
}

func TestProgressDoesNotWaitForScheduler(t *testing.T) {
	a := publicationTestApp(t)
	a.cfg.TestMode = false
	a.cfg.SchedulerTokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(a.cfg.SchedulerTokenFile, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	entered, unblock, sent := make(chan struct{}), make(chan struct{}), make(chan SchedulerProgress, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v1/campaigns/campaign/sessions":
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-unblock
			fmt.Fprint(w, `{"rows":[{"id":"slot","processing":{"status":"processing","attempts":1}}],"more":false}`)
		case "PUT /api/v1/campaigns/campaign/sessions/slot/processing/progress":
			var p SchedulerProgress
			if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
				t.Error(err)
			}
			sent <- p
			w.WriteHeader(204)
		default:
			t.Error("unexpected endpoint", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}()
	a.cfg.SchedulerURL = srv.URL + "/api/v1"
	r := Run{ID: "r", CampaignID: "campaign", Slot: "slot", Attempt: 1, Status: "running", Receipts: []Receipt{{Destination: "Scheduler claim", State: "claimed"}}}
	if err := a.save(&r, "draft", "synthetic"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("missing ownership check")
	}
	r.Status = "review"
	if err := a.save(&r, "checkpoint", "synthetic"); err != nil {
		t.Fatal(err)
	}
	close(unblock)
	var prev int
	for range 2 {
		select {
		case p := <-sent:
			if p.Sequence <= prev || p.Attempt != 1 {
				t.Fatal(p)
			}
			prev = p.Sequence
		case <-time.After(3 * time.Second):
			t.Fatal("missing progress")
		}
	}
	if prev != r.Version {
		t.Fatal("latest durable sequence not delivered")
	}
}
