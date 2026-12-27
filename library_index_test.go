// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"strconv"
	"strings"
	"testing"
)

func seedLegacyIndex(t *testing.T, a *App, campaign string, s librarySource, raw, suffix string) libraryEntry {
	t.Helper()
	s.ID, s.Revision, s.Parts = randomID(), 1, 1
	digest := hash([]byte(raw))
	entry := libraryEntry{librarySource: s, Digest: digest, Material: digest + suffix}
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := libraryIndex(tx, digest, entry.Material, []byte(raw), []SourcePart{{Heading: "Summary", Locator: "line 1", Text: "Obsolete excerpt"}}); err != nil {
		t.Fatal(err)
	}
	if err := libraryInsert(tx, campaign, entry); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestLibraryReaderRevisionRefresh(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Reader refresh")
	path := "RPG/Campaigns/" + c.ObsidianFolder + "/Session Notes.md"
	const raw = `# 2: Estuary
## Summary
The crew repaired a buoy.

# 5: Orchard
## Summary
The crew counted nests.

# 8: Quarry
## Summary
The crew measured a fault.
`
	sourceFixture(t, a.cfg.Vault, path, raw)
	var legacy []libraryEntry
	for _, n := range []int{2, 5, 8, 9} {
		s := librarySource{Name: "Session Notes.md", Path: path, Role: "history", Scope: "previous", Number: n, Description: "Operator classification"}
		if n == 5 {
			s.Retired, s.Scope = true, "future"
		}
		if n == 8 {
			s.Restricted = "Summary"
		}
		legacy = append(legacy, seedLegacyIndex(t, a, c.ID, s, raw, fmt.Sprintf(":history:%d", n)))
	}
	run := Run{Number: 8}
	pin := libraryPin{Campaign: c.ID, Number: run.Number, Sources: legacy[:1]}
	frozen, err := json.Marshal(pin)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		t.Helper()
		w := localJSON(a, "/api/library/import", map[string]any{"campaign": c.ID, "paths": []string{path}})
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	refresh()
	for i, wantText := range []string{"The crew repaired a buoy.", "The crew counted nests.", "The crew measured a fault.", ""} {
		old := legacy[i]
		got, err := libraryRevision(a.db, c.ID, old.ID, 0)
		want := old
		want.Revision++
		want.Retired = wantText == ""
		if err != nil || got.librarySource != want.librarySource || got.Digest != old.Digest || (got.Material == old.Material) != want.Retired {
			t.Fatalf("session %d: got %+v (%v), old %+v", old.Number, got, err, old)
		}
		if want.Retired {
			continue
		}
		// Verify partitioning independently of scope and heading restrictions below.
		got.Restricted = ""
		parts, err := a.libraryParts(got, "", 10)
		if err != nil || len(parts) != 1 || strings.TrimSpace(parts[0].Text) != wantText {
			t.Fatalf("session %d: wrong index: %+v (%v)", old.Number, parts, err)
		}
	}
	resolved, err := a.resolveResearchPin(run, RunData{Research: frozen}, c.ID)
	if err != nil || len(resolved.Sources) != 1 || resolved.Sources[0] != legacy[0] {
		t.Fatal("pinned revision changed", resolved, err)
	}
	parts, err := a.libraryParts(resolved.Sources[0], "", 10)
	if err != nil || len(parts) != 1 || parts[0].Text != "Obsolete excerpt" {
		t.Fatal("legacy index lost", parts, err)
	}
	refresh()
	entries, err := libraryEntries(a.db, c.ID)
	if err != nil || len(entries) != len(legacy) {
		t.Fatal(entries, err)
	}
	for _, s := range entries {
		if s.Revision != 2 {
			t.Fatal("refresh was not idempotent", s)
		}
	}
	for _, cutoff := range []int{2, 8, 10} {
		hits, err := a.librarySearch(entries, cutoff, []string{"crew obsolete"})
		if err != nil || cutoff == 2 && len(hits) != 0 || cutoff > 2 && (len(hits) != 1 || hits[0].ID != legacy[0].ID) {
			t.Fatal("cutoff, restriction, or retirement ignored", cutoff, hits, err)
		}
	}
}

func readerRevisionUpload(t *testing.T, a *App, campaign string, source libraryEntry, revision int, raw string) int {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	fields := map[string]string{"campaign": campaign, "role": source.Role, "scope": source.Scope, "number": strconv.Itoa(source.Number)}
	if revision > 0 {
		fields["id"], fields["revision"] = source.ID, strconv.Itoa(revision)
	}
	for k, v := range fields {
		if err := m.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	part, err := m.CreateFormFile("file", source.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return localRequest(a, "POST", "/api/library", &body, m.FormDataContentType(), testCSRF).Code
}

func TestLibraryReaderRevisionScopedTranscript(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Scoped transcript replacement")
	const played = "The courier arrived."
	const private = "The courier carries a private agenda."
	const raw = "# Transcript\n" + played + "\n## GM Notes\n" + private
	s := librarySource{Name: "0009 - Courier.notes-transcript.md", Role: "transcript", Scope: "previous", Number: 9}
	old := seedLegacyIndex(t, a, c.ID, s, raw, ":material:.md")
	rename := old
	rename.Name = "Courier.md"
	if status := readerRevisionUpload(t, a, c.ID, rename, old.Revision, raw); status != 400 {
		t.Fatal("renaming a scoped transcript changed the reader", status)
	}
	if status := readerRevisionUpload(t, a, c.ID, old, old.Revision, raw); status != 200 {
		t.Fatal("scoped replacement was not accepted", status)
	}
	current, err := libraryRevision(a.db, c.ID, old.ID, 0)
	if err != nil || current.Revision != 2 || current.Material == old.Material || current.Material == libraryMaterial(old.Digest, rename.librarySource) {
		t.Fatal("scoped transcript reused an unscoped index", current, err)
	}
	parts, err := a.libraryParts(current, "", 10)
	if err != nil || len(parts) != 1 || strings.TrimSpace(parts[0].Text) != played {
		t.Fatal("replacement did not isolate played transcript", parts, err)
	}
}

func TestLibraryReaderRevisionReplacement(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Reader replacement")
	dest := libraryTestCampaign(t, a, "Reader recipient")
	const raw = "# Summary\nThe workshop rang a bell.\n"
	old := seedLegacyIndex(t, a, c.ID, librarySource{Name: "Workshop.md", Role: "guide", Scope: "reference"}, raw, ":material:.md")
	// A different assignment on the same bytes supplies the private digest lineage.
	seedLegacyIndex(t, a, c.ID, librarySource{Name: "Workshop.md", Role: "guide", Scope: "reference", Restricted: "Summary"}, raw, ":material:.md")
	for _, tc := range []struct{ revision, status int }{{0, 200}, {1, 200}, {1, 409}, {2, 200}, {0, 200}} {
		if status := readerRevisionUpload(t, a, c.ID, old, tc.revision, raw); status != tc.status {
			t.Fatalf("upload with revision %d: got %d, want %d", tc.revision, status, tc.status)
		}
	}
	entries, err := libraryEntries(a.db, c.ID)
	if err != nil || len(entries) != 2 {
		t.Fatal("duplicate upload changed assignments", entries, err)
	}
	got, err := libraryRevision(a.db, c.ID, old.ID, 0)
	if err != nil || got.Revision != 2 || got.Material == old.Material || got.Digest != old.Digest {
		t.Fatal("same-byte replacement did not upgrade once", got, err)
	}
	parts, err := a.libraryParts(got, "", 10)
	if err != nil || len(parts) != 1 || !strings.Contains(parts[0].Text, "The workshop rang a bell.") {
		t.Fatal("replacement reused the obsolete index", parts, err)
	}
	w := localJSON(a, "/api/library/share", map[string]any{"campaign": c.ID, "destination": dest.ID, "id": got.ID, "revision": got.Revision})
	if w.Code != 400 {
		t.Fatal("replacement bypassed private digest lineage", w.Code, w.Body.String())
	}
}
