// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const unspecifiedHistory = -1

var (
	errPlayedNumberMismatch = errors.New("Filename or assigned session disagrees with played session number")
	historyHeading          = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?)\s*|$)$`)
	historyNumber           = regexp.MustCompile(`^#?([0-9]+):\s*(.*)$`)
	// Reject malformed numbering syntax rather than inferring a session from a title.
	historyNumberLike       = regexp.MustCompile(`(?i)^(?:(?:session[ \t]+#?|#)[ \t]*[+-]?[0-9]|[+-]?[0-9]+[ \t]*(?::|[-–—]|$))`)
	historyHTML             = regexp.MustCompile(`^</?[A-Za-z][A-Za-z0-9-]*(?:[ \t>/]|$)|^<(?:!|\?)`)
	historyTitleBoundary    = regexp.MustCompile(`[ \t]+[-–—][ \t]+|:[ \t]+`)
	publishedHistoryHeading = regexp.MustCompile(`^# Session (0|[1-9][0-9]*)$`)
)

// Reserved labels apply only to a whole label or a delimited edge slot.
func historyTitleLabels(title string, reserved ...string) bool {
	title = strings.ToLower(strings.Trim(title, " *_\t"))
	if annotatedHistoryTitle(title) {
		i := strings.LastIndexAny(title, "([")
		if slices.Contains(reserved, strings.TrimSpace(title[i+1:len(title)-1])) {
			return true
		}
	}
	slots := historyTitleBoundary.Split(title, -1)
	return slices.Contains(reserved, strings.Trim(slots[0], " *_\t")) ||
		slices.Contains(reserved, strings.Trim(slots[len(slots)-1], " *_\t"))
}

func privateHistoryTitle(title string) bool {
	return historyTitleLabels(title, "private", "private notes", "gm-only", "gm notes", "personal", "secret", "secrets",
		"credentials", "passwords", "trash", "backup", "backups", "bak")
}

func historyStatusTitle(title string) bool {
	return privateHistoryTitle(title) || historyTitleLabels(title, "setup", "prep", "planning", "draft", "not played", "not yet played")
}

func excludedHistoryTitle(title string) bool {
	return annotatedHistoryTitle(title) || historyStatusTitle(title)
}

// Legacy trailing annotations don't declare whether a record is playable.
func annotatedHistoryTitle(title string) bool {
	title = strings.TrimSpace(title)
	return strings.HasSuffix(title, ")") && strings.Contains(title, " (") ||
		strings.HasSuffix(title, "]") && strings.Contains(title, " [")
}

const (
	publishedHistoryEnd = "<!-- /gm-chronicler -->"
	legacyPlayedStart   = "<!-- played-history -->"
	legacyPlayedEnd     = "<!-- /played-history -->"
)

// splitHistory reads numbered records, scoped recaps and numbered transcripts.
// The release marker identifies a release, not its length. Never use EOF or
// another heading as proof that an appended section was part of Full.md.
type unclosedHistoryHTML int // one-based source line

func (unclosedHistoryHTML) Error() string {
	return "unterminated history frontmatter, comment or code fence"
}

func splitHistory(name string, raw []byte, number int) (map[int][]SourcePart, error) {
	return splitHistoryLiteral(name, raw, number, 0)
}

// literalFrom is only used to build a candidate for vault witness verification.
func splitHistoryLiteral(name string, raw []byte, number, literalFrom int) (map[int][]SourcePart, error) {
	if len(raw) > maxMaterialText {
		return nil, errors.New("history exceeds text limit")
	}
	text, err := sourceText(raw)
	if err != nil {
		return nil, err
	}
	if strings.Count(text, "\n") >= maxMaterialLines {
		return nil, errors.New("history exceeds line limit")
	}
	lines := strings.Split(text, "\n")
	type heading struct {
		line, level int
		label       string
	}
	var headings []heading
	transcript := strings.HasSuffix(strings.ToLower(name), transcriptSuffix)
	if transcript {
		n, numbered := transcriptFileNumber(name)
		if !numbered {
			return nil, errNoPlayedHistory
		}
		if n != number {
			return nil, errPlayedNumberMismatch
		}
	}
	if excludedSourceTitle(name) {
		return nil, errNoPlayedHistory
	}
	type playedBound struct {
		end       int
		published bool
	}
	bounds := make(map[int]playedBound) // keyed by the declaring H1 line
	owner, closer := -1, ""
	skipped := make([]bool, len(lines))
	front, first := false, true
	fence, comment := "", ""
	paragraph, commentLine := -1, 0
	var literals []bool
	if literalFrom != 0 {
		literals = make([]bool, len(lines))
	}
	remainingLiterals := 0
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
		skipped[i] = true
		if fence != "" {
			if strings.HasPrefix(trim, fence) && strings.Trim(trim, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if comment == "" && (strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~")) {
			fence = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			paragraph = -1
			continue
		}
		if comment == "" && line != "" {
			open, closeWith := -1, ""
			switch {
			case line == legacyPlayedStart:
				open, closeWith = i-1, legacyPlayedEnd
				if len(headings) == 0 || headings[len(headings)-1].line != open || headings[len(headings)-1].level != 1 {
					return nil, fmt.Errorf("%w: put %s directly after an H1", errNoPlayedHistory, legacyPlayedStart)
				}
			case i+1 < len(lines) && publishedHistoryHeading.MatchString(lines[i+1]) && chronicleMarker.FindString(line) == line:
				open, closeWith = i+1, publishedHistoryEnd
			case line == publishedHistoryEnd || line == legacyPlayedEnd:
				if owner < 0 || closer != line {
					return nil, fmt.Errorf("%w: unmatched played-history marker at line %d", errNoPlayedHistory, i+1)
				}
				bounds[owner] = playedBound{i, closer == publishedHistoryEnd}
				owner = -1
			}
			if open >= 0 {
				if owner >= 0 {
					return nil, fmt.Errorf("%w: add %s before the next record", errNoPlayedHistory, closer)
				}
				owner, closer = open, closeWith
			}
		}
		hasComment := comment != "" || materialCommentMarker.MatchString(line)
		// Retry only from the opener the normal Markdown scan left unclosed.
		// No closer follows it; standalone openers and %% still use the normal filter.
		if literalFrom != 0 && i+1 >= literalFrom && comment == "" {
			if prefix, _, ok := strings.Cut(line, "<!--"); ok && strings.TrimSpace(prefix) != "" &&
				!strings.Contains(line, "%%") && !strings.Contains(line, "-->") {
				hasComment = false
				literals[i] = true
				remainingLiterals++
			}
		}
		if hasComment {
			wasHTML := comment == "-->"
			line = materialVisibleLine(line, &comment)
			if comment == "-->" && (!wasHTML || strings.Contains(lines[i], "-->")) {
				commentLine = i + 1
			}
			trim = strings.TrimSpace(line)
		}
		if historyHTML.MatchString(trim) {
			return nil, fmt.Errorf("raw HTML in history at line %d; use Markdown sections", i+1)
		}
		if m := historyHeading.FindStringSubmatch(line); m != nil {
			if len(lines[i]) > maxPartBytes {
				return nil, fmt.Errorf("history heading at line %d exceeds size limit", i+1)
			}
			label := ""
			if !hasComment {
				label = strings.TrimSpace(materialClosingHashes.ReplaceAllString(m[2], ""))
			}
			headings = append(headings, heading{i, len(m[1]), label})
		} else if quoted, ok := strings.CutPrefix(trim, ">"); ok && strings.HasPrefix(strings.TrimSpace(quoted), "[!") {
			// A callout is a separate block, not part of the surrounding prose.
			headings = append(headings, heading{line: i, level: 6})
		} else if paragraph >= 0 && materialSetext.MatchString(line) {
			level := 2
			if strings.HasPrefix(trim, "=") {
				level = 1
			}
			label := ""
			if paragraph == i-1 {
				label = strings.TrimSpace(lines[paragraph])
			}
			if len(label) > maxPartBytes {
				return nil, fmt.Errorf("history heading at line %d exceeds size limit", paragraph+1)
			}
			headings = append(headings, heading{paragraph, level, label})
			for j := paragraph; j < i; j++ {
				skipped[j] = true
			}
		} else if !hasComment && trim != "" && trim != "---" && trim != "***" && trim != "___" {
			skipped[i] = false
			if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(trim, ">") {
				paragraph = -1
			} else if paragraph < 0 {
				paragraph = i
			}
			continue
		}
		paragraph = -1
	}
	if comment == "-->" && literalFrom == 0 && owner < 0 {
		return nil, unclosedHistoryHTML(commentLine)
	}
	if owner >= 0 {
		return nil, fmt.Errorf("%w: put %s immediately after the played narrative", errNoPlayedHistory, closer)
	}
	if front || comment != "" || fence != "" {
		return nil, errors.New("unterminated history frontmatter, comment or code fence")
	}

	type record struct {
		number, start, end int
		children           []heading
		bounded            bool
	}
	var records []record
	seen := make(map[int]bool)
	rootCount := 0
	var rootLabel string
	var numberedRoot bool
	start := 0
	for i, h := range headings {
		if h.level != 1 {
			continue
		}
		rootCount++
		rootLabel = h.label
		start = h.line + 1
		bound, bounded := bounds[h.line]
		id, title := "", ""
		if m := publishedHistoryHeading.FindStringSubmatch(lines[h.line]); m != nil && h.label != "" {
			if !bound.published {
				return nil, fmt.Errorf("%w: Session heading requires a release marker and %s at line %d", errNoPlayedHistory, publishedHistoryEnd, h.line+1)
			}
			id = m[1]
		} else if m := historyNumber.FindStringSubmatch(h.label); m != nil {
			id, title = m[1], strings.TrimSpace(m[2])
			if title == "" {
				return nil, fmt.Errorf("history record missing title at line %d", h.line+1)
			}
		} else {
			if historyNumberLike.MatchString(h.label) {
				return nil, fmt.Errorf("invalid numbered history heading at line %d", h.line+1)
			}
			if bounded && number < 0 {
				return nil, fmt.Errorf("%w: use a numbered H1 for a played declaration", errNoPlayedHistory)
			}
			continue
		}
		numberedRoot = true
		n, err := strconv.Atoi(id)
		if err != nil || n > 100000 {
			return nil, fmt.Errorf("invalid history record at line %d", h.line+1)
		}
		if number != unspecifiedHistory && number != n {
			return nil, fmt.Errorf("%w at line %d", errPlayedNumberMismatch, h.line+1)
		}
		if excludedHistoryTitle(title) {
			continue
		}
		if seen[n] {
			return nil, fmt.Errorf("duplicate history record at line %d", h.line+1)
		}
		seen[n] = true
		j := i + 1
		for j < len(headings) && headings[j].level != 1 {
			j++
		}
		end := len(lines)
		if j < len(headings) {
			end = headings[j].line
		}
		if bounded {
			if bound.end > end {
				return nil, fmt.Errorf("%w: played scope crosses an H1 boundary at line %d", errNoPlayedHistory, end+1)
			}
			end = bound.end
		}
		records = append(records, record{n, start, end, headings[i+1 : j], bounded})
	}
	if !numberedRoot && number >= 0 {
		if rootCount > 1 {
			return nil, errors.New("ambiguous standalone history: use one title and a Summary section")
		}
		children := headings
		for len(children) > 0 && children[0].line < start {
			children = children[1:]
		}
		bound, bounded := bounds[start-1]
		end := len(lines)
		if bounded {
			end = bound.end
		}
		records = append(records, record{number, start, end, children, bounded})
	} else if number >= 0 && rootCount > 1 {
		return nil, errors.New("ambiguous standalone history: use one numbered title")
	}

	var b materialBlocks
	result := make(map[int][]SourcePart)
	for _, r := range records {
		start, end := r.start, r.end
		b.headings = materialHeadings{}
		if start > 0 {
			b.headings[0] = lines[start-1]
			if !numberedRoot && (rootLabel == "" || excludedHistoryTitle(rootLabel)) {
				continue
			}
		}
		if !r.bounded && transcript && !numberedRoot && strings.EqualFold(rootLabel, "Transcript") {
			if len(r.children) != 0 {
				end = r.children[0].line // The explicit H1 declares its own prose, not appendices.
			}
		} else if !r.bounded && len(r.children) != 0 {
			// Only direct prose under Summary is declared in unbounded mixed notes.
			start = end
			nonPlayed := true
			for i, h := range r.children {
				if h.level <= 2 || i == 0 {
					nonPlayed = nonPlayed && h.level == 2 && excludedHistoryTitle(h.label)
				}
				if h.level == 2 && strings.EqualFold(h.label, "Summary") {
					start = h.line + 1
					if i+1 < len(r.children) {
						end = r.children[i+1].line
					}
					if err := b.headings.set(2, lines[h.line]); err != nil {
						return nil, err
					}
					break
				}
			}
			if start == end && !nonPlayed {
				return nil, fmt.Errorf("%w: use Summary or %s for mixed notes at line %d", errNoPlayedHistory, legacyPlayedStart, start+1)
			}
		} else if !r.bounded && !numberedRoot && !(transcript && len(headings) == 0) {
			return nil, errNoPlayedHistory // Bare prose is played only in a numbered transcript.
		}
		before, scene := len(b.parts), 0
		for i := start; i < end; i++ {
			level, label := 0, ""
			if r.bounded && scene < len(r.children) && r.children[scene].line == i {
				h := r.children[scene]
				if h.level != 2 || h.label == "" || historyStatusTitle(h.label) || historyNumberLike.MatchString(h.label) {
					return nil, fmt.Errorf("%w: expected a played H2 scene at line %d", errNoPlayedHistory, i+1)
				}
				level, label = 2, lines[i]
				scene++
			}
			if skipped[i] && level == 0 {
				if r.bounded {
					if err := b.flush(); err != nil {
						return nil, err
					}
				}
				continue
			}
			line := lines[i]
			if level == 0 && literalFrom != 0 && literals[i] {
				remainingLiterals--
			}
			if level != 0 {
				line = ""
			}
			if err := b.line(line, i+1, level, label); err != nil {
				return nil, err
			}
		}
		if err := b.flush(); err != nil {
			return nil, err
		}
		if len(b.parts) > before {
			result[r.number] = b.parts[before:len(b.parts):len(b.parts)]
		}
	}
	if remainingLiterals != 0 {
		return nil, errors.New("literal opener outside played text")
	}
	return result, nil
}
