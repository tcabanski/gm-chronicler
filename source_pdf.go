// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const maxSourcePages = 2000

type materialOutput struct {
	buf   bytes.Buffer
	limit int
}

func (b *materialOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, errors.New("PDF output exceeds limit")
	}
	return b.buf.Write(p)
}

func sourcePDFCommand(ctx context.Context, raw []byte, limit int, command string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = []string{"LC_ALL=C", "HOME=/nonexistent", "XDG_CACHE_HOME=/nonexistent"}
	cmd.Stdin = bytes.NewReader(raw)
	out := &materialOutput{limit: limit}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s failed: %w", command, err)
	}
	return out.buf.Bytes(), nil
}

func sourcePDFPages(ctx context.Context, raw []byte) (int, error) {
	if err := checkMaterialSize("source.pdf", int64(len(raw))); err != nil {
		return 0, err
	}
	if !bytes.HasPrefix(raw, []byte("%PDF-")) {
		return 0, errors.New("invalid PDF material")
	}
	info, err := sourcePDFCommand(ctx, raw, 128<<10, "pdfinfo", "-")
	if err != nil {
		return 0, err
	}
	return parseSourcePDFInfo(string(info))
}

func parseSourcePDFInfo(info string) (int, error) {
	pages, permitted := 0, false
	for _, line := range strings.Split(info, "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "Pages":
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if pages != 0 || err != nil || n <= 0 || n > maxSourcePages {
				return 0, errors.New("invalid PDF page count")
			}
			pages = n
		case "Encrypted":
			if permitted || !sourcePDFPermissions(strings.TrimSpace(value)) {
				return 0, errors.New("PDF copying or printing not explicitly permitted")
			}
			permitted = true
		}
	}
	if !permitted || pages == 0 {
		return 0, errors.New("missing PDF permissions or page count")
	}
	return pages, nil
}

func sourcePDFPermissions(value string) bool {
	if value == "no" {
		return true
	}
	fields, ok := strings.CutPrefix(value, "yes (")
	if !ok {
		return false
	}
	fields, ok = strings.CutSuffix(fields, ")")
	if !ok || strings.ContainsAny(fields, "()") {
		return false
	}
	permissions := make(map[string]string)
	for _, field := range strings.Fields(fields) {
		key, val, ok := strings.Cut(field, ":")
		if !ok || key == "" || val == "" || strings.Contains(val, ":") || permissions[key] != "" {
			return false
		}
		permissions[key] = val
	}
	return permissions["print"] == "yes" && permissions["copy"] == "yes"
}

func indexSourcePDF(raw []byte) ([]SourcePart, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	count, err := sourcePDFPages(ctx, raw)
	if err != nil {
		return nil, err
	}
	// Default reading order, not physical layout or content-stream order. Form feeds delimit physical pages, even when blank.
	out, err := sourcePDFCommand(ctx, raw, maxPDFText, "pdftotext", "-enc", "UTF-8", "-eol", "unix", "-", "-")
	if err != nil {
		return nil, err
	}
	text, err := sourceText(out)
	if err != nil {
		return nil, err
	}
	if strings.Count(text, "\f") > count {
		return nil, errors.New("PDF text does not match physical page count")
	}
	pages := strings.Split(text, "\f")
	if len(pages) == count+1 && strings.TrimSpace(pages[count]) == "" {
		pages = pages[:count]
	}
	if len(pages) != count {
		return nil, errors.New("PDF text does not match physical page count")
	}
	var b materialBlocks
	lineCount := 0
	for i, page := range pages {
		b.page = i + 1
		before := len(b.parts)
		lineCount += strings.Count(page, "\n") + 1
		if lineCount > maxPDFLines {
			return nil, errors.New("PDF exceeds line limit")
		}
		for j, line := range strings.Split(page, "\n") {
			if err := b.line(line, j+1, materialPrintedHeading(line), strings.TrimSpace(line)); err != nil {
				return nil, err
			}
		}
		if err := b.flush(); err != nil {
			return nil, err
		}
		if len(b.parts) == before {
			// Keep image-only and blank pages addressable, without claiming extracted text.
			if len(b.parts) >= maxPDFParts {
				return nil, errors.New("material exceeds part limit")
			}
			locator := fmt.Sprintf("page %d", i+1)
			b.total += len(locator)
			if b.total > maxPDFIndexed {
				return nil, errors.New("material exceeds indexed size limit")
			}
			b.parts = append(b.parts, SourcePart{Locator: locator, Page: i + 1})
		}
	}
	return b.parts, nil
}

func renderSourcePage(raw []byte, page int) ([]byte, error) {
	if page < 1 || page > maxSourcePages {
		return nil, errors.New("invalid physical PDF page")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	count, err := sourcePDFPages(ctx, raw)
	if err != nil {
		return nil, err
	}
	if page > count {
		return nil, errors.New("PDF page out of range")
	}
	n := strconv.Itoa(page)
	out, err := sourcePDFCommand(ctx, raw, 12<<20, "pdftoppm", "-f", n, "-l", n, "-scale-to", "1600", "-png", "-singlefile", "-")
	if err != nil {
		return nil, err
	}
	if _, err := sourceImage(out, "png", 1600, 1600*1600); err != nil {
		return nil, err
	}
	return out, nil
}
