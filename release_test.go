// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReleaseSnapshotAndRecovery(t *testing.T) {
	vault, state := t.TempDir(), t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	markdown := []byte("# Chronicle\n\nA bard’s story.\n")
	old := []byte("# Earlier tales\n")
	if err := os.WriteFile(filepath.Join(vault, "all.md"), old, 0644); err != nil {
		t.Fatal(err)
	}
	plan, err := PrepareRelease(vault, "session-1", "sessions/one.md", "all.md", markdown, map[string][]byte{"sessions/summary.md": []byte("A summary\n")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vault, "sessions")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepare modified vault: %v", err)
	}
	if plan.Files[0].BaseHash != "" || plan.Files[1].BaseHash != releaseHash(old) {
		t.Fatal("incorrect base snapshot")
	}
	// Simulated interruption after journal fsync and writing the full document.
	journal, err := json.Marshal(releaseJournal{Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(state, releaseJournalName(plan.ID))
	if err := os.WriteFile(journalPath, journal, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(vault, "sessions"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, plan.Files[0].Path), markdown, 0644); err != nil {
		t.Fatal(err)
	}
	for _, publish := range []func() error{func() error { return RecoverRelease(state, plan.ID) }, func() error { return PublishRelease(state, plan) }, func() error { return VerifyRelease(plan) }} {
		if err := publish(); err != nil {
			t.Fatal(err)
		}
	}
	aggregate, err := os.ReadFile(filepath.Join(vault, "all.md"))
	if err != nil || !bytes.HasPrefix(aggregate, old) || bytes.Count(aggregate, markdown) != 1 {
		t.Fatalf("unexpected aggregate %s: %v", aggregate, err)
	}
	data, err := os.ReadFile(journalPath)
	var completed releaseJournal
	if err != nil || json.Unmarshal(data, &completed) != nil || !completed.Done {
		t.Fatal("journal not completed", err)
	}
	if info, err := os.Stat(journalPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("journal must be private", err)
	}
	resnapshot, err := PrepareRelease(vault, "session-1", "sessions/one.md", "all.md", markdown, nil)
	if err != nil || !bytes.Equal(resnapshot.Files[1].Data, aggregate) {
		t.Fatal("aggregate was not idempotent", err)
	}
}

func TestPrepareReleaseBoundsCanonicalRecap(t *testing.T) {
	vault := t.TempDir()
	old := "# 16: Old catalog\r\n\r\nThe crew packed at dawn."
	if err := os.WriteFile(filepath.Join(vault, "all.md"), []byte(old), 0640); err != nil {
		t.Fatal(err)
	}
	markdown := "# Session 17\r\n\r\nThe ferry left at dawn.\r\n\r\n## At the quay\r\n\r\nThe crew unloaded the crates.\r\n"
	plan, err := PrepareRelease(vault, "ferry", "Full.md", "all.md", []byte(markdown), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := old + "\n\n<!-- gm-chronicler:" + releaseHash([]byte("ferry")) + " -->\n" + markdown + "<!-- /gm-chronicler -->\n"
	if string(plan.Files[0].Data) != markdown || string(plan.Files[1].Data) != want || plan.Files[1].BaseHash != releaseHash([]byte(old)) {
		t.Fatalf("incorrect release snapshot: full=%q aggregate=%q", plan.Files[0].Data, plan.Files[1].Data)
	}
	history, err := splitHistory("all.md", plan.Files[1].Data, unspecifiedHistory)
	if err != nil || len(history) != 2 || len(history[16]) != 1 || len(history[17]) != 2 {
		t.Fatalf("legacy and new records did not roundtrip: %v, %v", history, err)
	}
}

func TestPrepareReleaseDoesNotAppendOnReplay(t *testing.T) {
	const first = "# Session 31\n\nThe gardener brought in the seedlings."
	const markdown = first + "\n\nThey marked each row."
	marker := "<!-- gm-chronicler:" + releaseHash([]byte("garden")) + " -->\n"
	next := "<!-- gm-chronicler:" + releaseHash([]byte("later")) + " -->\n# Session 32\n\nThe rain arrived.\n<!-- /gm-chronicler -->\n"
	for _, close := range []string{"", "<!-- /gm-chronicler -->\n"} {
		vault := t.TempDir()
		aggregate := marker + markdown + "\n" + close + "\n" + next
		if err := os.WriteFile(filepath.Join(vault, "all.md"), []byte(aggregate), 0644); err != nil {
			t.Fatal(err)
		}
		plan, err := PrepareRelease(vault, "garden", "Full.md", "all.md", []byte(markdown), nil)
		if err != nil || string(plan.Files[1].Data) != aggregate || string(plan.Files[0].Data) != markdown {
			t.Fatalf("replay changed aggregate with closing line %q: %v", close, err)
		}
		if _, err := PrepareRelease(vault, "garden", "Full.md", "all.md", []byte(markdown+"\n\nThey watered the soil."), nil); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("changed recap should conflict: %v", err)
		}
		if close != "" {
			if _, err := PrepareRelease(vault, "garden", "Full.md", "all.md", []byte(first), nil); !errors.Is(err, ErrReleaseConflict) {
				t.Fatalf("truncated bounded recap should conflict: %v", err)
			}
		}
	}
}

func TestPrepareReleaseHistoryRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name, markdown, invalid string
		number                  int
		want                    []string
	}{
		{"plain", "# Session 7\n\nThey shelved the clay.", "\n\n## Private\nThe kiln was still hot.", 7, []string{"They shelved the clay."}},
		{"scenes", "# Session 28\r\n\r\n## Loft: an echo!\r\n\r\nThey rang a bell.  \r\n\r\n## Below the stairs\r\n\r\nThe echo faded.\r\n", "\r\n## Unfinished scene\r\n", 28, []string{"They rang a bell.  ", "The echo faded."}},
		{"mixed", "# Session 102\n\nThey counted the panes.\n\n## Rain, then light\n\nThey opened a shutter.\n", "\n<!-- played-history -->\n", 102, []string{"They counted the panes.", "They opened a shutter."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vault := t.TempDir()
			plan, err := PrepareRelease(vault, tc.name, "Full.md", "Session Notes.md", []byte(tc.markdown), nil)
			if err != nil {
				t.Fatal(err)
			}
			if string(plan.Files[0].Data) != tc.markdown {
				t.Fatal("full recap bytes changed")
			}
			published := append(bytes.Clone(plan.Files[1].Data), []byte("\n## Inventory\nOutside the recap.\n")...)
			got, err := splitHistory("Session Notes.md", published, unspecifiedHistory)
			var prose []string
			for _, part := range got[tc.number] {
				prose = append(prose, part.Text)
			}
			if err != nil || len(got) != 1 || !slices.Equal(prose, tc.want) {
				t.Fatalf("roundtrip got %q, %v; want %q", prose, err, tc.want)
			}
			if _, err := PrepareRelease(vault, tc.name, "Full.md", "Session Notes.md", []byte(tc.markdown+tc.invalid), nil); err == nil {
				t.Error("accepted invalid recap")
			}
		})
	}
}

func TestPrepareReleaseRejectsEmbeddedHistoryControls(t *testing.T) {
	vault := t.TempDir()
	for name, injection := range map[string]string{
		"opening":  "  <!-- gm-chronicler:" + releaseHash([]byte("another id")) + " -->\r\n",
		"closing":  "Inline <!-- /gm-chronicler --> marker.\n",
		"record":   "# 53: An unplayed event\n\n## Summary\n\nUnverified text.\n",
		"setext":   "53: An unplayed event\n===\n\nUnverified text.\n",
		"comment":  "<!-- Unverified text. -->\n",
		"fenced":   "```md\nUnverified text.\n```\n",
		"callout":  "> [!note]\n> Unverified text.\n",
		"indented": "    ## Private\n    Unverified text.\n",
	} {
		t.Run(name, func(t *testing.T) {
			markdown := "# Session 52\n\nThe workshop reopened.\n\n" + injection
			if _, err := PrepareRelease(vault, "workshop", "Full.md", "all.md", []byte(markdown), nil); err == nil {
				t.Fatal("accepted embedded history control")
			}
		})
	}
	for _, directive := range []string{"<!-- played-history -->", "<!-- /played-history -->", "<!--played-history", "> <!-- /gm-chronicler -->"} {
		if _, err := PrepareRelease(vault, "legacy", "Full.md", "all.md", []byte("# Legacy recap\n"+directive), nil); err == nil {
			t.Errorf("accepted source control in legacy recap: %q", directive)
		}
		if _, err := PrepareRelease(vault, "optional", "Full.md", "all.md", []byte("# Session 52\n\nThe workshop reopened."), map[string][]byte{"Summary.md": []byte(directive)}); err == nil {
			t.Errorf("accepted source control in optional recap: %q", directive)
		}
	}
	for _, title := range []string{"# Session 052", "# Session 100001", "# Session 52 "} {
		if _, err := PrepareRelease(vault, "numbered", "Full.md", "all.md", []byte(title+"\n\nThe workshop reopened."), nil); err == nil {
			t.Errorf("accepted invalid numbered recap title: %q", title)
		}
	}
	if entries, err := os.ReadDir(vault); err != nil || len(entries) != 0 {
		t.Fatalf("rejected preparations changed vault: %v, %v", entries, err)
	}
}

func TestReleaseRejectsConflict(t *testing.T) {
	vault, state := t.TempDir(), t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	plan, err := PrepareRelease(vault, "id", "full.md", "all.md", []byte("# Text\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(vault, "all.md")
	if err := os.WriteFile(path, []byte("operator edit\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := PublishRelease(state, plan); !errors.Is(err, ErrReleaseConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(vault, "full.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight conflict must not write another destination")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "operator edit\n" {
		t.Fatal("conflicting file was changed", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := PublishRelease(state, plan); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("edit after release\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := RecoverRelease(state, plan.ID); !errors.Is(err, ErrReleaseConflict) {
		t.Fatalf("want conflict on completed release, got %v", err)
	}
}

func TestReleaseRejectsUnsafePaths(t *testing.T) {
	vault, outside, state := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vault, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "new.md"), filepath.Join(vault, "link.md")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../escaped.md", filepath.Join(outside, "new.md"), "outside/new.md", "link.md", "sub/../new.md", "all.md"} {
		if _, err := PrepareRelease(vault, "id", path, "all.md", []byte("# Text\n"), nil); err == nil {
			t.Fatalf("accepted unsafe path %q", path)
		}
	}
	plan, err := PrepareRelease(vault, "id", "nested/new.md", "all.md", []byte("# Text\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vault, "nested")); err != nil {
		t.Fatal(err)
	}
	if err := PublishRelease(state, plan); err == nil {
		t.Fatal("accepted a symlink added after preparation")
	}
	if children, err := os.ReadDir(outside); err != nil || len(children) != 0 {
		t.Fatal("wrote outside vault", err)
	}
	if err := os.Remove(filepath.Join(vault, "nested")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(vault, vault+"-moved"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Remove(vault)
		os.Rename(vault+"-moved", vault)
	})
	if err := os.Symlink(outside, vault); err != nil {
		t.Fatal(err)
	}
	if err := PublishRelease(state, plan); err == nil {
		t.Fatal("accepted a replaced vault root")
	}
}

func TestRenderPDF(t *testing.T) {
	pdf, err := RenderPDF("The bard’s chronicle", "# A tale\n\nCafé, naïve, élève — a chorus.\n\nVerse one  \nVerse two\n\n"+strings.Repeat("A long tale continues.\n", 80))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) || !bytes.Contains(pdf, []byte("/FontFile2")) || !bytes.Contains(pdf, []byte("/ToUnicode")) || bytes.Count(pdf, []byte("/Type /Page\n")) < 2 {
		t.Fatal("expected paginated PDF with embedded Unicode fonts")
	}
}
