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
	sourceLinks     = regexp.MustCompile(`!?\[\[([^\]\n]+)\]\]|!?\[([^\]\n]+)\]\((<[^>\n]+>(?:\s+["'][^\n]*?["'])?|(?:[^()\n]|\([^()\n]*\))+)\)`)
	sourceSession   = regexp.MustCompile(`^(\d{4}) - .+\.md$`)
	sourceVariant   = regexp.MustCompile(`(?i)(^|[^a-z0-9])(backups?|bak|copy|draft|prep|preparation|planning|outline|future|upcoming|template|variants?|alternate|alternative|teaser|snarky|dramatic|limericks?)([^a-z0-9]|$)`)
	sourcePrivate   = regexp.MustCompile(`(?i)(^|[^a-z0-9])(private|personal|secret|secrets|credentials|passwords|backup|backups|bak|trash)([^a-z0-9]|$)`)
	sourceRoleWords = []struct {
		role  string
		words *regexp.Regexp
	}{
		{"adaptation", regexp.MustCompile(`\b(adaptations?|adapted)\b`)},
		{"ruling", regexp.MustCompile(`\brulings?\b`)},
		{"homebrew", regexp.MustCompile(`\b(homebrew|house rules?)\b`)},
		{"guide", regexp.MustCompile(`\bguides?\b`)},
		{"adventure", regexp.MustCompile(`\b(adventures?|modules?|campaign book)\b`)},
		{"setting", regexp.MustCompile(`\b(settings?|world-building|worldbuilding|gazetteers?|lore)\b`)},
		{"supplement", regexp.MustCompile(`\bsupplements?\b`)},
		{"character", regexp.MustCompile(`\b(characters?|cast|npcs?)\b`)},
		{"hooks", regexp.MustCompile(`\bhooks?\b`)},
		{"rules", regexp.MustCompile(`\b(rules?|rulebooks?|mechanics)\b`)},
		{"handout", regexp.MustCompile(`\bhandouts?\b`)},
		{"map", regexp.MustCompile(`\bmaps?\b`)},
		{"method", regexp.MustCompile(`\b(methods?|methodology|techniques?)\b`)},
		{"planning", regexp.MustCompile(`\b(plans?|planning|prep|preparation|outlines?)\b`)},
		{"reference", regexp.MustCompile(`\breferences?\b`)},
	}
)

func sourceRole(text string) string {
	text = strings.ToLower(text)
	for _, r := range sourceRoleWords {
		if r.words.MatchString(text) {
			return r.role
		}
	}
	return ""
}

// Privileged roles require an explicit label/heading, not a word in an arbitrary title.
func declaredSourceRole(text string) string {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "history", "played history", "session notes", "campaign history":
		return "history"
	case "transcript", "transcripts", "session transcripts":
		return "transcript"
	case "correction", "corrections", "errata", "mandatory corrections", "mandatory correction":
		return "correction"
	case "campaign book":
		return "adventure"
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
	for _, part := range parts {
		if strings.HasPrefix(part, ".") || sourcePrivate.MatchString(part) || strings.HasSuffix(part, "~") {
			return false
		}
	}
	return true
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
	if !sourceScoped(item.Path, "") || item.Name != filepath.Base(item.Path) || !supportedMaterial(item.Name) || ((item.Role == "history" || item.Role == "transcript") && sourceVariantName(item.Name)) {
		return nil, errors.New("invalid source selection")
	}
	// ponytail: metadata does not carry a campaign ID. The caller selects from
	// gatherSources; here enforce canonical RPG paths and reserved history folders.
	parts := strings.Split(item.Path, "/")
	if parts[1] == "Campaigns" {
		for i := 3; i < len(parts)-1; i++ {
			if sourceHistoryVariant(item.Path, strings.Join(parts[:i], "/")) {
				return nil, errors.New("invalid history source selection")
			}
		}
	}
	root, err := sourceImportRoot(vault)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return sourceImportFile(root, item.Path, true)
}

func sourceVariantName(name string) bool {
	if sourceVariant.MatchString(name) {
		return true
	}
	// Old and Plan can be ordinary title words; reject explicit status labels.
	title := strings.TrimSuffix(strings.TrimSuffix(name, ".md"), ".notes-transcript")
	for _, segment := range historyTitleBoundary.Split(title, -1) {
		if strings.EqualFold(strings.TrimSpace(segment), "old") || strings.EqualFold(strings.TrimSpace(segment), "plan") {
			return true
		}
	}
	return false
}

func standardSourceSession(name string) bool {
	return sourceSession.MatchString(name) && !sourceVariantName(name)
}

func sourceSessionNumber(name, role string) (int, bool) {
	if !playedRole(role) || sourceVariantName(name) {
		return 0, false
	}
	match := sourceSession.FindStringSubmatch(name)
	if match == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(match[1])
	return n, true
}

func legacyZeroTranscript(name string) bool {
	n, numbered := sourceSessionNumber(name, "transcript")
	title, suffix := strings.CutSuffix(strings.TrimPrefix(name, "0000 - "), ".notes-transcript.md")
	return numbered && n == 0 && suffix && strings.TrimSpace(title) != "" && !historyNonPlayedTitle(title)
}

func sourceHistoryVariant(path, base string) bool {
	rel := strings.TrimPrefix(path, base+"/")
	if !strings.HasPrefix(rel, "Session Notes/") && !strings.HasPrefix(rel, "Transcripts/") {
		return false
	}
	name := filepath.Base(path)
	return filepath.Dir(rel) != "Session Notes" && filepath.Dir(rel) != "Transcripts" || !standardSourceSession(name) || strings.HasPrefix(rel, "Transcripts/") != strings.HasSuffix(name, ".notes-transcript.md")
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
		for _, entry := range entries {
			name := entry.Name()
			role := "history"
			if strings.HasSuffix(name, ".notes-transcript.md") {
				role = "transcript"
			}
			path := filepath.Join(base, dir, name)
			if (dir == "Transcripts") != (role == "transcript") || !standardSourceSession(name) || !sourceScoped(path, base) {
				continue
			}
			if !entry.Type().IsRegular() {
				return nil, fmt.Errorf("unsafe history source %q", path)
			}
			add(newSourceImport(path, role, ""))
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
	var headings [6]string
	var privateHeadings [6]bool
	fence, comment := "", ""
	front, first := false, true
	remainingLinks := 2000
	for _, line := range strings.Split(text, "\n") {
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
		if comment != "" {
			if _, rest, ok := strings.Cut(line, comment); ok {
				line, comment = rest, ""
			} else {
				continue
			}
		}
		for _, pair := range [][2]string{{"<!--", "-->"}, {"%%", "%%"}} {
			for {
				before, rest, ok := strings.Cut(line, pair[0])
				if !ok {
					break
				}
				_, rest, ok = strings.Cut(rest, pair[1])
				if !ok {
					line, comment = before, pair[1]
					break
				}
				line = before + rest
			}
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			if fence == "" {
				fence = line[:3]
			} else if strings.HasPrefix(line, fence) {
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		if level := len(line) - len(strings.TrimLeft(line, "#")); level > 0 && level <= 6 && len(line) > level && line[level] == ' ' {
			headings[level-1] = declaredSourceRole(line[level:])
			if headings[level-1] == "" {
				headings[level-1] = sourceRole(line[level:])
			}
			privateHeadings[level-1] = sourcePrivate.MatchString(line[level:])
			clear(headings[level:])
			clear(privateHeadings[level:])
		}
		private := false
		for _, p := range privateHeadings {
			private = private || p
		}
		if private {
			continue
		}
		section := ""
		for _, role := range headings {
			if role != "" {
				section = role
			}
		}
		links := sourceLinks.FindAllStringSubmatch(line, remainingLinks+1)
		if len(links) > remainingLinks {
			return nil, errors.New("source index exceeds link limit")
		}
		remainingLinks -= len(links)
		lineDescription := strings.Trim(strings.TrimSpace(sourceLinks.ReplaceAllString(line, "")), "-–—*:| \t")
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
			if path == "" || path == index || sourceHistoryVariant(path, base) {
				continue
			}
			description := lineDescription
			if description == "" {
				description = strings.TrimSpace(alias)
			}
			role := declaredSourceRole(alias)
			if role == "" {
				role = declaredSourceRole(lineDescription)
			}
			if role == "" {
				role = section
			}
			if role == "" {
				role = sourceRole(description)
			}
			if role == "history" || role == "transcript" {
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
				role = sourceRole(filepath.Base(path))
			}
			if role == "" {
				role = sourceRole(filepath.Dir(path))
			}
			if role == "" {
				role = "reference"
			}
			if (role == "history" || role == "transcript") && sourceVariantName(filepath.Base(path)) {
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
	descriptionBytes := 0
	for i, refs := range fragments {
		label := strings.Join(refs, " ")
		descriptionBytes += len(out[i].Description) + len(label) + 1
		if descriptionBytes > maxMaterialBytes {
			return nil, errors.New("source descriptions exceed size limit")
		}
		out[i].Description = strings.TrimSpace(out[i].Description + " " + label)
	}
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
