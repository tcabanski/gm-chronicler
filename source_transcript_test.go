// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const witnessDialogue = "# Transcript\n<!-- hidden -->\n%% hidden %%\nA: one  <!-- two\nthree <!-- four\n\n%%\nB: hidden\n%%\n\nB: five\n## Private\nB: hidden\n## Setup\nA: hidden\n"
const witnessSubtitles = "1\n00:00:00,000 --> 00:00:01,000\nA: one <!-- two\n\n2\n00:00:01,000 --> 00:00:02,000\nA: three <!-- four\n\n3\n00:00:02,000 --> 00:00:03,000\nB: five\n"

func TestVaultTranscriptLiteralWitness(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Witness")
	base := "RPG/Campaigns/" + c.ObsidianFolder + "/"
	stem := base + "Transcripts/0017 - Example"
	md, srt := stem+transcriptSuffix, stem+".srt"
	raw := "\ufeff" + strings.ReplaceAll(witnessDialogue, "\n", "\r\n")
	post := func(paths ...string) (int, string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"campaign": c.ID, "paths": paths})
		if err != nil {
			t.Fatal(err)
		}
		w := localRequest(a, "POST", "/api/library/import", bytes.NewReader(body), "application/json", testCSRF)
		return w.Code, w.Body.String()
	}
	sourceFixture(t, a.cfg.Vault, md, raw)
	sourceFixture(t, a.cfg.Vault, srt, witnessSubtitles)
	sourceFixture(t, a.cfg.Vault, base+"Sources.md", "[[Transcripts/0017 - Example.srt]]")
	items, err := gatherSources(a.cfg.Vault, c.ObsidianFolder)
	if err != nil || len(items) != 1 || items[0].Path != md {
		t.Fatal("witness must not be discovered as a source", items, err)
	}
	if code, body := post(md); code != 200 {
		t.Fatalf("exact witnessed import: %d %s", code, body)
	}
	entries, err := libraryEntries(a.db, c.ID)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	saved := entries[0]
	if saved.Path != md || saved.Number != 17 || saved.Role != "transcript" || saved.Scope != "previous" || saved.Digest != hash([]byte(raw)) {
		t.Fatal("incorrect assignment", saved)
	}
	var original []byte
	if err := a.db.QueryRow(`SELECT raw FROM library_content WHERE digest=?`, saved.Digest).Scan(&original); err != nil || string(original) != raw {
		t.Fatal("source bytes not preserved", err)
	}
	parts, err := a.libraryParts(saved, "", 10)
	if err != nil || len(parts) != 2 || parts[0].Locator != "lines 4-5" || parts[0].Text != "A: one  <!-- two\nthree <!-- four" || parts[1].Text != "B: five" {
		t.Fatal("incorrect literal or played scope", parts, err)
	}
	if code := readerRevisionUpload(t, a, c.ID, saved, saved.Revision, raw); code != 400 {
		t.Fatal("manual replacement reused a witnessed index", code)
	}

	// Equivalent cue regrouping neither duplicates nor revises the assignment.
	regrouped := "1\n00:00:00,000 --> 00:00:01,000\nA: one <!-- two three <!-- four\n\n2\n00:00:01,000 --> 00:00:02,000\nB: five\n"
	sourceFixture(t, a.cfg.Vault, srt, regrouped)
	if code, body := post(md); code != 200 {
		t.Fatalf("regrouped witness: %d %s", code, body)
	}
	clean := base + "Transcripts/0018 - Clean" + transcriptSuffix
	sourceFixture(t, a.cfg.Vault, clean, "A: six\n<!-- hidden -->\n")
	if err := os.Remove(filepath.Join(a.cfg.Vault, srt)); err != nil {
		t.Fatal(err)
	}
	if code, body := post(clean, md); code != 400 || !strings.Contains(body, filepath.Base(md)) || !strings.Contains(body, "line 4") || !strings.Contains(body, "missing") || strings.Contains(body, a.cfg.Vault) || strings.Contains(body, "three") {
		t.Fatalf("unsafe missing witness result: %d %s", code, body)
	}
	entries, err = libraryEntries(a.db, c.ID)
	if err != nil || len(entries) != 1 || entries[0] != saved {
		t.Fatal("reimport was not idempotent or rollback lost the original revision", entries, err)
	}
	if code, body := post(clean); code != 200 {
		t.Fatalf("clean transcript requires no witness: %d %s", code, body)
	}
	// A same-directory link is still unsafe, even when its target matches exactly.
	sourceFixture(t, a.cfg.Vault, stem+".other.srt", witnessSubtitles)
	if err := os.Symlink(filepath.Base(stem)+".other.srt", filepath.Join(a.cfg.Vault, srt)); err != nil {
		t.Fatal(err)
	}
	if code, body := post(md); code != 400 || !strings.Contains(body, "unsafe") || strings.Contains(body, a.cfg.Vault) {
		t.Fatalf("unsafe witness path accepted or disclosed: %d %s", code, body)
	}

	// A later successful refresh must not alter the witnessed revision.
	sourceFixture(t, a.cfg.Vault, md, "# Transcript\nA: revised\n")
	if code, body := post(md); code != 200 {
		t.Fatalf("clean refresh: %d %s", code, body)
	}
	current, err := libraryRevision(a.db, c.ID, saved.ID, 0)
	if err != nil || current.Revision != saved.Revision+1 || current.Material == saved.Material {
		t.Fatal("refresh did not create a new index revision", current, err)
	}
	frozen, err := libraryRevision(a.db, c.ID, saved.ID, saved.Revision)
	if err != nil || frozen != saved {
		t.Fatal("previous assignment changed", frozen, err)
	}
	parts, err = a.libraryParts(frozen, "", 10)
	if err != nil || len(parts) != 2 || parts[0].Text != "A: one  <!-- two\nthree <!-- four" {
		t.Fatal("previous material changed", parts, err)
	}
}

func TestTranscriptWitnessAcceptsZeroDurationCue(t *testing.T) {
	s := librarySource{Name: "0017 - Example" + transcriptSuffix, Role: "transcript", Number: 17, Scope: "previous"}
	raw := []byte(witnessDialogue)
	_, err := libraryParse(s, raw)
	unclosed, ok := err.(unclosedHistoryHTML)
	if !ok {
		t.Fatalf("test must exercise the literal retry, got %v", err)
	}
	srt := strings.Replace(witnessSubtitles, "00:00:01,000 --> 00:00:02,000", "00:00:01,000 --> 00:00:01,000", 1)
	if _, err := verifyTranscriptWitness(s, raw, int(unclosed), func() ([]byte, error) { return []byte(srt), nil }); err != nil {
		t.Fatalf("zero-duration cue rejected: %v", err)
	}
}

func TestTranscriptWitnessAlignsLeadingS(t *testing.T) {
	s := librarySource{Name: "0017 - Example" + transcriptSuffix, Role: "transcript", Number: 17, Scope: "previous"}
	// The same word starts an SRT cue but falls on a continuation line in Markdown.
	raw := []byte(strings.Replace(witnessDialogue, "three <!--", "sample <!--", 1))
	_, err := libraryParse(s, raw)
	unclosed, ok := err.(unclosedHistoryHTML)
	if !ok {
		t.Fatalf("test must exercise the literal retry, got %v", err)
	}
	srt := strings.Replace(witnessSubtitles, "three <!--", "sample <!--", 1)
	if _, err := verifyTranscriptWitness(s, raw, int(unclosed), func() ([]byte, error) { return []byte(srt), nil }); err != nil {
		t.Fatalf("exact witness rejected: %v", err)
	}
}

func TestTranscriptWitnessRejectsUnsafeProof(t *testing.T) {
	s := librarySource{Name: "0017 - Example" + transcriptSuffix, Role: "transcript", Number: 17, Scope: "previous"}
	for _, tc := range []struct{ name, md, srt string }{
		{"first cue only", witnessDialogue, strings.Split(witnessSubtitles, "\n\n")[0]},
		{"extra cue", witnessDialogue, witnessSubtitles + "\n4\n00:00:03,000 --> 00:00:04,000\nB: six\n"},
		{"changed label", witnessDialogue, strings.Replace(witnessSubtitles, "B: five", "A: five", 1)},
		{"different words", witnessDialogue, strings.Replace(witnessSubtitles, "B: five", "B: four", 1)},
		{"missing leading s", strings.Replace(witnessDialogue, "B: five", "B: sample", 1), strings.Replace(witnessSubtitles, "B: five", "B: ample", 1)},
		{"extra standalone s", witnessDialogue, strings.Replace(witnessSubtitles, "B: five", "B: s five", 1)},
		{"case change", witnessDialogue, strings.Replace(witnessSubtitles, "B: five", "B: Five", 1)},
		{"malformed time", witnessDialogue, strings.Replace(witnessSubtitles, "00:00:00,000", "00:00,000", 1)},
		{"reversed time", witnessDialogue, strings.Replace(witnessSubtitles, "00:00:00,000", "00:00:02,000", 1)},
		{"wrong order", witnessDialogue, strings.Replace(witnessSubtitles, "\n2\n", "\n1\n", 1)},
		{"markup label", strings.Replace(witnessDialogue, "A: one", "[A]: one", 1), strings.Replace(witnessSubtitles, "A: one", "[A]: one", 1)},
		{"nested label", strings.Replace(witnessDialogue, "three <!--", "B: three <!--", 1), strings.Replace(witnessSubtitles, "A: three <!--", "A: one\nB: three <!--", 1)},
		{"standalone comment", "# Transcript\nA: one\n\n<!-- two\nB: hidden\n", witnessSubtitles},
		{"opener outside played", "# Transcript\nA: one\n## Setup\nA: one <!-- two\n", witnessSubtitles},
		{"later opener outside played", witnessDialogue + "\nB: six <!-- seven\n", witnessSubtitles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := libraryParse(s, []byte(tc.md))
			unclosed, ok := err.(unclosedHistoryHTML)
			if !ok {
				t.Fatalf("test must exercise the literal retry, got %v", err)
			}
			if parts, err := verifyTranscriptWitness(s, []byte(tc.md), int(unclosed), func() ([]byte, error) { return []byte(tc.srt), nil }); err == nil || parts != nil {
				t.Fatal("unsafe proof accepted", parts)
			}
		})
	}
}

func TestTranscriptWitnessDoesNotOverrideMatchedComments(t *testing.T) {
	s := librarySource{Name: "0017 - Example" + transcriptSuffix, Role: "transcript", Number: 17, Scope: "previous"}
	raw := "# Transcript\nA: visible\n\nA: preface <!--\nB: hidden\n-->\n\nB: visible\n"
	parsed, err := libraryParse(s, []byte(raw))
	if err != nil || len(parsed[17]) != 2 || parsed[17][0].Text != "A: visible" || parsed[17][1].Text != "B: visible" {
		t.Fatal("matched comment leaked or changed normal parsing", parsed, err)
	}
}
