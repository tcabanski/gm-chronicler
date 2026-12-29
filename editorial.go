// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func validateModelText(b []byte, c Config) error {
	_, e := decodeModelTextForConfig(b, c)
	return e
}
func (a *App) pinnedModels(r Run) (*Models, error) {
	m, err := a.pinnedModelSettings(r)
	if err != nil {
		return nil, err
	}
	if err := m.CheckCredentials(); err != nil {
		return nil, errors.New("Model credential reference unavailable")
	}
	return m, nil
}

func (a *App) pinnedModelDocument(r Run) (*modelDocument, error) {
	var b []byte
	if e := a.db.QueryRow(`SELECT body FROM model_versions WHERE revision=?`, r.ModelRevision).Scan(&b); e != nil {
		return nil, errors.New("Pinned model revision unavailable")
	}
	if hash(b) != r.ModelRevision {
		return nil, errors.New("Pinned model revision changed")
	}
	cfg := a.cfg
	var tierCfg *TierConfig
	hasTier, hasRole := false, false
	actual := map[modelBinding]bool{}
	if role, _ := hasRoleConfig(b); role {
		hasRole = true
	}
	if tier, _ := hasTierConfig(b); tier {
		hasTier = true
		tierCfg, _ = decodeTierConfig(b)
	}
	if hasTier || hasRole {
		rows, err := a.db.Query(`SELECT endpoint,ref_hash FROM model_bindings WHERE revision=?`, r.ModelRevision)
		if err != nil {
			return nil, errors.New("Pinned model revision unavailable")
		}
		defer rows.Close()
		type binding struct{ endpoint, refHash string }
		var bindings []binding
		for rows.Next() {
			var v binding
			if err = rows.Scan(&v.endpoint, &v.refHash); err != nil {
				return nil, errors.New("Pinned model revision unavailable")
			}
			bindings = append(bindings, v)
		}
		if err = rows.Err(); err != nil || len(bindings) == 0 {
			return nil, errors.New("Pinned model settings invalid or endpoint not approved by installation")
		}
		pinned := make(map[string]string)
		for _, v := range bindings {
			actual[modelBinding{endpoint: v.endpoint, refHash: v.refHash}] = true
			allowed := false
			for _, endpoint := range a.cfg.ModelEndpoints {
				if endpoint == v.endpoint {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, errors.New("Pinned model settings invalid or endpoint not approved by installation")
			}
			matched := false
			for ref, endpoint := range a.cfg.ModelCredentials {
				if endpoint == v.endpoint && hash([]byte(ref)) == v.refHash {
					pinned[ref] = endpoint
					matched = true
					break
				}
			}
			if !matched {
				return nil, errors.New("Pinned model settings invalid or endpoint not approved by installation")
			}
		}
		cfg.ModelCredentials = pinned
	}
	doc, e := decodeModelTextForConfig(b, cfg)
	if e == nil {
		if (hasTier || hasRole) && !bindingsMatch(actual, modelBindings(doc)) {
			return nil, errors.New("Pinned model settings invalid or endpoint not approved by installation")
		}
		return doc, nil
	}
	if tierCfg != nil && !tierHasExplicitConnections(tierCfg) {
		// Restricted legacy shared-format revisions stored only effective route
		// bindings; accept the fallback only when those bindings match exactly.
		fallback, fallbackErr := decodeModelTextForConfig(b, a.cfg)
		if fallbackErr == nil && bindingsMatch(actual, routeOnlyModelBindings(fallback)) {
			return fallback, nil
		}
	}
	return nil, errors.New("Pinned model settings invalid or endpoint not approved by installation")
}

func (a *App) pinnedModelSettings(r Run) (*Models, error) {
	doc, err := a.pinnedModelDocument(r)
	if err != nil {
		return nil, err
	}
	return doc.Models, nil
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
	if escapedSecret(u.Model, a.clientSecret) || escapedSecret(u.Endpoint, a.clientSecret) {
		u.Model, u.Endpoint = "", ""
	}
	if escapedSecret(u.RequestID, a.clientSecret) {
		u.RequestID = ""
	}
	if escapedSecret(u.EffectiveModel, a.clientSecret) {
		u.EffectiveModel = ""
	}
	b, _ := json.Marshal(u)
	a.event(r.ID, "model usage", string(b))
}
func (a *App) generate(r *Run) error {
	if r.Status == "stopping" || r.Status == "stopped" || r.StopUncertain || r.Status == "interrupted" || unknownDocument(*r) || unknownReceipt(*r) || hasEffects(*r) || r.Approved {
		return errors.New("Stopped, uncertain or released work requires reconciliation before generation")
	}
	m, e := a.pinnedModels(*r)
	if e != nil {
		return e
	}
	cues, e := a.cues(*r)
	if e != nil {
		return e
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	evidence, covered, e := evidencePrefix(data, cues)
	if e != nil {
		return e
	}
	if len(r.Documents) != 0 && (covered != len(cues) || m.Verifier != nil && (data.Analysis == nil || !data.Analysis.Complete)) {
		return errors.New("Frozen evidence does not cover all source cues")
	}
	if a.workRequiresClaim(*r) {
		if e = a.claim(r); e != nil {
			return e
		}
	}
	if m.Verifier != nil {
		if e = a.wholeSession(r, m, &data, cues); e != nil {
			return e
		}
		if evidence, covered, e = evidencePrefix(data, cues); e != nil || covered != len(cues) {
			return errors.New("Frozen verified evidence does not cover all source cues")
		}
		if len(r.Documents) == 0 {
			if e = a.ensureOutline(r, m, &data, cues, evidence); e != nil {
				return e
			}
			if data.Outline == nil || data.Outline.Accepted == nil {
				if data.Outline != nil && data.Outline.Status == "held" && (r.Status != "held" || r.Reason != "Outline held") {
					r.Status, r.Reason = "held", "Outline held"
					if e = a.save(r, "outline held", r.Reason); e != nil {
						return e
					}
				}
				return nil
			}
		}
	} else {
		for start := covered; start < len(cues); {
			end := evidenceWindowEnd(cues, start)
			if end == start {
				return errors.New("Individual cue exceeds model window")
			}
			if e = a.evidenceWindow(r, m, cues, &data, &evidence, start, end, true); e != nil {
				return e
			}
			start = end
		}
		if covered < len(cues) {
			if e = a.checkpoint(r, "evidence", "All cues covered and evidence frozen"); e != nil {
				r.Status = "interrupted"
				return errors.New("Frozen evidence checkpoint could not be saved")
			}
		}
	}
	kinds := []string{"full", "snarky", "limerick"}
	if data.Dramatic {
		kinds = append(kinds, "dramatic")
	}
	kinds = append(kinds, "campaign so far", "teaser")
	if data.Outline != nil && data.Outline.Accepted != nil {
		proceed, err := a.generateSerialKind(r, "full", m, cues, evidence, data)
		if err != nil {
			return err
		}
		if !proceed {
			return nil
		}
		proceed, err = a.generateVariants(r, m, cues, evidence, data)
		if err != nil {
			return err
		}
		if !proceed {
			return nil
		}
		for _, kind := range []string{"campaign so far", "teaser"} {
			proceed, err = a.generateSerialKind(r, kind, m, cues, evidence, data)
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}
		}
		return a.rememberVerified(*r, m)
	}
	for _, kind := range kinds {
		proceed, err := a.generateSerialKind(r, kind, m, cues, evidence, data)
		if err != nil {
			return err
		}
		if !proceed {
			return nil
		}
	}
	return a.rememberVerified(*r, m)
}

func (a *App) generateSerialKind(r *Run, kind string, m *Models, cues []SourceCue, evidence []Evidence, data RunData) (bool, error) {
	if e := a.stopBoundary(r); e != nil {
		return false, e
	}
	d := findDoc(r, kind)
	if d != nil {
		if kind == "teaser" && accepted(*d) {
			if finding := mechanicalFinding(*d, *r); finding != "" {
				return false, a.holdStaleTeaser(r, d, finding)
			}
		}
		if accepted(*d) || optional(kind) && d.State == "held" {
			return true, nil
		}
		return false, nil
	}
	r.Documents = append(r.Documents, Document{Kind: kind, Max: m.RewriteLimit(kind), State: "drafting"})
	d = findDoc(r, kind)
	if kind == "campaign so far" {
		if err := chronicleHistoryReady(data, m, r.Number); err != nil {
			d.State, d.Findings = "held", []string{err.Error()}
			if e := a.checkpoint(r, "draft", err.Error()); e != nil {
				return false, e
			}
			return true, nil
		}
	}
	if e := a.reserveCheckpoint(r, "draft", kind+": initial writer reserved"); e != nil {
		if errors.Is(e, errRunStopped) {
			return false, e
		}
		return false, errors.New("Writer reservation could not be saved")
	}
	var e error
	if kind == "limerick" {
		e = a.selectLimerick(r, d, m, cues, evidence)
	} else {
		e = a.writeAndReview(r, d, m, cues, evidence, "")
	}
	if e != nil {
		return false, e
	}
	if kind == "full" {
		if e = a.compressFull(r, d, m, cues, evidence); e != nil {
			return false, e
		}
	}
	if !accepted(*d) && !(optional(kind) && d.State == "held") {
		return false, nil
	}
	return true, nil
}

func (a *App) rememberVerified(r Run, m *Models) error {
	if m.Verifier != nil && allAccepted(r) {
		data, err := runData(r)
		if err != nil || data.Analysis == nil || !data.Analysis.Complete || a.rememberSession(r, data) != nil {
			return errors.New("Verified session memory could not be saved")
		}
	}
	return nil
}

func chronicleHistoryReady(data RunData, m *Models, number int) error {
	mode, err := chronicleMode(data, m)
	if err == nil && mode == "bootstrap" {
		prior, err := priorHistoryInput(data, number, true)
		if err != nil || prior == "" {
			return errHistoryHold
		}
	}
	return err
}

func documentInput(r Run, d Document, cues []SourceCue, evidence []Evidence, models ...*Models) DocumentInput {
	data, _ := runData(r)
	// vaultContext appends Session Notes.md last, with this exact delimiter.
	// Preserve legacy context if its aggregate cannot be verified. New snapshots
	// always exclude the aggregate from the general review context.
	contextText := data.Context
	if data.Chronicle != nil || data.AggregateHash == hash([]byte(data.Aggregate)) {
		contextText = strings.TrimSuffix(contextText, "\n--- Session Notes.md ---\n"+data.Aggregate)
	}
	in := DocumentInput{Kind: d.Kind, Title: fmt.Sprintf("Session %d", r.Number), Evidence: evidence, SourceCues: cues, Previous: d.Text, Context: []ContextNote{{Path: "Played context and boundaries", Text: contextText}}, Rewrite: d.Used}
	if data.Analysis != nil && data.Analysis.Complete {
		in.whole = true
		// Use only controlling notes and bounded played history, never the private research audit.
		m := &Models{}
		if len(models) != 0 {
			m = models[0]
		}
		base, err := analysisContext(data, m, r.Number)
		in.Context, in.Prior, in.historyErr = base.Context, base.Prior, err
	}
	switch d.Kind {
	case "teaser":
		in.Title = "Next session (number unavailable); write an evocative subtitle only, with no session number. Delivery formats the number."
		if number, ok := teaserTarget(r); ok {
			in.Title = fmt.Sprintf("Next session: Session %d; write an evocative subtitle only, with no session number. Delivery formats the number.", number)
		}
	case "snarky", "limerick", "dramatic":
		in.Kind = "variant"
		in.Style = d.Kind
	case "campaign so far":
		in.Kind = "cumulative"
		if !in.whole {
			in.Prior = data.Aggregate
		}
	}
	if data.Outline != nil && data.Outline.Accepted != nil {
		in.outlined = true
		in.Outline = writerOutline(data.Outline.Accepted, d.Kind == "full")
	}
	if f := findDoc(&r, "full"); f != nil && d.Kind != "full" && accepted(*f) {
		in.Backbone = f.Text
	}
	if in.Kind == "cumulative" && data.Chronicle != nil {
		m := &Models{}
		if len(models) > 0 {
			m = models[0]
		}
		in.ChronicleMode, _ = chronicleMode(data, m)
		in.Prior = ""
		switch in.ChronicleMode {
		case "bootstrap":
			in.Title = "Campaign Summary So Far"
			in.Prior, in.historyErr = priorHistoryInput(data, r.Number, true)
			if !in.whole {
				// Keep cast and explicit control notes, not the legacy combined context.
				in.Context = slices.Clone(data.CastContext)
			}
		case "continuation":
			if chronicleBeforeSession(data, r.Number) {
				var concepts []string
				if in.whole && in.Backbone != "" {
					concepts = analysisResearchTopics(data.Analysis)
				}
				in.Prior, in.PriorRelevant = chronicleWindow(data.Chronicle.Text, "", m.chronicleContextWords(), concepts...)
			}
		}
		if !in.whole && len(data.Cast) > 0 {
			var cast strings.Builder
			for _, member := range data.Cast {
				if !member.Retired {
					fmt.Fprintf(&cast, "%s: %s (GM: %t)\n", member.DiscordName, member.CharacterName, member.IsGM)
				}
			}
			in.Context = append(in.Context, ContextNote{Path: "Frozen cast", Text: cast.String()})
		}
	}
	if len(d.Review) > 0 {
		var v Review
		if strictJSON(string(d.Review), &v) == nil {
			if _, err := EvaluateReview(v); err == nil {
				sanitizeReview(&v)
				if finding := mechanicalFinding(d, r); finding != "" {
					v.Verdict = "major"
					v.Findings = append(v.Findings, ReviewFinding{Severity: "major", Code: findingMechanical, Description: finding, Verified: true, Citations: []Citation{}})
				}
				in.Feedback = &v
			}
		}
	}
	return in
}
func (a *App) writeAndReview(r *Run, d *Document, m *Models, cues []SourceCue, ev []Evidence, direction string) error {
	var diagnostic rejectedEdit
	for {
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		in := documentInput(*r, *d, cues, ev, m)
		in.editReason, diagnostic = diagnostic, ""
		if direction != "" {
			in.Context = append(in.Context, ContextNote{Path: "Operator correction directions", Text: direction})
		}
		if in.whole && d.Kind == "full" {
			// ponytail: full prose and independent review require all dialogue;
			// use larger context routes rather than silently segmenting either.
			// complete checks the exact final payload.
			probe := in
			probe.Dialogue, probe.SourceCues = documentDialogue(in), nil
			probe.Evidence, probe.Feedback = compactEvidence(in.Evidence), nil
			writerBytes, _ := json.Marshal(probe)
			probe.Previous = ""
			reviewBytes, _ := json.Marshal(probe)
			_, reviewer := m.documentRoutes("full")
			writer, _ := m.assignedWriter(in)
			if !m.fits(writer, WriterPromptVersion, writerPrompt, len(writerBytes)) || !m.fits(reviewer, ReviewPromptVersion, reviewPrompt, len(reviewBytes)) {
				return errors.New("Full dialogue exceeds writer or reviewer input budget; use larger pinned model routes for a new run")
			}
		}
		txt, u, e := m.Write(context.Background(), in, a.clientSecret)
		u.DocumentKind = d.Kind
		u.DocumentRevision = intPointer(d.Revision)
		u.RewriteAttempt = intPointer(d.Used)
		a.usage(*r, u)
		rejected, localRejection := e.(rejectedEdit)
		if localRejection && u.rejected != nil {
			detail := rejected.Error()
			normalized, explicit := editDiagnosticInput(u.rejected.text, detail)
			name := fmt.Sprintf("writer-rejected-%s-%d-%s.txt", hash([]byte(r.ID)), r.Version, randomID())
			a.retainRejection(*r, m, "writer", "writer", name, u.rejected.text, u, detail, normalized, explicit)
		}
		if e != nil && !localRejection {
			return editorialFailure("Writer", u, e)
		}
		// Teasers regenerate from the backbone; keep the existing review path for malformed hooks.
		unchanged := e == nil && d.Text != "" && txt == d.Text && len(d.Review) != 0 &&
			(d.Kind != "teaser" || in.whole || mechanicalFinding(*d, *r) == "")
		if (localRejection || unchanged) && (direction == "" || in.whole) {
			reason := "unchanged candidate"
			if localRejection {
				reason = rejected.Error()
				if direction == "" {
					detail := fmt.Sprintf("%s revision %d attempt %d: %s; prior candidate retained", d.Kind, d.Revision, d.Used, reason)
					if err := a.checkpoint(r, "edit rejected", detail); err != nil {
						return errors.New("Edit rejection could not be saved; reconcile before continuing")
					}
				}
			}
			prior := savedReview(*d)
			automaticEdit := prior != nil && d.Used > 0 && direction == ""
			if automaticEdit && d.Used < d.Max {
				diagnostic = rejectedEdit(reason)
				if err := a.reserveRewrite(r, d, "; prior candidate retained: "+reason); err != nil {
					return err
				}
				continue
			}
			return a.finishRetainedReview(r, d, m, prior, automaticEdit, reason)
		}
		if localRejection {
			d.State = "held"
			return fmt.Errorf("Writer edit rejected: %s; prior text unchanged; revise correction or edit manually", rejected)
		}
		newCandidate(d, txt)
		d.State = "in review"
		if e = a.reserveCheckpoint(r, "review", d.Kind+": candidate saved, review reserved"); e != nil {
			if errors.Is(e, errRunStopped) {
				return e
			}
			return errors.New("Review reservation could not be saved")
		}
		if d.Kind == "limerick" {
			return a.reviewCandidate(r, d, m, cues, ev, direction)
		}
		if reserved, err := a.reviewAndReserveRewrite(r, d, m, cues, ev, direction); err != nil || !reserved {
			return err
		}
	}
}

func (a *App) reviewAndReserveRewrite(r *Run, d *Document, m *Models, cues []SourceCue, ev []Evidence, direction string) (bool, error) {
	if err := a.reviewCandidate(r, d, m, cues, ev, direction); err != nil {
		return false, err
	}
	// A locally rejected review is not feedback authorizing a rewrite.
	if accepted(*d) || len(d.Review) == 0 || d.Used >= d.Max {
		return false, nil
	}
	return true, a.reserveRewrite(r, d, "")
}

func (a *App) reserveRewrite(r *Run, d *Document, detail string) error {
	d.Used++
	d.State = "revising"
	if err := a.reserveCheckpoint(r, "rewrite", fmt.Sprintf("%s: rewrite %d reserved%s", d.Kind, d.Used, detail)); err != nil {
		if errors.Is(err, errRunStopped) {
			return err
		}
		return errors.New("Rewrite reservation could not be saved")
	}
	return nil
}

const compressorVersion = "compressor-v2"
const comparisonVersion = "compression-comparison-v1"

type compressionComparison struct {
	Input      DocumentInput `json:"input"`
	Original   string        `json:"original_reviewed"`
	Compressed string        `json:"proposed_compressed"`
}

// Only a validated clean/suggestion comparison can authorize adoption.
// Persist no free-form comparison text, including optional style comments.
func compressionVerdict(text string) (Review, string) {
	const invalid = "invalid comparison"
	var v Review
	if strictJSON(text, &v) != nil {
		return Review{}, invalid
	}
	if _, err := evaluateReview(v, true); err != nil {
		return Review{}, invalid
	}
	var reason string
	for i := range v.Findings {
		f := &v.Findings[i]
		if !f.Verified || len(f.Citations) != 0 {
			return Review{}, invalid
		}
		switch f.Severity {
		case "suggestion":
			f.Description = "Optional wording preference; no material regression."
		case "major":
			if f.Code == findingStyle {
				return Review{}, invalid
			}
			if reason == "" {
				reason = string(f.Code)
			}
		default:
			return Review{}, invalid
		}
	}
	return v, reason
}

func fullBodyWords(text string) int {
	var body strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		if !sceneHeading.MatchString(line) {
			body.WriteString(line)
			body.WriteByte('\n')
		}
	}
	words, _ := bodyMeasures(body.String(), "full")
	return words
}

func (a *App) fullDraftMetrics(r Run, d Document) {
	sections, editable := recapSections(d.Text)
	counts := make([]int, 0, len(sections))
	for _, s := range sections {
		counts = append(counts, len(bodyWord.FindAllStringIndex(d.Text[s.start:s.end], -1)))
	}
	b, _ := json.Marshal(struct {
		Revision int   `json:"revision"`
		Words    int   `json:"body_words"`
		Editable bool  `json:"scene_layout_editable"`
		Sections []int `json:"section_words"`
	}{d.Revision, fullBodyWords(d.Text), editable, counts})
	a.event(r.ID, "full draft metrics", string(b))
}

func (a *App) compressFull(r *Run, d *Document, m *Models, cues []SourceCue, ev []Evidence) error {
	if err := a.stopBoundary(r); err != nil {
		return err
	}
	var prior Review
	if len(d.Review) == 0 || strictJSON(string(d.Review), &prior) != nil {
		return nil // There is no independently reviewed copy to compress.
	}
	if _, err := EvaluateReview(prior); err != nil {
		return nil
	}
	in := documentInput(*r, *d, cues, ev, m)
	if (in.whole || m.Verifier != nil) && !accepted(*d) {
		return nil
	}
	if in.historyErr != nil {
		return in.historyErr
	}
	in.Feedback = nil
	if in.whole || m.Verifier != nil {
		in.Dialogue = documentDialogue(in)
		in.Evidence = compactEvidence(in.Evidence)
	}
	in.SourceCues = nil
	sections, layout := recapSections(d.Text)
	sceneEdits := layout && len(sections) > 1
	mode, patchPrompt := "passages", passageCompressionPrompt
	if sceneEdits {
		mode, patchPrompt = "scenes", sceneCompressionPrompt
	}
	prompt := writerPrompt + "\n" + fullCompressionPrompt + "\n" + patchPrompt
	if custom := m.documentPrompt("full"); custom != "" {
		prompt += "\nOperator format preferences (only consistent with mandatory rules):\n" + custom
	}
	original := *d
	before := fullBodyWords(d.Text)
	after := before
	var ids []int
	detail := func(outcome string) string {
		return fmt.Sprintf("Full revision %d, %s: %s; words before=%d after=%d; sections %v", original.Revision, mode, outcome, before, after, ids)
	}
	finish := func(chosen Document, outcome string) error {
		*d = chosen
		if err := a.checkpoint(r, "scene compression", detail(outcome)); err != nil {
			*d = original
			d.State = "revising"
			return errors.New("Compression outcome could not be saved; reconcile before continuing")
		}
		return nil
	}
	if err := a.stopBoundary(r); err != nil {
		return err
	}
	// Keep the reviewed text but reserve the operation in a locked writer state.
	// The tentative result is not saved as a reviewable or releasable candidate.
	d.State = "revising"
	if err := a.reserveCheckpoint(r, "scene compression", detail("writer reserved")); err != nil {
		if errors.Is(err, errRunStopped) {
			if err := finish(original, "original retained: stopped"); err != nil {
				return err
			}
			return errRunStopped
		}
		return errors.New("Compression reservation could not be saved")
	}
	if err := a.stopBoundary(r); err != nil {
		if errors.Is(err, errRunStopped) {
			if err := finish(original, "original retained: stopped"); err != nil {
				return err
			}
		}
		return err
	}
	route := m.writerRoute("full", 0)
	encoded, err := json.Marshal(in)
	if err != nil || !a.analysisSafe(m, string(encoded)) || escapedSecret(prompt, a.clientSecret) || escapedSecret(route.Prompt, a.clientSecret) {
		a.event(r.ID, "scene compression", detail("unsafe input; prior copy locked"))
		return errors.New("Unsafe compression input")
	}
	response, u, err := m.complete(context.Background(), "compressor", compressorVersion, route, prompt, in, true)
	u.Operation = "compression"
	u.DocumentKind = "full"
	u.DocumentRevision = intPointer(original.Revision)
	u.RewriteAttempt = intPointer(original.Used)
	a.usage(*r, u)
	if err == nil && !a.analysisSafe(m, response) {
		err = errors.New("unsafe model output")
	}
	if err != nil {
		a.event(r.ID, "scene compression", detail("writer interrupted; prior copy locked"))
		return editorialFailure("Compressor", u, err)
	}
	var text string
	if sceneEdits {
		text, ids, err = applySectionEdits(original.Text, response, m.MaxResponseBytes)
	} else {
		text, err = applyEdits(original.Text, response, m.MaxResponseBytes, true)
		if layout && err == nil && text != original.Text {
			ids = []int{1}
		}
	}
	if err != nil {
		detail := err.Error()
		normalized, explicit := editDiagnosticInput(response, detail)
		name := fmt.Sprintf("compression-rejected-%s-%d-%s.txt", hash([]byte(r.ID)), r.Version, randomID())
		a.retainRejection(*r, m, "compressor", u.Operation, name, response, u, detail, normalized, explicit)
		return finish(original, "edits rejected; prior verdict retained")
	}
	if !a.analysisSafe(m, text) {
		a.event(r.ID, "scene compression", detail("unsafe result; prior copy locked"))
		return editorialFailure("Compressor", u, errors.New("unsafe model output"))
	}
	if text == original.Text {
		return finish(original, "no-op; prior verdict retained")
	}
	if a.stopRequested(r.ID) {
		if err := finish(original, "stopped before independent comparison; prior verdict retained"); err != nil {
			return err
		}
		return a.stopBoundary(r)
	}
	after = fullBodyWords(text)
	if err := a.reserveCheckpoint(r, "scene compression", detail("independent comparison reserved")); err != nil {
		if errors.Is(err, errRunStopped) {
			if err := finish(original, "stopped before independent comparison; prior verdict retained"); err != nil {
				return err
			}
			return errRunStopped
		}
		return errors.New("Compression comparison reservation could not be saved")
	}
	if err := a.stopBoundary(r); err != nil {
		if errors.Is(err, errRunStopped) {
			if err := finish(original, "stopped before independent comparison; prior verdict retained"); err != nil {
				return err
			}
		}
		return err
	}
	in = documentInput(*r, original, cues, ev, m)
	in.Previous, in.Feedback = "", nil
	if in.whole {
		in.Dialogue, in.SourceCues = documentDialogue(in), nil
		in.Evidence = compactEvidence(in.Evidence)
	}
	comparison := compressionComparison{in, original.Text, text}
	_, reviewer := m.documentRoutes("full")
	encoded, err = json.Marshal(comparison)
	if err != nil || !a.analysisSafe(m, string(encoded)) || !a.analysisSafe(m, fullComparisonPrompt+reviewer.Prompt) {
		a.event(r.ID, "scene compression", detail("unsafe comparison input; prior copy locked"))
		return errors.New("Unsafe compression comparison input")
	}
	response, u, err = m.complete(context.Background(), "reviewer", comparisonVersion, reviewer, fullComparisonPrompt, comparison, true)
	u.Operation = "compression comparison"
	u.DocumentKind = "full"
	u.DocumentRevision = intPointer(original.Revision)
	u.RewriteAttempt = intPointer(original.Used)
	a.usage(*r, u)
	if err == nil && !a.analysisSafe(m, response) {
		err = errors.New("unsafe model output")
	}
	if err != nil {
		a.event(r.ID, "scene compression", detail("comparison interrupted; prior copy locked"))
		return editorialFailure("Compression comparison", u, err)
	}
	v, reason := compressionVerdict(response)
	if reason != "" {
		name := fmt.Sprintf("comparison-rejected-%s-%d-%s.txt", hash([]byte(r.ID)), r.Version, randomID())
		a.retainRejection(*r, m, "compression comparison", u.Operation, name, response, u, reason, "", "")
		return finish(original, "original retained: "+reason)
	}
	warnings := original.State == "accepted with warnings" && (prior.Verdict == "minor" || prior.Verdict == "major")
	clean := original.State == "accepted" && (prior.Verdict == "clean" || prior.Verdict == "suggestion")
	if (!clean && !warnings) || mechanicalFinding(original, *r) != "" {
		return finish(original, "original retained: prior hold or invalid acceptance")
	}
	for _, f := range prior.Findings {
		if protectedFinding(f.Code) || f.Code == "format" || f.Code == "formatting" {
			return finish(original, "original retained: protected or format finding")
		}
	}
	candidate := original
	newCandidate(&candidate, text)
	if mechanicalFinding(candidate, *r) != "" {
		return finish(original, "original retained: mechanical check")
	}
	verdict := v
	if warnings {
		// A comparison checks for regressions, not whether original warnings were resolved.
		verdict = prior
		candidate.Review, candidate.Findings = original.Review, original.Findings
	} else {
		candidate.Review, _ = json.Marshal(v)
		for _, f := range v.Findings {
			candidate.Findings = append(candidate.Findings, f.Severity+" / "+string(f.Code)+": "+f.Description)
		}
	}
	// Commit the winner and its matching verdict together before reporting adoption.
	*d = candidate
	if err := a.reviewVerdict(r, d, d.Kind+": "+d.State+" after compression comparison", &verdict); err != nil {
		*d = original
		d.State = "revising"
		a.event(r.ID, "scene compression", detail("verdict save failed; prior copy locked"))
		return err
	}
	a.event(r.ID, "scene compression", detail("compressed adopted: "+v.Verdict))
	a.fullDraftMetrics(*r, *d)
	return nil
}

func (a *App) reviewCandidate(r *Run, d *Document, m *Models, cues []SourceCue, ev []Evidence, directions ...string) error {
	if err := a.stopBoundary(r); err != nil {
		return err
	}
	if d.Kind == "full" {
		a.fullDraftMetrics(*r, *d)
	}
	d.Review, d.Findings = nil, nil
	in := documentInput(*r, *d, cues, ev, m)
	for _, direction := range directions {
		if in.whole && direction != "" {
			in.Context = append(in.Context, ContextNote{Path: "Operator correction directions", Text: direction})
		}
	}
	if in.whole || d.Kind == "limerick" {
		encoded, _ := json.Marshal([]any{in, d.Text})
		if !a.analysisSafe(m, string(encoded)) {
			return errors.New("unsafe review input")
		}
	}
	v, u, e := m.Review(context.Background(), in, d.Text)
	u.Operation = "review"
	u.DocumentKind = d.Kind
	u.DocumentRevision = intPointer(d.Revision)
	u.RewriteAttempt = intPointer(d.Used)
	a.usage(*r, u)
	// Initial attempt plus at most two corrective calls; only completed local
	// validation rejections retry, never transport, HTTP, timeout or unsafe work.
	for attempt := 1; e != nil; attempt++ {
		rejected, ok := e.(*rejectedReview)
		if !ok {
			return editorialFailure("Independent review", u, e)
		}
		if !a.analysisSafe(m, rejected.content) {
			return editorialFailure("Independent review", u, errors.New("unsafe model output"))
		}
		if !rejected.discard {
			name := fmt.Sprintf("review-rejected-%s-%s-%d-%d-%s.txt", hash([]byte(r.ID)), hash([]byte(d.Kind)), d.Revision, r.Version, randomID())
			a.retainRejection(*r, m, "review", "review", name, rejected.content, u, reviewCorrection(rejected.detail), "", "")
		}
		a.event(r.ID, "review failure", fmt.Sprintf("%s revision %d attempt %d: %s", d.Kind, d.Revision, attempt, reviewCorrection(rejected.detail)))
		if attempt == 3 {
			d.State = "held"
			d.Findings = []string{"Independent review rejected three times by local validation; explicitly review this saved candidate again. Last diagnostic: " + reviewCorrection(rejected.detail)}
			return a.reviewVerdict(r, d, d.Kind+": held (review validation failed three times)", nil)
		}
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		if e = a.reserveCheckpoint(r, "review", d.Kind+": corrective review reserved"); e != nil {
			if errors.Is(e, errRunStopped) {
				return e
			}
			return errors.New("Corrective review reservation could not be saved")
		}
		if e = a.stopBoundary(r); e != nil {
			return e
		}
		v, u, e = m.review(context.Background(), in, d.Text, rejected.detail)
		u.Operation = "review correction"
		u.DocumentKind = d.Kind
		u.DocumentRevision = intPointer(d.Revision)
		u.RewriteAttempt = intPointer(d.Used)
		a.usage(*r, u)
	}
	encoded, _ := json.Marshal(v)
	if escapedSecret(string(encoded), a.clientSecret) {
		return editorialFailure("Independent review", u, errors.New("unsafe model output"))
	}
	for _, route := range m.Routes() {
		secret, err := credential(route)
		if err != nil || escapedSecret(string(encoded), secret) {
			return editorialFailure("Independent review", u, errors.New("unsafe model output"))
		}
	}
	return a.saveCandidateReview(r, d, m, v)
}

func sanitizeReview(v *Review) {
	for i := range v.Findings {
		f := &v.Findings[i]
		if protectedFinding(f.Code) {
			f.Description = "Remove private or unsafe material; retain only player-visible facts."
			if f.Code == findingMechanical {
				f.Description = "Correct the required format or mechanical failure."
			}
			f.Citations = []Citation{}
		}
	}
}

func (a *App) saveCandidateReview(r *Run, d *Document, m *Models, v Review) error {
	sanitizeReview(&v)
	d.Review, _ = json.Marshal(v)
	d.Findings = []string{}
	for _, f := range v.Findings {
		d.Findings = append(d.Findings, f.Severity+" / "+string(f.Code)+": "+f.Description)
	}
	d.State = "held"
	if v.Verdict == "clean" || v.Verdict == "suggestion" {
		d.State = "accepted"
	}
	if finding := mechanicalFinding(*d, *r); finding != "" {
		d.State = "held"
		d.Findings = append(d.Findings, finding)
	}
	return a.finishReview(r, d, m, &v, true, "")
}

func savedReview(d Document) *Review {
	var v Review
	if d.Text != "" && strictJSON(string(d.Review), &v) == nil {
		if _, err := EvaluateReview(v); err == nil {
			return &v
		}
	}
	return nil
}

func (a *App) finishRetainedReview(r *Run, d *Document, m *Models, prior *Review, automatic bool, reason string) error {
	reserved := *d
	d.State = "held"
	status := "no valid prior verdict"
	if prior != nil {
		status = "prior verdict retained"
	}
	if err := a.finishReview(r, d, m, prior, automatic, "; "+status+": "+reason); err != nil {
		*d = reserved // Keep the prior review and leave the failed transition locked.
		return err
	}
	return nil
}

func (a *App) finishReview(r *Run, d *Document, m *Models, v *Review, allowWarnings bool, detailSuffix string) error {
	policy := m.acceptancePolicy(d.Kind)
	advisory := d.Kind == "limerick" && v != nil && v.Verdict == "minor" && len(limerickRepairs(*v).Findings) == 0
	decision := *d
	if advisory {
		// No repair is warranted; apply the existing end-of-budget policy without spending it.
		decision.Max = decision.Used
	}
	if allowWarnings && v != nil && autoAccept(decision, policy, *r) {
		d.State = "accepted with warnings"
	}
	detail := d.Kind + ": " + d.State
	if d.State == "accepted with warnings" {
		if advisory {
			detail += " without stylistic rewrite (" + policy + ")"
		} else {
			detail += " at rewrite cap (" + policy + ")"
		}
	}
	return a.reviewVerdict(r, d, detail+detailSuffix, v)
}

func (a *App) reviewVerdict(r *Run, d *Document, detail string, v *Review) error {
	if v != nil {
		review := EventReview{Kind: d.Kind, Revision: d.Revision, State: d.State, Highest: v.Verdict, Findings: []EventFinding{}}
		data, _ := runData(*r)
		for _, f := range v.Findings {
			if data.Analysis != nil {
				// External progress/event feeds must not copy reviewer prose that
				// may accidentally mention private research or dialogue.
				review.Findings = append(review.Findings, EventFinding{Severity: f.Severity, Code: "editorial", Description: "See saved candidate review"})
			} else {
				review.Findings = append(review.Findings, EventFinding{Severity: f.Severity, Code: string(f.Code), Description: f.Description})
			}
		}
		if finding := mechanicalFinding(*d, *r); finding != "" {
			review.Highest = "major"
			review.Findings = append(review.Findings, EventFinding{Severity: "major", Code: "mechanical", Description: finding})
		}
		b, _ := json.Marshal(verdictDetail{Detail: detail, Review: &review})
		detail = string(b)
	}
	if err := a.checkpoint(r, "verdict", detail); err != nil {
		// runWork may save an attention checkpoint; never save an uncommitted verdict there.
		d.State, d.Review, d.Findings = "in review", nil, nil
		return errors.New("Review verdict could not be saved; reconcile before continuing")
	}
	return nil
}

// Only report fixed categories, never model/provider error text.
func editorialFailure(role string, u UsageReceipt, err error) error {
	category := "unclassified model failure"
	s := err.Error()
	switch {
	case u.HTTPStatus == 401 || u.HTTPStatus == 403:
		category = "authentication or credential failure"
	case u.HTTPStatus == 429:
		category = "HTTP rate limit"
	case u.HTTPStatus >= 300, strings.HasPrefix(s, "model returned HTTP "):
		category = "HTTP failure"
	case strings.Contains(s, "credential"):
		category = "authentication or credential failure"
	case strings.HasPrefix(s, "timeout:"), errors.Is(err, context.DeadlineExceeded):
		category = "timeout"
	case strings.HasPrefix(s, "transport:"):
		category = "transport failure"
	case s == "model refusal", s == "missing content", s == "model response contains error", s == "duplicate review source cue",
		s == "incomplete finish reason: length", s == "incomplete finish reason: content_filter", s == "incomplete finish reason: tool_calls",
		s == "incomplete finish reason: function_call", s == "incomplete finish reason: missing", s == "incomplete finish reason: unknown":
		category = s
	case s == "incomplete response: size limit exceeded":
		category = "incomplete response (size limit exceeded)"
	case s == "incomplete choice: tool/function call":
		category = "incomplete response (tool/function call)"
	case strings.HasPrefix(s, "incomplete finish"):
		category = "incomplete finish"
	case strings.HasPrefix(s, "incomplete"):
		category = "incomplete response"
	case strings.HasPrefix(s, "malformed/schema:"), s == "invalid structured model output":
		category = "malformed response"
	case s == "unsafe model output":
		category = "unsafe output"
	case s == "model request exceeds input size limit":
		category = "input size limit"
	case errors.Is(err, errContextTokens):
		category = "route context token capacity exceeded"
	case errors.Is(err, errModelTokenizer):
		category = "model tokenizer unavailable or invalid; check [model_tokenizers] configuration"
	case s == "missing document title", s == "missing document evidence", s == "document requires an accepted full backbone", s == "unknown document kind", s == "empty document", s == "invalid writer rewrite number":
		category = "invalid document input"
	}
	if u.HTTPStatus >= 100 && u.HTTPStatus <= 599 {
		category += fmt.Sprintf(" (HTTP %d)", u.HTTPStatus)
	}
	return fmt.Errorf("%s did not complete: %s; reconcile before retrying", role, category)
}

func autoAccept(d Document, policy string, runs ...Run) bool {
	if d.State != "held" || d.Used < d.Max {
		return false
	}
	if policy == "accept_with_warnings" {
		var v Review
		if mechanicalFinding(d, runs...) != "" || strictJSON(string(d.Review), &v) != nil || (v.Verdict != "minor" && v.Verdict != "major") || len(v.Findings) == 0 || len(v.Findings) != len(d.Findings) {
			return false
		}
		if _, err := EvaluateReview(v); err != nil {
			return false
		}
		for _, f := range v.Findings {
			if protectedFinding(f.Code) {
				return false
			}
		}
		return true
	}
	if !eligibleException(d, runs...) {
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
			if f.Severity != "suggestion" && f.Code == "style" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func protectedFinding(code FindingCode) bool {
	class, allowed := code.classification(false)
	return allowed && class == protectedReviewFinding
}
func mechanicalFinding(d Document, runs ...Run) string {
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
		if len(runs) != 0 {
			return teaserNumberFinding(runs[0], d)
		}
		if teaserNumber.MatchString(title) || teaserPlaceholder.MatchString(title) {
			return "Mechanical check: next session number unavailable"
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
func eligibleException(d Document, runs ...Run) bool {
	var v Review
	if mechanicalFinding(d, runs...) != "" || strictJSON(string(d.Review), &v) != nil || len(v.Findings) != len(d.Findings) {
		return false
	}
	decision, e := EvaluateReview(v)
	return e == nil && decision == ReviewAccept && v.Verdict == "minor"
}
func (a *App) documentWork(r *Run, work string, action Action) error {
	if r.Status == "stopping" || r.Status == "stopped" || r.StopUncertain || hasEffects(*r) || unknownReceipt(*r) || r.Approved {
		return errors.New("Stopped, uncertain or released work requires reconciliation before editorial work")
	}
	m, e := a.pinnedModels(*r)
	if e != nil {
		return e
	}
	cues, e := a.cues(*r)
	if e != nil {
		return e
	}
	data, e := runData(*r)
	if e != nil {
		return e
	}
	ev, covered, e := evidencePrefix(data, cues)
	if e != nil {
		return e
	}
	if len(ev) == 0 || covered != len(cues) {
		return errors.New("Frozen evidence does not cover all source cues")
	}
	d := findDoc(r, action.Kind)
	if d == nil || !(work == "review" && d.State == "in review" || work == "rewrite" && d.State == "revising") {
		return errors.New("No reserved editorial work for this document")
	}
	if d.Kind == "campaign so far" {
		if err := chronicleHistoryReady(data, m, r.Number); err != nil {
			d.State, d.Findings = "held", []string{err.Error()}
			return err
		}
	}
	if d.Kind != "full" {
		if full := findDoc(r, "full"); full == nil || !accepted(*full) {
			return errors.New("Document requires an accepted full backbone")
		}
	}
	if a.workRequiresClaim(*r) {
		if e = a.claim(r); e != nil {
			return e
		}
	}
	if m.Verifier != nil && (data.Analysis == nil || !data.Analysis.Complete) {
		return errors.New("Frozen verified evidence is required")
	}
	if work == "review" {
		e = a.reviewCandidate(r, d, m, cues, ev, action.Reason)
	} else {
		e = a.writeAndReview(r, d, m, cues, ev, action.Reason)
	}
	if e != nil {
		return e
	}
	return a.rememberVerified(*r, m)
}
