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
	if r.Version != in.Version || a.active[id] {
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
	default:
		e = errors.New("Unknown decision")
	}
	if e != nil {
		problem(w, 409, e.Error())
		return
	}
	r.OperatorAssisted = true
	if work != "" {
		r.Status = "running"
		if work == "release" {
			r.Status = "releasing"
		}
		r.Reason = "Working on " + work
	} else if in.Action != "map" && in.Action != "approve" {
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
	return false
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
	}
}
func (a *App) checkpoint(r *Run, stage, detail string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.save(r, stage, detail)
}
func (a *App) runWork(id, work string, in Action) {
	defer func() { a.mu.Lock(); a.clearActiveLocked(id); a.mu.Unlock() }()
	r, e := a.load(id)
	if e != nil {
		return
	}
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
	case "release":
		e = a.publish(&r)
	}
	if e != nil {
		if r.Status != "interrupted" {
			r.Status = "held"
		}
		if unknownDocument(r) || unknownReceipt(r) {
			r.Status = "interrupted"
		}
		r.Reason = e.Error()
		_ = a.checkpoint(&r, "attention", r.Reason)
		return
	}
	if work != "release" && work != "automatic" && work != "retry evidence" && !(work == "generate" && isManualUpload(r)) {
		refreshStatus(&r)
	}
	_ = a.checkpoint(&r, "checkpoint", r.Reason)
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
