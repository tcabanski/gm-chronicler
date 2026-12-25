// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const importBase = "RPG/Campaigns/Synthetic/"

func sourceFixture(t *testing.T, vault, name, text string) {
	t.Helper()
	path := filepath.Join(vault, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGatherSourcesScopedMetadata(t *testing.T) {
	vault := t.TempDir()
	sourceFixture(t, vault, importBase+"Sources.md", `# Sources
## Adventures
- [[RPG/Library/0003 - Voyage.pdf|Voyage]] — original adventure
## Guides
- [Travel guide](<Materials/Travel guide.md#Overview>) - sandbox guide
## Adaptation
- [[Version#Chapter|Local version]]
## Handouts
- ![[Materials/Letter.png]]
## History
- [[Session Notes/0004 - Arrival]]
- [[Session Notes/0005 - Prep]]
## Planning
- [[0004 - Root teaser]]
## References
- [[RPG/Campaigns/Other/Record]]
- [[RPG/Private/Secret]]
- [Web](https://example.invalid/)
<!-- [[Materials/Unlinked]] -->
%% [[Materials/Unlinked]] %%
## Private
- [[Materials/Unlinked]]
`)
	for _, name := range []string{
		"RPG/Library/0003 - Voyage.pdf", importBase + "Materials/Travel guide.md", importBase + "Materials/Version.md", importBase + "Materials/Letter.png", importBase + "Session Notes.md", importBase + "Session Notes/0000 - Beginning.md", importBase + "Session Notes/0004 - Arrival.md", importBase + "Transcripts/0004 - Arrival.notes-transcript.md", importBase + "Session Notes/0005 - Prep.md", importBase + "Session Notes/0004 - Arrival backup.md", importBase + "Session Notes/0004 - Arrival - Draft.md", importBase + "0004 - Root teaser.md", importBase + "Session Notes/notes.md", importBase + "Session Notes/Nested/0008 - Future.md", importBase + "Transcripts/0006 - Short.md", importBase + "Transcripts/0009 - Prep.notes-transcript.md", importBase + "Materials/Unlinked.md", "RPG/Campaigns/Other/Record.md", "RPG/Private/Secret.md", "Personal/Version.md",
	} {
		sourceFixture(t, vault, name, "[[Unlinked]]")
	}
	items, err := gatherSources(vault, "Synthetic")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		role   string
		number int
	}{
		"RPG/Library/0003 - Voyage.pdf": {"adventure", 0}, importBase + "Materials/Travel guide.md": {"guide", 0}, importBase + "Materials/Version.md": {"adaptation", 0}, importBase + "Materials/Letter.png": {"handout", 0}, importBase + "Session Notes.md": {"history", 0}, importBase + "Session Notes/0000 - Beginning.md": {"history", 0}, importBase + "Session Notes/0004 - Arrival.md": {"history", 4}, importBase + "Transcripts/0004 - Arrival.notes-transcript.md": {"transcript", 4}, importBase + "0004 - Root teaser.md": {"planning", 0},
	}
	for _, item := range items {
		w, ok := want[item.Path]
		if !ok || item.Role != w.role || item.Number != w.number || item.Name != filepath.Base(item.Path) {
			t.Fatalf("unexpected source: %+v", item)
		}
		delete(want, item.Path)
		if item.Role == "adventure" && item.Description != "original adventure" {
			t.Fatalf("description: %q", item.Description)
		}
		// Reconstructed metadata is usable without any hidden selection state.
		reconstructed := SourceImport{item.Name, item.Path, item.Description, item.Role, item.Number}
		if b, err := loadSourceImport(vault, reconstructed); err != nil || string(b) != "[[Unlinked]]" {
			t.Fatalf("load %s: %q %v", item.Name, b, err)
		}
	}
	if len(want) > 0 {
		t.Fatal("missing sources", want)
	}
}

func TestGatherSourcesNumberedTitleBoundaries(t *testing.T) {
	vault := t.TempDir()
	const transcript = "Transcripts/0062 - A Secret Between Friends.notes-transcript.md"
	const recap = "Session Notes/0085 - Private Audience.md"
	const planned = "Session Notes/0093 - Clocktower.md"
	const hidden = "Session Notes/0094 - Observatory.md"
	const ordinary = "Materials/The Secret Garden.md"
	const backup = "Backups/Journal.md"
	sourceFixture(t, vault, importBase+"Sources.md", "- [["+ordinary+"]]\n- [["+backup+"]]\n## History\n- [["+planned+"]] role: planning\n- [["+recap+"]]\n## Private\n- [["+hidden+"]]\n")
	for _, name := range []string{transcript, recap, planned, hidden, ordinary, backup,
		"Transcripts/0062 - Private Notes.notes-transcript.md", "Session Notes/0085 - Planning.md",
		"Session Notes/0085 - Passage - private.md", "Session Notes/0085 - Passage copy.md",
		"Private/0085 - Passage.md"} {
		sourceFixture(t, vault, importBase+name, "Not material for discovery.")
	}
	got, err := gatherSources(vault, "Synthetic")
	if err != nil || len(got) != 3 || got[0].Path != importBase+ordinary || got[0].Role != "reference" ||
		got[1].Path != importBase+recap || got[1].Role != "history" ||
		got[2].Path != importBase+transcript || got[2].Role != "transcript" {
		t.Fatalf("wrong discovery: %v (%v)", got, err)
	}
}

func TestGatherSourcesDeclaredRolesAndCollisions(t *testing.T) {
	vault := t.TempDir()
	sourceFixture(t, vault, importBase+"Sources.md", `# Index
- [[Material/Errata.md|Corrections]]
- [Entry](Material/Treaty.md) — role: ruling
- [[Material/Plan.md]] — proposed rulings

## Corrections
- [[Material/Ledger.md]]
### Unclassified shelf
- [[Material/Index.md]]
- [[Material/Blank.md]] — role: unknown

Private
-------
- [[Material/Unlinked.md]]

## History
- [[Session Notes/0071 - Assembly.md]]
`)
	want := map[string]string{
		"Material/Errata.md": "reference", "Material/Treaty.md": "ruling", "Material/Plan.md": "reference",
		"Material/Ledger.md": "correction", "Material/Index.md": "reference", "Material/Blank.md": "reference",
		"Session Notes/0072 - Draft at Noon.md": "history",
	}
	for path := range want {
		sourceFixture(t, vault, importBase+path, "Synthetic.")
	}
	for _, path := range []string{"Material/Unlinked.md", "Session Notes/0071 - Assembly.md", "Session Notes/0071 - Remarks.md"} {
		sourceFixture(t, vault, importBase+path, "Unclassified.")
	}
	got, err := gatherSources(vault, "Synthetic")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range got {
		path := strings.TrimPrefix(item.Path, importBase)
		if want[path] != item.Role {
			t.Fatalf("unexpected classification: %+v", item)
		}
		delete(want, path)
	}
	if len(want) != 0 {
		t.Fatal("missing sources", want)
	}
}

func TestGatherSourcesAmbiguityAndSymlinks(t *testing.T) {
	vault := t.TempDir()
	index := importBase + "Sources.md"
	sourceFixture(t, vault, index, "[[Shared]]")
	for _, name := range []string{"One/Shared.md", "Two/Shared.md"} {
		sourceFixture(t, vault, importBase+name, "synthetic")
	}
	if _, err := gatherSources(vault, "Synthetic"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguity, got %v", err)
	}
	sourceFixture(t, vault, index, "[[One/Shared]]")
	items, err := gatherSources(vault, "Synthetic")
	if err != nil || len(items) != 1 {
		t.Fatalf("gather: %v %v", items, err)
	}
	item := items[0]
	for _, path := range []string{"Personal/Shared.md", "RPG/Private/Shared.md", "RPG/Campaigns/Synthetic/../Synthetic/One/Shared.md"} {
		if filepath.Clean(path) == path {
			sourceFixture(t, vault, path, "private")
		}
		invalid := item
		invalid.Path = path
		if _, err := loadSourceImport(vault, invalid); err == nil {
			t.Fatalf("unsafe path opened: %s", path)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(vault, item.Path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSourceImport(vault, item); err == nil {
		t.Fatal("symlinked file opened")
	}
	if _, err := gatherSources(vault, "Synthetic"); err == nil {
		t.Fatal("symlinked file selected")
	}
	if err := os.RemoveAll(filepath.Join(vault, importBase, "One")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(vault, importBase, "One")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSourceImport(vault, item); err == nil {
		t.Fatal("symlinked directory opened")
	}
	if _, err := gatherSources(vault, "Synthetic"); err == nil {
		t.Fatal("symlinked directory selected")
	}
}

func TestGatherSourcesBoundedLocalLookup(t *testing.T) {
	vault := t.TempDir()
	index := importBase + "Sources.md"
	sourceFixture(t, vault, importBase+"Book.md", "local")
	sourceFixture(t, vault, importBase+strings.Repeat("nested/", maxSourceDepth+1)+"Other.md", "deep")
	sourceFixture(t, vault, "RPG/Library/Shared.pdf", "shared")
	sourceFixture(t, vault, index, "[Book](./Book.md)\n[Shared](../../Library/Shared.pdf)")
	if items, err := gatherSources(vault, "Synthetic"); err != nil || len(items) != 2 {
		t.Fatalf("explicit paths should not crawl: %v %v", items, err)
	}
	sourceFixture(t, vault, index, "[[Book]]")
	if _, err := gatherSources(vault, "Synthetic"); err == nil || !strings.Contains(err.Error(), "depth limit") {
		t.Fatalf("expected bounded walk, got %v", err)
	}
	root, err := sourceImportRoot(vault)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	parent, _, err := releaseParent(root, index, false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if _, err := sourceDirEntries(parent, 1); err == nil {
		t.Fatal("directory budget exceeded undetected")
	}
}

func TestGatherSourcesSharedBooksAndRoles(t *testing.T) {
	vault := t.TempDir()
	const books = "RPG/RPG Books/System/Adventures/"
	sourceFixture(t, vault, importBase+"Sources.md", `# Sources
- [[Voyage.pdf#page=12|Campaign Book]] — original adventure
- [[Campaign Summary.md|Campaign Book]]
- [[Adventure Notes#Chapter One|Reference]]
- [Another section](Adventure%20Notes.md#Chapter%20Two)
- [[Correction discussion.md|Reference for possible corrections]]
- [[Book Errata Notes.md]]
- [[Campaign Recap.md]]
## Mandatory corrections
- [[Materials/Confirmed.md]]
`)
	for _, name := range []string{
		books + "Voyage.pdf", books + "Campaign Summary.md", books + "Adventure Notes.md", "RPG/RPG Books/System/Reference/Book Errata Notes.md",
		importBase + "Correction discussion.md", importBase + "Campaign Recap.md", importBase + "Materials/Confirmed.md",
		importBase + "Transcripts/0042 - The Old Plan.notes-transcript.md",
		importBase + "Transcripts/0042 - The Old Plan backup.notes-transcript.md",
		importBase + "Transcripts/0042 - The Old Plan (Variant).notes-transcript.md",
		importBase + "Transcripts/0042 - The Old Plan (Old).notes-transcript.md",
		importBase + "Transcripts/0042 - Private Notes.notes-transcript.md",
		"RPG/Campaigns/Other/Voyage.pdf", "RPG/Campaigns/Other/Adventure Notes.md",
		"RPG/Library/Voyage.pdf", books + "Unlinked.md",
	} {
		sourceFixture(t, vault, name, "synthetic")
	}
	items, err := gatherSources(vault, "Synthetic")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		books + "Voyage.pdf": "reference", books + "Campaign Summary.md": "reference",
		books + "Adventure Notes.md": "reference", "RPG/RPG Books/System/Reference/Book Errata Notes.md": "reference", importBase + "Correction discussion.md": "reference",
		importBase + "Campaign Recap.md": "reference", importBase + "Materials/Confirmed.md": "correction",
		importBase + "Transcripts/0042 - The Old Plan.notes-transcript.md": "transcript",
	}
	for _, item := range items {
		if want[item.Path] != item.Role {
			t.Fatalf("unexpected source: %+v", item)
		}
		delete(want, item.Path)
		if item.Role == "transcript" && item.Number != 42 {
			t.Fatalf("transcript number: %+v", item)
		}
		if item.Name == "Voyage.pdf" && !strings.Contains(item.Description, "#page=12") {
			t.Fatalf("PDF fragment lost: %+v", item)
		}
		if item.Name == "Adventure Notes.md" && (!strings.Contains(item.Description, "#Chapter One") || !strings.Contains(item.Description, "#Chapter%20Two")) {
			t.Fatalf("note fragments lost: %+v", item)
		}
		if b, err := loadSourceImport(vault, item); err != nil || string(b) != "synthetic" {
			t.Fatalf("load %s: %q %v", item.Name, b, err)
		}
	}
	if len(want) != 0 {
		t.Fatal("missing sources", want)
	}
	// A local match must not silently take precedence over the shared book.
	sourceFixture(t, vault, importBase+"Nested/VOYAGE.PDF", "duplicate")
	if _, err := gatherSources(vault, "Synthetic"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected cross-root ambiguity, got %v", err)
	}
}

func TestGatherSourcesSharedBooksSymlinksAndBounds(t *testing.T) {
	vault := t.TempDir()
	index := importBase + "Sources.md"
	const books = "RPG/RPG Books/"
	sourceFixture(t, vault, index, "[[Linked.pdf]]")
	sourceFixture(t, vault, books+"Real/Book.pdf", "synthetic")
	if err := os.Symlink("Real/Book.pdf", filepath.Join(vault, books, "Linked.pdf")); err != nil {
		t.Fatal(err)
	}
	if _, err := gatherSources(vault, "Synthetic"); err == nil {
		t.Fatal("shared symlinked file selected")
	}
	if err := os.Symlink("Real", filepath.Join(vault, books, "Linked")); err != nil {
		t.Fatal(err)
	}
	sourceFixture(t, vault, index, "[[Book.pdf]]")
	if items, err := gatherSources(vault, "Synthetic"); err != nil || len(items) != 1 || items[0].Path != books+"Real/Book.pdf" {
		t.Fatalf("shared symlinked directory traversed: %v %v", items, err)
	}
	sourceFixture(t, vault, books+strings.Repeat("nested/", maxSourceDepth+1)+"Deep.md", "synthetic")
	if _, err := gatherSources(vault, "Synthetic"); err == nil || !strings.Contains(err.Error(), "depth limit") {
		t.Fatalf("expected bounded shared walk, got %v", err)
	}
}

func TestSourcePDFByteLimit(t *testing.T) {
	vault := t.TempDir()
	name := "RPG/RPG Books/Large.PDF"
	sourceFixture(t, vault, name, "%PDF-")
	item := newSourceImport(name, "adventure", "")
	if materialByteLimit(item.Name) != 512<<20 || materialByteLimit("note.md") != 64<<20 {
		t.Fatal("incorrect source byte limits")
	}
	// Metadata exercises both limits without allocating giant files.
	for _, name := range []string{"large.pdf", "large.PDF", "note.md", "image.png"} {
		limit := materialByteLimit(name)
		if err := checkMaterialSize(name, limit); err != nil {
			t.Fatal(name, err)
		}
		if err := checkMaterialSize(name, limit+1); err == nil {
			t.Fatal("accepted oversized", name)
		}
	}
	if raw, err := loadSourceImport(vault, item); err != nil || string(raw) != "%PDF-" {
		t.Fatalf("small PDF: %d bytes, %v", len(raw), err)
	}
	if err := os.Truncate(filepath.Join(vault, name), maxPDFBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSourceImport(vault, item); err == nil {
		t.Fatal("oversized PDF loaded")
	}
}

func TestGatherSourcesMissingIndexAndLimit(t *testing.T) {
	vault := t.TempDir()
	name := importBase + "Session Notes/0001 - Beginning.md"
	sourceFixture(t, vault, name, "synthetic")
	if err := os.Truncate(filepath.Join(vault, name), maxMaterialBytes+1); err != nil {
		t.Fatal(err)
	}
	items, err := gatherSources(vault, "Synthetic")
	if err != nil || len(items) != 1 || items[0].Number != 1 {
		t.Fatalf("gather metadata: %v %v", items, err)
	}
	if _, err := loadSourceImport(vault, items[0]); err == nil {
		t.Fatal("oversized file loaded")
	}
	if _, err := gatherSources(vault, "../Other"); err == nil {
		t.Fatal("unsafe folder accepted")
	}
	prep := importBase + "Session Notes/0002 - Recap (draft).md"
	sourceFixture(t, vault, prep, "future")
	if _, err := loadSourceImport(vault, SourceImport{filepath.Base(prep), prep, "", "history", 2}); err == nil {
		t.Fatal("history variant loaded")
	}
	if _, err := loadSourceImport(vault, SourceImport{Name: "wrong.md", Path: name}); err == nil {
		t.Fatal("mismatched filename loaded")
	}
	for _, bad := range []string{"\xff", strings.Repeat("[outside](https://example.invalid/)\n", 2001), strings.Repeat("x", MaxContextBytes+1)} {
		sourceFixture(t, vault, importBase+"Sources.md", bad)
		if _, err := gatherSources(vault, "Synthetic"); err == nil {
			t.Fatal("invalid or oversized source index accepted")
		}
	}
}
