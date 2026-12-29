// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const variantLimerick = "Line one\nLine two\nLine three\nLine four\nLine five"

func variantTestRun(t *testing.T, handler http.HandlerFunc, withFull, dramatic bool) (*App, Run) {
	t.Helper()
	a, r, m, _, _ := outlineTestRun(t, handler)
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	data.Dramatic = dramatic
	data.Outline = &outlineState{
		Status: "accepted",
		Accepted: &storyOutline{
			Version:       outlineCanonicalVersion,
			Beats:         []outlineBeat{{Beat: "The party left.", Citations: []Citation{{Cue: 1, Quote: "We leave."}}}},
			Uncertainty:   []string{},
			StoppingPoint: "After leaving.",
		},
	}
	setData(&r, data)
	if withFull {
		r.Documents = []Document{{
			Kind: "full", Text: "FROZEN_FULL_BACKBONE", Revision: 1, State: "accepted",
			Max: m.RewriteLimit("full"), Review: json.RawMessage(`{"verdict":"clean","findings":[]}`),
		}}
	}
	r.Status = "ready"
	if err := a.save(&r, "test", "variant fixture ready"); err != nil {
		t.Fatal(err)
	}
	return a, r
}

func variantRequest(t *testing.T, req *http.Request) (model, prompt, body string) {
	t.Helper()
	var in struct {
		Model    string
		Messages []struct{ Content string }
	}
	if json.NewDecoder(req.Body).Decode(&in) != nil || len(in.Messages) != 2 {
		t.Error("invalid model request")
		return "", "", ""
	}
	return in.Model, in.Messages[0].Content, in.Messages[1].Content
}

func waitVariantSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

func waitVariantSignalWhileWorking(t *testing.T, a *App, id string, ch <-chan struct{}, what string) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ch:
			return
		case <-deadline.C:
			select {
			case <-ch:
				return
			default:
				t.Fatal(what)
			}
		case <-ticker.C:
			a.mu.Lock()
			active := a.active[id]
			a.mu.Unlock()
			if active {
				continue
			}
			select {
			case <-ch:
				return
			default:
			}
			r, err := a.load(id)
			if err != nil {
				t.Fatal(err)
			}
			t.Fatalf("%s: worker ended before signal (status=%s reason=%q)", what, r.Status, r.Reason)
		}
	}
}

func waitVariantDoc(t *testing.T, a *App, id, kind, state string) Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, err := a.load(id)
		if err != nil {
			t.Fatal(err)
		}
		if d := findDoc(&r, kind); d != nil && d.State == state {
			return r
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s document did not reach %s", kind, state)
	return Run{}
}

func variantAction(t *testing.T, a *App, id, action string, version int) *Run {
	t.Helper()
	w := localJSON(a, "/api/runs/"+id+"/action", Action{Action: action, ActionID: randomID(), Version: version})
	if w.Code != 200 {
		t.Fatalf("%s action failed: %d %s", action, w.Code, w.Body.String())
	}
	r := localResult[Run](t, w)
	return &r
}

func variantProgressState(r Run, kind string) VariantProgress {
	for _, p := range r.VariantProgress {
		if p.Kind == kind {
			return p
		}
	}
	return VariantProgress{}
}

type variantCounts struct {
	mu                 sync.Mutex
	active, maxActive  int
	variantActive      map[string]int
	variantMax         map[string]int
	fullCompareDone    bool
	limerickCandidates int
	limerickSelection  int
	limerickReview     int
	snarkyReview       int
	campaign, teaser   int
	snarkyWriter       int
	limerickCorrection int
	violations         []string
}

func (c *variantCounts) note(format string) {
	c.mu.Lock()
	c.violations = append(c.violations, format)
	c.mu.Unlock()
}

func (c *variantCounts) checkViolations(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.violations {
		t.Error(v)
	}
}

func TestVariantParallelOrderOverlapAndOutOfOrderCommit(t *testing.T) {
	const fullText = "The party left."
	var a *App
	counts := &variantCounts{variantActive: map[string]int{}, variantMax: map[string]int{}}
	writersReady := make(chan struct{})
	var writersOnce sync.Once
	releaseWriters := make(chan struct{})
	var releaseWritersOnce sync.Once
	closeWriters := func() { releaseWritersOnce.Do(func() { close(releaseWriters) }) }
	reviewStarted := map[string]chan struct{}{
		"snarky": make(chan struct{}, 1), "limerick": make(chan struct{}, 1), "dramatic": make(chan struct{}, 1),
	}
	reviewRelease := map[string]chan struct{}{
		"snarky": make(chan struct{}), "limerick": make(chan struct{}), "dramatic": make(chan struct{}),
	}
	reviewReleaseOnce := map[string]*sync.Once{
		"snarky": {}, "limerick": {}, "dramatic": {},
	}
	releaseReview := func(style string) {
		reviewReleaseOnce[style].Do(func() { close(reviewRelease[style]) })
	}
	defer func() {
		closeWriters()
		for _, style := range []string{"snarky", "limerick", "dramatic"} {
			releaseReview(style)
		}
	}()
	enterVariant := func(style, stage string) func() {
		counts.mu.Lock()
		counts.active++
		if counts.active > counts.maxActive {
			counts.maxActive = counts.active
		}
		if stage == "writer" {
			counts.variantActive[style]++
			if n := counts.variantActive[style]; n > counts.variantMax[style] {
				counts.variantMax[style] = n
			}
			if style == "limerick" {
				if counts.variantActive[style] > 3 {
					counts.violations = append(counts.violations, "limerick exceeded bounded candidate overlap")
				}
			} else if counts.variantActive[style] > 1 {
				counts.violations = append(counts.violations, style+" had overlapping calls")
			}
		}
		all := counts.variantActive["snarky"] > 0 && counts.variantActive["limerick"] >= 3 && counts.variantActive["dramatic"] > 0
		counts.mu.Unlock()
		if stage == "writer" && all {
			writersOnce.Do(func() { close(writersReady) })
		}
		return func() {
			counts.mu.Lock()
			counts.active--
			if stage == "writer" {
				counts.variantActive[style]--
			}
			counts.mu.Unlock()
		}
	}
	handler := func(w http.ResponseWriter, req *http.Request) {
		model, prompt, body := variantRequest(t, req)
		if model == "writer" && strings.HasPrefix(prompt, compressorVersion+"\n") {
			modelResponse(w, `{"edits":[{"before":" Extra line.","after":""}]}`)
			return
		}
		switch model {
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer body")
				return
			}
			switch in.Kind {
			case "full":
				modelResponse(w, "The party left. Extra line.")
			case "variant":
				if in.Backbone != fullText || in.Outline == nil || in.Outline.Version != outlineCanonicalVersion {
					t.Error("variant did not receive frozen full backbone or outline", in.Style, in.Backbone)
				}
				done := enterVariant(in.Style, "writer")
				defer done()
				if in.Style == "limerick" {
					counts.mu.Lock()
					counts.limerickCandidates++
					counts.mu.Unlock()
				}
				<-releaseWriters
				switch in.Style {
				case "snarky":
					modelResponse(w, "SNARKY_TEXT")
				case "limerick":
					modelResponse(w, variantLimerick)
				case "dramatic":
					modelResponse(w, "DRAMATIC_TEXT")
				}
			case "cumulative":
				counts.mu.Lock()
				counts.campaign++
				counts.mu.Unlock()
				modelResponse(w, "The party still has the blue lantern.")
			case "teaser":
				counts.mu.Lock()
				counts.teaser++
				counts.mu.Unlock()
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			}
		case "reviewer":
			if lens := returnLimerickSelection(w, prompt, counts); lens {
				return
			}
			if strings.HasPrefix(prompt, fullComparisonVersion+"\n") {
				counts.mu.Lock()
				counts.fullCompareDone = true
				counts.mu.Unlock()
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
				return
			}
			var in struct {
				Input     DocumentInput
				Candidate string
			}
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad review body")
				return
			}
			if in.Input.Kind == "variant" {
				counts.mu.Lock()
				done := counts.fullCompareDone
				counts.mu.Unlock()
				if !done {
					t.Error("variant request started before full compression finished")
				}
				if in.Input.Backbone != fullText || in.Input.Outline == nil {
					t.Error("review lost frozen full backbone or outline", in.Input.Style)
				}
				doneFn := enterVariant(in.Input.Style, "review")
				select {
				case reviewStarted[in.Input.Style] <- struct{}{}:
				default:
				}
				<-reviewRelease[in.Input.Style]
				doneFn()
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model", model)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
	a, r := variantTestRun(t, handler, false, true)
	errs := make(chan error, 1)
	go func() { errs <- a.generate(&r) }()
	waitVariantSignal(t, writersReady, "bounded variant writers did not overlap")
	closeWriters()
	for _, style := range []string{"snarky", "limerick", "dramatic"} {
		waitVariantSignal(t, reviewStarted[style], style+" review did not start")
	}
	counts.mu.Lock()
	if counts.limerickCandidates != 3 || counts.limerickSelection != 1 {
		t.Errorf("limerick candidates/selection = %d/%d, want 3/1", counts.limerickCandidates, counts.limerickSelection)
	}
	counts.mu.Unlock()
	releaseReview("dramatic")
	committed := waitVariantDoc(t, a, r.ID, "dramatic", "accepted")
	if full := findDoc(&committed, "full"); full == nil || full.Text != fullText || full.State != "accepted" {
		t.Fatal("full backbone was not frozen accepted", full)
	}
	if d := findDoc(&committed, "dramatic"); d.Text != "DRAMATIC_TEXT" {
		t.Fatal("dramatic commit lost text")
	}
	if p := variantProgressState(committed, "dramatic"); p.State != "accepted" {
		t.Fatal("dramatic progress not accepted", p)
	}
	if p := variantProgressState(committed, "snarky"); p.State != "reviewing" {
		t.Fatal("snarky progress should be reviewing while blocked", p)
	}
	releaseReview("limerick")
	committed = waitVariantDoc(t, a, r.ID, "limerick", "accepted")
	if findDoc(&committed, "dramatic") == nil || findDoc(&committed, "snarky") == nil || findDoc(&committed, "snarky").State != "in review" {
		t.Fatal("out-of-order limerick commit dropped sibling work", committed.Documents)
	}
	releaseReview("snarky")
	select {
	case err := <-errs:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("generate did not finish")
	}
	counts.checkViolations(t)
	counts.mu.Lock()
	maxActive, limCands, limSel, campaign, teaser := counts.maxActive, counts.limerickCandidates, counts.limerickSelection, counts.campaign, counts.teaser
	limVariantMax := counts.variantMax["limerick"]
	counts.mu.Unlock()
	if maxActive != 5 {
		t.Fatalf("max concurrent model calls = %d, want 5", maxActive)
	}
	if limVariantMax != 3 {
		t.Fatalf("max concurrent limerick candidate calls = %d, want 3", limVariantMax)
	}
	if limCands != 3 || limSel != 1 || campaign != 1 || teaser != 1 {
		t.Fatalf("counts candidates=%d selection=%d campaign=%d teaser=%d", limCands, limSel, campaign, teaser)
	}
	got, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantKinds := []string{"full", "snarky", "limerick", "dramatic", "campaign so far", "teaser"}
	if len(got.Documents) != len(wantKinds) {
		t.Fatalf("documents = %+v", got.Documents)
	}
	for i, kind := range wantKinds {
		if got.Documents[i].Kind != kind {
			t.Fatalf("document %d kind = %s, want %s", i, got.Documents[i].Kind, kind)
		}
	}
	if full := findDoc(&got, "full"); full.Text != fullText {
		t.Fatal("full compressed text changed during variants", full.Text)
	}
	for _, kind := range []string{"snarky", "limerick", "dramatic"} {
		d := findDoc(&got, kind)
		if d == nil || !accepted(*d) {
			t.Fatalf("%s not accepted: %+v", kind, d)
		}
		if p := variantProgressState(got, kind); p.State != "accepted" || p.Action != "" || p.Attempt != d.Used || p.Limit != d.Max {
			t.Fatalf("%s progress mismatch: %+v", kind, p)
		}
	}
}

func returnLimerickSelection(w http.ResponseWriter, prompt string, counts *variantCounts) bool {
	if !strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
		return false
	}
	counts.mu.Lock()
	counts.limerickSelection++
	counts.mu.Unlock()
	modelResponse(w, `{"winner":1}`)
	return true
}

func TestVariantEditorialHoldDoesNotStallSiblings(t *testing.T) {
	counts := &variantCounts{variantActive: map[string]int{}, variantMax: map[string]int{}}
	handler := func(w http.ResponseWriter, req *http.Request) {
		model, prompt, body := variantRequest(t, req)
		switch model {
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer body")
				return
			}
			switch {
			case in.Kind == "variant" && in.Style == "snarky":
				counts.mu.Lock()
				counts.snarkyWriter++
				n := counts.snarkyWriter
				counts.mu.Unlock()
				if n == 1 {
					modelResponse(w, "SNARKY_FIRST")
				} else {
					modelResponse(w, "SNARKY_REWRITE")
				}
			case in.Kind == "variant" && in.Style == "limerick":
				modelResponse(w, variantLimerick)
			case in.Kind == "cumulative":
				modelResponse(w, "The party still has the blue lantern.")
			case in.Kind == "teaser":
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			default:
				t.Error("unexpected writer kind", in.Kind, in.Style)
			}
		case "reviewer":
			if returnLimerickSelection(w, prompt, counts) {
				return
			}
			var in struct {
				Input     DocumentInput
				Candidate string
			}
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad review body")
				return
			}
			if in.Input.Kind == "variant" && in.Input.Style == "snarky" {
				counts.mu.Lock()
				counts.snarkyReview++
				counts.mu.Unlock()
				modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"PRIVATE_HOLD","verified":true,"citations":[]}]}`)
				return
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model", model)
		}
	}
	a, r := variantTestRun(t, handler, true, false)
	if err := a.generate(&r); err != nil {
		t.Fatal(err)
	}
	got, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	snarky, limerick := findDoc(&got, "snarky"), findDoc(&got, "limerick")
	if snarky == nil || snarky.State != "held" || limerick == nil || !accepted(*limerick) {
		t.Fatalf("hold isolation failed: snarky=%+v limerick=%+v", snarky, limerick)
	}
	if findDoc(&got, "campaign so far") == nil || findDoc(&got, "teaser") == nil {
		t.Fatal("held optional variant stalled later phases")
	}
	if p := variantProgressState(got, "snarky"); p.State != "held" || p.Action != "" {
		t.Fatal("snarky progress should be held without action", p)
	}
	if p := variantProgressState(got, "limerick"); p.State != "accepted" {
		t.Fatal("limerick progress should be accepted", p)
	}
}

func TestVariantStopMidFlightResume(t *testing.T) {
	var snarkyStarted = make(chan struct{})
	var snarkyRelease = make(chan struct{})
	var snarkyOnce sync.Once
	var afterStop atomic.Bool
	var callsAfterStop atomic.Int32
	var snarkyWriterCalls, snarkyReviewCalls, limerickWriterCalls, limerickReviewCalls, limerickSelectionCalls, campaignCalls, teaserCalls atomic.Int32
	handler := func(w http.ResponseWriter, req *http.Request) {
		model, prompt, body := variantRequest(t, req)
		if afterStop.Load() {
			callsAfterStop.Add(1)
		}
		switch model {
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer body")
				return
			}
			switch {
			case in.Kind == "variant" && in.Style == "snarky":
				snarkyWriterCalls.Add(1)
				snarkyOnce.Do(func() { close(snarkyStarted) })
				<-snarkyRelease
				modelResponse(w, "SNARKY_SAVED")
			case in.Kind == "variant" && in.Style == "limerick":
				limerickWriterCalls.Add(1)
				modelResponse(w, variantLimerick)
			case in.Kind == "cumulative":
				campaignCalls.Add(1)
				modelResponse(w, "The party still has the blue lantern.")
			case in.Kind == "teaser":
				teaserCalls.Add(1)
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			default:
				t.Error("unexpected writer", in.Kind, in.Style)
			}
		case "reviewer":
			if strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
				limerickSelectionCalls.Add(1)
				modelResponse(w, `{"winner":1}`)
				return
			}
			var in struct {
				Input DocumentInput
			}
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad review body")
				return
			}
			if in.Input.Kind == "variant" && in.Input.Style == "snarky" {
				snarkyReviewCalls.Add(1)
			}
			if in.Input.Kind == "variant" && in.Input.Style == "limerick" {
				limerickReviewCalls.Add(1)
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model", model)
		}
	}
	a, r := variantTestRun(t, handler, true, false)
	started := variantAction(t, a, r.ID, "generate", r.Version)
	if started.Status != "running" {
		t.Fatal("generate did not start", started.Status)
	}
	waitVariantSignal(t, snarkyStarted, "snarky writer did not start")
	waitVariantDoc(t, a, r.ID, "limerick", "accepted")
	current, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	stopping := variantAction(t, a, r.ID, "stop", current.Version)
	if stopping.Status != "stopping" || stopping.CanResume {
		t.Fatal("stop was not accepted as draining", stopping.Status, stopping.CanResume)
	}
	afterStop.Store(true)
	close(snarkyRelease)
	stopped := waitEvidenceWork(t, a, r.ID)
	if stopped.Status != "stopped" || stopped.StopUncertain {
		t.Fatal("stopped state wrong", stopped.Status, stopped.Reason)
	}
	if !a.publicRun(stopped).CanResume {
		t.Fatal("stopped run lost resumability")
	}
	if callsAfterStop.Load() != 0 {
		t.Fatal("new model call dispatched after stop", callsAfterStop.Load())
	}
	if snarkyReviewCalls.Load() != 0 || campaignCalls.Load() != 0 || teaserCalls.Load() != 0 {
		t.Fatal("stopped run called later phases", snarkyReviewCalls.Load(), campaignCalls.Load(), teaserCalls.Load())
	}
	snarky := findDoc(&stopped, "snarky")
	if snarky == nil || snarky.State != "in review" || snarky.Text != "SNARKY_SAVED" {
		t.Fatalf("in-flight candidate was not safely saved as pending: %+v", snarky)
	}
	if d := findDoc(&stopped, "limerick"); d == nil || !accepted(*d) {
		t.Fatal("completed sibling limerick lost", d)
	}
	if p := variantProgressState(stopped, "snarky"); p.State != "reviewing" {
		t.Fatal("snarky progress should be reviewing", p)
	}
	if p := variantProgressState(stopped, "limerick"); p.State != "accepted" {
		t.Fatal("limerick progress should be accepted", p)
	}
	if callsAfterStop.Load() != 0 {
		t.Fatal("unexpected extra calls", callsAfterStop.Load())
	}
	afterStop.Store(false)
	variantAction(t, a, r.ID, "resume", stopped.Version)
	final := waitEvidenceWork(t, a, r.ID)
	if final.Status != "review" || !allAccepted(final) {
		t.Fatalf("resume did not complete saved work: %s %s %+v", final.Status, final.Reason, final.Documents)
	}
	if snarkyWriterCalls.Load() != 1 || snarkyReviewCalls.Load() != 1 {
		t.Fatal("resume replayed or skipped snarky work", snarkyWriterCalls.Load(), snarkyReviewCalls.Load())
	}
	if limerickWriterCalls.Load() != 3 || limerickReviewCalls.Load() != 1 || limerickSelectionCalls.Load() != 1 {
		t.Fatal("resume replayed completed limerick work", limerickWriterCalls.Load(), limerickReviewCalls.Load(), limerickSelectionCalls.Load())
	}
	if campaignCalls.Load() != 1 || teaserCalls.Load() != 1 {
		t.Fatal("resume did not finish later phases", campaignCalls.Load(), teaserCalls.Load())
	}
}

func TestVariantLimerickStopDuringCandidatesAndCorrection(t *testing.T) {
	t.Run("candidates", func(t *testing.T) {
		var candidateCalls, selectionCalls, reviewCalls, snarkyWriterCalls, campaignCalls, teaserCalls atomic.Int32
		candidatesStarted := make(chan struct{})
		candidatesRelease := make(chan struct{})
		handler := func(w http.ResponseWriter, req *http.Request) {
			model, prompt, body := variantRequest(t, req)
			switch model {
			case "writer":
				var in DocumentInput
				if json.Unmarshal([]byte(body), &in) != nil {
					t.Error("bad writer body")
					return
				}
				switch {
				case in.Kind == "variant" && in.Style == "snarky":
					snarkyWriterCalls.Add(1)
					modelResponse(w, "SNARKY_ACCEPTED")
				case in.Kind == "variant" && in.Style == "limerick":
					if candidateCalls.Add(1) == 3 {
						close(candidatesStarted)
					}
					<-candidatesRelease
					modelResponse(w, variantLimerick)
				case in.Kind == "cumulative":
					campaignCalls.Add(1)
					modelResponse(w, "The party still has the blue lantern.")
				case in.Kind == "teaser":
					teaserCalls.Add(1)
					modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
				default:
					t.Error("unexpected writer", in.Kind, in.Style)
				}
			case "reviewer":
				if strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
					selectionCalls.Add(1)
					modelResponse(w, `{"winner":1}`)
					return
				}
				var in struct {
					Input DocumentInput
				}
				if json.Unmarshal([]byte(body), &in) != nil {
					t.Error("bad review body")
					return
				}
				if in.Input.Kind == "variant" && in.Input.Style == "limerick" {
					reviewCalls.Add(1)
				}
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			default:
				t.Error("unexpected model", model)
			}
		}
		a, r := variantTestRun(t, handler, true, false)
		variantAction(t, a, r.ID, "generate", r.Version)
		waitVariantSignal(t, candidatesStarted, "limerick candidates did not all start")
		if candidateCalls.Load() != 3 {
			t.Fatalf("limerick candidates started = %d, want 3", candidateCalls.Load())
		}
		waitVariantDoc(t, a, r.ID, "snarky", "accepted")
		current, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		stopping := variantAction(t, a, r.ID, "stop", current.Version)
		if stopping.Status != "stopping" || stopping.CanResume {
			t.Fatal("stop not draining during limerick candidates", stopping.Status, stopping.CanResume)
		}
		mid, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		midLimerick := findDoc(&mid, "limerick")
		if mid.Status != "stopping" || midLimerick == nil || midLimerick.State != "drafting" || midLimerick.Text != "" || midLimerick.Used != 0 || candidateCalls.Load() != 3 {
			t.Fatal("stop settled or lost limerick reservation while candidates in flight", mid.Status, mid.Documents, candidateCalls.Load())
		}
		close(candidatesRelease)
		stopped := waitEvidenceWork(t, a, r.ID)
		public := a.publicRun(stopped)
		if stopped.Status != "stopped" || stopped.StopUncertain || public.CanResume || !public.ResumeBlocked {
			t.Fatal("partial limerick competition stop was not blocked for reconciliation", stopped.Status, stopped.Reason, stopped.StopUncertain)
		}
		limerick := findDoc(&stopped, "limerick")
		if limerick == nil || limerick.State != "drafting" || limerick.Text != "" || limerick.Used != 0 || limerick.Revision != 0 || len(limerick.History) != 0 {
			t.Fatalf("partial limerick reservation lost or persisted losing verse: %+v", limerick)
		}
		if p := variantProgressState(stopped, "limerick"); p.State != "uncertain" || p.Action != "" || p.Attempt != 0 {
			t.Fatal("partial limerick competition should be uncertain at reservation", p)
		}
		if p := variantProgressState(stopped, "snarky"); p.State != "accepted" {
			t.Fatal("snarky sibling lost", p)
		}
		if candidateCalls.Load() != 3 || selectionCalls.Load() != 0 || reviewCalls.Load() != 0 || campaignCalls.Load() != 0 || teaserCalls.Load() != 0 {
			t.Fatal("calls continued after stop or did not drain", candidateCalls.Load(), selectionCalls.Load(), reviewCalls.Load(), campaignCalls.Load(), teaserCalls.Load())
		}
		w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: stopped.Version})
		if w.Code != 409 {
			t.Fatal("partial limerick competition allowed resume replay", w.Code, w.Body.String())
		}
		if candidateCalls.Load() != 3 || snarkyWriterCalls.Load() != 1 || campaignCalls.Load() != 0 || teaserCalls.Load() != 0 {
			t.Fatal("blocked resume dispatched limerick or sibling work", candidateCalls.Load(), snarkyWriterCalls.Load(), campaignCalls.Load(), teaserCalls.Load())
		}
	})

	t.Run("correction", func(t *testing.T) {
		const originalPoem = "They gathered their things by the gate\nAnd stole the lamp as their freight\nWith one final look\nAt the lamp that they took\nThey left with their light and their fate"
		const fixedPoem = "They gathered their things by the gate\nAnd took their lamp as their freight\nWith one final look\nAt the lamp that they took\nThey left with their light and their fate"
		var comparisonCalls, correctionCalls, snarkyWriterCalls, candidateCalls, campaignCalls, teaserCalls atomic.Int32
		var afterStop atomic.Bool
		var callsAfterStop atomic.Int32
		comparisonStarted := make(chan struct{})
		comparisonRelease := make(chan struct{})
		var comparisonOnce sync.Once
		handler := func(w http.ResponseWriter, req *http.Request) {
			model, prompt, body := variantRequest(t, req)
			if afterStop.Load() {
				callsAfterStop.Add(1)
			}
			switch model {
			case "writer":
				var in DocumentInput
				if json.Unmarshal([]byte(body), &in) != nil {
					t.Error("bad writer body")
					return
				}
				switch {
				case in.Kind == "variant" && in.Style == "snarky":
					snarkyWriterCalls.Add(1)
					modelResponse(w, "SNARKY_ACCEPTED")
				case in.Kind == "variant" && in.Style == "limerick" && strings.HasPrefix(prompt, limerickCandidateVersion+"\n"):
					candidateCalls.Add(1)
					modelResponse(w, originalPoem)
				case in.Kind == "variant" && in.Style == "limerick" && len(in.Stanzas) > 0:
					correctionCalls.Add(1)
					modelResponse(w, stanzaPatch(1, fixedPoem))
				case in.Kind == "cumulative":
					campaignCalls.Add(1)
					modelResponse(w, "The party still has the blue lantern.")
				case in.Kind == "teaser":
					teaserCalls.Add(1)
					modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
				default:
					version, _, _ := strings.Cut(prompt, "\n")
					t.Error("unexpected writer", in.Kind, in.Style, "version", version, "rewrite", in.Rewrite, "stanzas", len(in.Stanzas), "feedback", in.Feedback != nil)
				}
			case "reviewer":
				if strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
					modelResponse(w, `{"winner":1}`)
					return
				}
				if strings.HasPrefix(prompt, limerickComparisonVersion+"\n") {
					comparisonCalls.Add(1)
					comparisonOnce.Do(func() { close(comparisonStarted) })
					<-comparisonRelease
					modelResponse(w, `{"assessments":[{"issue_id":1,"status":"fixed","rationale":"Clarify the lantern.","stanza":1,"citations":[]}],"regressions":[]}`)
					return
				}
				var in struct {
					Input DocumentInput
				}
				if json.Unmarshal([]byte(body), &in) != nil {
					t.Error("bad review body")
					return
				}
				if in.Input.Kind == "variant" && in.Input.Style == "limerick" {
					modelResponse(w, `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Clarify the lantern.","verified":true,"citations":[]}]}`)
					return
				}
				modelResponse(w, `{"verdict":"clean","findings":[]}`)
			default:
				t.Error("unexpected model", model)
			}
		}
		a, r := variantTestRun(t, handler, true, false)
		variantAction(t, a, r.ID, "generate", r.Version)
		waitVariantSignalWhileWorking(t, a, r.ID, comparisonStarted, "limerick comparison did not start")
		waitVariantDoc(t, a, r.ID, "snarky", "accepted")
		current, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if d := findDoc(&current, "limerick"); d == nil || d.State != "revising" {
			t.Fatal("limerick correction did not persist revising state", d)
		}
		stopping := variantAction(t, a, r.ID, "stop", current.Version)
		if stopping.Status != "stopping" || stopping.CanResume {
			t.Fatal("stop not draining during correction comparison", stopping.Status, stopping.CanResume)
		}
		mid, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if mid.Status != "stopping" || mid.StopUncertain {
			t.Fatal("run settled before corrective comparison drained", mid.Status)
		}
		afterStop.Store(true)
		close(comparisonRelease)
		stopped := waitEvidenceWork(t, a, r.ID)
		if callsAfterStop.Load() != 0 {
			t.Fatal("call issued after stop during correction drain", callsAfterStop.Load())
		}
		if stopped.Status != "stopped" || stopped.StopUncertain || !a.publicRun(stopped).CanResume {
			t.Fatal("correction stop not safely resumable", stopped.Status, stopped.Reason)
		}
		limerick := findDoc(&stopped, "limerick")
		if limerick == nil || limerick.State != "accepted" || limerick.Text != fixedPoem {
			t.Fatalf("in-flight correction not saved: %+v", limerick)
		}
		if p := variantProgressState(stopped, "limerick"); p.State != "accepted" {
			t.Fatal("limerick progress not accepted", p)
		}
		if findDoc(&stopped, "campaign so far") != nil || findDoc(&stopped, "teaser") != nil || campaignCalls.Load() != 0 || teaserCalls.Load() != 0 {
			t.Fatal("later phases ran after stop")
		}
		afterStop.Store(false)
		variantAction(t, a, r.ID, "resume", stopped.Version)
		final := waitEvidenceWork(t, a, r.ID)
		if final.Status != "review" || !allAccepted(final) {
			t.Fatal("resume did not complete after correction stop", final.Status, final.Reason)
		}
		if candidateCalls.Load() != 3 || correctionCalls.Load() != 1 || comparisonCalls.Load() != 1 || snarkyWriterCalls.Load() != 1 {
			t.Fatal("resume replayed completed variant work", candidateCalls.Load(), correctionCalls.Load(), comparisonCalls.Load(), snarkyWriterCalls.Load())
		}
		if campaignCalls.Load() != 1 || teaserCalls.Load() != 1 {
			t.Fatal("resume did not finish later phases", campaignCalls.Load(), teaserCalls.Load())
		}
	})
}

func TestVariantUncertainBranchStopsPhasesAndResume(t *testing.T) {
	snarkyStarted := make(chan struct{})
	snarkyRelease := make(chan struct{})
	var once sync.Once
	var snarkyReviewCalls, limerickReviewCalls, campaignCalls, teaserCalls atomic.Int32
	handler := func(w http.ResponseWriter, req *http.Request) {
		model, prompt, body := variantRequest(t, req)
		switch model {
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer body")
				return
			}
			switch {
			case in.Kind == "variant" && in.Style == "snarky":
				once.Do(func() { close(snarkyStarted) })
				<-snarkyRelease
				w.WriteHeader(http.StatusInternalServerError)
			case in.Kind == "variant" && in.Style == "limerick":
				modelResponse(w, variantLimerick)
			case in.Kind == "cumulative":
				campaignCalls.Add(1)
				modelResponse(w, "The party still has the blue lantern.")
			case in.Kind == "teaser":
				teaserCalls.Add(1)
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			default:
				t.Error("unexpected writer", in.Kind, in.Style)
			}
		case "reviewer":
			if strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
				modelResponse(w, `{"winner":1}`)
				return
			}
			var in struct {
				Input DocumentInput
			}
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad review body")
				return
			}
			if in.Input.Kind == "variant" && in.Input.Style == "snarky" {
				snarkyReviewCalls.Add(1)
			}
			if in.Input.Kind == "variant" && in.Input.Style == "limerick" {
				limerickReviewCalls.Add(1)
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model", model)
		}
	}
	a, r := variantTestRun(t, handler, true, false)
	variantAction(t, a, r.ID, "generate", r.Version)
	waitVariantSignal(t, snarkyStarted, "snarky writer did not start")
	waitVariantDoc(t, a, r.ID, "limerick", "accepted")
	current, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	stopping := variantAction(t, a, r.ID, "stop", current.Version)
	if stopping.Status != "stopping" || stopping.CanResume {
		t.Fatal("stop not draining while uncertain call in flight", stopping.Status)
	}
	close(snarkyRelease)
	stopped := waitEvidenceWork(t, a, r.ID)
	if stopped.Status != "stopped" || !stopped.StopUncertain || stopped.Reason != stopUncertainReason {
		t.Fatal("uncertain stop not preserved", stopped.Status, stopped.StopUncertain, stopped.Reason)
	}
	public := a.publicRun(stopped)
	if public.CanResume || !public.ResumeBlocked {
		t.Fatal("uncertain stop advertised resume", public.CanResume, public.ResumeBlocked)
	}
	if p := variantProgressState(stopped, "snarky"); p.State != "uncertain" || p.Action != "" {
		t.Fatal("snarky progress should be uncertain", p)
	}
	if p := variantProgressState(stopped, "limerick"); p.State != "accepted" {
		t.Fatal("limerick sibling lost", p)
	}
	if d := findDoc(&stopped, "limerick"); d == nil || !accepted(*d) {
		t.Fatal("limerick document lost", d)
	}
	if snarkyReviewCalls.Load() != 0 || limerickReviewCalls.Load() != 1 || campaignCalls.Load() != 0 || teaserCalls.Load() != 0 {
		t.Fatal("uncertain branch continued phases or sibling replayed", snarkyReviewCalls.Load(), limerickReviewCalls.Load(), campaignCalls.Load(), teaserCalls.Load())
	}
	w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: stopped.Version})
	if w.Code != 409 {
		t.Fatal("uncertain run allowed resume", w.Code, w.Body.String())
	}
	w = localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "generate", ActionID: randomID(), Version: stopped.Version})
	if w.Code != 409 {
		t.Fatal("uncertain run allowed regenerate", w.Code, w.Body.String())
	}
}

func TestVariantFatalBranchPersistsSibling(t *testing.T) {
	var limerickReviewCalls, campaignCalls, teaserCalls atomic.Int32
	handler := func(w http.ResponseWriter, req *http.Request) {
		model, prompt, body := variantRequest(t, req)
		switch model {
		case "writer":
			var in DocumentInput
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad writer body")
				return
			}
			switch {
			case in.Kind == "variant" && in.Style == "snarky":
				w.WriteHeader(http.StatusInternalServerError)
			case in.Kind == "variant" && in.Style == "limerick":
				modelResponse(w, variantLimerick)
			case in.Kind == "cumulative":
				campaignCalls.Add(1)
				modelResponse(w, "The party still has the blue lantern.")
			case in.Kind == "teaser":
				teaserCalls.Add(1)
				modelResponse(w, "Beyond the Gate\n\nThe road awaits.")
			default:
				t.Error("unexpected writer", in.Kind, in.Style)
			}
		case "reviewer":
			if strings.HasPrefix(prompt, limerickSelectionVersion+"\n") {
				modelResponse(w, `{"winner":1}`)
				return
			}
			var in struct {
				Input DocumentInput
			}
			if json.Unmarshal([]byte(body), &in) != nil {
				t.Error("bad review body")
				return
			}
			if in.Input.Kind == "variant" && in.Input.Style == "limerick" {
				limerickReviewCalls.Add(1)
			}
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model", model)
		}
	}
	a, r := variantTestRun(t, handler, true, false)
	variantAction(t, a, r.ID, "generate", r.Version)
	final := waitEvidenceWork(t, a, r.ID)
	if final.Status != "interrupted" {
		t.Fatal("fatal branch did not interrupt run", final.Status, final.Reason)
	}
	if p := variantProgressState(final, "snarky"); p.State != "uncertain" {
		t.Fatal("fatal branch progress not uncertain", p)
	}
	if d := findDoc(&final, "limerick"); d == nil || !accepted(*d) {
		t.Fatal("completed sibling lost on fatal branch", d)
	}
	if campaignCalls.Load() != 0 || teaserCalls.Load() != 0 || limerickReviewCalls.Load() != 1 {
		t.Fatal("fatal branch did not stop future phases", campaignCalls.Load(), teaserCalls.Load())
	}
	w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "generate", ActionID: randomID(), Version: final.Version})
	if w.Code != 409 {
		t.Fatal("fatal uncertain run allowed automatic retry", w.Code, w.Body.String())
	}
}

func TestVariantRewriteReservationStopRollsBackWithDraftingSibling(t *testing.T) {
	a := localTestApp(t)
	review := json.RawMessage(`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Wrong lantern color.","verified":true,"citations":[]}]}`)
	setDoc := func(r *Run, d Document) {
		for i := range r.Documents {
			if r.Documents[i].Kind == d.Kind {
				r.Documents[i] = d
				return
			}
		}
		r.Documents = append(r.Documents, d)
	}
	r := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Receipts: []Receipt{}}
	r.ID, r.Campaign, r.CampaignID, r.Slot = "variant-rewrite-rollback", "Synthetic", "private-variant", "variant"
	r.Status, r.Reason, r.StopResume = "stopped", stopStoppedReason, "generate"
	setDoc(&r, Document{Kind: "full", Text: "Full recap.", Revision: 1, State: "accepted"})
	setDoc(&r, Document{Kind: "snarky", Text: "PRIOR_SNARK", Revision: 1, State: "held", Used: 1, Max: 2,
		Findings: []string{"major / fact: Wrong lantern color."}, Review: review})
	setDoc(&r, Document{Kind: "limerick", State: "drafting", Max: 2})
	r.VariantProgress = []VariantProgress{
		{Kind: "snarky", State: "held", Attempt: 1, Limit: 2},
		{Kind: "limerick", State: "drafting", Attempt: 0, Limit: 2},
	}
	if err := a.save(&r, "test", "stopped fixture"); err != nil {
		t.Fatal(err)
	}
	before, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	prior := *findDoc(&before, "snarky")
	worker := before
	worker.branch = &variantBranch{kind: "snarky"}
	worker.Documents = append([]Document(nil), before.Documents...)
	d := findDoc(&worker, "snarky")
	d.Used++
	d.State = "revising"
	if err := a.reserveCheckpoint(&worker, "rewrite", "snarky: rewrite 2 reserved"); !errors.Is(err, errRunStopped) {
		t.Fatal("rewrite reservation did not stop", err)
	}
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := findDoc(&stored, "snarky")
	if got == nil || got.State != prior.State || got.Text != prior.Text || got.Revision != prior.Revision || got.Used != prior.Used ||
		string(got.Review) != string(prior.Review) || len(got.Findings) != 1 || got.Findings[0] != prior.Findings[0] {
		t.Fatalf("refused rewrite reservation did not restore prior exact document: %+v", got)
	}
	if p := variantProgressState(stored, "snarky"); p.State != "held" || p.Attempt != 1 {
		t.Fatal("refused rewrite reservation did not restore progress", p)
	}
	if p := variantProgressState(stored, "limerick"); p.State != "drafting" {
		t.Fatal("drafting sibling lost during rollback", p)
	}
}
