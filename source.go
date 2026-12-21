// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxArchiveBytes  = 16 << 30
	MaxArchiveFiles  = 10000
	MaxSubtitleBytes = 16 << 20
	MaxInfoBytes     = 1 << 20
	MaxContextBytes  = 2 << 20
	MaxContextFiles  = 100
	MaxCues          = 100000
)

type Identity struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

type CraigInfo struct {
	RecordingID string     `json:"recording_id"`
	Guild       Identity   `json:"guild"`
	Channel     Identity   `json:"channel"`
	Requester   Identity   `json:"requester"`
	StartTime   time.Time  `json:"start_time"`
	Tracks      []Identity `json:"tracks"`
}

type Cue struct {
	Number  string        `json:"number"`
	Start   time.Duration `json:"start"`
	End     time.Duration `json:"end"`
	Speaker string        `json:"speaker"`
	Text    string        `json:"text"`
	Raw     string        `json:"raw"`
}

type Source struct {
	Format string    `json:"format"`
	Info   CraigInfo `json:"info"`
	Cues   []Cue     `json:"cues"`
}

type ContextNote struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// LoadSource reads standalone subtitles or a Craig ZIP without extracting files.
func LoadSource(filename string) (Source, error) {
	var source Source
	stat, err := os.Stat(filename)
	if err != nil || !stat.Mode().IsRegular() {
		return source, errors.New("source must be a regular file")
	}
	file, err := os.Open(filename)
	if err != nil {
		return source, errors.New("cannot open source")
	}
	defer file.Close()
	stat, err = file.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return source, errors.New("source must be a regular file")
	}
	return parseSourceReader(file, stat.Size(), filepath.Ext(filename))
}

// ParseSource accepts downloaded or uploaded bytes with a ZIP, SRT or VTT format hint.
func ParseSource(data []byte, format string) (Source, error) {
	return parseSourceReader(bytes.NewReader(data), int64(len(data)), format)
}

func parseSourceReader(reader interface {
	io.Reader
	io.ReaderAt
}, size int64, format string) (Source, error) {
	var source Source
	format = strings.TrimPrefix(strings.ToLower(format), ".")
	if format != "zip" {
		if format != "vtt" && format != "srt" {
			return source, errors.New("source must be ZIP, VTT or SRT")
		}
		data, err := boundedRead(reader, MaxSubtitleBytes)
		if err != nil {
			return source, err
		}
		source.Format = strings.TrimPrefix(format, ".")
		source.Cues, err = ParseSubtitles(data, format)
		return source, err
	}
	if size > MaxArchiveBytes {
		return source, errors.New("archive exceeds size limit")
	}
	archive, err := zip.NewReader(reader, size)
	if err != nil {
		return source, errors.New("invalid ZIP archive")
	}
	if len(archive.File) > MaxArchiveFiles {
		return source, errors.New("archive exceeds entry limit")
	}
	var info, vtt, srt []*zip.File
	for _, entry := range archive.File {
		if !entry.Mode().IsRegular() {
			continue
		}
		// Paths are inspected only for file type, never used as labels or extracted.
		name := strings.ToLower(path.Base(entry.Name))
		ignore := false
		for _, component := range strings.Split(strings.ToLower(path.Dir(entry.Name)), "/") {
			if component == "raw" || strings.HasSuffix(component, ".raw") {
				ignore = true
				break
			}
		}
		if ignore {
			continue
		}
		switch {
		case name == "info.txt":
			info = append(info, entry)
		case strings.HasSuffix(name, ".vtt"):
			vtt = append(vtt, entry)
		case strings.HasSuffix(name, ".srt"):
			srt = append(srt, entry)
		}
	}
	if len(info) != 1 {
		return source, errors.New("archive must contain exactly one info.txt")
	}
	data, err := readArchiveEntry(info[0], MaxInfoBytes)
	if err != nil {
		return source, err
	}
	source.Info, err = ParseCraigInfo(data)
	if err != nil {
		return source, err
	}
	selected, format := vtt, ".vtt"
	if len(selected) == 0 {
		selected, format = srt, ".srt"
	}
	if len(selected) != 1 {
		return source, errors.New("archive must contain exactly one preferred subtitle file")
	}
	data, err = readArchiveEntry(selected[0], MaxSubtitleBytes)
	if err != nil {
		return source, err
	}
	source.Format = strings.TrimPrefix(format, ".")
	source.Cues, err = ParseSubtitles(data, format)
	return source, err
}

func boundedRead(reader io.Reader, limit int64) ([]byte, error) {
	if limit < 0 || limit >= 1<<63-1 {
		return nil, errors.New("invalid input limit")
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, errors.New("cannot read input")
	}
	if int64(len(data)) > limit {
		return nil, errors.New("input exceeds size limit")
	}
	return data, nil
}

func readArchiveEntry(entry *zip.File, limit int64) ([]byte, error) {
	if entry.UncompressedSize64 > uint64(limit) {
		return nil, errors.New("archive text exceeds size limit")
	}
	reader, err := entry.Open()
	if err != nil {
		return nil, errors.New("cannot open archive text")
	}
	defer reader.Close()
	return boundedRead(reader, limit)
}

func sourceText(data []byte) (string, error) {
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", errors.New("input must be UTF-8 text without NUL characters")
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), nil
}

var identityPattern = regexp.MustCompile(`^(.+?)\s*\(([0-9]+)\)$`)

func parseIdentity(text string) (Identity, error) {
	m := identityPattern.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil || strings.TrimSpace(m[1]) == "" {
		return Identity{}, errors.New("invalid Craig identity")
	}
	return Identity{Name: strings.TrimSpace(m[1]), ID: m[2]}, nil
}

// ParseCraigInfo parses the tab-separated Craig info.txt, including continued tracks.
func ParseCraigInfo(data []byte) (CraigInfo, error) {
	var info CraigInfo
	if len(data) > MaxInfoBytes {
		return info, errors.New("Craig info exceeds size limit")
	}
	text, err := sourceText(data)
	if err != nil {
		return info, err
	}
	inTracks := false
	seen := make(map[string]bool)
	for _, raw := range strings.Split(text, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		key, value, ok := strings.Cut(raw, "\t")
		if !ok {
			key, value, ok = strings.Cut(raw, ":")
		}
		if !ok && strings.HasPrefix(raw, "Recording ") {
			key, value, ok = strings.Cut(raw, " ")
		}
		if !ok {
			if inTracks {
				key, value = "", raw
			} else {
				continue
			}
		}
		key = strings.ToLower(strings.Trim(strings.TrimSpace(key), ":"))
		value = strings.TrimSpace(value)
		if key == "recording id" {
			key = "recording"
		}
		switch key {
		case "recording", "guild", "channel", "requester", "start time":
			if seen[key] {
				return info, errors.New("duplicate Craig metadata field")
			}
			seen[key] = true
			inTracks = false
			switch key {
			case "recording":
				info.RecordingID = value
			case "guild":
				info.Guild, err = parseIdentity(value)
			case "channel":
				info.Channel, err = parseIdentity(value)
			case "requester":
				info.Requester, err = parseIdentity(value)
			case "start time":
				info.StartTime, err = time.Parse(time.RFC3339, value)
			}
		case "tracks", "track":
			inTracks = true
			fallthrough
		case "":
			if inTracks && value != "" {
				for _, entry := range strings.Split(value, "\t") {
					if strings.TrimSpace(entry) == "" {
						continue
					}
					track, trackErr := parseIdentity(entry)
					if trackErr != nil {
						return info, trackErr
					}
					info.Tracks = append(info.Tracks, track)
				}
			}
		default:
			if inTracks && identityPattern.MatchString(strings.TrimSpace(raw)) {
				track, trackErr := parseIdentity(raw)
				if trackErr != nil {
					return info, trackErr
				}
				info.Tracks = append(info.Tracks, track)
			}
		}
		if err != nil {
			return info, errors.New("invalid Craig metadata field")
		}
	}
	if info.RecordingID == "" || info.StartTime.IsZero() || info.Guild.ID == "" || info.Channel.ID == "" || info.Requester.ID == "" || len(info.Tracks) == 0 {
		return info, errors.New("incomplete Craig metadata")
	}
	return info, nil
}

var (
	timingPattern       = regexp.MustCompile(`^\s*(\S+)\s+-->\s+(\S+)(?:\s+.*)?$`)
	timestampPattern    = regexp.MustCompile(`^(?:(\d{2,6}):)?([0-5]\d):([0-5]\d)[.,](\d{3})$`)
	voicePattern        = regexp.MustCompile(`(?i)<v(?:\.[^\s>]+)*\s+([^>]+)>`)
	markupPattern       = regexp.MustCompile(`(?i)</?(?:v|c|i|b|u|ruby|rt|lang)(?:[.\s][^>]*)?>|<(?:\d{2,6}:)?[0-5]\d:[0-5]\d[.,]\d{3}>`)
	labelPattern        = regexp.MustCompile(`^([^:\n]{1,128}):[ \t]*(.*)$`)
	bracketLabelPattern = regexp.MustCompile(`^\[([^\]\n]{1,128})\]:?[ \t]*(.*)$`)
)

func subtitleTime(text string) (time.Duration, error) {
	m := timestampPattern.FindStringSubmatch(text)
	if m == nil {
		return 0, errors.New("invalid subtitle timestamp")
	}
	hours, _ := strconv.ParseInt(m[1], 10, 64)
	minutes, _ := strconv.ParseInt(m[2], 10, 64)
	seconds, _ := strconv.ParseInt(m[3], 10, 64)
	millis, _ := strconv.ParseInt(m[4], 10, 64)
	totalMillis := ((hours*60+minutes)*60+seconds)*1000 + millis
	if totalMillis > (1<<63-1)/int64(time.Millisecond) {
		return 0, errors.New("subtitle timestamp exceeds range")
	}
	return time.Duration(totalMillis) * time.Millisecond, nil
}

// ParseSubtitles preserves file order, cue IDs and overlapping intervals; it never merges cues.
func ParseSubtitles(data []byte, format string) ([]Cue, error) {
	if len(data) > MaxSubtitleBytes {
		return nil, errors.New("subtitles exceed size limit")
	}
	text, err := sourceText(data)
	if err != nil {
		return nil, err
	}
	format = strings.TrimPrefix(strings.ToLower(format), ".")
	if format != "vtt" && format != "srt" {
		return nil, errors.New("unsupported subtitle format")
	}
	lines := strings.Split(text, "\n")
	if format == "vtt" {
		header := strings.TrimSpace(lines[0])
		if header != "WEBVTT" && !strings.HasPrefix(header, "WEBVTT ") && !strings.HasPrefix(header, "WEBVTT\t") {
			return nil, errors.New("missing WEBVTT header")
		}
		lines = lines[1:]
		for len(lines) > 0 && strings.TrimSpace(lines[0]) != "" {
			lines = lines[1:]
		}
	}
	var cues []Cue
	for i := 0; i < len(lines); {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		start := i
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			i++
		}
		block := lines[start:i]
		head := strings.TrimSpace(block[0])
		if format == "vtt" && (head == "NOTE" || strings.HasPrefix(head, "NOTE ") || strings.HasPrefix(head, "NOTE\t") || head == "STYLE" || head == "REGION") {
			continue
		}
		if len(cues) >= MaxCues {
			return nil, errors.New("subtitles exceed cue limit")
		}
		cue := Cue{Number: strconv.Itoa(len(cues) + 1)}
		if !strings.Contains(head, "-->") {
			cue.Number = head
			block = block[1:]
		} else if format == "srt" {
			return nil, fmt.Errorf("missing SRT cue number at cue %d", len(cues)+1)
		}
		if format == "srt" {
			if number, err := strconv.ParseUint(cue.Number, 10, 64); err != nil || number == 0 {
				return nil, fmt.Errorf("invalid SRT cue number at cue %d", len(cues)+1)
			}
		}
		if len(block) == 0 {
			return nil, fmt.Errorf("missing timing at cue %d", len(cues)+1)
		}
		timing := timingPattern.FindStringSubmatch(block[0])
		if timing == nil {
			return nil, fmt.Errorf("invalid timing at cue %d", len(cues)+1)
		}
		cue.Start, err = subtitleTime(timing[1])
		if err != nil {
			return nil, fmt.Errorf("invalid start at cue %d", len(cues)+1)
		}
		cue.End, err = subtitleTime(timing[2])
		if err != nil || cue.End < cue.Start {
			return nil, fmt.Errorf("invalid end at cue %d", len(cues)+1)
		}
		payload := strings.Join(block[1:], "\n")
		cue.Raw = payload
		for _, voice := range voicePattern.FindAllStringSubmatch(payload, -1) {
			label := strings.TrimSpace(html.UnescapeString(voice[1]))
			if cue.Speaker != "" && cue.Speaker != label {
				return nil, fmt.Errorf("multiple distinct voices at cue %d", len(cues)+1)
			}
			cue.Speaker = label
		}
		cue.Text = strings.TrimSpace(html.UnescapeString(markupPattern.ReplaceAllString(payload, "")))
		if cue.Speaker == "" {
			first, rest, _ := strings.Cut(cue.Text, "\n")
			label := bracketLabelPattern.FindStringSubmatch(first)
			if label == nil {
				label = labelPattern.FindStringSubmatch(first)
			}
			if label != nil {
				cue.Speaker = strings.TrimSpace(label[1])
				cue.Text = strings.TrimSpace(label[2] + "\n" + rest)
			}
		}
		cues = append(cues, cue)
	}
	if len(cues) == 0 {
		return nil, errors.New("no subtitle cues found")
	}
	return cues, nil
}

// SpeakerLabels returns distinct nonempty display labels in first-seen order.
func SpeakerLabels(cues []Cue) []string {
	var labels []string
	seen := make(map[string]bool)
	for _, cue := range cues {
		if cue.Speaker != "" && !seen[cue.Speaker] {
			seen[cue.Speaker] = true
			labels = append(labels, cue.Speaker)
		}
	}
	return labels
}

// ResolveSpeakers matches labels to track identities only when unambiguous, with explicit IDs taking precedence.
// Unmapped labels remain absent; callers can request confirmation rather than guess.
func ResolveSpeakers(source Source, explicit map[string]string) (map[string]Identity, error) {
	resolved := make(map[string]Identity)
	labels := make(map[string]bool)
	for _, label := range SpeakerLabels(source.Cues) {
		labels[label] = true
		var candidates []Identity
		for _, track := range source.Info.Tracks {
			if id, ok := explicit[label]; ok {
				if track.ID == id {
					candidates = append(candidates, track)
				}
			} else if strings.EqualFold(label, track.Name) || strings.EqualFold(label, strings.TrimSuffix(track.Name, "#0")) {
				candidates = append(candidates, track)
			}
		}
		if len(candidates) == 1 {
			resolved[label] = candidates[0]
		} else if _, ok := explicit[label]; ok {
			return nil, errors.New("speaker mapping must identify exactly one Craig track")
		}
	}
	for label := range explicit {
		if !labels[label] {
			return nil, errors.New("speaker mapping references unknown label")
		}
	}
	return resolved, nil
}

// ReadVaultFile reads a regular relative path confined to the vault, excluding symlinked paths.
func ReadVaultFile(vault, name string, limit int64) ([]byte, error) {
	if !filepath.IsLocal(name) || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return nil, errors.New("invalid vault-relative path")
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." || segment == "." || segment == "" {
			return nil, errors.New("invalid vault-relative path")
		}
	}
	root, err := os.OpenRoot(vault)
	if err != nil {
		return nil, errors.New("cannot open vault")
	}
	defer root.Close()
	for component := name; component != "."; component = filepath.Dir(component) {
		stat, err := root.Lstat(component)
		if err != nil || stat.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("vault path must not contain symlinks")
		}
	}
	stat, err := root.Stat(name)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("vault path must identify a regular file within vault")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, errors.New("cannot open vault file")
	}
	defer file.Close()
	stat, err = file.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("vault path must identify a regular file within vault")
	}
	return boundedRead(file, limit)
}

// ReadVaultContext reads only selected Markdown files within the vault, with an aggregate bound.
func ReadVaultContext(vault string, paths []string) ([]ContextNote, error) {
	if len(paths) > MaxContextFiles {
		return nil, errors.New("too many context files")
	}
	var notes []ContextNote
	remaining := int64(MaxContextBytes)
	seen := make(map[string]bool)
	for _, name := range paths {
		if !strings.EqualFold(filepath.Ext(name), ".md") {
			return nil, errors.New("context must be Markdown files")
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		data, err := ReadVaultFile(vault, name, remaining)
		if err != nil {
			return nil, err
		}
		text, err := sourceText(data)
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(data))
		notes = append(notes, ContextNote{Path: name, Text: text})
	}
	return notes, nil
}
