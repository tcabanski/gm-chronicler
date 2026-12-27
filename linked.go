// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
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

type linkedFrozen struct {
	campaign SchedulerCampaign
	workflow SchedulerWorkflow
	settings CampaignSettings
	cast     []CastMember
	slot     SchedulerSession
}

func (a *App) loadLinked(w http.ResponseWriter, req *http.Request, source Source, id, slot string) (linkedFrozen, bool) {
	var out linkedFrozen
	ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
	defer cancel()
	sc, c, ok := a.linkedCampaign(w, ctx, id)
	if !ok {
		return out, false
	}
	if c.Status != "active" {
		problem(w, 409, "Scheduler campaign is inactive")
		return out, false
	}
	wf, err := sc.Workflow(ctx, id)
	if err != nil {
		problem(w, 503, "Scheduler workflow unavailable")
		return out, false
	}
	var settings CampaignSettings
	var cast []CastMember
	var rules []json.RawMessage
	if wf.Status != "active" || json.Unmarshal(wf.Settings, &settings) != nil || json.Unmarshal(wf.Cast, &cast) != nil || cast == nil || json.Unmarshal(wf.Rules, &rules) != nil || rules == nil || settings.Mode != "full" || !snowflake(settings.GuildID) || !snowflake(settings.RecordingChannelID) {
		problem(w, 409, "Scheduler workflow is inactive or recording route is unavailable")
		return out, false
	}
	slots, err := sc.Sessions(ctx, id)
	if err != nil {
		problem(w, 503, "Scheduler sessions unavailable")
		return out, false
	}
	for _, s := range slots {
		if s.ID != slot {
			continue
		}
		if !completedSlot(s, time.Now()) || !recordingMatches(s, settings, source) {
			problem(w, 409, "Recording does not match a completed Scheduler session")
			return out, false
		}
		return linkedFrozen{c, wf, settings, cast, s}, true
	}
	problem(w, 404, "Scheduler session not found")
	return out, false
}

func (a *App) applyLinked(r *Run, data *RunData, lc linkedFrozen, private bool) error {
	start, _ := time.Parse(time.RFC3339, lc.slot.StartsAt)
	r.Campaign, r.CampaignID, r.Slot = lc.campaign.Name, "private-linked-"+hash([]byte(lc.campaign.ID)), lc.slot.ID
	r.Date, r.Number = start.In(a.loc).Format("2006-01-02"), *lc.slot.Number
	data.LinkedCampaignID, data.Settings, data.Cast = lc.campaign.ID, lc.settings, lc.cast
	data.WorkflowSettings, data.Rules = lc.workflow.Settings, lc.workflow.Rules
	data.StartsAt, data.Duration = lc.slot.StartsAt, lc.slot.Duration
	if !private {
		r.Private = false
		r.CampaignID = lc.campaign.ID
		data.ManualUpload = true
		if !automaticPolicy(*data) {
			return errors.New("Scheduler workflow policy is unsupported for managed processing")
		}
	}
	if err := a.vaultContext(data); err != nil {
		return errors.New("Scheduler vault context unavailable")
	}
	return nil
}

// Freeze Scheduler data before admission. No claims, Drive access or writes.
func (a *App) freezeLinked(w http.ResponseWriter, req *http.Request, r *Run, data *RunData, source Source, id, slot string) bool {
	lc, ok := a.loadLinked(w, req, source, id, slot)
	if !ok {
		return false
	}
	if err := a.applyLinked(r, data, lc, true); err != nil {
		problem(w, 409, err.Error())
		return false
	}
	return true
}

func (a *App) freezeLinkedLive(w http.ResponseWriter, req *http.Request, r *Run, data *RunData, source Source, id, slot string) (SchedulerSession, bool) {
	lc, ok := a.loadLinked(w, req, source, id, slot)
	if !ok {
		return SchedulerSession{}, false
	}
	if err := a.applyLinked(r, data, lc, false); err != nil {
		problem(w, 409, err.Error())
		return SchedulerSession{}, false
	}
	return lc.slot, true
}
