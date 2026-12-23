// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"path/filepath"
	"regexp"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	maxMaterialBytes = 64 << 20
	maxPDFBytes      = 512 << 20
	maxPDFText       = 32 << 20
	maxPDFLines      = 400000
	maxPDFParts      = 40000
	maxPDFIndexed    = 128 << 20
	maxMaterialText  = 16 << 20
	maxMaterialLines = 200000
	maxMaterialParts = 20000
	maxPartBytes     = 32 << 10
)

type SourcePart struct {
	Locator, Heading, Text string
	Page, Start, End       int
}

func supportedMaterial(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md", ".markdown", ".txt", ".pdf", ".docx", ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

func materialByteLimit(name string) int64 {
	if strings.EqualFold(filepath.Ext(name), ".pdf") {
		return maxPDFBytes
	}
	return maxMaterialBytes
}

var (
	errPDFSize      = errors.New("PDF exceeds the 512 MiB limit")
	errMaterialSize = errors.New("Non-PDF file exceeds the 64 MiB limit")
)

func checkMaterialSize(name string, size int64) error {
	if size > materialByteLimit(name) {
		if strings.EqualFold(filepath.Ext(name), ".pdf") {
			return errPDFSize
		}
		return errMaterialSize
	}
	return nil
}

func readMaterial(name string, r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, materialByteLimit(name)+1))
	if sizeErr := checkMaterialSize(name, int64(len(raw))); sizeErr != nil {
		return nil, sizeErr
	}
	return raw, err
}

func indexMaterial(name string, raw []byte) ([]SourcePart, error) {
	if err := checkMaterialSize(name, int64(len(raw))); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("invalid material size")
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".pdf":
		return indexSourcePDF(raw)
	case ".docx":
		return indexSourceDOCX(raw)
	case ".png", ".jpg", ".jpeg", ".webp":
		format := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
		if format == "jpg" {
			format = "jpeg"
		}
		cfg, err := sourceImage(raw, format, 8192, 16_000_000)
		if err != nil {
			return nil, err
		}
		return []SourcePart{{Locator: "image", Text: fmt.Sprintf("%s image (%d × %d pixels)", strings.ToUpper(format), cfg.Width, cfg.Height)}}, nil
	case ".md", ".markdown", ".txt":
		return indexSourceText(raw, !strings.EqualFold(filepath.Ext(name), ".txt"))
	}
	return nil, errors.New("unsupported material type")
}

func sourceImage(raw []byte, format string, maxSide, maxPixels int) (image.Config, error) {
	cfg, actual, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || actual != format || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxSide || cfg.Height > maxSide || cfg.Width > maxPixels/cfg.Height {
		return image.Config{}, errors.New("invalid or oversized source image")
	}
	if _, actual, err := image.Decode(bytes.NewReader(raw)); err != nil || actual != format {
		return image.Config{}, errors.New("invalid source image data")
	}
	return cfg, nil
}

var materialATX = regexp.MustCompile(`^ {0,3}(#{1,6})[\t ]+(.+?)\s*$`)
var materialSetext = regexp.MustCompile(`^ {0,3}(=+|-+)\s*$`)
var materialClosingHashes = regexp.MustCompile(`[ \t]+#+$`)
var materialChapter = regexp.MustCompile(`(?i)^(chapter|part|appendix)\s+(?:[0-9]+|[ivxlcdm]+|[a-z]|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b`)
var materialKey = regexp.MustCompile(`^(?:(?:[A-Z]{1,3}[0-9]{1,4}[a-z]?|[0-9]{1,3}|[A-Z])[.:)]\s+|[A-Z]{1,3}[0-9]{1,4}[a-z]?(?:\s*[-–]\s*|\s+))\S.*$`)
var materialWiki = regexp.MustCompile(`!?\[\[([^\[\]\n]+)\]\]`)
var materialCommentMarker = regexp.MustCompile(`<!--|%%`)

func materialWikiText(line string) string {
	return materialWiki.ReplaceAllStringFunc(line, func(link string) string {
		target := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(link, "!"), "[["), "]]")
		if _, alias, ok := strings.Cut(target, "|"); ok && alias != "" {
			return alias
		}
		return target
	})
}

// Heading levels retain document context rather than attributing text to a nearby unrelated key.
type materialHeadings [6]string

func (h *materialHeadings) set(level int, title string) error {
	if len(title) > 1024 {
		return errors.New("material heading exceeds size limit")
	}
	h[level-1] = title
	clear(h[level:])
	return nil
}

func (h *materialHeadings) label() string {
	var items []string
	for _, s := range h {
		if s != "" {
			items = append(items, s)
		}
	}
	return strings.Join(items, " > ")
}

func materialPrintedHeading(line string) int {
	line = strings.TrimSpace(line)
	if len(line) == 0 || len(line) > 160 {
		return 0
	}
	if materialChapter.MatchString(line) {
		return 1
	}
	if materialKey.MatchString(line) {
		return 3
	}
	// ponytail: untagged print documents have no heading semantics; only use strong visual/text clues, never change the extracted text.
	if strings.ToUpper(line) == line && strings.ToLower(line) != line && len(strings.Fields(line)) <= 12 && !strings.ContainsAny(line, ".!?;") {
		return 2
	}
	return 0
}

type materialBlocks struct {
	parts                          []SourcePart
	headings                       materialHeadings
	lines                          []string
	start, end, page, bytes, total int
}

func (b *materialBlocks) flush() error {
	if len(b.lines) == 0 {
		return nil
	}
	partLimit, indexLimit := maxMaterialParts, maxMaterialBytes
	if b.page > 0 {
		partLimit, indexLimit = maxPDFParts, maxPDFIndexed
	}
	if len(b.parts) >= partLimit {
		return errors.New("material exceeds part limit")
	}
	locator := fmt.Sprintf("lines %d-%d", b.start, b.end)
	if b.page > 0 {
		locator = fmt.Sprintf("page %d, %s", b.page, locator)
	}
	heading := b.headings.label()
	b.total += len(locator) + len(heading) + b.bytes
	if b.total > indexLimit {
		return errors.New("material exceeds indexed size limit")
	}
	b.parts = append(b.parts, SourcePart{Locator: locator, Heading: heading, Text: strings.Join(b.lines, "\n"), Page: b.page, Start: b.start, End: b.end})
	b.lines, b.bytes = nil, 0
	return nil
}

func (b *materialBlocks) line(line string, n, level int, title string) error {
	if len(line) > maxPartBytes {
		return errors.New("material line exceeds size limit")
	}
	if level > 0 || strings.TrimSpace(line) == "" || b.bytes+len(line)+1 > maxPartBytes || len(b.lines) >= 80 || (len(b.lines) > 0 && n != b.end+1) {
		if err := b.flush(); err != nil {
			return err
		}
	}
	if level > 0 {
		if err := b.headings.set(level, title); err != nil {
			return err
		}
	}
	if strings.TrimSpace(line) == "" {
		return nil
	}
	if len(b.lines) == 0 {
		b.start = n
	}
	b.end = n
	b.lines = append(b.lines, line)
	b.bytes += len(line) + 1
	return nil
}

// Hidden Markdown comments are not source prose. Keep line numbering unchanged.
func materialVisibleLine(line string, comment *string) string {
	var visible strings.Builder
	for line != "" {
		if *comment != "" {
			_, rest, found := strings.Cut(line, *comment)
			if !found {
				break
			}
			line, *comment = rest, ""
			continue
		}
		marker := materialCommentMarker.FindStringIndex(line)
		if marker == nil {
			visible.WriteString(line)
			break
		}
		visible.WriteString(line[:marker[0]])
		*comment = "%%"
		if line[marker[0]:marker[1]] == "<!--" {
			*comment = "-->"
		}
		line = line[marker[1]:]
	}
	return visible.String()
}

func indexSourceText(raw []byte, markdown bool) ([]SourcePart, error) {
	if len(raw) > maxMaterialText || bytes.Count(raw, []byte("\n"))+bytes.Count(raw, []byte("\r"))-bytes.Count(raw, []byte("\r\n")) >= maxMaterialLines {
		return nil, errors.New("material exceeds text limit")
	}
	text, err := sourceText(raw)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(text, "\n")
	var b materialBlocks
	frontmatter := markdown && strings.TrimSpace(lines[0]) == "---"
	var fence byte
	var fenceLen int
	var comment string
	for i, line := range lines {
		if frontmatter {
			if i > 0 && (strings.TrimSpace(line) == "---" || strings.TrimSpace(line) == "...") {
				frontmatter = false
			}
			continue
		}
		level, title := 0, ""
		if len(line) > maxPartBytes {
			return nil, errors.New("material line exceeds size limit")
		}
		if markdown {
			if fence == 0 {
				line = materialVisibleLine(line, &comment)
			}
			trim := strings.TrimLeft(line, " ")
			if len(line)-len(trim) <= 3 && len(trim) >= 3 && (trim[0] == '`' || trim[0] == '~') {
				n := len(trim) - len(strings.TrimLeft(trim, string(trim[0])))
				if n >= 3 {
					if fence == 0 {
						fence, fenceLen = trim[0], n
					} else if fence == trim[0] && n >= fenceLen && strings.TrimSpace(trim[n:]) == "" {
						fence = 0
						if err := b.line(line, i+1, 0, ""); err != nil {
							return nil, err
						}
						continue
					}
				}
			}
			if fence == 0 {
				line = materialWikiText(line)
				if m := materialATX.FindStringSubmatch(line); m != nil {
					level, title = len(m[1]), strings.TrimSpace(materialClosingHashes.ReplaceAllString(m[2], ""))
				} else if i+1 < len(lines) && strings.TrimSpace(line) != "" && !strings.HasPrefix(trim, ">") && !strings.HasPrefix(trim, "-") && !strings.HasPrefix(trim, "*") && materialSetext.MatchString(lines[i+1]) {
					level, title = 2, strings.TrimSpace(line)
					if strings.HasPrefix(strings.TrimSpace(lines[i+1]), "=") {
						level = 1
					}
				}
			}
		} else {
			level, title = materialPrintedHeading(line), strings.TrimSpace(line)
		}
		if err := b.line(line, i+1, level, title); err != nil {
			return nil, err
		}
	}
	if frontmatter || comment != "" {
		return nil, errors.New("unterminated Markdown frontmatter or comment")
	}
	if err := b.flush(); err != nil {
		return nil, err
	}
	if len(b.parts) == 0 {
		return nil, errors.New("material has no text")
	}
	return b.parts, nil
}
