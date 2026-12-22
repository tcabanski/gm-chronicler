// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

func mappingKey(campaign string) string { return "speaker-mapping:" + campaign }

// Persist only an explicit operator confirmation as part of the action transaction.
func rememberMapping(tx *sql.Tx, campaign string, resolved map[string]Identity) error {
	b, err := json.Marshal(resolved)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, mappingKey(campaign), string(b))
	return err
}

func (a *App) automaticEnabled(r Run) bool {
	return !r.Private && !r.Standalone && !a.cfg.TestMode && a.cfg.Automation && !r.OperatorAssisted && slices.Contains(a.cfg.AutoCampaigns, r.CampaignID)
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

// Reuse exact confirmed label + track name + user ID, never name-only matches.
// A changed voice/track set or collision needs a new human confirmation.
func reuseMapping(r Run, s Source, saved map[string]Identity) (map[string]string, error) {
	if len(saved) != len(s.Info.Tracks) {
		return nil, errors.New("Recorded track set differs from confirmation")
	}
	mapping := map[string]string{}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, t := range s.Info.Tracks {
		if t.ID == "" || t.Name == "" || ids[t.ID] || names[t.Name] {
			return nil, errors.New("Recorded track identity collision")
		}
		ids[t.ID], names[t.Name] = true, true
	}
	for label, t := range saved {
		mapping[label] = t.ID
	}
	resolved, err := validateSourceMapping(r, s, mapping)
	if err != nil {
		return nil, err
	}
	for label, t := range resolved {
		if t != saved[label] {
			return nil, errors.New("Recorded track identity changed")
		}
	}
	return mapping, nil
}

// Called only at scan admission, with a.mu held and admission already durable.
// Never starts an existing ready/held editorial run, nor resumes uncertain work.
func (a *App) startAutomaticLocked(r *Run, s Source) error {
	if !a.automaticEnabled(*r) || r.Status != "held" || r.Source.CueCount == 0 || len(s.Cues) == 0 || r.Attempt != 0 || r.Approved || len(r.Mapping)+len(r.Documents)+len(r.Receipts) != 0 || a.active[r.ID] {
		return nil
	}
	data, err := runData(*r)
	if err != nil {
		return err
	}
	if data.SourceHash == "" || data.DriveID == "" || data.DriveRevision == "" || !automaticPolicy(data) {
		return nil
	}
	var raw string
	if err = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey(r.CampaignID)).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil // First recording requires operator confirmation.
	} else if err != nil {
		return err
	}
	var saved map[string]Identity
	if json.Unmarshal([]byte(raw), &saved) != nil {
		return errors.New("Saved speaker mapping invalid")
	}
	mapping, err := reuseMapping(*r, s, saved)
	if err != nil {
		r.Reason = "Saved speaker mapping does not exactly match; confirm recorded speakers"
		return a.save(r, "mapping held", r.Reason)
	}
	r.Mapping = mapping
	r.Status = "running"
	r.Reason = "Exact confirmed speaker mapping reused; automatic editorial work started"
	if err = a.save(r, "automatic generation", r.Reason); err != nil {
		return err
	}
	a.active[r.ID] = true
	go a.runWork(r.ID, "automatic", Action{})
	return nil
}

func cleanEdition(r Run) bool {
	data, err := runData(r)
	if err != nil {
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
		if d == nil || d.State != "accepted" || len(d.Findings) != 0 {
			return false
		}
		var review Review
		if json.Unmarshal(d.Review, &review) != nil || review.Verdict != "clean" || len(review.Findings) != 0 {
			return false
		}
		if decision, err := EvaluateReview(review); err != nil || decision != ReviewAccept {
			return false
		}
	}
	return true
}

func (a *App) automaticWork(r *Run) error {
	if !a.automaticEnabled(*r) {
		return errors.New("Automatic editorial work not authorized")
	}
	if err := a.generate(r); err != nil {
		return err
	}
	if !a.cfg.AutoPublish || !cleanEdition(*r) || unknownReceipt(*r) {
		refreshStatus(r)
		return nil
	}
	if err := a.prepareRelease(r); err != nil {
		return err
	}
	r.Approved = true
	r.Status = "releasing"
	r.Reason = "Automatic release approved: all independent reviews clean"
	if err := a.checkpoint(r, "automatic approval", r.Reason); err != nil {
		return err
	}
	return a.publish(r)
}
