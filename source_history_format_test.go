// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestHistoryStructuralDeclarations(t *testing.T) {
	full := "# Session 23\n\n## Doorway\nThey opened the door.\n\nThey held it open.\n\n## Bridge\nThey crossed the bridge.\n"
	legacy := "<!-- gm-chronicler:" + releaseHash([]byte("synthetic-release")) + " -->\n" + full
	published := legacy + "<!-- /gm-chronicler -->\n"
	for _, tc := range []struct {
		name, file, text string
		number, session  int
		want             []string
	}{
		{"published", "Session Notes.md", published + "## Field ledger\nNot played.", unspecifiedHistory, 23, []string{"They opened the door.", "They held it open.", "They crossed the bridge."}},
		{"ambiguous legacy declared", "Archive.md", "# 61: The Secret of the Well\n<!-- played-history -->\n## Stonework\nThey repaired the well.\n<!-- /played-history -->\n## Survey\nNot played.", unspecifiedHistory, 61, []string{"They repaired the well."}},
		{"selected transcript", "0000 - A Private Audience.notes-transcript.md", "# Transcript\nThey met the weaver.\n## GM Notes\nNot played.", 0, 0, []string{"They met the weaver."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := splitHistory(tc.file, []byte(tc.text), tc.number)
			var text []string
			for _, p := range got[tc.session] {
				text = append(text, p.Text)
			}
			if err != nil || len(got) != 1 || !reflect.DeepEqual(text, tc.want) {
				t.Fatalf("played scope: %q, %v", text, err)
			}
		})
	}
	for _, tc := range []struct{ text, diagnostic string }{
		{legacy, "<!-- /gm-chronicler -->"},
		{legacy + "## Field ledger\nNot played.", "<!-- /gm-chronicler -->"},
		{legacy + "```\n<!-- /gm-chronicler -->\n```\nNot played.", "<!-- /gm-chronicler -->"},
		{legacy + "## GM Notes\nNot played.\n<!-- /gm-chronicler -->", "scene"},
		{"# Session 23\n## Doorway\nNot played.\n<!-- /gm-chronicler -->", "marker"},
		{"# 61: The Well\n## Stonework\nNot played.", "Summary"},
		{"# 61: The Well\n<!-- played-history -->\n## Stonework\nNot played.\n# 62: Another record\n<!-- /played-history -->", "boundary"},
	} {
		if got, err := splitHistory("Session Notes.md", []byte(tc.text), unspecifiedHistory); got != nil || !errors.Is(err, errNoPlayedHistory) || !strings.Contains(err.Error(), tc.diagnostic) {
			t.Errorf("expected safe %q diagnostic, got %v (%v)", tc.diagnostic, got, err)
		}
	}
}
