// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func libraryTestCampaign(t *testing.T, a *App, name string) Campaign {
	t.Helper()
	c := Campaign{ID: "local-" + randomID(), Name: name, ObsidianFolder: name, Roster: "Synthetic GM"}
	b, _ := json.Marshal(c)
	if _, e := a.db.Exec(`INSERT INTO local_campaigns VALUES(?,?,?,?)`, c.ID, c.Name, c.ObsidianFolder, b); e != nil {
		t.Fatal(e)
	}
	return c
}

func libraryTestSource(t *testing.T, a *App, campaign, role, scope string, number int, restricted string, parts ...SourcePart) libraryEntry {
	t.Helper()
	s := librarySource{Name: randomID() + ".md", Role: role, Scope: scope, Number: number, Restricted: restricted}
	raw, _ := json.Marshal(parts)
	tx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if e = libraryStore(tx, campaign, s, raw, map[int][]SourcePart{number: parts}, false, false); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	entries, e := libraryEntries(a.db, campaign)
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		if entry.Name == s.Name {
			return entry
		}
	}
	t.Fatal("Missing assignment")
	return libraryEntry{}
}

func TestLibraryResearchPinAndScope(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic A")
	other := libraryTestCampaign(t, a, "Synthetic B")
	p := func(heading, text string, n int) SourcePart {
		return SourcePart{Locator: heading, Heading: heading, Text: text, Start: n, End: n}
	}
	ref := libraryTestSource(t, a, c.ID, "adventure", "current", 0, "Secret", p("Public", "Lantern public", 1), p("Secret > Child", "Lantern restricted", 2), p("Public", "Neighbor after restriction", 3))
	libraryTestSource(t, a, c.ID, "history", "previous", 1, "", p("Played", "Lantern earlier", 1))
	libraryTestSource(t, a, c.ID, "history", "previous", 2, "", p("Played", "Lantern same session", 1))
	libraryTestSource(t, a, c.ID, "adventure", "future", 0, "", p("Unplayed", "Lantern future", 1))
	libraryTestSource(t, a, c.ID, "adventure", "disabled", 0, "", p("Disabled", "Lantern disabled", 1))
	libraryTestSource(t, a, c.ID, "character", "reference", 0, "", p("Private", "Lantern secret character", 1))
	libraryTestSource(t, a, other.ID, "reference", "current", 0, "", p("Other", "Lantern other campaign", 1))
	libraryTestSource(t, a, c.ID, "correction", "current", 0, "", p("Correction", "GM boundary", 1))
	mod := libraryTestSource(t, a, c.ID, "adaptation", "current", 0, "", p("Modification", "Use bronze keys", 1))
	mod.Relation = "modifies"
	mod.Target = ref.ID
	mod.Revision++
	mtx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	if e = libraryInsert(mtx, c.ID, mod); e != nil {
		mtx.Rollback()
		t.Fatal(e)
	}
	if e = mtx.Commit(); e != nil {
		t.Fatal(e)
	}
	r := Run{ID: randomID(), CampaignID: "test-" + c.ID, Standalone: true, Private: true, Number: 2}
	d := RunData{Settings: c.settings()}
	if e := a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	old := bytes.Clone(d.Research)
	// New revisions must not change an existing pin. An unpinned new run must see the change.
	tx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	ref.Scope = "disabled"
	ref.Revision++
	if e = libraryInsert(tx, c.ID, ref); e != nil {
		tx.Rollback()
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	if e = a.freezeResearch(r, &d); e != nil || !bytes.Equal(old, d.Research) {
		t.Fatal("Research pin changed", e)
	}
	notes, e := a.researchNotes(r, d, []string{`Lantern" OR *`})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(notes)
	text := string(b)
	for _, want := range []string{"Lantern public", "Lantern earlier", "revision 1", "Use bronze keys", "modifies"} {
		if !strings.Contains(text, want) {
			t.Fatalf("Missing %q: %s", want, text)
		}
	}
	for _, bad := range []string{"restricted", "same session", "future", "disabled", "secret character", "other campaign", "Neighbor after restriction"} {
		if strings.Contains(text, bad) {
			t.Fatalf("Leaked %q: %s", bad, text)
		}
	}
	notes, e = a.researchNotes(r, d, nil)
	if e != nil {
		t.Fatal(e)
	}
	b, _ = json.Marshal(notes)
	if !strings.Contains(string(b), "GM boundary") || !strings.Contains(string(b), "Lantern earlier") || strings.Contains(string(b), "Lantern public") {
		t.Fatal(string(b))
	}
	newer := RunData{Settings: c.settings()}
	if e = a.freezeResearch(r, &newer); e != nil {
		t.Fatal(e)
	}
	notes, e = a.researchNotes(r, newer, []string{"Lantern"})
	if e != nil {
		t.Fatal(e)
	}
	b, _ = json.Marshal(notes)
	if strings.Contains(string(b), "Lantern public") {
		t.Fatal("Disabled source offered to new run")
	}
	r.CampaignID = "test-" + other.ID
	if _, e = a.researchNotes(r, d, []string{"Lantern"}); e == nil {
		t.Fatal("Cross campaign pin accepted")
	}
}

func TestLibraryUploadDeclaredSize(t *testing.T) {
	a := privateTestApp(t)
	for _, tc := range []struct {
		name    string
		limit   int64
		message error
	}{
		{"large.PDF", 512 << 20, errPDFSize},
		{"large.md", 64 << 20, errMaterialSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			m := multipart.NewWriter(&body)
			h := textproto.MIMEHeader{
				"Content-Disposition": {fmt.Sprintf(`form-data; name="file"; filename="%s"`, tc.name)},
				"Content-Length":      {fmt.Sprint(tc.limit + 1)},
			}
			if _, e := m.CreatePart(h); e != nil {
				t.Fatal(e)
			}
			if e := m.Close(); e != nil {
				t.Fatal(e)
			}
			w := localRequest(a, "POST", "/api/library", &body, m.FormDataContentType(), a.csrf)
			if w.Code != 400 || !strings.Contains(w.Body.String(), tc.message.Error()) {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	req := httptest.NewRequest("POST", "/api/library", strings.NewReader("synthetic"))
	req.SetBasicAuth(a.cfg.Operator, a.password)
	req.Header.Set("X-CSRF-Token", a.csrf)
	req.ContentLength = maxPDFBytes + (128 << 10) + 1
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "512 MiB") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestLibrarySixPDFSelection(t *testing.T) {
	for _, command := range []string{"pdfinfo", "pdftotext"} {
		if _, e := exec.LookPath(command); e != nil {
			t.Skip("Poppler not installed")
		}
	}
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	base := "RPG/Campaigns/" + c.ObsidianFolder + "/"
	var paths []string
	var index strings.Builder
	index.WriteString("## Adventures\n")
	pdf := string(syntheticSourcePDF(t, false, 0))
	for n := range 6 {
		name := fmt.Sprintf("Volume-%d.PDF", n+1)
		path := base + name
		paths = append(paths, path)
		fmt.Fprintf(&index, "- [[%s]]\n", name)
		sourceFixture(t, a.cfg.Vault, path, pdf+fmt.Sprintf("\n%% Synthetic volume %d\n", n))
	}
	sourceFixture(t, a.cfg.Vault, base+"Sources.md", index.String())
	request := map[string]any{"campaign": c.ID, "paths": paths}
	if w := localJSON(a, "/api/library/import", request); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	entries, e := libraryEntries(a.db, c.ID)
	if e != nil || len(entries) != 6 {
		t.Fatal(entries, e)
	}
	for _, s := range entries {
		if s.Scope != "disabled" || s.Parts != 3 {
			t.Fatal(s)
		}
	}
	// A sparse oversized last volume must fail before reading and roll back earlier refreshes.
	sourceFixture(t, a.cfg.Vault, paths[0], pdf+"\n% Changed synthetic volume\n")
	if e := os.Truncate(filepath.Join(a.cfg.Vault, paths[5]), maxPDFBytes+1); e != nil {
		t.Fatal(e)
	}
	if w := localJSON(a, "/api/library/import", request); w.Code != 400 || !strings.Contains(w.Body.String(), errPDFSize.Error()) {
		t.Fatal(w.Code, w.Body.String())
	}
	after, e := libraryEntries(a.db, c.ID)
	if e != nil || !slices.Equal(entries, after) {
		t.Fatal(after, e)
	}
}

func TestLibraryHTTPRevisionAndTrace(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic A")
	other := libraryTestCampaign(t, a, "Synthetic B")
	upload := func(fields map[string]string, csrf string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		for k, v := range fields {
			if e := m.WriteField(k, v); e != nil {
				t.Fatal(e)
			}
		}
		if e := m.Close(); e != nil {
			t.Fatal(e)
		}
		return localRequest(a, "POST", "/api/library", &body, m.FormDataContentType(), csrf)
	}
	fields := map[string]string{"campaign": c.ID, "role": "correction", "scope": "current", "text": "# Boundary\n\nSynthetic directive."}
	if w := upload(fields, ""); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := upload(fields, a.csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	entries, e := libraryEntries(a.db, c.ID)
	if e != nil || len(entries) != 1 {
		t.Fatal(entries, e)
	}
	s := entries[0]
	if w := upload(fields, a.csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	entries, e = libraryEntries(a.db, c.ID)
	if e != nil || len(entries) != 1 || entries[0] != s {
		t.Fatal("Duplicate upload changed assignment", entries, e)
	}
	fields["id"] = s.ID
	fields["revision"] = "1"
	fields["text"] = "# Boundary\n\nReplacement directive."
	if w := upload(fields, a.csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := upload(fields, a.csrf); w.Code != 409 {
		t.Fatal("Stale revision", w.Code)
	}
	delete(fields, "id")
	delete(fields, "revision")
	fields["text"] = "# Boundary\n\nSynthetic directive."
	if w := upload(fields, a.csrf); w.Code != 200 {
		t.Fatal("Historical duplicate upload", w.Code)
	}
	entries, e = libraryEntries(a.db, c.ID)
	if e != nil || len(entries) != 1 || entries[0].Revision != 2 {
		t.Fatal("Historical duplicate created another assignment", entries, e)
	}
	path := "/api/library/file?campaign=" + c.ID + "&id=" + s.ID + "&revision=1"
	w := localRequest(a, "GET", path, nil, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Synthetic directive") || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = localRequest(a, "GET", strings.Replace(path, c.ID, other.ID, 1), nil, "", ""); w.Code != 404 {
		t.Fatal("Cross campaign file", w.Code)
	}
	for _, tt := range []struct {
		path string
		code int
	}{
		{path + "&page=1", 400},
		{strings.Replace(path, "revision=1", "revision=999", 1), 404},
		{strings.Replace(path, "revision=1", "revision=0", 1), 400},
	} {
		if w := localRequest(a, "GET", tt.path, nil, "", ""); w.Code != tt.code {
			t.Fatal("Invalid file request", tt.path, w.Code)
		}
	}
	if w = localJSON(a, "/api/library/share", map[string]any{"campaign": c.ID, "destination": other.ID, "id": s.ID, "revision": 2}); w.Code == 200 {
		t.Fatal("Private correction shared")
	}
	book := libraryTestSource(t, a, c.ID, "guide", "reference", 0, "", SourcePart{Heading: "Guide", Locator: "line 1", Text: "Synthetic book", Start: 1, End: 1})
	for range 2 {
		if w = localJSON(a, "/api/library/share", map[string]any{"campaign": c.ID, "destination": other.ID, "id": book.ID, "revision": 1}); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	shared, e := libraryEntries(a.db, other.ID)
	if e != nil || len(shared) != 1 || shared[0].Digest != book.Digest || shared[0].Material != book.Material || shared[0].ID == book.ID {
		t.Fatal(shared, e)
	}
	if w = localRequest(a, "GET", "/api/library?campaign="+other.ID+"&q=Synthetic", nil, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Synthetic book") || strings.Contains(w.Body.String(), "directive") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = localJSON(a, "/api/library/import", map[string]any{"campaign": c.ID, "paths": []string{"../other.md"}}); w.Code == 200 {
		t.Fatal("Traversal imported")
	}
	r := Run{ID: randomID(), CampaignID: "test-" + c.ID, Slot: "synthetic", Private: true, Standalone: true, Number: 2}
	data := RunData{Consulted: []ContextNote{{Path: "actual revision 1, locator A", Text: "Actually consulted"}}, Memory: json.RawMessage(`[{"kind":"thread","text":"Provisional only","cues":[1]}]`)}
	setData(&r, data)
	if e = a.save(&r, "test", "Synthetic"); e != nil {
		t.Fatal(e)
	}
	path = "/api/runs/" + r.ID + "/research"
	if w = localRequest(a, "GET", path, nil, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Actually consulted") || !strings.Contains(w.Body.String(), "memory incomplete") || strings.Contains(w.Body.String(), "Provisional only") || strings.Contains(w.Body.String(), "Replacement directive") {
		t.Fatal(w.Code, w.Body.String())
	}
	unauth := httptest.NewRecorder()
	a.routes().ServeHTTP(unauth, httptest.NewRequest("GET", path, nil))
	if unauth.Code != 401 {
		t.Fatal(unauth.Code)
	}
	if a.publicRun(r).Internal != nil {
		t.Fatal("Private research retained in public run")
	}
}

func TestLibraryImmutableRecording(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	raw := []byte("[1 00:00] Speaker: Actual cue")
	digest := hash(raw)
	s := libraryEntry{librarySource: librarySource{ID: randomID(), Name: "Verified recording.txt", Role: "transcript", Scope: "previous", Revision: 1, Number: 1, Parts: 1, Description: "Original frozen transcript excerpts from run fixture"}, Digest: digest, Material: digest + ":cues"}
	tx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if e = libraryIndex(tx, digest, s.Material, raw, []SourcePart{{Locator: "cue 1", Text: string(raw)}}); e != nil {
		t.Fatal(e)
	}
	if e = libraryInsert(tx, c.ID, s); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for k, v := range map[string]string{"campaign": c.ID, "role": s.Role, "scope": s.Scope, "id": s.ID, "number": "1", "revision": "1"} {
		if e = m.WriteField(k, v); e != nil {
			t.Fatal(e)
		}
	}
	f, e := m.CreateFormFile("file", s.Name)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Write([]byte("Rewritten cue")); e != nil {
		t.Fatal(e)
	}
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
	if w := localRequest(a, "POST", "/api/library", &body, m.FormDataContentType(), a.csrf); w.Code == 200 {
		t.Fatal("Verified transcript replaced")
	}
	s.Scope, s.Description = "disabled", "Altered provenance"
	b, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": s.librarySource})
	if w := localRequest(a, "PUT", "/api/library", bytes.NewBuffer(b), "application/json", a.csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	current, e := libraryRevision(a.db, c.ID, s.ID, 0)
	if e != nil || current.Digest != digest || current.Scope != "disabled" || current.Description == s.Description {
		t.Fatal(current, e)
	}
}

func TestLibraryCatalogControl(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic A")
	other := libraryTestCampaign(t, a, "Synthetic B")
	part := func(text string) SourcePart { return SourcePart{Locator: "line 1", Text: text} }
	book := libraryTestSource(t, a, c.ID, "guide", "reference", 0, "", part("Lantern book"))
	newer := libraryTestSource(t, a, c.ID, "guide", "current", 0, "", part("Lantern replacement"))
	foreign := libraryTestSource(t, a, other.ID, "guide", "reference", 0, "", part("Foreign book"))
	update := func(s librarySource) int {
		b, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": s})
		return localRequest(a, "PUT", "/api/library", bytes.NewBuffer(b), "application/json", a.csrf).Code
	}
	newer.Relation, newer.Target = "supersedes", foreign.ID
	if code := update(newer.librarySource); code == 200 {
		t.Fatal("Cross-campaign relation accepted")
	}
	newer.Target = book.ID
	if code := update(newer.librarySource); code != 200 {
		t.Fatal("Valid supersession rejected", code)
	}
	w := localRequest(a, "GET", "/api/library?campaign="+c.ID+"&q=Lantern", nil, "", "")
	var catalog struct {
		Sources []libraryCatalogSource
		Hits    []libraryHit
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &catalog) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, s := range catalog.Sources {
		if (s.ID == book.ID) != s.Superseded || s.Shareable {
			t.Fatal("Misclassified share eligibility", s)
		}
	}
	for _, hit := range catalog.Hits {
		if hit.ID == book.ID {
			t.Fatal("Superseded book searched")
		}
	}
	if w = localJSON(a, "/api/library/share", map[string]any{"campaign": c.ID, "destination": other.ID, "id": book.ID, "revision": book.Revision}); w.Code == 200 {
		t.Fatal("Superseded book shared")
	}
	if w = localJSON(a, "/api/library/share", map[string]any{"campaign": c.ID, "destination": other.ID, "id": foreign.ID, "revision": foreign.Revision}); w.Code != 404 {
		t.Fatal("Foreign assignment shared", w.Code)
	}
}

func TestLibraryUnchangedRefreshSkipsParser(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	s := librarySource{Name: "Book.pdf", Role: "guide", Scope: "disabled", Path: "RPG/Campaigns/Synthetic/Book.pdf"}
	// Seed an already indexed original that would fail extraction if retried.
	raw := []byte("not a PDF")
	tx, e := a.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	if e = libraryStore(tx, c.ID, s, raw, map[int][]SourcePart{0: {{Locator: "page 1", Text: "Cached excerpt"}}}, false, false); e != nil {
		t.Fatal(e)
	}
	if e = libraryRefresh(tx, c.ID, s, raw, nil); e != nil {
		t.Fatal("Unchanged original parsed again", e)
	}
	entries, e := libraryEntries(tx, c.ID)
	if e != nil || len(entries) != 1 || entries[0].Revision != 1 {
		t.Fatal(entries, e)
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for k, v := range map[string]string{"campaign": c.ID, "role": "guide", "scope": "reference"} {
		if e = m.WriteField(k, v); e != nil {
			t.Fatal(e)
		}
	}
	f, e := m.CreateFormFile("file", s.Name)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.Write(raw); e != nil {
		t.Fatal(e)
	}
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
	if w := localRequest(a, "POST", "/api/library", &body, m.FormDataContentType(), a.csrf); w.Code != 200 {
		t.Fatal("Unchanged upload parsed again", w.Code, w.Body.String())
	}
	after, e := libraryEntries(a.db, c.ID)
	if e != nil || len(after) != 1 || after[0] != entries[0] {
		t.Fatal("Duplicate upload changed policy", after, e)
	}
}

func TestLibraryRediscoveryPolicy(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	other := libraryTestCampaign(t, a, "Other")
	base := "RPG/Campaigns/" + c.ObsidianFolder + "/"
	bookPath := base + "Volume.md"
	aggregate := base + "Session Notes.md"
	transcript := base + "Transcripts/0001 - Lantern.notes-transcript.md"
	summary := base + "Session Notes/0001 - Lantern.md"
	sourceFixture(t, a.cfg.Vault, base+"Sources.md", "## Guides\n- [[Volume]]\n")
	sourceFixture(t, a.cfg.Vault, bookPath, "# Public\nLantern book.\n# Secret\nLantern secret book.")
	sourceFixture(t, a.cfg.Vault, aggregate, "# 1: Played\nLantern history.\n# 3: Not yet in cutoff\nLantern later history.")
	sourceFixture(t, a.cfg.Vault, transcript, "# Transcript\nLantern recording.")
	sourceFixture(t, a.cfg.Vault, summary, "# 1: Played\nLantern summary.")
	refresh := func(paths ...string) {
		t.Helper()
		w := localJSON(a, "/api/library/import", map[string]any{"campaign": c.ID, "paths": paths})
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	read := func() []libraryEntry {
		t.Helper()
		entries, e := libraryEntries(a.db, c.ID)
		if e != nil {
			t.Fatal(e)
		}
		return entries
	}
	refresh(bookPath, aggregate, transcript, summary)
	var book libraryEntry
	for _, s := range read() {
		if s.Path == bookPath {
			book = s
		}
	}
	if book.ID == "" || book.Scope != "disabled" {
		t.Fatal("Unclassified vault reference enabled", book)
	}
	if w := localJSON(a, "/api/library/share", map[string]any{"campaign": c.ID, "destination": other.ID, "id": book.ID, "revision": book.Revision}); w.Code == 200 {
		t.Fatal("Disabled reference shared")
	}
	if _, _, duplicates := libraryDiagnostics(read()); duplicates != 1 {
		t.Fatal("Missing duplicate session diagnostic", duplicates)
	}
	refresh(bookPath, aggregate, transcript, summary)
	if entries := read(); len(entries) != 5 {
		t.Fatal("Duplicate assignments", entries)
	} else {
		for _, s := range entries {
			if s.Revision != 1 {
				t.Fatal("Unchanged import revised source", s)
			}
		}
	}
	book.Role, book.Scope, book.Restricted = "adaptation", "current", "Secret"
	b, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": book.librarySource})
	if w := localRequest(a, "PUT", "/api/library", bytes.NewBuffer(b), "application/json", a.csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	sourceFixture(t, a.cfg.Vault, base+"Sources.md", "## Rulings\n- [[Volume]]\n## Guides\n- [[Later Volume]]\n")
	sourceFixture(t, a.cfg.Vault, base+"Later Volume.md", "# Future\nUnassigned Lantern volume.")
	sourceFixture(t, a.cfg.Vault, bookPath, "# Public\nLantern refreshed book.\n# Secret\nLantern refreshed secret.")
	refresh(bookPath)
	entries := read()
	if len(entries) != 5 {
		t.Fatal("Reclassification duplicated source", entries)
	}
	for _, s := range entries {
		if s.Path == bookPath && (s.ID != book.ID || s.Revision != 3 || s.Role != book.Role || s.Scope != book.Scope || s.Restricted != book.Restricted) {
			t.Fatal("Lost manual classification", s)
		}
	}
	hits, e := a.librarySearch(entries, 2, []string{"Lantern"})
	if e != nil {
		t.Fatal(e)
	}
	b, _ = json.Marshal(hits)
	if text := string(b); !strings.Contains(text, "refreshed book") || !strings.Contains(text, "recording") || strings.Contains(text, "refreshed secret") || strings.Contains(text, "later history") {
		t.Fatal(text)
	}
	r := Run{CampaignID: c.ID, Standalone: true, Number: 2}
	d := RunData{Settings: c.settings()}
	if e = a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	notes, e := a.researchNotes(r, d, []string{"Lantern"})
	b, _ = json.Marshal(notes)
	if e != nil || len(read()) != 5 || strings.Contains(string(b), "Unassigned Lantern volume") {
		t.Fatal("Research ingested unassigned volume", string(b), e)
	}
	// Removal retires a historical assignment without changing its policy.
	sourceFixture(t, a.cfg.Vault, aggregate, "# 1: Played\nLantern updated history.")
	refresh(aggregate)
	for _, s := range read() {
		if s.Path != aggregate || s.Number != 3 {
			continue
		}
		if !s.Retired || libraryEligible(s.librarySource, 4) {
			t.Fatal("Removed session still eligible", s)
		}
		s.Scope, s.Retired = "current", false
		b, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": s.librarySource})
		if w := localRequest(a, "PUT", "/api/library", bytes.NewBuffer(b), "application/json", a.csrf); w.Code == 200 {
			t.Fatal("Retired assignment edited")
		}
		path := "/api/library/file?campaign=" + c.ID + "&id=" + s.ID + "&revision=1"
		if w := localRequest(a, "GET", path, nil, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Lantern later history") {
			t.Fatal("Historical original lost", w.Code)
		}
	}
	sourceFixture(t, a.cfg.Vault, aggregate, "# 1: Played\nLantern history.\n# 3: Not yet in cutoff\nLantern later history.")
	refresh(aggregate)
	for _, s := range read() {
		if s.Path == aggregate && s.Number == 3 && (s.Retired || s.Revision != 3 || !libraryEligible(s.librarySource, 4)) {
			t.Fatal("Explicit rediscovery failed to revive retired session", s)
		}
	}
}

func TestLibraryIngestDeclaredHistoryScopes(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	base := "RPG/Campaigns/" + c.ObsidianFolder + "/"
	files := []struct {
		path, text, played string
		number             int
	}{
		{"Session Notes.md", "# 8: Draft at Sunrise\nLooseleaf itinerary.\n\n## Summary\nLooseleaf treaty ratified.\n### Sealed envelope <!-- marker -->\nLooseleaf hidden annex.", "Looseleaf treaty ratified.", 8},
		{"Session Notes/0021 - Finale.md", "Finale\n======\nWarehouse inventory\n-------------------\nLooseleaf crate tally.\n\nSummary\n-------\nLooseleaf vault opened.", "Looseleaf vault opened.", 21},
		{"Transcripts/0034 - Orchard.notes-transcript.md", "# Transcript\nLooseleaf orchard replanted.\n## Follow-up call\nLooseleaf private call.", "Looseleaf orchard replanted.", 34},
	}
	var paths []string
	for _, f := range files {
		sourceFixture(t, a.cfg.Vault, base+f.path, f.text)
		paths = append(paths, base+f.path)
	}
	load := func(paths []string) *httptest.ResponseRecorder {
		return localJSON(a, "/api/library/import", map[string]any{"campaign": c.ID, "paths": paths})
	}
	ambiguous := base + "Session Notes/0055 - Lookout.md"
	sourceFixture(t, a.cfg.Vault, ambiguous, "# Lookout\n## Binder contents\nLooseleaf undisclosed.")
	if w := load(append(slices.Clone(paths), ambiguous)); w.Code != 400 || !strings.Contains(w.Body.String(), "Summary") || strings.Contains(w.Body.String(), "undisclosed") {
		t.Fatal("ambiguous ingest did not fail safely:", w.Code, w.Body.String())
	}
	if got, err := libraryEntries(a.db, c.ID); err != nil || len(got) != 0 {
		t.Fatal("failed ingest was not atomic", got, err)
	}
	// An explicit refresh must reparse even if the original bytes didn't change.
	raw := []byte(files[0].text)
	old := libraryEntry{librarySource: librarySource{ID: randomID(), Path: paths[0], Name: files[0].path, Role: "history", Scope: "previous", Number: files[0].number, Parts: 1, Revision: 1}, Digest: hash(raw)}
	old.Material = old.Digest + ":history:8"
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := libraryIndex(tx, old.Digest, old.Material, raw, []SourcePart{{Locator: "line 2", Text: "Looseleaf hidden annex."}}); err != nil {
		t.Fatal(err)
	}
	if err := libraryInsert(tx, c.ID, old); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if w := load(paths); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if prior, err := libraryRevision(a.db, c.ID, old.ID, 1); err != nil || prior != old {
		t.Fatal("legacy revision changed", prior, err)
	}
	if current, err := libraryRevision(a.db, c.ID, old.ID, 0); err != nil || current.Revision != 2 || current.Material == old.Material {
		t.Fatal("explicit refresh kept stale index", current, err)
	}
	entries, err := libraryEntries(a.db, c.ID)
	if err != nil || len(entries) != 3 {
		t.Fatal(entries, err)
	}
	for i, f := range files {
		if eligible := eligibleLibraryEntries(slices.Clone(entries), f.number); len(eligible) != i {
			t.Fatalf("session %d: cutoff included current/future history or missed prior", f.number)
		}
		for _, entry := range entries {
			if entry.Path != base+f.path {
				continue
			}
			hits, err := a.libraryParts(entry, "Looseleaf", 10)
			if err != nil || entry.Number != f.number || len(hits) != 1 || hits[0].Text != f.played {
				t.Fatalf("session %d: wrong indexed scope: %+v, %v", f.number, hits, err)
			}
		}
	}
}

func TestLibrarySessionZero(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	base := "RPG/Campaigns/" + c.ObsidianFolder + "/"
	aggregate := base + "Session Notes.md"
	const zero = "# #0: Welcome\nLantern setup before summary.\n## Summary\nLantern gate opened.\n### GM Only\nLantern private plan.\n## Character Creation\nLantern setup notes.\n"
	const later = "# #1: Arrival\n## Summary\nLantern current.\n# #2: Departure\nLantern later."
	importPaths := func(paths ...string) *httptest.ResponseRecorder {
		return localJSON(a, "/api/library/import", map[string]any{"campaign": c.ID, "paths": paths})
	}
	refresh := func(path, text string) {
		t.Helper()
		sourceFixture(t, a.cfg.Vault, path, text)
		if w := importPaths(path); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	entries := func() []libraryEntry {
		t.Helper()
		got, err := libraryEntries(a.db, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	row := func(path string) librarySource {
		t.Helper()
		for _, s := range entries() {
			if s.Path == path && s.Number == 0 {
				return s.librarySource
			}
		}
		t.Fatal("missing zero row")
		return librarySource{}
	}
	research := func(number int, want ...string) {
		t.Helper()
		r := Run{CampaignID: c.ID, Standalone: true, Number: number}
		d := RunData{Settings: c.settings()}
		if err := a.freezeResearch(r, &d); err != nil {
			t.Fatal(err)
		}
		notes, err := a.researchNotes(r, d, []string{"Lantern"})
		var texts []string
		for _, n := range notes {
			texts = append(texts, n.Text)
		}
		slices.Sort(texts)
		slices.Sort(want)
		if err != nil || !slices.Equal(texts, want) {
			t.Fatalf("session %d: got %q, want %q (%v)", number, texts, want, err)
		}
	}
	refresh(aggregate, zero+later)
	original := row(aggregate)
	refresh(aggregate, zero+later)
	if original.Role != "history" || original.Scope != "previous" || original.Parts != 1 || row(aggregate) != original || len(entries()) != 3 {
		t.Fatal("session zero missing, misclassified, or duplicated on reimport")
	}
	if w := localRequest(a, "GET", "/api/library?campaign="+c.ID+"&q=Lantern", nil, "", a.csrf); w.Code != 200 || !strings.Contains(w.Body.String(), "Lantern gate opened.") || !strings.Contains(w.Body.String(), "Lantern later.") || strings.Contains(w.Body.String(), "Lantern setup") {
		t.Fatal("wrong catalog search", w.Code, w.Body.String())
	}
	research(0)
	research(1, "Lantern gate opened.")
	research(2, "Lantern gate opened.", "Lantern current.")
	for _, scope := range []string{"disabled", "future"} {
		s := row(aggregate)
		s.Scope = scope
		body, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": s})
		if w := localRequest(a, "PUT", "/api/library", bytes.NewReader(body), "application/json", a.csrf); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		research(1)
	}
	refresh(aggregate, later)
	retired := row(aggregate)
	if retired.ID != original.ID || !retired.Retired || retired.Scope != "future" {
		t.Fatal("zero row was not retired with its policy intact", retired)
	}
	retired.Scope = "previous"
	if libraryEligible(retired, 1) {
		t.Fatal("retired zero is still eligible")
	}
	refresh(aggregate, strings.Replace(zero, "gate opened", "gate shut", 1)+later)
	if s := row(aggregate); s.ID != original.ID || s.Retired || s.Scope != "future" || len(entries()) != 3 {
		t.Fatal("refreshed zero row did not retain its identity and policy", s)
	}
	research(1)

	standalone := base + "Session Notes/0000 - Welcome.md"
	transcript := base + "Transcripts/0000 - Welcome.notes-transcript.md"
	refresh(standalone, "# Welcome\n## Summary\nLantern standalone.\n## Setup\nLantern setup.")
	refresh(transcript, "# Transcript\nLantern recording.\n## GM Notes\nLantern private plan.")
	refresh(transcript, "# Transcript\nLantern recording.\n## GM Notes\nLantern private plan.")
	if row(standalone).Role != "history" || row(transcript).Role != "transcript" || len(entries()) != 5 {
		t.Fatal("wrong standalone assignments")
	}
	research(0)
	research(1, "Lantern recording.", "Lantern standalone.")

	unknown := base + "Unnumbered.md"
	sourceFixture(t, a.cfg.Vault, base+"Sources.md", "## History\n- [[Unnumbered]]\n")
	sourceFixture(t, a.cfg.Vault, unknown, "# Welcome\n## Summary\nLantern unnumbered.")
	if w := importPaths(unknown); w.Code != 400 || !strings.Contains(w.Body.String(), "No played sessions found") || strings.Contains(w.Body.String(), "Unnumbered") {
		t.Fatal("wrong unnumbered diagnostic", w.Code, w.Body.String())
	}
	if err := os.Remove(filepath.Join(a.cfg.Vault, standalone)); err != nil {
		t.Fatal(err)
	}
	wrong := base + "Session Notes/0000 - Mismatch.md"
	sourceFixture(t, a.cfg.Vault, wrong, "# #1: Synthetic name\nLantern mismatch.")
	if w := importPaths(wrong); w.Code != 400 || !strings.Contains(w.Body.String(), "disagrees") || strings.Contains(w.Body.String(), "Synthetic name") || strings.Contains(w.Body.String(), "Mismatch.md") {
		t.Fatal("wrong mismatch diagnostic", w.Code, w.Body.String())
	}
	if len(entries()) != 5 {
		t.Fatal("rejected import stored an assignment")
	}
}

func TestLibraryFreezeOnlyAssignedControls(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	dir := filepath.Join(a.cfg.Vault, "RPG", "Campaigns", c.ObsidianFolder)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "Corrections.md"), []byte("Actual GM correction"), 0600); e != nil {
		t.Fatal(e)
	}
	r := Run{CampaignID: c.ID, Standalone: true, Number: 2}
	d := RunData{Settings: c.settings(), Context: "\n--- Corrections.md ---\nFalse delimiter"}
	if e := a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	notes, e := a.researchNotes(r, d, nil)
	if e != nil || len(notes) != 0 {
		t.Fatal("Unassigned correction consumed", notes, e)
	}
	libraryTestSource(t, a, c.ID, "ruling", "current", 0, "", SourcePart{Locator: "line 1", Heading: "Ruling", Text: "Manually classified GM ruling"})
	d = RunData{Settings: c.settings()}
	if e = a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	notes, e = a.researchNotes(r, d, nil)
	if e != nil || len(notes) != 1 || notes[0].Text != "Manually classified GM ruling" {
		t.Fatal(notes, e)
	}
}

func TestLibraryRememberVerifiedHistory(t *testing.T) {
	a := privateTestApp(t)
	c := libraryTestCampaign(t, a, "Synthetic")
	ruling := libraryTestSource(t, a, c.ID, "ruling", "current", 0, "", SourcePart{Locator: "line 1", Heading: "Ruling", Text: "Original GM ruling", Start: 1, End: 1})
	raw, e := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "source.srt": fixtureSRT}))
	if e != nil {
		t.Fatal(e)
	}
	r := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Slot: "played", Number: 1, Status: "completed", Mapping: map[string]string{"Alice": "333", "Bobby": "444"}}
	d := RunData{Settings: c.settings(), SourceHash: hash(raw), Memory: json.RawMessage(`[{"kind":"thread","text":"Roll!","cues":[2]},{"kind":"state","text":"Unsupported lead","cues":[2]},{"kind":"divergence","text":"Invented outcome","cues":[1]},{"kind":"state","text":"Invalid cue lead","cues":[999]}]`)}
	if e = a.freezeResearch(r, &d); e != nil {
		t.Fatal(e)
	}
	setData(&r, d)
	if e = os.WriteFile(a.archivePath(r), raw, 0600); e != nil {
		t.Fatal(e)
	}
	private := r
	private.Private = true
	if e = a.rememberSession(private, d); e != nil {
		t.Fatal(e)
	}
	entries, e := libraryEntries(a.db, c.ID)
	if e != nil || len(entries) != 1 {
		t.Fatal("Private history stored", entries, e)
	}
	if e = a.rememberSession(r, d); e != nil {
		t.Fatal(e)
	}
	if e = a.rememberSession(r, d); e != nil {
		t.Fatal(e)
	}
	entries, e = libraryEntries(a.db, c.ID)
	if e != nil || len(entries) != 2 {
		t.Fatal("Not idempotent", entries, e)
	}
	next := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Number: 2}
	nd := RunData{Settings: c.settings()}
	if e = a.freezeResearch(next, &nd); e != nil {
		t.Fatal(e)
	}
	notes, e := a.researchNotes(next, nd, nil)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(notes)
	for _, want := range []string{"Provisional lead only", "Roll!", "cues 1–3", "incomplete"} {
		if !strings.Contains(string(b), want) {
			t.Fatal("Missing original/lead", string(b))
		}
	}
	if strings.Contains(string(b), "Invalid cue lead") || strings.Contains(string(b), "Unsupported lead") || strings.Contains(string(b), "Invented outcome") || strings.Count(string(b), "Private lookup hint") != 2 {
		t.Fatal(string(b))
	}
	if e = a.save(&r, "test", "Synthetic"); e != nil {
		t.Fatal(e)
	}
	trace := localRequest(a, "GET", "/api/runs/"+r.ID+"/research", nil, "", "")
	if text := trace.Body.String(); trace.Code != 200 || strings.Count(text, "Private lookup hint") != 2 || !strings.Contains(text, "Hello.") || strings.Contains(text, "Invented outcome") || strings.Contains(text, "Unsupported lead") {
		t.Fatal(trace.Code, text)
	}
	var stored string
	if e = a.db.QueryRow(`SELECT body FROM library_memory WHERE run=?`, r.ID).Scan(&stored); e != nil || strings.Contains(stored, "Unsupported lead") || strings.Contains(stored, "Invented outcome") || !strings.Contains(stored, `"lookup":true`) {
		t.Fatal(stored, e)
	}
	// After three newer sessions, only a match in an original cited cue
	// may activate the old lead. A model-only term cannot trigger it.
	for n := 2; n <= 4; n++ {
		prior := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Number: n, Status: "completed", Mapping: r.Mapping}
		pd := RunData{Settings: c.settings(), SourceHash: hash(raw)}
		if e = a.freezeResearch(prior, &pd); e != nil {
			t.Fatal(e)
		}
		setData(&prior, pd)
		if e = os.WriteFile(a.archivePath(prior), raw, 0600); e != nil {
			t.Fatal(e)
		}
		if e = a.rememberSession(prior, pd); e != nil {
			t.Fatal(e)
		}
	}
	later := Run{ID: randomID(), CampaignID: c.ID, Standalone: true, Number: 5}
	ld := RunData{Settings: c.settings()}
	if e = a.freezeResearch(later, &ld); e != nil {
		t.Fatal(e)
	}
	pin, e := a.pinnedResearch(later, ld)
	if e != nil {
		t.Fatal(e)
	}
	older, e := a.libraryMemoryNotes(pin, "", true)
	if e != nil || len(older) != 2 {
		t.Fatal("expected both eligible original cues without any search phrase", older, e)
	}
	for _, note := range older {
		if !strings.Contains(note.Path, "session 1]") || strings.Contains(note.Text, "Invented outcome") {
			t.Fatal("semantic lookup used a recent or unsupported memory", note)
		}
	}
	for _, q := range []string{"Roll", "Invented outcome", "Hello"} {
		notes, e = a.researchNotes(later, ld, []string{q})
		if e != nil {
			t.Fatal(e)
		}
		b, _ = json.Marshal(notes)
		want := 1
		if q == "Invented outcome" {
			want = 0
		}
		if strings.Count(string(b), "Private lookup hint") != want || strings.Contains(string(b), "Invented outcome") {
			t.Fatal(q, string(b))
		}
	}
	// New fixed control files invalidate old provisional leads without changing the old pin.
	base, _ := campaignPath(c.ObsidianFolder)
	dir := filepath.Join(a.cfg.Vault, base)
	if e = os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	for _, file := range []string{"Corrections.md", "Player Boundaries.md"} {
		path := filepath.Join(dir, file)
		if e = os.WriteFile(path, []byte("Synthetic new control"), 0600); e != nil {
			t.Fatal(e)
		}
		fresh := RunData{Settings: c.settings()}
		if e = a.vaultContext(&fresh); e != nil {
			t.Fatal(e)
		}
		if e = a.freezeResearch(next, &fresh); e != nil {
			t.Fatal(e)
		}
		notes, e = a.researchNotes(next, fresh, nil)
		b, _ = json.Marshal(notes)
		if e != nil || strings.Contains(string(b), "Private lookup hint") || !strings.Contains(string(b), "incomplete") || !strings.Contains(string(b), "Roll!") {
			t.Fatal("New vault control failed to invalidate lead", string(b), e)
		}
		if e = os.WriteFile(path, []byte("Synthetic revised control"), 0600); e != nil {
			t.Fatal(e)
		}
		revised := RunData{Settings: c.settings()}
		if e = a.vaultContext(&revised); e != nil {
			t.Fatal(e)
		}
		revised.Research = fresh.Research
		if _, e = a.resolveResearchPin(next, revised, c.ID); e == nil {
			t.Fatal("Accepted changed control under old pin")
		}
		if e = os.Remove(path); e != nil {
			t.Fatal(e)
		}
	}
	ruling.Description = "Revised GM ruling"
	edit, _ := json.Marshal(map[string]any{"campaign": c.ID, "source": ruling.librarySource})
	if w := localRequest(a, "PUT", "/api/library", bytes.NewReader(edit), "application/json", a.csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	nd = RunData{Settings: c.settings()}
	if e = a.freezeResearch(next, &nd); e != nil {
		t.Fatal(e)
	}
	notes, e = a.researchNotes(next, nd, nil)
	if e != nil {
		t.Fatal(e)
	}
	b, _ = json.Marshal(notes)
	if strings.Contains(string(b), "Provisional lead only") || !strings.Contains(string(b), "incomplete") || !strings.Contains(string(b), "Original GM ruling") || !strings.Contains(string(b), "Roll!") {
		t.Fatal("Correction failed to invalidate derivative only", string(b))
	}
	ld = RunData{Settings: c.settings()}
	if e = a.freezeResearch(later, &ld); e != nil {
		t.Fatal(e)
	}
	notes, e = a.researchNotes(later, ld, []string{"Roll"})
	b, _ = json.Marshal(notes)
	if e != nil || strings.Contains(string(b), "Private lookup hint") || !strings.Contains(string(b), "incomplete") {
		t.Fatal("Old lead survived changed correction", string(b), e)
	}
}
