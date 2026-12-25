// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitHistoryAggregate(t *testing.T) {
	lines := []string{
		"---",
		"tags: [synthetic]",
		"---",
		"# Campaign archive",
		"Preamble not played.",
		"<!-- gm-chronicler:synthetic -->",
		"# #12: The Gate",
		"**Date:** yesterday",
		"Non-summary detail.",
		"## Summary",
		"The gate opened.  ",
		"They met [[Neri|the guard]].",
		"",
		"### Chapter: Beyond the Gate",
		"  Neri crossed.",
		"### GM Notes",
		"Private plans.",
		"#### More plans",
		"Other spoilers.",
		"### Dramatic Return",
		"Neri returned.",
		"## Detailed Notes",
		"Irrelevant detail.",
		"## Snarky",
		"Variant.",
		"<!-- gm-chronicler:another -->",
		"# 13: Home",
		"**Players:** Neri",
		"## Chapter: Retreat",
		"They rested.",
		"## Preparation for next session",
		"Future events.",
		"# #14: Not yet played",
		"## Prep",
		"More future events.",
	}
	got, err := splitHistory("Session Notes.md", []byte("\ufeff"+strings.Join(lines, "\r\n")), unspecifiedHistory)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int][]SourcePart{
		12: {
			{Locator: "lines 11-12", Heading: "# #12: The Gate > ## Summary", Text: strings.Join(lines[10:12], "\n"), Start: 11, End: 12},
			{Locator: "lines 15-15", Heading: "# #12: The Gate > ## Summary > ### Chapter: Beyond the Gate", Text: lines[14], Start: 15, End: 15},
			{Locator: "lines 21-21", Heading: "# #12: The Gate > ## Summary > ### Dramatic Return", Text: lines[20], Start: 21, End: 21},
		},
		13: {{Locator: "lines 30-30", Heading: "# 13: Home > ## Chapter: Retreat", Text: lines[29], Start: 30, End: 30}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestSplitHistoryChapterContext(t *testing.T) {
	lines := []string{
		"# Chapter I: The Gate",
		"Chapter preamble, not played body.",
		"# #4: The Search",
		"## Summary",
		"They searched.",
		"### Chapter: Vault",
		"They entered the vault.",
		"### #5: Future Prep",
		"Future action.",
		"# #4: The Search (Dramatic)",
		"Variant not played.",
		"# #5: Prep for the Vault",
		"Future plans.",
		"# #5: Dramatic Escape",
		"They escaped.",
		"# Chapter II: Home",
		"Another chapter preamble.",
		"# 6: Return",
		"They arrived home.",
		"# #7: Return - Snarky Recap",
		"Another variant.",
	}
	got, err := splitHistory("Session Notes.md", []byte(strings.Join(lines, "\n")), unspecifiedHistory)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int][]SourcePart{
		4: {
			{Locator: "lines 5-5", Heading: "# Chapter I: The Gate > # #4: The Search > ## Summary", Text: lines[4], Start: 5, End: 5},
			{Locator: "lines 7-7", Heading: "# Chapter I: The Gate > # #4: The Search > ## Summary > ### Chapter: Vault", Text: lines[6], Start: 7, End: 7},
		},
		5: {{Locator: "lines 15-15", Heading: "# Chapter I: The Gate > # #5: Dramatic Escape", Text: lines[14], Start: 15, End: 15}},
		6: {{Locator: "lines 19-19", Heading: "# Chapter II: Home > # 6: Return", Text: lines[18], Start: 19, End: 19}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	standalone, err := splitHistory("0004 - Search.md", []byte("# Chapter I\nPreamble.\n# The Search\n## Chapter: Vault\nThey searched."), 4)
	if err != nil || len(standalone[4]) != 1 || standalone[4][0].Heading != "# Chapter I > # The Search > ## Chapter: Vault" || standalone[4][0].Text != "They searched." {
		t.Fatalf("standalone chapter: %#v, %v", standalone, err)
	}
}

func TestSplitHistoryStandalone(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		number     int
		wantKey    int
		wantText   string
	}{
		{"titled", "# The Gate\n## Metadata\nUnplayed.\n## Chapter One\nA gate opened.\n## Variants\nNot played.", 4, 4, "A gate opened."},
		{"untitled", "A gate opened.\n## GM Notes\nUnplayed.", 4, 4, "A gate opened."},
		{"linked", "# #9: The Gate\nA gate opened.", 9, 9, "A gate opened."},
		{"session zero", "# #0: The Gate\nA gate opened.", unspecifiedHistory, 0, "A gate opened."},
		{"numbered zero file with summary", "# Welcome\nRaw setup.\n## Summary\nA gate opened.\n### Table Rules\nPrivate setup.", 0, 0, "A gate opened."},
		{"zero file without played section", "# Welcome\nLoose notes.\n## Setup\nPrivate setup.", 0, 0, ""},
		{"explicit zero setup only", "# #0: Welcome\n## Character Creation\nPrivate setup.\n## GM Notes\nPrivate notes.", unspecifiedHistory, 0, ""},
		{"private zero title", "# #0: Welcome (Private account)\n## Summary\nPrivate play.", unspecifiedHistory, 0, ""},
		{"nested zero not prior play", "# #1: The Gate\n## Summary\n### Session #0\nNot numbered play.\n### Arrival\nA gate opened.", unspecifiedHistory, 1, "A gate opened."},
		{"private and setup in later play", "# #1: The Gate\n## Summary\n### **Private account**\n#### Arrival\nPrivate play.\n### GM-only plans\nPrivate plans.\n### Setup\nPrivate setup.\n### Arrival\nA gate opened.", unspecifiedHistory, 1, "A gate opened."},
		{"only numbered variant", "Preamble.\n# #4: The Gate (Snarky Recap)\nVariant.", 4, 0, ""},
		{"only numbered prep", "Preamble.\n# #4: The Gate (Prep for next session)\nFuture plan.", 4, 0, ""},
		{"unscoped", "# A title\nA gate opened.", unspecifiedHistory, 0, ""},
		{"hidden", "# #1: Played\n<!--\n# #1: ignored\nsecret\n-->\n```markdown\n# #1: ignored\nsecret\n```\n%%hidden%%\nA gate opened.", unspecifiedHistory, 1, "A gate opened."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := splitHistory("Full.md", []byte(tc.text), tc.number)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantText == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected history: %#v", got)
				}
				return
			}
			if len(got) != 1 || len(got[tc.wantKey]) != 1 || got[tc.wantKey][0].Text != tc.wantText {
				t.Fatalf("unexpected history: %#v", got)
			}
		})
	}
}

func TestLibraryParseZeroRejectsAmbiguousSources(t *testing.T) {
	for _, tc := range []struct{ name, role, text string }{
		{"0000 - Welcome.md", "history", "# Session #1\n## Summary\nNot zero."},
		{"0000 - Welcome.md", "history", "# #0 : Welcome\n## Summary\nMalformed heading."},
		{"0000 - Welcome.md", "history", "# 0 - Welcome\n## Summary\nMalformed heading."},
		{"0000 - Welcome.md", "history", "# Welcome\n## Summary\nInitial notes.\n# Later\n## Summary\nMore notes."},
		{"0000 - Welcome.md", "history", "# #0:\n## Summary\nMissing explicit title."},
		{"Session Notes.md", "history", "# Session #0\n## Summary\nMalformed aggregate zero."},
		{"Unnumbered.notes-transcript.md", "transcript", "# Transcript\nNot explicitly numbered."},
		{"0000 - Welcome.md", "transcript", "# Transcript\nNot a legacy transcript filename."},
		{"0000 - Setup.notes-transcript.md", "transcript", "# Transcript\nSetup only."},
	} {
		if got, err := libraryParse(librarySource{Name: tc.name, Role: tc.role, Scope: "previous"}, []byte(tc.text)); err == nil || got != nil {
			t.Errorf("accepted ambiguous %s: %v (%v)", tc.name, got, err)
		}
	}
}

func TestSplitHistoryRejectsInvalid(t *testing.T) {
	for _, tc := range []struct {
		name, text string
	}{
		{"duplicate", "# #2: The Gate\nPlayed.\n# 02: Another Gate\nMore played."},
		{"duplicate empty", "# #2: Empty\n# #2: Played\nPlayed."},
		{"filename number mismatch", "# 3: Wrong session\nPlayed."},
		{"invalid UTF-8", "\xff"},
		{"NUL", "text\x00"},
		{"invalid number", "# #9999999999999999999999999: Title"},
		{"ambiguous standalone", "# The Gate\nPlayed.\n# Another Gate\nPlayed."},
		{"oversize", strings.Repeat("x", maxMaterialText+1)},
		{"too many lines", strings.Repeat("\n", maxMaterialLines)},
		{"oversize line", "# #1: Played\n" + strings.Repeat("x", maxPartBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := splitHistory("Full.md", []byte(tc.text), 2); err == nil || got != nil {
				t.Fatalf("expected error, got %v, %v", got, err)
			}
		})
	}
}
