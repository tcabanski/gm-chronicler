// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Only catalog entries are assignable. The scheduler is consulted for operator
// requests, never during generation. Remember verified IDs for test-run mapping.
func (a *App) libraryCampaign(req *http.Request, id string) (CampaignSettings, error) {
	if localID(id) {
		c, e := a.localCampaign(id)
		return c.settings(), e
	}
	if !linkedID(id) {
		return CampaignSettings{}, errors.New("Select an attached campaign")
	}
	ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
	defer cancel()
	sc, e := a.scheduler(false)
	if e != nil {
		return CampaignSettings{}, e
	}
	campaigns, e := sc.Campaigns(ctx)
	if e != nil {
		return CampaignSettings{}, e
	}
	count := 0
	for _, c := range campaigns {
		if c.ID == id && strings.TrimSpace(c.Name) != "" {
			count++
		}
	}
	if count != 1 {
		return CampaignSettings{}, errors.New("Unknown or ambiguous campaign")
	}
	wf, e := sc.Workflow(ctx, id)
	if e != nil {
		return CampaignSettings{}, e
	}
	var settings CampaignSettings
	if json.Unmarshal(wf.Settings, &settings) != nil {
		return settings, errors.New("Invalid campaign settings")
	}
	_, e = a.db.Exec(`INSERT OR IGNORE INTO settings(key,value) VALUES(?,?)`, "library-campaign:"+hash([]byte(id)), id)
	return settings, e
}

func libraryError(w http.ResponseWriter, e error) {
	if errors.Is(e, sql.ErrNoRows) {
		problem(w, 404, "Campaign or source not found")
		return
	}
	if errors.Is(e, errPDFSize) {
		problem(w, 400, errPDFSize.Error())
		return
	}
	if errors.Is(e, errMaterialSize) {
		problem(w, 400, errMaterialSize.Error())
		return
	}
	var tooLarge *http.MaxBytesError
	if errors.As(e, &tooLarge) && tooLarge.Limit == libraryMaxFile+(128<<10) {
		problem(w, 400, "Library upload exceeds 512 MiB file limit plus form overhead")
		return
	}
	for _, safe := range []error{errNoPlayedHistory, errPlayedNumberMismatch} {
		if errors.Is(e, safe) {
			problem(w, 400, safe.Error())
			return
		}
	}
	var witnessError transcriptWitnessError
	if errors.As(e, &witnessError) {
		problem(w, 400, witnessError.Error())
		return
	}
	// Parser/database errors can contain private paths or excerpts. Do not echo them.
	problem(w, 400, "Library request could not be completed; check source, scope and revision")
}
func libraryOK(w http.ResponseWriter) { respond(w, map[string]bool{"ok": true}) }

type libraryCatalogSource struct {
	librarySource
	Superseded bool `json:"superseded,omitempty"`
	Shareable  bool `json:"shareable"`
	Immutable  bool `json:"immutable,omitempty"`
}

// Private source lineage cannot be relabelled to share via another revision or alias.
func libraryBook(s librarySource) bool {
	return slices.Contains([]string{"adventure", "guide", "setting", "supplement", "rules", "reference"}, s.Role) && strings.TrimSpace(s.Restricted) == "" && s.Relation == ""
}

type libraryPrivateSources struct{ ids, digests map[string]bool }

func libraryPrivateLineage(q libraryQueryer, campaign string) (libraryPrivateSources, error) {
	out := libraryPrivateSources{map[string]bool{}, map[string]bool{}}
	rows, e := q.Query(`SELECT body,digest FROM library_assignments WHERE campaign=?`, campaign)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var digest string
		var s librarySource
		if e = rows.Scan(&raw, &digest); e != nil {
			return out, e
		}
		if e = json.Unmarshal(raw, &s); e != nil {
			return out, e
		}
		if !libraryBook(s) {
			out.ids[s.ID], out.digests[digest] = true, true
		}
	}
	return out, rows.Err()
}

func (p libraryPrivateSources) excludeIneligible(entries []libraryEntry, superseded map[string]bool) {
	for _, s := range entries {
		if !libraryEligible(s.librarySource, libraryUnbounded) || superseded[s.ID] || p.ids[s.ID] {
			p.digests[s.Digest] = true
		}
	}
}

func (p libraryPrivateSources) shareable(s libraryEntry) bool {
	return libraryBook(s.librarySource) && !p.ids[s.ID] && !p.digests[s.Digest]
}

func (a *App) libraryList(w http.ResponseWriter, r *http.Request) {
	campaign := r.URL.Query().Get("campaign")
	if _, e := a.libraryCampaign(r, campaign); e != nil {
		libraryError(w, e)
		return
	}
	entries, e := libraryEntries(a.db, campaign)
	if e != nil {
		libraryError(w, e)
		return
	}
	sources := []libraryCatalogSource{}
	superseded := librarySuperseded(entries, libraryUnbounded)
	private, e := libraryPrivateLineage(a.db, campaign)
	if e != nil {
		libraryError(w, e)
		return
	}
	private.excludeIneligible(entries, superseded)
	for _, s := range entries {
		sources = append(sources, libraryCatalogSource{
			librarySource: s.librarySource,
			Superseded:    superseded[s.ID],
			Shareable:     private.shareable(s),
			Immutable:     strings.HasSuffix(s.Material, ":cues"),
		})
	}
	query := r.URL.Query().Get("q")
	var hits []libraryHit
	if strings.TrimSpace(query) != "" {
		hits, e = a.librarySearch(entries, libraryUnbounded, []string{query})
		if e != nil {
			libraryError(w, e)
			return
		}
	}
	gaps, conflicts, duplicates := libraryDiagnostics(entries)
	respond(w, map[string]any{"sources": sources, "hits": hits, "gaps": gaps, "conflicts": conflicts, "duplicates": duplicates})
}

func (a *App) libraryFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	campaign := q.Get("campaign")
	if _, e := a.libraryCampaign(r, campaign); e != nil {
		libraryError(w, e)
		return
	}
	rev, e := strconv.Atoi(q.Get("revision"))
	if e != nil || rev <= 0 {
		problem(w, 400, "Select an exact source revision")
		return
	}
	s, e := libraryRevision(a.db, campaign, q.Get("id"), rev)
	if e != nil {
		libraryError(w, e)
		return
	}
	page := 0
	if q.Has("page") {
		page, e = strconv.Atoi(q.Get("page"))
		if e != nil || page <= 0 || page > maxSourcePages || !strings.HasSuffix(strings.ToLower(s.Name), ".pdf") {
			problem(w, 400, "Invalid PDF page")
			return
		}
	}
	var raw []byte
	if e = a.db.QueryRow(`SELECT raw FROM library_content WHERE digest=?`, s.Digest).Scan(&raw); e != nil {
		libraryError(w, e)
		return
	}
	if page != 0 {
		png, e := renderSourcePage(raw, page)
		if e != nil {
			problem(w, 400, "PDF page could not be rendered; check page number and file permissions")
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(png)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": s.Name}))
	w.Write(raw)
}

func (a *App) libraryUpload(w http.ResponseWriter, r *http.Request) {
	const uploadLimit = libraryMaxFile + (128 << 10)
	if r.ContentLength > uploadLimit {
		libraryError(w, &http.MaxBytesError{Limit: uploadLimit})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, uploadLimit)
	reader, e := r.MultipartReader()
	if e != nil {
		libraryError(w, e)
		return
	}
	fields := map[string]string{}
	var raw []byte
	var name string
	fileSeen := false
	for {
		p, e := reader.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			libraryError(w, e)
			return
		}
		field := p.FormName()
		if field == "file" {
			if fileSeen {
				problem(w, 400, "Upload one file")
				return
			}
			fileSeen = true
			// FileName sanitizes directories; inspect the original disposition instead.
			_, params, e := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
			name = params["filename"]
			if e != nil || !libraryName(name) {
				problem(w, 400, "Invalid filename")
				return
			}
			if !supportedMaterial(name) {
				problem(w, 400, "Unsupported material type")
				return
			}
			// A declared part size can reject early but never replaces the actual read limit.
			if declared := p.Header.Get("Content-Length"); declared != "" {
				size, err := strconv.ParseInt(declared, 10, 64)
				if err != nil || size < 0 {
					problem(w, 400, "Invalid file size")
					return
				}
				if err = checkMaterialSize(name, size); err != nil {
					libraryError(w, err)
					return
				}
			}
			raw, e = readMaterial(name, p)
			if e != nil {
				libraryError(w, e)
				return
			}
		} else {
			if _, ok := fields[field]; ok || !slices.Contains([]string{"campaign", "role", "scope", "description", "number", "id", "revision", "text", "restricted", "relation", "target"}, field) {
				problem(w, 400, "Invalid upload field")
				return
			}
			b, e := io.ReadAll(io.LimitReader(p, 65537))
			if e != nil || len(b) > 65536 {
				problem(w, 400, "Invalid upload field")
				return
			}
			fields[field] = string(b)
		}
		p.Close()
	}
	campaign := fields["campaign"]
	if _, e := a.libraryCampaign(r, campaign); e != nil {
		libraryError(w, e)
		return
	}
	s := librarySource{ID: fields["id"], Name: name, Role: fields["role"], Scope: fields["scope"], Description: fields["description"], Restricted: fields["restricted"], Relation: fields["relation"], Target: fields["target"]}
	if !fileSeen {
		if s.Role != "correction" || strings.TrimSpace(fields["text"]) == "" {
			problem(w, 400, "Supply a file or GM correction")
			return
		}
		s.Name = "GM correction.md"
		raw = []byte(fields["text"])
	} else if fields["text"] != "" {
		problem(w, 400, "Supply one source")
		return
	}
	if fields["number"] != "" {
		s.Number, e = strconv.Atoi(fields["number"])
		if e != nil {
			libraryError(w, e)
			return
		}
	}
	replace := s.ID != ""
	if replace {
		s.Revision, e = strconv.Atoi(fields["revision"])
		if e != nil || s.Revision <= 0 {
			problem(w, 400, "Replacement requires revision")
			return
		}
	} else if fields["revision"] != "" {
		problem(w, 400, "Unexpected revision")
		return
	}
	if fields["number"] == "" {
		s.Number, _ = sourceSessionNumber(s.Name, s.Role)
	}
	if e = validateLibrarySource(s); errors.Is(e, errPlayedNumberMismatch) {
		libraryError(w, e)
		return
	} else if e != nil || len(raw) == 0 {
		problem(w, 400, "Invalid source assignment or empty file")
		return
	}
	digest := hash(raw)
	tx, e := a.db.Begin()
	if e != nil {
		libraryError(w, e)
		return
	}
	defer tx.Rollback()
	if replace {
		old, e := libraryRevision(tx, campaign, s.ID, 0)
		if e != nil {
			libraryError(w, e)
			return
		}
		if old.Revision != s.Revision {
			problem(w, 409, "Source changed; refresh library")
			return
		}
		if old.Retired || strings.HasSuffix(old.Material, ":cues") {
			problem(w, 400, "Historical original is read-only")
			return
		}
		if old.Role != s.Role && (playedRole(old.Role) || playedRole(s.Role)) || old.Number != s.Number || scopedTranscript(old.librarySource) && !scopedTranscript(s) {
			problem(w, 400, "Replacement must preserve played session, role, and transcript scoping")
			return
		}
		s.Path = old.Path
		if _, ok := fields["restricted"]; !ok {
			s.Restricted = old.Restricted
		}
		if _, ok := fields["relation"]; !ok {
			s.Relation = old.Relation
			s.Target = old.Target
		}
		if old.Digest == digest && old.Material == libraryMaterial(digest, s) && strings.EqualFold(filepath.Ext(old.Name), filepath.Ext(s.Name)) {
			s.Parts = old.Parts
			s.Retired = old.Retired
			if s == old.librarySource {
				libraryOK(w)
				return
			}
			s.Revision++
			old.librarySource = s
			if e = libraryInsert(tx, campaign, old); e == nil {
				e = tx.Commit()
			}
			if e != nil {
				libraryError(w, e)
				return
			}
			libraryOK(w)
			return
		}
		s.Revision++
	} else {
		var exists int
		e = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM library_assignments WHERE campaign=? AND digest=?)`, campaign, digest).Scan(&exists)
		if e != nil {
			libraryError(w, e)
			return
		}
		if exists != 0 {
			// An identical original cannot acquire a second, less restrictive
			// policy by uploading it again, including a past revision.
			libraryOK(w)
			return
		}
	}
	parsed, e := libraryParse(s, raw)
	if e != nil {
		libraryError(w, e)
		return
	}
	if playedRole(s.Role) && fields["number"] != "" && s.Number == 0 && len(parsed) != 0 && (len(parsed) != 1 || parsed[0] == nil) {
		libraryError(w, errPlayedNumberMismatch)
		return
	}
	if e = libraryStore(tx, campaign, s, raw, parsed, replace, false); e == nil {
		e = tx.Commit()
	}
	if e != nil {
		libraryError(w, e)
		return
	}
	libraryOK(w)
}

func (a *App) libraryUpdate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Campaign string               `json:"campaign"`
		Source   libraryCatalogSource `json:"source"`
	}
	if e := decode(w, r, &in); e != nil {
		libraryError(w, e)
		return
	}
	if _, e := a.libraryCampaign(r, in.Campaign); e != nil {
		libraryError(w, e)
		return
	}
	tx, e := a.db.Begin()
	if e != nil {
		libraryError(w, e)
		return
	}
	defer tx.Rollback()
	s := in.Source.librarySource
	old, e := libraryRevision(tx, in.Campaign, s.ID, 0)
	if e != nil {
		libraryError(w, e)
		return
	}
	if s.Revision != old.Revision {
		problem(w, 409, "Source changed; refresh library")
		return
	}
	if old.Retired {
		problem(w, 400, "Retired source is read-only")
		return
	}
	if strings.HasSuffix(old.Material, ":cues") {
		s.Description = old.Description
	}
	if s.Name != old.Name || s.Number != old.Number || s.Role != old.Role && (playedRole(s.Role) || playedRole(old.Role)) {
		problem(w, 400, "Cannot change source identity or played session")
		return
	}
	s.Revision++
	s.Parts = old.Parts
	s.Path = old.Path
	s.Retired = old.Retired
	old.librarySource = s
	if e = libraryInsert(tx, in.Campaign, old); e == nil {
		e = tx.Commit()
	}
	if e != nil {
		libraryError(w, e)
		return
	}
	libraryOK(w)
}

func (a *App) libraryImportPreview(w http.ResponseWriter, r *http.Request) {
	settings, e := a.libraryCampaign(r, r.URL.Query().Get("campaign"))
	if e != nil {
		libraryError(w, e)
		return
	}
	items, e := gatherSources(a.cfg.Vault, settings.ObsidianFolder)
	if e != nil {
		libraryError(w, e)
		return
	}
	// Reader uses Go default field names; HTTP contract uses lower-case keys.
	out := []map[string]any{}
	for _, i := range items {
		out = append(out, map[string]any{"path": i.Path, "name": i.Name, "description": i.Description, "role": i.Role, "number": i.Number})
	}
	respond(w, map[string]any{"items": out})
}

func (a *App) libraryImport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Campaign string   `json:"campaign"`
		Paths    []string `json:"paths"`
	}
	if e := decode(w, r, &in); e != nil || len(in.Paths) == 0 || len(in.Paths) > 1000 {
		problem(w, 400, "Select discovered source paths")
		return
	}
	settings, e := a.libraryCampaign(r, in.Campaign)
	if e != nil {
		libraryError(w, e)
		return
	}
	items, e := gatherSources(a.cfg.Vault, settings.ObsidianFolder)
	if e != nil {
		libraryError(w, e)
		return
	}
	byPath := map[string]SourceImport{}
	for _, i := range items {
		if _, ok := byPath[i.Path]; ok {
			problem(w, 400, "Ambiguous discovered source")
			return
		}
		byPath[i.Path] = i
	}
	// One transaction for the chosen import: no partial imports or stale revisions.
	// Keep one original in memory at a time, not the entire selection.
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()
	tx, e := a.db.BeginTx(ctx, nil)
	if e != nil {
		libraryError(w, e)
		return
	}
	defer tx.Rollback()
	root, e := sourceImportRoot(a.cfg.Vault)
	if e != nil {
		libraryError(w, e)
		return
	}
	defer root.Close()
	for _, path := range in.Paths {
		if e := ctx.Err(); e != nil {
			libraryError(w, e)
			return
		}
		i, ok := byPath[path]
		if !ok {
			problem(w, 400, "Select discovered source paths")
			return
		}
		delete(byPath, path)
		raw, e := readSourceImport(root, i)
		if e != nil {
			libraryError(w, e)
			return
		}
		scope := "disabled"
		if playedRole(i.Role) {
			scope = "previous"
		}
		s := librarySource{Name: i.Name, Path: i.Path, Description: i.Description, Role: i.Role, Number: i.Number, Scope: scope}
		e = libraryRefresh(tx, in.Campaign, s, raw, func() ([]byte, error) {
			return sourceImportFile(root, strings.TrimSuffix(i.Path, transcriptSuffix)+".srt", true)
		})
		if e != nil {
			libraryError(w, e)
			return
		}
	}
	if e = tx.Commit(); e != nil {
		libraryError(w, e)
		return
	}
	libraryOK(w)
}

func (a *App) libraryShare(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Campaign    string `json:"campaign"`
		ID          string `json:"id"`
		Revision    int    `json:"revision"`
		Destination string `json:"destination"`
	}
	if e := decode(w, r, &in); e != nil || in.Revision <= 0 || in.Campaign == in.Destination {
		problem(w, 400, "Select a source revision and another campaign")
		return
	}
	for _, id := range []string{in.Campaign, in.Destination} {
		if _, e := a.libraryCampaign(r, id); e != nil {
			libraryError(w, e)
			return
		}
	}
	tx, e := a.db.Begin()
	if e != nil {
		libraryError(w, e)
		return
	}
	defer tx.Rollback()
	s, e := libraryRevision(tx, in.Campaign, in.ID, 0)
	if e != nil {
		libraryError(w, e)
		return
	}
	if s.Revision != in.Revision {
		problem(w, 409, "Source changed; refresh library")
		return
	}
	entries, e := libraryEntries(tx, in.Campaign)
	if e != nil {
		libraryError(w, e)
		return
	}
	private, e := libraryPrivateLineage(tx, in.Campaign)
	if e != nil {
		libraryError(w, e)
		return
	}
	private.excludeIneligible(entries, librarySuperseded(entries, libraryUnbounded))
	if !private.shareable(s) {
		problem(w, 400, "Only unrestricted, eligible book references may be shared")
		return
	}
	// Do not disclose original campaign path or private assignment annotations.
	entries, e = libraryEntries(tx, in.Destination)
	if e != nil {
		libraryError(w, e)
		return
	}
	for _, old := range entries {
		if old.Digest == s.Digest {
			libraryOK(w)
			return
		}
	}
	s.ID = randomID()
	s.Revision = 1
	s.Scope = "reference"
	s.Description = ""
	s.Path = ""
	if e = libraryInsert(tx, in.Destination, s); e == nil {
		e = tx.Commit()
	}
	if e != nil {
		libraryError(w, e)
		return
	}
	libraryOK(w)
}

// Show what analysis actually consulted, not every eligible pinned source or a
// fresh (possibly changed) search. This endpoint uses the same operator guard.
func (a *App) libraryRunResearch(w http.ResponseWriter, r *http.Request) {
	run, e := a.load(r.PathValue("id"))
	if e != nil {
		libraryError(w, e)
		return
	}
	data, e := runData(run)
	if e != nil {
		libraryError(w, e)
		return
	}
	notes := []string{}
	memory := []string{}
	consulted := map[ContextNote]bool{}
	for _, note := range data.Consulted {
		if !consulted[note] {
			consulted[note] = true
			notes = append(notes, note.Path+"\n"+note.Text)
		}
	}
	var leads []libraryLead
	if len(data.Memory) > 0 && json.Unmarshal(data.Memory, &leads) != nil {
		libraryError(w, errors.New("Invalid memory"))
		return
	}
	if len(leads) > 0 {
		var cues []SourceCue
		if data.SourceHash != "" {
			cues, _ = a.cues(run)
		}
		incomplete := len(cues) == 0
		seen := map[int]bool{}
		remaining := 24000
		for _, lead := range leads {
			grounded, ok := libraryGroundLead(lead, cues)
			if !ok {
				incomplete = true
				continue
			}
			for _, n := range grounded.Cues {
				if seen[n] {
					continue
				}
				c := cues[n-1]
				hint := fmt.Sprintf("Private lookup hint — provisional original dialogue, session %d, run %s, cue %d [%s] %s: %s", run.Number, run.ID, n, c.Start, c.Speaker, libraryBoundExcerpt(c.Text))
				if len(hint) > remaining {
					incomplete = true
					break
				}
				remaining -= len(hint)
				seen[n] = true
				memory = append(memory, hint)
			}
		}
		if incomplete {
			memory = append(memory, "Provisional memory incomplete: some leads could not be verified against the original cues.")
		}
	}
	respond(w, map[string]any{"notes": notes, "memory": memory})
}
