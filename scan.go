// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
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
	return NewSchedulerClient(a.cfg.SchedulerURL, token, writes && !a.cfg.TestMode)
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
func (a *App) scan() error {
	if a.cfg.FirstManagedDate == "" {
		return errors.New("Set first managed date before scanning Scheduler")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	sc, e := a.scheduler(false)
	if e != nil {
		return e
	}
	drive, e := a.drive()
	if e != nil {
		return e
	}
	return a.scanSources(ctx, sc, drive)
}

func (a *App) scanSources(ctx context.Context, sc *SchedulerClient, drive *DriveClient) error {
	campaigns, e := sc.Campaigns(ctx)
	if e != nil {
		return e
	}
	files, e := drive.ListFiles(ctx, a.cfg.DriveFolder)
	if e != nil {
		return e
	}
	type found struct {
		source Source
		path   string
		file   DriveFile
		digest string
	}
	var archive []found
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
			return errors.New("Waiting for stable Drive archives before confirming recording uniqueness")
		}
		p := filepath.Join(a.cfg.State, "scan-"+randomID()+".zip")
		out, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return errors.New("Private source storage failed")
		}
		digest, e := drive.FreezeRevision(ctx, f, out)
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
		archive = append(archive, found{source, p, f, digest})
	}
	for _, c := range campaigns {
		if c.Status != "active" || !linkedID(c.ID) {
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
		if a.cfg.TestMode {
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
			matches := []found{}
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
				r = Run{ID: randomID(), Campaign: c.Name, CampaignID: campaignKey, Slot: s.ID, Date: start.In(a.loc).Format("2006-01-02"), Number: *s.Number, Private: a.cfg.TestMode, Mapping: map[string]string{}, Documents: []Document{}, Receipts: []Receipt{}, ModelRevision: rev}
			}
			r.Private = r.Private || a.cfg.TestMode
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
					data, err := runData(prior)
					if err == nil && (data.DriveID == x.file.ID || data.SourceHash == x.digest) {
						r.Status = "held"
						r.Reason = "Recording already assigned to another run"
						matches = nil
						break
					}
				}
			}
			if len(matches) == 1 {
				x := matches[0]
				data := RunData{Settings: settings, WorkflowSettings: wf.Settings, Rules: wf.Rules, Cast: cast, StartsAt: s.StartsAt, Duration: s.Duration, DriveID: x.file.ID, DriveParent: a.cfg.DriveFolder, DriveRevision: x.file.HeadRevisionID, SourceHash: x.digest, Dramatic: true}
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
