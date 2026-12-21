// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
