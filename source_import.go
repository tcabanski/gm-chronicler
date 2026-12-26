// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// SourceImport is a metadata-only selection from the campaign's source index or played history.
type SourceImport struct {
	Name, Path, Description, Role string
	Number                        int
}

var (
	sourceLinks    = regexp.MustCompile(`!?\[\[([^\]\n]+)\]\]|!?\[([^\]\n]+)\]\((<[^>\n]+>(?:\s+["'][^\n]*?["'])?|(?:[^()\n]|\([^()\n]*\))+)\)`)
	sourceNumbered = regexp.MustCompile(`^(\d{4}) - (.*)$`)
)

const transcriptSuffix = ".notes-transcript.md"

// Role labels are declarations, not words to extract from link titles or prose.
func declaredSourceRole(text string) string {
	label := strings.ToLower(strings.TrimSpace(text))
	switch label {
	case "played history", "session notes", "campaign history":
		return "history"
	case "session transcripts":
		return "transcript"
	case "errata", "mandatory corrections", "mandatory correction":
		return "correction"
	}
	for _, role := range libraryRoles {
		if label == role || role != "history" && !strings.HasSuffix(role, "s") && label == role+"s" {
			return role
		}
	}
	return ""
}

// Only campaign-local entries or explicitly linked shared RPG material are eligible.
// Bare names search only the selected campaign and RPG Books.
func sourceScoped(path, base string) bool {
	if !releasePath(path) || !strings.HasPrefix(path, "RPG/") {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) > maxSourceDepth+4 {
		return false
	}
	if strings.EqualFold(parts[1], "Campaigns") && (parts[1] != "Campaigns" || len(parts) < 4 || (base != "" && !strings.HasPrefix(path, base+"/"))) {
		return false
	}
	for _, part := range parts[:len(parts)-1] {
		if protectedSourcePathPart(part) {
			return false
		}
	}
	name := parts[len(parts)-1]
	return !strings.HasPrefix(name, ".") && !strings.HasSuffix(name, "~") && !protectedSourceLabel(sourceFileTitle(name))
}

func protectedSourcePathPart(part string) bool {
	return strings.HasPrefix(part, ".") || strings.HasSuffix(part, "~") || protectedSourceLabel(part)
}

func protectedSourceLabel(label string) bool {
	return privateHistoryTitle(label) || backupFileTrailer(label)
}

func sourceImportRoot(vault string) (*os.Root, error) {
	abs, err := filepath.Abs(vault)
	if err != nil {
		return nil, err
	}
	return openReleaseVault(abs)
}

func sourceImportFile(root *os.Root, path string, read bool) ([]byte, error) {
	parent, name, err := releaseParent(root, path, false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("unsafe source file %q", path)
	}
	if !read {
		return nil, nil
	}
	if err := checkMaterialSize(name, info.Size()); err != nil {
		return nil, err
	}
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("source file changed: %q", path)
	}
	if err := checkMaterialSize(name, opened.Size()); err != nil {
		return nil, err
	}
	return readMaterial(name, f)
}

func loadSourceImport(vault string, item SourceImport) ([]byte, error) {
	root, err := sourceImportRoot(vault)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readSourceImport(root, item)
}

func readSourceImport(root *os.Root, item SourceImport) ([]byte, error) {
	if !sourceScoped(item.Path, "") || item.Name != filepath.Base(item.Path) || !supportedMaterial(item.Name) || playedRole(item.Role) && excludedSourceTitle(item.Name) {
		return nil, errors.New("invalid source selection")
	}
	if n, ok := sourceSessionNumber(item.Name, item.Role); ok && n != item.Number {
		return nil, errPlayedNumberMismatch
	}
	// ponytail: metadata does not carry a campaign ID. The caller selects from
	// gatherSources; here enforce canonical RPG paths and reserved history folders.
	parts := strings.Split(item.Path, "/")
	if parts[1] == "Campaigns" {
		for i := 3; i < len(parts)-1; i++ {
			if invalidStandardHistoryPath(item.Path, strings.Join(parts[:i], "/")) {
				return nil, errors.New("invalid history source selection")
			}
		}
	}
	return sourceImportFile(root, item.Path, true)
}

func sourceSessionNumber(name, role string) (int, bool) {
	if !playedRole(role) || !strings.HasSuffix(name, ".md") {
		return 0, false
	}
	match := sourceNumbered.FindStringSubmatch(sourceFileStem(name))
	if match == nil || strings.TrimSpace(match[2]) == "" {
		return 0, false
	}
	n, _ := strconv.Atoi(match[1])
	return n, true
}

func scopedTranscript(s librarySource) bool {
	return s.Role == "transcript" && strings.HasSuffix(strings.ToLower(s.Name), transcriptSuffix)
}

func transcriptFileNumber(name string) (int, bool) {
	n, numbered := sourceSessionNumber(name, "transcript")
	return n, numbered && strings.HasSuffix(name, transcriptSuffix)
}

func legacyZeroTranscript(name string) bool {
	n, numbered := transcriptFileNumber(name)
	return numbered && n == 0 && !excludedSourceTitle(name)
}

func sourceFileStem(name string) string {
	if supportedMaterial(name) {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return strings.TrimSuffix(name, ".notes-transcript")
}

func sourceFileTitle(name string) string {
	stem := sourceFileStem(name)
	if m := sourceNumbered.FindStringSubmatch(stem); m != nil {
		return m[2]
	}
	return stem
}

// Legacy backup trailers are reserved filename metadata.
func backupFileTrailer(title string) bool {
	title = strings.ToLower(strings.TrimSpace(title))
	i := strings.LastIndexByte(title, ' ')
	return i >= 0 && slices.Contains([]string{"backup", "backups", "bak", "copy"}, title[i+1:])
}

func excludedSourceTitle(name string) bool {
	title := sourceFileTitle(name)
	return protectedSourceLabel(title) || excludedHistoryTitle(title)
}

func invalidStandardHistoryPath(path, base string) bool {
	rel := strings.TrimPrefix(path, base+"/")
	if !strings.HasPrefix(rel, "Session Notes/") && !strings.HasPrefix(rel, "Transcripts/") {
		return false
	}
	name := filepath.Base(path)
	_, numbered := sourceSessionNumber(name, "history")
	return filepath.Dir(rel) != "Session Notes" && filepath.Dir(rel) != "Transcripts" || !numbered || excludedSourceTitle(name) || strings.HasPrefix(rel, "Transcripts/") != strings.HasSuffix(name, transcriptSuffix)
}

func newSourceImport(path, role, description string) SourceImport {
	name := filepath.Base(path)
	number, _ := sourceSessionNumber(name, role)
	return SourceImport{Name: name, Path: path, Role: role, Description: description, Number: number}
}

const maxSourceEntries = 20000
const maxSourceDepth = 24

func sourceDirEntries(root *os.Root, remaining int) ([]os.DirEntry, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > remaining {
		return nil, errors.New("source directory entry limit exceeded")
	}
	return entries, nil
}

func localSourcePaths(root *os.Root, base string) ([]string, error) {
	const books = "RPG/RPG Books"
	var paths []string
	remaining := maxSourceEntries
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		if depth > maxSourceDepth {
			return errors.New("source directory depth limit exceeded")
		}
		parent, _, err := releaseParent(root, filepath.Join(dir, "placeholder"), false)
		if dir == books && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		entries, err := sourceDirEntries(parent, remaining)
		parent.Close()
		if err != nil {
			return err
		}
		remaining -= len(entries)
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if !sourceScoped(path, base) {
				continue
			}
			if entry.IsDir() {
				if protectedSourcePathPart(entry.Name()) {
					continue
				}
				if err := walk(path, depth+1); err != nil {
					return err
				}
				continue
			}
			if supportedMaterial(entry.Name()) {
				paths = append(paths, path)
			}
		}
		return nil
	}
	if err := walk(base, 0); err != nil {
		return nil, err
	}
	// The optional shared book root uses the same depth and entry budget.
	err := walk(books, 0)
	return paths, err
}

// Gather only metadata. The index is the only source whose contents are read here.
func gatherSources(vault, folder string) ([]SourceImport, error) {
	base, err := campaignPath(folder)
	if err != nil {
		return nil, err
	}
	if !sourceScoped(base+"/Sources.md", base) {
		return nil, errors.New("invalid source campaign folder")
	}
	root, err := sourceImportRoot(vault)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	campaign, _, err := releaseParent(root, filepath.Join(base, "Sources.md"), false)
	if err != nil {
		return nil, err
	}
	defer campaign.Close()
	out := []SourceImport{}
	seen := map[string]int{}
	add := func(item SourceImport) {
		if i, ok := seen[item.Path]; ok {
			if out[i].Description == "" {
				out[i].Description = item.Description
			}
			return
		}
		seen[item.Path] = len(out)
		out = append(out, item)
	}
	// Authoritative standard history is admitted independently of index descriptions.
	aggregate := filepath.Join(base, "Session Notes.md")
	if _, err := sourceImportFile(root, aggregate, false); err == nil {
		add(newSourceImport(aggregate, "history", ""))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	quarantined := make(map[string]bool)
	for _, dir := range []string{"Session Notes", "Transcripts"} {
		parent, _, err := releaseParent(campaign, filepath.Join(dir, "placeholder"), false)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entries, err := sourceDirEntries(parent, maxSourceEntries)
		parent.Close()
		if err != nil {
			return nil, err
		}
		var candidates []SourceImport
		counts := make(map[int]int)
		for _, entry := range entries {
			name := entry.Name()
			role := "history"
			if strings.HasSuffix(name, transcriptSuffix) {
				role = "transcript"
			}
			path := filepath.Join(base, dir, name)
			if invalidStandardHistoryPath(path, base) || !sourceScoped(path, base) {
				continue
			}
			if !entry.Type().IsRegular() {
				return nil, fmt.Errorf("unsafe history source %q", path)
			}
			item := newSourceImport(path, role, "")
			counts[item.Number]++
			candidates = append(candidates, item)
		}
		for _, item := range candidates {
			if counts[item.Number] != 1 {
				quarantined[item.Path] = true // No authority to pick among competing files.
				continue
			}
			add(item)
		}
	}
	index := filepath.Join(base, "Sources.md")
	data, err := sourceImportFile(root, index, true)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > MaxContextBytes {
		return nil, errors.New("source index exceeds size limit")
	}
	text, err := sourceText(data)
	if err != nil || strings.Count(text, "\n") >= maxMaterialLines {
		return nil, errors.New("invalid or oversized source index text")
	}
	// Do not recursively open linked files. Scan metadata only if a bare wikilink requires it.
	var local []string
	var scanned bool
	localPaths := func() ([]string, error) {
		if !scanned {
			local, err = localSourcePaths(root, base)
			scanned = true
		}
		return local, err
	}
	fragments := map[int][]string{}
	blocked := make(map[string]bool)
	section := ""
	var privateHeadings, planningHeadings [6]bool
	fence, comment := "", ""
	front, first := false, true
	remainingLinks := 2000
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if first && line != "" {
			first, front = false, line == "---"
			if front {
				continue
			}
		}
		if front {
			front = line != "---" && line != "..."
			continue
		}
		if fence != "" {
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if comment == "" && (strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")) {
			fence = line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
			continue
		}
		visible := strings.TrimSpace(materialVisibleLine(line, &comment))
		level, label := 0, ""
		if h := historyHeading.FindStringSubmatch(visible); h != nil {
			level, label = len(h[1]), materialClosingHashes.ReplaceAllString(h[2], "")
		} else if visible != "" && i+1 < len(lines) && materialSetext.MatchString(lines[i+1]) {
			level, label = 2, visible
			if strings.HasPrefix(strings.TrimSpace(lines[i+1]), "=") {
				level = 1
			}
		}
		if level > 0 {
			section = declaredSourceRole(label)
			privateHeadings[level-1] = excludedHistoryTitle(label) && section != "planning" || visible != line
			planningHeadings[level-1] = section == "planning"
			clear(privateHeadings[level:])
			clear(planningHeadings[level:])
			continue
		}
		if visible == "" {
			continue
		}
		if historyHTML.MatchString(visible) {
			return nil, errors.New("raw HTML in source index; use Markdown links and sections")
		}
		private := slices.Contains(privateHeadings[:], true)
		planning := slices.Contains(planningHeadings[:], true)
		line = visible
		links := sourceLinks.FindAllStringSubmatch(line, remainingLinks+1)
		if len(links) > remainingLinks {
			return nil, errors.New("source index exceeds link limit")
		}
		remainingLinks -= len(links)
		declaration := strings.Trim(sourceLinks.ReplaceAllString(line, ""), "-–—*| \t")
		lineDescription := strings.Trim(declaration, ": \t")
		for _, match := range links {
			link, alias := match[1], ""
			wiki := link != ""
			if wiki {
				link, alias, _ = strings.Cut(link, "|")
			} else {
				link, alias = match[3], match[2]
				if strings.HasPrefix(link, "<") {
					link, _, _ = strings.Cut(strings.TrimPrefix(link, "<"), ">")
				} else {
					for _, delimiter := range []string{` "`, ` '`} {
						if before, _, ok := strings.Cut(link, delimiter); ok {
							link = before
							break
						}
					}
				}
			}
			path, err := resolveSourceImport(root, base, localPaths, link, wiki)
			if err != nil {
				return nil, err
			}
			if path == "" || path == index || quarantined[path] || invalidStandardHistoryPath(path, base) {
				continue
			}
			if private {
				blocked[path] = true
				continue
			}
			description := lineDescription
			if description == "" {
				description = strings.TrimSpace(alias)
			}
			role := section
			label, explicit := strings.CutPrefix(strings.ToLower(declaration), "role:")
			if explicit {
				role = strings.TrimSpace(label)
				if privateHistoryTitle(role) || excludedHistoryTitle(role) && role != "planning" {
					blocked[path] = true
					continue
				}
				if len(links) != 1 || !slices.Contains(libraryRoles, role) {
					role = ""
				}
			}
			if planning {
				role = "planning"
			}
			if playedRole(role) {
				if excludedSourceTitle(filepath.Base(path)) {
					continue
				}
				switch strings.ToLower(filepath.Ext(path)) {
				case ".md", ".markdown", ".txt":
					if !strings.HasPrefix(path, base+"/") {
						role = "reference"
					}
				default:
					role = "reference"
				}
			}
			if role == "" {
				role = "reference"
			}
			if i, ok := seen[path]; ok && playedRole(out[i].Role) && !playedRole(role) && (section != "" || explicit || planning) {
				// A contradictory declaration cannot refresh an existing played assignment.
				blocked[path] = true
				continue
			}
			add(newSourceImport(path, role, description))
			if _, fragment, ok := strings.Cut(strings.TrimSpace(link), "#"); ok && fragment != "" {
				// Path remains the actual file path, not a fragment-bearing link.
				i := seen[path]
				fragments[i] = append(fragments[i], "#"+fragment)
			}
		}
	}
	// Join once per file and bound copies of descriptions shared by many links.
	if front || fence != "" || comment != "" {
		return nil, errors.New("unterminated source index frontmatter, comment or code fence")
	}
	descriptionBytes := 0
	for i, refs := range fragments {
		label := strings.Join(refs, " ")
		descriptionBytes += len(out[i].Description) + len(label) + 1
		if descriptionBytes > maxMaterialBytes {
			return nil, errors.New("source descriptions exceed size limit")
		}
		out[i].Description = strings.TrimSpace(out[i].Description + " " + label)
	}
	out = slices.DeleteFunc(out, func(item SourceImport) bool { return blocked[item.Path] })
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func resolveSourceImport(root *os.Root, base string, localPaths func() ([]string, error), link string, wiki bool) (string, error) {
	link, _, _ = strings.Cut(strings.TrimSpace(link), "#")
	if !wiki {
		var err error
		link, err = url.PathUnescape(link)
		if err != nil {
			return "", errors.New("invalid source link encoding")
		}
	}
	link = strings.TrimSpace(link)
	if link == "" || strings.Contains(link, ":") || strings.HasPrefix(link, "//") {
		return "", nil
	} // external or same-note link
	if filepath.IsAbs(link) || strings.ContainsAny(link, "\\\x00") {
		return "", fmt.Errorf("invalid source link %q", link)
	}
	if filepath.Ext(link) != "" && !supportedMaterial(link) {
		return "", nil
	}
	var matches []string
	if !strings.Contains(link, "/") {
		if !sourceScoped(filepath.Join(base, link), base) {
			return "", nil
		}
		local, err := localPaths()
		if err != nil {
			return "", err
		}
		for _, path := range local {
			name := filepath.Base(path)
			if strings.EqualFold(name, link) || (filepath.Ext(link) == "" && strings.EqualFold(strings.TrimSuffix(name, filepath.Ext(name)), link)) {
				matches = append(matches, path)
			}
		}
	} else {
		path := link
		if !strings.HasPrefix(path, "RPG/") {
			path = filepath.Join(base, path)
		}
		if !sourceScoped(path, base) {
			return "", nil
		}
		candidates := []string{path}
		if filepath.Ext(path) == "" {
			candidates = nil
			for _, ext := range []string{".md", ".markdown", ".txt", ".pdf", ".docx", ".png", ".jpg", ".jpeg", ".webp"} {
				candidates = append(candidates, path+ext, path+strings.ToUpper(ext))
			}
		}
		for _, candidate := range candidates {
			if _, err := sourceImportFile(root, candidate, false); err == nil {
				matches = append(matches, candidate)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
		}
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous source link %q", link)
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("source link not found %q", link)
	}
	if _, err := sourceImportFile(root, matches[0], false); err != nil {
		return "", err
	}
	return matches[0], nil
}
