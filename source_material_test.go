// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"image/png"
	"os/exec"
	"strings"
	"testing"

	"github.com/go-pdf/fpdf"
)

func TestIndexSourceMarkdown(t *testing.T) {
	raw := []byte("---\nprivate: ignored\n---\n# Chapter 1\n\n## A1. Gate\n> [!note]\n> [[Place|The gate]] opens.\n\n```md\n# Not a heading\n```\n\n## A2. Hall\nThe hall.\n")
	parts, err := indexMaterial("guide.md", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 4 || parts[1].Start != 6 || parts[1].End != 8 || parts[1].Heading != "Chapter 1 > A1. Gate" || !strings.Contains(parts[1].Text, "> The gate opens.") || parts[2].Heading != parts[1].Heading || parts[3].Heading != "Chapter 1 > A2. Hall" || parts[3].Start != 14 || parts[3].End != 15 {
		t.Fatalf("bad Markdown parts: %+v", parts)
	}
	hidden, err := indexMaterial("guide.md", []byte("# C#\nVisible <!-- private --> text\n%%\n# hidden\n%%\nAfter."))
	if err != nil || len(hidden) != 2 || hidden[0].Heading != "C#" || strings.Contains(hidden[0].Text, "private") || hidden[1].Start != 6 || hidden[1].Heading != "C#" {
		t.Fatalf("Markdown comments: %+v %v", hidden, err)
	}
	plain, err := indexMaterial("guide.txt", []byte("PUBLIC RECORD\r\n24. Journal entry\r\n\r\nNext paragraph."))
	if err != nil || len(plain) != 2 || plain[0].Heading != "" || plain[0].Text != "PUBLIC RECORD\n24. Journal entry" || plain[1].Heading != "" || plain[1].Start != 4 {
		t.Fatalf("plain: %+v %v", plain, err)
	}
}

func makeMaterialDOCX(t *testing.T, name, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestIndexSourceDOCX(t *testing.T) {
	x := `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Chapter One</w:t></w:r></w:p>
<w:p/><w:tbl><w:tr><w:tc><w:p><w:r><w:t>Gate &amp; key</w:t><w:tab/><w:t>Open</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Closed</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`
	parts, err := indexMaterial("guide.docx", makeMaterialDOCX(t, "word/document.xml", x))
	if err != nil || len(parts) != 3 || parts[1].Start != 3 || parts[1].End != 3 || parts[1].Heading != "Chapter One" || parts[1].Text != "Gate & key\tOpen" || parts[2].Start != 4 {
		t.Fatalf("DOCX: %+v %v", parts, err)
	}
	for _, b := range [][]byte{makeMaterialDOCX(t, "../word/document.xml", x), makeMaterialDOCX(t, "word/document.xml", "<!DOCTYPE x [<!ENTITY bad SYSTEM 'file:///private'>]>"+x), makeMaterialDOCX(t, "word/document.xml", "<broken>")} {
		if _, err := indexMaterial("guide.docx", b); err == nil {
			t.Fatal("accepted unsafe DOCX")
		}
	}
}

func TestIndexSourceImage(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 12, 20))); err != nil {
		t.Fatal(err)
	}
	parts, err := indexMaterial("map.png", b.Bytes())
	if err != nil || len(parts) != 1 || !strings.Contains(parts[0].Text, "12 × 20") || parts[0].Page != 0 {
		t.Fatalf("image: %+v %v", parts, err)
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 2, 3)), nil); err != nil {
		t.Fatal(err)
	}
	// Synthetic 2×3 red lossless WebP.
	webp, err := base64.StdEncoding.DecodeString("UklGRhwAAABXRUJQVlA4TA8AAAAvAYAAAAcQ/Y/+ByKi/wEA")
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"map.jpeg": jpg.Bytes(), "map.webp": webp} {
		got, err := indexMaterial(name, raw)
		if err != nil || len(got) != 1 || !strings.Contains(got[0].Text, "2 × 3") {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	if _, err := sourceImage(b.Bytes(), "png", 100, 100); err == nil {
		t.Fatal("accepted image above pixel budget")
	}
	for _, fixture := range []struct {
		name string
		raw  []byte
	}{{"map.jpg", b.Bytes()}, {"map.png", b.Bytes()[:32]}, {"map.webp", []byte("fake")}, {"notes.md", []byte{0}}, {"notes.txt", []byte(strings.Repeat("a", maxPartBytes+1))}, {"program.exe", []byte("no")}} {
		if _, err := indexMaterial(fixture.name, fixture.raw); err == nil {
			t.Fatalf("accepted invalid %s", fixture.name)
		}
	}
}

func syntheticSourcePDF(t *testing.T, encrypted bool, permissions byte) []byte {
	t.Helper()
	p := fpdf.New("P", "mm", "A4", "")
	if encrypted {
		p.SetProtection(permissions, "", "owner-pass")
	}
	p.AddPage()
	p.SetFont("Helvetica", "", 12)
	p.CellFormat(100, 8, "Chapter 1: Ruins", "", 1, "", false, 0, "")
	p.CellFormat(100, 8, "A1. Gate", "", 1, "", false, 0, "")
	p.CellFormat(100, 8, "The gate opens.", "", 1, "", false, 0, "")
	p.AddPage()
	p.AddPage()
	p.CellFormat(100, 8, "The chamber continues.", "", 1, "", false, 0, "")
	var out bytes.Buffer
	if err := p.Output(&out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestParseSourcePDFInfo(t *testing.T) {
	for _, tc := range []struct {
		name, info string
		pages      int
	}{
		{"unencrypted", "Pages: 3\nEncrypted: no", 3},
		{"publisher", "Pages: 3\nEncrypted: yes (print:yes copy:yes change:no addNotes:yes algorithm:RC4)", 3},
		{"reordered", "Encrypted: yes (copy:yes algorithm:AES-256 print:yes)\nPages: 2000", maxSourcePages},
		{"no copy", "Pages: 3\nEncrypted: yes (print:yes copy:no)", 0},
		{"no print", "Pages: 3\nEncrypted: yes (print:no copy:yes)", 0},
		{"missing copy", "Pages: 3\nEncrypted: yes (print:yes)", 0},
		{"missing print", "Pages: 3\nEncrypted: yes (copy:yes)", 0},
		{"missing fields", "Pages: 3\nEncrypted: yes", 0},
		{"ambiguous copy", "Pages: 3\nEncrypted: yes (copy:no print:yes copy:yes)", 0},
		{"duplicate print", "Pages: 3\nEncrypted: yes (print:yes copy:yes print:yes)", 0},
		{"misleading field", "Pages: 3\nEncrypted: yes (print:yes nocopy:yes)", 0},
		{"malformed fields", "Pages: 3\nEncrypted: yes (print:yes copy:yes", 0},
		{"missing encryption", "Pages: 3", 0},
		{"duplicate encryption", "Pages: 3\nEncrypted: no\nEncrypted: no", 0},
		{"missing pages", "Encrypted: no", 0},
		{"zero pages", "Pages: 0\nEncrypted: no", 0},
		{"negative pages", "Pages: -1\nEncrypted: no", 0},
		{"too many pages", "Pages: 2001\nEncrypted: no", 0},
		{"invalid pages", "Pages: 3x\nEncrypted: no", 0},
		{"duplicate pages", "Pages: 1\nPages: 3\nEncrypted: no", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages, err := parseSourcePDFInfo(tc.info)
			if pages != tc.pages || (err == nil) != (tc.pages > 0) {
				t.Fatalf("pages = %d, err = %v; want %d", pages, err, tc.pages)
			}
		})
	}
}

func TestIndexSourcePDFAndRender(t *testing.T) {
	for _, command := range []string{"pdfinfo", "pdftotext", "pdftoppm"} {
		if _, err := exec.LookPath(command); err != nil {
			t.Skip("Poppler not installed")
		}
	}
	for _, raw := range [][]byte{syntheticSourcePDF(t, false, 0), syntheticSourcePDF(t, true, fpdf.CnProtectPrint|fpdf.CnProtectCopy|fpdf.CnProtectAnnotForms)} {
		parts, err := indexMaterial("guide.pdf", raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) != 3 || parts[0].Page != 1 || parts[0].Heading != "" || !strings.Contains(parts[0].Text, "A1. Gate\nThe gate opens.") || parts[1].Page != 2 || parts[1].Text != "" || parts[2].Page != 3 || parts[2].Heading != "" || !strings.Contains(parts[2].Text, "The chamber continues.") {
			t.Fatalf("PDF: %+v", parts)
		}
		a := privateTestApp(t)
		tx, err := a.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		digest := hash(raw)
		if err = libraryIndex(tx, digest, digest, raw, parts); err != nil {
			t.Fatal(err)
		}
		for _, invalid := range []SourcePart{{Locator: "line 1"}, {Locator: "page 2", Page: 2}, {Locator: "bad", Page: 2}} {
			if err = libraryIndex(tx, "invalid", "invalid", []byte("not PDF"), []SourcePart{invalid}); err == nil {
				t.Fatal("Accepted empty text part", invalid)
			}
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		var pageCount int
		if err = a.db.QueryRow(`SELECT count(*) FROM library_parts WHERE material=? AND page=2`, digest).Scan(&pageCount); err != nil || pageCount != 1 {
			t.Fatal("Blank page lost", pageCount, err)
		}
		hits, err := a.libraryParts(libraryEntry{Material: digest}, "", 10)
		if err != nil || len(hits) != 2 || hits[1].Page != 3 {
			t.Fatal("Blank page returned as hit or page renumbered", hits, err)
		}
		restricted := libraryEntry{Material: digest, librarySource: librarySource{Restricted: "A1. Gate"}}
		if hits, err := a.libraryParts(restricted, "", 10); err != nil || len(hits) != 0 {
			t.Fatal("Unresolved PDF restriction exposed text", hits, err)
		}
		pngBytes, err := renderSourcePage(raw, 3)
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes)); err != nil || cfg.Width > 1600 || cfg.Height > 1600 {
			t.Fatalf("render: %+v %v", cfg, err)
		}
		blank, err := renderSourcePage(raw, 2)
		if err != nil || bytes.Equal(blank, pngBytes) {
			t.Fatalf("physical page rendering: %v", err)
		}
		if _, err := renderSourcePage(raw, 4); err == nil {
			t.Fatal("out of range page accepted")
		}
	}
	for _, bad := range [][]byte{[]byte("%PDF-1.7\ninvalid"), syntheticSourcePDF(t, true, 0), syntheticSourcePDF(t, true, fpdf.CnProtectPrint), syntheticSourcePDF(t, true, fpdf.CnProtectCopy)} {
		if _, err := indexMaterial("bad.pdf", bad); err == nil {
			t.Fatal("accepted invalid/encrypted PDF")
		}
		if _, err := renderSourcePage(bad, 1); err == nil {
			t.Fatal("rendered invalid/encrypted PDF")
		}
	}
}
