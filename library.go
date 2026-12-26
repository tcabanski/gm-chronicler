// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const librarySchema = `
CREATE TABLE IF NOT EXISTS library_content(digest TEXT PRIMARY KEY, raw BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS library_material(key TEXT PRIMARY KEY, parts INTEGER NOT NULL);
CREATE VIRTUAL TABLE IF NOT EXISTS library_parts USING fts5(material UNINDEXED, locator UNINDEXED, heading, text, page UNINDEXED, start UNINDEXED, end UNINDEXED);
CREATE TABLE IF NOT EXISTS library_assignments(campaign TEXT NOT NULL,id TEXT NOT NULL,revision INTEGER NOT NULL,body BLOB NOT NULL,digest TEXT NOT NULL,material TEXT NOT NULL,PRIMARY KEY(campaign,id,revision));
CREATE TABLE IF NOT EXISTS library_memory(run TEXT PRIMARY KEY,campaign TEXT NOT NULL,number INTEGER NOT NULL,corrections TEXT NOT NULL,body BLOB NOT NULL);
`

const libraryMaxFile = maxPDFBytes
const libraryMaxIndexed = 256 << 20 // Includes existing generated cue indexes.

// Assignment metadata is versioned along with the immutable original and index.
type librarySource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Revision    int    `json:"revision"`
	Role        string `json:"role"`
	Scope       string `json:"scope"`
	Description string `json:"description"`
	Number      int    `json:"number"`
	Relation    string `json:"relation"`
	Target      string `json:"target"`
	Parts       int    `json:"parts"`
	Path        string `json:"path"`
	Restricted  string `json:"restricted,omitempty"`
	Retired     bool   `json:"retired,omitempty"`
}

type libraryEntry struct {
	librarySource
	Digest   string `json:"digest"`
	Material string `json:"material"`
}

type libraryHit struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int    `json:"revision"`
	Locator  string `json:"locator"`
	Heading  string `json:"heading"`
	Text     string `json:"text"`
	Page     int    `json:"page"`
}

var libraryRoles = strings.Fields("adventure guide setting supplement adaptation ruling homebrew character hooks rules handout map method planning history transcript correction reference")

func playedRole(role string) bool { return role == "history" || role == "transcript" }

const libraryUnbounded = -1 // Catalog only; a run at session zero has no played predecessors.

func libraryEligible(s librarySource, before int) bool {
	if s.Retired || !slices.Contains([]string{"current", "previous", "reference"}, s.Scope) {
		return false
	}
	if slices.Contains([]string{"planning", "character", "hooks", "method"}, s.Role) {
		return false
	}
	if playedRole(s.Role) {
		return s.Number >= 0 && (before == libraryUnbounded || s.Number < before)
	}
	return s.Number == 0
}

func libraryName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, "\\/") && len(name) <= 255 && !strings.ContainsFunc(name, unicode.IsControl)
}

func validateLibrarySource(s librarySource) error {
	if !libraryName(s.Name) || !slices.Contains(libraryRoles, s.Role) || !slices.Contains([]string{"current", "previous", "future", "reference", "disabled"}, s.Scope) || s.Number < 0 || s.Number > 100000 || (!playedRole(s.Role) && s.Number != 0) || (s.Role == "transcript" && s.Number == 0 && !legacyZeroTranscript(s.Name)) || len(s.Description) > 16384 || len(s.Restricted) > 16384 {
		return errors.New("Invalid source assignment")
	}
	if strings.EqualFold(s.Name, "Session Notes.md") && s.Role != "history" || strings.HasSuffix(strings.ToLower(s.Name), ".notes-transcript.md") && s.Role != "transcript" {
		return errors.New("History filename requires its played role")
	}
	if n, numbered := sourceSessionNumber(s.Name, s.Role); numbered && n != s.Number {
		return errPlayedNumberMismatch
	}
	if !slices.Contains([]string{"", "modifies", "supplements", "supersedes", "converts", "continues", "references"}, s.Relation) || (s.Relation == "") != (s.Target == "") || (s.Target != "" && s.Target == s.ID) {
		return errors.New("Invalid source relation")
	}
	return nil
}

type libraryQueryer interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func libraryEntries(q libraryQueryer, campaign string) ([]libraryEntry, error) {
	rows, e := q.Query(`SELECT body,digest,material FROM library_assignments a WHERE campaign=? AND revision=(SELECT MAX(revision) FROM library_assignments b WHERE b.campaign=a.campaign AND b.id=a.id) ORDER BY id`, campaign)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []libraryEntry{}
	for rows.Next() {
		var s libraryEntry
		var body []byte
		if e = rows.Scan(&body, &s.Digest, &s.Material); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(body, &s.librarySource); e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func libraryRevision(q libraryQueryer, campaign, id string, revision int) (libraryEntry, error) {
	var s libraryEntry
	var body []byte
	e := q.QueryRow(`SELECT body,digest,material FROM library_assignments WHERE campaign=? AND id=? AND (revision=? OR ?=0) ORDER BY revision DESC LIMIT 1`, campaign, id, revision, revision).Scan(&body, &s.Digest, &s.Material)
	if e == nil {
		e = json.Unmarshal(body, &s.librarySource)
	}
	return s, e
}

func libraryInsert(tx *sql.Tx, campaign string, s libraryEntry) error {
	if e := validateLibrarySource(s.librarySource); e != nil {
		return e
	}
	if s.Target != "" {
		seen := map[string]bool{s.ID: true}
		for id := s.Target; id != ""; {
			if seen[id] {
				return errors.New("Circular source relation")
			}
			seen[id] = true
			target, e := libraryRevision(tx, campaign, id, 0)
			if e != nil {
				return errors.New("Relation target is not assigned to this campaign")
			}
			id = target.Target
		}
	}
	b, e := json.Marshal(s.librarySource)
	if e != nil {
		return e
	}
	_, e = tx.Exec(`INSERT INTO library_assignments VALUES(?,?,?,?,?,?)`, campaign, s.ID, s.Revision, b, s.Digest, s.Material)
	return e
}

func libraryIndex(tx *sql.Tx, digest, material string, raw []byte, parts []SourcePart) error {
	pdf := bytes.HasPrefix(raw, []byte("%PDF-"))
	partLimit, indexLimit := 100000, libraryMaxIndexed
	if pdf {
		partLimit, indexLimit = maxPDFParts, maxPDFIndexed
	}
	if len(parts) == 0 || len(parts) > partLimit {
		return errors.New("No usable material or too many sections")
	}
	size := 0
	for _, p := range parts {
		size += len(p.Text) + len(p.Heading) + len(p.Locator)
		blankPDF := p.Text == "" && p.Page > 0 && p.Page <= maxSourcePages && p.Locator == fmt.Sprintf("page %d", p.Page) && pdf
		if size > indexLimit || p.Page < 0 || p.Page > maxSourcePages || p.Start < 0 || p.End < p.Start || (strings.TrimSpace(p.Text) == "" && !blankPDF) || strings.TrimSpace(p.Locator) == "" {
			return errors.New("Invalid or oversized indexed sections")
		}
	}
	if _, e := tx.Exec(`INSERT OR IGNORE INTO library_content VALUES(?,?)`, digest, raw); e != nil {
		return e
	}
	result, e := tx.Exec(`INSERT OR IGNORE INTO library_material VALUES(?,?)`, material, len(parts))
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil || n == 0 {
		return e
	}
	stmt, e := tx.Prepare(`INSERT INTO library_parts(material,locator,heading,text,page,start,end) VALUES(?,?,?,?,?,?,?)`)
	if e != nil {
		return e
	}
	defer stmt.Close()
	for _, p := range parts {
		if _, e = stmt.Exec(material, p.Locator, p.Heading, p.Text, p.Page, p.Start, p.End); e != nil {
			return e
		}
	}
	return nil
}

var errNoPlayedHistory = errors.New("No played sessions found; use a numbered played heading or recap file, with a Summary section for mixed notes")

// History assignments retain the original file, but each index is restricted
// to its own played session.
func libraryParse(s librarySource, raw []byte) (map[int][]SourcePart, error) {
	if err := checkMaterialSize(s.Name, int64(len(raw))); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("Invalid source size")
	}
	if e := validateLibrarySource(s); e != nil {
		return nil, e
	}
	if s.Role == "history" {
		if !slices.Contains([]string{".md", ".markdown", ".txt"}, strings.ToLower(filepath.Ext(s.Name))) {
			return nil, errors.New("Played history must be a text file")
		}
		number := s.Number
		if _, numbered := sourceSessionNumber(s.Name, s.Role); number == 0 && !numbered {
			number = unspecifiedHistory
		}
		return splitHistory(s.Name, raw, number)
	}
	if scopedTranscript(s) {
		return splitHistory(s.Name, raw, s.Number)
	}
	parts, e := indexMaterial(s.Name, raw)
	return map[int][]SourcePart{s.Number: parts}, e
}

// Bump when import readers change. Raw digests and frozen cue indexes are independent.
const libraryReaderRevision = "r2"

func libraryMaterial(digest string, s librarySource) string {
	key := digest + ":" + libraryReaderRevision + ":" + strings.ToLower(filepath.Ext(s.Name))
	if s.Role == "history" || scopedTranscript(s) {
		return fmt.Sprintf("%s:%s:%d", key, s.Role, s.Number)
	}
	return key
}

// Explicit rediscovery preserves assigned classification. Skip extraction only
// for unchanged originals already indexed by the current, unwitnessed reader.
func libraryRefresh(tx *sql.Tx, campaign string, s librarySource, raw []byte, witness func() ([]byte, error)) error {
	entries, e := libraryEntries(tx, campaign)
	if e != nil {
		return e
	}
	digest := hash(raw)
	unchanged, found := true, false
	for _, old := range entries {
		if old.Path != s.Path {
			continue
		}
		if !old.Retired {
			found = true
			unchanged = unchanged && old.Digest == digest && old.Name == s.Name && old.Material == libraryMaterial(digest, old.librarySource)
		}
		s.Role = old.Role
		s.Number = old.Number
		if s.Role == "history" {
			s.Number, _ = sourceSessionNumber(s.Name, s.Role)
		}
	}
	if found && unchanged {
		return nil
	}
	parsed, e := libraryParse(s, raw)
	var unclosed unclosedHistoryHTML
	witnessed := false
	if n, numbered := transcriptFileNumber(s.Name); witness != nil && scopedTranscript(s) && numbered && n == s.Number && errors.As(e, &unclosed) {
		parsed, e = verifyTranscriptWitness(s, raw, int(unclosed), witness)
		witnessed = e == nil
	}
	if e != nil {
		return e
	}
	return libraryStore(tx, campaign, s, raw, parsed, false, witnessed)
}

func libraryStore(tx *sql.Tx, campaign string, s librarySource, raw []byte, parsed map[int][]SourcePart, replace, witnessed bool) error {
	if len(parsed) == 0 && (s.Path == "" || replace || !playedRole(s.Role)) {
		return errNoPlayedHistory
	}
	if replace && (len(parsed) != 1 || parsed[s.Number] == nil) {
		return errors.New("Replacement must preserve the assigned session")
	}
	digest := hash(raw)
	var current []libraryEntry
	if !replace {
		var e error
		current, e = libraryEntries(tx, campaign)
		if e != nil {
			return e
		}
		if len(parsed) == 0 && !slices.ContainsFunc(current, func(old libraryEntry) bool { return old.Path == s.Path }) {
			return errNoPlayedHistory
		}
		// Preserve removed sessions' policy for a later explicit refresh.
		for _, old := range current {
			if s.Path != "" && old.Path == s.Path && parsed[old.Number] == nil && !old.Retired {
				old.Retired = true
				old.Revision++
				if e = libraryInsert(tx, campaign, old); e != nil {
					return e
				}
			}
		}
	}
	numbers := []int{}
	for n := range parsed {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	for _, n := range numbers {
		entry := libraryEntry{librarySource: s, Digest: digest}
		entry.Number = n
		entry.Material = libraryMaterial(digest, entry.librarySource)
		if witnessed {
			// Separate from ordinary Markdown and stable across equivalent witnesses.
			entry.Material += ":srt-literal-r1"
		}
		if !replace {
			entry.ID = randomID()
			entry.Revision = 1
		}
		if s.Path != "" && !replace { // Re-import the same assignment, not a duplicate summary.
			for _, old := range current {
				if old.Path == s.Path && old.Number == n {
					if old.Digest == digest && old.Material == entry.Material && old.Name == s.Name && !old.Retired {
						entry.ID = ""
						break
					}
					entry.librarySource = old.librarySource
					entry.Name = s.Name
					entry.Revision++
					break
				}
			}
			if entry.ID == "" {
				continue
			}
		}
		entry.Retired = false
		entry.Parts = len(parsed[n])
		if e := libraryIndex(tx, digest, entry.Material, raw, parsed[n]); e != nil {
			return e
		}
		if e := libraryInsert(tx, campaign, entry); e != nil {
			return e
		}
	}
	return nil
}

func librarySuperseded(entries []libraryEntry, before int) map[string]bool {
	out := map[string]bool{}
	for _, s := range entries {
		if libraryEligible(s.librarySource, before) && s.Relation == "supersedes" {
			out[s.Target] = true
		}
	}
	return out
}

func libraryDiagnostics(entries []libraryEntry) ([]int, []string, int) {
	seen := map[int]bool{}
	superseded := librarySuperseded(entries, libraryUnbounded)
	byRole := map[string]libraryEntry{}
	materials := map[string]libraryEntry{}
	var conflicts []string
	highest, duplicates := 0, 0
	for _, s := range entries {
		if !playedRole(s.Role) || !libraryEligible(s.librarySource, libraryUnbounded) || superseded[s.ID] {
			continue
		}
		seen[s.Number] = true
		highest = max(highest, s.Number)
		key := fmt.Sprintf("%s:%d", s.Role, s.Number)
		if old, ok := byRole[key]; ok {
			duplicates++ // repeated assignment for the same role and played session
			kind := "potentially conflicting"
			if match, ok := materials[key+":"+s.Material]; ok {
				kind = "duplicate"
				old = match
			}
			conflicts = append(conflicts, fmt.Sprintf("Session %d: %s %s (%s, %s)", s.Number, kind, s.Role, old.Name, s.Name))
		} else {
			byRole[key] = s
		}
		materials[key+":"+s.Material] = s
	}
	var gaps []int
	// Do not allocate an unbounded gap list for a malformed session number.
	for n := 1; n < highest && n <= 100000; n++ {
		if !seen[n] {
			gaps = append(gaps, n)
		}
	}
	return gaps, conflicts, duplicates
}
