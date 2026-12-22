// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Keep byte offsets into the original text; normalization is for lookup only.
func quoteLookup(text string) (string, []int) {
	var b strings.Builder
	var offsets []int
	space := false
	for i, r := range text {
		if unicode.IsSpace(r) {
			if space {
				continue
			}
			r = ' '
		}
		space = r == ' '
		switch r {
		case '‘', '’':
			r = '\''
		case '“', '”':
			r = '"'
		}
		r = unicode.ToLower(r)
		b.WriteRune(r)
		for range utf8.RuneLen(r) {
			offsets = append(offsets, i)
		}
	}
	return b.String(), append(offsets, len(text))
}

func quoteWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || unicode.Is(unicode.Pd, r) || unicode.IsSymbol(r) || strings.ContainsRune("_'%", r)
}

// Do not cut words, contractions, signed numbers or numbers with separators.
func quoteBoundary(s string, i int) bool {
	if i == 0 || i == len(s) {
		return true
	}
	left, n := utf8.DecodeLastRuneInString(s[:i])
	right, m := utf8.DecodeRuneInString(s[i:])
	if quoteWord(left) && quoteWord(right) {
		return false
	}
	if unicode.IsNumber(left) && strings.ContainsRune(".,/⁄:", right) {
		next, _ := utf8.DecodeRuneInString(s[i+m:])
		return !unicode.IsNumber(next)
	}
	if unicode.IsNumber(right) && strings.ContainsRune(".,/⁄:", left) {
		if left == '.' {
			return false
		}
		prev, _ := utf8.DecodeLastRuneInString(s[:i-n])
		return !unicode.IsNumber(prev)
	}
	return true
}

func quoteAnchor(s string, minWords int) bool {
	words, letters, letterWords := 0, 0, 0
	for _, field := range strings.Fields(s) {
		word, letterWord := false, false
		for _, r := range field {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				letters++
				word = true
			}
			if unicode.IsLetter(r) {
				letterWord = true
			}
		}
		if word {
			words++
		}
		if letterWord {
			letterWords++
		}
	}
	return words >= minWords && letters >= 8 && letterWords >= 2
}

// recoverQuote is only for fresh responses. Exact quotes keep the old fast
// path. Repairs must identify one unambiguous, contiguous source span.
func recoverQuote(c Citation, sources []string, fullCue bool) string {
	for _, source := range sources {
		if citationMatches(c, source) {
			return c.Quote
		}
	}
	needle, _ := quoteLookup(strings.TrimSpace(c.Quote))
	core := strings.TrimSuffix(needle, "…")
	if core == needle {
		core = strings.TrimSuffix(needle, "...")
	}
	if core == needle {
		core = strings.TrimSuffix(needle, ".")
	}
	core = strings.TrimSpace(core)
	if strings.HasSuffix(core, ".") || strings.HasSuffix(core, "…") {
		return ""
	}
	if !quoteAnchor(core, 3) {
		return ""
	}
	var match string
	for _, source := range sources {
		s, offsets := quoteLookup(source)
		// Only the observed I have completion, not grammar correction.
		variants := []string{core}
		if fullCue && strings.HasPrefix(core, "i have ") && strings.HasPrefix(strings.TrimLeft(s, " "), core[2:]) && quoteAnchor(core[2:], 5) {
			variants = append(variants, core[2:])
		}
		for v, query := range variants {
			for pos := 0; pos < len(s); {
				start := strings.Index(s[pos:], query)
				if start < 0 {
					break
				}
				start += pos
				end := start + len(query)
				pos = start + 1 // include overlapping occurrences
				if !quoteBoundary(s, start) || !quoteBoundary(s, end) {
					continue
				}
				// Do not change question/exclamation punctuation or complete a
				// later phrase. Repeated completion spans are ambiguous too.
				tail := strings.TrimLeft(s[end:], " .…")
				if (core != needle && (strings.HasPrefix(tail, "?") || strings.HasPrefix(tail, "!"))) ||
					(v != 0 && strings.TrimSpace(s[:start]) != "") || match != "" {
					return ""
				}
				match = source[offsets[start]:offsets[end]]
			}
		}
	}
	return match
}
