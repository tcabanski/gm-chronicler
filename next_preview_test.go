// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func nextPreviewInt(v int) *int          { return &v }
func nextPreviewString(v string) *string { return &v }

func nextPreviewRun(title, teaser string, settings CampaignSettings) Run {
	r := Run{
		ID:        "synthetic-run",
		Version:   4,
		Slot:      "played-slot",
		Documents: []Document{{Kind: "teaser", Text: title + "\n\n" + teaser}},
	}
	setData(&r, RunData{Settings: settings})
	return r
}

func TestNextPreviewForTitleStripping(t *testing.T) {
	r := nextPreviewRun("Campaign #7: The Tide", "Synthetic teaser", CampaignSettings{
		UpdateNextTitle: true,
		TitlePrefix:     "Campaign ",
	})
	next := &SchedulerSession{
		ID:       "next-slot",
		Number:   nextPreviewInt(7),
		StartsAt: "2026-12-31T20:00:00Z",
		Content:  SchedulerContent{Title: "Old title", Teaser: "Old teaser"},
	}
	p, err := nextPreviewFor(r, next, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "Ready" || p.Title.Action != "Update" || p.Title.Current != "Old title" || p.Title.Proposed != "The Tide" {
		t.Fatalf("unexpected title preview: %+v", p)
	}
	if p.patch.Title == nil || *p.patch.Title != "The Tide" || p.patch.Teaser != nil {
		t.Fatalf("unexpected patch: %+v", p.patch)
	}
}

func TestNextPreviewForIndependentLocks(t *testing.T) {
	number := 7
	next := &SchedulerSession{
		ID:       "next-slot",
		Number:   &number,
		StartsAt: "2026-12-31T20:00:00Z",
		Content:  SchedulerContent{Title: "Old title", Teaser: "Old teaser"},
	}
	r := nextPreviewRun("Session 7: The Tide", "Synthetic teaser", CampaignSettings{
		UpdateNextTitle:  true,
		UpdateNextTeaser: true,
	})
	for _, tc := range []struct {
		name                          string
		titleManual, teaserManual     bool
		titleAction, teaserAction     string
		titleProposed, teaserProposed string
		patchTitle, patchTeaser       string
	}{
		{"title locked", true, false, "Keep GM edit", "Update", "Old title", "Synthetic teaser", "", "Synthetic teaser"},
		{"teaser locked", false, true, "Update", "Keep GM edit", "The Tide", "Old teaser", "The Tide", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := *next
			n.Content.TitleManual, n.Content.TeaserManual = tc.titleManual, tc.teaserManual
			p, err := nextPreviewFor(r, &n, false)
			if err != nil {
				t.Fatal(err)
			}
			if p.Title.Action != tc.titleAction || p.Title.Proposed != tc.titleProposed || p.Teaser.Action != tc.teaserAction || p.Teaser.Proposed != tc.teaserProposed {
				t.Fatalf("unexpected fields: %+v %+v", p.Title, p.Teaser)
			}
			if tc.patchTitle == "" {
				if p.patch.Title != nil {
					t.Fatal("locked title was patched")
				}
			} else if p.patch.Title == nil || *p.patch.Title != tc.patchTitle {
				t.Fatalf("title patch = %v, want %q", p.patch.Title, tc.patchTitle)
			}
			if tc.patchTeaser == "" {
				if p.patch.Teaser != nil {
					t.Fatal("locked teaser was patched")
				}
			} else if p.patch.Teaser == nil || *p.patch.Teaser != tc.patchTeaser {
				t.Fatalf("teaser patch = %v, want %q", p.patch.Teaser, tc.patchTeaser)
			}
		})
	}
}

func TestNextPreviewForDisabledFixedAndNoop(t *testing.T) {
	number := 7
	next := SchedulerSession{
		ID:       "next-slot",
		Number:   &number,
		StartsAt: "2026-12-31T20:00:00Z",
		Content:  SchedulerContent{Title: "Old title", Teaser: "Old teaser"},
	}

	t.Run("disabled", func(t *testing.T) {
		p, err := nextPreviewFor(nextPreviewRun("Session 7: The Tide", "Synthetic teaser", CampaignSettings{}), &next, false)
		if err != nil {
			t.Fatal(err)
		}
		if p.State != "Off" || p.Title.Action != "Off" || p.Teaser.Action != "Off" || p.Title.Proposed != "Old title" || p.Teaser.Proposed != "Old teaser" || p.patch.Title != nil || p.patch.Teaser != nil {
			t.Fatalf("unexpected disabled preview: %+v", p)
		}
	})

	t.Run("fixed", func(t *testing.T) {
		n := next
		n.Content = SchedulerContent{Title: "The Tide", Teaser: "Old teaser"}
		p, err := nextPreviewFor(nextPreviewRun("Session 7: The Tide", "Synthetic teaser", CampaignSettings{
			UpdateNextTitle:  true,
			UpdateNextTeaser: true,
			FixedTeaser:      "Fixed synthetic teaser",
		}), &n, false)
		if err != nil {
			t.Fatal(err)
		}
		if p.State != "Ready" || p.Title.Action != "Unchanged" || p.Title.Proposed != "The Tide" || p.Teaser.Action != "Fixed text" || p.Teaser.Proposed != "Fixed synthetic teaser" {
			t.Fatalf("unexpected fixed preview: %+v", p)
		}
		if p.patch.Title != nil || p.patch.Teaser == nil || *p.patch.Teaser != "Fixed synthetic teaser" {
			t.Fatalf("unexpected fixed patch: %+v", p.patch)
		}
	})

	t.Run("noop", func(t *testing.T) {
		n := next
		n.Content = SchedulerContent{Title: "The Tide", Teaser: "Synthetic teaser"}
		p, err := nextPreviewFor(nextPreviewRun("The Tide", "Synthetic teaser", CampaignSettings{
			UpdateNextTitle:  true,
			UpdateNextTeaser: true,
		}), &n, false)
		if err != nil {
			t.Fatal(err)
		}
		if p.State != "Ready" || p.Title.Action != "Unchanged" || p.Teaser.Action != "Unchanged" || p.patch.Title != nil || p.patch.Teaser != nil {
			t.Fatalf("unexpected no-op preview: %+v", p)
		}
		if p.patch.SlotID != "next-slot" || p.patch.Number != number {
			t.Fatalf("no-op lost target: %+v", p.patch)
		}
	})
}

func TestNextPreviewForTokenChanges(t *testing.T) {
	number := 7
	r := nextPreviewRun("The Tide", "Synthetic teaser", CampaignSettings{
		UpdateNextTitle:  true,
		UpdateNextTeaser: true,
	})
	next := SchedulerSession{
		ID:       "next-slot",
		Number:   &number,
		StartsAt: "2026-12-31T20:00:00Z",
		Content:  SchedulerContent{Title: "Old title", Teaser: "Old teaser"},
	}
	base, err := nextPreviewFor(r, &next, false)
	if err != nil {
		t.Fatal(err)
	}
	again, err := nextPreviewFor(r, &next, false)
	if err != nil {
		t.Fatal(err)
	}
	if base.Token == "" || again.Token != base.Token {
		t.Fatalf("token not stable: %q %q", base.Token, again.Token)
	}
	for _, tc := range []struct {
		name   string
		change func(*Run, *SchedulerSession)
	}{
		{"target slot", func(_ *Run, n *SchedulerSession) { n.ID = "other-slot" }},
		{"target number", func(_ *Run, n *SchedulerSession) { n.Number = nextPreviewInt(8) }},
		{"time", func(_ *Run, n *SchedulerSession) { n.StartsAt = "2027-01-01T20:00:00Z" }},
		{"version", func(r *Run, _ *SchedulerSession) { r.Version++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr, nn := r, next
			tc.change(&rr, &nn)
			p, err := nextPreviewFor(rr, &nn, false)
			if err != nil {
				t.Fatal(err)
			}
			if p.Token == base.Token {
				t.Fatal("token did not change")
			}
		})
	}
}

func TestNextPreviewForWaiting(t *testing.T) {
	r := nextPreviewRun("Session 7: The Tide", "Synthetic teaser", CampaignSettings{
		UpdateNextTitle:  true,
		UpdateNextTeaser: true,
	})
	for _, tc := range []struct {
		name string
		next *SchedulerSession
	}{
		{"missing next", nil},
		{"unnumbered next", &SchedulerSession{ID: "next-slot", StartsAt: "2026-12-31T20:00:00Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := nextPreviewFor(r, tc.next, false)
			if err != nil {
				t.Fatal(err)
			}
			if p.State != "Waiting for a date" || p.Number != nil || p.StartsAt != "" || p.patch.Title != nil || p.patch.Teaser != nil {
				t.Fatalf("unexpected waiting preview: %+v", p)
			}
		})
	}
	t.Run("superseded", func(t *testing.T) {
		p, err := nextPreviewFor(r, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if p.State != "Off" || p.Title.Action != "Off" || p.Teaser.Action != "Off" || p.Message != "Intervening session already started" || p.patch.Title != nil || p.patch.Teaser != nil {
			t.Fatalf("unexpected superseded preview: %+v", p)
		}
	})
}

func TestNextContentMismatch(t *testing.T) {
	approved := &SchedulerSession{
		ID:       "next-slot",
		Number:   nextPreviewInt(7),
		StartsAt: "2026-12-31T20:00:00Z",
		Content:  SchedulerContent{Title: "Old title", Teaser: "Approved teaser"},
	}
	patch := SchedulerNextContent{
		SlotID: "next-slot",
		Number: 7,
		Title:  nextPreviewString("New title"),
		Teaser: nextPreviewString("New teaser"),
	}
	matching := *approved
	matching.Content = SchedulerContent{Title: "New title", Teaser: "New teaser"}
	if got := nextContentMismatch(approved, patch, &matching); got != "" {
		t.Fatalf("matching session = %q", got)
	}

	partial := patch
	partial.Teaser = nil
	partialMatch := *approved
	partialMatch.Content.Title = "New title"
	if got := nextContentMismatch(approved, partial, &partialMatch); got != "" {
		t.Fatalf("partial patch should preserve approved teaser, got %q", got)
	}

	badPatch := patch
	badPatch.SlotID = "other-slot"
	if got := nextContentMismatch(approved, badPatch, &matching); got != "target" {
		t.Fatalf("patch slot mismatch = %q", got)
	}
	badPatch = patch
	badPatch.Number = 8
	if got := nextContentMismatch(approved, badPatch, &matching); got != "target" {
		t.Fatalf("patch number mismatch = %q", got)
	}

	for _, tc := range []struct {
		name   string
		change func(*SchedulerSession)
	}{
		{"slot", func(s *SchedulerSession) { s.ID = "other-slot" }},
		{"number", func(s *SchedulerSession) { s.Number = nextPreviewInt(8) }},
		{"time", func(s *SchedulerSession) { s.StartsAt = "2027-01-01T20:00:00Z" }},
		{"missing number", func(s *SchedulerSession) { s.Number = nil }},
	} {
		t.Run("target "+tc.name, func(t *testing.T) {
			got := matching
			tc.change(&got)
			if mismatch := nextContentMismatch(approved, patch, &got); mismatch != "target" {
				t.Fatalf("mismatch = %q", mismatch)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(*SchedulerSession)
	}{
		{"content", func(s *SchedulerSession) { s.Content.Teaser = "drift" }},
		{"lock", func(s *SchedulerSession) { s.Content.TitleManual = true }},
	} {
		t.Run("content "+tc.name, func(t *testing.T) {
			got := matching
			tc.change(&got)
			if mismatch := nextContentMismatch(approved, patch, &got); mismatch != "content" {
				t.Fatalf("mismatch = %q", mismatch)
			}
		})
	}
	if nextContentMismatch(nil, patch, &matching) != "target" || nextContentMismatch(approved, patch, nil) != "target" {
		t.Fatal("nil session accepted")
	}
}

func nextPreviewReconcileFixture(t *testing.T) (*App, Run, RunData, SchedulerSession) {
	t.Helper()
	a := publicationTestApp(t)
	r := nextPreviewRun("Session 7: The Tide", "Synthetic teaser", CampaignSettings{UpdateNextTitle: true})
	r.ID, r.Slot = "run-next", "played-slot"
	r.Receipts = []Receipt{{Destination: "Scheduler next content", State: "intent", Detail: "Next slot update reserved"}}
	approved := SchedulerSession{
		ID:       "next-slot",
		Number:   nextPreviewInt(7),
		StartsAt: "2026-12-31T20:00:00Z",
		Content:  SchedulerContent{Title: "Old title", Teaser: "Approved teaser"},
	}
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	data.Next, _ = json.Marshal(approved)
	setData(&r, data)
	return a, r, data, approved
}

func TestReconcileNextContentGETOnly(t *testing.T) {
	a, r, data, approved := nextPreviewReconcileFixture(t)
	observed := approved
	observed.Content.Title = "The Tide" // PATCH was applied before the response was lost.
	if err := a.reconcileNextContent(&r, &data, &observed); err != nil {
		t.Fatal(err)
	}
	saved, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if receiptState(saved, "Scheduler next content") != "verified" {
		t.Fatalf("receipt = %+v", saved.Receipts)
	}
	savedData, err := runData(saved)
	if err != nil {
		t.Fatal(err)
	}
	wantNext, _ := json.Marshal(observed)
	if string(savedData.Next) != string(wantNext) {
		t.Fatalf("persisted next = %s, want %s", savedData.Next, wantNext)
	}
}

func TestReconcileNextContentRejectsDriftAndTarget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*SchedulerSession)
		want   string
	}{
		{"untouched drift", func(s *SchedulerSession) {
			s.Content.Title = "The Tide"
			s.Content.Teaser = "Drifting teaser"
		}, "GET content or locks changed"},
		{"target mismatch", func(s *SchedulerSession) {
			s.Content.Title = "The Tide"
			s.StartsAt = "2027-01-01T20:00:00Z"
		}, "GET target changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, r, data, approved := nextPreviewReconcileFixture(t)
			observed := approved
			tc.change(&observed)
			before := append([]byte(nil), data.Next...)
			err := a.reconcileNextContent(&r, &data, &observed)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if receiptState(r, "Scheduler next content") != "intent" {
				t.Fatalf("receipt changed: %+v", r.Receipts)
			}
			if string(data.Next) != string(before) {
				t.Fatalf("approved snapshot overwritten: %s", data.Next)
			}
		})
	}
}
