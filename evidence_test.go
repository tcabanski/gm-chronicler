// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func evidenceTestRun(t *testing.T, handler http.HandlerFunc, count int) (*App, Run) {
	t.Helper()
	m := modelFixture(t, handler)
	m.MaxResponseBytes = 64 << 10
	dir := t.TempDir()
	pw, models := filepath.Join(dir, "pw"), filepath.Join(dir, "models.toml")
	b, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string][]byte{pw: []byte("synthetic-password-only"), models: b} {
		if err := os.WriteFile(path, text, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := openApp(Config{State: filepath.Join(dir, "state"), Vault: filepath.Join(dir, "vault"), Models: models, Operator: "operator", PasswordFile: pw, TestMode: true, ModelEndpoints: m.AllowedEndpoints, ModelCredentials: map[string]string{"CHRONICLER_TEST_KEY": m.Evidence.Endpoint}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	_, revision, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&source, "%d\n00:00:00,000 --> 00:00:01,000\nSpeaker: We leave. We’re taking the blue lantern.\n\n", i)
	}
	r := Run{ID: randomID(), CampaignID: "private", Slot: "one", Private: true, Mapping: map[string]string{"Speaker": "1"}, ModelRevision: revision, Status: "interrupted", Reason: legacyEvidenceInterruption, Source: SourceView{CueCount: count, Tracks: []TrackView{{Name: "Speaker", ID: "1"}}}}
	setData(&r, RunData{Format: ".srt", SourceHash: hash([]byte(source.String()))})
	if err := os.WriteFile(a.archivePath(r), []byte(source.String()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.save(&r, "test", "synthetic checkpoint"); err != nil {
		t.Fatal(err)
	}
	return a, r
}

func waitEvidenceWork(t *testing.T, a *App, id string) Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		active := a.active[id]
		a.mu.Unlock()
		if !active {
			r, err := a.load(id)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("work did not stop")
	return Run{}
}

func readEvidenceRequest(t *testing.T, r *http.Request) ([]SourceCue, string) {
	t.Helper()
	var in struct {
		Model    string
		Messages []struct{ Content string }
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Model != "evidence" || len(in.Messages) != 2 {
		t.Error("unexpected model request")
		return nil, ""
	}
	var cues []SourceCue
	if json.Unmarshal([]byte(in.Messages[1].Content), &cues) != nil {
		t.Error("invalid cues")
	}
	return cues, in.Messages[0].Content
}

func validEvidenceJSON(cues []SourceCue) string {
	e := Evidence{Coverage: []CueCoverage{}, Facts: []EvidenceFact{}}
	for _, c := range cues {
		e.Coverage = append(e.Coverage, CueCoverage{Cue: c.Number, Status: "no_event"})
	}
	b, _ := json.Marshal(e)
	return string(b)
}

func TestEvidenceRecoveryAndExplicitRetry(t *testing.T) {
	var calls atomic.Int32
	const rejected = `{"coverage":[{"cue":1,"status":"evidence"}],"facts":[{"fact":"PRIVATE_REJECTED","citations":[{"cue":1,"quote":"unsupported"}]}]}`
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		cues, prompt := readEvidenceRequest(t, req)
		n := calls.Add(1)
		if strings.Contains(prompt, "PRIVATE_REJECTED") {
			t.Error("rejected content fed back")
		}
		switch n {
		case 1:
			if len(cues) != 4 {
				t.Error("initial window")
			}
			modelResponse(w, rejected)
		case 2:
			if len(cues) != 4 || !strings.Contains(prompt, "missing cue 2") {
				t.Error("missing corrective diagnostic")
			}
			modelResponse(w, `{"coverage":`)
		case 3:
			if len(cues) != 2 || cues[0].Number != 1 {
				t.Error("first split")
			}
			modelResponse(w, validEvidenceJSON(cues))
		case 4:
			if len(cues) != 2 || cues[0].Number != 3 {
				t.Error("second split")
			}
			modelResponse(w, `{"coverage":[{"cue":3,"status":"evidence"},{"cue":4,"status":"no_event"}],"facts":[{"fact":"PRIVATE_REJECTED","citations":[{"cue":3,"quote":"unsupported"}]}]}`)
		case 5:
			if len(cues) != 2 || cues[0].Number != 3 {
				t.Error("retry changed failed window")
			}
			modelResponse(w, `{"coverage":[{"cue":3,"status":"evidence"},{"cue":4,"status":"no_event"}],"facts":[{"fact":"They take a lantern.","citations":[{"cue":3,"quote":"we're taking the blue lantern…"}]}]}`)
		default:
			t.Error("unexpected extra call")
			w.WriteHeader(500)
		}
	}, 4)
	r.Status, r.Reason = "ready", "mapped"
	if err := a.save(&r, "test", "ready"); err != nil {
		t.Fatal(err)
	}
	path := "/api/runs/" + r.ID + "/action"
	if w := localJSON(a, path, Action{Action: "generate", Version: r.Version, ActionID: "generate-evidence-1"}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	r = waitEvidenceWork(t, a, r.ID)
	if calls.Load() != 4 || r.Status != "interrupted" || !strings.Contains(r.Reason, "citation: empty or non-verbatim quote for cue 3") || len(r.Documents) != 0 {
		t.Fatal(calls.Load(), r.Status, r.Reason)
	}
	data, _ := runData(r)
	var prefix []Evidence
	if json.Unmarshal(data.Evidence, &prefix) != nil || len(prefix) != 1 || len(prefix[0].Coverage) != 2 {
		t.Fatal("lost valid prefix")
	}
	files, _ := filepath.Glob(filepath.Join(a.cfg.State, "evidence-rejected-*.txt"))
	if len(files) != 3 {
		t.Fatal("wrong rejected file count", len(files))
	}
	for _, file := range files {
		st, err := os.Stat(file)
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("artifact not private", err)
		}
	}
	snapshot := localRequest(a, "GET", "/api/snapshot", nil, "", "").Body.String()
	if !strings.Contains(snapshot, `"canRetryEvidence":true`) || strings.Contains(snapshot, "PRIVATE_REJECTED") || strings.Contains(snapshot, "evidenceRetryEnd") {
		t.Fatal("unsafe or ineligible snapshot")
	}
	action := Action{Action: "retry evidence", Version: r.Version, ActionID: "explicit-evidence-1"}
	if w := localJSON(a, path, action); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := localJSON(a, path, action); w.Code != 200 {
		t.Fatal("duplicate", w.Code)
	}
	stale := action
	stale.ActionID = "explicit-evidence-stale"
	if w := localJSON(a, path, stale); w.Code != 409 {
		t.Fatal("stale", w.Code)
	}
	r = waitEvidenceWork(t, a, r.ID)
	data, _ = runData(r)
	var saved []Evidence
	if json.Unmarshal(data.Evidence, &saved) != nil || len(saved) != 2 || validEvidenceJSON([]SourceCue{{Number: 1}, {Number: 2}}) != mustEvidenceJSON(saved[0]) {
		t.Fatal("prefix altered")
	}
	cues, err := a.cues(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, count, err := evidencePrefix(data, cues); err != nil || count != 4 || saved[1].Facts[0].Citations[0].Quote != "We’re taking the blue lantern" {
		t.Fatal("repaired checkpoint did not roundtrip", err)
	}
	if calls.Load() != 5 || r.Status != "ready" || len(r.Documents)+len(r.Receipts) != 0 {
		t.Fatal("retry continued work", calls.Load(), r.Status)
	}
	events, err := a.events(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	usage := 0
	for _, e := range events {
		if e.Stage == "model usage" {
			usage++
		}
		if strings.Contains(e.Detail, "PRIVATE_REJECTED") {
			t.Fatal("private event")
		}
	}
	if usage != 5 {
		t.Fatal("missing usage receipts", usage)
	}
}

func mustEvidenceJSON(e Evidence) string { b, _ := json.Marshal(e); return string(b) }

func TestLegacyEvidenceRetryGuards(t *testing.T) {
	var calls atomic.Int32
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		cues, _ := readEvidenceRequest(t, req)
		modelResponse(w, validEvidenceJSON(cues))
	}, 121)
	path := "/api/runs/" + r.ID + "/action"
	// 120-cue maximum: one authorized call must stop before the next cue.
	for _, action := range []string{"map", "generate", "release"} {
		if w := localJSON(a, path, Action{Action: action, Version: r.Version, ActionID: "blocked-" + action + "-1"}); w.Code != 409 {
			t.Fatal(action, w.Code)
		}
	}
	original := r
	for i, change := range []func(*Run){
		func(r *Run) { r.Reason = "Service stopped during work" },
		func(r *Run) { r.Approved = true },
		func(r *Run) { r.Attempt = 1 },
		func(r *Run) { r.Receipts = []Receipt{{Destination: "Scheduler claim", State: "intent"}} },
		func(r *Run) { r.Documents = []Document{{Kind: "full", State: "drafting"}} },
		func(r *Run) { r.Mapping = nil },
		func(r *Run) { r.ModelRevision = "missing" },
		func(r *Run) { d, _ := runData(*r); d.SourceHash = "wrong"; setData(r, d) },
		func(r *Run) {
			d, _ := runData(*r)
			d.Evidence = json.RawMessage(`[{"coverage":[{"cue":2,"status":"no_event"}],"facts":[]}]`)
			setData(r, d)
		},
	} {
		r = original
		change(&r)
		if err := a.save(&r, "test", "changed"); err != nil {
			t.Fatal(err)
		}
		if w := localJSON(a, path, Action{Action: "retry evidence", Version: r.Version, ActionID: fmt.Sprintf("blocked-retry-%d", i)}); w.Code != 409 {
			t.Fatal(i, w.Code)
		}
		original.Version = r.Version
	}
	r = original
	if err := a.save(&r, "test", "restored"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`CREATE TRIGGER fail_retry BEFORE INSERT ON actions BEGIN SELECT RAISE(ABORT,'synthetic'); END`); err != nil {
		t.Fatal(err)
	}
	action := Action{Action: "retry evidence", Version: r.Version, ActionID: "legacy-retry-1"}
	if w := localJSON(a, path, action); w.Code != 500 {
		t.Fatal("transaction rollback", w.Code)
	}
	if calls.Load() != 0 {
		t.Fatal("call before commit")
	}
	if _, err := a.db.Exec(`DROP TRIGGER fail_retry`); err != nil {
		t.Fatal(err)
	}
	if w := localJSON(a, path, action); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	r = waitEvidenceWork(t, a, r.ID)
	data, _ := runData(r)
	var ev []Evidence
	_ = json.Unmarshal(data.Evidence, &ev)
	if calls.Load() != 1 || r.Status != "ready" || len(ev) != 1 || len(ev[0].Coverage) != 120 || len(r.Documents) != 0 {
		t.Fatalf("legacy retry did not stop at first window: calls=%d status=%s reason=%s windows=%d", calls.Load(), r.Status, r.Reason, len(ev))
	}
}

func TestEvidenceProviderIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		name, id, model, wantID, wantModel string
	}{
		{"safe", "req_1x", "model-1.2-preview", "req_1x", "model-1.2-preview"},
		{"credential", "req-synthetic-secret", "synthetic-secret", "", ""},
		{"invalid characters", "req with spaces", "model\nprivate", "", ""},
		{"oversize", strings.Repeat("x", 257), "model-1.2-preview", "", "model-1.2-preview"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": tc.id, "model": tc.model, "choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": `{"coverage":`}}}})
			})
			_, receipt, err := m.Extract(context.Background(), []SourceCue{{Number: 1, Text: "test"}})
			if _, ok := err.(*rejectedEvidence); !ok {
				t.Fatal("expected local evidence rejection", err)
			}
			if receipt.RequestID != tc.wantID || receipt.EffectiveModel != tc.wantModel {
				t.Fatal("unexpected provider identifiers", receipt)
			}
		})
	}
}

func TestEscapedSecretSurrogatePair(t *testing.T) {
	if !escapedSecret(`{"bad":"synthetic\ud83d\udd11secret"}`, "synthetic🔑secret") {
		t.Fatal("escaped supplementary character not detected")
	}
}

func TestEvidenceUncertainAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name, finish, content, want string
		status                      int
	}{
		{"http", "", "PRIVATE_PROVIDER", "HTTP 401", 401},
		{"missing finish", "", "PRIVATE_PROVIDER", "finish reason: missing", 200},
		{"unknown finish", "PRIVATE_PROVIDER", "PRIVATE_PROVIDER", "finish reason: unknown", 200},
		{"empty", "stop", "", "missing content", 200},
		{"escaped secret", "stop", `{"bad":"synthetic\u002dsecret"}`, "unsafe model output", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "PRIVATE_PROVIDER", "model": "PRIVATE_PROVIDER", "choices": []any{map[string]any{"finish_reason": tc.finish, "message": map[string]string{"content": tc.content}}}})
			}, 2)
			r.Status = "ready"
			if err := a.save(&r, "test", "ready"); err != nil {
				t.Fatal(err)
			}
			if w := localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "generate", Version: r.Version, ActionID: "uncertain-generate"}); w.Code != 200 {
				t.Fatal(w.Code)
			}
			r = waitEvidenceWork(t, a, r.ID)
			if calls.Load() != 1 || !strings.Contains(r.Reason, tc.want) || r.Status != "interrupted" || a.publicRun(r).CanRetryEvidence {
				t.Fatal(calls.Load(), r.Reason)
			}
			files, _ := filepath.Glob(filepath.Join(a.cfg.State, "evidence-rejected-*.txt"))
			if len(files) != 0 {
				t.Fatal("unsafe artifact")
			}
			events, _ := a.events(0, 100)
			for _, e := range events {
				if strings.Contains(e.Detail, "PRIVATE_PROVIDER") || strings.Contains(e.Detail, "synthetic-secret") {
					t.Fatal("unsafe event")
				}
			}
		})
	}
}
