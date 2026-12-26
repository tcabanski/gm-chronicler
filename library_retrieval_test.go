// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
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
	contrast := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", part(1, "Black and Alice by a gate"), part(2, "Black Gate with Alice and Bobby"))
	ranked, e := a.libraryParts(contrast, "Black Gate", 2)
	if e != nil || len(ranked) != 2 || ranked[0].Locator != "2" {
		t.Fatal("Exact phrase did not rank higher", ranked, e)
	}
	other := libraryTestCampaign(t, a, "Unrelated ranking data")
	libraryTestSource(t, a, other.ID, "reference", "current", 0, "", part(1, strings.Repeat("Black Gate Alice Bobby. ", 50)))
	again, e := a.libraryParts(contrast, "Black Gate", 2)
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

func TestLibraryMultiwordTopicCoverage(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic topic coverage")
	var entries []libraryEntry
	for _, source := range []struct {
		role, scope string
		number      int
	}{
		{"reference", "current", 0}, {"history", "previous", 1},
	} {
		var parts []SourcePart
		add := func(heading, locator, text string) {
			n := len(parts) + 1
			parts = append(parts, SourcePart{Heading: heading, Locator: locator, Text: text, Start: n, End: n})
		}
		for i := 0; i < 36; i++ {
			partial := "cobalt linen violet ochre"
			if i%2 == 0 {
				partial = "quartz copper prism bronze"
			}
			add("Open", fmt.Sprint(i), "alpha beta gamma delta "+partial)
		}
		padding := strings.Repeat("filler ", 40)
		add("Open", "exact", "violet prism "+padding)
		add("Open", "reordered", "quartz "+padding+"COBALT")
		add("Open", "separated", "linen "+padding+"copper")
		add("Open", "tie beyond budget", "bronze "+padding+"ochre")
		add("Closed", "excluded heading", "cobalt quartz cobalt linen copper violet prism")
		add("", "excluded unknown", "quartz cobalt copper linen")
		parts[0].Text += " " + source.role // Distinct material for the two domains.
		entries = append(entries, libraryTestSource(t, a, c.ID, source.role, source.scope, source.number, "Closed", parts...))
	}
	queries := []string{"alpha beta gamma delta", "Cobalt-quartz COBALT", "linen copper", "violet prism", "ochre bronze"}
	hits, err := a.librarySearch(entries, 2, queries)
	if err != nil || len(hits) < 12 || len(hits) > 24 {
		t.Fatal(hits, err)
	}
	for _, h := range hits {
		if strings.HasPrefix(h.Locator, "excluded") {
			t.Fatal("Ineligible excerpt surfaced", h)
		}
	}
	for _, s := range entries {
		for _, locator := range []string{"exact", "reordered", "separated"} {
			if !slices.ContainsFunc(hits[:12], func(h libraryHit) bool { return h.ID == s.ID && h.Locator == locator }) {
				t.Fatalf("%s: missing ranked locator %q", s.Role, locator)
			}
		}
	}
	shuffled := []string{queries[4], queries[2], queries[0], queries[3], queries[1]}
	again, err := a.librarySearch(entries, 2, shuffled)
	if err != nil || !slices.Equal(hits, again) {
		t.Fatal("Shuffling topics changed retrieval", err)
	}
}

func TestLibraryKeepsIndependentEvidenceForCoalescedTopics(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic independent evidence")
	var parts []SourcePart
	add := func(heading, locator, text string) {
		parts = append(parts, SourcePart{Heading: heading, Locator: locator, Text: text})
	}
	for i := range 2 * libraryPrimaryLimit {
		add("Open", fmt.Sprintf("index %d", i), "Torsion sleeve; induction cup; torsion sleeve; induction cup.")
		add("Open", fmt.Sprintf("neighbor %d", i), "Unmatched material.")
	}
	add("Open", "label", "Induction cup")
	add("Detail", "exact explanation", "The torsion sleeve twists to absorb a sudden load.")
	add("Detail", "unordered explanation", "The cup shields the sensor from induction during startup.")
	add("Closed", "excluded", "The induction cup must be calibrated before use.")
	queries := []string{"torsion sleeve", "induction cup"}
	crowded := slices.Clone(queries)
	for i := range libraryPrimaryLimit - 1 {
		topic := fmt.Sprintf("component%d", i)
		add("Detail", topic, topic+" needs verification.")
		crowded = append(crowded, topic)
	}
	s := libraryTestSource(t, a, c.ID, "reference", "current", 0, "Closed", parts...)
	modifier := libraryTestSource(t, a, c.ID, "adaptation", "current", 0, "", SourcePart{Locator: "modifier", Text: "Follow the revised tolerances."})
	modifier.Relation, modifier.Target = "modifies", s.ID
	entries := []libraryEntry{s, modifier}
	for _, tc := range []struct {
		name    string
		queries []string
		start   int
	}{
		{"before duplicate ranks", queries, 1},
		{"after controls before neighbors", crowded, libraryPrimaryLimit + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := a.librarySearch(entries, 2, tc.queries)
			if err != nil || len(hits) < libraryPrimaryLimit+4 || len(hits) > 24 {
				t.Fatalf("unexpected hit count %d: %v", len(hits), err)
			}
			if hits[libraryPrimaryLimit].Locator != "modifier" {
				t.Fatal("connected control did not lead expansion")
			}
			for i, want := range []string{"exact explanation", "unordered explanation"} {
				if got := hits[tc.start+i].Locator; got != want {
					t.Errorf("hit %d = %q, want %q", tc.start+i, got, want)
				}
			}
			if !slices.ContainsFunc(hits[libraryPrimaryLimit+1:], func(h libraryHit) bool { return h.Locator == "neighbor 0" }) {
				t.Fatal("eligible neighbor was lost")
			}
			if slices.ContainsFunc(hits, func(h libraryHit) bool { return h.Locator == "excluded" }) {
				t.Fatal("excluded evidence surfaced")
			}
			reversed := slices.Clone(tc.queries)
			slices.Reverse(reversed)
			again, err := a.librarySearch(entries, 2, reversed)
			if err != nil || !slices.Equal(hits, again) {
				t.Fatal("shuffling topics changed retrieval", err)
			}
		})
	}
}

func TestLibraryKeepsSharedAlternativeWithDifferentCoverage(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic shared alternatives")
	var parts []SourcePart
	add := func(heading, locator, text string) {
		parts = append(parts, SourcePart{Heading: heading, Locator: locator, Text: text})
	}
	add("Closed", "excluded", "Spring tension and shaft alignment must be checked together.")
	for i := range libraryPrimaryLimit - 1 {
		add("Open", fmt.Sprintf("repeat %d", i), "Seal pressure, spring tension, and shaft alignment are measured independently.")
		add("Open", fmt.Sprintf("neighbor %d", i), "Unmatched material.")
	}
	add("Detail", "shared alternative", "Adjust tension in the spring before checking alignment of the shaft.")
	s := libraryTestSource(t, a, c.ID, "reference", "current", 0, "Closed", parts...)
	queries := []string{"seal pressure", "spring tension", "shaft alignment"}
	hits, err := a.librarySearch([]libraryEntry{s}, 2, queries)
	if err != nil || len(hits) < 3 || hits[0].Locator != "repeat 0" || hits[1].Locator != "shared alternative" {
		t.Fatalf("want distinct shared coverage before repeated ranks and neighbors: %v (%v)", hits, err)
	}
	if slices.ContainsFunc(hits, func(h libraryHit) bool { return h.Locator == "excluded" }) {
		t.Fatal("excluded evidence surfaced")
	}
	slices.Reverse(queries)
	again, err := a.librarySearch([]libraryEntry{s}, 2, queries)
	if err != nil || !slices.Equal(hits, again) {
		t.Fatal("shuffling topics changed retrieval", err)
	}
}

func TestLibraryPreservesRankedHitsDisplacedByUnorderedCoverage(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic ranked displacement")
	var entries []libraryEntry
	for _, source := range []struct {
		role, scope string
		number      int
	}{
		{"reference", "current", 0}, {"history", "previous", 1},
	} {
		var parts []SourcePart
		add := func(locator, text string) {
			n := len(parts) + 1
			parts = append(parts, SourcePart{Heading: "Open", Locator: locator, Text: text, Start: n, End: n})
		}
		for i := 1; i <= 12; i++ {
			add(fmt.Sprint(i), "alpha beta gamma delta cobalt")
			add(fmt.Sprintf("filler %da", i), "unrelated filler")
			add(fmt.Sprintf("filler %db", i), "unrelated filler")
		}
		padding := strings.Repeat("filler ", 80)
		add("exact", "linen copper "+padding)
		add("unordered", "quartz "+padding+"cobalt")
		add("filler after unordered", "unrelated filler")
		// Keep the rare exact and unordered matches below the broad hits in BM25.
		for i := 0; i < 36; i++ {
			add(fmt.Sprintf("weak %d", i), "alpha "+padding)
		}
		entries = append(entries, libraryTestSource(t, a, c.ID, source.role, source.scope, source.number, "", parts...))
	}
	hits, err := a.librarySearch(entries, 2, []string{"alpha beta gamma delta", "linen copper", "cobalt quartz"})
	if err != nil || len(hits) != 24 {
		t.Fatalf("want 24 hits, got %d: %v", len(hits), err)
	}
	for _, s := range entries {
		var primary, expanded []string
		for i, h := range hits {
			if h.ID != s.ID {
				continue
			}
			if i < 12 {
				primary = append(primary, h.Locator)
			} else {
				expanded = append(expanded, h.Locator)
			}
		}
		if len(primary) != 6 || !slices.Contains(primary, "exact") || !slices.Contains(primary, "unordered") || slices.Contains(primary, "5") {
			t.Fatalf("%s: unexpected primary results %v", s.Role, primary)
		}
		if len(expanded) != 6 || expanded[0] != "5" || !slices.Contains(expanded, "filler 1a") || slices.Contains(expanded, "6") {
			t.Fatalf("%s: want only displaced rank 5 before adjacent filler, got %v", s.Role, expanded)
		}
	}
}

func TestLibraryCompleteTopicsBeforeRepeatedMatchesAndNeighbors(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic coverage turns")
	var parts []SourcePart
	add := func(locator, text string) {
		parts = append(parts, SourcePart{Locator: locator, Heading: "Open", Text: text})
	}
	for i := range 30 {
		add(fmt.Sprintf("repeat %d", i), "thermal limits")
		add(fmt.Sprintf("noise %da", i), "unrelated excerpt")
		add(fmt.Sprintf("noise %db", i), "unrelated excerpt")
	}
	queries := []string{"thermal limits"}
	for i := range 14 {
		queries = append(queries, fmt.Sprintf("sensor%d calibration%d", i, i))
		add(fmt.Sprintf("complete %d", i), fmt.Sprintf("Calibration%d is verified against sensor%d before installation.", i, i))
	}
	s := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", parts...)
	modifier := libraryTestSource(t, a, c.ID, "adaptation", "current", 0, "", SourcePart{Locator: "modifier", Text: "Use the revised procedure."})
	modifier.Relation, modifier.Target = "modifies", s.ID
	hits, err := a.librarySearch([]libraryEntry{s, modifier}, 2, queries)
	if err != nil || len(hits) != 24 {
		t.Fatalf("got %d hits, error %v", len(hits), err)
	}
	if hits[12].Locator != "modifier" {
		t.Fatalf("modifier did not lead expansions: %s", hits[12].Locator)
	}
	for i, h := range hits {
		if strings.HasPrefix(h.Locator, "noise") {
			t.Fatalf("neighbor displaced an uncovered topic or protected rank: %s", h.Locator)
		}
		if i < 12 && strings.HasPrefix(h.Locator, "repeat") && h.Locator != "repeat 0" {
			t.Fatalf("second exact match displaced a complete topic: %s", h.Locator)
		}
	}
	for i := range 14 {
		if !slices.ContainsFunc(hits, func(h libraryHit) bool { return h.Locator == fmt.Sprintf("complete %d", i) }) {
			t.Fatalf("lost complete topic %d", i)
		}
	}
}

func TestLibraryRanksContextAndDistinctivePartialMatches(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic lexical ranking")
	parts := []SourcePart{{Locator: "label", Text: "Pressure valve"}}
	for i := range 16 {
		parts = append(parts, SourcePart{Locator: fmt.Sprint(i), Text: "The device remains installed during inspection."})
	}
	parts = append(parts,
		SourcePart{Locator: "context", Text: "Open the pressure valve before removing the protective cover."},
		SourcePart{Locator: "distinctive", Text: "A manometer measures the difference between two pressures."},
	)
	for i := range parts {
		parts[i].Heading = "Open"
	}
	// If restricted rows counted toward document frequency, the distinctive
	// allowed term would look more common than the generic one.
	for i := range 24 {
		parts = append(parts, SourcePart{Locator: fmt.Sprintf("restricted %d", i), Heading: "Closed", Text: "A manometer is installed."})
	}
	s := libraryTestSource(t, a, c.ID, "reference", "current", 0, "Closed", parts...)
	for query, want := range map[string]string{"pressure valve": "context", "device manometer absent": "distinctive"} {
		ranks, err := a.libraryParts(s, query, 1)
		if err != nil || len(ranks) != 1 || ranks[0].Locator != want {
			t.Errorf("%q: want %s, got %v, error %v", query, want, ranks, err)
		}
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

func TestLibraryIndependentTopicsBeyond48(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Independent topics")
	var queries []string
	for i := range 62 {
		queries = append(queries, fmt.Sprintf("absent%d", i))
	}
	queries = append(queries, "spectral calibration", "zzzz measurement", "SPECTRAL-calibration")
	state := &wholeAnalysis{Batches: []analysisBatch{{Initial: analysisResult{Queries: queries[:64]}}}}
	if got := analysisResearchTopics(state); len(got) != 64 {
		t.Errorf("collected %d of 64 validated topics", len(got))
	}
	part := func(n int, heading, text string) SourcePart {
		return SourcePart{Heading: heading, Locator: fmt.Sprint(n), Text: text, Start: n, End: n}
	}
	var parts []SourcePart
	for i := range 60 {
		parts = append(parts, part(i+1, "Open", "spectral measurement"))
	}
	parts = append(parts, part(61, "Open", "spectral calibration"), part(62, "Open", "measurement for zzzz"),
		part(63, "Closed", "zzzz measurement"))
	ref := libraryTestSource(t, a, c.ID, "reference", "current", 0, "Closed", parts...)
	history := libraryTestSource(t, a, c.ID, "history", "previous", 1, "Closed", parts...)
	future := libraryTestSource(t, a, c.ID, "history", "previous", 2, "", part(1, "Open", "zzzz measurement"))
	entries := []libraryEntry{ref, history, future}
	hits, err := a.librarySearch(entries, 2, queries)
	if err != nil || len(hits) < 12 || len(hits) > 24 {
		t.Fatalf("want 12–24 hits, got %d: %v", len(hits), err)
	}
	for _, s := range []libraryEntry{ref, history} {
		for _, loc := range []string{"61", "62"} {
			if !slices.ContainsFunc(hits[:12], func(h libraryHit) bool { return h.ID == s.ID && h.Locator == loc }) {
				t.Errorf("missing %s primary match %s", s.Role, loc)
			}
		}
	}
	seen := map[[2]string]bool{}
	for _, h := range hits {
		key := [2]string{h.ID, h.Locator}
		if h.ID == future.ID || h.Locator == "63" || seen[key] {
			t.Fatalf("ineligible or duplicate hit %v", key)
		}
		seen[key] = true
	}
	slices.Reverse(queries)
	slices.Reverse(entries)
	again, err := a.librarySearch(entries, 2, queries)
	if err != nil || !slices.Equal(hits, again) {
		t.Fatalf("reversing topics and entries changed ordered hits: %v", err)
	}
}

func TestLibraryLongTopicKeepsLateWords(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Long topic")
	var words []string
	for i := range 61 {
		words = append(words, fmt.Sprintf("w%d", i))
	}
	query := strings.Join(words, " ")
	entry := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", SourcePart{Locator: "1", Text: words[60]})
	hits, err := a.librarySearch([]libraryEntry{entry}, 2, []string{query})
	if err != nil || len(hits) != 1 || hits[0].Text != words[60] {
		t.Fatalf("lost late word from a validated-length topic: %v, %v", hits, err)
	}
}

func TestLibraryManyOverlappingTopicsLatency(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Overlapping queries")
	parts := make([]SourcePart, 2048)
	for i := range parts {
		parts[i] = SourcePart{Locator: fmt.Sprint(i), Heading: "Open", Text: "sample " + strings.Repeat("padding ", 75)}
	}
	var queries []string
	for i := range 63 {
		queries = append(queries, fmt.Sprintf("sample absent%d", i))
	}
	queries = append(queries, "sample verified")
	parts[len(parts)-1].Text = queries[len(queries)-1]
	ref := libraryTestSource(t, a, c.ID, "reference", "current", 0, "", parts...)
	start := time.Now()
	hits, err := a.librarySearch([]libraryEntry{ref}, 2, queries)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("overlapping topic lookup took %v", elapsed)
	} else {
		t.Logf("overlapping topic lookup: %v", elapsed)
	}
	if err != nil || len(hits) < 12 || hits[0].Text != "sample verified" {
		t.Fatalf("exact match lost among overlapping partial hits (%d results, %v)", len(hits), err)
	}
}

func TestLibraryTopicOverflowIsNormalizedAndStable(t *testing.T) {
	queries := []string{strings.Repeat("!", 4*maxLibraryTopicBytes) + " A-x ", "a X", strings.Repeat("x", 5*maxLibraryTopicBytes)}
	for i := range 2 * maxLibraryTopics {
		queries = append(queries, fmt.Sprintf("W-%05d", i), fmt.Sprintf("w %05d", i))
	}
	topics := libraryTopics(slices.Values(queries))
	slices.Reverse(queries)
	if got := libraryTopics(slices.Values(queries)); len(topics) != maxLibraryTopics || topics[0] != "a x" || !slices.Equal(topics, got) {
		t.Fatal("overflow depended on raw spelling, duplicates or input order")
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
