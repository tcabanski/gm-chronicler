// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
)

func indexSourceDOCX(raw []byte) ([]SourcePart, error) {
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(archive.File) > 4096 {
		return nil, errors.New("invalid DOCX archive")
	}
	var document *zip.File
	seen := map[string]bool{}
	var total uint64
	for _, entry := range archive.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") || seen[name] || entry.Flags&1 != 0 || (!entry.Mode().IsRegular() && !entry.Mode().IsDir()) || entry.UncompressedSize64 > (256<<20)-total {
			return nil, errors.New("unsafe DOCX archive entry")
		}
		seen[name] = true
		total += entry.UncompressedSize64
		if name == "word/document.xml" && entry.Mode().IsRegular() {
			document = entry
		}
	}
	if document == nil {
		return nil, errors.New("DOCX document missing")
	}
	data, err := readArchiveEntry(document, maxMaterialText)
	if err != nil {
		return nil, err
	}
	return sourceDOCXParagraphs(data)
}

func sourceDOCXWord(name xml.Name) bool {
	return name.Space == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" || name.Space == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}

func sourceDOCXLevel(el xml.StartElement) int {
	for _, a := range el.Attr {
		if !sourceDOCXWord(a.Name) || a.Name.Local != "val" {
			continue
		}
		if el.Name.Local == "outlineLvl" {
			n, err := strconv.Atoi(a.Value)
			if err == nil && n >= 0 && n < 6 {
				return n + 1
			}
		} else {
			style := strings.ToLower(strings.ReplaceAll(a.Value, " ", ""))
			if style == "title" {
				return 1
			}
			if n, err := strconv.Atoi(strings.TrimPrefix(style, "heading")); strings.HasPrefix(style, "heading") && err == nil && n >= 1 && n <= 6 {
				return n
			}
		}
	}
	return 0
}

func sourceDOCXParagraphs(raw []byte) ([]SourcePart, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var parts []SourcePart
	var heads materialHeadings
	var text strings.Builder
	depth, body, paragraph, textDepth, hidden, number, level := 0, 0, 0, 0, 0, 0, 0
	rootSeen, bodySeen := false, false
	total := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("invalid DOCX XML")
		}
		switch el := tok.(type) {
		case xml.Directive:
			return nil, errors.New("DOCX XML directive not allowed")
		case xml.StartElement:
			depth++
			if depth > 128 {
				return nil, errors.New("DOCX XML nesting exceeds limit")
			}
			word := sourceDOCXWord(el.Name)
			if depth == 1 {
				if rootSeen || !word || el.Name.Local != "document" {
					return nil, errors.New("invalid DOCX root")
				}
				rootSeen = true
			}
			if depth == 2 && word && el.Name.Local == "body" {
				if bodySeen {
					return nil, errors.New("duplicate DOCX body")
				}
				body, bodySeen = depth, true
			}
			if body == 0 || hidden != 0 || !word {
				continue
			}
			switch el.Name.Local {
			case "del", "moveFrom", "txbxContent":
				hidden = depth
			case "p":
				if paragraph != 0 {
					return nil, errors.New("nested DOCX paragraph")
				}
				number++
				if number > maxMaterialLines {
					return nil, errors.New("DOCX exceeds paragraph limit")
				}
				paragraph, level = depth, 0
				text.Reset()
			case "pStyle", "outlineLvl":
				if paragraph != 0 {
					if n := sourceDOCXLevel(el); n != 0 {
						level = n
					}
				}
			case "t":
				if paragraph != 0 {
					textDepth = depth
				}
			case "tab":
				if paragraph != 0 {
					text.WriteByte('\t')
				}
			case "br", "cr":
				if paragraph != 0 {
					text.WriteByte('\n')
				}
			}
		case xml.CharData:
			if depth == 0 && strings.TrimSpace(string(el)) != "" {
				return nil, errors.New("invalid DOCX XML content")
			}
			if textDepth != 0 && hidden == 0 {
				text.Write(el)
			}
		case xml.EndElement:
			if depth == hidden {
				hidden = 0
			}
			if depth == textDepth {
				textDepth = 0
			}
			if depth == paragraph {
				value := strings.TrimSpace(text.String())
				if value != "" {
					if len(parts) >= maxMaterialParts {
						return nil, errors.New("DOCX exceeds part limit")
					}
					if level == 0 && !strings.Contains(value, "\n") {
						level = materialPrintedHeading(value)
					}
					if level > 0 {
						if err := heads.set(level, value); err != nil {
							return nil, err
						}
					}
					part := SourcePart{Locator: fmt.Sprintf("paragraph %d", number), Heading: heads.label(), Text: value, Start: number, End: number}
					total += len(part.Locator) + len(part.Heading) + len(part.Text)
					if total > maxMaterialBytes {
						return nil, errors.New("DOCX exceeds indexed size limit")
					}
					parts = append(parts, part)
				}
				paragraph = 0
			}
			if depth == body {
				body = 0
			}
			depth--
		}
		if text.Len() > maxPartBytes {
			return nil, errors.New("DOCX paragraph exceeds size limit")
		}
	}
	if !bodySeen || depth != 0 || len(parts) == 0 {
		return nil, errors.New("DOCX has no document text")
	}
	return parts, nil
}
