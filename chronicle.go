// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const chronicleName = "Campaign Summary So Far.md"
const defaultChronicleWords = 2000

// A nil snapshot identifies runs frozen before continuation was introduced.
// Hash is empty only if the target did not exist at admission.
type ChronicleBase struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Text string `json:"text"`
}

func chronicleFilename(name string) bool {
	name = strings.ToLower(name)
	canonical := strings.ToLower(chronicleName)
	return name == canonical || strings.HasSuffix(name, " "+canonical)
}

// Discover only direct campaign children; do not resolve symlinked parents or files.
func chroniclePath(root *os.Root, base string) (string, error) {
	path := filepath.Join(base, chronicleName)
	parent, _, err := releaseParent(root, path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	defer parent.Close()
	entries, err := fs.ReadDir(parent.FS(), ".")
	if err != nil {
		return "", err
	}
	found := false
	for _, entry := range entries {
		if !chronicleFilename(entry.Name()) {
			continue
		}
		if found || !entry.Type().IsRegular() {
			return "", errors.New("Ambiguous or unsafe campaign chronicle")
		}
		found, path = true, filepath.Join(base, entry.Name())
	}
	return path, nil
}

func checkChroniclePath(root *os.Root, plan ReleasePlan) error {
	if plan.ChroniclePath == "" {
		return nil
	}
	path, err := chroniclePath(root, filepath.Dir(plan.ChroniclePath))
	if err != nil || path != plan.ChroniclePath {
		return errors.New("Campaign chronicle target changed or is ambiguous")
	}
	return nil
}

func freezeChronicle(root *os.Root, base string) (*ChronicleBase, error) {
	path, err := chroniclePath(root, base)
	if err != nil {
		return nil, err
	}
	b, digest, err := snapshotReleaseFile(root, path)
	if err != nil {
		return nil, err
	}
	if _, err := sourceText(b); err != nil {
		return nil, err
	}
	if current, err := chroniclePath(root, base); err != nil || current != path || digest == "" && filepath.Base(path) != chronicleName {
		return nil, errors.New("Campaign chronicle path changed while freezing")
	}
	return &ChronicleBase{Path: path, Hash: digest, Text: string(b)}, nil
}

var chronicleMarker = regexp.MustCompile(`<!-- gm-chronicler:[0-9a-f]{64} -->`)

func visibleHistory(text string) string {
	return chronicleMarker.ReplaceAllString(strings.TrimPrefix(text, "\ufeff"), "")
}

func chronicleMode(data RunData, m *Models) (string, error) {
	if data.Chronicle == nil {
		return "", nil // frozen legacy edition, never a root chronicle update
	}
	if strings.TrimSpace(visibleHistory(data.Chronicle.Text)) != "" {
		return "continuation", nil
	}
	if strings.TrimSpace(visibleHistory(data.Aggregate)) == "" {
		return "initial", nil
	}
	if m != nil && m.InitializeChronicle {
		return "bootstrap", nil
	}
	return "", errors.New("Campaign chronicle missing for established history; omit this document or enable initialize_chronicle in models.toml for a new run")
}

// An unnumbered chronicle cannot be rewound reliably. If either frozen
// history identifies a current or later session, withhold its voice window.
func chronicleBeforeSession(data RunData, number int) bool {
	if number <= 0 {
		return false
	}
	for _, history := range []string{data.Aggregate, data.Chronicle.Text} {
		text, err := sourceText([]byte(history))
		if err != nil {
			return false
		}
		for _, line := range strings.Split(text, "\n") {
			h := historyHeading.FindStringSubmatch(line)
			if h == nil {
				continue
			}
			matches := teaserNumber.FindAllStringSubmatch(h[2], -1)
			if m := historyNumber.FindStringSubmatch(h[2]); m != nil {
				matches = append(matches, m)
			}
			for _, m := range matches {
				if n, err := strconv.Atoi(m[1]); err != nil || n >= number {
					return false
				}
			}
		}
	}
	return true
}

func chronicleParagraphs(text string) []string {
	var paragraphs, lines []string
	for _, line := range strings.Split(strings.ReplaceAll(visibleHistory(text), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		} else if len(lines) != 0 {
			paragraphs = append(paragraphs, strings.Join(lines, "\n"))
			lines = nil
		}
	}
	if len(lines) != 0 {
		paragraphs = append(paragraphs, strings.Join(lines, "\n"))
	}
	return paragraphs
}

func chronicleWords(text string) int {
	return len(bodyWord.FindAllStringIndex(text, -1))
}

// ponytail: capitalized Unicode words recurring in played text approximate names;
// add entity resolution only if real campaigns need it. No prep or extra model call.
func chronicleNames(text string, capitalized bool) map[string]bool {
	names := map[string]bool{}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		first, _ := utf8.DecodeRuneInString(word)
		key := strings.ToLower(word)
		if capitalized {
			if !unicode.IsUpper(first) || utf8.RuneCountInString(word) < 3 {
				continue
			}
			switch key {
			case "the", "and", "but", "they", "their", "then", "when", "after", "before", "during", "with", "from", "this", "that", "while", "later", "once", "meanwhile", "finally", "however", "upon", "session", "campaign":
				continue
			}
		}
		names[key] = true
	}
	return names
}

// Return a contiguous suffix of whole paragraphs and, if helpful, a few older
// complete paragraphs. Keep older matches separate so they cannot imply chronology.
func chronicleWindow(history, backbone string, limit int) (prior, relevant string) {
	paragraphs := chronicleParagraphs(history)
	counts := make([]int, len(paragraphs))
	for i, p := range paragraphs {
		counts[i] = chronicleWords(p)
	}
	start, total := len(paragraphs), 0
	for start > 0 && counts[start-1] <= limit-total {
		start--
		total += counts[start]
	}
	if start == len(paragraphs) {
		return "", "" // Never send stale matches without the latest paragraph.
	}
	if start == 0 {
		return strings.Join(paragraphs, "\n\n"), ""
	}
	wanted := chronicleNames(backbone, true)
	for _, p := range paragraphs[start:] {
		for name := range chronicleNames(p, false) {
			delete(wanted, name)
		}
	}
	// Reserve at most a fifth of the budget for older matches, never the newest
	// paragraph. Prefer recent matches and at most two paragraphs.
	olderLimit := min(400, limit/5)
	var older []string
	olderWords := 0
	for i := start - 1; i >= 0 && len(older) < 2 && len(wanted) > 0; i-- {
		words := counts[i]
		if words > olderLimit-olderWords || words > limit-olderWords-counts[len(paragraphs)-1] {
			continue
		}
		names := chronicleNames(paragraphs[i], true)
		found := false
		for name := range names {
			found = found || wanted[name]
		}
		if !found {
			continue
		}
		olderWords += words
		for total > limit-olderWords {
			total -= counts[start]
			start++
		}
		older = append(older, paragraphs[i])
		for name := range names {
			delete(wanted, name)
		}
	}
	slices.Reverse(older)
	return strings.Join(paragraphs[start:], "\n\n"), strings.Join(older, "\n\n")
}

// Render and publish the same assembled text. Do not normalize any frozen bytes.
func assembleChronicle(base, passage string) (string, error) {
	if strings.TrimSpace(passage) == "" || !utf8.ValidString(passage) || strings.ContainsRune(passage, 0) || chronicleMarker.MatchString(passage) {
		return "", errors.New("Invalid chronicle passage")
	}
	prior := strings.Join(chronicleParagraphs(base), "\n\n")
	candidate := strings.Join(chronicleParagraphs(passage), "\n\n")
	if prior != "" && strings.Contains("\n\n"+candidate+"\n\n", "\n\n"+prior+"\n\n") {
		return "", errors.New("Chronicle passage repeats frozen history")
	}
	if base == "" {
		return passage, nil
	}
	newline := "\n"
	if strings.Contains(base, "\r\n") {
		newline = "\r\n"
	}
	if !strings.HasSuffix(base, "\n") {
		base += newline
	}
	if !strings.HasSuffix(strings.ReplaceAll(base, "\r\n", "\n"), "\n\n") {
		base += newline
	}
	return base + passage, nil
}

func publicationText(r Run, d Document) (string, error) {
	if d.Kind != "campaign so far" {
		return d.Text, nil
	}
	data, err := runData(r)
	if err != nil {
		return "", err
	}
	if d.State == "omitted" {
		return "", errors.New("Chronicle omitted")
	}
	if data.Chronicle == nil {
		return visibleHistory(d.Text), nil
	}
	text, err := assembleChronicle(data.Chronicle.Text, d.Text)
	return visibleHistory(text), err
}

func chronicleBootstrapHistory(aggregate string, current int) string {
	return renderPriorPlayed(aggregate, current, true)
}

func chronicleInstructions(mode string) string {
	switch mode {
	case "continuation":
		return "Chronicle continuation: the prior chronicle is read-only accepted history (a recent paragraph suffix, possibly with separate older matches, or absent if the latest paragraph exceeds the context budget). The candidate is ONLY the new passage to append. The accepted full recap is the sole source of new facts; evidence, cues and private context are for verification and boundaries only. Use the prior chronicle as narrative voice and continuity context only, not evidence of new facts. Continue naturally from the prior ending and maintain its voice when supplied, resolve only threads changed this session, do not rewrite or repeat historical paragraphs, recap old arcs, or repeat endings. Do not imply the excerpt is the entire chronicle or infer no history from an empty excerpt. Review only the new passage, not omitted historical coverage."
	case "initial":
		return "First chronicle edition: there is no prior played history. Write only the new passage from the accepted full recap, the sole factual source. Do not invent an earlier history or add a second ending. Review only this passage."
	case "bootstrap":
		return `Explicit initial chronicle bootstrap: this is the initial campaign-wide edition, not a recap titled for one session. The title is supplied separately; the edition body has no title or session headings. The numbered sections in prior are the only source of historical events, in session order; the accepted full recap is the sole source of new facts. Keep earlier play distinct from the current session. For a fresh draft, write a compact field chronicle in a vivid, observant, dryly affectionate voice, roughly one paragraph per session as a guide, not a quota. Use the session labels to keep the order straight; write connected prose, not a numbered session index. Carry forward decisive choices, their consequences and unresolved conflicts instead of reciting encounters. Name actors when needed; never merge distinct people or infer item custody, transfers, destinations or outcomes. Let voice come from diction and observed choices, not invented narrator experiences, lore or dialogue. Review historical claims against the corresponding prior section without citing current dialogue; review current claims against the accepted full recap. Never import prep or future events. Continuation length targets do not apply.`
	default:
		return "Legacy standalone campaign edition: synthesize the played session aggregate (prior, when available) and accepted full recap chronologically into a standalone historical summary, not just this session's events. Retain major earlier arcs and unresolved threads, updating only outcomes supported by the accepted full recap, the sole source of new facts. Avoid duplication and invented events. Review the whole edition against these accepted sources; continuation length targets do not apply."
	}
}
