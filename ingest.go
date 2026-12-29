// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type CampaignSettings struct {
	Mode                string `json:"mode"`
	ObsidianFolder      string `json:"obsidianFolder"`
	GuildID             string `json:"guildId"`
	SchedulingChannelID string `json:"schedulingChannelId"`
	RecordingChannelID  string `json:"recordingChannelId"`
	NotesChannelID      string `json:"notesChannelId"`
	FoundryWorld        string `json:"foundryWorld"`
	FoundryPosting      bool   `json:"foundryPosting"`
	UpdateNextTitle     bool   `json:"updateNextTitle"`
	UpdateNextTeaser    bool   `json:"updateNextTeaser"`
	FixedTeaser         string `json:"fixedTeaser"`
	NotesDelivery       bool   `json:"notesDelivery"`
	PrepDelivery        bool   `json:"prepDelivery"`
	TitlePrefix         string `json:"titlePrefix"`
}
type CastMember struct {
	ID            string          `json:"id"`
	DiscordID     string          `json:"discordId"`
	DiscordName   string          `json:"discordName"`
	CharacterName string          `json:"characterName"`
	Companions    json.RawMessage `json:"companions"`
	IsGM          bool            `json:"isGm"`
	Retired       bool            `json:"retired"`
}
type RunData struct {
	LinkedCampaignID string           `json:"linkedCampaignId,omitempty"`
	LocalNext        string           `json:"localNext"`
	LocalRevision    int              `json:"localRevision"`
	Format           string           `json:"format,omitempty"`
	Dramatic         bool             `json:"dramatic,omitempty"`
	Settings         CampaignSettings `json:"settings"`
	WorkflowSettings json.RawMessage  `json:"workflowSettings,omitempty"`
	Rules            json.RawMessage  `json:"rules,omitempty"`
	Cast             []CastMember     `json:"cast"`
	StartsAt         string           `json:"startsAt"`
	Duration         int              `json:"duration"`
	DriveID          string           `json:"driveId"`
	DriveParent      string           `json:"driveParent"`
	DriveRevision    string           `json:"driveRevision"`
	LocalInbox       bool             `json:"localInbox"`
	ManualUpload     bool             `json:"manualUpload,omitempty"`
	AutoDraft        bool             `json:"autoDraft,omitempty"`
	SourceHash       string           `json:"sourceHash"`
	Context          string           `json:"context"`
	CastContext      []ContextNote    `json:"castContext,omitempty"`
	Aggregate        string           `json:"aggregate"`
	AggregateHash    string           `json:"aggregateHash"`
	Chronicle        *ChronicleBase   `json:"chronicle,omitempty"`
	Evidence         json.RawMessage  `json:"evidence"`
	Research         json.RawMessage  `json:"research,omitempty"`
	Memory           json.RawMessage  `json:"memory,omitempty"`
	Consulted        []ContextNote    `json:"consulted,omitempty"`
	Analysis         *wholeAnalysis   `json:"analysis,omitempty"`
	Outline          *outlineState    `json:"outline,omitempty"`
	EvidenceRetryEnd int              `json:"evidenceRetryEnd,omitempty"`
	Plan             json.RawMessage  `json:"plan"`
	Next             json.RawMessage  `json:"next"`
}

func runData(r Run) (RunData, error) {
	var d RunData
	if len(r.Internal) == 0 {
		return d, nil
	}
	e := json.Unmarshal(r.Internal, &d)
	return d, e
}
func setData(r *Run, d RunData) { r.Internal, _ = json.Marshal(d) }
func (a *App) archivePath(r Run) string {
	d, _ := runData(r)
	ext := d.Format
	if ext != ".srt" && ext != ".vtt" {
		ext = ".zip"
	}
	return filepath.Join(a.cfg.State, r.ID+ext)
}
func sourceView(s Source) SourceView {
	v := SourceView{Format: s.Format, Recording: s.Info.RecordingID, Voices: SpeakerLabels(s.Cues), Tracks: []TrackView{}, CueCount: len(s.Cues)}
	for _, t := range s.Info.Tracks {
		v.Tracks = append(v.Tracks, TrackView{t.Name, t.ID})
	}
	return v
}
func (a *App) importRun(w http.ResponseWriter, req *http.Request) {
	testMode := a.testModeEnabled()
	req.Body = http.MaxBytesReader(w, req.Body, 512<<20)
	reader, e := req.MultipartReader()
	if e != nil {
		problem(w, 400, "Upload a Craig ZIP or subtitle file as multipart form data")
		return
	}
	fields := map[string]string{}
	id := randomID()
	f, e := os.OpenFile(filepath.Join(a.cfg.State, id+".zip"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		problem(w, 500, "Private storage unavailable")
		return
	}
	keep := false
	defer func() {
		f.Close()
		if !keep {
			os.Remove(f.Name())
		}
	}()
	fileSeen := false
	for {
		p, e := reader.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			problem(w, 400, "Invalid or oversized upload")
			return
		}
		if p.FormName() == "file" {
			if fileSeen {
				p.Close()
				problem(w, 400, "Only one source per import")
				return
			}
			fileSeen = true
			_, e = io.Copy(f, p)
			p.Close()
			if e != nil {
				problem(w, 400, "Upload could not be stored")
				return
			}
		} else {
			b, e := io.ReadAll(io.LimitReader(p, 4097))
			p.Close()
			if e != nil || len(b) > 4096 {
				problem(w, 400, "Invalid import field")
				return
			}
			if _, exists := fields[p.FormName()]; exists {
				problem(w, 400, "Duplicate import field")
				return
			}
			fields[p.FormName()] = strings.TrimSpace(string(b))
		}
	}
	if !fileSeen || f.Sync() != nil || f.Close() != nil {
		problem(w, 400, "Source file required")
		return
	}
	_, hasLinkedID := fields["linkedId"]
	_, hasLinkedSlot := fields["linkedSlot"]
	linked := hasLinkedID || hasLinkedSlot
	_, standalone := fields["standaloneId"]
	privateTest := false
	var number int
	if linked {
		for k := range fields {
			if k != "linkedId" && k != "linkedSlot" && k != "dramatic" && k != "privateTest" {
				problem(w, 400, "Linked imports cannot include manual or standalone settings")
				return
			}
		}
		if v, ok := fields["privateTest"]; ok {
			switch v {
			case "true":
				privateTest = true
			case "false":
			default:
				problem(w, 400, "privateTest must be true or false")
				return
			}
		}
		if !linkedID(fields["linkedId"]) || !integrationID(fields["linkedSlot"]) {
			problem(w, 400, "Scheduler campaign and session required")
			return
		}
	} else {
		if _, ok := fields["privateTest"]; ok {
			problem(w, 400, "Only linked imports may include privateTest")
			return
		}
		number, e = strconv.Atoi(fields["number"])
		if e != nil || number < 0 || !standalone && (fields["campaign"] == "" || len(fields["campaign"]) > 200) {
			problem(w, 400, "Campaign and nonnegative session number required")
			return
		}
		if _, e = time.Parse("2006-01-02", fields["date"]); e != nil {
			problem(w, 400, "Valid session date required")
			return
		}
	}
	liveLinked := linked && !privateTest && !testMode
	format := ".zip"
	var s Source
	s, e = LoadSource(f.Name())
	if e != nil && linked {
		problem(w, 400, "Linked imports require a verified Craig ZIP")
		return
	}
	if e != nil {
		stat, statErr := os.Stat(f.Name())
		var b []byte
		var readErr error
		if statErr == nil && stat.Size() <= MaxSubtitleBytes {
			b, readErr = os.ReadFile(f.Name())
		} else {
			readErr = errors.New("not a subtitle")
		}
		if readErr == nil && len(b) <= MaxSubtitleBytes {
			for _, ext := range []string{".vtt", ".srt"} {
				if parsed, parseErr := ParseSource(b, ext); parseErr == nil {
					s, e, format = parsed, nil, ext
					break
				}
			}
		}
	}
	if e != nil {
		problem(w, 400, "Source rejected: "+e.Error())
		return
	}
	r := Run{ID: id, Campaign: fields["campaign"], CampaignID: "private-" + hash([]byte(fields["campaign"]))[:24], Slot: fields["slot"], Date: fields["date"], Number: number, Private: true, Source: sourceView(s), Mapping: map[string]string{}, Documents: []Document{}, Receipts: []Receipt{}, Status: "held", Reason: "Confirm every transcript voice against the recording tracks"}
	digest, e := fileDigest(f.Name())
	if e != nil {
		problem(w, 500, "Source hash unavailable")
		return
	}
	data := RunData{Format: format, Dramatic: true, SourceHash: digest, AutoDraft: !liveLinked}
	var linkedSlot SchedulerSession
	if linked {
		if liveLinked {
			var ok bool
			linkedSlot, ok = a.freezeLinkedLive(w, req, &r, &data, s, fields["linkedId"], fields["linkedSlot"])
			if !ok {
				return
			}
		} else if !a.freezeLinked(w, req, &r, &data, s, fields["linkedId"], fields["linkedSlot"]) {
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if linked && !privateTest && a.testModeEnabled() != testMode {
		problem(w, 409, "Test mode changed during import; refresh and retry")
		return
	}
	if liveLinked {
		runs, err := a.runs()
		if err != nil {
			problem(w, 500, "Run catalog unavailable")
			return
		}
		for _, prior := range runs {
			if prior.CampaignID != fields["linkedId"] || prior.Slot != linkedSlot.ID {
				continue
			}
			if prior.Private || prior.Standalone || !matchesManualSource(prior, digest, s.Info.RecordingID) {
				problem(w, 409, "Scheduler session already has a different recording")
				return
			}
			respond(w, a.publicRun(prior))
			return
		}
		first := a.cfg.FirstManagedDate
		if first != "" && !validLocalManagedDate(first) {
			problem(w, 409, "First managed date configuration is invalid")
			return
		}
		if !eligibleSlot(linkedSlot, time.Now(), first) {
			problem(w, 409, "Scheduler session is not eligible for manual processing")
			return
		}
	}
	_, rev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "Model revision unavailable")
		return
	}
	r.ModelRevision = rev
	if standalone {
		if e = a.freezeLocal(&r, &data, fields); e != nil {
			problem(w, 409, e.Error())
			return
		}
	} else {
		r.Destination = destination(r, data.Settings)
	}
	setData(&r, data)
	if linked {
		if e = a.resolveMapping(&r, s, data.LinkedCampaignID); e != nil {
			problem(w, 500, "Recorded speaker mapping unavailable")
			return
		}
	}
	if format != ".zip" {
		for i, v := range r.Source.Voices {
			r.Source.Tracks = append(r.Source.Tracks, TrackView{v, strconv.Itoa(i + 1)})
		}
		if e = os.Rename(f.Name(), a.archivePath(r)); e != nil {
			problem(w, 500, "Source could not be stored")
			return
		}
		defer func() {
			if !keep {
				os.Remove(a.archivePath(r))
			}
		}()
	}
	if r.Slot == "" {
		r.Slot = r.Date + "/" + strconv.Itoa(number)
	}
	detail := "Private source stored"
	if r.Standalone && !r.Private {
		detail = "Standalone source stored"
	}
	if liveLinked {
		detail = "Manual linked source stored"
	}
	if e = a.save(&r, "import", detail); e != nil {
		problem(w, 409, "This campaign session already exists or could not be saved")
		return
	}
	keep = true
	if liveLinked {
		if e = a.startAutomaticLocked(&r); e != nil {
			problem(w, 500, "Automatic processing could not be started")
			return
		}
	} else if e = a.startManualDraftLocked(&r); e != nil {
		problem(w, 500, "Automatic processing could not be started")
		return
	}
	respond(w, a.publicRun(r))
}

func matchesManualSource(prior Run, digest, recording string) bool {
	if prior.Private || prior.Standalone || digest == "" || recording == "" {
		return false
	}
	data, err := runData(prior)
	return err == nil && data.SourceHash == digest && prior.Source.Recording == recording
}

func fileDigest(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func (a *App) verifySource(r Run) error {
	data, e := runData(r)
	if e != nil {
		return e
	}
	if data.SourceHash == "" {
		return nil
	}
	digest, e := fileDigest(a.archivePath(r))
	if e != nil || digest != data.SourceHash {
		return errors.New("Frozen source changed or unavailable")
	}
	return nil
}
func (a *App) validateMapping(r *Run, mapping map[string]string) (map[string]Identity, error) {
	if e := a.verifySource(*r); e != nil {
		return nil, e
	}
	s, e := LoadSource(a.archivePath(*r))
	if e != nil {
		return nil, errors.New("Frozen source unavailable")
	}
	data, e := runData(*r)
	if e != nil {
		return nil, e
	}
	if (r.Standalone || (r.Private && data.LinkedCampaignID == "" && data.WorkflowSettings == nil)) && len(s.Info.Tracks) == 0 {
		for _, v := range r.Source.Tracks {
			s.Info.Tracks = append(s.Info.Tracks, Identity{Name: v.Name, ID: v.ID})
		}
	}
	return validateSourceMapping(*r, s, mapping)
}

func validateSourceMapping(r Run, s Source, mapping map[string]string) (map[string]Identity, error) {
	if len(mapping) == 0 || len(mapping) != len(SpeakerLabels(s.Cues)) {
		return nil, errors.New("Confirm every voice explicitly")
	}
	for _, cue := range s.Cues {
		if cue.Speaker == "" || mapping[cue.Speaker] == "" {
			return nil, errors.New("Every cue needs an explicitly mapped voice")
		}
	}
	tracks := map[string]bool{}
	for _, t := range s.Info.Tracks {
		if t.ID == "" || tracks[t.ID] {
			return nil, errors.New("Recorded track identity collision")
		}
		tracks[t.ID] = true
	}
	resolved, e := ResolveSpeakers(s, mapping)
	if e != nil || len(resolved) != len(mapping) {
		return nil, errors.New("Each voice must resolve to a recorded track")
	}
	used := map[string]bool{}
	for _, v := range resolved {
		if used[v.ID] {
			return nil, errors.New("Two voices map to the same account; resolve ambiguity first")
		}
		used[v.ID] = true
	}
	data, e := runData(r)
	if e != nil {
		return nil, e
	}
	if r.Standalone || (r.Private && data.LinkedCampaignID == "" && data.WorkflowSettings == nil) {
		return resolved, nil
	}
	roster := map[string]CastMember{}
	count := 0
	gm := false
	for _, m := range data.Cast {
		if m.Retired {
			continue
		}
		count++
		if !snowflake(m.DiscordID) {
			return nil, errors.New("Scheduler roster has an account without Discord ID")
		}
		if _, ok := roster[m.DiscordID]; ok {
			return nil, errors.New("Duplicate account in Scheduler roster")
		}
		roster[m.DiscordID] = m
	}
	for i, t := range s.Info.Tracks {
		if !snowflake(t.ID) || t.Name == "" {
			return nil, errors.New("Missing or invalid recorded track identity")
		}
		for _, prior := range s.Info.Tracks[:i] {
			if strings.EqualFold(strings.TrimSuffix(t.Name, "#0"), strings.TrimSuffix(prior.Name, "#0")) {
				return nil, errors.New("Recorded track identity collision; confirm recorded speakers")
			}
		}
		m, ok := roster[t.ID]
		if !ok {
			return nil, errors.New("Recorded track not in Scheduler roster")
		}
		gm = gm || (used[t.ID] && m.IsGM)
	}
	if !gm || len(used)*2 <= count {
		return nil, errors.New("GM and strict roster majority required")
	}
	return resolved, nil
}
func campaignPath(folder string) (string, error) {
	if folder == "" || !filepath.IsLocal(folder) || strings.Contains(folder, "\\") || filepath.Clean(folder) != folder || folder == "." {
		return "", errors.New("Invalid Scheduler vault folder")
	}
	return filepath.Join("RPG", "Campaigns", folder), nil
}
func (a *App) vaultContext(data *RunData) error {
	base, e := campaignPath(data.Settings.ObsidianFolder)
	if e != nil {
		return e
	}
	vault, e := filepath.Abs(a.cfg.Vault)
	if e != nil {
		return e
	}
	root, e := openReleaseVault(vault)
	if e != nil {
		return errors.New("Vault unavailable or contains a symlink")
	}
	defer root.Close()
	data.Chronicle, e = freezeChronicle(root, base)
	if e != nil {
		return e
	}
	var names []string
	for _, n := range []string{"Cast.md", "Glossary.md", "Corrections.md", "Campaign Corrections.md", "Boundaries.md", "Player Boundaries.md", "Campaign Corrections and Player Boundaries.md", "Session Notes.md"} {
		p := filepath.Join(base, n)
		if _, err := root.Stat(p); err == nil {
			names = append(names, p)
		} else if !os.IsNotExist(err) {
			return errors.New("Vault context inaccessible")
		}
	}
	notes, e := ReadVaultContext(a.cfg.Vault, names)
	if e != nil {
		return e
	}
	var b strings.Builder
	data.CastContext = nil
	for _, n := range notes {
		// All notes except history came from the explicit control allowlist above.
		if filepath.Base(n.Path) != "Session Notes.md" {
			data.CastContext = append(data.CastContext, n)
		}
		if filepath.Base(n.Path) == "Session Notes.md" {
			// Preserve the exact aggregate base, including CRLF and BOM, for release.
			raw, digest, err := snapshotReleaseFile(root, n.Path)
			normalized, textErr := sourceText(raw)
			if err != nil || digest == "" || textErr != nil || normalized != n.Text || len(raw) > MaxContextBytes {
				return errors.New("Session Notes.md changed while freezing context")
			}
			data.Aggregate, data.AggregateHash = string(raw), digest
			n.Text = data.Aggregate
		}
		b.WriteString("\n--- " + filepath.Base(n.Path) + " ---\n")
		b.WriteString(n.Text)
	}
	data.Context = b.String()
	return nil
}
