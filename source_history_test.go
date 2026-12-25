// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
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
		"## Summary",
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
		},
		13: {{Locator: "lines 30-30", Heading: "# 13: Home > ## Summary", Text: lines[29], Start: 30, End: 30}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestSplitHistoryTopLevelBoundaries(t *testing.T) {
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
		"# Appendix",
		"Future plans.",
		"# #5: Dramatic Escape",
		"They escaped.",
		"# Chapter II: Home",
		"Another chapter preamble.",
		"# 6: Return",
		"They arrived home.",
		"# Return appendix",
		"Another variant.",
	}
	got, err := splitHistory("Session Notes.md", []byte(strings.Join(lines, "\n")), unspecifiedHistory)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int][]SourcePart{
		4: {
			{Locator: "lines 5-5", Heading: "# #4: The Search > ## Summary", Text: lines[4], Start: 5, End: 5},
		},
		5: {{Locator: "lines 15-15", Heading: "# #5: Dramatic Escape", Text: lines[14], Start: 15, End: 15}},
		6: {{Locator: "lines 19-19", Heading: "# 6: Return", Text: lines[18], Start: 19, End: 19}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	standalone, err := splitHistory("0004 - Search.md", []byte("# The Search\n## Summary\nThey searched."), 4)
	if err != nil || len(standalone[4]) != 1 || standalone[4][0].Heading != "# The Search > ## Summary" || standalone[4][0].Text != "They searched." {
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
		{"titled", "# The Gate\n## Metadata\nUnplayed.\n## Summary\nA gate opened.\n## Variants\nNot played.", 4, 4, "A gate opened."},
		{"untitled", "A gate opened.", 4, 0, ""},
		{"linked", "# #9: The Gate\nA gate opened.", 9, 9, "A gate opened."},
		{"session zero", "# #0: The Gate\nA gate opened.", unspecifiedHistory, 0, "A gate opened."},
		{"numbered zero file with summary", "# Welcome\nRaw setup.\n## Summary\nA gate opened.\n### Table Rules\nPrivate setup.", 0, 0, "A gate opened."},
		{"zero file without played section", "# Welcome\nLoose notes.\n## Setup\nPrivate setup.", 0, 0, ""},
		{"explicit zero setup only", "# #0: Welcome\n## Character Creation\nPrivate setup.\n## GM Notes\nPrivate notes.", unspecifiedHistory, 0, ""},
		{"private zero title", "# #0: Welcome (Private account)\n## Summary\nPrivate play.", unspecifiedHistory, 0, ""},
		{"nested zero not prior play", "# #1: The Gate\n## Summary\nA gate opened.\n### Session #0\nNot numbered play.", unspecifiedHistory, 1, "A gate opened."},
		{"private and setup in later play", "# #1: The Gate\n## Summary\nA gate opened.\n### **Private account**\n#### Arrival\nPrivate play.\n### GM-only plans\nPrivate plans.\n### Setup\nPrivate setup.", unspecifiedHistory, 1, "A gate opened."},
		{"only numbered variant", "Preamble.\n# #4: The Gate (Snarky Recap)\nVariant.", 4, 0, ""},
		{"only numbered prep", "Preamble.\n# #4: The Gate (Prep for next session)\nFuture plan.", 4, 0, ""},
		{"unscoped", "# A title\nA gate opened.", unspecifiedHistory, 0, ""},
		{"hidden", "# #1: Played\n<!--\n# #1: ignored\nsecret\n-->\n```markdown\n# #1: ignored\nsecret\n```\n%%hidden%%\nA gate opened.", unspecifiedHistory, 1, "A gate opened."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := splitHistory("Full.md", []byte(tc.text), tc.number)
			if tc.wantText == "" {
				if len(got) != 0 || err != nil && !errors.Is(err, errNoPlayedHistory) {
					t.Fatalf("unexpected history: %#v (%v)", got, err)
				}
				return
			}
			if err != nil || len(got) != 1 || len(got[tc.wantKey]) != 1 || got[tc.wantKey][0].Text != tc.wantText {
				t.Fatalf("unexpected history: %#v (%v)", got, err)
			}
		})
	}
}

func TestLibraryParseNumberedPlainTranscripts(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		number, line     int
	}{
		{"0000 - Crossing.notes-transcript.md", "Guide: We lowered the basket.", "Guide: We lowered the basket.", 0, 1},
		{"0018 - The Secret Orchard.notes-transcript.md", "\ufeffKeeper: Shall we plant here?\r\nGuest: By the wall.\r\n", "Keeper: Shall we plant here?\nGuest: By the wall.", 18, 1},
		{"0096 - A Draft at Dawn.notes-transcript.md", "\n\nCaller: Open the shutters.", "Caller: Open the shutters.", 96, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := librarySource{Name: tc.name, Role: "transcript", Scope: "previous", Number: tc.number}
			got, err := libraryParse(s, []byte(tc.text))
			parts := got[tc.number]
			if err != nil || len(got) != 1 || len(parts) != 1 || parts[0].Text != tc.want || parts[0].Heading != "" || parts[0].Start != tc.line || parts[0].End != tc.line+strings.Count(tc.want, "\n") {
				t.Fatalf("wrong plain transcript: %+v (%v)", got, err)
			}
		})
	}
}

func TestLibraryParseRejectsUndeclaredPlayedProse(t *testing.T) {
	for _, tc := range []struct {
		name, role, text string
		number           int
	}{
		{"0000 - Crossing.md", "history", "Guide: We lowered the basket.", 0},
		{"0018 - Orchard.md", "history", "They planted by the wall.", 18},
		{"Shutters.md", "history", "They opened the shutters.", 96},
		{"96 - Shutters.notes-transcript.md", "transcript", "Caller: Open the shutters.", 96},
		{"0096 - .notes-transcript.md", "transcript", "Caller: Open the shutters.", 96},
		{"0096 - Shutters.notes-transcript.md", "transcript", "Caller: Open the shutters.", 95},
		{"0018 - Orchard.notes-transcript.md", "transcript", "# 18 - Orchard\nKeeper: Dig here.", 18},
		{"0018 - Orchard.notes-transcript.md", "transcript", "Keeper: Dig here.\n\n## Private\nSecret plans.", 18},
		{"0096 - Shutters.notes-transcript.md", "transcript", "# Setup\nCaller: Test the recorder.", 96},
		{"0096 - Shutters.notes-transcript.md", "transcript", "<!-- Hidden -->\n\n", 96},
	} {
		s := librarySource{Name: tc.name, Role: tc.role, Scope: "previous", Number: tc.number}
		if got, err := libraryParse(s, []byte(tc.text)); err == nil && len(got) != 0 {
			t.Errorf("accepted undeclared prose from %s (%s, %d): %+v", tc.name, tc.role, tc.number, got)
		}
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

func TestHistoryDeclaredScope(t *testing.T) {
	for _, tc := range []struct {
		name, file, text, want string
		number                 int
	}{
		{"archive", "Archive.md", "# 17: Draft of the Treaty\n## Summary\nThey signed the treaty.\n### Negotiator's envelope\nUnplayed.\n## Appendix\nUnplayed.", "They signed the treaty.", unspecifiedHistory},
		{"standalone", "0043 - Sundial.md", "Sundial\n=======\nCustodian's drawer\n------------------\nUnplayed.\n\nSummary\n-------\nThey reset the sundial.", "They reset the sundial.", 43},
		{"transcript", "0082 - Raft.notes-transcript.md", "# Transcript\nWe pulled the raft ashore.\n## After the call\nUnplayed.", "We pulled the raft ashore.", 82},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts, err := splitHistory(tc.file, []byte(tc.text), tc.number)
			var body []string
			for _, session := range parts {
				for _, part := range session {
					body = append(body, part.Text)
				}
			}
			if err != nil || len(parts) != 1 || strings.Join(body, "\n") != tc.want {
				t.Fatalf("wrong played scope: %q, %v", body, err)
			}
		})
	}
	for _, text := range []string{
		"# 21: Stonework\n## Mason's ledger\nUnplayed.",
		"# Ropeway\nPossible route.\n## Surveyor's pocketbook\nUnplayed.",
		"# Gardens\n## Watering schedule\nUnplayed.",
	} {
		if got, err := splitHistory("Archive.md", []byte(text), 21); err == nil && len(got) != 0 {
			t.Fatalf("ambiguous scope promoted: %+v", got)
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
