// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func stopResumeTestApp(t *testing.T, handler http.HandlerFunc) *App {
	t.Helper()
	m := modelFixture(t, handler)
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0700); err != nil {
		t.Fatal(err)
	}
	a, err := openApp(testAuthConfig(t, dir, Config{State: filepath.Join(dir, "state"), Vault: vault, Models: write("models.toml", b), ModelEndpoints: m.AllowedEndpoints, ModelCredentials: map[string]string{"CHRONICLER_TEST_KEY": m.Writer.Endpoint}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	return a
}

func TestStopResumeCooperativeBoundary(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var mu sync.Mutex
	counts := map[string]int{}
	total := 0
	handler := func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		counts[in.Model]++
		total++
		first := total == 1
		mu.Unlock()
		if first {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
		if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
			return
		}
		switch in.Model {
		case "evidence":
			modelResponse(w, `{"coverage":[{"cue":1,"status":"evidence"},{"cue":2,"status":"no_event"},{"cue":3,"status":"no_event"}],"facts":[{"fact":"Someone says hello.","citations":[{"cue":1,"quote":"Hello."}]}]}`)
		case "writer":
			var d DocumentInput
			_ = json.Unmarshal([]byte(in.Messages[1].Content), &d)
			if d.Style == "limerick" {
				if len(d.Stanzas) > 0 {
					modelResponse(w, `{"edits":[]}`)
				} else {
					modelResponse(w, "A\nB\nC\nD\nE")
				}
			} else if d.Kind == "teaser" {
				modelResponse(w, "A greeting\n\nA synthetic tale.")
			} else if d.Previous != "" {
				modelResponse(w, `{"edits":[]}`)
			} else {
				modelResponse(w, "A synthetic recap.")
			}
		case "reviewer":
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("Unexpected model", in.Model)
		}
	}
	a := stopResumeTestApp(t, handler)
	fields := map[string]string{"campaign": "Synthetic table", "date": "2026-06-01", "number": "1"}
	r := localResult[Run](t, localUpload(t, a, fields, []byte(fixtureSRT)))
	if r.Status != "held" {
		t.Fatal("upload did not wait for mapping", r.Status)
	}
	mapped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "map", ActionID: randomID(), Version: r.Version, Mapping: subtitleMapping(r)}))
	if mapped.Status != "running" {
		t.Fatal("mapping did not start drafting", mapped.Status, mapped.Reason)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first model operation did not start")
	}
	current, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !a.publicRun(current).CanStop {
		t.Fatal("active work did not advertise canStop")
	}
	stopAction := Action{Action: "stop", ActionID: randomID(), Version: current.Version}
	stopping := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", stopAction))
	if stopping.Status != "stopping" || stopping.CanStop || stopping.CanResume {
		t.Fatal("stop request did not enter stopping", stopping)
	}
	unblock()
	stopped := waitManualWork(t, a, r.ID)
	if stopped.Status != "stopped" || stopped.Approved || len(stopped.Documents) != 0 {
		t.Fatal("stop did not settle cleanly before next model operation", stopped.Status, stopped.Reason, len(stopped.Documents))
	}
	pub := a.publicRun(stopped)
	if pub.CanStop || !pub.CanResume {
		t.Fatal("stopped capabilities wrong", pub.CanStop, pub.CanResume)
	}
	var usage int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE run=? AND stage='model usage'`, r.ID).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if usage == 0 {
		t.Fatal("stop discarded recorded model usage")
	}
	var attention int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE run=? AND stage='attention'`, r.ID).Scan(&attention); err != nil {
		t.Fatal(err)
	}
	if attention != 0 {
		t.Fatal("stop was recorded as an attention/error hold")
	}
	mu.Lock()
	if counts["evidence"] != 1 || counts["writer"] != 0 || counts["reviewer"] != 0 {
		mu.Unlock()
		t.Fatal("model operation ran after accepted stop", counts)
	}
	mu.Unlock()
	// Same action ID replays without re-running or changing state.
	replay := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", stopAction))
	if replay.Status != "stopped" || replay.Version != stopped.Version {
		t.Fatal("stop action replay changed state", replay.Status, replay.Version, stopped.Version)
	}
	resumed := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: stopped.Version}))
	if resumed.ID != stopped.ID || resumed.Status != "running" {
		t.Fatal("resume did not continue the same run", resumed.ID, resumed.Status, resumed.Reason)
	}
	final := waitManualWork(t, a, r.ID)
	if final.ID != stopped.ID || final.Status != "review" || !allAccepted(final) || findDoc(&final, "full") == nil {
		t.Fatal("resume did not complete saved work", final.Status, final.Reason, len(final.Documents))
	}
	mu.Lock()
	evidence := counts["evidence"]
	writers := counts["writer"]
	mu.Unlock()
	if evidence != 1 || writers == 0 {
		t.Fatal("resume replayed evidence or failed to continue drafting", evidence, writers)
	}
}

func TestStopRejectedOnceReleaseBeginsAndActionChecks(t *testing.T) {
	a := localTestApp(t)
	base := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{}, Receipts: []Receipt{}}
	release := base
	release.ID, release.Campaign, release.CampaignID, release.Slot = "release-run", "Synthetic", "private-release", "release"
	release.Status, release.Reason = "releasing", "Working on release"
	if err := a.save(&release, "test", "releasing"); err != nil {
		t.Fatal(err)
	}
	before := release
	if w := localJSON(a, "/api/runs/"+release.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: release.Version}); w.Code != 409 {
		t.Fatal("stop during release was accepted", w.Code, w.Body.String())
	}
	got, err := a.load(release.ID)
	if err != nil || got.Status != before.Status || got.Version != before.Version {
		t.Fatal("rejected stop changed releasing run", got.Status, got.Version, before.Version, err)
	}
	running := base
	running.ID, running.Campaign, running.CampaignID, running.Slot = "running-run", "Synthetic", "private-running", "running"
	running.Status, running.Reason = "running", "Working on generate"
	if err := a.save(&running, "test", "running"); err != nil {
		t.Fatal(err)
	}
	if pub := a.publicRun(running); !pub.CanStop || pub.CanResume {
		t.Fatal("running capabilities wrong", pub.CanStop, pub.CanResume)
	}
	stop := Action{Action: "stop", ActionID: randomID(), Version: running.Version}
	stopped := localResult[Run](t, localJSON(a, "/api/runs/"+running.ID+"/action", stop))
	if stopped.Status != "stopped" || !stopped.CanResume || stopped.CanStop {
		t.Fatal("idle running stop did not settle stopped", stopped)
	}
	v := stopped.Version
	if w := localJSON(a, "/api/runs/"+running.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: v}); w.Code != 409 {
		t.Fatal("second stop on stopped run was accepted", w.Code, w.Body.String())
	}
	if w := localJSON(a, "/api/runs/"+running.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: v - 1}); w.Code != 409 {
		t.Fatal("stale resume version was accepted", w.Code, w.Body.String())
	}
}

func TestStopCheckpointPreservesMonotonicVersion(t *testing.T) {
	a := localTestApp(t)
	r := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{}, Receipts: []Receipt{}}
	r.ID, r.Campaign, r.CampaignID, r.Slot = "version-run", "Synthetic", "private-version", "version"
	r.Status, r.Reason = "running", "Working on generate"
	if err := a.save(&r, "test", "running"); err != nil {
		t.Fatal(err)
	}
	worker := r
	stopped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: r.Version}))
	if stopped.Status != "stopped" {
		t.Fatal("idle stop did not settle", stopped.Status)
	}
	if err := a.checkpoint(&worker, "test", "stale worker checkpoint"); err != nil {
		t.Fatal(err)
	}
	got, err := a.load(r.ID)
	if err != nil || got.Status != "stopped" || got.Version <= stopped.Version {
		t.Fatal("worker checkpoint overwrote stop version or state", got.Status, got.Version, stopped.Version, err)
	}
}

func TestRecoveryPreservesStoppedRuns(t *testing.T) {
	a := localTestApp(t)
	base := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{}, Receipts: []Receipt{}}
	stopped := base
	stopped.ID, stopped.Campaign, stopped.CampaignID, stopped.Slot = "stopped-run", "Synthetic", "private-stopped", "stopped"
	stopped.Status, stopped.Reason = "stopped", stopStoppedReason
	if err := a.save(&stopped, "test", "stopped"); err != nil {
		t.Fatal(err)
	}
	stopping := base
	stopping.ID, stopping.Campaign, stopping.CampaignID, stopping.Slot = "stopping-run", "Synthetic", "private-stopping", "stopping"
	stopping.Status, stopping.Reason = "stopping", stopStoppingReason
	if err := a.save(&stopping, "test", "stopping"); err != nil {
		t.Fatal(err)
	}
	cfg := a.cfg
	a.close()
	b, err := openApp(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	got, err := b.load(stopped.ID)
	if err != nil || got.Status != "stopped" || got.Reason != stopStoppedReason {
		t.Fatal("recovery restarted or overwrote stopped run", got.Status, got.Reason, err)
	}
	got, err = b.load(stopping.ID)
	if err != nil || got.Status != "stopped" || got.Reason != stopUncertainReason || !got.StopUncertain {
		t.Fatal("recovery did not settle stopping run as uncertain stopped", got.Status, got.Reason, got.StopUncertain, err)
	}
	if pub := b.publicRun(got); pub.CanResume || !pub.ResumeBlocked {
		t.Fatal("recovered stopping run exposed as resumable", pub.CanResume, pub.ResumeBlocked)
	}
}

func TestStoppedUncertainRejectsMutationsAndKeepsPublicFlagOnly(t *testing.T) {
	a := localTestApp(t)
	r := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{{Kind: "full", Revision: 1, Text: "Saved.", State: "held"}}, Receipts: []Receipt{}}
	r.ID, r.Campaign, r.CampaignID, r.Slot = "uncertain-run", "Synthetic", "private-uncertain", "uncertain"
	r.Status, r.Reason, r.StopUncertain, r.StopResume = "stopped", stopUncertainReason, true, "generate"
	if err := a.save(&r, "test", "stopped"); err != nil {
		t.Fatal(err)
	}
	stored, err := a.load(r.ID)
	if err != nil || !stored.StopUncertain || stored.StopResume != "generate" {
		t.Fatal("uncertain stop state lost", stored.StopUncertain, stored.StopResume, err)
	}
	var body string
	if err := a.db.QueryRow(`SELECT body FROM runs WHERE id=?`, r.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"stopUncertain":true`) || strings.Contains(body, `"resumeBlocked"`) || strings.Contains(body, `"resumeWork"`) {
		t.Fatal("internal stop state or public flag persisted incorrectly", body)
	}
	public, err := json.Marshal(a.publicRun(stored))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(public), `"resumeBlocked":true`) || strings.Contains(string(public), `"stopUncertain"`) || strings.Contains(string(public), `"stopResume"`) {
		t.Fatal("public stop state wrong", string(public))
	}
	for _, action := range []Action{
		{Action: "generate"},
		{Action: "map", Mapping: subtitleMapping(stored)},
		{Action: "edit", Kind: "full", Revision: 1, Text: "Changed."},
		{Action: "approve", Reason: "Synthetic approval."},
	} {
		action.ActionID, action.Version = randomID(), stored.Version
		if w := localJSON(a, "/api/runs/"+r.ID+"/action", action); w.Code != 409 {
			t.Fatal("stopped mutation accepted", action.Action, w.Code, w.Body.String())
		}
	}
	if w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: stored.Version}); w.Code != 409 {
		t.Fatal("uncertain resume accepted", w.Code, w.Body.String())
	}
	if err := a.generate(&stored); err == nil {
		t.Fatal("direct generation bypassed stopped uncertainty")
	}
	if err := a.documentWork(&stored, "review", Action{Kind: "full"}); err == nil {
		t.Fatal("direct editorial work bypassed stopped uncertainty")
	}
	got, err := a.load(r.ID)
	if err != nil || got.Version != stored.Version || got.Status != "stopped" || !got.StopUncertain {
		t.Fatal("rejected actions mutated stopped run", got.Version, stored.Version, got.Status, err)
	}
}

func TestStopRequiresSettledClaimAndUnsafeAnalysisFailsClosed(t *testing.T) {
	t.Run("claim", func(t *testing.T) {
		a := localTestApp(t)
		r := Run{ModelRevision: "rev", CampaignID: "linked", Slot: "slot", Number: 1, Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{}, Receipts: []Receipt{}}
		r.ID, r.Campaign, r.Status, r.Reason = "claim-run", "Synthetic", "running", "Working on automatic generate"
		if err := a.save(&r, "test", "running"); err != nil {
			t.Fatal(err)
		}
		if pub := a.publicRun(r); pub.CanStop {
			t.Fatal("stop advertised before required claim settled")
		}
		if w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: r.Version}); w.Code != 409 {
			t.Fatal("stop accepted before required claim settled", w.Code, w.Body.String())
		}
		got, err := a.load(r.ID)
		if err != nil || got.Status != "running" || got.Version != r.Version {
			t.Fatal("rejected early stop changed run", got.Status, got.Version, r.Version, err)
		}
		r.Attempt = 1
		r.Receipts = append(r.Receipts, Receipt{Destination: "Scheduler claim", State: "claimed", Detail: "Attempt 1"})
		if err := a.save(&r, "test", "claim settled"); err != nil {
			t.Fatal(err)
		}
		reloaded, err := a.load(r.ID)
		if err != nil || !a.publicRun(reloaded).CanStop {
			t.Fatal("stop not available after claim settled", err)
		}
		stopped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: reloaded.Version}))
		if stopped.Status != "stopped" || stopped.CanStop {
			t.Fatal("settled claim could not stop", stopped)
		}
	})
	t.Run("whole session", func(t *testing.T) {
		a := localTestApp(t)
		r := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{}, Receipts: []Receipt{}}
		r.ID, r.Campaign, r.CampaignID, r.Slot = "analysis-run", "Synthetic", "private-analysis", "analysis"
		r.Status, r.Reason, r.StopResume = "stopped", stopStoppedReason, "generate"
		data := RunData{Analysis: &wholeAnalysis{CueHash: "synthetic", Mandatory: 0, Batches: []analysisBatch{{Range: analysisCueRange{Start: 1, End: 1}}}}}
		setData(&r, data)
		if err := a.save(&r, "test", "stopped"); err != nil {
			t.Fatal(err)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if pub := a.publicRun(stored); pub.CanResume || !pub.ResumeBlocked {
			t.Fatal("unsafe partial whole-session checkpoint advertised resumable", pub.CanResume, pub.ResumeBlocked)
		}
		if w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "resume", ActionID: randomID(), Version: stored.Version}); w.Code != 409 {
			t.Fatal("unsafe partial whole-session checkpoint resumed", w.Code, w.Body.String())
		}
	})
}

func TestStopAcceptedAtReservationPreventsNextModelCall(t *testing.T) {
	calls := 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		calls++
		t.Error("model called after stop accepted at reservation")
		w.WriteHeader(500)
	}, 1)
	r.Status, r.Reason = "ready", "Ready"
	if err := a.save(&r, "test", "ready fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER stop_at_reservation AFTER INSERT ON events
		WHEN NEW.stage='evidence' AND NEW.detail LIKE 'Reading evidence cues%'
		BEGIN UPDATE runs SET body=json_set(CAST(body AS TEXT), '$.status', 'stopping', '$.reason', 'Stop requested; finishing current model operation') WHERE id=NEW.run; END`); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.markActiveLocked(r.ID, false)
	a.mu.Unlock()
	a.runWork(r.ID, "generate", Action{})
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || stored.Status != "stopped" || stored.StopUncertain || stored.Reason != stopStoppedReason || len(stored.Documents) != 0 {
		t.Fatal("reservation stop did not fail closed before model", calls, stored.Status, stored.Reason, stored.StopUncertain)
	}
	if pub := a.publicRun(stored); pub.CanStop || !pub.CanResume || pub.ResumeBlocked {
		t.Fatal("clean reservation stop capabilities wrong", pub)
	}
	var reservations, usage int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE run=? AND stage='evidence' AND detail LIKE 'Reading evidence cues%'`, r.ID).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE run=? AND stage='model usage'`, r.ID).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	if reservations != 1 || usage != 0 {
		t.Fatal("reservation checkpoint or model usage wrong", reservations, usage)
	}
}

func TestReservationStopPreservesInFlightResultAndResultCheckpointContinues(t *testing.T) {
	a := localTestApp(t)
	r := Run{Private: true, ModelRevision: "rev", Mapping: map[string]string{"Speaker": "1"}, Documents: []Document{{Kind: "full", Revision: 1, Text: "Original.", State: "accepted"}}, Receipts: []Receipt{}}
	r.ID, r.Campaign, r.CampaignID, r.Slot = "reserve-run", "Synthetic", "private-reserve", "reserve"
	r.Status, r.Reason = "running", "Working on generate"
	if err := a.save(&r, "test", "running"); err != nil {
		t.Fatal(err)
	}
	stopped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "stop", ActionID: randomID(), Version: r.Version}))
	if stopped.Status != "stopped" || !stopped.CanResume || stopped.ResumeBlocked {
		t.Fatal("idle stop did not settle resumable", stopped.Status, stopped.CanResume, stopped.ResumeBlocked)
	}
	worker := r
	worker.Documents = append([]Document(nil), r.Documents...)
	worker.Documents[0].Text, worker.Documents[0].State = "Saved candidate.", "in review"
	if err := a.reserveCheckpoint(&worker, "review", "full: candidate saved, review reserved"); !errors.Is(err, errRunStopped) {
		t.Fatal("reservation checkpoint did not return stop", err)
	}
	stored, err := a.load(r.ID)
	if err != nil || stored.Status != "stopped" || stored.Reason != stopStoppedReason || stored.Version <= stopped.Version || stored.StopUncertain {
		t.Fatal("reservation stop lost state or version", stored.Status, stored.Reason, stored.Version, stored.StopUncertain, err)
	}
	if d := findDoc(&stored, "full"); d == nil || d.Text != "Saved candidate." || d.State != "in review" {
		t.Fatal("in-flight candidate result was discarded", d)
	}
	worker = stored
	worker.Documents[0].Review = json.RawMessage(`{"verdict":"clean","findings":[]}`)
	if err := a.checkpoint(&worker, "review", "full: verdict saved"); err != nil {
		t.Fatal("post-stop result checkpoint failed", err)
	}
	final, err := a.load(r.ID)
	if err != nil || final.Status != "stopped" || final.Version <= stored.Version {
		t.Fatal("result checkpoint overwrote stopped state", final.Status, final.Version, stored.Version, err)
	}
	if d := findDoc(&final, "full"); d == nil || len(d.Review) == 0 {
		t.Fatal("result checkpoint discarded saved verdict", d)
	}
	var reservations, verdicts int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE run=? AND stage='review' AND detail LIKE '%review reserved'`, r.ID).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM events WHERE run=? AND stage='review' AND detail=?`, r.ID, "full: verdict saved").Scan(&verdicts); err != nil {
		t.Fatal(err)
	}
	if reservations != 1 || verdicts != 1 {
		t.Fatal("reservation/result checkpoints missing", reservations, verdicts)
	}
}
