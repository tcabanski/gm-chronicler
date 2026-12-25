// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestLibraryRankedDomainsBeforeExpansions(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Ranked domains")
	part := func(n int, text string) SourcePart {
		return SourcePart{Heading: "Open", Locator: fmt.Sprint(n), Text: text, Start: n, End: n}
	}
	var parts []SourcePart
	for i := 1; i <= 24; i++ {
		text := "Neighbor"
		if i%2 == 0 {
			text = "Black Gate Alice Bobby"
		}
		parts = append(parts, part(i, text))
	}
	ref := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", parts...)
	for i := range parts {
		if i%2 == 1 {
			parts[i].Text += " Celia"
		}
	}
	history := libraryTestSource(t, a, c.ID, "history", "previous", 1, "", parts...)
	ruling := libraryTestSource(t, a, c.ID, "ruling", "current", 0, "", part(1, "Black Gate ruling"))
	entries := []libraryEntry{ref, history, ruling}
	hits, e := a.librarySearch(entries, 2, []string{"Black Gate", "Alice", "Bobby", "Celia"})
	if e != nil || len(hits) < 12 {
		t.Fatal(hits, e)
	}
	foundHistory := false
	for _, h := range hits[:12] {
		if h.Text == "Neighbor" || h.ID == ruling.ID {
			t.Fatal("Ranked budget displaced", h)
		}
		foundHistory = foundHistory || h.ID == history.ID
	}
	if !foundHistory {
		t.Fatal("History starved by reference hits")
	}
	counts := map[string]int{}
	for _, h := range hits {
		counts[h.ID]++
	}
	if counts[ref.ID] != 12 || counts[history.ID] != 12 {
		t.Fatal("Expansion domain imbalance", counts)
	}
	hits, e = a.librarySearch([]libraryEntry{ruling}, 0, []string{"Black Gate"})
	if e != nil || len(hits) != 1 || hits[0].ID != ruling.ID {
		t.Fatal("Operator search omitted ruling", hits, e)
	}
	terms := libraryTerms([]string{"Black Gate", "Alice", "Bobby"})
	contrast := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", part(1, "Black and Alice by a gate"), part(2, "Black Gate with Alice and Bobby"))
	ranked, e := a.libraryParts(contrast, terms, 2)
	if e != nil || len(ranked) != 2 || ranked[0].Locator != "2" || ranked[0].score >= ranked[1].score {
		t.Fatal("Phrase and participant match did not rank higher", ranked, e)
	}
	other := libraryTestCampaign(t, a, "Unrelated ranking data")
	libraryTestSource(t, a, other.ID, "reference", "current", 0, "", part(1, strings.Repeat("Black Gate Alice Bobby. ", 50)))
	again, e := a.libraryParts(contrast, terms, 2)
	if e != nil || !slices.Equal(ranked, again) {
		t.Fatal("Unrelated campaign changed pinned ranking", again, e)
	}
}

func TestLibraryQueryDiversity(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic diverse queries")
	part := func(n int, heading, text string) SourcePart {
		return SourcePart{Heading: heading, Locator: fmt.Sprint(n), Text: text, Start: n, End: n}
	}
	var parts []SourcePart
	for i := 1; i <= 30; i++ {
		// Broad matches dominate the aggregate score, even matching the
		// creature's individual words (but not its complete name).
		parts = append(parts, part(i, "Old harbor trade routes", "Old harbor trade routes: a drake near a glimmer."))
	}
	queries := []string{"old harbor trade routes", "ferry schedule", "market stalls", "warehouse stock", "river crossing"}
	for _, q := range queries[1:] {
		for i := 0; i < 2; i++ {
			parts = append(parts, part(len(parts)+1, "Topics", q))
		}
	}
	parts = append(parts, part(len(parts)+1, "Bestiary", "Glimmer Drake"), part(len(parts)+2, "Artifacts", "Silver Sigil"))
	ref := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", parts...)
	other := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", part(1, "Creatures", "Thornwisp"))
	queries = append(queries, "Glimmer Drake", "GLIMMER-drake", "Silver Sigil", "Thornwisp")
	hits, e := a.librarySearch([]libraryEntry{ref, other}, 2, queries)
	if e != nil || len(hits) < 12 || len(hits) > 24 {
		t.Fatal(hits, e)
	}
	seen := map[string]bool{}
	for _, h := range hits {
		key := h.ID + ":" + h.Locator
		if seen[key] {
			t.Fatal("Duplicate ranked/expanded excerpt", key)
		}
		seen[key] = true
	}
	for _, target := range []string{"Glimmer Drake", "Silver Sigil", "Thornwisp"} {
		found := false
		for _, h := range hits[:12] {
			found = found || h.Text == target
		}
		if !found {
			t.Fatal("Targeted query lost from ranked results", target)
		}
	}
	if !strings.Contains(hits[0].Text, "Silver Sigil") || !slices.ContainsFunc(hits[:12], func(h libraryHit) bool { return strings.Contains(h.Text, "Old harbor trade routes") }) {
		t.Fatal("BM25 did not favor the rare match or preserve the broad query", hits[:12])
	}
}

func TestLibraryQueryDiversityScope(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic scoped diversity")
	other := libraryTestCampaign(t, a, "Other synthetic campaign")
	part := func(n int, heading, text string) SourcePart {
		return SourcePart{Heading: heading, Locator: fmt.Sprint(n), Text: text, Start: n, End: n}
	}
	var parts []SourcePart
	for i := 1; i <= 15; i++ {
		parts = append(parts, part(i, "Open", "Old harbor trade routes"))
	}
	parts = append(parts, part(16, "Bestiary", "Glimmer Drake eligible"), part(17, "Secret > Glimmer Drake", "Glimmer Drake excluded"), part(18, "", "Glimmer Drake excluded unknown heading"))
	libraryTestSource(t, a, c.ID, "reference", "current", 0, "Secret", parts...)
	libraryTestSource(t, a, c.ID, "reference", "current", 0, "Missing heading", part(1, "Glimmer Drake", "Glimmer Drake excluded unresolved restriction"))
	for _, policy := range []struct {
		role, scope string
		number      int
	}{
		{"reference", "future", 0}, {"reference", "disabled", 0}, {"character", "current", 0},
		{"history", "previous", 2}, {"transcript", "previous", 3}, {"ruling", "current", 0},
	} {
		libraryTestSource(t, a, c.ID, policy.role, policy.scope, policy.number, "", part(1, "Glimmer Drake", "Glimmer Drake excluded "+policy.role+policy.scope))
	}
	libraryTestSource(t, a, other.ID, "reference", "current", 0, "", part(1, "Glimmer Drake", "Glimmer Drake excluded other campaign"))
	obsolete := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", part(1, "Glimmer Drake", "Glimmer Drake excluded superseded"))
	replacement := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", part(1, "Open", "Replacement reference"))
	retired := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", part(1, "Glimmer Drake", "Glimmer Drake excluded retired"))
	replacement.Relation, replacement.Target = "supersedes", obsolete.ID
	retired.Retired = true
	tx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	for _, s := range []libraryEntry{replacement, retired} {
		s.Revision++
		if e = libraryInsert(tx, c.ID, s); e != nil {
			t.Fatal(e)
		}
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	r := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Private: true, Number: 2}
	d := RunData{Settings: c.settings()}
	if e := a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	notes, e := a.researchNotes(r, d, []string{"Old harbor trade routes", "Glimmer Drake"})
	if e != nil || len(notes) < 12 || len(notes) > 24 {
		t.Fatal(notes, e)
	}
	found := false
	for i, note := range notes {
		if strings.Contains(note.Text, "excluded") {
			t.Fatal("Ineligible excerpt surfaced", note)
		}
		found = found || i < 12 && note.Text == "Glimmer Drake eligible"
	}
	if !found {
		t.Fatal("Eligible targeted match lost")
	}
}

func TestLibraryQueryTermLimits(t *testing.T) {
	var broad []string
	for i := 0; i < 60; i++ {
		broad = append(broad, fmt.Sprintf("w%d", i))
	}
	queries := []string{strings.Join(broad, " "), "Glimmer Drake", "glimmer-drake"}
	for i := 0; i < 60; i++ {
		queries = append(queries, fmt.Sprintf("term%d", i))
	}
	terms, phrases := librarySearchTerms(queries)
	if len(strings.Split(terms, " OR ")) != 48 || len(phrases) != 48 || phrases[0] != "glimmer drake" || strings.Count(terms, `"glimmer drake"`) != 1 {
		t.Fatal("Distinct phrase budget not preserved", terms, phrases)
	}
}

func TestLibraryBaseMandatoryEndingsAndPinGuards(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Mandatory and endings")
	part := func(n int, heading, text string) SourcePart {
		return SourcePart{Heading: heading, Locator: fmt.Sprint(n), Text: text, Start: n, End: n}
	}
	libraryTestSource(t, a, c.ID, "ruling", "current", 0, "", part(1, "GM", "Ruling A"), part(2, "GM", "Ruling B"))
	libraryTestSource(t, a, c.ID, "correction", "current", 0, "Secret", part(1, "# Open", "Correction A"), part(2, "# Chapter > ## Secret", "Excluded"), part(3, "# Open", "Correction B"))
	libraryTestSource(t, a, c.ID, "history", "previous", 1, "", part(1, "Played", "Opening"), part(2, "Played", "Earlier"), part(3, "Played", "Mid"), part(4, "Played", "Later"), part(5, "Played", "Ending"))
	r := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Private: true, Number: 2}
	d := RunData{Settings: c.settings()}
	if e := a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	notes, e := a.researchNotes(r, d, nil)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(notes)
	for _, want := range []string{"Ruling A", "Ruling B", "Correction A", "Correction B", "Ending"} {
		if !strings.Contains(string(b), want) {
			t.Fatal("Missing", want, string(b))
		}
	}
	for _, bad := range []string{"Opening", "Earlier", "Excluded"} {
		if strings.Contains(string(b), bad) {
			t.Fatal("Unexpected", bad, string(b))
		}
	}
	var pin libraryPin
	if e = json.Unmarshal(d.Research, &pin); e != nil {
		t.Fatal(e)
	}
	key := libraryCorrectionKey(pin)
	for i := range pin.Sources {
		pin.Sources[i].Role = "reference"
	}
	d.Research, _ = json.Marshal(pin)
	resolved, e := a.resolveResearchPin(r, d, c.ID)
	if e != nil || libraryCorrectionKey(resolved) != key {
		t.Fatal("Forged policy changed correction key", e)
	}
	pin.Mandatory = []ContextNote{{Text: "Legacy unclassified control"}}
	d.Research, _ = json.Marshal(pin)
	if _, e = a.researchNotes(r, d, nil); e == nil {
		t.Fatal("Accepted legacy mandatory text")
	}
	pin.Mandatory = nil
	pin.Number++
	d.Research, _ = json.Marshal(pin)
	if e = a.freezeResearch(r, &d); e == nil {
		t.Fatal("Accepted pin with different cutoff")
	}
}

func TestLibraryLeadSupportIsConservative(t *testing.T) {
	if !libraryLeadSupported("Roll!", "Roll!\nsecond line") || libraryLeadSupported("Roll", "Troll") || libraryLeadSupported("Alice took the key", "Alice did not take the key") {
		t.Fatal("Lead must quote contiguous original cue words")
	}
	group := "[1 0s] Alice: Hello.\n[2 2s] Bobby: Roll!\nsecond line\n"
	cue, ok := libraryCueText(group, 1, 2, 1)
	if !ok || libraryLeadSupported("Roll!", cue) {
		t.Fatal("Adjacent uncited cue must not support lead")
	}
	cue, ok = libraryCueText(group, 1, 2, 2)
	if !ok || !libraryLeadSupported("Roll!", cue) {
		t.Fatal("Cited cue should support exact lead")
	}
}
