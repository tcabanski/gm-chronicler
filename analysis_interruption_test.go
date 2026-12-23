// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestWholeFinishedColdResume(t *testing.T) {
	calls := 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		calls++
		if calls == 1 {
			modelResponse(w, `{"facts":[{"fact":"The party leaves.","citations":[{"cue":1,"quote":"We leave."}]}],"recap":[],"queries":[],"memory":[]}`)
		} else {
			modelResponse(w, cleanVerification)
		}
	}, 4)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier := m.Reviewer
	m.Verifier = &verifier
	encoded, err := toml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	r.ModelRevision = hash(encoded)
	if _, err := a.db.Exec(`INSERT INTO model_versions VALUES(?,?,?)`, r.ModelRevision, encoded, stamp()); err != nil {
		t.Fatal(err)
	}
	cues, err := a.cues(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Status = "ready"
	if err = a.wholeSession(&r, m, &data, cues); err != nil {
		t.Fatal(err)
	}
	a.close()
	reopened, err := openApp(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	stored, err := reopened.load(r.ID)
	if err != nil || stored.Status != "ready" || calls != 2 {
		t.Fatalf("completed analysis not resumable: %v %s %d", err, stored.Status, calls)
	}
}

func TestWholeEmptyLedgerHeld(t *testing.T) {
	calls := 0
	a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
		calls++
		if calls == 1 {
			modelResponse(w, `{"facts":[],"recap":[],"queries":[],"memory":[]}`)
		} else {
			modelResponse(w, cleanVerification)
		}
	}, 100)
	m, err := a.pinnedModels(r)
	if err != nil {
		t.Fatal(err)
	}
	verifier := m.Reviewer
	m.Verifier = &verifier
	cues, err := a.cues(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := runData(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Status = "ready"
	if err = a.wholeSession(&r, m, &data, cues); err == nil || !strings.Contains(err.Error(), "Empty verified ledger") || data.Analysis.Complete || calls != 2 {
		t.Fatal("empty ledger progressed", err, calls)
	}
}

func TestWholeInterruptedSpend(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply func(http.ResponseWriter)
	}{
		{"uncertain", func(w http.ResponseWriter) { http.Error(w, "SYNTHETIC_PROVIDER_DETAIL", http.StatusServiceUnavailable) }},
		{"credential", func(w http.ResponseWriter) { modelResponse(w, `{"private":"synthetic-secret"}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			a, r := evidenceTestRun(t, func(w http.ResponseWriter, req *http.Request) {
				calls++
				if calls == 1 {
					modelResponse(w, `{"facts":[],"recap":[],"queries":["lantern"],"memory":[]}`)
					return
				}
				tc.reply(w)
			}, 4)
			m, err := a.pinnedModels(r)
			if err != nil {
				t.Fatal(err)
			}
			verifier := m.Reviewer
			verifier.Model = "independent-verifier"
			m.Verifier = &verifier
			cues, err := a.cues(r)
			if err != nil {
				t.Fatal(err)
			}
			data, err := runData(r)
			if err != nil {
				t.Fatal(err)
			}
			r.Status = "ready"
			err = a.wholeSession(&r, m, &data, cues)
			if err == nil || r.Status != "interrupted" || calls != 2 || strings.Contains(err.Error(), "SYNTHETIC_PROVIDER_DETAIL") || strings.Contains(err.Error(), "synthetic-secret") {
				t.Fatalf("unsafe interruption: %v, %d", err, calls)
			}
			stored, err := a.load(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			frozen, err := runData(stored)
			if err != nil || frozen.Analysis == nil || frozen.Analysis.Complete || len(frozen.Analysis.Batches) != 1 || len(frozen.Memory) != 0 || len(frozen.Evidence) > 0 && string(frozen.Evidence) != "null" {
				t.Fatalf("unsafe state saved: %v", err)
			}
			stored.Status = "ready" // even an accidental status reset cannot replay a reserved request
			if err = a.wholeSession(&stored, m, &frozen, cues); err == nil || calls != 2 {
				t.Fatal("interrupted analysis was replayed")
			}
		})
	}
}
