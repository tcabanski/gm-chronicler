// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var paragraphBreak = regexp.MustCompile(`\n[ \t\r]*\n`)
var passageBreak = regexp.MustCompile(`^[ \t]*[\r\n]|\n[ \t\r]*\n|[\r\n][ \t]*$`)

// rejectedEdit describes only fixed local validation failures of completed edits.
type rejectedEdit string

func (r rejectedEdit) Error() string { return string(r) }

// Accept a complete outer JSON fence, never prose or embedded JSON.
func editJSON(response string) string {
	response = strings.TrimSpace(response)
	if line, rest, ok := strings.Cut(response, "\n"); ok && (strings.EqualFold(strings.TrimSpace(line), "```json") || strings.TrimSpace(line) == "```") {
		if end := strings.LastIndex(rest, "\n"); end >= 0 && strings.TrimSpace(rest[end+1:]) == "```" {
			return strings.TrimSpace(rest[:end])
		}
	}
	return response
}

// Called only on syntactically valid JSON. encoding/json replaces unpaired
// UTF-16 surrogates with U+FFFD; reject instead of silently changing an edit.
func pairedJSONSurrogates(text string) bool {
	for i := strings.IndexByte(text, '\\'); i >= 0; i = strings.IndexByte(text, '\\') {
		if text[i+1] != 'u' {
			text = text[i+2:]
			continue
		}
		r, _ := strconv.ParseUint(text[i+2:i+6], 16, 16)
		text = text[i+6:]
		if r >= 0xdc00 && r <= 0xdfff {
			return false
		}
		if r >= 0xd800 && r <= 0xdbff {
			if !strings.HasPrefix(text, `\u`) {
				return false
			}
			low, _ := strconv.ParseUint(text[2:6], 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return false
			}
			text = text[6:]
		}
	}
	return true
}

func applyEdits(original, response string, maxBytes int64, compression ...bool) (string, error) {
	return applyWriterEdits(original, response, maxBytes, len(compression) != 0 && compression[0], false)
}

type limerickStanza struct {
	Stanza int      `json:"stanza"`
	Lines  []string `json:"lines"`
}

type limerickStanzaSpan struct {
	start, end int
}

// Parse the original bytes without normalizing separators or line endings.
func parseLimerickStanzas(original string) ([]limerickStanza, []limerickStanzaSpan, error) {
	if !utf8.ValidString(original) {
		return nil, nil, rejectedEdit("invalid original draft encoding")
	}
	if !plainLimerick(original) {
		return nil, nil, rejectedEdit("invalid limerick original format")
	}
	var stanzas []limerickStanza
	var spans []limerickStanzaSpan
	var lines []string
	var starts, ends []int
	flush := func() error {
		if len(lines) == 0 {
			return nil
		}
		if len(lines) != 5 {
			return rejectedEdit("invalid limerick original format")
		}
		stanzas = append(stanzas, limerickStanza{Stanza: len(stanzas) + 1, Lines: append([]string(nil), lines...)})
		spans = append(spans, limerickStanzaSpan{starts[0], ends[4]})
		lines, starts, ends = nil, nil, nil
		return nil
	}
	for offset := 0; offset < len(original); {
		lineStart := offset
		newline := strings.IndexByte(original[offset:], '\n')
		lineEnd, next := len(original), len(original)
		if newline >= 0 {
			lineEnd = offset + newline
			next = lineEnd + 1
			if lineEnd > lineStart && original[lineEnd-1] == '\r' {
				lineEnd--
			}
		}
		line := original[lineStart:lineEnd]
		if strings.TrimSpace(line) == "" {
			if err := flush(); err != nil {
				return nil, nil, err
			}
		} else {
			lines = append(lines, line)
			starts, ends = append(starts, lineStart), append(ends, lineEnd)
		}
		offset = next
	}
	if err := flush(); err != nil {
		return nil, nil, err
	}
	if len(stanzas) == 0 {
		return nil, nil, rejectedEdit("invalid limerick original format")
	}
	return stanzas, spans, nil
}

func plainLimerickEditLine(line string) bool {
	if strings.TrimSpace(line) == "" || strings.ContainsAny(line, "\r\n") {
		return false
	}
	if strings.ContainsFunc(line, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) {
		return false
	}
	return proseLine(line)
}

func joinLimerickLines(lines []string, lineEndings func(string) string) string {
	return lineEndings(strings.Join(lines, "\n"))
}

func applyLimerickEdits(original, text string, maxBytes int64) (string, error) {
	var patch struct {
		Edits []struct {
			Stanza *int      `json:"stanza"`
			Lines  *[]string `json:"lines"`
		} `json:"edits"`
	}
	if strictJSON(text, &patch) != nil || patch.Edits == nil {
		return "", rejectedEdit("invalid writer edits JSON contract")
	}
	if !utf8.ValidString(original) {
		return "", rejectedEdit("invalid original draft encoding")
	}
	if len(patch.Edits) == 0 {
		if int64(len(original)) > maxBytes {
			return "", rejectedEdit("writer edits exceed document size limit")
		}
		return original, nil
	}
	stanzas, spans, err := parseLimerickStanzas(original)
	if err != nil {
		return "", err
	}
	lineEndings := matchingLineEndings(original)
	replacements := make(map[int]string, len(patch.Edits))
	for _, edit := range patch.Edits {
		if edit.Stanza == nil {
			return "", rejectedEdit("missing limerick stanza number")
		}
		id := *edit.Stanza
		if id < 1 || id > len(stanzas) {
			return "", rejectedEdit("limerick stanza number out of range")
		}
		if _, exists := replacements[id]; exists {
			return "", rejectedEdit("duplicate limerick stanza edit")
		}
		if edit.Lines == nil || len(*edit.Lines) != 5 {
			return "", rejectedEdit("limerick edits require exactly five nonempty plain lines per stanza")
		}
		lines := *edit.Lines
		for _, line := range lines {
			if !plainLimerickEditLine(line) {
				return "", rejectedEdit("invalid limerick edit line")
			}
		}
		replacements[id] = joinLimerickLines(lines, lineEndings)
	}
	size := int64(len(original))
	for id, after := range replacements {
		span := spans[id-1]
		size += int64(len(after)) - int64(span.end-span.start)
	}
	if size > maxBytes {
		return "", rejectedEdit("writer edits exceed document size limit")
	}
	var result strings.Builder
	result.Grow(int(size))
	last := 0
	for i, span := range spans {
		if after, ok := replacements[i+1]; ok {
			result.WriteString(original[last:span.start])
			result.WriteString(after)
			last = span.end
		}
	}
	result.WriteString(original[last:])
	if strings.TrimSpace(result.String()) == "" {
		return "", rejectedEdit("writer edits empty document")
	}
	return result.String(), nil
}

func applyWriterEdits(original, response string, maxBytes int64, compressing, stanzaEdits bool) (string, error) {
	text := editJSON(response)
	if !utf8.ValidString(text) || !json.Valid([]byte(text)) || !pairedJSONSurrogates(text) {
		return "", rejectedEdit("invalid writer edits JSON syntax or encoding")
	}
	if stanzaEdits {
		return applyLimerickEdits(original, text, maxBytes)
	}
	var patch struct {
		Edits []struct {
			Before string  `json:"before"`
			After  *string `json:"after"`
		} `json:"edits"`
	}
	if strictJSON(text, &patch) != nil || patch.Edits == nil {
		return "", rejectedEdit("invalid writer edits JSON contract")
	}
	if !utf8.ValidString(original) {
		return "", rejectedEdit("invalid original draft encoding")
	}

	if compressing && len(patch.Edits) == 0 {
		return original, nil
	}
	lineEndings := matchingLineEndings(original)
	type span struct {
		start, end int
		after      string
	}
	spans := make([]span, 0, len(patch.Edits))
	for _, edit := range patch.Edits {
		if edit.Before == "" || edit.After == nil {
			return "", rejectedEdit("incomplete writer edit")
		}
		before := lineEndings(edit.Before)
		start := strings.Index(original, before)
		if start < 0 {
			return "", rejectedEdit("writer edit anchor unmatched")
		}
		// Searching from start+1 also catches overlapping occurrences.
		if strings.Contains(original[start+1:], before) {
			return "", rejectedEdit("writer edit anchor ambiguous")
		}
		end := start + len(before)
		if (start > 0 && original[start-1] == '\r' && original[start] == '\n') || (end < len(original) && original[end-1] == '\r' && original[end] == '\n') {
			return "", rejectedEdit("writer edit splits line ending")
		}
		if compressing && (!compressionProse(strings.Trim(*edit.After, " \t")) || passageBreak.MatchString(before) || passageBreak.MatchString(*edit.After) || strings.TrimSpace(before) == "" || before == lineEndings(*edit.After) || (*edit.After != "" && strings.TrimSpace(*edit.After) == "")) {
			return "", rejectedEdit("invalid compression passage")
		}
		spans = append(spans, span{start, end, lineEndings(*edit.After)})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	last, size, unchanged := 0, int64(len(original)), false
	for _, s := range spans {
		if s.start < last {
			return "", rejectedEdit("overlapping writer edits")
		}
		size += int64(len(s.after)) - int64(s.end-s.start)
		unchanged = unchanged || hasUntouchedProse(original[last:s.start], compressing)
		last = s.end
	}
	unchanged = unchanged || hasUntouchedProse(original[last:], compressing)
	if !unchanged && (compressing || paragraphBreak.MatchString(strings.TrimSpace(original))) {
		return "", rejectedEdit("writer edits replace entire multi-paragraph draft")
	}
	if size > maxBytes {
		return "", rejectedEdit("writer edits exceed document size limit")
	}
	var result strings.Builder
	result.Grow(int(size))
	last = 0
	for _, s := range spans {
		result.WriteString(original[last:s.start])
		result.WriteString(s.after)
		last = s.end
	}
	result.WriteString(original[last:])
	if strings.TrimSpace(result.String()) == "" {
		return "", rejectedEdit("writer edits empty document")
	}
	if compressing && (!slices.Equal(structureLines(original), structureLines(result.String())) || (len(spans) != 0 && !fewerWords(original, result.String()))) {
		return "", rejectedEdit("compression must shorten prose without changing structure")
	}
	return result.String(), nil
}

func matchingLineEndings(original string) func(string) string {
	lf, crlf := strings.Count(original, "\n"), strings.Count(original, "\r\n")
	return func(s string) string {
		if lf == crlf && crlf != 0 {
			return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
		}
		if crlf == 0 {
			return strings.ReplaceAll(s, "\r\n", "\n")
		}
		return s
	}
}

const maxCompressedSections = 3

type recapSection struct{ start, end int }

// ponytail: edit only the generated plain Markdown subset, not general
// Markdown. Legacy/freeform copies can still use ordinary passage edits.
var sceneHeading = regexp.MustCompile(`^##[ \t]+\S`)
var nonProseLine = regexp.MustCompile(`^(?:#|>|` + "```" + `|~~~|[-=]+[ \t]*$|[-+*][ \t]|[0-9]+[.)][ \t]|\[.*\]:|(?:_[ \t]*){3,}$|(?:\*[ \t]*){3,}$)`)

func proseLine(line string) bool {
	return !strings.Contains(line, "<") && !nonProseLine.MatchString(strings.TrimSpace(line)) &&
		!strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "\t")
}

func recapSections(text string) ([]recapSection, bool) {
	var sections []recapSection
	start, offset := -1, 0
	valid := utf8.ValidString(text) && !strings.ContainsAny(strings.ReplaceAll(text, "\r\n", "\n"), "\r\x00")
	finish := func(end int) {
		if start >= 0 {
			body := text[start:end]
			trimmed := strings.TrimSpace(body)
			left := len(body) - len(strings.TrimLeftFunc(body, unicode.IsSpace))
			sections = append(sections, recapSection{start + left, start + left + len(trimmed)})
			valid = valid && trimmed != ""
		}
	}
	for line := range strings.SplitSeq(text, "\n") {
		if sceneHeading.MatchString(line) {
			finish(offset)
			start = min(offset+len(line)+1, len(text))
		} else if strings.TrimSpace(line) != "" {
			if start < 0 {
				valid = valid && (offset == 0 && strings.HasPrefix(line, "# "))
			} else {
				valid = valid && proseLine(line)
			}
		}
		offset += len(line) + 1
	}
	finish(len(text))
	return sections, valid && len(sections) != 0 && len(sections) <= 8
}

func structureLines(text string) []string {
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" && !proseLine(line) {
			lines = append(lines, line)
		}
	}
	return lines
}

func hasUntouchedProse(text string, compressing bool) bool {
	if !compressing {
		return strings.TrimSpace(text) != ""
	}
	for line := range strings.SplitSeq(text, "\n") {
		if proseLine(strings.TrimSpace(line)) && bodyWord.MatchString(line) {
			return true
		}
	}
	return false
}

func fewerWords(before, after string) bool {
	return len(bodyWord.FindAllStringIndex(after, -1)) < len(bodyWord.FindAllStringIndex(before, -1))
}

func compressionProse(text string) bool {
	if strings.ContainsAny(text, "`<>") || strings.Contains(text, "](") || strings.Contains(text, "] [") ||
		strings.ContainsFunc(strings.ReplaceAll(text, "\r\n", "\n"), func(r rune) bool { return unicode.IsControl(r) && r != '\n' || unicode.In(r, unicode.Cf) }) {
		return false
	}
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(line) != "" && !proseLine(line) {
			return false
		}
	}
	return true
}

func applySectionEdits(original, response string, maxBytes int64) (string, []int, error) {
	var patch struct {
		Sections []struct {
			ID   int    `json:"id"`
			Body string `json:"body"`
		} `json:"sections"`
	}
	sections, valid := recapSections(original)
	if strictJSON(editJSON(response), &patch) != nil || patch.Sections == nil || !valid || len(patch.Sections) > maxCompressedSections || len(patch.Sections) >= len(sections) {
		return "", nil, rejectedEdit("invalid scene replacements")
	}
	replacements := map[int]string{}
	lineEndings := matchingLineEndings(original)
	for _, edit := range patch.Sections {
		if edit.ID < 1 || edit.ID > len(sections) || replacements[edit.ID] != "" {
			return "", nil, rejectedEdit("unauthorized or duplicate scene replacement")
		}
		body := lineEndings(strings.TrimSpace(edit.Body))
		s := sections[edit.ID-1]
		if !bodyWord.MatchString(body) || !compressionProse(body) || !fewerWords(original[s.start:s.end], body) {
			return "", nil, rejectedEdit("scene replacement must be shorter, nonblank prose")
		}
		replacements[edit.ID] = body
	}
	if len(replacements) == 0 {
		return original, nil, nil
	}
	var result strings.Builder
	var ids []int
	last := 0
	for i, s := range sections {
		if body := replacements[i+1]; body != "" {
			ids = append(ids, i+1)
			result.WriteString(original[last:s.start])
			result.WriteString(body)
			last = s.end
		}
	}
	result.WriteString(original[last:])
	if int64(result.Len()) > maxBytes {
		return "", nil, rejectedEdit("scene replacements exceed document size limit")
	}
	return result.String(), ids, nil
}
