// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var paragraphBreak = regexp.MustCompile(`\n[ \t\r]*\n`)

// rejectedEdit describes only fixed local validation failures of completed edits.
type rejectedEdit string

func (r rejectedEdit) Error() string { return string(r) }

func applyEdits(original, response string, maxBytes int64) (string, error) {
	// Accept a complete outer JSON fence, never prose or embedded JSON.
	response = strings.TrimSpace(response)
	if line, rest, ok := strings.Cut(response, "\n"); ok && (strings.EqualFold(strings.TrimSpace(line), "```json") || strings.TrimSpace(line) == "```") {
		if end := strings.LastIndex(rest, "\n"); end >= 0 && strings.TrimSpace(rest[end+1:]) == "```" {
			response = strings.TrimSpace(rest[:end])
		}
	}
	var patch struct {
		Edits []struct {
			Before string  `json:"before"`
			After  *string `json:"after"`
		} `json:"edits"`
	}
	if strictJSON(response, &patch) != nil || patch.Edits == nil || !utf8.ValidString(original) {
		return "", rejectedEdit("malformed/schema: invalid writer edits JSON")
	}

	// Only normalize line endings when the original has a uniform convention.
	lf := strings.Count(original, "\n")
	crlf := strings.Count(original, "\r\n")
	lineEndings := func(s string) string {
		if lf == crlf && crlf != 0 {
			return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
		}
		if crlf == 0 {
			return strings.ReplaceAll(s, "\r\n", "\n")
		}
		return s
	}
	type span struct {
		start, end int
		after      string
	}
	spans := make([]span, 0, len(patch.Edits))
	for _, edit := range patch.Edits {
		if edit.Before == "" || edit.After == nil {
			return "", rejectedEdit("malformed/schema: incomplete writer edit")
		}
		before := lineEndings(edit.Before)
		start := strings.Index(original, before)
		// Searching from start+1 also catches overlapping occurrences.
		if start < 0 || strings.Contains(original[start+1:], before) {
			return "", rejectedEdit("writer edit passage missing or ambiguous")
		}
		end := start + len(before)
		if (start > 0 && original[start-1] == '\r' && original[start] == '\n') || (end < len(original) && original[end-1] == '\r' && original[end] == '\n') {
			return "", rejectedEdit("writer edit splits line ending")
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
		unchanged = unchanged || strings.TrimSpace(original[last:s.start]) != ""
		last = s.end
	}
	unchanged = unchanged || strings.TrimSpace(original[last:]) != ""
	if !unchanged && paragraphBreak.MatchString(strings.TrimSpace(original)) {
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
	return result.String(), nil
}
