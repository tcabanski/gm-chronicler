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
	"time"
)

func (a *App) authority(r Run) (*SchedulerClient, SchedulerSession, *SchedulerSession, error) {
	sc, current, next, _, e := a.authorityState(r)
	return sc, current, next, e
}

func (a *App) authorityState(r Run) (*SchedulerClient, SchedulerSession, *SchedulerSession, bool, error) {
	var current SchedulerSession
	superseded := false
	if r.Standalone {
		return nil, current, nil, false, errors.New("Standalone runs have no Scheduler authority")
	}
	data, e := runData(r)
	if e != nil {
		return nil, current, nil, false, e
	}
	if !a.localManagedAllowed(r, data) {
		return nil, current, nil, false, errors.New("Local inbox campaign not allowlisted")
	}
	sc, e := a.scheduler(true)
	if e != nil {
		return nil, current, nil, false, e
	}
	ctx := context.Background()
	wf, e := sc.Workflow(ctx, r.CampaignID)
	if e != nil {
		return nil, current, nil, false, e
	}
	if (!r.OperatorAssisted || data.ManualUpload) && !frozenAutomaticPolicy(r, wf) {
		return nil, current, nil, false, errors.New("Scheduler policy changed or unsupported for unattended work")
	}
	var s CampaignSettings
	var cast []CastMember
	if json.Unmarshal(wf.Settings, &s) != nil || json.Unmarshal(wf.Cast, &cast) != nil || wf.Status != "active" || s != data.Settings {
		return nil, current, nil, false, errors.New("Campaign policy or destinations changed")
	}
	b, _ := json.Marshal(cast)
	old, _ := json.Marshal(data.Cast)
	if string(b) != string(old) {
		return nil, current, nil, false, errors.New("Scheduler roster changed")
	}
	slots, e := sc.Sessions(ctx, r.CampaignID)
	if e != nil {
		return nil, current, nil, false, e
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
				return nil, current, nil, false, errors.New("Upcoming slot has invalid start")
			}
			if start.After(time.Now()) {
				next = &v
			} else { // Catch-up: do not hand off an old teaser over a later played session.
				superseded = true
				break
			}
		}
	}
	if !found || current.Number == nil || *current.Number != r.Number || current.StartsAt != data.StartsAt || current.Duration != data.Duration || current.Skipped {
		return nil, current, nil, false, errors.New("Scheduler session changed")
	}
	if r.Attempt > 0 && (current.Processing.Attempts != r.Attempt || current.Processing.Status != "processing") {
		return nil, current, nil, false, errors.New("Scheduler attempt ownership changed")
	}
	return sc, current, next, superseded, nil
}
// Manual uploads draft without claiming unless AutoPublish is enabled.
func (a *App) workRequiresClaim(r Run) bool {
	if r.Private || r.Standalone {
		return false
	}
	if isManualUpload(r) {
		return a.cfg.AutoPublish
	}
	return !r.OperatorAssisted
}

func (a *App) claim(r *Run) error {
	if r.Status == "stopping" || r.Status == "stopped" || r.StopUncertain {
		return errors.New("Stopped or uncertain work requires reconciliation before claiming")
	}
	if r.Private || r.Standalone || a.testModeEnabled() {
		return nil
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	if !a.localManagedAllowed(*r, data) {
		return errors.New("Local inbox campaign not allowlisted")
	}
	if r.Attempt > 0 {
		return nil
	}
	if receiptState(*r, "Scheduler claim") != "" {
		return errors.New("Previous claim requires reconciliation")
	}
	sc, current, next, e := a.authority(*r)
	if e != nil {
		return e
	}
	if e = a.checkTeaserHandoff(r, next); e != nil {
		return e
	}
	if first := a.cfg.FirstManagedDate; first != "" && !validLocalManagedDate(first) {
		return errors.New("First managed date configuration is invalid")
	} else if !eligibleSlot(current, time.Now(), first) {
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

// The caller reserves the run against concurrent decisions without holding a.mu:
// a first Scheduler claim persists intent and receipt, advancing r.Version.
func (a *App) prepareRelease(r *Run) error {
	return a.prepareReleaseToken(r, "", false)
}

func (a *App) prepareReleaseWithToken(r *Run, token string) error {
	return a.prepareReleaseToken(r, token, true)
}

func (a *App) prepareReleaseToken(r *Run, token string, requireToken bool) error {
	if r.Status == "stopping" || r.Status == "stopped" || r.StopUncertain {
		return errors.New("Stopped or uncertain work requires reconciliation before release")
	}
	if e := editionTeaserError(*r); e != nil {
		return e
	}
	if r.Standalone {
		if e := a.validateLocalRelease(*r); e != nil {
			return e
		}
	}
	if r.Private || a.testModeEnabled() {
		return nil
	}
	if !allAccepted(*r) || hasEffects(*r) {
		return errors.New("An accepted, unreleased edition is required")
	}
	if !r.Standalone {
		if e := a.verifySource(*r); e != nil {
			return e
		}
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	if !r.Standalone {
		if r.Attempt == 0 && !a.managedRecording(*r, data) {
			return errors.New("No managed recording authorized for Scheduler claim")
		}
		updates := data.Settings.UpdateNextTitle || data.Settings.UpdateNextTeaser
		target := ""
		if updates {
			_, _, next, superseded, e := a.authorityState(*r)
			if e != nil {
				return e
			}
			preview, err := nextPreviewFor(*r, next, superseded)
			if err != nil {
				return err
			}
			if preview.State == "Waiting for a date" {
				return errors.New("Next Scheduler slot unavailable for content updates")
			}
			if requireToken && token != preview.Token {
				return errors.New("Next slot preview changed; refresh before approval")
			}
			if preview.State == "Review next game" {
				if e := a.checkTeaserHandoff(r, next); e != nil {
					return e
				}
				return errors.New(preview.Message)
			}
			target = nextPreviewTarget(preview)
		}
		if r.Attempt == 0 {
			if e = a.claim(r); e != nil {
				return e
			}
		}
		if r.Attempt < 1 {
			return errors.New("No Scheduler attempt owned")
		}
		_, _, next, superseded, e := a.authorityState(*r)
		if e != nil {
			return e
		}
		if target != "" {
			preview, err := nextPreviewFor(*r, next, superseded)
			if err != nil {
				return err
			}
			if nextPreviewTarget(preview) != target {
				return errors.New("Next slot target changed during approval; refresh before approving")
			}
		}
		if e = a.checkTeaserHandoff(r, next); e != nil {
			return e
		}
		data.Next, _ = json.Marshal(next)
	}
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
		if d.Kind == "campaign so far" && data.Chronicle != nil {
			if _, err := chronicleMode(data, nil); err != nil {
				m, err := a.pinnedModelSettings(*r)
				if err != nil {
					return err
				}
				if _, err := chronicleMode(data, m); err != nil {
					return err
				}
			}
			if data.Chronicle.Hash == "" && data.Chronicle.Text != "" || data.Chronicle.Hash != "" && data.Chronicle.Hash != hash([]byte(data.Chronicle.Text)) {
				return errors.New("Frozen campaign chronicle hash mismatch")
			}
			text, err := assembleChronicle(data.Chronicle.Text, d.Text)
			if err != nil {
				return err
			}
			if !releasePath(data.Chronicle.Path) || filepath.Dir(data.Chronicle.Path) != base || !chronicleFilename(filepath.Base(data.Chronicle.Path)) {
				return errors.New("Invalid frozen chronicle path")
			}
			extra[data.Chronicle.Path] = []byte(text)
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
		} else if data.Chronicle != nil && f.Path == data.Chronicle.Path {
			if f.BaseHash != data.Chronicle.Hash {
				return errors.New("Campaign chronicle changed during drafting; release held")
			}
			plan.ChroniclePath = f.Path
		} else if f.BaseHash != "" {
			return errors.New("A canonical target already exists; refusing overwrite")
		}
	}
	if plan.ChroniclePath != "" {
		root, err := openReleaseVault(plan.Vault)
		if err != nil {
			return err
		}
		err = checkRelease(root, plan, true, false)
		root.Close()
		if err != nil {
			return errors.New("Campaign chronicle or canonical targets changed during drafting; release held")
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
	if r.Standalone {
		return errors.New("Standalone releases have no managed source cleanup")
	}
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

func nextContentMismatch(approved *SchedulerSession, patch SchedulerNextContent, got *SchedulerSession) string {
	if approved == nil || got == nil || approved.Number == nil || got.Number == nil || patch.SlotID != approved.ID || patch.Number != *approved.Number || got.ID != approved.ID || got.StartsAt != approved.StartsAt || *got.Number != *approved.Number {
		return "target"
	}
	want := approved.Content
	if patch.Title != nil {
		want.Title = *patch.Title
	}
	if patch.Teaser != nil {
		want.Teaser = *patch.Teaser
	}
	if got.Content != want {
		return "content"
	}
	return ""
}

func (a *App) reconcileNextContent(r *Run, data *RunData, observed *SchedulerSession) error {
	var approved *SchedulerSession
	if json.Unmarshal(data.Next, &approved) != nil || approved == nil {
		return errors.New("Scheduler next content uncertain; approved target unavailable")
	}
	preview, e := nextPreviewFor(*r, approved, false)
	if e != nil {
		return e
	}
	patch := preview.patch
	if patch.Title == nil && patch.Teaser == nil {
		return errors.New("Scheduler next content uncertain; expected patch unavailable")
	}
	switch nextContentMismatch(approved, patch, observed) {
	case "target":
		return errors.New("Scheduler next content uncertain; GET target changed")
	case "content":
		return errors.New("Scheduler next content uncertain; GET content or locks changed")
	}
	detail := "Effective next slot content verified: " + nextContentDetail(preview)
	data.Next, _ = json.Marshal(observed)
	setData(r, *data)
	return a.receipt(r, "Scheduler next content", "verified", detail)
}

func (a *App) publish(r *Run) error {
	if r.Status == "stopping" || r.Status == "stopped" || r.StopUncertain {
		return errors.New("Stopped or uncertain work requires reconciliation before publication")
	}
	if e := editionTeaserError(*r); e != nil {
		return e
	}
	if r.Private || a.testModeEnabled() || !r.Approved || !allAccepted(*r) || !r.Standalone && r.Attempt < 1 {
		return errors.New("Approved edition and active delivery authorization required")
	}
	if r.Standalone {
		return a.publishLocal(r)
	}
	if data, e := runData(*r); e != nil {
		return e
	} else if !a.localManagedAllowed(*r, data) {
		return errors.New("Local inbox campaign not allowlisted")
	}
	if state := receiptState(*r, "Discord"); state != "" && state != "skipped" {
		return errors.New("Legacy Discord delivery requires manual reconciliation; no resend or cleanup")
	}
	for _, v := range r.Receipts {
		if (v.State == "intent" || v.State == "uncertain") && v.Destination != schedulerNotesDestination && v.Destination != schedulerResultDestination && v.Destination != driveTrashDestination && v.Destination != "Scheduler next content" {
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
	sc, _, next, superseded, e := a.authorityState(*r)
	if e != nil {
		return e
	}
	if state := receiptState(*r, "Scheduler next content"); state == "intent" || state == "uncertain" {
		if e = a.reconcileNextContent(r, &data, next); e != nil {
			return e
		}
	}
	raw, _ := json.Marshal(next)
	if e = teaserHandoffError(*r, next); e != nil {
		return e
	}
	if string(raw) != string(data.Next) {
		return errors.New("Upcoming slot or manual content changed since approval")
	}
	settings := data.Settings
	var attachments []SchedulerAttachment
	if settings.NotesDelivery && receiptState(*r, schedulerNotesDestination) == "" {
		attachments, e = releaseAttachments(*r)
		if e != nil {
			return e
		}
	}
	if e = a.publishVault(r, plan); e != nil {
		return e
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
		if receiptState(*r, "Scheduler next content") == "" {
			detail := "No upcoming slot; handoff deferred"
			if superseded {
				detail = "Superseded by intervening played session; next content skipped"
			}
			if e = a.receipt(r, "Scheduler next content", "skipped", detail); e != nil {
				return e
			}
		}
	} else if receiptState(*r, "Scheduler next content") == "" {
		if _, _, latest, err := a.authority(*r); err != nil {
			return err
		} else if b, _ := json.Marshal(latest); string(b) != string(data.Next) {
			return errors.New("Next slot changed before content handoff")
		}
		preview, err := nextPreviewFor(*r, next, superseded)
		if err != nil {
			return err
		}
		patch := preview.patch
		fields := nextContentDetail(preview)
		if patch.Title != nil || patch.Teaser != nil {
			if e = a.receipt(r, "Scheduler next content", "intent", "Next slot update reserved: "+fields); e != nil {
				return e
			}
			if e = sc.SetNextContent(ctx, r.CampaignID, patch); e != nil {
				return errors.New("Next-content request uncertain")
			}
			_, _, v, e := a.authority(*r)
			if e != nil {
				return e
			}
			switch nextContentMismatch(next, patch, v) {
			case "target":
				return errors.New("Next-content readback changed")
			case "content":
				return errors.New("Next-content readback differs; review locks")
			}
			detail := "Effective next slot content verified: " + fields
			next = v
			data.Next, _ = json.Marshal(next)
			setData(r, data)
			if e = a.receipt(r, "Scheduler next content", "verified", detail); e != nil {
				return e
			}
		} else if e = a.receipt(r, "Scheduler next content", "skipped", fields); e != nil {
			return e
		}
	}
	if settings.FoundryPosting && next != nil && receiptState(*r, "Foundry") != "queued" {
		if _, _, latest, err := a.authority(*r); err != nil {
			return err
		} else if b, _ := json.Marshal(latest); string(b) != string(data.Next) {
			return errors.New("Next slot changed before Foundry handoff")
		}
		if e = a.queueFoundry(ctx, r, settings, *next.Number, next.StartsAt, next.Content.Title, next.Content.Teaser); e != nil {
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
	text, e := publicationText(r, *d)
	if e != nil {
		problem(w, 422, "Document cannot be assembled for PDF")
		return
	}
	b, e := RenderPDF(d.Kind, text)
	if e != nil {
		problem(w, 422, "Document cannot be rendered as PDF")
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", "attachment; filename=recap.pdf")
	_, _ = w.Write(b)
}
