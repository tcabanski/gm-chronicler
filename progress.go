// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"time"
)

func progressFor(r Run, event string) (SchedulerProgress, bool) {
	p := SchedulerProgress{Attempt: r.Attempt, Sequence: r.Version, Stage: "intake", State: "running"}
	if r.Private || r.Standalone || r.Attempt < 1 || receiptState(r, "Scheduler claim") != "claimed" || receiptState(r, "Scheduler result") != "" || r.Status == "completed" {
		return p, false
	}
	switch event {
	case "evidence", "draft", "rewrite", "generate", "automatic generation", "scene compression", "outline draft", "outline rewrite":
		p.Stage = "writing"
	case "review", "verdict", "edit", "restore", "correct shared fact", "accept", "omit", "checkpoint", "attention", "interrupted", "unapprove", "outline review", "outline ready", "outline held":
		p.Stage = "review"
	case "approve", "release", "publication", "automatic approval":
		p.Stage = "publication"
	case "delivery":
		if r.Approved {
			p.Stage = "delivery"
		}
	case "cleanup":
		p.Stage = "cleanup"
	}
	// Failure/checkpoint events retain the area in which work stopped.
	if r.Approved && (event == "checkpoint" || event == "attention" || event == "interrupted") {
		p.Stage = "publication"
		if receiptState(r, "Vault") == "verified" {
			p.Stage = "delivery"
		}
	}
	switch r.Status {
	case "interrupted":
		p.State = "interrupted"
	case "held":
		p.State = "attention"
	case "ready", "review", "approved", "waiting", "stopping", "stopped":
		p.State = "waiting"
	}
	return p, true
}

// Progress is advisory. Coalesce pending updates per run and send outside the
// state lock; persisted run versions provide sequences even across restarts.
func (a *App) queueProgress(r Run, event string) {
	p, ok := progressFor(r, event)
	if !ok {
		return
	}
	if data, err := runData(r); err != nil || !a.localManagedAllowed(r, data) {
		return
	}
	a.progressMu.Lock()
	if a.testModeEnabled() {
		a.progressMu.Unlock()
		return
	}
	if a.progressPending == nil {
		a.progressPending = make(map[string]SchedulerProgress)
	}
	previous, busy := a.progressPending[r.ID]
	if p.Sequence > previous.Sequence {
		a.progressPending[r.ID] = p
	}
	a.progressMu.Unlock()
	if busy {
		return
	}
	go a.sendProgress(r.ID)
}

func (a *App) sendProgress(id string) {
	for {
		a.progressMu.Lock()
		p := a.progressPending[id]
		a.progressMu.Unlock()
		r, err := a.load(id)
		allowed := false
		if err == nil {
			if data, dataErr := runData(r); dataErr == nil {
				allowed = a.localManagedAllowed(r, data)
			}
		}
		if err == nil && allowed && !a.testModeEnabled() && r.Attempt == p.Attempt && !r.Private && !r.Standalone && receiptState(r, "Scheduler claim") == "claimed" {
			if receiptState(r, "Scheduler result") != "verified" {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				if sc, err := a.scheduler(true); err == nil {
					if slots, err := sc.Sessions(ctx, r.CampaignID); err == nil {
						for _, slot := range slots {
							if slot.ID == r.Slot && slot.Processing.Status == "processing" && slot.Processing.Attempts == p.Attempt {
								_ = sc.SetProgress(ctx, r.CampaignID, r.Slot, p)
								break
							}
						}
					}
				}
				cancel()
			}
		}
		a.progressMu.Lock()
		if a.progressPending[id].Sequence == p.Sequence {
			delete(a.progressPending, id)
			a.progressMu.Unlock()
			return
		}
		a.progressMu.Unlock()
	}
}
