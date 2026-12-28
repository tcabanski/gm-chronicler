// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const legacyEvidenceInterruption = "Evidence request did not complete; reconcile before retrying"

var jsonEscape = regexp.MustCompile(`(?:\\(?:u[0-9a-fA-F]{4}|["\\/bfnrt]))+`)

// Check literal and JSON-escaped credentials, even inside malformed JSON.
func escapedSecret(text, secret string) bool {
	if secret == "" {
		return false
	}
	for i := 0; i < 8; i++ {
		if strings.Contains(text, secret) {
			return true
		}
		decoded := jsonEscape.ReplaceAllStringFunc(text, func(s string) string {
			var value string
			if json.Unmarshal([]byte(`"`+s+`"`), &value) != nil {
				return s
			}
			return value
		})
		if decoded == text {
			return false
		}
		text = decoded
	}
	return true // ambiguous nested escaping: fail closed
}

func evidencePrefix(data RunData, cues []SourceCue) ([]Evidence, int, error) {
	if data.Analysis != nil && data.Analysis.Complete {
		b, _ := json.Marshal(cues)
		if hash(b) != data.Analysis.CueHash {
			return nil, 0, errors.New("Frozen analysis does not match source cues")
		}
	}
	var evidence []Evidence
	if len(data.Evidence) > 0 && string(data.Evidence) != "null" && strictJSON(string(data.Evidence), &evidence) != nil {
		return nil, 0, errors.New("Frozen evidence invalid")
	}
	covered := 0
	for _, window := range evidence {
		end := covered + len(window.Coverage)
		if end > len(cues) || end == covered || ValidateEvidence(window, cues[covered:end]) != nil {
			return nil, 0, errors.New("Frozen evidence does not match source cues")
		}
		covered = end
	}
	return evidence, covered, nil
}

func evidenceWindowEnd(cues []SourceCue, start int) int {
	end, size := start, 0
	for end < len(cues) && size+len(cues[end].Text) < 48000 && end-start < 120 {
		size += len(cues[end].Text)
		end++
	}
	return end
}

// The attempt number is the durable reservation's run version, including on
// explicit retries and restarts. Never replace an existing rejected artifact.
func (a *App) retainEvidence(r Run, m *Models, start, end int, content string) {
	name := fmt.Sprintf("evidence-rejected-%s-%d-%d-%d-%s.txt", hash([]byte(r.ID)), start+1, end, r.Version, randomID())
	a.retainRejected(r, m, "evidence", name, content)
}

func (a *App) retainRejected(r Run, m *Models, role, name, content string) {
	if escapedSecret(content, a.clientSecret) {
		return
	}
	for _, route := range m.Routes() {
		value, err := credential(route)
		if err != nil || escapedSecret(content, value) {
			return
		}
	}
	// Cap each rejected artifact at 64 KiB, after checking the entire content.
	if len(content) > 64<<10 {
		content = content[:64<<10]
	}
	f, err := os.OpenFile(filepath.Join(a.cfg.State, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = f.WriteString(content)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		a.event(r.ID, role+" retention", "Rejected "+role+" artifact could not be saved")
	}
}

func (a *App) evidenceWindow(r *Run, m *Models, cues []SourceCue, data *RunData, evidence *[]Evidence, start, end int, recoverInvalid bool) error {
	correction := ""
	for {
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		data.EvidenceRetryEnd = 0
		setData(r, *data)
		r.Reason = fmt.Sprintf("Reading evidence cues %d–%d", start+1, end)
		if err := a.reserveCheckpoint(r, "evidence", r.Reason); err != nil {
			if errors.Is(err, errRunStopped) {
				return err
			}
			r.Status = "interrupted"
			return errors.New("Evidence reservation could not be saved")
		}
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		v, u, err := m.extract(context.Background(), cues[start:end], correction)
		a.usage(*r, u)
		if err == nil {
			previous := r.Internal
			*evidence = append(*evidence, v)
			data.Evidence, _ = json.Marshal(*evidence)
			setData(r, *data)
			if err := a.checkpoint(r, "evidence", "Evidence window saved"); err != nil {
				r.Internal = previous
				r.Status = "interrupted"
				return errors.New("Evidence checkpoint could not be saved; reconcile before continuing")
			}
			return nil
		}
		detail := fmt.Sprintf("Evidence cues %d–%d attempt %d: %s", start+1, end, r.Version, err.Error())
		a.event(r.ID, "evidence failure", detail)
		rejected, invalid := err.(*rejectedEvidence)
		if invalid {
			a.retainEvidence(*r, m, start, end, rejected.content)
			if recoverInvalid && correction == "" {
				correction = rejected.Error()
				continue
			}
			if recoverInvalid && end-start > 1 {
				mid := start + (end-start)/2
				if err := a.evidenceWindow(r, m, cues, data, evidence, start, mid, false); err != nil {
					return err
				}
				return a.evidenceWindow(r, m, cues, data, evidence, mid, end, false)
			}
			data.EvidenceRetryEnd = end
			setData(r, *data)
		}
		r.Status = "interrupted"
		return errors.New(detail)
	}
}

func evidenceRetryCandidate(r Run) bool {
	if r.Status != "interrupted" || r.Approved || r.Attempt != 0 || len(r.Documents)+len(r.Receipts) != 0 || len(r.Mapping) == 0 || r.ModelRevision == "" {
		return false
	}
	data, err := runData(r)
	return err == nil && data.SourceHash != "" && (data.EvidenceRetryEnd > 0 && strings.HasPrefix(r.Reason, "Evidence cues ") || r.Reason == legacyEvidenceInterruption)
}

func (a *App) evidenceRetryInputs(r Run) (*Models, []SourceCue, RunData, []Evidence, int, int, error) {
	fail := errors.New("Evidence retry requires verified source, mapping, pinned models and valid unsaved evidence window")
	data, err := runData(r)
	if err != nil || data.SourceHash == "" {
		return nil, nil, data, nil, 0, 0, fail
	}
	if _, err := a.validateMapping(&r, r.Mapping); err != nil {
		return nil, nil, data, nil, 0, 0, fail
	}
	cues, err := a.cues(r)
	if err != nil {
		return nil, nil, data, nil, 0, 0, fail
	}
	evidence, start, err := evidencePrefix(data, cues)
	if err != nil || start >= len(cues) {
		return nil, nil, data, nil, 0, 0, fail
	}
	end := evidenceWindowEnd(cues, start)
	if data.EvidenceRetryEnd > 0 {
		if data.EvidenceRetryEnd > end {
			return nil, nil, data, nil, 0, 0, fail
		}
		end = data.EvidenceRetryEnd
	}
	if end <= start {
		return nil, nil, data, nil, 0, 0, fail
	}
	m, err := a.pinnedModels(r)
	if err != nil || m.Verifier != nil || data.Analysis != nil {
		return nil, nil, data, nil, 0, 0, fail
	}
	return m, cues, data, evidence, start, end, nil
}

func (a *App) retryEvidence(r *Run) error {
	if r.Status == "stopping" || r.Status == "stopped" || r.StopUncertain {
		return errors.New("Stopped or uncertain work requires reconciliation before evidence retry")
	}
	r.Status = "interrupted" // preflight or persistence failure must not unlock generation
	preflight, err := runData(*r)
	if err != nil || !a.localManagedAllowed(*r, preflight) {
		return errors.New("Local inbox campaign not allowlisted")
	}
	m, cues, data, evidence, start, end, err := a.evidenceRetryInputs(*r)
	if err != nil {
		return err
	}
	r.Status = "running"
	if err = a.evidenceWindow(r, m, cues, &data, &evidence, start, end, false); err != nil {
		return err
	}
	r.Status, r.Reason = "ready", "Evidence retry saved; explicitly generate to continue"
	return nil
}
