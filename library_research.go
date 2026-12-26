// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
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

func libraryWordBoundary(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }

func libraryWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), libraryWordBoundary)
}

func libraryPhrase(text string) string {
	var phrase strings.Builder
	phrase.WriteByte(' ')
	for word := range strings.FieldsFuncSeq(text, libraryWordBoundary) {
		if phrase.Len() > 1 {
			phrase.WriteByte(' ')
		}
		phrase.WriteString(strings.ToLower(word))
	}
	phrase.WriteByte(' ')
	return phrase.String()
}

const (
	// Analyst validation permits 64 queries of 256 bytes per response.
	// Leave room for Unicode case conversion and multiple analysis windows.
	maxLibraryTopicBytes = 512
	// ponytail: beyond 16 full windows keep a deterministic bounded set;
	// revisit the topic payload separately from lookup if this ceiling is hit.
	maxLibraryTopics = 1024
)

func libraryTopics(queries func(func(string) bool)) []string {
	seen := map[string]bool{}
	trim := func() []string {
		keys := slices.Sorted(maps.Keys(seen))
		if len(keys) > maxLibraryTopics {
			for _, key := range keys[maxLibraryTopics:] {
				delete(seen, key)
			}
			keys = keys[:maxLibraryTopics]
		}
		return keys
	}
	for q := range queries {
		var phrase strings.Builder
		valid := true
		for word := range strings.FieldsFuncSeq(q, libraryWordBoundary) {
			// Each input rune can yield at most four bytes, and no rune
			// disappears in case conversion. Bound allocation for one word.
			if len(word) > 4*maxLibraryTopicBytes {
				valid = false
				break
			}
			word = strings.ToLower(word)
			if phrase.Len() != 0 {
				phrase.WriteByte(' ')
			}
			if phrase.Len()+len(word) > maxLibraryTopicBytes {
				valid = false
				break
			}
			phrase.WriteString(word)
		}
		if valid && phrase.Len() > 0 {
			seen[phrase.String()] = true
		}
		// Keep the same lexically first distinct topics regardless of input
		// order, without retaining the entire input on pathological overflow.
		if len(seen) == 2*maxLibraryTopics {
			trim()
		}
	}
	return trim()
}

// The selector and chronicle callers use only the second return value.
// Keep their 128-byte phrase rule separate from library retrieval.
func librarySearchTerms(queries []string) (string, []string) {
	var phrases []string
	seen := map[string]bool{}
	for _, q := range queries {
		phrase := strings.Join(libraryWords(q), " ")
		if phrase != "" && len(phrase) <= 128 && !seen[phrase] {
			seen[phrase] = true
			phrases = append(phrases, phrase)
		}
	}
	return "", phrases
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
	entry libraryEntry
}

func (a *App) libraryAllowedRows(s libraryEntry) ([]int64, error) {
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
	return allowed, nil
}

func (a *App) visitLibraryRows(s libraryEntry, allowed []int64, visit func(rankedLibraryHit)) error {
	for chunk := range slices.Chunk(allowed, 500) {
		ids := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := a.db.Query(`SELECT rowid,locator,heading,text,page FROM library_parts WHERE rowid IN (`+ids+`) ORDER BY rowid`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			h := rankedLibraryHit{entry: s, libraryHit: libraryHit{ID: s.ID, Name: s.Name, Revision: s.Revision}}
			if err = rows.Scan(&h.row, &h.Locator, &h.Heading, &h.Text, &h.Page); err != nil {
				break
			}
			visit(h)
		}
		err = errors.Join(err, rows.Err(), rows.Close())
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *App) libraryParts(s libraryEntry, query string, limit int) ([]rankedLibraryHit, error) {
	if limit == 0 {
		return nil, nil
	}
	if query != "" {
		matcher := newLibraryMatcher(libraryTopics(slices.Values([]string{query})))
		if len(matcher.topics) == 0 {
			return nil, nil
		}
		ranked, _, err := a.rankLibraryTopics([]libraryEntry{s}, matcher, max(0, limit), false)
		if err != nil {
			return nil, err
		}
		return a.loadLibraryRanks([]libraryEntry{s}, ranked)
	}
	allowed, err := a.libraryAllowedRows(s)
	if err != nil {
		return nil, err
	}
	if limit < 0 {
		allowed = allowed[max(0, len(allowed)+limit):]
	} else {
		allowed = allowed[:min(limit, len(allowed))]
	}
	var out []rankedLibraryHit
	err = a.visitLibraryRows(s, allowed, func(h rankedLibraryHit) { out = append(out, h) })
	return out, err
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
	slices.SortFunc(entries, func(a, b libraryEntry) int {
		if diff := priority(a) - priority(b); diff != 0 {
			return diff
		}
		return strings.Compare(a.ID, b.ID)
	})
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

const (
	libraryExact = iota
	libraryComplete
	libraryPartial
	libraryNameMatch
	libraryPrimaryLimit = 12
)

// The word-to-topic map lets each allowed passage contribute to independent
// topic ranks in one scan. Only rows that match every word need a phrase check.
type libraryMatcher struct {
	topics []string
	words  map[string][]int
	needed []int
}

func newLibraryMatcher(topics []string) libraryMatcher {
	m := libraryMatcher{topics: topics, words: map[string][]int{}, needed: make([]int, len(topics))}
	for i, topic := range topics {
		for _, word := range slices.Compact(slices.Sorted(strings.FieldsSeq(topic))) {
			m.words[word] = append(m.words[word], i)
			m.needed[i]++
		}
	}
	return m
}

// Keep a bounded set of row references, never a set of corpus text per topic.
type libraryTopicRank struct {
	row             int64
	source, quality int
	bare            int
	coalesced       bool
	score           float64
}

type libraryCandidate struct {
	libraryTopicRank
	topic, depth    int
	distinctiveness float64
}

func compareTopicRanks(a, b libraryTopicRank) int {
	return cmp.Or(cmp.Compare(a.quality, b.quality), cmp.Compare(a.bare, b.bare), cmp.Compare(b.score, a.score),
		cmp.Compare(a.row, b.row), cmp.Compare(a.source, b.source))
}

func keepLibraryRank(best []libraryTopicRank, rank libraryTopicRank, limit int) []libraryTopicRank {
	if len(best) == limit && compareTopicRanks(rank, best[limit-1]) >= 0 {
		return best
	}
	// The same row may be nominated by several terms or assigned by aliases.
	for i, other := range best {
		if other.row == rank.row {
			if compareTopicRanks(rank, other) >= 0 {
				return best
			}
			best = slices.Delete(best, i, i+1)
			break
		}
	}
	at, _ := slices.BinarySearchFunc(best, rank, compareTopicRanks)
	if len(best) == limit {
		best = best[:limit-1]
	}
	return slices.Insert(best, at, rank)
}

func (a *App) rankLibraryTopics(entries []libraryEntry, m libraryMatcher, limit int, nameFallback bool) ([]libraryCandidate, []libraryCandidate, error) {
	if limit == 0 {
		return nil, nil, nil
	}
	type termRanks struct {
		df   int
		best []libraryTopicRank
	}
	type domainRanks struct {
		docs   int
		seen   map[int64]bool // only for shared material
		terms  map[string]*termRanks
		topics [][]libraryTopicRank
		solo   map[int]libraryTopicRank
	}
	var domains [2]domainRanks
	var materials [2]map[string]int
	for i := range domains {
		domains[i] = domainRanks{seen: map[int64]bool{}, terms: map[string]*termRanks{}, topics: make([][]libraryTopicRank, len(m.topics)), solo: map[int]libraryTopicRank{}}
		materials[i] = map[string]int{}
	}
	for _, s := range entries {
		materials[libraryDomain(s)][s.Material]++
	}
	type occurrences struct{ total, body int }
	terms := map[string]occurrences{}
	counts := make([]int, len(m.topics))
	bodyMatches := make([]int, len(m.topics))
	scores := make([]float64, len(m.topics))
	var touched []int
	var multi []libraryCandidate
	for source, s := range entries {
		allowed, err := a.libraryAllowedRows(s)
		if err != nil {
			return nil, nil, err
		}
		d := libraryDomain(s)
		domain := &domains[d]
		shared := materials[d][s.Material] > 1
		matched := make([]bool, len(m.topics))
		err = a.visitLibraryRows(s, allowed, func(h rankedLibraryHit) {
			first := !shared || !domain.seen[h.row]
			if shared {
				domain.seen[h.row] = true
			}
			if first {
				domain.docs++
			}
			bodyWords := 0
			for i, text := range []string{h.Heading, h.Text} {
				for word := range strings.FieldsFuncSeq(text, libraryWordBoundary) {
					bodyWords += i
					word = strings.ToLower(word)
					if len(m.words[word]) > 0 {
						n := terms[word]
						n.total++
						n.body += i
						terms[word] = n
					}
				}
			}
			// Visit matched words in deterministic order for floating-point sums.
			for _, word := range slices.Sorted(maps.Keys(terms)) {
				n := terms[word]
				t := domain.terms[word]
				if t == nil {
					t = &termRanks{}
					domain.terms[word] = t
				}
				if first {
					t.df++
				}
				// Saturate repetition without rewarding the shortest row.
				tf := float64(n.total) / (1 + float64(n.total))
				t.best = keepLibraryRank(t.best, libraryTopicRank{row: h.row, source: source, quality: libraryPartial, score: tf}, limit)
				for _, topic := range m.words[word] {
					if counts[topic] == 0 {
						touched = append(touched, topic)
					}
					counts[topic]++
					bodyMatches[topic] += n.body
					scores[topic] += tf
				}
			}
			var head, body string
			for _, topic := range touched {
				if counts[topic] == m.needed[topic] {
					phrase := m.topics[topic]
					quality := libraryExact
					multiword := strings.Contains(phrase, " ")
					if multiword {
						if head == "" {
							head, body = libraryPhrase(h.Heading), libraryPhrase(h.Text)
						}
						literal := " " + phrase + " "
						if !strings.Contains(head, literal) && !strings.Contains(body, literal) {
							quality = libraryComplete
							if m.needed[topic] == 1 {
								quality = libraryPartial // One word is not a repeated phrase.
							}
						}
					}
					if quality <= libraryComplete {
						rank := libraryTopicRank{row: h.row, source: source, quality: quality, score: scores[topic]}
						if bodyWords == bodyMatches[topic] {
							rank.bare = 1 // A label alone offers no surrounding text.
						}
						if multiword && len(m.topics) > 1 {
							multi = append(multi, libraryCandidate{libraryTopicRank: rank, topic: topic})
						} else {
							domain.topics[topic] = keepLibraryRank(domain.topics[topic], rank, limit)
						}
					}
				}
				counts[topic], bodyMatches[topic], scores[topic] = 0, 0, 0
				matched[topic] = true
			}
			for _, h := range multi {
				rank := h.libraryTopicRank
				rank.coalesced = len(multi) > 1
				domain.topics[h.topic] = keepLibraryRank(domain.topics[h.topic], rank, limit)
				if !rank.coalesced {
					// Keep one standalone full match outside the regular shortlist:
					// repeated shared hits can saturate it. Prefer context over a bare label.
					best, ok := domain.solo[h.topic]
					if !ok || cmp.Or(cmp.Compare(rank.bare, best.bare), compareTopicRanks(rank, best)) < 0 {
						domain.solo[h.topic] = rank
					}
				}
			}
			clear(terms)
			touched = touched[:0]
			multi = multi[:0]
		})
		if err != nil {
			return nil, nil, err
		}
		if nameFallback {
			for _, word := range libraryWords(s.Name) {
				for _, topic := range m.words[word] {
					if !matched[topic] {
						for _, row := range allowed[:min(2, len(allowed))] {
							rank := libraryTopicRank{row: row, source: source, quality: libraryNameMatch}
							domain.topics[topic] = keepLibraryRank(domain.topics[topic], rank, limit)
						}
						matched[topic] = true
					}
				}
			}
		}
	}
	var ranked, alternatives []libraryCandidate
	for _, domain := range domains {
		distinctiveness := make([]float64, len(m.topics))
		for _, word := range slices.Sorted(maps.Keys(domain.terms)) {
			t := domain.terms[word]
			idf := math.Log1p((float64(domain.docs-t.df) + .5) / (float64(t.df) + .5))
			for _, topic := range m.words[word] {
				distinctiveness[topic] += idf
				// ponytail: use the strongest weighted term for partial matches.
				// Shared term shortlists avoid keeping every matching row until DF is known.
				for _, rank := range t.best {
					rank.score *= idf
					domain.topics[topic] = keepLibraryRank(domain.topics[topic], rank, limit)
				}
			}
		}
		for topic, best := range domain.topics {
			if rank, ok := domain.solo[topic]; ok {
				alternatives = append(alternatives, libraryCandidate{rank, topic, 0, distinctiveness[topic]})
			}
			for depth, rank := range best {
				weight := distinctiveness[topic]
				if rank.quality > libraryComplete {
					weight = rank.score
				}
				ranked = append(ranked, libraryCandidate{rank, topic, depth, weight})
			}
		}
	}
	// Keep match quality for ranked fill and use only in-domain rarity for topic ties.
	compare := func(a, b libraryCandidate) int {
		return cmp.Or(cmp.Compare(a.quality, b.quality), cmp.Compare(a.depth, b.depth),
			cmp.Compare(b.distinctiveness, a.distinctiveness), cmp.Compare(a.topic, b.topic), compareTopicRanks(a.libraryTopicRank, b.libraryTopicRank))
	}
	slices.SortFunc(ranked, compare)
	slices.SortFunc(alternatives, func(a, b libraryCandidate) int {
		return cmp.Or(cmp.Compare(a.bare, b.bare), compare(a, b))
	})
	return ranked, alternatives, nil
}

func libraryDomain(s libraryEntry) int {
	if playedRole(s.Role) {
		return 1
	}
	return 0
}

func (a *App) loadLibraryRanks(entries []libraryEntry, ranks []libraryCandidate) ([]rankedLibraryHit, error) {
	var out []rankedLibraryHit
	for _, rank := range ranks {
		err := a.visitLibraryRows(entries[rank.source], []int64{rank.row}, func(h rankedLibraryHit) { out = append(out, h) })
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *App) librarySearch(entries []libraryEntry, before int, queries []string) ([]libraryHit, error) {
	return a.searchLibraryTopics(entries, before, newLibraryMatcher(libraryTopics(slices.Values(queries))))
}

func (a *App) searchLibraryTopics(entries []libraryEntry, before int, matcher libraryMatcher) ([]libraryHit, error) {
	if len(matcher.topics) == 0 {
		return nil, nil
	}
	entries = eligibleLibraryEntries(slices.Clone(entries), before)
	entries = slices.DeleteFunc(entries, func(s libraryEntry) bool { return before > 0 && mandatoryLibrarySource(s) })
	ranked, alternatives, err := a.rankLibraryTopics(entries, matcher, libraryPrimaryLimit, true)
	if err != nil {
		return nil, err
	}
	rankKey := func(h libraryCandidate) [2]int64 {
		return [2]int64{int64(libraryDomain(entries[h.source])), h.row}
	}
	// Coverage is shared by all retained exact/complete topics on a picked row.
	coverage := map[[2]int64][]libraryCandidate{}
	for _, h := range ranked {
		if h.quality <= libraryComplete {
			key := rankKey(h)
			coverage[key] = append(coverage[key], h)
		}
	}
	cover := func(unordered bool, seen map[[2]int64]bool, take func(libraryCandidate)) {
		covered := map[[2]int]bool{}
		mark := func(key [2]int64) {
			for _, h := range coverage[key] {
				if unordered || h.quality == libraryExact {
					covered[[2]int{int(key[0]), h.topic}] = true
				}
			}
		}
		for key := range seen {
			mark(key)
		}
		for _, h := range ranked {
			if h.quality > libraryComplete || !unordered && h.quality == libraryComplete {
				continue
			}
			key := rankKey(h)
			if !covered[[2]int{int(key[0]), h.topic}] {
				take(h)
				if seen[key] {
					mark(key)
				}
			}
		}
	}
	// Canonicalize the retained topic sets independently of match quality and depth.
	for _, topics := range coverage {
		slices.SortFunc(topics, func(a, b libraryCandidate) int { return cmp.Compare(a.topic, b.topic) })
	}
	sameTopics := func(a, b []libraryCandidate) bool {
		return slices.EqualFunc(a, b, func(a, b libraryCandidate) bool { return a.topic == b.topic })
	}
	keepAlternatives := func(seen map[[2]int64]bool, take func(libraryCandidate)) {
		type evidence struct {
			shared                []libraryCandidate
			varied, solo, context bool
		}
		byTopic := map[[2]int]evidence{}
		mark := func(key [2]int64) {
			topics := coverage[key]
			for _, h := range topics {
				topic := [2]int{int(key[0]), h.topic}
				e := byTopic[topic]
				if h.coalesced {
					if e.shared == nil {
						e.shared = topics
					} else {
						e.varied = e.varied || !sameTopics(e.shared, topics)
					}
				} else {
					e.solo = true
					e.context = e.context || h.bare == 0
				}
				byTopic[topic] = e
			}
		}
		for key := range seen {
			mark(key)
		}
		keepSolo := func(bare int) {
			for _, h := range alternatives {
				if h.bare != bare {
					continue
				}
				key := rankKey(h)
				topic := [2]int{int(key[0]), h.topic}
				e := byTopic[topic]
				if e.shared == nil || e.context || bare != 0 && (e.solo || e.varied) {
					continue
				}
				if !seen[key] {
					take(h)
				}
				if bare == 0 && seen[key] {
					e.context = true
					byTopic[topic] = e
				}
			}
		}
		// Prefer standalone context, then a different retained topic set, then labels.
		keepSolo(0)
		for _, h := range ranked {
			if !h.coalesced || h.bare != 0 {
				continue
			}
			key := rankKey(h)
			e := byTopic[[2]int{int(key[0]), h.topic}]
			if e.shared != nil && !e.context && !e.varied && !seen[key] && !sameTopics(e.shared, coverage[key]) {
				take(h)
				if seen[key] {
					mark(key)
				}
			}
		}
		keepSolo(1)
	}
	selectRanks := func(unordered bool) ([]libraryCandidate, [2]int) {
		var selected []libraryCandidate
		var counts [2]int
		seen := map[[2]int64]bool{}
		for _, limit := range []int{6, libraryPrimaryLimit} {
			take := func(h libraryCandidate) {
				key := rankKey(h)
				domain := key[0]
				if counts[domain] < limit && len(selected) < libraryPrimaryLimit && !seen[key] {
					seen[key] = true
					counts[domain]++
					selected = append(selected, h)
				}
			}
			cover(unordered, seen, take)
			if unordered {
				keepAlternatives(seen, take)
			}
			for _, h := range ranked {
				if unordered || h.quality != libraryComplete {
					take(h)
				}
			}
		}
		return selected, counts
	}
	primary, byDomain := selectRanks(true)
	selected, err := a.loadLibraryRanks(entries, primary)
	if err != nil {
		return nil, err
	}
	counts := map[bool]int{false: byDomain[0], true: byDomain[1]}
	seen := map[[2]int64]bool{}
	for _, h := range selected {
		seen[[2]int64{int64(libraryDomain(h.entry)), h.row}] = true
	}
	var hits []libraryHit
	for _, h := range selected {
		hits = append(hits, h.libraryHit)
	}
	var extras []rankedLibraryHit
	extraCounts := map[bool]int{}
	addExtra := func(h rankedLibraryHit) {
		key := [2]int64{int64(libraryDomain(h.entry)), h.row}
		history := playedRole(h.entry.Role)
		if !seen[key] && extraCounts[history] < 24-len(selected) {
			seen[key] = true
			extras = append(extras, h)
			extraCounts[history]++
		}
	}
	// Cross-references can control interpretation, so collect them first.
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
			source := []libraryEntry{s}
			ranks, _, e := a.rankLibraryTopics(source, matcher, 2, false)
			if e != nil {
				return nil, e
			}
			var best []libraryCandidate
			used := map[int64]bool{}
			for _, rank := range ranks {
				if !used[rank.row] {
					best = append(best, rank)
					used[rank.row] = true
				}
				if len(best) == 2 {
					break
				}
			}
			controls, e := a.loadLibraryRanks(source, best)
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
	var extraErr error
	addRank := func(rank libraryCandidate) {
		if extraErr != nil || seen[rankKey(rank)] || extraCounts[playedRole(entries[rank.source].Role)] >= 24-len(selected) {
			return
		}
		var rows []rankedLibraryHit
		rows, extraErr = a.loadLibraryRanks(entries, []libraryCandidate{rank})
		for _, h := range rows {
			addExtra(h)
		}
	}
	cover(true, seen, addRank)
	if slices.ContainsFunc(primary, func(h libraryCandidate) bool { return h.quality == libraryComplete }) {
		baseline, _ := selectRanks(false)
		for _, rank := range baseline {
			addRank(rank)
		}
	}
	keepAlternatives(seen, addRank)
	if extraErr != nil {
		return nil, extraErr
	}
	for _, h := range selected {
		if extraCounts[playedRole(h.entry.Role)] >= 24-len(selected) {
			continue
		}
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

func (a *App) pinnedResearch(r Run, data RunData) (libraryPin, error) {
	campaign, err := a.researchCampaign(r, data)
	if err != nil {
		return libraryPin{}, err
	}
	return a.resolveResearchPin(r, data, campaign)
}

func (a *App) researchNotes(r Run, data RunData, queries []string) ([]ContextNote, error) {
	pin, err := a.pinnedResearch(r, data)
	if err != nil {
		return nil, err
	}
	if len(queries) > 0 {
		return a.rankedResearchNotes(pin, queries)
	}
	return a.baseResearchNotes(pin)
}

func (a *App) rankedResearchNotes(pin libraryPin, queries []string) ([]ContextNote, error) {
	topics := libraryTopics(slices.Values(queries))
	if len(topics) == 0 {
		return nil, nil
	}
	hits, err := a.searchLibraryTopics(pin.Sources, pin.Number, newLibraryMatcher(topics))
	if err != nil {
		return nil, err
	}
	var notes []ContextNote
	byID := map[string]libraryEntry{}
	for _, s := range pin.Sources {
		byID[s.ID] = s
	}
	for _, h := range hits {
		notes = append(notes, libraryNote(byID[h.ID], h))
	}
	memory, err := a.libraryMemoryNotes(pin, strings.Join(topics, "\n"), false)
	return append(notes, memory...), err
}

func (a *App) baseResearchNotes(pin libraryPin) ([]ContextNote, error) {
	entries := slices.Clone(pin.Sources)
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
	memory, e := a.libraryMemoryNotes(pin, "", false)
	return append(notes, memory...), e
}

// Lexical lookups require a literal match in an older cited cue. Semantic
// lookups instead offer a bounded set of verified older cues to the analyst.
func (a *App) libraryMemoryNotes(pin libraryPin, topics string, semantic bool) ([]ContextNote, error) {
	words := map[string]bool{}
	for word := range strings.FieldsSeq(topics) {
		words[word] = true
	}
	var notes []ContextNote
	recent := map[int]bool{}
	seen := map[ContextNote]bool{}
	remaining := 24000 // ponytail: bounded lookup hints; measure before expanding.
	key := libraryCorrectionKey(pin)
	for i, id := range pin.MemoryRuns {
		if semantic && (i >= 12 || len(notes) >= 12 || remaining <= 0) {
			break
		}
		var body []byte
		var number int
		var corrections string
		if e := a.db.QueryRow(`SELECT body,number,corrections FROM library_memory WHERE run=? AND campaign=? AND number>0 AND number<?`, id, pin.Campaign, pin.Number).Scan(&body, &number, &corrections); e != nil {
			return nil, e
		}
		if len(recent) < 3 {
			recent[number] = true
		}
		if semantic && (recent[number] || corrections != key) || !semantic && recent[number] != (topics == "") {
			continue
		}
		var leads []libraryLead
		if e := json.Unmarshal(body, &leads); e != nil {
			return nil, e
		}
		verified, matched, failedRelevant := 0, recent[number], false
		first := len(notes)
		for _, s := range pin.Sources {
			if s.Role != "transcript" || s.Number != number || s.Description != "Original frozen transcript excerpts from run "+id || !strings.HasSuffix(s.Material, ":cues") || strings.TrimSpace(s.Restricted) != "" {
				continue
			}
			for i, lead := range leads {
				if semantic && (i >= 12 || len(notes)-first >= 4 || len(notes) >= 12) {
					break
				}
				if semantic && len(lead.Cues) > 12 || !validLibraryCueIDs(lead.Cues) || !validLibraryLead(lead) && !(lead.Lookup && lead.Text == "") {
					continue
				}
				var excerpts []ContextNote
				complete, supported, relevant := true, lead.Lookup, topics == ""
				for _, cue := range lead.Cues {
					var h libraryHit
					var row int64
					var start, end int
					e := a.db.QueryRow(`SELECT rowid,locator,heading,page,start,end FROM library_parts WHERE material=? AND CAST(start AS INTEGER)<=? AND CAST(end AS INTEGER)>=? ORDER BY rowid LIMIT 1`, s.Material, cue, cue).Scan(&row, &h.Locator, &h.Heading, &h.Page, &start, &end)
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
					relevant = relevant || slices.ContainsFunc(libraryWords(original), func(word string) bool { return words[word] })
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
					if semantic && (len(notes)-first >= 4 || len(notes) >= 12) {
						break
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
		if !semantic && matched && (corrections != key || failedRelevant || verified < len(leads) && topics == "") {
			notes = append(notes, ContextNote{Path: fmt.Sprintf("Provisional memory incomplete — session %d, run %s", number, id), Text: "Some provisional leads could not be verified against eligible original cues and current pinned corrections; do not infer missing facts."})
		}
	}
	return notes, nil
}

// Limit individual cues without cutting UTF-8 or silently implying completeness.
func libraryBoundExcerpt(text string) string {
	const limit, suffix = 6000, " [excerpt truncated]"
	if len(text) <= limit {
		return text
	}
	end := limit - len(suffix)
	for text[end]&0xc0 == 0x80 {
		end--
	}
	return text[:end] + suffix
}

type libraryLead struct {
	Kind   string `json:"kind,omitempty"`
	Text   string `json:"text,omitempty"`
	Cues   []int  `json:"cues"`
	Lookup bool   `json:"lookup,omitempty"` // Original cue pointers only; no paraphrase retained.
}

func validLibraryLead(lead libraryLead) bool {
	return strings.TrimSpace(lead.Kind) != "" && len(lead.Kind) <= 128 && len(lead.Text) <= 6000 && len(libraryWords(lead.Text)) > 0
}

func validLibraryCueIDs(cues []int) bool {
	seen := map[int]bool{}
	for _, id := range cues {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(cues) > 0
}

// ponytail: require contiguous quoted words, not a paraphrase or inference.
// A grounded quotation is still only a provisional lead, not proof of its meaning.
func libraryLeadSupported(text, excerpt string) bool {
	return len(libraryWords(text)) > 0 && strings.Contains(excerpt, text) && strings.Contains(libraryPhrase(excerpt), libraryPhrase(text))
}

func libraryGroundLead(lead libraryLead, cues []SourceCue) (libraryLead, bool) {
	if !validLibraryCueIDs(lead.Cues) || !validLibraryLead(lead) && !(lead.Lookup && lead.Text == "") {
		return libraryLead{}, false
	}
	supported := false
	for _, n := range lead.Cues {
		if n > len(cues) || cues[n-1].Number != n || cues[n-1].Recap || strings.TrimSpace(cues[n-1].Text) == "" {
			return libraryLead{}, false
		}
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
