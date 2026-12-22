// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pelletier/go-toml/v2"
	"strings"
)

func validateModelText(b []byte, c Config) error {
	var m Models
	if e := toml.NewDecoder(strings.NewReader(string(b))).DisallowUnknownFields().Decode(&m); e != nil {
		return e
	}
	if e := m.Validate(); e != nil {
		return e
	}
	for _, u := range m.AllowedEndpoints {
		ok := false
		for _, v := range c.ModelEndpoints {
			if u == v {
				ok = true
			}
		}
		if !ok {
			return errors.New("Model endpoint is not in installation allowlist")
		}
	}
	for _, route := range m.Routes() {
		ref := route.CredentialFile
		if ref == "" {
			ref = route.CredentialEnv
		}
		if c.ModelCredentials[ref] != route.Endpoint {
			return errors.New("Credential reference not authorized for model endpoint")
		}
	}
	return nil
}
func (a *App) pinnedModels(r Run) (*Models, error) {
	var b []byte
	if e := a.db.QueryRow(`SELECT body FROM model_versions WHERE revision=?`, r.ModelRevision).Scan(&b); e != nil {
		return nil, errors.New("Pinned model revision unavailable")
	}
	if e := validateModelText(b, a.cfg); e != nil {
		return nil, errors.New("Pinned model settings invalid or endpoint not approved by installation")
	}
	var m Models
	if e := toml.Unmarshal(b, &m); e != nil {
		return nil, e
	}
	if e := m.CheckCredentials(); e != nil {
		return nil, errors.New("Model credential reference unavailable")
	}
	return &m, nil
}
func (a *App) cues(r Run) ([]SourceCue, error) {
	if e := a.verifySource(r); e != nil {
		return nil, e
	}
	s, e := LoadSource(a.archivePath(r))
	if e != nil {
		return nil, e
	}
	data, e := runData(r)
	if e != nil {
		return nil, e
	}
	if r.Standalone && len(s.Info.Tracks) == 0 {
		for _, v := range r.Source.Tracks {
			s.Info.Tracks = append(s.Info.Tracks, Identity{Name: v.Name, ID: v.ID})
		}
	}
	var resolved map[string]Identity
	if !r.Private || r.Standalone || data.LinkedCampaignID != "" || data.WorkflowSettings != nil {
		if resolved, e = validateSourceMapping(r, s, r.Mapping); e != nil {
			return nil, e
		}
	}
	out := make([]SourceCue, len(s.Cues))
	for i, c := range s.Cues {
		speaker := c.Speaker
		id := r.Mapping[speaker]
		if r.Standalone {
			speaker = resolved[speaker].Name
		}
		for _, m := range data.Cast {
			if !m.Retired && m.DiscordID == id {
				speaker = m.CharacterName
				if m.IsGM {
					speaker = "GM (" + speaker + ")"
				}
				break
			}
		}
		out[i] = SourceCue{Number: i + 1, OriginalNumber: c.Number, Start: c.Start.String(), End: c.End.String(), Speaker: speaker, Text: c.Text, Opening: c.Start.Minutes() < 15}
	}
	return out, nil
}
func (a *App) usage(r Run, u UsageReceipt) {
	b, _ := json.Marshal(u)
	a.event(r.ID, "model usage", string(b))
}
func (a *App) generate(r *Run) error {
	m, e := a.pinnedModels(*r)
	if e != nil {
		return e
	}
	cues, e := a.cues(*r)
	if e != nil {
		return e
	}
	if !r.Private && !r.Standalone && !r.OperatorAssisted {
		if e = a.claim(r); e != nil {
			return e
		}
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	var evidence []Evidence
	if len(data.Evidence) > 0 {
		if e = json.Unmarshal(data.Evidence, &evidence); e != nil {
			return errors.New("Frozen evidence invalid")
		}
	}
	covered := 0
	for _, window := range evidence {
		end := covered + len(window.Coverage)
		if end > len(cues) || end == covered || ValidateEvidence(window, cues[covered:end]) != nil {
			return errors.New("Frozen evidence does not match source cues")
		}
		covered = end
	}
	if covered < len(cues) {
		for start := covered; start < len(cues); {
			end := start
			size := 0
			for end < len(cues) && size+len(cues[end].Text) < 48000 && end-start < 120 {
				size += len(cues[end].Text)
				end++
			}
			if end == start {
				return errors.New("Individual cue exceeds model window")
			}
			if e = a.checkpoint(r, "evidence", fmt.Sprintf("Reading cues %d–%d of %d", start+1, end, len(cues))); e != nil {
				return e
			}
			v, u, e := m.Extract(context.Background(), cues[start:end])
			a.usage(*r, u)
			if e != nil {
				r.Status = "interrupted"
				return errors.New("Evidence request did not complete; reconcile before retrying")
			}
			evidence = append(evidence, v)
			data.Evidence, _ = json.Marshal(evidence)
			setData(r, data)
			if e = a.checkpoint(r, "evidence", "Evidence window saved"); e != nil {
				return e
			}
			start = end
		}
		data.Evidence, _ = json.Marshal(evidence)
		setData(r, data)
		if e = a.checkpoint(r, "evidence", "All cues covered and evidence frozen"); e != nil {
			return e
		}
	}
	kinds := []string{"full", "snarky", "limerick"}
	if data.Dramatic {
		kinds = append(kinds, "dramatic")
	}
	kinds = append(kinds, "campaign so far", "teaser")
	for _, kind := range kinds {
		d := findDoc(r, kind)
		if d != nil && accepted(*d) {
			continue
		}
		if d != nil {
			return nil
		}
		r.Documents = append(r.Documents, Document{Kind: kind, Max: m.RewriteLimit(kind), State: "drafting"})
		d = findDoc(r, kind)
		if e = a.checkpoint(r, "draft", kind+": initial writer reserved"); e != nil {
			return e
		}
		if e = a.writeAndReview(r, d, m, cues, evidence, ""); e != nil {
			return e
		}
		if !accepted(*d) {
			return nil
		}
	}
	return nil
}
func documentInput(r Run, d Document, cues []SourceCue, evidence []Evidence) DocumentInput {
	data, _ := runData(r)
	in := DocumentInput{Kind: d.Kind, Title: fmt.Sprintf("Session %d", r.Number), Evidence: evidence, SourceCues: cues, Previous: d.Text, Context: []ContextNote{{Path: "Played context and boundaries", Text: data.Context}}, Rewrite: d.Used}
	switch d.Kind {
	case "snarky", "limerick", "dramatic":
		in.Kind = "variant"
		in.Style = d.Kind
	case "campaign so far":
		in.Kind = "cumulative"
		in.Prior = data.Aggregate
	}
	if f := findDoc(&r, "full"); f != nil && d.Kind != "full" && accepted(*f) {
		in.Backbone = f.Text
	}
	if len(d.Review) > 0 {
		var v Review
		if json.Unmarshal(d.Review, &v) == nil {
			if finding := mechanicalFinding(d); finding != "" {
				v.Verdict = "major"
				v.Findings = append(v.Findings, ReviewFinding{Severity: "major", Code: "mechanical", Description: finding, Verified: true, Citations: []Citation{}})
			}
			in.Feedback = &v
		}
	}
	return in
}
func (a *App) writeAndReview(r *Run, d *Document, m *Models, cues []SourceCue, ev []Evidence, direction string) error {
	for {
		in := documentInput(*r, *d, cues, ev)
		if direction != "" {
			in.Context = append(in.Context, ContextNote{Path: "Operator correction directions", Text: direction})
		}
		txt, u, e := m.Write(context.Background(), in)
		a.usage(*r, u)
		if e != nil {
			return errors.New("Writer did not complete; request remains uncertain")
		}
		newCandidate(d, txt)
		d.State = "in review"
		if e = a.checkpoint(r, "review", d.Kind+": candidate saved, review reserved"); e != nil {
			return e
		}
		if e = a.reviewCandidate(r, d, m, cues, ev); e != nil {
			return e
		}
		if accepted(*d) || d.Used >= d.Max {
			return nil
		}
		d.Used++
		d.State = "revising"
		if e = a.checkpoint(r, "rewrite", fmt.Sprintf("%s: rewrite %d reserved", d.Kind, d.Used)); e != nil {
			return e
		}
	}
}
func (a *App) reviewCandidate(r *Run, d *Document, m *Models, cues []SourceCue, ev []Evidence) error {
	in := documentInput(*r, *d, cues, ev)
	v, u, e := m.Review(context.Background(), in, d.Text)
	a.usage(*r, u)
	if e != nil {
		return errors.New("Independent review did not complete")
	}
	d.Review, _ = json.Marshal(v)
	d.Findings = []string{}
	for _, f := range v.Findings {
		d.Findings = append(d.Findings, f.Severity+" / "+f.Code+": "+f.Description)
	}
	d.State = "held"
	if v.Verdict == "clean" && len(v.Findings) == 0 {
		d.State = "accepted"
	}
	if finding := mechanicalFinding(*d); finding != "" {
		d.State = "held"
		d.Findings = append(d.Findings, finding)
	}
	if autoAccept(*d, m.acceptancePolicy(d.Kind)) {
		d.State = "accepted with warnings"
		return a.checkpoint(r, "verdict", d.Kind+": accepted with warnings at rewrite cap ("+m.acceptancePolicy(d.Kind)+")")
	}
	return a.checkpoint(r, "verdict", d.Kind+": "+d.State)
}

func autoAccept(d Document, policy string) bool {
	if d.State != "held" || d.Used < d.Max || !eligibleException(d) {
		return false
	}
	switch policy {
	case "accept_eligible":
		return true
	case "accept_minor":
		var v Review
		if json.Unmarshal(d.Review, &v) != nil {
			return false
		}
		for _, f := range v.Findings {
			if f.Code == "style" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func mechanicalFinding(d Document) string {
	if strings.TrimSpace(d.Text) == "" {
		return "Mechanical check: empty document"
	}
	if d.Kind == "limerick" && !fiveLines(d.Text) {
		return "Mechanical check: each stanza must contain exactly five lines"
	}
	if d.Kind == "teaser" {
		title, body, ok := strings.Cut(strings.TrimSpace(d.Text), "\n\n")
		if !ok || strings.ContainsAny(title, "\r\n") || len([]rune(title)) > 150 || strings.TrimSpace(body) == "" {
			return "Mechanical check: title, blank line, teaser required"
		}
	}
	return ""
}

func fiveLines(s string) bool {
	// ponytail: line count is deterministic; independent review checks phonetic rhyme and meter.
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if strings.TrimSpace(line) == "" {
			if count != 0 && count != 5 {
				return false
			}
			count = 0
		} else {
			count++
		}
	}
	return count == 5
}
func eligibleException(d Document) bool {
	var v Review
	if mechanicalFinding(d) != "" || strictJSON(string(d.Review), &v) != nil || len(v.Findings) != len(d.Findings) {
		return false
	}
	decision, e := EvaluateReview(v)
	return e == nil && decision == ReviewAccept && v.Verdict == "minor"
}
func (a *App) documentWork(r *Run, work string, action Action) error {
	m, e := a.pinnedModels(*r)
	if e != nil {
		return e
	}
	cues, e := a.cues(*r)
	if e != nil {
		return e
	}
	if !r.Private && !r.Standalone && !r.OperatorAssisted {
		if e = a.claim(r); e != nil {
			return e
		}
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	var ev []Evidence
	if json.Unmarshal(data.Evidence, &ev) != nil || len(ev) == 0 {
		return errors.New("Frozen evidence unavailable")
	}
	d := findDoc(r, action.Kind)
	if d == nil {
		return errors.New("Document unavailable")
	}
	if work == "review" {
		return a.reviewCandidate(r, d, m, cues, ev)
	}
	return a.writeAndReview(r, d, m, cues, ev, action.Reason)
}
