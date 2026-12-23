// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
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
	if libraryScore(terms, "", "Black Gate with Alice and Bobby") >= libraryScore(terms, "", "Black and Alice by a gate") {
		t.Fatal("Phrase and participant match did not rank higher")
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
