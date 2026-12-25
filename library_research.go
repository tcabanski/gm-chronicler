// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Pin exact assignments, access policy, revisions and immutable memory IDs.
// Mandatory is retained only to reject legacy unclassified vault snapshots.
type libraryPin struct {
	Campaign          string         `json:"campaign"`
	Number            int            `json:"number"`
	Sources           []libraryEntry `json:"sources"`
	Mandatory         []ContextNote  `json:"mandatory,omitempty"`
	MemoryRuns        []string       `json:"memoryRuns,omitempty"`
	VaultControlsHash string         `json:"vaultControlsHash,omitempty"`
}

func (a *App) researchCampaign(r Run, data RunData) (string, error) {
	if r.Standalone || localNamespace(r.CampaignID) {
		id := strings.TrimPrefix(r.CampaignID, "test-")
		if _, e := a.localCampaign(id); e != nil {
			return "", e
		}
		return id, nil
	}
	if data.LinkedCampaignID != "" && linkedID(data.LinkedCampaignID) && r.Private && r.CampaignID == "private-linked-"+hash([]byte(data.LinkedCampaignID)) {
		return data.LinkedCampaignID, nil
	}
	if data.WorkflowSettings == nil {
		return "", nil
	} // unrelated private recording
	if linkedID(r.CampaignID) && !r.Private {
		return r.CampaignID, nil
	}
	if r.Private && strings.HasPrefix(r.CampaignID, "test-") {
		var id string
		e := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, "library-campaign:"+strings.TrimPrefix(r.CampaignID, "test-")).Scan(&id)
		if errors.Is(e, sql.ErrNoRows) {
			// A previous live run may predate the library catalog.
			runs, e := a.runs()
			if e != nil {
				return "", e
			}
			for _, prior := range runs {
				if !prior.Private && linkedID(prior.CampaignID) && r.CampaignID == "test-"+hash([]byte(prior.CampaignID)) {
					return prior.CampaignID, nil
				}
			}
			return "", nil
		}
		return id, e
	}
	return "", nil
}

func libraryWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func libraryPhrase(text string) string { return " " + strings.Join(libraryWords(text), " ") + " " }

func libraryTerms(queries []string) string {
	terms, _ := librarySearchTerms(queries)
	return terms
}

func librarySearchTerms(queries []string) (string, []string) {
	var terms, phrases []string
	seen := map[string]bool{}
	add := func(term string) bool {
		if len(terms) >= 48 || seen[term] {
			return false
		}
		seen[term] = true
		terms = append(terms, `"`+term+`"`)
		return true
	}
	wordAllowed := func(term string) bool {
		return len(term) <= 128 && len(term) >= 2 && !slices.Contains([]string{"the", "and", "or", "for", "with", "from", "that", "this", "what", "was", "were", "are", "about", "into", "who"}, term)
	}
	// Spend the existing term budget on distinct complete queries before word
	// expansions, so a broad early query cannot exhaust it on its own.
	for _, q := range queries {
		words := libraryWords(q)
		phrase := strings.Join(words, " ")
		if len(phrase) <= 128 && (len(words) > 1 || wordAllowed(phrase)) && add(phrase) {
			phrases = append(phrases, phrase)
		}
		if len(terms) == 48 {
			break
		}
	}
	for _, q := range queries {
		if len(terms) == 48 {
			break
		}
		for _, term := range libraryWords(q) {
			if wordAllowed(term) {
				add(term)
			}
		}
	}
	return strings.Join(terms, " OR "), phrases
}

func mandatoryLibrarySource(s libraryEntry) bool { return s.Role == "correction" || s.Role == "ruling" }

// Reader heading paths may include parent headings. Match whole paths or
// components, not a substring of an unrelated word. Unknown heading ancestry
// fails closed for restricted assignments (reader supplies heading paths).
func libraryHeadingAllowed(s librarySource, heading string) bool {
	if strings.TrimSpace(s.Restricted) == "" {
		return true
	}
	if strings.TrimSpace(heading) == "" {
		return false
	}
	normalize := func(v string) string {
		parts := strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return strings.ContainsRune(">/›»|:", r) })
		for i := range parts {
			parts[i] = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(parts[i]), "#"))
		}
		return "\x1f" + strings.Join(parts, "\x1f") + "\x1f"
	}
	h := normalize(heading)
	if strings.Trim(h, "\x1f") == "" {
		return false
	}
	for _, line := range strings.Split(s.Restricted, "\n") {
		if strings.TrimSpace(line) != "" && (strings.Contains(h, normalize(line)) || strings.Contains(h, strings.TrimSuffix(normalize(line), "\x1f")+" ")) {
			return false
		}
	}
	return true
}

type rankedLibraryHit struct {
	libraryHit
	row   int64
	score float64
	entry libraryEntry
}

func (a *App) libraryParts(s libraryEntry, query string, limit int) ([]rankedLibraryHit, error) {
	return a.libraryRankedParts(s, query, limit, nil)
}

func (a *App) libraryRankedParts(s libraryEntry, query string, limit int, observe func(rankedLibraryHit)) ([]rankedLibraryHit, error) {
	// First establish allowed row IDs. Never fetch restricted text or rank
	// restricted sections. Bind literal terms, not raw FTS query syntax.
	rows, e := a.db.Query(`SELECT rowid,heading FROM library_parts WHERE material=? AND text<>'' ORDER BY rowid`, s.Material)
	if e != nil {
		return nil, e
	}
	var allowed []int64
	// If a configured restriction no longer identifies any heading (e.g. a
	// new edition renamed it), quarantine the assignment until it is reviewed.
	unresolved := map[string]bool{}
	for _, line := range strings.Split(s.Restricted, "\n") {
		if strings.TrimSpace(line) != "" {
			unresolved[line] = true
		}
	}
	for rows.Next() {
		var id int64
		var heading string
		if e = rows.Scan(&id, &heading); e != nil {
			rows.Close()
			return nil, e
		}
		if libraryHeadingAllowed(s.librarySource, heading) {
			allowed = append(allowed, id)
		}
		if strings.TrimSpace(heading) != "" {
			for line := range unresolved {
				if !libraryHeadingAllowed(librarySource{Restricted: line}, heading) {
					delete(unresolved, line)
				}
			}
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	if len(unresolved) > 0 {
		return nil, nil // Base mandatory retrieval fails closed on no eligible excerpts.
	}
	// Negative limits select the ending, still returned in original order.
	if query == "" && limit < 0 {
		limit = -limit
		allowed = allowed[max(0, len(allowed)-limit):]
	}
	var out []rankedLibraryHit
	// Bound SQLite parameters; merge per-chunk top results below.
	for chunk := range slices.Chunk(allowed, 500) {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := []any{}
		for _, id := range chunk {
			args = append(args, id)
		}
		sqlText := `SELECT rowid,locator,heading,text,page FROM library_parts WHERE rowid IN (` + placeholders + `)`
		if query != "" {
			sqlText += ` AND library_parts MATCH ?`
			args = append(args, query)
		} else {
			sqlText += ` ORDER BY rowid LIMIT ?`
			args = append(args, limit-len(out))
		}
		rows, e = a.db.Query(sqlText, args...)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			h := rankedLibraryHit{entry: s, libraryHit: libraryHit{ID: s.ID, Name: s.Name, Revision: s.Revision}}
			if e = rows.Scan(&h.row, &h.Locator, &h.Heading, &h.Text, &h.Page); e != nil {
				rows.Close()
				return nil, e
			}
			// Rank only allowed excerpts; global FTS statistics would include
			// excluded material. ponytail: lexical ranking, add scoped BM25
			// only if measured retrieval quality warrants it.
			if query != "" {
				h.score = libraryScore(query, h.Heading, h.Text)
			}
			if observe != nil {
				observe(h)
			}
			out = append(out, h)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
		if query == "" && len(out) >= limit {
			break
		}
		slices.SortStableFunc(out, compareLibraryHits)
		if len(out) > limit {
			out = out[:limit]
		}
	}
	slices.SortStableFunc(out, compareLibraryHits)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func libraryScore(query, heading, text string) float64 {
	head, body := libraryPhrase(heading), libraryPhrase(text)
	score := 0.0
	matched := 0
	for _, term := range strings.Split(query, " OR ") {
		term = strings.Trim(term, `"`)
		weight := 1.0
		if strings.Contains(term, " ") {
			weight = 4 // Phrase match outranks scattered single-word matches.
		}
		inHeading, inText := strings.Contains(head, " "+term+" "), strings.Contains(body, " "+term+" ")
		if inHeading {
			score -= 2 * weight
		}
		if inText {
			score -= weight
		}
		if weight == 1 && (inHeading || inText) {
			matched++
		}
	}
	// Co-occurring query words (e.g. location and participants) beat isolated hits.
	return score - float64(matched*(matched-1))/2
}

func compareLibraryHits(a, b rankedLibraryHit) int {
	if a.score < b.score {
		return -1
	}
	if a.score > b.score {
		return 1
	}
	if a.row < b.row {
		return -1
	}
	if a.row > b.row {
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func eligibleLibraryEntries(entries []libraryEntry, before int) []libraryEntry {
	var out []libraryEntry
	superseded := librarySuperseded(entries, before)
	// Prefer verified original recordings and standalone summaries. Conflicts
	// remain visible in the catalog, not as corroborating evidence.
	priority := func(s libraryEntry) int {
		if s.Role == "transcript" && strings.HasSuffix(s.Material, ":cues") {
			return 0
		}
		if s.Role == "history" && filepath.Base(s.Path) == "Session Notes.md" {
			return 2
		}
		return 1
	}
	slices.SortStableFunc(entries, func(a, b libraryEntry) int { return priority(a) - priority(b) })
	seen := map[string]bool{}
	for _, s := range entries {
		if !libraryEligible(s.librarySource, before) || superseded[s.ID] {
			continue
		}
		if playedRole(s.Role) {
			key := fmt.Sprintf("%s:%d", s.Role, s.Number)
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, s)
	}
	return out
}

func libraryHitKey(h rankedLibraryHit) string { return fmt.Sprintf("%s:%d", h.ID, h.row) }

func libraryPhraseMatch(phrase, head, body string) int {
	weight := 0
	if strings.Contains(head, phrase) {
		weight += 2
	}
	if strings.Contains(body, phrase) {
		weight++
	}
	return weight
}

func (a *App) librarySearch(entries []libraryEntry, before int, queries []string) ([]libraryHit, error) {
	terms, phrases := librarySearchTerms(queries)
	for i := range phrases {
		phrases[i] = " " + phrases[i] + " "
	}
	if terms == "" {
		return nil, nil
	}
	entries = eligibleLibraryEntries(slices.Clone(entries), before)
	type phraseWinner struct {
		hit     rankedLibraryHit
		phrase  string
		weight  int
		matches int
	}
	winners := map[bool][]phraseWinner{false: make([]phraseWinner, len(phrases)), true: make([]phraseWinner, len(phrases))}
	var ranked []rankedLibraryHit
	for _, s := range entries {
		// Mandatory directives are included in full in the base context.
		if before > 0 && mandatoryLibrarySource(s) {
			continue
		}
		domain := winners[playedRole(s.Role)]
		// Observe eligible matches before the per-source top 12 trim. Keep only
		// one best exact match per phrase/domain, not every matching excerpt.
		hits, e := a.libraryRankedParts(s, terms, 12, func(h rankedLibraryHit) {
			head, body := libraryPhrase(h.Heading), libraryPhrase(h.Text)
			for i, phrase := range phrases {
				weight := libraryPhraseMatch(phrase, head, body)
				if weight > 0 {
					winner := &domain[i]
					winner.matches++
					if weight > winner.weight || weight == winner.weight && compareLibraryHits(h, winner.hit) < 0 {
						winner.hit, winner.phrase, winner.weight = h, phrase, weight
					}
				}
			}
		})
		if e != nil {
			return nil, e
		}
		// A query may name the reference rather than quote its prose.
		if len(hits) == 0 && libraryScore(terms, "", s.Name) < 0 {
			hits, e = a.libraryParts(s, "", 2)
			if e != nil {
				return nil, e
			}
		}
		ranked = append(ranked, hits...)
	}
	slices.SortStableFunc(ranked, compareLibraryHits)
	// Keep six ranked slots per domain, lending unused slots to the other.
	// Protect the top three global matches in each domain first; use the
	// other three for uncovered exact queries (rarest eligible matches first),
	// then fill by global score.
	var selected []rankedLibraryHit
	counts := map[bool]int{}
	seen := map[string]bool{}
	addRanked := func(h rankedLibraryHit, limit int) {
		history := playedRole(h.entry.Role)
		key := libraryHitKey(h)
		if len(selected) < 12 && counts[history] < limit && !seen[key] {
			selected = append(selected, h)
			seen[key] = true
			counts[history]++
		}
	}
	for _, h := range ranked {
		addRanked(h, 3)
	}
	for _, history := range []bool{false, true} {
		domain := winners[history]
		slices.SortStableFunc(domain, func(a, b phraseWinner) int { return a.matches - b.matches })
		for _, winner := range domain {
			if counts[history] >= 6 {
				break
			}
			if winner.weight == 0 || slices.ContainsFunc(selected, func(h rankedLibraryHit) bool {
				return playedRole(h.entry.Role) == history && libraryPhraseMatch(winner.phrase, libraryPhrase(h.Heading), libraryPhrase(h.Text)) > 0
			}) {
				continue
			}
			addRanked(winner.hit, 6)
		}
	}
	for _, h := range ranked {
		addRanked(h, 6)
	}
	for _, h := range ranked {
		addRanked(h, 12)
	}
	slices.SortStableFunc(selected, compareLibraryHits)
	var hits []libraryHit
	for _, h := range selected {
		hits = append(hits, h.libraryHit)
	}
	var extras []rankedLibraryHit
	extraCounts := map[bool]int{}
	addExtra := func(h rankedLibraryHit) {
		key := libraryHitKey(h)
		history := playedRole(h.entry.Role)
		if !seen[key] && extraCounts[history] < 24-len(selected) {
			seen[key] = true
			extras = append(extras, h)
			extraCounts[history]++
		}
	}
	// Cross-references can control interpretation, so collect them before neighbors.
	targets := map[string]bool{}
	for _, h := range selected {
		if targets[h.ID] {
			continue
		}
		targets[h.ID] = true
		for _, s := range entries {
			if extraCounts[playedRole(s.Role)] >= 24-len(selected) {
				continue
			}
			if (before > 0 && mandatoryLibrarySource(s)) || s.Target != h.ID || !slices.Contains([]string{"modifies", "converts", "supplements"}, s.Relation) {
				continue
			}
			controls, e := a.libraryParts(s, terms, 2)
			if e != nil {
				return nil, e
			}
			if len(controls) == 0 {
				controls, e = a.libraryParts(s, "", 1)
				if e != nil {
					return nil, e
				}
			}
			for _, c := range controls {
				addExtra(c)
			}
		}
	}
	for _, h := range selected {
		// Retrieve immediate neighbors in the same assigned section, never through
		// an excluded heading or across a material boundary.
		rows, e := a.db.Query(`SELECT rowid,locator,heading,page FROM library_parts WHERE material=? AND rowid BETWEEN ? AND ? AND rowid<>? AND text<>'' ORDER BY rowid`, h.entry.Material, h.row-1, h.row+1, h.row)
		if e != nil {
			return nil, e
		}
		var neighbors []rankedLibraryHit
		for rows.Next() {
			n := rankedLibraryHit{entry: h.entry, libraryHit: libraryHit{ID: h.ID, Name: h.Name, Revision: h.Revision}}
			if e = rows.Scan(&n.row, &n.Locator, &n.Heading, &n.Page); e != nil {
				rows.Close()
				return nil, e
			}
			if n.Heading == h.Heading && libraryHeadingAllowed(h.entry.librarySource, n.Heading) {
				neighbors = append(neighbors, n)
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
		for _, n := range neighbors {
			if e = a.db.QueryRow(`SELECT text FROM library_parts WHERE rowid=? AND material=?`, n.row, h.entry.Material).Scan(&n.Text); e != nil {
				return nil, e
			}
			addExtra(n)
		}
	}
	// Balance the complete budget too, lending any unused domain slots.
	var spill []libraryHit
	for _, h := range extras {
		history := playedRole(h.entry.Role)
		if counts[history] < 12 {
			hits = append(hits, h.libraryHit)
			counts[history]++
		} else {
			spill = append(spill, h.libraryHit)
		}
	}
	hits = append(hits, spill[:min(24-len(hits), len(spill))]...)
	return hits, nil
}

func libraryNote(s libraryEntry, h libraryHit) ContextNote {
	path := fmt.Sprintf("%s [id %s, revision %d; %s/%s", s.Name, s.ID, s.Revision, s.Role, s.Scope)
	if playedRole(s.Role) {
		path += fmt.Sprintf("; session %d", s.Number)
	}
	if s.Role == "history" {
		path += "; played summary, verify claims against original transcript"
	}
	if s.Relation != "" {
		path += "; " + s.Relation + " " + s.Target
	}
	path += "] " + h.Locator
	if h.Heading != "" {
		path += " — " + h.Heading
	}
	if h.Page > 0 {
		path += fmt.Sprintf(" (page %d)", h.Page)
	}
	return ContextNote{Path: path, Text: h.Text}
}

func libraryCorrectionKey(pin libraryPin) string {
	// Old memories were not verified against the cited cue text.
	keys := []string{"exact-cue-support-v1"}
	if pin.VaultControlsHash != "" {
		keys = append(keys, "vault-controls:"+pin.VaultControlsHash)
	}
	for _, s := range pin.Sources {
		if (mandatoryLibrarySource(s) || s.Relation == "supersedes" || s.Relation == "modifies") && libraryEligible(s.librarySource, pin.Number) {
			keys = append(keys, fmt.Sprintf("%s:%d", s.ID, s.Revision))
		}
	}
	slices.Sort(keys)
	return hash([]byte(strings.Join(keys, "\n")))
}

func (a *App) freezeResearch(r Run, data *RunData) error {
	campaign, e := a.researchCampaign(r, *data)
	if e != nil {
		return e
	}
	if len(data.Research) > 0 && string(data.Research) != "null" {
		_, e := a.resolveResearchPin(r, *data, campaign)
		return e
	}
	controls, _ := json.Marshal(append([]ContextNote(nil), data.CastContext...))
	pin := libraryPin{Campaign: campaign, Number: r.Number, VaultControlsHash: hash(controls)}
	if campaign != "" && r.Number > 0 {
		// Reconcile completed verified live runs (including old runs without an
		// index). Private test results are never written into live memory.
		runs, e := a.runs()
		if e != nil {
			return e
		}
		for _, prior := range runs {
			if prior.Private || prior.CampaignID != campaign || prior.Number >= r.Number || prior.Number <= 0 || (prior.Status != "completed" && !allAccepted(prior)) {
				continue
			}
			d, e := runData(prior)
			if e != nil {
				return e
			}
			if e = a.rememberSession(prior, d); e != nil {
				return e
			}
		}
		entries, e := libraryEntries(a.db, campaign)
		if e != nil {
			return e
		}
		pin.Sources = eligibleLibraryEntries(entries, r.Number)
	}
	if campaign != "" && r.Number > 0 {
		rows, e := a.db.Query(`SELECT run FROM library_memory WHERE campaign=? AND number>0 AND number<? ORDER BY number DESC,run`, campaign, r.Number)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				return e
			}
			pin.MemoryRuns = append(pin.MemoryRuns, id)
		}
		if e = rows.Err(); e != nil {
			return e
		}
	}
	data.Research, e = json.Marshal(pin)
	return e
}

func (a *App) resolveResearchPin(r Run, data RunData, campaign string) (libraryPin, error) {
	var pin libraryPin
	if e := json.Unmarshal(data.Research, &pin); e != nil {
		return pin, e
	}
	if string(data.Research) == "null" || pin.Campaign != campaign || pin.Number != r.Number {
		return pin, errors.New("Research pin does not match run")
	}
	if len(pin.Mandatory) != 0 {
		return pin, errors.New("Legacy unclassified controls: start a new research pin with manually assigned sources")
	}
	controls, _ := json.Marshal(append([]ContextNote(nil), data.CastContext...))
	if pin.VaultControlsHash != "" && pin.VaultControlsHash != hash(controls) {
		return pin, errors.New("Frozen vault controls changed")
	}
	if (campaign == "" || r.Number <= 0) && (len(pin.Sources) != 0 || len(pin.MemoryRuns) != 0) {
		return pin, errors.New("Invalid research pin cutoff")
	}
	// Resolve pinned assignments against the exact immutable DB revisions rather
	// than accepting client-supplied material IDs or policy.
	seen := map[string]bool{}
	for i, s := range pin.Sources {
		if s.Revision <= 0 || seen[s.ID] {
			return pin, errors.New("Invalid research revision")
		}
		seen[s.ID] = true
		actual, e := libraryRevision(a.db, campaign, s.ID, s.Revision)
		if e != nil {
			return pin, e
		}
		if actual.Material != s.Material || !libraryEligible(actual.librarySource, r.Number) {
			return pin, errors.New("Invalid research pin")
		}
		pin.Sources[i] = actual
	}
	// Reapply role, supersession and duplicate selection to resolved revisions.
	pin.Sources = eligibleLibraryEntries(pin.Sources, r.Number)
	seenRuns := map[string]bool{}
	for _, id := range pin.MemoryRuns {
		if seenRuns[id] {
			return pin, errors.New("Duplicate research memory pin")
		}
		seenRuns[id] = true
		var number int
		if e := a.db.QueryRow(`SELECT number FROM library_memory WHERE run=? AND campaign=? AND number>0 AND number<?`, id, campaign, r.Number).Scan(&number); e != nil {
			return pin, e
		}
	}
	return pin, nil
}

func (a *App) researchNotes(r Run, data RunData, queries []string) ([]ContextNote, error) {
	campaign, e := a.researchCampaign(r, data)
	if e != nil {
		return nil, e
	}
	pin, e := a.resolveResearchPin(r, data, campaign)
	if e != nil {
		return nil, e
	}
	if campaign == "" || r.Number <= 0 {
		return nil, nil
	}
	entries := pin.Sources
	if len(queries) > 0 {
		hits, e := a.librarySearch(entries, r.Number, queries)
		if e != nil {
			return nil, e
		}
		var notes []ContextNote
		byID := map[string]libraryEntry{}
		for _, s := range entries {
			byID[s.ID] = s
		}
		for _, h := range hits {
			notes = append(notes, libraryNote(byID[h.ID], h))
		}
		if terms := libraryTerms(queries); terms != "" {
			memory, e := a.libraryMemoryNotes(pin, terms)
			return append(notes, memory...), e
		}
		return notes, nil
	}
	var notes []ContextNote
	remaining := MaxContextBytes
	for _, s := range entries {
		if !mandatoryLibrarySource(s) {
			continue
		}
		hits, e := a.libraryParts(s, "", 100000) // libraryIndex bounds sections at 100000.
		if e != nil {
			return nil, e
		}
		if len(hits) == 0 {
			return nil, errors.New("No eligible mandatory source excerpts")
		}
		for _, h := range hits {
			note := libraryNote(s, h.libraryHit)
			remaining -= len(note.Path) + len(note.Text)
			if remaining < 0 {
				return nil, errors.New("Mandatory source context exceeds budget")
			}
			notes = append(notes, note)
		}
	}
	// Endings of the latest two sessions, with summary and original separately labelled.
	slices.SortStableFunc(entries, func(a, b libraryEntry) int { return b.Number - a.Number })
	recent := map[int]bool{}
	for _, s := range entries {
		if !playedRole(s.Role) || (!recent[s.Number] && len(recent) >= 2) {
			continue
		}
		recent[s.Number] = true
		hits, e := a.libraryParts(s, "", -3)
		if e != nil {
			return nil, e
		}
		for _, h := range hits {
			notes = append(notes, libraryNote(s, h.libraryHit))
		}
	}
	memory, e := a.libraryMemoryNotes(pin, "")
	return append(notes, memory...), e
}

// Latest three memory sessions are available without a search. Older leads
// require an actual match in a cited original cue, not the model's wording.
func (a *App) libraryMemoryNotes(pin libraryPin, terms string) ([]ContextNote, error) {
	var notes []ContextNote
	recent := map[int]bool{}
	seen := map[ContextNote]bool{}
	remaining := 24000 // ponytail: bounded lookup hints; measure before expanding.
	key := libraryCorrectionKey(pin)
	for _, id := range pin.MemoryRuns {
		var body []byte
		var number int
		var corrections string
		if e := a.db.QueryRow(`SELECT body,number,corrections FROM library_memory WHERE run=? AND campaign=? AND number>0 AND number<?`, id, pin.Campaign, pin.Number).Scan(&body, &number, &corrections); e != nil {
			return nil, e
		}
		if len(recent) < 3 {
			recent[number] = true
		}
		if recent[number] != (terms == "") {
			continue
		}
		var leads []libraryLead
		if e := json.Unmarshal(body, &leads); e != nil {
			return nil, e
		}
		verified, matched, failedRelevant := 0, recent[number], false
		for _, s := range pin.Sources {
			if s.Role != "transcript" || s.Number != number || s.Description != "Original frozen transcript excerpts from run "+id || !strings.HasSuffix(s.Material, ":cues") || strings.TrimSpace(s.Restricted) != "" {
				continue
			}
			for _, lead := range leads {
				if !validLibraryLead(lead) && !(lead.Lookup && lead.Text == "" && len(lead.Cues) > 0) {
					continue
				}
				var excerpts []ContextNote
				complete, supported, relevant := true, lead.Lookup, terms == ""
				for _, cue := range lead.Cues {
					var h libraryHit
					var row int64
					var start, end int
					e := a.db.QueryRow(`SELECT rowid,locator,heading,page,start,end FROM library_parts WHERE material=? AND CAST(start AS INTEGER)<=? AND CAST(end AS INTEGER)>=? LIMIT 1`, s.Material, cue, cue).Scan(&row, &h.Locator, &h.Heading, &h.Page, &start, &end)
					if errors.Is(e, sql.ErrNoRows) {
						complete = false
						continue
					}
					if e != nil {
						return nil, e
					}
					if !libraryHeadingAllowed(s.librarySource, h.Heading) {
						complete = false
						continue
					}
					if e = a.db.QueryRow(`SELECT text FROM library_parts WHERE rowid=? AND material=?`, row, s.Material).Scan(&h.Text); e != nil {
						return nil, e
					}
					cueText, original, ok := libraryCueExcerpt(h.Text, start, end, cue)
					if !ok {
						complete = false
						continue
					}
					supported = supported || libraryLeadSupported(lead.Text, cueText)
					if terms != "" && libraryScore(terms, "", original) < 0 {
						var hit int
						if e = a.db.QueryRow(`SELECT count(*) FROM library_parts WHERE rowid=? AND library_parts MATCH ?`, row, terms).Scan(&hit); e != nil {
							return nil, e
						}
						relevant = relevant || hit > 0
					}
					h.Text, h.Locator = libraryBoundExcerpt(original), fmt.Sprintf("%s; cue %d", h.Locator, cue)
					note := libraryNote(s, h)
					note.Path = "Private lookup hint — Provisional lead only (original dialogue; not independent evidence) — " + note.Path
					excerpts = append(excerpts, note)
				}
				matched = matched || relevant
				if !relevant {
					continue
				}
				if !complete || !supported || corrections != key {
					failedRelevant = true
					continue
				}
				verified++
				for _, note := range excerpts {
					if seen[note] {
						continue
					}
					if cost := len(note.Path) + len(note.Text); cost <= remaining {
						remaining -= cost
						seen[note] = true
						notes = append(notes, note)
					} else {
						failedRelevant = true
						break
					}
				}
			}
		}
		if matched && (corrections != key || failedRelevant || verified < len(leads) && terms == "") {
			notes = append(notes, ContextNote{Path: fmt.Sprintf("Provisional memory incomplete — session %d, run %s", number, id), Text: "Some provisional leads could not be verified against eligible original cues and current pinned corrections; do not infer missing facts."})
		}
	}
	return notes, nil
}

// Limit individual cues without cutting UTF-8 or silently implying completeness.
func libraryBoundExcerpt(text string) string {
	if len(text) <= 6000 {
		return text
	}
	end := 6000
	for text[end]&0xc0 == 0x80 {
		end--
	}
	return text[:end] + " [excerpt truncated]"
}

type libraryLead struct {
	Kind   string `json:"kind,omitempty"`
	Text   string `json:"text,omitempty"`
	Cues   []int  `json:"cues"`
	Lookup bool   `json:"lookup,omitempty"` // Original cue pointers only; no paraphrase retained.
}

func validLibraryLead(lead libraryLead) bool {
	return strings.TrimSpace(lead.Kind) != "" && len(lead.Kind) <= 128 && len(lead.Text) <= 6000 && len(libraryWords(lead.Text)) > 0 && len(lead.Cues) > 0
}

// ponytail: require contiguous quoted words, not a paraphrase or inference.
// A grounded quotation is still only a provisional lead, not proof of its meaning.
func libraryLeadSupported(text, excerpt string) bool {
	return len(libraryWords(text)) > 0 && strings.Contains(excerpt, text) && strings.Contains(libraryPhrase(excerpt), libraryPhrase(text))
}

func libraryGroundLead(lead libraryLead, cues []SourceCue) (libraryLead, bool) {
	if !validLibraryLead(lead) {
		return libraryLead{}, false
	}
	supported := false
	seen := map[int]bool{}
	for _, n := range lead.Cues {
		if n < 1 || n > len(cues) || seen[n] || strings.TrimSpace(cues[n-1].Text) == "" {
			return libraryLead{}, false
		}
		seen[n] = true
		supported = supported || libraryLeadSupported(lead.Text, cues[n-1].Text)
	}
	if !supported {
		return libraryLead{Cues: lead.Cues, Lookup: true}, true
	}
	return lead, true
}

var libraryCueMarker = regexp.MustCompile(`(?m)^\[(\d+) [^\s\]]+\] [^\n]*?: `)

// Recover only the cited cue from a frozen excerpt. Ambiguous or malformed
// markers (including marker-like text inside a cue) invalidate the lead.
func libraryCueText(excerpt string, start, end, cue int) (string, bool) {
	text, _, ok := libraryCueExcerpt(excerpt, start, end, cue)
	return text, ok
}

func libraryCueExcerpt(excerpt string, start, end, cue int) (string, string, bool) {
	markers := libraryCueMarker.FindAllStringSubmatchIndex(excerpt, -1)
	if len(markers) != end-start+1 || len(markers) == 0 || cue < start || cue > end {
		return "", "", false
	}
	for i, m := range markers {
		n, e := strconv.Atoi(excerpt[m[2]:m[3]])
		if e != nil || n != start+i {
			return "", "", false
		}
	}
	i := cue - start
	last := len(excerpt)
	if i+1 < len(markers) {
		last = markers[i+1][0]
	}
	return excerpt[markers[i][1]:last], excerpt[markers[i][0]:last], true
}

func (a *App) rememberSession(r Run, data RunData) error {
	// Private runs can read live history but may never contribute to it.
	if r.Private || r.Number <= 0 || !(r.Status == "completed" || allAccepted(r)) {
		return nil
	}
	campaign, e := a.researchCampaign(r, data)
	if e != nil || campaign == "" {
		return e
	}
	if data.SourceHash == "" {
		return nil
	} // legacy unverified archive
	// Idempotency includes the original transcript; a correction revision must
	// not make an old provisional lead valid again.
	var existing int
	e = a.db.QueryRow(`SELECT 1 FROM library_memory WHERE run=?`, r.ID).Scan(&existing)
	if e == nil {
		return nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	cues, e := a.cues(r)
	if e != nil {
		return nil
	} // unavailable historical archive: no derivative evidence
	if len(cues) == 0 {
		return nil
	}
	var leads []libraryLead
	if len(data.Memory) > 0 && string(data.Memory) != "null" && json.Unmarshal(data.Memory, &leads) != nil {
		return errors.New("Invalid provisional memory")
	}
	var valid []libraryLead
	for _, lead := range leads {
		if grounded, ok := libraryGroundLead(lead, cues); ok {
			valid = append(valid, grounded)
		}
	}
	// A lead is usable only under the exact, resolved correction revisions it consulted.
	key := ""
	if pin, err := a.resolveResearchPin(r, data, campaign); err == nil {
		key = libraryCorrectionKey(pin)
	}
	if key == "" {
		valid = nil
	}
	if len(valid) < len(leads) {
		// Preserve incompleteness without retaining unsupported model claims.
		valid = append(valid, libraryLead{})
	}
	body, e := json.Marshal(valid)
	if e != nil {
		return e
	}
	// Preserve original cue excerpts, not model-generated claims. Group adjacent
	// cues so a query retrieves usable context, with stable 1-based cue locators.
	var raw strings.Builder
	var parts []SourcePart
	for start := 0; start < len(cues); start += 12 {
		end := min(start+12, len(cues))
		var part strings.Builder
		for _, c := range cues[start:end] {
			fmt.Fprintf(&part, "[%d %s] %s: %s\n", c.Number, c.Start, c.Speaker, c.Text)
		}
		text := part.String()
		raw.WriteString(text)
		parts = append(parts, SourcePart{Locator: fmt.Sprintf("cues %d–%d", start+1, end), Heading: fmt.Sprintf("Played session %d", r.Number), Text: text, Start: start + 1, End: end})
	}
	name := fmt.Sprintf("Session %04d — verified recording.txt", r.Number)
	s := librarySource{ID: randomID(), Name: name, Revision: 1, Role: "transcript", Scope: "previous", Number: r.Number, Description: "Original frozen transcript excerpts from run " + r.ID, Parts: len(parts)}
	bytes := []byte(raw.String())
	digest := hash(bytes)
	material := digest + ":cues"
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	result, e := tx.Exec(`INSERT OR IGNORE INTO library_memory VALUES(?,?,?,?,?)`, r.ID, campaign, r.Number, key, body)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil || n == 0 {
		return e
	}
	if e = libraryIndex(tx, digest, material, bytes, parts); e != nil {
		return e
	}
	if e = libraryInsert(tx, campaign, libraryEntry{librarySource: s, Digest: digest, Material: material}); e != nil {
		return e
	}
	return tx.Commit()
}
