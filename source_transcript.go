// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type transcriptWitnessError struct {
	name   string
	line   int
	reason string
}

func (e transcriptWitnessError) Error() string {
	return fmt.Sprintf("%q line %d: %s", e.name, e.line, e.reason)
}

func verifyTranscriptWitness(s librarySource, raw []byte, line int, load func() ([]byte, error)) (map[int][]SourcePart, error) {
	fail := func(reason string) (map[int][]SourcePart, error) {
		return nil, transcriptWitnessError{s.Name, line, reason}
	}
	parsed, err := splitHistoryLiteral(s.Name, raw, s.Number, line)
	if err != nil {
		return fail("unclosed HTML comment is not eligible for literal dialogue proof")
	}
	want, ok := transcriptPartStream(parsed[s.Number])
	if !ok {
		return fail("unclosed HTML comment is not in unambiguous played dialogue")
	}
	witness, err := load()
	if errors.Is(err, fs.ErrNotExist) {
		return fail("missing sibling SRT witness for unclosed HTML comment")
	}
	if err != nil {
		return fail("unreadable or unsafe sibling SRT witness for unclosed HTML comment")
	}
	got, ok := transcriptSRTStream(witness)
	if !ok {
		return fail("invalid sibling SRT witness for unclosed HTML comment")
	}
	if got != want {
		return fail("sibling SRT witness does not match the entire played dialogue")
	}
	return parsed, nil
}

// No subtitle or Markdown markup decoding: proof compares literal words and
// explicit labels, not what an exporter might have meant by them.
var transcriptLabel = regexp.MustCompile(`^([\pL\pN][\pL\pM\pN\p{Zs}\t._'’()-]*):[\p{Zs}\t]+(\S.*)$`)
var transcriptTiming = regexp.MustCompile(`^(\d{2,6}:[0-5]\d:[0-5]\d,\d{3})[ \t]+-->[ \t]+(\d{2,6}:[0-5]\d:[0-5]\d,\d{3})$`)

type transcriptStream struct {
	strings.Builder
	speaker string
}

func (s *transcriptStream) line(line string, start bool) bool {
	// An indented code block or a nested speaker label isn't continuation text.
	if strings.HasPrefix(line, "    ") || strings.HasPrefix(strings.TrimLeft(line, " "), "\t") {
		return false
	}
	line = strings.TrimSpace(line)
	label := transcriptLabel.FindStringSubmatch(line)
	if start {
		if label == nil {
			return false
		}
		speaker := strings.Join(strings.Fields(label[1]), " ")
		if speaker != s.speaker {
			s.WriteByte(0) // sourceText rejects NUL, so labels cannot collide with words.
			s.WriteString(speaker)
			s.WriteByte(0)
			s.speaker = speaker
		}
		line = label[2]
	} else if label != nil || labelPattern.MatchString(line) {
		return false
	}
	for word := range strings.FieldsSeq(line) {
		s.WriteString(word)
		s.WriteByte(' ')
	}
	return true
}

func transcriptPartStream(parts []SourcePart) (string, bool) {
	var stream transcriptStream
	end := -1
	for _, part := range parts {
		// An indexing size split isn't a paragraph break; a source line gap is.
		start := part.Start != end+1
		for line := range strings.SplitSeq(part.Text, "\n") {
			if !stream.line(line, start) {
				return "", false
			}
			start = false
		}
		end = part.End
	}
	return stream.String(), stream.Len() != 0
}

func transcriptSRTStream(raw []byte) (string, bool) {
	if len(raw) > maxMaterialText {
		return "", false
	}
	text, err := sourceText(raw)
	if err != nil || strings.Count(text, "\n") >= maxMaterialLines {
		return "", false
	}
	lines := strings.Split(text, "\n")
	var stream transcriptStream
	var lastStart time.Duration
	count := 0
	for i := 0; i < len(lines); {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		count++
		if count > MaxCues || i+2 >= len(lines) || strings.TrimSpace(lines[i]) != strconv.Itoa(count) {
			return "", false
		}
		timing := transcriptTiming.FindStringSubmatch(strings.TrimSpace(lines[i+1]))
		if timing == nil {
			return "", false
		}
		start, startErr := subtitleTime(timing[1])
		end, endErr := subtitleTime(timing[2])
		if startErr != nil || endErr != nil || start < lastStart || end < start || !stream.line(lines[i+2], true) {
			return "", false
		}
		lastStart = start
		for i += 3; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
			if !stream.line(lines[i], false) {
				return "", false
			}
		}
	}
	return stream.String(), count != 0
}
