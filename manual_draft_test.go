// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"os"
	"path/filepath"
	"testing"
)

func subtitleMapping(r Run) map[string]string {
	mapping := map[string]string{}
	for _, track := range r.Source.Tracks {
		mapping[track.Name] = track.ID
	}
	return mapping
}

func TestManualImportAutoDraftStaysLocalAndRespectsLegacyIntent(t *testing.T) {
	plainFields := map[string]string{"campaign": "Synthetic table", "date": "2026-06-01", "number": "1"}

	t.Run("plain private mapping resumes once", func(t *testing.T) {
		a := localTestApp(t)
		source := []byte(fixtureSRT)
		r := localResult[Run](t, localUpload(t, a, plainFields, source))
		if r.Status != "held" || len(r.Mapping) != 0 {
			t.Fatal("plain import did not wait for mapping", r)
		}
		a.mu.Lock()
		busy := a.active[r.ID]
		a.mu.Unlock()
		if busy {
			t.Fatal("held plain import started work")
		}
		r = localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "map", ActionID: randomID(), Version: r.Version, Mapping: subtitleMapping(r)}))
		if r.Status != "running" {
			t.Fatal("valid mapping did not start drafting", r.Status, r.Reason)
		}
		stored := waitManualWork(t, a, r.ID)
		if !stored.Private || stored.Standalone || stored.Approved || stored.Attempt != 0 || len(stored.Receipts) != 0 || findDoc(&stored, "full") == nil {
			t.Fatal("private auto draft changed authority or did not draft", stored.Status, stored.Reason, stored.Receipts)
		}
		version := stored.Version
		if w := localUpload(t, a, plainFields, source); w.Code != 409 {
			t.Fatal("duplicate private import accepted", w.Code, w.Body.String())
		}
		again, err := a.load(r.ID)
		if err != nil || again.Version != version || again.Status == "running" {
			t.Fatal("duplicate import changed or restarted work", again.Status, again.Version, err)
		}
		a.mu.Lock()
		busy = a.active[r.ID]
		a.mu.Unlock()
		if busy {
			t.Fatal("duplicate import started another worker")
		}
	})

	t.Run("standalone mapping drafts without publication", func(t *testing.T) {
		a := localTestApp(t)
		a.cfg.Automation, a.cfg.AutoPublish = true, true
		c := localResult[Campaign](t, localJSON(a, "/api/campaigns", sampleCampaign()))
		a.cfg.AutoCampaigns = []string{c.ID}
		base := filepath.Join(a.cfg.Vault, "RPG", "Campaigns", c.ObsidianFolder)
		if err := os.MkdirAll(base, 0700); err != nil {
			t.Fatal(err)
		}
		fields := map[string]string{"standaloneId": c.ID, "standaloneRevision": "1", "date": "2026-06-01", "number": "1"}
		r := localResult[Run](t, localUpload(t, a, fields, []byte(fixtureSRT)))
		if !r.Standalone || r.Private || r.Status != "held" {
			t.Fatal("standalone import did not wait for mapping", r)
		}
		r = localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "map", ActionID: randomID(), Version: r.Version, Mapping: subtitleMapping(r)}))
		if r.Status != "running" {
			t.Fatal("standalone mapping did not start drafting", r.Status, r.Reason)
		}
		stored := waitManualWork(t, a, r.ID)
		if !stored.Standalone || stored.Private || stored.Approved || stored.Attempt != 0 || len(stored.Receipts) != 0 || findDoc(&stored, "full") == nil {
			t.Fatal("standalone auto draft published or did not draft", stored.Status, stored.Reason, stored.Receipts)
		}
		if _, err := os.Stat(filepath.Join(base, "Session 1")); !os.IsNotExist(err) {
			t.Fatal("standalone auto draft wrote the vault", err)
		}
	})

	t.Run("legacy mapping remains explicit generate", func(t *testing.T) {
		a := localTestApp(t)
		r := localResult[Run](t, localUpload(t, a, plainFields, []byte(fixtureSRT)))
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := runData(stored)
		if err != nil {
			t.Fatal(err)
		}
		data.AutoDraft = false
		setData(&stored, data)
		if err := a.save(&stored, "test", "legacy import intent"); err != nil {
			t.Fatal(err)
		}
		mapped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "map", ActionID: randomID(), Version: stored.Version, Mapping: subtitleMapping(r)}))
		if mapped.Status != "ready" {
			t.Fatal("legacy mapping changed workflow", mapped.Status, mapped.Reason)
		}
		a.mu.Lock()
		busy := a.active[r.ID]
		a.mu.Unlock()
		if busy {
			t.Fatal("legacy mapping started drafting")
		}
		generated := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "generate", ActionID: randomID(), Version: mapped.Version}))
		if generated.Status != "running" {
			t.Fatal("legacy explicit generate did not start", generated.Status, generated.Reason)
		}
		done := waitManualWork(t, a, r.ID)
		if findDoc(&done, "full") == nil {
			t.Fatal("legacy explicit generate did not draft")
		}
	})

	t.Run("test mode allows private auto draft and blocks non-private", func(t *testing.T) {
		a := localTestApp(t)
		a.cfg.TestMode = true
		r := localResult[Run](t, localUpload(t, a, plainFields, []byte(fixtureSRT)))
		mapped := localResult[Run](t, localJSON(a, "/api/runs/"+r.ID+"/action", Action{Action: "map", ActionID: randomID(), Version: r.Version, Mapping: subtitleMapping(r)}))
		if mapped.Status != "running" {
			t.Fatal("private test-mode mapping did not auto start drafting", mapped.Status, mapped.Reason)
		}
		stored := waitManualWork(t, a, r.ID)
		if !stored.Private || stored.Approved || len(stored.Receipts) != 0 || findDoc(&stored, "full") == nil {
			t.Fatal("private test-mode auto draft did not stay local and draft", stored.Status, stored.Reason, stored.Receipts)
		}
		nonPrivate := Run{Standalone: true}
		setData(&nonPrivate, RunData{AutoDraft: true})
		if a.manualDraftEnabled(nonPrivate) {
			t.Fatal("test mode auto started non-private drafting")
		}
		private := Run{Private: true}
		setData(&private, RunData{AutoDraft: true})
		if !a.manualDraftEnabled(private) {
			t.Fatal("test mode blocked private auto draft")
		}
		a.cfg.TestMode = false
		if !a.manualDraftEnabled(nonPrivate) {
			t.Fatal("normal mode blocked standalone auto draft")
		}
	})

	t.Run("linked private accepted mapping drafts once", func(t *testing.T) {
		a, m := manualLinkedTestApp(t, true)
		source := manualLinkedArchive(t, fixtureInfo, normalManualSRT)
		fields := map[string]string{"linkedId": "campaign-1", "linkedSlot": "slot", "privateTest": "true"}
		r := localResult[Run](t, localUpload(t, a, fields, source))
		if !r.Private || r.Status != "running" {
			t.Fatal("linked private mapped import did not start drafting", r.Status, r.Reason)
		}
		stored := waitManualWork(t, a, r.ID)
		if stored.Status == "running" || stored.Approved || stored.Attempt != 0 || len(stored.Receipts) != 0 || findDoc(&stored, "full") == nil {
			t.Fatal("linked private auto draft escaped isolation", stored.Status, stored.Reason, stored.Receipts)
		}
		version := stored.Version
		if w := localUpload(t, a, fields, source); w.Code != 409 {
			t.Fatal("duplicate linked private import accepted", w.Code, w.Body.String())
		}
		again, err := a.load(r.ID)
		if err != nil || again.Version != version || again.Status == "running" {
			t.Fatal("duplicate linked private import restarted work", again.Status, again.Version, err)
		}
		if claims, results := m.counts(); claims != 0 || results != 0 {
			t.Fatal("linked private auto draft wrote scheduler", claims, results)
		}
	})
}
