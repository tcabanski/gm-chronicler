// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var paragraphBreak = regexp.MustCompile(`\n[ \t\r]*\n`)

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

func applyEdits(original, response string, maxBytes int64) (string, error) {
	var patch struct {
		Edits []struct {
			Before string  `json:"before"`
			After  *string `json:"after"`
		} `json:"edits"`
	}
	if strictJSON(editJSON(response), &patch) != nil || patch.Edits == nil || !utf8.ValidString(original) {
		return "", rejectedEdit("malformed/schema: invalid writer edits JSON")
	}

	lineEndings := matchingLineEndings(original)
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

const sceneCompressionCode = "scene_compression"
const maxCompressedSections = 3

type compressionTarget struct {
	Section int    `json:"section"`
	Passage string `json:"passage"`
	Reason  string `json:"reason"`
}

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

func validCompressionTargets(text string, targets []compressionTarget) bool {
	sections, valid := recapSections(text)
	if !valid || len(targets) == 0 || len(targets) > maxCompressedSections || len(targets) >= len(sections) {
		return false
	}
	seen := map[int]bool{}
	for _, t := range targets {
		if t.Section < 1 || t.Section > len(sections) || seen[t.Section] || strings.TrimSpace(t.Passage) == "" {
			return false
		}
		switch t.Reason {
		case "repetition", "routine_sequence", "disproportionate_detail":
		default:
			return false
		}
		s := sections[t.Section-1]
		if !strings.Contains(text[s.start:s.end], matchingLineEndings(text)(t.Passage)) {
			return false
		}
		seen[t.Section] = true
	}
	return true
}

func (in DocumentInput) compressionTargets() []compressionTarget {
	if in.Kind != "full" || in.Rewrite == 0 || in.Feedback == nil {
		return nil
	}
	for _, note := range in.Context {
		if note.Path == "Operator correction directions" {
			return nil
		}
	}
	var targets []compressionTarget
	for _, f := range in.Feedback.Findings {
		switch {
		case f.Code == sceneCompressionCode && f.Severity == "minor" && f.Verified && len(f.Citations) == 0 && strings.TrimSpace(f.Description) != "":
			targets = append(targets, f.Sections...)
		case f.Severity == "suggestion" && f.Code == "style" && f.Verified && len(f.Citations) == 0:
			continue
		default:
			// Resolve actual factual, safety, format and other corrections first.
			return nil
		}
	}
	if validCompressionTargets(in.Previous, targets) {
		return targets
	}
	return nil
}

func applySectionEdits(original, response string, targets []compressionTarget, maxBytes int64) (string, error) {
	var patch struct {
		Sections []struct {
			ID   int    `json:"id"`
			Body string `json:"body"`
		} `json:"sections"`
	}
	if strictJSON(editJSON(response), &patch) != nil || len(patch.Sections) != len(targets) || !validCompressionTargets(original, targets) {
		return "", rejectedEdit("invalid scene replacements")
	}
	replacements := map[int]string{}
	for _, t := range targets {
		replacements[t.Section] = ""
	}
	sections, _ := recapSections(original)
	lineEndings := matchingLineEndings(original)
	for _, edit := range patch.Sections {
		if body, ok := replacements[edit.ID]; !ok || body != "" {
			return "", rejectedEdit("unauthorized or duplicate scene replacement")
		}
		body := lineEndings(strings.TrimSpace(edit.Body))
		if body == "" || strings.ContainsAny(strings.ReplaceAll(body, "\r\n", "\n"), "\r\x00") {
			return "", rejectedEdit("blank or invalid scene replacement")
		}
		for line := range strings.SplitSeq(body, "\n") {
			if !proseLine(line) {
				return "", rejectedEdit("scene replacement is not prose")
			}
		}
		s := sections[edit.ID-1]
		if body == original[s.start:s.end] {
			return "", rejectedEdit("unchanged scene replacement")
		}
		replacements[edit.ID] = body
	}
	var result strings.Builder
	last := 0
	for i, s := range sections {
		if body := replacements[i+1]; body != "" {
			result.WriteString(original[last:s.start])
			result.WriteString(body)
			last = s.end
		}
	}
	result.WriteString(original[last:])
	if int64(result.Len()) > maxBytes {
		return "", rejectedEdit("scene replacements exceed document size limit")
	}
	return result.String(), nil
}
