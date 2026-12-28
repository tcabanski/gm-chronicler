// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *App) scheduler(writes bool) (*SchedulerClient, error) {
	token, e := secret(a.cfg.SchedulerTokenFile)
	if e != nil {
		return nil, e
	}
	if token == "" || a.cfg.SchedulerURL == "" {
		return nil, errors.New("Scheduler connection not configured")
	}
	return NewSchedulerClient(a.cfg.SchedulerURL, token, writes && !a.testModeEnabled())
}
func completedSlot(s SchedulerSession, now time.Time) bool {
	start, e := time.Parse(time.RFC3339, s.StartsAt)
	return e == nil && s.Number != nil && *s.Number >= 0 && !s.Skipped && s.Duration > 0 && s.Duration <= int((1<<63-1)/time.Minute) && !start.Add(time.Duration(s.Duration)*time.Minute).After(now)
}

func eligibleSlot(s SchedulerSession, now time.Time, first string) bool {
	start, _ := time.Parse(time.RFC3339, s.StartsAt)
	return completedSlot(s, now) && start.Format("2006-01-02") >= first && s.Processing.Status == "pending"
}

func recordingMatches(s SchedulerSession, settings CampaignSettings, source Source) bool {
	start, err := time.Parse(time.RFC3339, s.StartsAt)
	m := source.Info
	if err != nil || settings.GuildID == "" || settings.RecordingChannelID == "" || len(source.Cues) == 0 || m.Guild.ID != settings.GuildID || m.Channel.ID != settings.RecordingChannelID || m.StartTime.Before(start.Add(-30*time.Minute)) || m.StartTime.After(start.Add(30*time.Minute)) {
		return false
	}
	var last time.Duration
	for _, cue := range source.Cues {
		last = max(last, cue.End)
	}
	end := m.StartTime.Add(last)
	scheduledEnd := start.Add(time.Duration(s.Duration) * time.Minute)
	return !end.Before(scheduledEnd.Add(-90*time.Minute)) && !end.After(scheduledEnd.Add(120*time.Minute))
}

type scanEntry struct {
	Name         string
	ModifiedTime string
	File         DriveFile
	Local        bool
	LocalInfo    fs.FileInfo
}

type scanBackend interface {
	list(context.Context) ([]scanEntry, error)
	freeze(context.Context, scanEntry, io.Writer) (string, error)
}

type driveScanBackend struct {
	drive  *DriveClient
	folder string
}

func (b driveScanBackend) list(ctx context.Context) ([]scanEntry, error) {
	files, err := b.drive.ListFiles(ctx, b.folder)
	if err != nil {
		return nil, err
	}
	out := make([]scanEntry, 0, len(files))
	for _, f := range files {
		out = append(out, scanEntry{Name: f.Name, ModifiedTime: f.ModifiedTime, File: f})
	}
	return out, nil
}

func (b driveScanBackend) freeze(ctx context.Context, x scanEntry, dst io.Writer) (string, error) {
	return b.drive.FreezeRevision(ctx, x.File, dst)
}

type scanFound struct {
	source Source
	path   string
	file   DriveFile
	digest string
	local  bool
}

func duplicateScanSource(prior Run, x scanFound) bool {
	id := x.source.Info.RecordingID
	if id != "" && prior.Source.Recording != "" && prior.Source.Recording == id {
		return true
	}
	data, err := runData(prior)
	if err != nil {
		return false
	}
	if data.DriveID != "" && x.file.ID != "" && data.DriveID == x.file.ID {
		return true
	}
	return data.SourceHash != "" && x.digest != "" && data.SourceHash == x.digest
}

func (a *App) scan() error {
	if a.cfg.FirstManagedDate == "" {
		return errors.New("Set first managed date before scanning Scheduler")
	}
	if e := validateLocalConfig(a.cfg); e != nil {
		return e
	}
	if a.cfg.LocalInbox != "" && !validLocalManagedDate(a.cfg.FirstManagedDate) {
		return errors.New("Set a valid first managed date before scanning local inbox")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	sc, e := a.scheduler(false)
	if e != nil {
		return e
	}
	if a.cfg.LocalInbox != "" {
		return a.scanLocalSources(ctx, sc)
	}
	drive, e := a.drive()
	if e != nil {
		return e
	}
	return a.scanSources(ctx, sc, drive)
}

func (a *App) scanSources(ctx context.Context, sc *SchedulerClient, drive *DriveClient) error {
	if a.cfg.LocalInbox != "" {
		return a.scanLocalSources(ctx, sc)
	}
	if drive == nil {
		return errors.New("Drive connection not configured")
	}
	return a.scanRecordings(ctx, sc, driveScanBackend{drive: drive, folder: a.cfg.DriveFolder})
}

func (a *App) scanLocalSources(ctx context.Context, sc *SchedulerClient) error {
	if e := validateLocalConfig(a.cfg); e != nil {
		return e
	}
	if !validLocalManagedDate(a.cfg.FirstManagedDate) {
		return errors.New("Set a valid first managed date before scanning local inbox")
	}
	root, e := openLocalInboxRoot(a.cfg.LocalInbox)
	if e != nil {
		return e
	}
	defer root.Close()
	return a.scanRecordings(ctx, sc, &localScanBackend{root: root})
}

func (a *App) scanRecordings(ctx context.Context, sc *SchedulerClient, backend scanBackend) error {
	campaigns, e := sc.Campaigns(ctx)
	if e != nil {
		return e
	}
	files, e := backend.list(ctx)
	if e != nil {
		return e
	}
	var archive []scanFound
	defer func() {
		for _, x := range archive {
			os.Remove(x.path)
		}
	}()
	for _, f := range files {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".zip") {
			continue
		}
		modified, e := time.Parse(time.RFC3339, f.ModifiedTime)
		if e != nil || time.Since(modified) < 5*time.Minute {
			if f.Local {
				return errors.New("Waiting for stable local archives before confirming recording uniqueness")
			}
			return errors.New("Waiting for stable Drive archives before confirming recording uniqueness")
		}
		p := filepath.Join(a.cfg.State, "scan-"+randomID()+".zip")
		out, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return errors.New("Private source storage failed")
		}
		digest, e := backend.freeze(ctx, f, out)
		syncErr := out.Sync()
		closeErr := out.Close()
		if e != nil || syncErr != nil || closeErr != nil {
			os.Remove(p)
			return errors.New("A source revision could not be frozen; recording uniqueness cannot be confirmed")
		}
		source, e := LoadSource(p)
		if e != nil {
			os.Remove(p)
			return errors.New("An archive lacks a usable verified transcript; recording uniqueness cannot be confirmed")
		}
		archive = append(archive, scanFound{source: source, path: p, file: f.File, digest: digest, local: f.Local})
	}
	for _, c := range campaigns {
		if c.Status != "active" || !linkedID(c.ID) {
			continue
		}
		if !a.managedCampaignAllowed(c.ID) {
			continue
		}
		wf, e := sc.Workflow(ctx, c.ID)
		if e != nil {
			a.event("", "attention", "Campaign workflow unavailable")
			continue
		}
		var settings CampaignSettings
		var cast []CastMember
		if json.Unmarshal(wf.Settings, &settings) != nil || json.Unmarshal(wf.Cast, &cast) != nil || wf.Status != "active" || settings.Mode != "full" {
			continue
		}
		if settings.PrepDelivery {
			a.event("", "attention", "Campaign has unsupported prep delivery enabled")
			continue
		}
		if settings.GuildID == "" || settings.RecordingChannelID == "" {
			a.event("", "attention", "Campaign recording route missing")
			continue
		}
		slots, e := sc.Sessions(ctx, c.ID)
		if e != nil {
			a.event("", "attention", "Session scan unavailable")
			continue
		}
		sort.Slice(slots, func(i, j int) bool { return slots[i].StartsAt < slots[j].StartsAt })
		campaignKey := c.ID
		if a.testModeEnabled() {
			campaignKey = "test-" + hash([]byte(c.ID))
		}
		for _, s := range slots {
			if !eligibleSlot(s, time.Now(), a.cfg.FirstManagedDate) {
				continue
			}
			a.mu.Lock()
			runs, e := a.runs()
			if e != nil {
				a.mu.Unlock()
				return e
			}
			blocked := false
			for _, r := range runs {
				if r.CampaignID == campaignKey && r.Status != "completed" && r.Status != "waiting" {
					blocked = true
				}
				if r.CampaignID == campaignKey && r.Slot == s.ID && r.Status != "waiting" {
					blocked = true
				}
			}
			a.mu.Unlock()
			if blocked {
				break
			}
			start, _ := time.Parse(time.RFC3339, s.StartsAt)
			matches := []scanFound{}
			for _, x := range archive {
				if recordingMatches(s, settings, x.source) {
					matches = append(matches, x)
				}
			}
			a.mu.Lock()
			var r Run
			for _, v := range runs {
				if v.CampaignID == campaignKey && v.Slot == s.ID {
					r = v
					break
				}
			}
			if r.ID == "" {
				_, rev, e := a.currentModels()
				if e != nil {
					a.mu.Unlock()
					return e
				}
				r = Run{ID: randomID(), Campaign: c.Name, CampaignID: campaignKey, Slot: s.ID, Date: start.In(a.loc).Format("2006-01-02"), Number: *s.Number, Private: a.testModeEnabled(), Mapping: map[string]string{}, Documents: []Document{}, Receipts: []Receipt{}, ModelRevision: rev}
			}
			r.Private = r.Private || a.testModeEnabled()
			r.Destination = destination(r, settings)
			r.Status = "waiting"
			r.Reason = "Waiting for a unique stable recording"
			if len(matches) > 1 {
				r.Status = "held"
				r.Reason = "Multiple recordings match; review required"
			}
			if len(matches) == 1 {
				x := matches[0]
				for _, prior := range runs {
					if prior.ID == r.ID || prior.Private {
						continue
					}
					if duplicateScanSource(prior, x) {
						r.Status = "held"
						r.Reason = "Recording already assigned to another run"
						matches = nil
						break
					}
				}
			}
			if len(matches) == 1 {
				x := matches[0]
				data := RunData{Settings: settings, WorkflowSettings: wf.Settings, Rules: wf.Rules, Cast: cast, StartsAt: s.StartsAt, Duration: s.Duration, SourceHash: x.digest, Dramatic: true}
				if x.local {
					data.LocalInbox = true
				} else {
					data.DriveID, data.DriveParent, data.DriveRevision = x.file.ID, a.cfg.DriveFolder, x.file.HeadRevisionID
				}
				if e = a.vaultContext(&data); e != nil {
					r.Status = "held"
					r.Reason = e.Error()
				} else if e := os.Link(x.path, a.archivePath(r)); e == nil {
					r.Source = sourceView(x.source)
					setData(&r, data)
					if e := a.resolveMapping(&r, x.source, c.ID); e != nil {
						r.Status = "held"
						r.Reason = e.Error()
					}
				} else {
					r.Status = "held"
					r.Reason = "Could not freeze source"
				}
			}
			e = a.save(&r, "admission", r.Reason)
			if e == nil && len(matches) == 1 {
				e = a.startAutomaticLocked(&r, matches[0].source)
			}
			a.mu.Unlock()
			if e != nil {
				return e
			}
			break
		}
	}
	return nil
}
