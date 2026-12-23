// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

func releaseAttachments(r Run) ([]SchedulerAttachment, error) {
	var attachments []SchedulerAttachment
	for _, d := range r.Documents {
		if d.Kind == "teaser" || d.State == "omitted" {
			continue
		}
		text, err := publicationText(r, d)
		if err != nil {
			return nil, err
		}
		pdf, err := RenderPDF(d.Kind, text)
		if err != nil {
			return nil, errors.New("PDF rendering failed")
		}
		attachments = append(attachments, SchedulerAttachment{Filename: strings.ReplaceAll(d.Kind, " ", "-") + ".pdf", Bytes: pdf})
	}
	_, err := notesDigests(attachments)
	return attachments, err
}

func (a *App) publishVault(r *Run, plan ReleasePlan) error {
	if receiptState(*r, "Vault") == "verified" {
		if err := VerifyRelease(plan); err != nil {
			return errors.New("Canonical files changed after release")
		}
		return nil
	}
	if err := a.receipt(r, "Vault", "local journal", "Canonical writes reserved"); err != nil {
		return err
	}
	if err := a.checkpoint(r, "publication", "Writing canonical notes"); err != nil {
		return err
	}
	if err := PublishRelease(a.cfg.State, plan); err != nil {
		return errors.New("Vault write conflict or incomplete journal; inspect before resuming")
	}
	if err := VerifyRelease(plan); err != nil {
		return errors.New("Vault readback failed")
	}
	return a.receipt(r, "Vault", "verified", "Canonical notes and aggregate verified")
}

func (a *App) queueFoundry(ctx context.Context, r *Run, settings CampaignSettings, number int, startsAt, title, teaser string) error {
	if title == "" || teaser == "" || a.cfg.FoundryTimezone == "" {
		return errors.New("Foundry needs verified title, teaser and GM client timezone")
	}
	subtitle, finding := teaserSubtitle(title, settings.TitlePrefix, number)
	if finding != "" {
		return errors.New(finding)
	}
	if !teaserNumber.MatchString(title) {
		subtitle = strings.TrimPrefix(subtitle, settings.TitlePrefix)
	}
	loc, err := time.LoadLocation(a.cfg.FoundryTimezone)
	if err != nil {
		return errors.New("Invalid Foundry timezone")
	}
	when, err := time.Parse(time.RFC3339, startsAt)
	if err != nil {
		return errors.New("Invalid next session time")
	}
	fc, err := NewFoundryClient(a.cfg.FoundryURL, "")
	if err != nil {
		return err
	}
	if err = a.receipt(r, "Foundry", "intent", "Bridge queue request reserved"); err != nil {
		return err
	}
	v, err := fc.QueueUpdate(ctx, FoundryUpdate{World: settings.FoundryWorld, Title: fmt.Sprintf("#%d: %s", number, subtitle), Teaser: teaser, Date: when.In(loc).Format("2006-01-02"), Time: when.In(loc).Format("15:04")})
	if err != nil || !v.Queued {
		return errors.New("Foundry queue status uncertain")
	}
	return a.receipt(r, "Foundry", "queued", "Bridge accepted; application not verified")
}

func (a *App) validateLocalRelease(r Run) error {
	if err := editionTeaserError(r); err != nil {
		return err
	}
	if !r.Standalone || r.Attempt != 0 {
		return errors.New("Standalone release must not own a Scheduler attempt")
	}
	data, err := runData(r)
	if err != nil {
		return err
	}
	if data.SourceHash == "" || data.DriveID != "" || data.DriveRevision != "" || data.DriveParent != "" {
		return errors.New("Standalone release requires a frozen manual upload")
	}
	if err = a.validateLocal(r); err != nil {
		return err
	}
	if err = a.verifySource(r); err != nil {
		return err
	}
	if data.Settings.FoundryPosting {
		if _, err = time.Parse(time.RFC3339, data.LocalNext); err != nil || r.Number < 0 || r.Number == math.MaxInt {
			return errors.New("Invalid next session time or number")
		}
		d := findDoc(&r, "teaser")
		if d == nil {
			return errors.New("Foundry needs an accepted teaser")
		}
		title, teaser, _ := strings.Cut(strings.TrimSpace(d.Text), "\n\n")
		if !accepted(*d) || strings.TrimSpace(title) == "" || strings.TrimSpace(teaser) == "" {
			return errors.New("Foundry needs an accepted title and teaser")
		}
	}
	seen := map[string]bool{}
	vaultVerified := receiptState(r, "Vault") == "verified"
	for _, v := range r.Receipts {
		if seen[v.Destination] {
			return errors.New("Duplicate standalone delivery receipt")
		}
		seen[v.Destination] = true
		switch v.Destination {
		case "Vault":
			if v.State == "local journal" || v.State == "verified" {
				continue
			}
		case localDiscordReceiptName:
			if vaultVerified && (data.Settings.NotesDelivery && v.State == "verified" || !data.Settings.NotesDelivery && v.State == "skipped") {
				continue
			}
		case "Foundry":
			if vaultVerified && receiptState(r, localDiscordReceiptName) != "" && (data.Settings.FoundryPosting && v.State == "queued" || !data.Settings.FoundryPosting && v.State == "skipped") {
				continue
			}
		}
		return errors.New("Unexpected or uncertain standalone delivery requires manual reconciliation")
	}
	return nil
}

func (a *App) publishLocal(r *Run) error {
	if err := a.validateLocalRelease(*r); err != nil {
		return err
	}
	data, err := runData(*r)
	if err != nil {
		return err
	}
	var plan ReleasePlan
	if json.Unmarshal(data.Plan, &plan) != nil || plan.ID != r.ID {
		return errors.New("Approved vault snapshot missing")
	}
	settings := data.Settings
	var attachments []SchedulerAttachment
	if settings.NotesDelivery && receiptState(*r, localDiscordReceiptName) == "" {
		attachments, err = releaseAttachments(*r)
		if err != nil {
			return err
		}
	}
	if err = a.validateLocal(*r); err != nil {
		return err
	}
	if err = a.publishVault(r, plan); err != nil {
		return err
	}
	ctx := context.Background()
	if receiptState(*r, localDiscordReceiptName) == "" {
		if settings.NotesDelivery {
			if err = a.validateLocal(*r); err != nil {
				return err
			}
			if err = a.deliverLocalNotes(ctx, r, attachments); err != nil {
				return err
			}
			if receiptState(*r, localDiscordReceiptName) != "verified" {
				return errors.New("Standalone Discord delivery not verified")
			}
		} else if err = a.receipt(r, localDiscordReceiptName, "skipped", "Disabled by local campaign"); err != nil {
			return err
		}
	}
	if receiptState(*r, "Foundry") == "" {
		if settings.FoundryPosting {
			if err = a.validateLocal(*r); err != nil {
				return err
			}
			title, teaser, _ := strings.Cut(strings.TrimSpace(findDoc(r, "teaser").Text), "\n\n")
			if err = a.queueFoundry(ctx, r, settings, r.Number+1, data.LocalNext, title, teaser); err != nil {
				return err
			}
		} else if err = a.receipt(r, "Foundry", "skipped", "Disabled by local campaign"); err != nil {
			return err
		}
	}
	if err = a.validateLocalRelease(*r); err != nil {
		return err
	}
	r.Status = "completed"
	r.Reason = "Release finished; inspect separate delivery receipts"
	return nil
}
