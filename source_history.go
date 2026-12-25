// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const unspecifiedHistory = -1

var (
	errPlayedNumberMismatch = errors.New("Filename or assigned session disagrees with played session number")
	historySetup            = regexp.MustCompile(`(?i)^(?:(?:(?:session zero|session|campaign|table) )?setup|character (?:creation|building)|table (?:rules|expectations)|house rules|safety tools|lines and veils)(?:$|[ \t:—–-])`)
	historyPrivate          = regexp.MustCompile(`(?i)^(?:private|secret|spoilers?|gm|dm|game master|dungeon master)(?:$|[ \t:—–-])`)
	zeroHeadingLike         = regexp.MustCompile(`(?i)^(?:(?:session[ \t]+#?|#)[ \t]*[+-]?0+(?:$|[^0-9])|[+-]?0+(?:$|[ \t]*[:—–-]))`)
	zeroNumberLike          = regexp.MustCompile(`(?i)^(?:(?:session[ \t]+#?|#)[ \t]*[+-]?[0-9]|[+-]?[0-9]+[ \t]*:(?:[ \t]|$))`)
	historyHeading          = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.+?)\s*$`)
	historyNumber           = regexp.MustCompile(`^#?([0-9]+):\s*(.*)$`)
	historyChapter          = regexp.MustCompile(`(?i)^chapter(?:$|[ \t:—–-])`)
	// A numbered title may be a draft or an alternate recap, not a played session.
	historyTitleStatus   = regexp.MustCompile(`(?i)^(?:future|upcoming)$|^(?:draft|(?:(?:session|gm|dm) )?(?:prep(?:aration)?|planning)|next session|(?:future|upcoming) (?:session|prep(?:aration)?|plans?|events)|not (?:yet )?played|short (?:recap|summary|version)|(?:recap |summary )?variants?|alternate|alternative|teaser)(?:$|[ \t:—–-])|^(?:snarky|dramatic|limericks?)(?:$|[:—–-]| (?:recap|summary|version)(?:$|[ \t:—–-]))`)
	historyTitleBoundary = regexp.MustCompile(`[\[\]()]|:\s+|\s+[-–—]\s+`)
	historyOmit          = regexp.MustCompile(`(?i)^(?:metadata|preamble|session (?:metadata|details|info|information|prep(?:aration)?|setup|plans?|planning|notes)|(?:additional )?details|detailed (?:session )?(?:notes|recap|summary|events)|(?:gm|dm|player) notes|notes|prep(?:aration)?|planning|next session|future(?: session)?|upcoming(?: session)?|to[ -]?do|(?:session )?(?:recap |summary )?variants?|(?:alternate|alternative) (?:recaps?|summar(?:y|ies)|versions?)|short (?:recap|summary|version)|(?:recap|summary) \((?:snarky|dramatic|limericks?|short|variant)\)|teaser|(?:session )?logistics|attendance|experience|xp|loot|rewards?)(?:$|[ \t:—–-])|^(?:snarky|dramatic|limericks?)(?: (?:recap|summary|version))?(?:$|[:—–-])`)
	historyField         = regexp.MustCompile(`(?i)^(?:[-*+]\s+)?\**(?:session(?: number| date| title)?|date|time|duration|campaign|location|gm|dm|game master|dungeon master|players|characters|participants|attendees|attendance|tags|aliases|status|recording|transcript|created|updated|author)\**\s*:`)
)

func historyNonPlayedTitle(title string) bool {
	for _, segment := range historyTitleBoundary.Split(title, -1) {
		label := strings.TrimSpace(strings.Trim(strings.TrimSpace(segment), "*_"))
		if historyTitleStatus.MatchString(label) || historyPrivate.MatchString(label) || historySetup.MatchString(label) {
			return true
		}
	}
	return false
}

// splitHistory indexes played body, not headings or metadata, using one-based
// inclusive source line ranges. Heading retains the exact title/section path.
func splitHistory(name string, raw []byte, number int) (map[int][]SourcePart, error) {
	if len(raw) > maxMaterialText {
		return nil, fmt.Errorf("%s: history exceeds text limit", name)
	}
	text, err := sourceText(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if strings.Count(text, "\n") >= maxMaterialLines {
		return nil, fmt.Errorf("%s: history exceeds line limit", name)
	}
	lines := strings.Split(text, "\n")
	type heading struct {
		line, level int
		label       string
	}
	var headings []heading
	skipped := make([]bool, len(lines))
	front, first := false, true
	comment, fence := "", ""
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if first && trim != "" {
			first, front = false, trim == "---"
			if front {
				skipped[i] = true
				continue
			}
		}
		if front {
			skipped[i] = true
			front = trim != "---" && trim != "..."
			continue
		}
		if fence != "" {
			skipped[i] = true
			if strings.HasPrefix(trim, fence) && strings.Trim(trim, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if comment != "" {
			skipped[i] = true
			if strings.Contains(trim, comment) {
				comment = ""
			}
			continue
		}
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			fence = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			skipped[i] = true
			continue
		}
		for _, pair := range [][2]string{{"<!--", "-->"}, {"%%", "%%"}} {
			if _, rest, ok := strings.Cut(trim, pair[0]); ok {
				skipped[i] = true
				if !strings.Contains(rest, pair[1]) {
					comment = pair[1]
				}
				break
			}
		}
		if skipped[i] {
			continue
		}
		if m := historyHeading.FindStringSubmatch(line); m != nil {
			if len(line) > maxPartBytes {
				return nil, fmt.Errorf("%s: history heading %d exceeds size limit", name, i+1)
			}
			label := strings.TrimSpace(strings.TrimRight(m[2], "#"))
			headings = append(headings, heading{i, len(m[1]), label})
			skipped[i] = true
		} else if trim == "---" || trim == "***" || trim == "___" || historyField.MatchString(trim) {
			skipped[i] = true
		}
	}
	if front || comment != "" || fence != "" {
		return nil, fmt.Errorf("%s: unterminated history frontmatter, comment or code fence", name)
	}

	type section struct {
		number, start, end int
		chapter            string
	}
	var sections, roots []section
	var chapter string
	chapterLine, chapterCount := -1, 0
	explicit := false
	seen := make(map[int]bool)
	for _, h := range headings {
		if h.level != 1 {
			continue
		}
		if len(sections) > 0 && sections[len(sections)-1].end == len(lines) {
			sections[len(sections)-1].end = h.line
		}
		m := historyNumber.FindStringSubmatch(h.label)
		if m == nil {
			if zeroHeadingLike.MatchString(h.label) || number == 0 && zeroNumberLike.MatchString(h.label) {
				return nil, fmt.Errorf("%s: ambiguous session zero heading at line %d", name, h.line+1)
			}
			if historyOmit.MatchString(h.label) || historyNonPlayedTitle(h.label) {
				continue
			}
			if historyChapter.MatchString(h.label) {
				chapter, chapterLine = lines[h.line], h.line
				chapterCount++
			} else {
				roots = append(roots, section{number: number, start: h.line, end: len(lines), chapter: chapter})
			}
			continue
		}
		explicit = true
		if strings.TrimSpace(m[2]) == "" && strings.Trim(m[1], "0") == "" {
			return nil, fmt.Errorf("%s: missing session zero title at line %d", name, h.line+1)
		}
		if historyNonPlayedTitle(m[2]) {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || seen[n] {
			return nil, fmt.Errorf("%s: invalid or duplicate session number %s at line %d", name, m[1], h.line+1)
		}
		if number != unspecifiedHistory && number != n {
			return nil, fmt.Errorf("%w at line %d", errPlayedNumberMismatch, h.line+1)
		}
		seen[n] = true
		if n == 0 && historyOmit.MatchString(m[2]) {
			continue
		}
		sections = append(sections, section{n, h.line, len(lines), chapter})
	}
	if !explicit && number >= 0 {
		if len(roots) > 1 || len(roots) == 0 && chapterCount > 1 {
			return nil, fmt.Errorf("%s: ambiguous standalone history", name)
		}
		s := section{number: number, start: chapterLine, end: len(lines)}
		if len(roots) == 1 {
			s = roots[0]
		}
		for _, h := range headings {
			if h.level == 1 && h.line > s.start {
				s.end = h.line
				break
			}
		}
		sections = append(sections, s)
	}

	result := make(map[int][]SourcePart)
	h := 0
	budget, count := 0, 0
	for _, s := range sections {
		for h < len(headings) && headings[h].line <= s.start {
			h++
		}
		end := h
		for end < len(headings) && headings[end].line < s.end {
			end++
		}
		// A legacy recap may have no Summary heading. When it does, only
		// that section and its children are authoritative played material.
		summary := -1
		for _, entry := range headings[h:end] {
			if entry.level == 2 && strings.EqualFold(entry.label, "Summary") {
				summary = entry.line
				break
			}
		}
		// A zero filename alone does not make loose notes played history.
		if s.number == 0 && !explicit && summary < 0 && !legacyZeroTranscript(name) {
			continue
		}
		var path [6]string
		if s.start >= 0 {
			path[0] = lines[s.start]
		}
		active, blocked := summary < 0, 0
		start, last, partBytes := -1, -1, 0
		flush := func() error {
			if start < 0 {
				return nil
			}
			var labels []string
			if s.chapter != "" {
				labels = append(labels, s.chapter)
			}
			for _, label := range path {
				if label != "" {
					labels = append(labels, label)
				}
			}
			part := SourcePart{Heading: strings.Join(labels, " > "), Text: strings.Join(lines[start:last+1], "\n"), Start: start + 1, End: last + 1, Locator: fmt.Sprintf("lines %d-%d", start+1, last+1)}
			budget += len(part.Heading) + len(part.Text) + len(part.Locator)
			count++
			if budget > maxMaterialBytes || count > maxMaterialParts {
				return fmt.Errorf("%s: history exceeds material limit", name)
			}
			result[s.number] = append(result[s.number], part)
			start, last, partBytes = -1, -1, 0
			return nil
		}
		for i := s.start + 1; i < s.end; i++ {
			if skipped[i] {
				if err := flush(); err != nil {
					return nil, err
				}
				if h < end && headings[h].line == i {
					entry := headings[h]
					h++
					if summary >= 0 && entry.level == 2 {
						active = i == summary
					}
					if blocked >= entry.level {
						blocked = 0
					}
					label := entry.label
					if numbered := historyNumber.FindStringSubmatch(label); numbered != nil {
						label = numbered[2]
					}
					if blocked == 0 && (historyOmit.MatchString(label) || historyNonPlayedTitle(label) ||
						zeroHeadingLike.MatchString(entry.label) || s.number == 0 && zeroNumberLike.MatchString(entry.label)) {
						blocked = entry.level
					}
					clear(path[entry.level-1:])
					path[entry.level-1] = lines[i]
				}
				continue
			}
			if !active || blocked != 0 {
				continue
			}
			if len(lines[i]) > maxPartBytes {
				return nil, fmt.Errorf("%s: history line %d exceeds size limit", name, i+1)
			}
			blank := strings.TrimSpace(lines[i]) == ""
			if blank || partBytes+len(lines[i])+1 > maxPartBytes || i-start >= 80 {
				if err := flush(); err != nil {
					return nil, err
				}
			}
			if !blank {
				if start < 0 {
					start = i
				}
				last = i
				partBytes += len(lines[i]) + 1
			}
		}
		if err := flush(); err != nil {
			return nil, err
		}
	}
	return result, nil
}
