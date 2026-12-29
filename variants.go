// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"slices"
	"sync"
)

// VariantProgress is the sanitized durable/public status of one variant branch.
// Action only ever contains a fixed local stage name, never a provider detail.
type VariantProgress struct {
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Action  string `json:"action,omitempty"`
	Attempt int    `json:"attempt"`
	Limit   int    `json:"limit"`
}

type variantBranch struct {
	kind             string
	boundaryPassed   bool
	reviewDispatched bool
}

func variantStateForDocument(d Document) string {
	switch d.State {
	case "drafting":
		return "drafting"
	case "in review":
		return "reviewing"
	case "revising":
		return "revising"
	case "accepted":
		return "accepted"
	case "accepted with warnings":
		return "accepted_warnings"
	case "held", "reopened":
		return "held"
	case "omitted":
		return "omitted"
	default:
		return "held"
	}
}

func safeVariantAction(stage string) string {
	switch stage {
	case "draft":
		return "draft"
	case "review":
		return "review"
	case "rewrite":
		return "rewrite"
	case "verdict":
		return "verdict"
	case "limerick selection":
		return "limerick_selection"
	case "limerick correction":
		return "limerick_correction"
	case "edit rejected":
		return "edit"
	default:
		return ""
	}
}

func syncVariantProgress(r *Run) {
	if len(r.VariantProgress) == 0 {
		return
	}
	for i := range r.VariantProgress {
		p := &r.VariantProgress[i]
		if p.State == "uncertain" {
			continue
		}
		d := findDoc(r, p.Kind)
		if d == nil {
			continue
		}
		p.State = variantStateForDocument(*d)
		p.Attempt = d.Used
		if d.Max > 0 {
			p.Limit = d.Max
		}
		if p.State == "accepted" || p.State == "accepted_warnings" || p.State == "held" || p.State == "paused" || p.State == "omitted" {
			p.Action = ""
		}
	}
}

func upsertVariantProgress(r *Run, p VariantProgress) {
	for i := range r.VariantProgress {
		if r.VariantProgress[i].Kind != p.Kind {
			continue
		}
		old := &r.VariantProgress[i]
		old.State = p.State
		old.Action = p.Action
		old.Attempt = p.Attempt
		if p.Limit > 0 {
			old.Limit = p.Limit
		}
		return
	}
	r.VariantProgress = append(r.VariantProgress, p)
}

func setVariantProgressState(r *Run, kind, state string) bool {
	for i := range r.VariantProgress {
		if r.VariantProgress[i].Kind != kind {
			continue
		}
		p := &r.VariantProgress[i]
		action := p.Action
		if state == "paused" || state == "uncertain" || state == "accepted" || state == "accepted_warnings" || state == "held" || state == "omitted" {
			action = ""
		}
		changed := p.State != state || p.Action != action
		p.State, p.Action = state, action
		return changed
	}
	r.VariantProgress = append(r.VariantProgress, VariantProgress{Kind: kind, State: state})
	return true
}

func initVariantProgress(r *Run, kinds, start []string, m *Models) {
	old := map[string]VariantProgress{}
	for _, p := range r.VariantProgress {
		old[p.Kind] = p
	}
	out := make([]VariantProgress, 0, len(kinds))
	for _, kind := range kinds {
		p, ok := old[kind]
		p.Kind = kind
		if d := findDoc(r, kind); d != nil {
			p.State = variantStateForDocument(*d)
			p.Action = ""
			p.Attempt = d.Used
			if d.Max > 0 {
				p.Limit = d.Max
			}
		} else if slices.Contains(start, kind) {
			p = VariantProgress{Kind: kind, State: "queued", Limit: m.RewriteLimit(kind)}
		} else if !ok {
			p = VariantProgress{Kind: kind, State: "queued", Limit: m.RewriteLimit(kind)}
		}
		out = append(out, p)
	}
	r.VariantProgress = out
}

func cloneDocument(d Document) Document {
	out := d
	out.Findings = slices.Clone(d.Findings)
	out.Review = slices.Clone(d.Review)
	out.History = slices.Clone(d.History)
	return out
}

func cloneRunSnapshot(r Run) Run {
	out := r
	out.Documents = make([]Document, len(r.Documents))
	for i, d := range r.Documents {
		out.Documents[i] = cloneDocument(d)
	}
	out.VariantProgress = slices.Clone(r.VariantProgress)
	return out
}

func documentRank(kind string) int {
	switch kind {
	case "full":
		return 0
	case "snarky":
		return 1
	case "limerick":
		return 2
	case "dramatic":
		return 3
	case "campaign so far":
		return 4
	case "teaser":
		return 5
	default:
		return 6
	}
}

func putDocument(r *Run, d Document) {
	for i := range r.Documents {
		if r.Documents[i].Kind == d.Kind {
			r.Documents[i] = d
			return
		}
	}
	idx := len(r.Documents)
	for i := range r.Documents {
		if documentRank(r.Documents[i].Kind) > documentRank(d.Kind) {
			idx = i
			break
		}
	}
	r.Documents = append(r.Documents, Document{})
	copy(r.Documents[idx+1:], r.Documents[idx:])
	r.Documents[idx] = d
}

func removeDocument(r *Run, kind string) {
	for i := range r.Documents {
		if r.Documents[i].Kind != kind {
			continue
		}
		copy(r.Documents[i:], r.Documents[i+1:])
		r.Documents = r.Documents[:len(r.Documents)-1]
		return
	}
}

func mergeBranchRun(before Run, branch *Run, kind, stage string) Run {
	out := cloneRunSnapshot(before)
	bd := findDoc(branch, kind)
	// Persist every branch Document, including the limerick drafting
	// reservation; unselected poems stay out of Document.Text.
	if bd != nil {
		putDocument(&out, cloneDocument(*bd))
	}
	state, action := "queued", safeVariantAction(stage)
	attempt, limit := 0, 0
	if bd != nil {
		state = variantStateForDocument(*bd)
		attempt, limit = bd.Used, bd.Max
	}
	if state == "accepted" || state == "accepted_warnings" || state == "held" || state == "paused" || state == "uncertain" || state == "omitted" || bd == nil {
		action = ""
	}
	upsertVariantProgress(&out, VariantProgress{Kind: kind, State: state, Action: action, Attempt: attempt, Limit: limit})
	return out
}

func branchReservationRollback(before, candidate Run, kind string) bool {
	beforeDoc, candDoc := findDoc(&before, kind), findDoc(&candidate, kind)
	if candDoc == nil {
		return false
	}
	switch candDoc.State {
	case "drafting":
		// Initial draft reservation has not dispatched a model call.
		return beforeDoc == nil || beforeDoc.State != "drafting"
	case "revising":
		// A new rewrite/correction attempt: restore the prior persisted
		// document, used count and verdict before the attempt is spent.
		return beforeDoc == nil || candDoc.Used > beforeDoc.Used
	default:
		// Newly completed in-review bytes and settled results are kept.
		return false
	}
}

func sameInReview(beforeDoc, candDoc *Document) bool {
	return beforeDoc != nil && candDoc != nil && beforeDoc.State == "in review" && candDoc.State == "in review" &&
		beforeDoc.Revision == candDoc.Revision && beforeDoc.Used == candDoc.Used && beforeDoc.Text == candDoc.Text
}

func branchReservationUncertain(before, candidate Run, kind string, branch *variantBranch) bool {
	beforeDoc, candDoc := findDoc(&before, kind), findDoc(&candidate, kind)
	if candDoc == nil {
		return false
	}
	switch candDoc.State {
	case "revising":
		// Same-attempt revising reservation refused by stop (new attempt was
		// rolled back above): writer/compare sequence or spent attempt remains.
		return true
	case "in review":
		// Between corrective review calls after a review already dispatched.
		return branch != nil && branch.reviewDispatched && sameInReview(beforeDoc, candDoc)
	case "drafting":
		// Partial limerick competition: candidates were dispatched and no
		// losing verse may be persisted; resume replay is unsafe.
		return kind == "limerick" && branch != nil && branch.boundaryPassed &&
			beforeDoc != nil && beforeDoc.State == "drafting"
	default:
		return false
	}
}

func syncBranchAfterCommit(r *Run, chosen Run) {
	r.Version, r.Updated = chosen.Version, chosen.Updated
	r.Status, r.Reason = chosen.Status, chosen.Reason
	r.StopUncertain, r.StopResume = chosen.StopUncertain, chosen.StopResume
	r.ResumeBlocked = false
}

func (a *App) branchCheckpointStop(r *Run, stage, detail string, reserve bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	kind := r.branch.kind
	before, err := a.load(r.ID)
	if err != nil {
		return err
	}
	stopped := before.Status == "stopping" || before.Status == "stopped"
	candidate := mergeBranchRun(before, r, kind, stage)
	chosen := candidate
	if reserve && stopped {
		if branchReservationRollback(before, candidate, kind) {
			chosen = cloneRunSnapshot(before)
		} else if branchReservationUncertain(before, candidate, kind, r.branch) {
			setVariantProgressState(&chosen, kind, "uncertain")
		}
	}
	if stopped {
		// Keep the authoritative stopping state while siblings still drain.
		chosen.Status, chosen.Reason = before.Status, before.Reason
		chosen.StopUncertain, chosen.StopResume = before.StopUncertain, before.StopResume
	}
	if err := a.save(&chosen, stage, detail); err != nil {
		return err
	}
	syncBranchAfterCommit(r, chosen)
	if reserve && stopped {
		return errRunStopped
	}
	return nil
}

func (a *App) branchStopBoundary(r *Run) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(r.ID)
	if err != nil {
		return err
	}
	kind := r.branch.kind
	bd := findDoc(r, kind)
	if current.Status != "stopping" && current.Status != "stopped" {
		// Record that this boundary may dispatch a model call before the next
		// cooperative stop check.
		r.branch.boundaryPassed = true
		r.branch.reviewDispatched = bd != nil && bd.State == "in review"
		return nil
	}
	merged := mergeBranchRun(current, r, kind, "stopped")
	switch {
	case bd == nil:
		setVariantProgressState(&merged, kind, "paused")
	case bd.State == "drafting" && kind == "limerick":
		if r.branch.boundaryPassed {
			// Keep the empty drafting reservation, never losing candidates;
			// dispatched competition requires reconciliation.
			setVariantProgressState(&merged, kind, "uncertain")
		} else {
			// First stop boundary before any candidate dispatch: safe to requeue.
			removeDocument(&merged, kind)
			setVariantProgressState(&merged, kind, "paused")
		}
	case bd.State == "drafting":
		removeDocument(&merged, kind)
		setVariantProgressState(&merged, kind, "paused")
	case bd.State == "revising":
		// Writer/compare partial sequence or an already spent attempt.
		setVariantProgressState(&merged, kind, "uncertain")
	case bd.State == "in review" && r.branch.reviewDispatched:
		// Interrupted between corrective review calls after a review dispatched.
		setVariantProgressState(&merged, kind, "uncertain")
	}
	merged.Status, merged.Reason = current.Status, current.Reason
	merged.StopUncertain, merged.StopResume = current.StopUncertain, current.StopResume
	if err := a.save(&merged, "stopped", current.Reason); err != nil {
		return err
	}
	syncBranchAfterCommit(r, merged)
	return errRunStopped
}

func (a *App) finalizeVariantGroup(id string, started []string, results []error) (Run, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	auth, err := a.load(id)
	if err != nil {
		return Run{}, err
	}
	prev := slices.Clone(auth.VariantProgress)
	for i, kind := range started {
		if results[i] != nil && !errors.Is(results[i], errRunStopped) {
			setVariantProgressState(&auth, kind, "uncertain")
		}
	}
	syncVariantProgress(&auth)
	if auth.Status == "stopping" || auth.Status == "stopped" {
		for i := range auth.VariantProgress {
			p := &auth.VariantProgress[i]
			if p.State == "uncertain" || p.State == "accepted" || p.State == "accepted_warnings" || p.State == "held" {
				continue
			}
			if findDoc(&auth, p.Kind) == nil && p.State != "paused" {
				p.State, p.Action = "paused", ""
			}
		}
	}
	if !slices.Equal(prev, auth.VariantProgress) {
		if err := a.save(&auth, "checkpoint", "Variant group settled"); err != nil {
			return auth, err
		}
	}
	return auth, nil
}

func (a *App) generateVariants(r *Run, m *Models, cues []SourceCue, ev []Evidence, data RunData) (bool, error) {
	kinds := []string{"snarky", "limerick"}
	if data.Dramatic {
		kinds = append(kinds, "dramatic")
	}
	var start []string
	for _, kind := range kinds {
		d := findDoc(r, kind)
		if d != nil {
			if accepted(*d) || optional(kind) && d.State == "held" {
				continue
			}
			return false, nil
		}
		start = append(start, kind)
	}
	if len(start) == 0 {
		if len(r.VariantProgress) == 0 {
			return true, nil
		}
		syncVariantProgress(r)
		return true, nil
	}
	if err := a.stopBoundary(r); err != nil {
		return false, err
	}
	initVariantProgress(r, kinds, start, m)
	if err := a.checkpoint(r, "draft", "Variant group queued"); err != nil {
		return false, err
	}
	if err := a.stopBoundary(r); err != nil {
		return false, err
	}
	jobs := make([]Run, len(start))
	for i, kind := range start {
		snap := cloneRunSnapshot(*r)
		snap.branch = &variantBranch{kind: kind}
		snap.Documents = append(snap.Documents, Document{Kind: kind, Max: m.RewriteLimit(kind), State: "drafting"})
		jobs[i] = snap
	}
	results := make([]error, len(start))
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			local := &jobs[i]
			kind := local.branch.kind
			d := findDoc(local, kind)
			err := a.reserveCheckpoint(local, "draft", kind+": initial writer reserved")
			if err == nil {
				if kind == "limerick" {
					err = a.selectLimerick(local, d, m, cues, ev)
				} else {
					err = a.writeAndReview(local, d, m, cues, ev, "")
				}
			}
			results[i] = err
		}(i)
	}
	wg.Wait()
	stopped := false
	var firstErr error
	for _, err := range results {
		if err == nil {
			continue
		}
		if errors.Is(err, errRunStopped) {
			stopped = true
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	auth, err := a.finalizeVariantGroup(r.ID, start, results)
	if auth.ID != "" {
		*r = auth
	}
	if err != nil {
		return false, err
	}
	if firstErr != nil {
		return false, firstErr
	}
	if stopped || auth.Status == "stopping" || auth.Status == "stopped" {
		return false, errRunStopped
	}
	for _, kind := range start {
		d := findDoc(r, kind)
		if d == nil {
			return false, errors.New("Variant branch did not save a document")
		}
		if !accepted(*d) && !(optional(kind) && d.State == "held") {
			return false, nil
		}
	}
	return true, nil
}
