// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

func mappingKey(campaign string) string { return "speaker-mapping:" + campaign }

// Persist only an explicit operator confirmation as part of the action transaction.
func rememberMapping(tx *sql.Tx, campaign string, resolved map[string]Identity) error {
	var raw string
	saved := map[string]Identity{}
	if err := tx.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey(campaign)).Scan(&raw); err == nil {
		if err := json.Unmarshal([]byte(raw), &saved); err != nil || saved == nil {
			return errors.New("Saved speaker mapping invalid")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for label, track := range resolved {
		saved[label] = track
	}
	b, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, mappingKey(campaign), string(b))
	return err
}

func isManualUpload(r Run) bool {
	data, err := runData(r)
	return err == nil && data.ManualUpload
}

func (a *App) automaticEnabled(r Run) bool {
	if r.Private || r.Standalone || a.testModeEnabled() || !a.cfg.Automation || r.OperatorAssisted || !slices.Contains(a.cfg.AutoCampaigns, r.CampaignID) {
		return false
	}
	data, err := runData(r)
	return err == nil && !data.ManualUpload && a.localManagedAllowed(r, data)
}

func (a *App) manualAutomaticEnabled(r Run) bool {
	data, err := runData(r)
	if err != nil || !data.ManualUpload || r.Private || r.Standalone || a.testModeEnabled() {
		return false
	}
	return a.managedRecording(r, data) && automaticPolicy(data)
}

func (a *App) automaticWorkEnabled(r Run) bool {
	if data, err := runData(r); err == nil && data.ManualUpload {
		return a.manualAutomaticEnabled(r)
	}
	return a.automaticEnabled(r)
}

// Manual auto-draft intent is persisted per run so legacy held imports keep
// their original ready-then-explicit-generate workflow. Drafting never implies
// publication or managed authority.
func (a *App) manualDraftEnabled(r Run) bool {
	data, err := runData(r)
	return err == nil && data.AutoDraft && !data.ManualUpload && (r.Private || r.Standalone && !a.testModeEnabled())
}

// Scheduler v1 has no editorial approval flag. Its known settings are
// operational permissions and rules are scheduling recurrences. Unknown
// fields may introduce new policy, so unattended work fails closed.
func automaticPolicy(data RunData) bool {
	var settings CampaignSettings
	decoder := json.NewDecoder(bytes.NewReader(data.WorkflowSettings))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&settings) != nil || settings != data.Settings || settings.Mode != "full" || settings.PrepDelivery {
		return false
	}
	var rules []struct {
		ID         string `json:"id"`
		CampaignID string `json:"campaignId"`
		Effective  string `json:"effective"`
		FirstDate  string `json:"firstDate"`
		LocalTime  string `json:"localTime"`
		Timezone   string `json:"timezone"`
		HonorsDst  bool   `json:"honorsDst"`
		Duration   int    `json:"duration"`
		Pattern    string `json:"pattern"`
		Ordinal    *int   `json:"ordinal"`
	}
	decoder = json.NewDecoder(bytes.NewReader(data.Rules))
	decoder.DisallowUnknownFields()
	return decoder.Decode(&rules) == nil && rules != nil
}

func frozenAutomaticPolicy(r Run, current SchedulerWorkflow) bool {
	data, err := runData(r)
	if err != nil || !automaticPolicy(data) {
		return false
	}
	for _, pair := range [][2]json.RawMessage{{data.WorkflowSettings, current.Settings}, {data.Rules, current.Rules}} {
		var old, fresh bytes.Buffer
		if json.Compact(&old, pair[0]) != nil || json.Compact(&fresh, pair[1]) != nil || !bytes.Equal(old.Bytes(), fresh.Bytes()) {
			return false
		}
	}
	return true
}

// Reserve confirmed identities, then exact handles, before considering shortened handles.
func reuseMapping(r Run, s Source, saved map[string]Identity) (map[string]string, error) {
	mapping := map[string]string{}
	used := map[string]bool{}
	labels := SpeakerLabels(s.Cues)
	for _, label := range labels {
		confirmed, known := saved[label]
		if !known {
			continue
		}
		if !slices.Contains(s.Info.Tracks, confirmed) || used[confirmed.ID] {
			return nil, fmt.Errorf("Confirmed identity for %q changed or is ambiguous; confirm recorded speakers", label)
		}
		mapping[label], used[confirmed.ID] = confirmed.ID, true
	}
	for _, label := range labels {
		if mapping[label] != "" {
			continue
		}
		for _, t := range s.Info.Tracks {
			if strings.EqualFold(strings.TrimSuffix(label, "#0"), strings.TrimSuffix(t.Name, "#0")) {
				if used[t.ID] || mapping[label] != "" {
					return nil, fmt.Errorf("Conflicting recorded track for %q; confirm recorded speakers", label)
				}
				mapping[label], used[t.ID] = t.ID, true
			}
		}
	}
	for _, label := range labels {
		if mapping[label] != "" {
			continue
		}
		var candidates []Identity
		for _, t := range s.Info.Tracks {
			stem := strings.TrimRight(strings.TrimSuffix(t.Name, "#0"), "0123456789")
			if !used[t.ID] && strings.ContainsFunc(stem, func(r rune) bool { return !unicode.IsNumber(r) }) && strings.EqualFold(strings.TrimSuffix(label, "#0"), stem) {
				candidates = append(candidates, t)
			}
		}
		if len(candidates) != 1 {
			return nil, fmt.Errorf("No unique recorded track for %q; confirm recorded speakers", label)
		}
		mapping[label] = candidates[0].ID
	}
	if _, err := validateSourceMapping(r, s, mapping); err != nil {
		return nil, err
	}
	return mapping, nil
}

// Called under a.mu at admission only. Inferred mappings are never remembered.
func (a *App) resolveMapping(r *Run, s Source, campaign string) error {
	var saved map[string]Identity
	var raw string
	if err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey(campaign)).Scan(&raw); err == nil {
		if json.Unmarshal([]byte(raw), &saved) != nil || saved == nil {
			return errors.New("Saved speaker mapping invalid")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	mapping, err := reuseMapping(*r, s, saved)
	if err != nil {
		r.Mapping = map[string]string{}
		r.Status, r.Reason = "held", err.Error()
		return nil
	}
	r.Mapping = mapping
	r.Status, r.Reason = "ready", "Recorded speakers matched against frozen Scheduler roster; ready to draft"
	return nil
}

// Called only at scan or live manual-upload admission (or its mapping
// confirmation), with a.mu held and admission already durable. Never called
// for existing editorial runs or to resume uncertain work.
func (a *App) startAutomaticLocked(r *Run) error {
	if !a.automaticWorkEnabled(*r) || r.Status != "ready" || r.Source.CueCount == 0 || r.Attempt != 0 || r.Approved || len(r.Mapping) == 0 || len(r.Documents)+len(r.Receipts) != 0 || a.active[r.ID] {
		return nil
	}
	data, err := runData(*r)
	if err != nil {
		return err
	}
	if !a.managedRecording(*r, data) || !automaticPolicy(data) {
		return nil
	}
	r.Status = "running"
	r.Reason = "Recorded speakers matched; automatic editorial work started"
	if err = a.save(r, "automatic generation", r.Reason); err != nil {
		return err
	}
	a.markActiveLocked(r.ID, !r.Private)
	go a.runWork(r.ID, "automatic", Action{})
	return nil
}

// Called with a.mu held only after durable admission or mapping confirmation.
func (a *App) startManualDraftLocked(r *Run) error {
	if !a.manualDraftEnabled(*r) || r.Status != "ready" || r.Source.CueCount == 0 || r.Attempt != 0 || r.Approved || len(r.Mapping) == 0 || len(r.Documents)+len(r.Receipts) != 0 || a.active[r.ID] {
		return nil
	}
	r.Status = "running"
	r.Reason = "Speaker mapping confirmed; automatic drafting started"
	if err := a.save(r, "automatic generation", r.Reason); err != nil {
		return err
	}
	a.markActiveLocked(r.ID, !r.Private)
	go a.runWork(r.ID, "generate", Action{})
	return nil
}

func cleanEdition(r Run) bool {
	if editionTeaserError(r) != nil {
		return false
	}
	data, err := runData(r)
	if err != nil {
		return false
	}
	if data.Outline != nil && (data.Outline.Accepted == nil || data.Outline.Pending != "" || data.Outline.InFlight || len(data.Outline.Accepted.Warnings) != 0) {
		return false
	}
	kinds := []string{"full", "snarky", "limerick", "campaign so far", "teaser"}
	if data.Dramatic {
		kinds = append(kinds, "dramatic")
	}
	if len(r.Documents) != len(kinds) {
		return false
	}
	for _, kind := range kinds {
		d := findDoc(&r, kind)
		if d == nil || d.State != "accepted" {
			return false
		}
		var review Review
		if strictJSON(string(d.Review), &review) != nil || (review.Verdict != "clean" && review.Verdict != "suggestion") || len(review.Findings) != len(d.Findings) {
			return false
		}
		if decision, err := EvaluateReview(review); err != nil || decision != ReviewAccept {
			return false
		}
		if review.Verdict == "suggestion" && mechanicalFinding(*d, r) != "" {
			return false
		}
		for i, f := range review.Findings {
			if d.Findings[i] != f.Severity+" / "+string(f.Code)+": "+f.Description {
				return false
			}
		}
	}
	return true
}

func (a *App) automaticWork(r *Run) error {
	if !a.automaticWorkEnabled(*r) {
		return errors.New("Automatic editorial work not authorized")
	}
	data, err := runData(*r)
	if err != nil || !a.managedRecording(*r, data) || !automaticPolicy(data) {
		return errors.New("Managed automatic recording authorization unavailable")
	}
	if err := a.generate(r); err != nil {
		return err
	}
	if err := a.stopBoundary(r); err != nil {
		return err
	}
	if !a.cfg.AutoPublish || !cleanEdition(*r) || unknownReceipt(*r) {
		refreshStatus(r)
		return nil
	}
	if err := a.prepareRelease(r); err != nil {
		return err
	}
	if err := a.beginAutomaticRelease(r); err != nil {
		return err
	}
	return a.publish(r)
}
