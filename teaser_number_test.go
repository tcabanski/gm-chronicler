// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTeaserNumberMechanical(t *testing.T) {
	r := Run{Number: 44}
	setData(&r, RunData{Settings: CampaignSettings{TitlePrefix: "Campaign "}})
	for _, tc := range []struct{ title, subtitle string }{
		{"The 3 Keys", "The 3 Keys"},
		{"44 Doors", "44 Doors"},
		{"Session 45: The Return", "The Return"},
		{"SESSION #045 — The Return", "The Return"},
		{"Session No. 45: The Return", "The Return"},
		{"#45: The Return", "The Return"},
		{"Campaign #045: The Return", "The Return"},
		{"Session 45", ""}, {"Session #045", ""}, {"#45", ""}, {"#", ""},
		{"Campaign #45", ""}, {"#45: Session 45", ""}, {"Session 45: ---", ""},
		{"Session 44: The Return", ""}, {"SESSION #044 The Return", ""},
		{"Session No. 44: The Return", ""}, {"#44: The Return", ""},
		{"Campaign #44: The Return", ""}, {"Session 46: The Return", ""},
		{"Session 45: The Return (Session 44)", ""}, {"#45: The Return #46", ""},
		{"Session 99999999999999999999999999: The Return", ""},
	} {
		t.Run(tc.title, func(t *testing.T) {
			d := Document{Kind: "teaser", Text: tc.title + "\n\nThey remember Session 44 and #43."}
			finding := mechanicalFinding(d, r)
			subtitle, _ := teaserSubtitle(tc.title, "Campaign ", 45)
			if tc.subtitle == "" {
				if !strings.Contains(finding, "Session 45") {
					t.Fatal("missing target finding", finding)
				}
			} else if finding != "" || subtitle != tc.subtitle {
				t.Fatal("valid subtitle rejected or changed", finding, subtitle)
			}
		})
	}
	for _, tc := range []struct {
		played, next int
		valid        bool
	}{{0, 1, true}, {math.MaxInt - 1, math.MaxInt, true}, {math.MaxInt, 0, false}, {-1, 0, false}} {
		if got, ok := teaserTarget(Run{Number: tc.played}); got != tc.next || ok != tc.valid {
			t.Fatal(tc, got, ok)
		}
	}
	zero := 0
	r = withTeaserHandoff(r, &SchedulerSession{Number: &zero})
	if got, ok := teaserTarget(r); !ok || got != 0 || mechanicalFinding(Document{Kind: "teaser", Text: "Session #000: The Beginning\n\nBody"}, r) != "" {
		t.Fatal("real session zero was not honored", got, ok)
	}
	r.Private = true
	if got, ok := teaserTarget(r); !ok || got != 45 {
		t.Fatal("private draft used Scheduler snapshot", got, ok)
	}
}

func TestTeaserNumberRegenerationAndWaivers(t *testing.T) {
	for _, tc := range []struct {
		name, verdict string
		corrected     bool
	}{
		{"clean corrected", `{"verdict":"clean","findings":[]}`, true},
		{"suggestion cap", `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"Optional wording","verified":true,"citations":[]}]}`, false},
		{"minor cap", `{"verdict":"minor","findings":[{"severity":"minor","code":"grammar","description":"Copy edit","verified":true,"citations":[]}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writers, reviews := 0, 0
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string
					Messages []struct{ Content string }
				}
				if json.NewDecoder(req.Body).Decode(&in) != nil {
					t.Error("invalid request")
					return
				}
				switch in.Model {
				case "writer":
					writers++
					var d DocumentInput
					if json.Unmarshal([]byte(in.Messages[1].Content), &d) != nil || !strings.Contains(d.Title, "Session 45") || !strings.Contains(d.Title, "no session number") || d.Backbone != "Accepted player text" || d.Previous != "" || d.Feedback != nil || len(d.Context)+len(d.Evidence)+len(d.SourceCues) != 0 || d.Prior != "" {
						t.Error("incorrect or unsafe teaser writer input", d)
					}
					if tc.corrected && writers == 2 {
						modelResponse(w, "The 3 Keys\n\nRemember Session 44.")
					} else {
						modelResponse(w, "SESSION #044: Synthetic title\n\nRemember Session 44.")
					}
				case "reviewer":
					reviews++
					modelResponse(w, tc.verdict)
				default:
					t.Error("unexpected route", in.Model)
				}
			}, 1)
			r.Number = 44
			r.Documents = []Document{{Kind: "full", State: "accepted", Text: "Accepted player text"}, {Kind: "teaser", State: "drafting", Max: 2}}
			data, _ := runData(r)
			data.Context, data.Aggregate = "PRIVATE context", "PRIVATE history"
			setData(&r, data)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			d := findDoc(&r, "teaser")
			if err = a.writeAndReview(&r, d, m, []SourceCue{{Text: "PRIVATE cue"}}, []Evidence{{Facts: []EvidenceFact{{Fact: "PRIVATE fact"}}}}, ""); err != nil {
				t.Fatal(err)
			}
			if tc.corrected {
				if writers != 2 || reviews != 2 || d.State != "accepted" || !allAccepted(r) {
					t.Fatal("correction did not regenerate", writers, reviews, d)
				}
			} else {
				if writers != 3 || reviews != 3 || d.Used != d.Max || d.State != "held" || allAccepted(r) || eligibleException(*d, r) || autoAccept(*d, "accept_with_warnings", r) {
					t.Fatal("cap bypassed", writers, reviews, d)
				}
			}
			events, err := a.events(0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			var mechanical int
			for _, e := range events {
				if e.Review == nil {
					continue
				}
				for _, f := range e.Review.Findings {
					if f.Code == "mechanical" && strings.Contains(f.Description, "Session 45") && e.Review.Highest == "major" && e.Review.State == "held" {
						mechanical++
					}
				}
			}
			if mechanical == 0 {
				t.Fatal("number finding absent from history")
			}
			// A manually entered wrong number must not be silently corrected.
			manual := "#46: Manual title\n\nSession 44 is played."
			newCandidate(d, manual)
			d.State = "in review"
			if err = a.reviewCandidate(&r, d, m, nil, nil); err != nil || d.State != "held" || d.Text != manual || allAccepted(r) {
				t.Fatal("manual review bypass", err, d)
			}
			// Legacy stale accepted/waived state cannot authorize later approval or release.
			d.State = "accepted with warnings"
			if allAccepted(r) || a.prepareRelease(&r) == nil {
				t.Fatal("legacy title approved")
			}
			r.Private, r.Approved, r.Attempt = false, true, 1
			r.Receipts = []Receipt{{schedulerResultDestination, "verified", "synthetic"}}
			if err = a.publish(&r); err == nil || !strings.Contains(err.Error(), "Session 45") {
				t.Fatal("resume bypassed stale title", err)
			}
		})
	}
}

func TestTeaserNumberSchedulerHandoff(t *testing.T) {
	a := publicationTestApp(t)
	a.cfg.TestMode = false
	settings := CampaignSettings{ObsidianFolder: "Synthetic"}
	settingsRaw, _ := json.Marshal(settings)
	played, skipped, next := 44, 45, 47
	current := SchedulerSession{ID: "played", Number: &played, StartsAt: time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339), Duration: 60, Processing: SchedulerProcessing{Status: "processing", Attempts: 1}}
	upcoming := SchedulerSession{ID: "next", Number: &next, StartsAt: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" {
			t.Error("unexpected external write", req.Method)
			w.WriteHeader(500)
			return
		}
		switch req.URL.Path {
		case "/campaigns/c/workflow":
			json.NewEncoder(w).Encode(SchedulerWorkflow{Status: "active", Settings: settingsRaw, Cast: json.RawMessage(`null`)})
		case "/campaigns/c/sessions":
			json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{current, {ID: "skipped", Number: &skipped, Skipped: true, StartsAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, upcoming}, "more": false})
		default:
			t.Error("unexpected scheduler path", req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	a.cfg.SchedulerURL = srv.URL
	a.cfg.SchedulerTokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(a.cfg.SchedulerTokenFile, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	r := Run{ID: "synthetic", CampaignID: "c", Slot: current.ID, Number: played, Attempt: 1, OperatorAssisted: true, Documents: []Document{{Kind: "full", State: "accepted", Text: "Full"}, {Kind: "teaser", State: "accepted", Text: "#45: Wrong upcoming title\n\nBody", Review: json.RawMessage(`{"verdict":"clean","findings":[]}`)}}}
	data := RunData{Settings: settings, StartsAt: current.StartsAt, Duration: current.Duration}
	data.Plan, _ = json.Marshal(ReleasePlan{ID: r.ID})
	setData(&r, data)
	legacy := r
	legacy.Approved = true
	old := upcoming
	old.Number = &skipped
	legacy = withTeaserHandoff(legacy, &old)
	if err := a.publish(&legacy); err == nil || !strings.Contains(err.Error(), "Session 47") || len(legacy.Receipts) != 0 {
		t.Fatal("stale approved handoff not blocked", err, legacy.Receipts)
	}
	if err := a.prepareRelease(&r); err == nil || !strings.Contains(err.Error(), "Session 47") || findDoc(&r, "teaser").State != "held" || len(r.Receipts) != 0 {
		t.Fatal("approval ignored actual next slot", err, r.Documents)
	}
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := teaserTarget(stored); !ok || got != 47 {
		t.Fatal("actual target not retained for correction", got, ok)
	}
	d := findDoc(&stored, "teaser")
	d.Text = "Session No. 47: The Return\n\nBody mentions Session 44."
	if finding := mechanicalFinding(*d, stored); finding != "" {
		t.Fatal("real target correction rejected", finding)
	}
}

func TestTeaserNumberFoundryHandoff(t *testing.T) {
	const body = "Remember Session 2 and #1."
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var update FoundryUpdate
		if json.NewDecoder(req.Body).Decode(&update) != nil || update.Title != "#3: The 3 Keys" || update.Teaser != body {
			t.Error("incorrect handoff", update)
		}
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"success":true}`)
	}))
	defer srv.Close()
	a, r := standalonePublicationFixture(t, srv.URL)
	d := findDoc(&r, "teaser")
	d.Text = "SESSION #003: The 3 Keys\n\n" + body
	original := d.Text
	if err := a.prepareRelease(&r); err != nil {
		t.Fatal(err)
	}
	r.Approved = true
	if err := a.publish(&r); err != nil || d.Text != original || receiptState(r, "Foundry") != "queued" {
		t.Fatal("correct numbered handoff failed", err, d.Text)
	}
}
