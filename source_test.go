// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fixtureInfo = `Recording:	xyz123
Guild:	Example Guild (111)
Channel:	Game Table (222)
Requester:	Alice (333)
Start time:	2026-06-01T20:00:00+00:00
Tracks:	alice#0 (333)
	bob#0 (444)
`

const fixtureSRT = `1
00:00:00,100 --> 00:00:03,000
Alice: Hello.

2
00:00:02,000 --> 00:00:04,000
[Bobby] <i>Roll!</i>
second line

5
00:00:03,000 --> 00:00:05,000
Alice: Hello.
`

const fixtureVTT = `WEBVTT

NOTE a comment
not a cue

id-one
00:00.100 --> 00:03.000 position:20%
<v Alice>Hello <00:01.000><b>world</b> &amp; friends.</v>

00:02.000 --> 00:04.000
<v Bobby><c.class>Roll!</c></v>
`

func makeSourceArchive(t *testing.T, entries map[string]string) string {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "source.zip")
	f, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, text := range entries {
		e, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestCraigSource(t *testing.T) {
	filename := makeSourceArchive(t, map[string]string{
		"private-path.flac/info.txt":                fixtureInfo,
		"private-path/transcripts/conversation.srt": fixtureSRT,
		"private-path.flac/1-private-person.flac":   "ignored audio",
		"private-path.raw/secret.txt":               "ignored raw",
		"private-path.raw/secret.srt":               "ignored raw subtitles",
	})
	source, err := LoadSource(filename)
	if err != nil {
		t.Fatal(err)
	}
	if source.Info.RecordingID != "xyz123" || source.Info.Guild.ID != "111" || source.Info.Channel.Name != "Game Table" || source.Info.Requester.ID != "333" || source.Info.StartTime.Format(time.RFC3339) != "2026-06-01T20:00:00Z" || len(source.Info.Tracks) != 2 {
		t.Fatalf("metadata: %+v", source.Info)
	}
	if len(source.Cues) != 3 || source.Cues[1].Start >= source.Cues[0].End || source.Cues[2].Number != "5" || source.Cues[1].Text != "Roll!\nsecond line" || source.Cues[2].Text != source.Cues[0].Text {
		t.Fatalf("cues: %+v", source.Cues)
	}
	if got := SpeakerLabels(source.Cues); !reflect.DeepEqual(got, []string{"Alice", "Bobby"}) {
		t.Fatalf("labels: %v", got)
	}
	resolved, err := ResolveSpeakers(source, nil)
	if err != nil || len(resolved) != 1 || resolved["Alice"].ID != "333" {
		t.Fatalf("resolved: %v %v", resolved, err)
	}
	resolved, err = ResolveSpeakers(source, map[string]string{"Bobby": "444"})
	if err != nil || resolved["Bobby"].ID != "444" {
		t.Fatalf("explicit: %v %v", resolved, err)
	}
	if _, err := ResolveSpeakers(source, map[string]string{"Bobby": "999"}); err == nil {
		t.Fatal("accepted nonexistent track")
	}
}

func TestCraigSpaceHeaderNestedArchive(t *testing.T) {
	filename := makeSourceArchive(t, map[string]string{
		"nested.flac/info.txt":           "Recording xyz123\r\nGuild:\t\tExample Guild (111)\r\nChannel:\tGame Table (222)\r\nRequester:\talice#0 (333)\r\nStart time:\t2026-05-01T16:00:00.123Z\r\nTracks:\r\n\talice#0 (333)\r\n\tbob#0 (444)\r\n",
		"nested.flac/arbitrary-name.srt": fixtureSRT,
		"nested.flac/raw.dat":            "ignored",
		"nested.flac/track.flac":         "ignored",
	})
	source, err := LoadSource(filename)
	if err != nil || source.Info.RecordingID != "xyz123" || source.Info.StartTime.Format(time.RFC3339Nano) != "2026-05-01T16:00:00.123Z" || len(source.Info.Tracks) != 2 || len(source.Cues) != 3 {
		t.Fatalf("source: %+v, %v", source, err)
	}
}

func TestVTTPreferred(t *testing.T) {
	filename := makeSourceArchive(t, map[string]string{
		"nested.flac/info.txt":      fixtureInfo,
		"nested/secret.srt":         "not valid",
		"nested/another-secret.vtt": fixtureVTT,
	})
	source, err := LoadSource(filename)
	if err != nil {
		t.Fatal(err)
	}
	if len(source.Cues) != 2 || source.Cues[0].Number != "id-one" || source.Cues[0].Speaker != "Alice" || source.Cues[0].Text != "Hello world & friends." || source.Cues[1].Start >= source.Cues[0].End {
		t.Fatalf("cues: %+v", source.Cues)
	}
}

func TestSourceInvalid(t *testing.T) {
	for name, content := range map[string]string{
		"bad time":     "1\n00:00:04,000 --> 00:00:01,000\nA: Text",
		"bad number":   "ABC\n00:00:00,000 --> 00:00:01,000\nA: Text",
		"bad encoding": "\xff",
		"oversized":    strings.Repeat("x", MaxSubtitleBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseSubtitles([]byte(content), ".srt"); err == nil {
				t.Fatal("invalid subtitles accepted")
			}
		})
	}
	filename := makeSourceArchive(t, map[string]string{
		"secret.flac/info.txt": fixtureInfo,
		"private/secret.srt":   "bad",
	})
	if _, err := LoadSource(filename); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe/missing error: %v", err)
	}
	filename = makeSourceArchive(t, map[string]string{
		"secret.flac/info.txt": fixtureInfo,
		"private/first.srt":    fixtureSRT,
		"private/second.srt":   fixtureSRT,
	})
	if _, err := LoadSource(filename); err == nil {
		t.Fatal("ambiguous subtitle selection accepted")
	}
}

func TestVaultScopedContext(t *testing.T) {
	vault := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(vault, "campaign"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, "campaign", "notes.md"), []byte("# Campaign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(vault, "escape.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, "large.md"), []byte(strings.Repeat("x", MaxContextBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	notes, err := ReadVaultContext(vault, []string{"campaign/notes.md", "campaign/notes.md"})
	if err != nil || len(notes) != 1 || notes[0].Text != "# Campaign" {
		t.Fatalf("context: %+v %v", notes, err)
	}
	for _, name := range []string{outside, "../outside.md", "escape.md", "campaign/../campaign/notes.md", "large.md", "campaign"} {
		if _, err := ReadVaultContext(vault, []string{name}); err == nil {
			t.Fatalf("accepted invalid path %s", name)
		}
	}
}
