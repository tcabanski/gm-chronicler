// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *App) authority(r Run) (*SchedulerClient, SchedulerSession, *SchedulerSession, error) {
	var current SchedulerSession
	data, e := runData(r)
	if e != nil {
		return nil, current, nil, e
	}
	sc, e := a.scheduler(true)
	if e != nil {
		return nil, current, nil, e
	}
	ctx := context.Background()
	wf, e := sc.Workflow(ctx, r.CampaignID)
	if e != nil {
		return nil, current, nil, e
	}
	if !r.OperatorAssisted && !frozenAutomaticPolicy(r, wf) {
		return nil, current, nil, errors.New("Scheduler policy changed or unsupported for unattended work")
	}
	var s CampaignSettings
	var cast []CastMember
	if json.Unmarshal(wf.Settings, &s) != nil || json.Unmarshal(wf.Cast, &cast) != nil || wf.Status != "active" || s != data.Settings {
		return nil, current, nil, errors.New("Campaign policy or destinations changed")
	}
	b, _ := json.Marshal(cast)
	old, _ := json.Marshal(data.Cast)
	if string(b) != string(old) {
		return nil, current, nil, errors.New("Scheduler roster changed")
	}
	slots, e := sc.Sessions(ctx, r.CampaignID)
	if e != nil {
		return nil, current, nil, e
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].StartsAt < slots[j].StartsAt })
	found := false
	var next *SchedulerSession
	for _, slot := range slots {
		if slot.ID == r.Slot {
			current = slot
			found = true
			continue
		}
		if found && next == nil && !slot.Skipped && slot.Number != nil {
			v := slot
			start, err := time.Parse(time.RFC3339, v.StartsAt)
			if err != nil {
				return nil, current, nil, errors.New("Upcoming slot has invalid start")
			}
			if start.After(time.Now()) {
				next = &v
			} else { // Catch-up: do not hand off an old teaser over a later played session.
				break
			}
		}
	}
	if !found || current.Number == nil || *current.Number != r.Number || current.StartsAt != data.StartsAt || current.Duration != data.Duration || current.Skipped {
		return nil, current, nil, errors.New("Scheduler session changed")
	}
	if r.Attempt > 0 && (current.Processing.Attempts != r.Attempt || current.Processing.Status != "processing") {
		return nil, current, nil, errors.New("Scheduler attempt ownership changed")
	}
	return sc, current, next, nil
}
func (a *App) claim(r *Run) error {
	if r.Private || a.cfg.TestMode || r.Attempt > 0 {
		return nil
	}
	if receiptState(*r, "Scheduler claim") != "" {
		return errors.New("Previous claim requires reconciliation")
	}
	sc, current, _, e := a.authority(*r)
	if e != nil {
		return e
	}
	if !eligibleSlot(current, time.Now(), a.cfg.FirstManagedDate) {
		return errors.New("Scheduler slot is no longer eligible")
	}
	if e = a.receipt(r, "Scheduler claim", "intent", "Claim reserved"); e != nil {
		return e
	}
	response, e := sc.StartProcessing(context.Background(), r.CampaignID, r.Slot)
	if e != nil || response.Number == nil || *response.Number != r.Number || response.ProcessStatus != "processing" {
		return errors.New("Scheduler claim uncertain; reconcile before continuing")
	}
	r.Attempt = response.Attempts
	return a.receipt(r, "Scheduler claim", "claimed", fmt.Sprintf("Attempt %d", r.Attempt))
}
func (a *App) prepareRelease(r *Run) error {
	if r.Private || a.cfg.TestMode {
		return nil
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	_, _, next, e := a.authority(*r)
	if e != nil {
		return e
	}
	if r.Attempt == 0 {
		return errors.New("No Scheduler attempt owned")
	}
	data.Next, _ = json.Marshal(next)
	base, e := campaignPath(data.Settings.ObsidianFolder)
	if e != nil {
		return e
	}
	folder := filepath.Join(base, fmt.Sprintf("Session %d", r.Number))
	full := findDoc(r, "full")
	extra := map[string][]byte{}
	for _, d := range r.Documents {
		if d.Kind == "full" || d.Kind == "teaser" || d.State == "omitted" {
			continue
		}
		extra[filepath.Join(folder, d.Kind+".md")] = []byte(d.Text)
	}
	plan, e := PrepareRelease(a.cfg.Vault, r.ID, filepath.Join(folder, "Full.md"), filepath.Join(base, "Session Notes.md"), []byte(full.Text), extra)
	if e != nil {
		return errors.New("Cannot prepare canonical vault release")
	}
	for _, f := range plan.Files {
		if f.Path == filepath.Join(base, "Session Notes.md") {
			if f.BaseHash != data.AggregateHash {
				return errors.New("Played aggregate changed during drafting; release held")
			}
		} else if f.BaseHash != "" {
			return errors.New("A canonical target already exists; refusing overwrite")
		}
	}
	data.Plan, _ = json.Marshal(plan)
	setData(r, data)
	return nil
}

const schedulerNotesDestination = "Scheduler notes"
const schedulerResultDestination = "Scheduler result"
const schedulerResultReason = "Reviewed recap released; see local receipts"

func (a *App) deliverNotes(ctx context.Context, sc *SchedulerClient, r *Run, files []SchedulerAttachment) error {
	var want []SchedulerAttachmentDigest
	state := receiptState(*r, schedulerNotesDestination)
	switch state {
	case "verified":
		return nil
	case "":
		var err error
		want, err = notesDigests(files)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(want)
		if err = a.receipt(r, schedulerNotesDestination, "intent", string(b)); err != nil {
			return err
		}
		// A POST may have succeeded despite a transport failure. Only GET can
		// settle the delivery now, even if the intent was saved before a crash.
		_ = sc.PostNotes(ctx, r.CampaignID, r.Slot, r.Attempt, files)
	case "intent", "uncertain":
		for _, receipt := range r.Receipts {
			if receipt.Destination == schedulerNotesDestination && json.Unmarshal([]byte(receipt.Detail), &want) != nil {
				return errors.New("Scheduler notes intent missing approved digests")
			}
		}
	default:
		return errors.New("Unexpected Scheduler notes receipt state")
	}
	observed, err := sc.GetNotes(ctx, r.CampaignID, r.Slot, r.Attempt)
	if err != nil || observed.verify(want) != nil {
		return errors.New("Scheduler notes delivery unconfirmed; only GET reconciliation permitted")
	}
	b, _ := json.Marshal(observed)
	return a.receipt(r, schedulerNotesDestination, "verified", string(b))
}

func (a *App) confirmResult(ctx context.Context, sc *SchedulerClient, r *Run) error {
	// Result updates accept only an active attempt. Reconcile an uncertain
	// write by reading the same attempt, never resending or adopting another.
	slots, err := sc.Sessions(ctx, r.CampaignID)
	if err != nil {
		return err
	}
	for _, slot := range slots {
		if slot.ID == r.Slot && slot.Processing.Attempts == r.Attempt && slot.Processing.Status == "succeeded" && slot.Processing.Reason == schedulerResultReason && slot.Processing.LastError == "" {
			return a.receipt(r, schedulerResultDestination, "verified", "Final result verified")
		}
	}
	return errors.New("Scheduler result uncertain; reconcile status without resending")
}

func (a *App) finishRelease(r *Run) error {
	if receiptState(*r, schedulerResultDestination) != "verified" {
		return errors.New("Scheduler result must be verified before cleanup")
	}
	if err := a.trashAfterDelivery(r); err != nil {
		return err
	}
	r.Status = "completed"
	r.Reason = "Release finished; inspect separate delivery receipts"
	return nil
}

func (a *App) publish(r *Run) error {
	if r.Private || a.cfg.TestMode || !r.Approved || !allAccepted(*r) || r.Attempt < 1 {
		return errors.New("Approved edition and active delivery authorization required")
	}
	if state := receiptState(*r, "Discord"); state != "" && state != "skipped" {
		return errors.New("Legacy Discord delivery requires manual reconciliation; no resend or cleanup")
	}
	for _, v := range r.Receipts {
		if (v.State == "intent" || v.State == "uncertain") && v.Destination != schedulerNotesDestination && v.Destination != schedulerResultDestination && v.Destination != driveTrashDestination {
			return errors.New("Uncertain delivery requires manual reconciliation; no automatic resend")
		}
	}
	ctx := context.Background()
	switch receiptState(*r, schedulerResultDestination) {
	case "verified":
		return a.finishRelease(r)
	case "intent", "uncertain":
		sc, err := a.scheduler(false)
		if err != nil {
			return err
		}
		if err = a.confirmResult(ctx, sc, r); err != nil {
			return err
		}
		return a.finishRelease(r)
	}
	if state := receiptState(*r, schedulerNotesDestination); state == "intent" || state == "uncertain" {
		sc, err := a.scheduler(false)
		if err != nil {
			return err
		}
		if err = a.deliverNotes(ctx, sc, r, nil); err != nil {
			return err
		}
	}
	if e := a.verifySource(*r); e != nil {
		return e
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	var plan ReleasePlan
	if json.Unmarshal(data.Plan, &plan) != nil || plan.ID != r.ID {
		return errors.New("Approved vault snapshot missing")
	}
	sc, _, next, e := a.authority(*r)
	if e != nil {
		return e
	}
	raw, _ := json.Marshal(next)
	if string(raw) != string(data.Next) {
		return errors.New("Upcoming slot or manual content changed since approval")
	}
	settings := data.Settings
	var attachments []SchedulerAttachment
	if settings.NotesDelivery && receiptState(*r, schedulerNotesDestination) == "" {
		for _, d := range r.Documents {
			if d.Kind == "teaser" || d.State == "omitted" {
				continue
			}
			pdf, e := RenderPDF(d.Kind, d.Text)
			if e != nil {
				return errors.New("PDF rendering failed")
			}
			attachments = append(attachments, SchedulerAttachment{Filename: strings.ReplaceAll(d.Kind, " ", "-") + ".pdf", Bytes: pdf})
		}
		if _, e = notesDigests(attachments); e != nil {
			return e
		}
	}
	if receiptState(*r, "Vault") != "verified" {
		if e = a.receipt(r, "Vault", "local journal", "Canonical writes reserved"); e != nil {
			return e
		}
		if e = a.checkpoint(r, "publication", "Writing canonical notes"); e != nil {
			return e
		}
		if e = PublishRelease(a.cfg.State, plan); e != nil {
			return errors.New("Vault write conflict or incomplete journal; inspect before resuming")
		}
		if e = VerifyRelease(plan); e != nil {
			return errors.New("Vault readback failed")
		}
		if e = a.receipt(r, "Vault", "verified", "Canonical notes and aggregate verified"); e != nil {
			return e
		}
	} else if e = VerifyRelease(plan); e != nil {
		return errors.New("Canonical files changed after release")
	}
	if settings.NotesDelivery {
		if _, _, latest, err := a.authority(*r); err != nil {
			return err
		} else if b, _ := json.Marshal(latest); string(b) != string(data.Next) {
			return errors.New("Next slot changed before notes delivery")
		}
		if e = a.deliverNotes(ctx, sc, r, attachments); e != nil {
			return e
		}
	} else if receiptState(*r, schedulerNotesDestination) == "" {
		if e = a.receipt(r, schedulerNotesDestination, "skipped", "Disabled by Scheduler"); e != nil {
			return e
		}
	}
	if next == nil {
		if e = a.receipt(r, "Scheduler next content", "skipped", "No upcoming slot; handoff deferred"); e != nil {
			return e
		}
	} else if receiptState(*r, "Scheduler next content") == "" {
		if _, _, latest, err := a.authority(*r); err != nil {
			return err
		} else if b, _ := json.Marshal(latest); string(b) != string(data.Next) {
			return errors.New("Next slot changed before content handoff")
		}
		title, teaser, _ := strings.Cut(strings.TrimSpace(findDoc(r, "teaser").Text), "\n\n")
		patch := SchedulerNextContent{SlotID: next.ID, Number: *next.Number}
		if settings.UpdateNextTitle && !next.Content.TitleManual {
			patch.Title = &title
		}
		if settings.UpdateNextTeaser && !next.Content.TeaserManual {
			if settings.FixedTeaser != "" {
				teaser = settings.FixedTeaser
			}
			patch.Teaser = &teaser
		}
		if patch.Title != nil || patch.Teaser != nil {
			if e = a.receipt(r, "Scheduler next content", "intent", "Next slot update reserved"); e != nil {
				return e
			}
			if e = sc.SetNextContent(ctx, r.CampaignID, patch); e != nil {
				return errors.New("Next-content request uncertain")
			}
			_, _, v, e := a.authority(*r)
			if e != nil || v == nil || v.ID != next.ID || v.StartsAt != next.StartsAt {
				return errors.New("Next-content readback changed")
			}
			if patch.Title != nil && v.Content.Title != *patch.Title || patch.Teaser != nil && v.Content.Teaser != *patch.Teaser {
				return errors.New("Next-content readback differs; review locks")
			}
			next = v
			data.Next, _ = json.Marshal(next)
			setData(r, data)
			if e = a.receipt(r, "Scheduler next content", "verified", "Effective next slot content verified"); e != nil {
				return e
			}
		} else if e = a.receipt(r, "Scheduler next content", "skipped", "No unlocked enabled fields"); e != nil {
			return e
		}
	}
	if settings.FoundryPosting && next != nil && receiptState(*r, "Foundry") != "queued" {
		if _, _, latest, err := a.authority(*r); err != nil {
			return err
		} else if b, _ := json.Marshal(latest); string(b) != string(data.Next) {
			return errors.New("Next slot changed before Foundry handoff")
		}
		if next.Content.Title == "" || next.Content.Teaser == "" || a.cfg.FoundryTimezone == "" {
			return errors.New("Foundry needs verified title, teaser and GM client timezone")
		}
		loc, e := time.LoadLocation(a.cfg.FoundryTimezone)
		if e != nil {
			return errors.New("Invalid Foundry timezone")
		}
		when, e := time.Parse(time.RFC3339, next.StartsAt)
		if e != nil {
			return errors.New("Invalid next session time")
		}
		fc, e := NewFoundryClient(a.cfg.FoundryURL, "")
		if e != nil {
			return e
		}
		if e = a.receipt(r, "Foundry", "intent", "Bridge queue request reserved"); e != nil {
			return e
		}
		v, e := fc.QueueUpdate(ctx, FoundryUpdate{World: settings.FoundryWorld, Title: fmt.Sprintf("#%d: %s", *next.Number, strings.TrimPrefix(next.Content.Title, settings.TitlePrefix)), Teaser: next.Content.Teaser, Date: when.In(loc).Format("2006-01-02"), Time: when.In(loc).Format("15:04")})
		if e != nil || !v.Queued {
			return errors.New("Foundry queue status uncertain")
		}
		if e = a.receipt(r, "Foundry", "queued", "Bridge accepted; application not verified"); e != nil {
			return e
		}
	} else if receiptState(*r, "Foundry") == "" {
		if e = a.receipt(r, "Foundry", "skipped", "Disabled or no upcoming slot"); e != nil {
			return e
		}
	}
	if _, _, latest, err := a.authority(*r); err != nil {
		return err
	} else if b, _ := json.Marshal(latest); string(b) != string(data.Next) {
		return errors.New("Next slot changed before final result")
	}
	if e = a.checkpoint(r, "cleanup", "Confirming Scheduler result before source cleanup"); e != nil {
		return e
	}
	if e = a.receipt(r, schedulerResultDestination, "intent", "Final result reserved"); e != nil {
		return e
	}
	_ = sc.SetResult(ctx, r.CampaignID, r.Slot, SchedulerResult{Attempt: r.Attempt, Status: "succeeded", Reason: schedulerResultReason})
	if e = a.confirmResult(ctx, sc, r); e != nil {
		return e
	}
	return a.finishRelease(r)
}
func (a *App) pdfHTTP(w http.ResponseWriter, req *http.Request) {
	r, e := a.load(req.PathValue("id"))
	if e != nil {
		problem(w, 404, "Run not found")
		return
	}
	d := findDoc(&r, req.PathValue("kind"))
	if d == nil || d.Text == "" {
		problem(w, 404, "Document not found")
		return
	}
	b, e := RenderPDF(d.Kind, d.Text)
	if e != nil {
		problem(w, 422, "Document cannot be rendered as PDF")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", "attachment; filename=recap.pdf")
	_, _ = w.Write(b)
}
