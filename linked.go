// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
)

func linkedID(id string) bool {
	return integrationID(id) && !localNamespace(id) && !strings.HasPrefix(id, "private-") && !strings.HasPrefix(id, "test-")
}

// Resolve the campaign through the catalog, never from browser-supplied metadata.
func (a *App) linkedCampaign(w http.ResponseWriter, ctx context.Context, id string) (*SchedulerClient, SchedulerCampaign, bool) {
	if !linkedID(id) {
		problem(w, 400, "Select a Scheduler campaign")
		return nil, SchedulerCampaign{}, false
	}
	sc, err := a.scheduler(false)
	if err != nil {
		problem(w, 503, "Scheduler unavailable")
		return nil, SchedulerCampaign{}, false
	}
	campaigns, err := sc.Campaigns(ctx)
	if err != nil {
		problem(w, 503, "Scheduler campaign catalog unavailable")
		return nil, SchedulerCampaign{}, false
	}
	var campaign SchedulerCampaign
	for _, c := range campaigns {
		if c.ID != id {
			continue
		}
		if campaign.ID != "" || strings.TrimSpace(c.Name) == "" {
			problem(w, 409, "Scheduler campaign is ambiguous or invalid")
			return nil, SchedulerCampaign{}, false
		}
		campaign = c
	}
	if campaign.ID == "" {
		problem(w, 404, "Scheduler campaign not found")
		return nil, SchedulerCampaign{}, false
	}
	return sc, campaign, true
}

type linkedSession struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Date   string `json:"date"`
	Title  string `json:"title"`
}

func (a *App) getLinkedSessions(w http.ResponseWriter, req *http.Request) {
	ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
	defer cancel()
	sc, c, ok := a.linkedCampaign(w, ctx, req.PathValue("id"))
	if !ok {
		return
	}
	slots, err := sc.Sessions(ctx, c.ID)
	if err != nil {
		problem(w, 503, "Scheduler sessions unavailable")
		return
	}
	out := []linkedSession{}
	now := time.Now()
	sort.Slice(slots, func(i, j int) bool {
		x, _ := time.Parse(time.RFC3339, slots[i].StartsAt)
		y, _ := time.Parse(time.RFC3339, slots[j].StartsAt)
		return x.After(y)
	})
	for _, s := range slots {
		if completedSlot(s, now) {
			start, _ := time.Parse(time.RFC3339, s.StartsAt)
			out = append(out, linkedSession{s.ID, *s.Number, start.In(a.loc).Format("2006-01-02"), s.Content.Title})
		}
	}
	respond(w, out)
}

// Freeze Scheduler data before admission. No claims, Drive access or writes.
func (a *App) freezeLinked(w http.ResponseWriter, req *http.Request, r *Run, data *RunData, source Source, id, slot string) bool {
	ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
	defer cancel()
	sc, c, ok := a.linkedCampaign(w, ctx, id)
	if !ok {
		return false
	}
	if c.Status != "active" {
		problem(w, 409, "Scheduler campaign is inactive")
		return false
	}
	wf, err := sc.Workflow(ctx, id)
	if err != nil {
		problem(w, 503, "Scheduler workflow unavailable")
		return false
	}
	var settings CampaignSettings
	var cast []CastMember
	var rules []json.RawMessage
	if wf.Status != "active" || json.Unmarshal(wf.Settings, &settings) != nil || json.Unmarshal(wf.Cast, &cast) != nil || cast == nil || json.Unmarshal(wf.Rules, &rules) != nil || rules == nil || settings.Mode != "full" || !snowflake(settings.GuildID) || !snowflake(settings.RecordingChannelID) {
		problem(w, 409, "Scheduler workflow is inactive or recording route is unavailable")
		return false
	}
	slots, err := sc.Sessions(ctx, id)
	if err != nil {
		problem(w, 503, "Scheduler sessions unavailable")
		return false
	}
	for _, s := range slots {
		if s.ID != slot {
			continue
		}
		if !completedSlot(s, time.Now()) || !recordingMatches(s, settings, source) {
			problem(w, 409, "Recording does not match a completed Scheduler session")
			return false
		}
		start, _ := time.Parse(time.RFC3339, s.StartsAt)
		r.Campaign, r.CampaignID, r.Slot = c.Name, "private-linked-"+hash([]byte(id)), s.ID
		r.Date, r.Number = start.In(a.loc).Format("2006-01-02"), *s.Number
		data.LinkedCampaignID, data.Settings, data.Cast = id, settings, cast
		data.WorkflowSettings, data.Rules = wf.Settings, wf.Rules
		data.StartsAt, data.Duration = s.StartsAt, s.Duration
		if err := a.vaultContext(data); err != nil {
			problem(w, 409, "Scheduler vault context unavailable")
			return false
		}
		return true
	}
	problem(w, 404, "Scheduler session not found")
	return false
}
