// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func (a *App) actionHTTP(w http.ResponseWriter, req *http.Request) {
	var in Action
	if decode(w, req, &in) != nil || len(in.ActionID) < 12 || len(in.ActionID) > 100 || len(in.Text) > 500000 || len(in.Reason) > 4000 {
		problem(w, 400, "Invalid decision")
		return
	}
	id := req.PathValue("id")
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, _ := json.Marshal(in)
	digest := hash(raw)
	var doneRun, doneHash string
	if e := a.db.QueryRow(`SELECT run,body_hash FROM actions WHERE id=?`, in.ActionID).Scan(&doneRun, &doneHash); e == nil {
		if doneRun != id || doneHash != digest {
			problem(w, 409, "Action ID was already used for another decision")
			return
		}
		r, e := a.load(id)
		if e != nil {
			problem(w, 404, "Run not found")
			return
		}
		respond(w, a.publicRun(r))
		return
	}
	r, e := a.load(id)
	if e != nil {
		problem(w, 404, "Run not found")
		return
	}
	if a.testModeEnabled() && !r.Private {
		problem(w, 409, "Existing live runs are read-only in test mode")
		return
	}
	if r.Status == "stopped" && in.Action != "resume" {
		problem(w, 409, "Stopped runs only accept resume")
		return
	}
	if r.Status == "stopping" {
		problem(w, 409, "Stop is still settling")
		return
	}
	if r.Version != in.Version || a.active[id] && in.Action != "stop" {
		problem(w, 409, "Checkpoint changed. Refresh before deciding; keep any unsaved text.")
		return
	}
	if r.Status == "completed" || r.Status == "releasing" || hasEffects(r) && in.Action != "release" {
		problem(w, 409, "Released editions cannot be changed here")
		return
	}
	if r.Attempt == 0 && receiptState(r, "Scheduler claim") != "" {
		problem(w, 409, "Previous Scheduler claim requires reconciliation")
		return
	}
	d := findDoc(&r, in.Kind)
	if in.Kind != "" && (d == nil || d.Revision != in.Revision) {
		problem(w, 409, "Document revision changed")
		return
	}
	if r.Status == "interrupted" && strings.HasPrefix(r.Reason, "Evidence ") && in.Action != "retry evidence" {
		problem(w, 409, "Interrupted work requires reconciliation; automatic replay is disabled")
		return
	}
	var work string
	var confirmed map[string]Identity
	detail := "Operator " + in.Action
	liveManualMap := in.Action == "map" && isManualUpload(r) && !r.Private && !r.Standalone
	switch in.Action {
	case "map":
		data, err := runData(r)
		if err != nil || len(r.Documents) > 0 || len(data.Evidence) > 0 && string(data.Evidence) != "null" || r.Attempt > 0 || len(r.Receipts) > 0 || r.Status == "interrupted" {
			e = errors.New("Mapping is frozen after editorial work starts")
			break
		}
		confirmed, e = a.validateMapping(&r, in.Mapping)
		if e == nil {
			r.Mapping = in.Mapping
			r.Status = "ready"
			r.Reason = "Speaker mapping confirmed; ready for private drafting"
		}
	case "retry evidence":
		if !evidenceRetryCandidate(r) {
			e = errors.New("No eligible evidence interruption")
			break
		}
		if data, err := runData(r); err != nil || !a.localManagedAllowed(r, data) {
			e = errors.New("Local inbox campaign not allowlisted")
			break
		}
		if _, _, _, _, _, _, e = a.evidenceRetryInputs(r); e == nil {
			work = "retry evidence"
		}
	case "generate":
		if r.Status != "ready" && r.Status != "held" && r.Status != "interrupted" {
			e = errors.New("Resolve mapping or wait for the current work")
			break
		}
		if len(r.Mapping) == 0 {
			e = errors.New("Confirm speaker mapping first")
			break
		}
		if r.Status == "interrupted" || unknownDocument(r) || unknownReceipt(r) {
			e = errors.New("Uncertain model call needs reconciliation; automatic replay is disabled")
			break
		}
		work = "generate"
	case "edit", "restore", "correct shared fact":
		if d == nil || d.State == "omitted" || strings.TrimSpace(in.Text) == "" {
			e = errors.New("Choose a document and nonempty text")
			break
		}
		if d.State == "drafting" || d.State == "revising" {
			e = errors.New("Uncertain writer request cannot be replaced silently")
			break
		}
		if d.Kind == "full" && hasDerivatives(r) {
			if in.Action != "correct shared fact" || strings.TrimSpace(in.Reason) == "" {
				e = errors.New("Full recap has dependent documents; explicitly confirm shared fact correction and reopening")
				break
			}
			for i := range r.Documents {
				sibling := &r.Documents[i]
				if sibling.Kind != "full" && sibling.State != "omitted" {
					sibling.State = "reopened"
					sibling.Findings = append(sibling.Findings, "Full backbone changed; candidate must be reviewed against corrected facts")
				}
			}
		}
		newCandidate(d, in.Text)
		d.State = "in review"
		work = "review"
		r.Approved = false
	case "rewrite":
		if d == nil || (d.State != "held" && d.State != "reopened") || strings.TrimSpace(in.Reason) == "" {
			e = errors.New("A held document and reason are required")
			break
		}
		d.Used++
		d.State = "revising"
		work = "rewrite"
		r.Approved = false
	case "review":
		if d == nil || d.Text == "" || d.State == "omitted" || d.State == "revising" || d.State == "drafting" {
			e = errors.New("No reviewable candidate")
			break
		}
		d.State = "in review"
		work = "review"
		r.Approved = false
	case "omit":
		if d == nil || !optional(d.Kind) || strings.TrimSpace(in.Reason) == "" || d.State == "drafting" || d.State == "revising" {
			e = errors.New("Only an optional document may be omitted with a reason")
			break
		}
		d.State = "omitted"
		r.Approved = false
		detail = "Operator omitted " + d.Kind + ": " + in.Reason
	case "accept":
		if d != nil && d.Kind == "teaser" {
			if finding := mechanicalFinding(*d, r); finding != "" {
				e = errors.New(finding)
				break
			}
		}
		if d == nil || d.State != "held" || strings.TrimSpace(in.Reason) == "" || !eligibleException(*d, r) {
			e = errors.New("Only verified nonmaterial findings may be accepted with a reason")
			break
		}
		d.State = "accepted with warnings"
		r.Approved = false
		detail = "Operator accepted warning: " + in.Reason
	case "unapprove":
		if !r.Approved {
			e = errors.New("No release approval to withdraw")
			break
		}
		r.Approved = false
		refreshStatus(&r)
	case "approve":
		if e = editionTeaserError(r); e != nil {
			break
		}
		if !allAccepted(r) {
			e = errors.New("All required documents must be accepted first")
			break
		}
		// Linked approval may reserve and checkpoint a Scheduler claim. Keep
		// this run reserved while allowing checkpoints and unrelated requests.
		r.OperatorAssisted = true
		a.markActiveLocked(id, !r.Private)
		a.mu.Unlock()
		e = a.prepareReleaseWithToken(&r, in.NextToken)
		a.mu.Lock()
		a.clearActiveLocked(id)
		if e != nil {
			break
		}
		r.Approved = true
		r.Status = "approved"
		r.Reason = "Release approved; no destination has been sent yet"
	case "release":
		if e = editionTeaserError(r); e != nil {
			break
		}
		if !r.Approved || !allAccepted(r) {
			e = errors.New("Approve the exact reviewed edition first")
			break
		}
		if r.Private || a.testModeEnabled() {
			e = errors.New("Private imports and test mode cannot publish")
			break
		}
		for _, v := range r.Receipts {
			if (v.State == "intent" || v.State == "uncertain") && v.Destination != schedulerNotesDestination && v.Destination != schedulerResultDestination && v.Destination != driveTrashDestination && v.Destination != "Scheduler next content" {
				e = errors.New("Uncertain delivery requires reconciliation; no automatic resend")
				break
			}
		}
		work = "release"
	case "stop":
		if !a.canStop(r) {
			if r.Status != "running" {
				e = errors.New("Only active editorial work can be stopped")
			} else if r.Approved || hasEffects(r) || unknownReceipt(r) {
				e = errors.New("Release or uncertain work already started; stop is no longer available")
			} else {
				e = errors.New("Scheduler claim must settle before stop is available")
			}
			break
		}
		r.Status = "stopping"
		r.Reason = stopStoppingReason
		r.StopUncertain = false
		detail = "Operator requested stop"
		if !a.active[id] {
			r.Status = "stopped"
			r.Reason = stopStoppedReason
			r.StopResume = ""
		}
	case "resume":
		if r.Status != "stopped" {
			e = errors.New("Only a stopped run can be resumed")
			break
		}
		if !a.resumable(r) {
			e = errors.New("Stopped run cannot resume automatically; reconcile uncertain or released work")
			break
		}
		r.StopUncertain = false
		work = "resume"
		detail = "Operator resumed stopped work"
	default:
		e = errors.New("Unknown decision")
	}
	if e != nil {
		problem(w, 409, e.Error())
		return
	}
	if in.Action != "stop" && in.Action != "resume" && !liveManualMap {
		r.OperatorAssisted = true
	}
	if work != "" {
		r.Status = "running"
		if work == "release" {
			r.Status = "releasing"
		}
		r.Reason = "Working on " + work
		if in.Action != "resume" {
			r.StopResume = ""
		}
	} else if in.Action != "map" && in.Action != "approve" && in.Action != "stop" && in.Action != "resume" {
		refreshStatus(&r)
	}
	tx, e := a.db.Begin()
	if e != nil {
		problem(w, 500, "Decision not saved")
		return
	}
	defer tx.Rollback()
	if _, e = tx.Exec(`INSERT INTO actions VALUES(?,?,?)`, in.ActionID, id, digest); e == nil {
		e = a.saveTx(tx, &r, in.Action, detail)
	}
	if e == nil && in.Action == "map" && !r.Private && !r.Standalone && !a.testModeEnabled() {
		e = rememberMapping(tx, r.CampaignID, confirmed)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		problem(w, 500, "Decision not saved")
		return
	}
	a.queueProgress(r, in.Action)
	if work != "" {
		a.markActiveLocked(id, !r.Private)
		go a.runWork(id, work, in)
	} else if in.Action == "map" {
		if liveManualMap {
			e = a.startAutomaticLocked(&r)
		} else {
			e = a.startManualDraftLocked(&r)
		}
		if e != nil {
			problem(w, 500, "Automatic processing could not be started")
			return
		}
	}
	respond(w, a.publicRun(r))
}
func findDoc(r *Run, kind string) *Document {
	for i := range r.Documents {
		if r.Documents[i].Kind == kind {
			return &r.Documents[i]
		}
	}
	return nil
}
func optional(k string) bool {
	return k == "snarky" || k == "limerick" || k == "dramatic" || k == "campaign so far"
}
func accepted(d Document) bool {
	return d.State == "accepted" || d.State == "accepted with warnings" || d.State == "omitted" && optional(d.Kind)
}
func allAccepted(r Run) bool {
	if len(r.Documents) == 0 || findDoc(&r, "full") == nil || findDoc(&r, "teaser") == nil || editionTeaserError(r) != nil {
		return false
	}
	if data, err := runData(r); err == nil && !outlineReady(data) {
		return false
	}
	for _, d := range r.Documents {
		if !accepted(d) {
			return false
		}
	}
	return true
}
func unknownDocument(r Run) bool {
	for _, d := range r.Documents {
		if d.State == "drafting" || d.State == "revising" || d.State == "in review" {
			return true
		}
	}
	for _, p := range r.VariantProgress {
		if p.State == "uncertain" || p.State == "drafting" {
			return true
		}
	}
	data, err := runData(r)
	return err == nil && data.Outline != nil && (data.Outline.Pending != "" || data.Outline.InFlight)
}
func hasDerivatives(r Run) bool { return len(r.Documents) > 1 }
func hasEffects(r Run) bool {
	for _, v := range r.Receipts {
		if v.Destination != "Scheduler claim" && (v.State == "verified" || v.State == "queued" || v.State == "uncertain" || v.State == "intent" || v.State == "local journal") {
			return true
		}
	}
	return false
}
func unknownReceipt(r Run) bool {
	for _, v := range r.Receipts {
		if v.State == "intent" || v.State == "uncertain" {
			return true
		}
	}
	return false
}
func newCandidate(d *Document, text string) {
	if d.Revision > 0 {
		d.History = append(d.History, Candidate{d.Revision, d.Text, d.State})
	}
	d.Revision++
	d.Text = text
	d.Findings = nil
	d.Review = nil
}
func refreshStatus(r *Run) {
	r.Approved = false
	if allAccepted(*r) {
		r.Status = "review"
		r.Reason = "Editorial checks complete; review release separately"
	} else {
		r.Status = "held"
		r.Reason = "Editorial work remains; review or continue generation"
		if data, err := runData(*r); err == nil && data.Outline != nil && data.Outline.Status == "held" {
			r.Reason = "Outline held"
		}
	}
}

var errRunStopped = errors.New("Run stopped by operator")

const (
	stopStoppingReason  = "Stop requested; finishing current model operation"
	stopStoppedReason   = "Stopped by operator; resume to continue saved work"
	stopUncertainReason = "Stopped after an uncertain model operation; reconciliation required before resume"
)

// Worker checkpoints preserve accepted stop state instead of overwriting it
// with a stale local snapshot.
func (a *App) checkpoint(r *Run, stage, detail string) error {
	return a.checkpointStop(r, stage, detail, false)
}

// Reservation checkpoints still save in-flight results, but stop before the
// next model call when a stop was accepted before that call was dispatched.
func (a *App) reserveCheckpoint(r *Run, stage, detail string) error {
	return a.checkpointStop(r, stage, detail, true)
}

func (a *App) checkpointStop(r *Run, stage, detail string, reserve bool) error {
	if r.branch != nil {
		return a.branchCheckpointStop(r, stage, detail, reserve)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	before, beforeErr := a.load(r.ID)
	stopped := false
	if beforeErr == nil && (before.Status == "stopping" || before.Status == "stopped") {
		r.Status, r.Reason = before.Status, before.Reason
		r.StopUncertain, r.StopResume = before.StopUncertain, before.StopResume
		stopped = true
	}
	if beforeErr == nil && before.Version > r.Version {
		r.Version = before.Version
	}
	if reserve && stopped {
		stoppedRun := *r
		stoppedRun.Status, stoppedRun.Reason = "stopped", stopStoppedReason
		if stoppedRun.StopUncertain {
			stoppedRun.Reason = stopUncertainReason
		}
		baseline := before
		baseline.Status, baseline.Reason = "stopped", stopStoppedReason
		if baseline.StopUncertain {
			baseline.Reason = stopUncertainReason
		}
		// A pre-dispatch reservation must not turn a safely resumable stop
		// into a spurious blocked one. Keep existing safety guards for
		// states that were already unsafe to resume.
		if a.resumable(baseline) && !a.resumable(stoppedRun) {
			*r = baseline
		} else {
			*r = stoppedRun
		}
	}
	if err := a.save(r, stage, detail); err != nil {
		return err
	}
	if reserve && !stopped && beforeErr == nil {
		if after, err := a.load(r.ID); err == nil && (after.Status == "stopping" || after.Status == "stopped") {
			stopped = true
			baseline := before
			baseline.Status, baseline.Reason = "stopped", stopStoppedReason
			if baseline.StopUncertain {
				baseline.Reason = stopUncertainReason
			}
			if a.resumable(baseline) && !a.resumable(*r) {
				*r = baseline
			}
			r.Version, r.Updated = after.Version, after.Updated
			r.Status, r.Reason = "stopped", stopStoppedReason
			r.StopUncertain, r.StopResume = after.StopUncertain, after.StopResume
			if r.StopUncertain {
				r.Reason = stopUncertainReason
			}
			persisted := *r
			persisted.ResumeBlocked = false
			b, err := json.Marshal(&persisted)
			if err != nil {
				return err
			}
			if _, err := a.db.Exec(`UPDATE runs SET body=? WHERE id=?`, b, r.ID); err != nil {
				return err
			}
		}
	}
	if reserve && stopped {
		return errRunStopped
	}
	return nil
}

func (a *App) stopRequested(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(id)
	return err == nil && (current.Status == "stopping" || current.Status == "stopped")
}

// Cooperative boundary checked under a.mu before starting the next model
// operation. It persists all accumulated checkpoint state, then unwinds work.
func (a *App) stopBoundary(r *Run) error {
	if r.branch != nil {
		return a.branchStopBoundary(r)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(r.ID)
	if err != nil {
		return err
	}
	if current.Status != "stopping" && current.Status != "stopped" {
		return nil
	}
	if current.Version > r.Version {
		r.Version = current.Version
	}
	r.Status, r.Reason = "stopped", stopStoppedReason
	r.StopUncertain, r.StopResume = current.StopUncertain, current.StopResume
	if r.StopUncertain {
		r.Reason = stopUncertainReason
	}
	if err := a.save(r, "stopped", r.Reason); err != nil {
		return err
	}
	return errRunStopped
}

func (a *App) beginAutomaticRelease(r *Run) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(r.ID)
	if err != nil {
		return err
	}
	if current.Status == "stopping" || current.Status == "stopped" {
		return errRunStopped
	}
	r.Approved = true
	r.Status = "releasing"
	r.Reason = "Automatic release approved: all independent reviews clean"
	return a.save(r, "automatic approval", r.Reason)
}

func (a *App) runWork(id, work string, in Action) {
	r, e := a.load(id)
	if e != nil {
		a.mu.Lock()
		a.clearActiveLocked(id)
		a.mu.Unlock()
		return
	}
	if r.Status == "stopping" || r.Status == "stopped" {
		e = errRunStopped
	} else {
		switch work {
		case "retry evidence":
			e = a.retryEvidence(&r)
		case "generate":
			if isManualUpload(r) {
				e = a.automaticWork(&r)
			} else {
				e = a.generate(&r)
			}
		case "automatic":
			e = a.automaticWork(&r)
		case "review", "rewrite":
			e = a.documentWork(&r, work, in)
		case "resume":
			e = a.resumeStopped(&r)
		case "release":
			e = a.publish(&r)
		}
	}
	a.mu.Lock()
	defer func() { a.clearActiveLocked(id); a.mu.Unlock() }()
	current, loadErr := a.load(id)
	stopAccepted := errors.Is(e, errRunStopped) || loadErr == nil && (current.Status == "stopping" || current.Status == "stopped")
	if stopAccepted {
		if loadErr == nil && current.Version > r.Version {
			r.Version = current.Version
		}
		r.Status, r.Reason = "stopped", stopStoppedReason
		if e != nil && !errors.Is(e, errRunStopped) {
			r.StopUncertain = true
			r.Reason = stopUncertainReason
			r.StopResume = ""
		} else {
			r.StopUncertain = false
			if work != "" && work != "resume" {
				r.StopResume = work
			}
		}
		// Stop is neither an error nor a hold: preserve checkpoints/usages,
		// clear the worker, and leave the run resumable.
		_ = a.save(&r, "stopped", r.Reason)
		return
	}
	if e != nil {
		if r.Status != "interrupted" {
			r.Status = "held"
		}
		if unknownDocument(r) || unknownReceipt(r) {
			r.Status = "interrupted"
		}
		r.Reason = e.Error()
		_ = a.save(&r, "attention", r.Reason)
		return
	}
	if work == "resume" {
		if r.Status == "running" {
			refreshStatus(&r)
		}
	} else if work != "release" && work != "automatic" && work != "retry evidence" && !(work == "generate" && isManualUpload(r)) {
		refreshStatus(&r)
	}
	_ = a.save(&r, "checkpoint", r.Reason)
}

func pendingDocument(r Run) *Document {
	for i := range r.Documents {
		if r.Documents[i].State == "in review" || r.Documents[i].State == "revising" {
			return &r.Documents[i]
		}
	}
	return nil
}

func (a *App) resumeStopped(r *Run) error {
	// ponytail: resume continues saved evidence and pending document work; mid-analysis
	// checkpoints and drafting reservations still require reconciliation instead of replay.
	if r.StopUncertain {
		return errors.New("Stopped run has an uncertain model request; reconcile before resuming")
	}
	for _, p := range r.VariantProgress {
		if p.State == "uncertain" {
			return errors.New("Uncertain variant work requires reconciliation before resuming")
		}
	}
	if r.Approved || hasEffects(*r) || unknownReceipt(*r) {
		return errors.New("Uncertain or released work requires reconciliation before resuming")
	}
	if data, err := runData(*r); err == nil && data.Outline != nil {
		if data.Outline.InFlight {
			return errors.New("In-flight outline operation requires reconciliation")
		}
		if data.Outline.Pending != "" {
			if err := a.resumeOutline(r); err != nil {
				return err
			}
		}
	}
	for {
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		d := pendingDocument(*r)
		if d == nil {
			break
		}
		work, reason := "review", "Resume saved review"
		if d.State == "revising" {
			work, reason = "rewrite", "Resume saved rewrite"
		}
		if err := a.documentWork(r, work, Action{Kind: d.Kind, Reason: reason}); err != nil {
			return err
		}
	}
	if err := a.stopBoundary(r); err != nil {
		return err
	}
	if unknownDocument(*r) {
		return errors.New("Drafting request needs reconciliation; automatic replay is disabled")
	}
	switch r.StopResume {
	case "review", "rewrite":
		refreshStatus(r)
		return nil
	case "automatic":
		if !a.automaticWorkEnabled(*r) {
			return errors.New("Automatic editorial work not authorized")
		}
		return a.automaticWork(r)
	}
	if isManualUpload(*r) || a.automaticWorkEnabled(*r) {
		return a.automaticWork(r)
	}
	return a.generate(r)
}
func (a *App) receipt(r *Run, dest, state, detail string) error {
	for i := range r.Receipts {
		if r.Receipts[i].Destination == dest {
			r.Receipts[i] = Receipt{dest, state, detail}
			return a.checkpoint(r, "delivery", fmt.Sprintf("%s: %s", dest, state))
		}
	}
	r.Receipts = append(r.Receipts, Receipt{dest, state, detail})
	return a.checkpoint(r, "delivery", fmt.Sprintf("%s: %s", dest, state))
}
func receiptState(r Run, dest string) string {
	for _, v := range r.Receipts {
		if v.Destination == dest {
			return v.State
		}
	}
	return ""
}
