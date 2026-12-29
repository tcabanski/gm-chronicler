// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func TestConfirmedMappingPersistenceAndExactReuse(t *testing.T) {
	a := publicationTestApp(t)
	a.cfg.TestMode = false
	a.cfg.State = t.TempDir()
	if _, err := a.db.Exec(`CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT); CREATE TABLE actions(id TEXT PRIMARY KEY,run TEXT,body_hash TEXT)`); err != nil {
		t.Fatal(err)
	}
	src := makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "conversation.srt": fixtureSRT})
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	r := Run{ID: "r", CampaignID: "c", Status: "held"}
	setData(&r, RunData{SourceHash: hash(b), Cast: []CastMember{{DiscordID: "333", IsGM: true}, {DiscordID: "444"}}})
	if err = os.WriteFile(a.archivePath(r), b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.save(&r, "admission", "synthetic"); err != nil {
		t.Fatal(err)
	}
	in := Action{Action: "map", ActionID: "synthetic-action-01", Version: r.Version, Mapping: map[string]string{"Alice": "333", "Bobby": "444"}}
	body, _ := json.Marshal(in)
	req := httptest.NewRequest("POST", "/api/runs/r/action", bytes.NewReader(body))
	req.SetPathValue("id", "r")
	w := httptest.NewRecorder()
	a.actionHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var raw string
	if err = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("c")).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var confirmed map[string]Identity
	if err = json.Unmarshal([]byte(raw), &confirmed); err != nil {
		t.Fatal(err)
	}
	if confirmed["Bobby"] != (Identity{Name: "bob#0", ID: "444"}) {
		t.Fatal("exact explicit track not persisted", confirmed)
	}
	if err = a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("other")).Scan(&raw); err == nil {
		t.Fatal("confirmation leaked to another campaign")
	}
	s, err := LoadSource(src)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := reuseMapping(r, s, confirmed); err != nil || m["Bobby"] != "444" {
		t.Fatal(m, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Source)
	}{
		{"unknown label", func(s *Source) { s.Cues[1].Speaker = "Unknown" }},
		{"unlabeled", func(s *Source) { s.Cues[1].Speaker = "" }},
		{"changed track name", func(s *Source) { s.Info.Tracks[1].Name = "new#0" }},
		{"changed user", func(s *Source) { s.Info.Tracks[1].ID = "555" }},
		{"duplicate user", func(s *Source) { s.Info.Tracks[1].ID = s.Info.Tracks[0].ID }},
		{"duplicate name", func(s *Source) { s.Info.Tracks[1].Name = s.Info.Tracks[0].Name }},
		{"extra track", func(s *Source) { s.Info.Tracks = append(s.Info.Tracks, Identity{Name: "guest", ID: "666"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed, err := LoadSource(src)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(&changed)
			if _, err := reuseMapping(r, changed, confirmed); err == nil {
				t.Fatal("ambiguous or changed recording silently mapped")
			}
		})
	}
	if _, err := validateSourceMapping(r, s, map[string]string{"Alice": "333", "not Bobby": "444"}); err == nil {
		t.Fatal("implicit name lookup accepted")
	}
	tx, err := a.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := rememberMapping(tx, "c", map[string]Identity{"Alice": confirmed["Alice"], "New": {Name: "new", ID: "555"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey("c")).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var merged map[string]Identity
	if err := json.Unmarshal([]byte(raw), &merged); err != nil || len(merged) != 3 || merged["Bobby"] != confirmed["Bobby"] {
		t.Fatal("absent speaker confirmation lost", merged, err)
	}
}

func TestResolveSchedulerMappingAttendance(t *testing.T) {
	r := Run{Private: true}
	data := RunData{LinkedCampaignID: "c", Cast: []CastMember{
		{DiscordID: "1", IsGM: true}, {DiscordID: "2"}, {DiscordID: "3"}, {DiscordID: "4"}, {DiscordID: "5"}, {DiscordID: "6", Retired: true},
	}}
	setData(&r, data)
	saved := map[string]Identity{"Narrator": {Name: "gm#0", ID: "1"}, "Absent": {Name: "absent", ID: "5"}}
	base := Source{Info: CraigInfo{Tracks: []Identity{{Name: "gm#0", ID: "1"}, {Name: "player123#0", ID: "2"}, {Name: "agent7", ID: "3"}}}, Cues: []Cue{{Speaker: "Narrator"}, {Speaker: "PLAYER"}, {Speaker: "Agent7#0"}}}
	if m, err := reuseMapping(r, base, saved); err != nil || m["Narrator"] != "1" || m["PLAYER"] != "2" || m["Agent7#0"] != "3" {
		t.Fatal(m, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Source)
	}{
		{"digit in label", func(s *Source) { s.Cues[1].Speaker = "player1" }},
		{"numeric stem", func(s *Source) { s.Info.Tracks[1].Name = "1234"; s.Cues[1].Speaker = "123" }},
		{"non-ASCII numeric stem", func(s *Source) { s.Info.Tracks[1].Name = "１２34"; s.Cues[1].Speaker = "１２" }},
		{"ambiguous stripped handles", func(s *Source) { s.Info.Tracks[2].Name = "player456" }},
		{"unsupported second label", func(s *Source) { s.Info.Tracks[2].Name = "player" }},
		{"saved name changed", func(s *Source) { s.Info.Tracks[0].Name = "Narrator" }},
		{"saved ID changed", func(s *Source) { s.Info.Tracks[0].ID = "4" }},
		{"retired", func(s *Source) { s.Info.Tracks[1].ID = "6" }},
		{"unverified", func(s *Source) { s.Info.Tracks[1].ID = "9" }},
		{"nonnumeric ID", func(s *Source) { s.Info.Tracks[1].ID = "player" }},
		{"duplicate assignment", func(s *Source) { s.Cues = append(s.Cues, Cue{Speaker: "player123"}) }},
		{"silent track cannot count toward majority", func(s *Source) { s.Cues = s.Cues[:2] }},
		{"no majority", func(s *Source) { s.Cues = s.Cues[:2]; s.Info.Tracks = s.Info.Tracks[:2] }},
		{"no GM", func(s *Source) { s.Cues[0].Speaker = "other"; s.Info.Tracks[0] = Identity{Name: "other", ID: "4"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			s.Cues = append([]Cue(nil), base.Cues...)
			s.Info.Tracks = append([]Identity(nil), base.Info.Tracks...)
			tc.change(&s)
			if m, err := reuseMapping(r, s, saved); err == nil {
				t.Fatal("unsafe mapping", m)
			}
		})
	}
	// Returning attendees can change the recorded set without erasing aliases.
	base.Info.Tracks[1] = saved["Absent"]
	base.Cues[1].Speaker = "Absent"
	if m, err := reuseMapping(r, base, saved); err != nil || m["Absent"] != "5" {
		t.Fatal(m, err)
	}
}

func TestSilentRosterTrackAndMatchPriority(t *testing.T) {
	r := Run{}
	setData(&r, RunData{Cast: []CastMember{{DiscordID: "1", IsGM: true}, {DiscordID: "2"}, {DiscordID: "3"}, {DiscordID: "4"}, {DiscordID: "5", Retired: true}}})
	for _, tc := range []struct {
		name                   string
		mira, numbered, silent Identity
		saved                  map[string]Identity
		want                   string
		invalidTracks          bool
	}{
		{name: "exact before shortened", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "4"}, want: "2"},
		{name: "shortened after exact", mira: Identity{"mira11#0", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "4"}, want: "2"},
		{name: "exact before silent shortened", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"mira33", "4"}, want: "2"},
		{name: "saved before exact", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "4"}, saved: map[string]Identity{"Mira": {"quiet", "4"}}, want: "4"},
		{name: "ambiguous remaining", mira: Identity{"mira11", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"mira33", "4"}},
		{name: "conflicting confirmed", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "4"}, saved: map[string]Identity{"Mira": {"mira22#0", "3"}}},
		{name: "unknown silent", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "9"}, invalidTracks: true},
		{name: "retired silent", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "5"}, invalidTracks: true},
		{name: "duplicate silent ID", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"quiet", "2"}, invalidTracks: true},
		{name: "duplicate silent name", mira: Identity{"mira", "2"}, numbered: Identity{"mira22#0", "3"}, silent: Identity{"MIRA#0", "4"}, invalidTracks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Source{Info: CraigInfo{Tracks: []Identity{{"gm", "1"}, tc.silent, tc.numbered, tc.mira}}, Cues: []Cue{{Speaker: "Mira"}, {Speaker: "Mira22"}, {Speaker: "GM"}}}
			m, err := reuseMapping(r, s, tc.saved)
			if tc.want == "" {
				if err == nil {
					t.Fatal("unsafe inference", m)
				}
			} else if err != nil || m["Mira"] != tc.want || m["Mira22"] != "3" || m["GM"] != "1" {
				t.Fatal(m, err)
			}
			// Manual corrections may resolve label ambiguity, but not invalid tracks.
			if _, err := validateSourceMapping(r, s, map[string]string{"Mira": "2", "Mira22": "3", "GM": "1"}); (err != nil) != tc.invalidTracks {
				t.Fatal("manual validation", err)
			}
		})
	}
}

func TestFrozenAutomaticPolicy(t *testing.T) {
	r := Run{}
	settings := json.RawMessage(`{"mode":"full","notesDelivery":true}`)
	rules := json.RawMessage(`[{"id":"rule","duration":120,"pattern":"weekly","ordinal":null}]`)
	data := RunData{Settings: CampaignSettings{Mode: "full", NotesDelivery: true}, WorkflowSettings: settings, Rules: rules}
	setData(&r, data)
	if !frozenAutomaticPolicy(r, SchedulerWorkflow{Settings: settings, Rules: rules}) {
		t.Fatal("unchanged known policy held")
	}
	if frozenAutomaticPolicy(r, SchedulerWorkflow{Settings: settings, Rules: json.RawMessage(`[]`)}) {
		t.Fatal("changed recurrence policy accepted")
	}
	data.WorkflowSettings = json.RawMessage(`{"mode":"full","notesDelivery":true,"approvalRequired":true}`)
	if automaticPolicy(data) {
		t.Fatal("unknown approval policy interpreted as permission")
	}
	data.WorkflowSettings = settings
	data.Rules = json.RawMessage(`[{"manualApproval":true}]`)
	if automaticPolicy(data) {
		t.Fatal("unknown rule interpreted as permission")
	}
}

func TestUnattendedOptInAndCleanEdition(t *testing.T) {
	r := Run{CampaignID: "c"}
	a := &App{}
	if a.automaticEnabled(r) {
		t.Fatal("auto enabled by default")
	}
	a.cfg.Automation = true
	if a.automaticEnabled(r) {
		t.Fatal("nightly scheduling alone enabled editorial auto")
	}
	a.cfg.AutoCampaigns = []string{"c"}
	if !a.automaticEnabled(r) || a.cfg.AutoPublish {
		t.Fatal("campaign opt-in should not imply auto publication")
	}
	for _, other := range []Run{{CampaignID: "different"}, {CampaignID: "c", Private: true}, {CampaignID: "c", OperatorAssisted: true}} {
		if a.automaticEnabled(other) {
			t.Fatal("unattended ineligible run", other)
		}
	}
	a.cfg.TestMode = true
	if a.automaticEnabled(r) {
		t.Fatal("test mode unattended work")
	}
	for _, k := range []string{"full", "snarky", "limerick", "campaign so far", "teaser"} {
		r.Documents = append(r.Documents, Document{Kind: k, State: "accepted", Review: json.RawMessage(`{"verdict":"clean","findings":[]}`)})
	}
	findDoc(&r, "teaser").Text = "Synthetic title\n\nSynthetic teaser"
	if !cleanEdition(r) {
		t.Fatal("legacy clean edition without dramatic not accepted")
	}
	setData(&r, RunData{Dramatic: true})
	if cleanEdition(r) {
		t.Fatal("edition with dramatic enabled accepted without dramatic review")
	}
	r.Documents = append(r.Documents, Document{Kind: "dramatic", State: "accepted", Review: json.RawMessage(`{"verdict":"clean","findings":[]}`)})
	if !cleanEdition(r) {
		t.Fatal("clean edition with dramatic not accepted")
	}
	dramatic := findDoc(&r, "dramatic")
	for _, state := range []string{"held", "accepted with warnings", "omitted", "drafting"} {
		dramatic.State = state
		if cleanEdition(r) {
			t.Fatal("unclean dramatic state accepted", state)
		}
	}
	dramatic.State = "accepted"
	d := &r.Documents[1]
	const suggestion = `{"verdict":"suggestion","findings":[{"severity":"suggestion","code":"style","description":"Optional wording","verified":true,"citations":[]}]}`
	d.Text = "Candidate"
	d.Findings = []string{"suggestion / style: Optional wording"}
	d.Review = json.RawMessage(suggestion)
	if !cleanEdition(r) {
		t.Fatal("advisory finding blocked clean edition")
	}
	for _, invalid := range []string{
		strings.Replace(suggestion, `"verified":true`, `"verified":false`, 1),
		strings.Replace(suggestion, `"code":"style"`, `"code":"privacy"`, 1),
		strings.Replace(suggestion, `"citations":[]`, `"citations":[{"cue":1,"quote":"A cue"}]`, 1),
		strings.ReplaceAll(suggestion, `"suggestion"`, `"minor"`),
		strings.Replace(suggestion, `"verdict":"suggestion"`, `"verdict":"clean","verdict":"suggestion"`, 1),
	} {
		d.Review = json.RawMessage(invalid)
		if cleanEdition(r) {
			t.Fatal("invalid advisory edition accepted", invalid)
		}
	}
	d.Review = json.RawMessage(suggestion)
	d.Findings = append(d.Findings, "Mechanical check: invalid form")
	if cleanEdition(r) {
		t.Fatal("extra finding ignored")
	}
	d.Findings = []string{"Mechanical check: invalid form"}
	if cleanEdition(r) {
		t.Fatal("unmatched finding ignored")
	}
	d.Findings = nil
	d.Review = json.RawMessage(`{"verdict":"clean"}`)
	if cleanEdition(r) {
		t.Fatal("malformed review accepted")
	}
	r.Documents = r.Documents[:4]
	if cleanEdition(r) {
		t.Fatal("missing document accepted")
	}
}

func TestAutomaticLiveEdition(t *testing.T) {
	t.Run("drive", func(t *testing.T) { testAutomaticLiveEdition(t, false) })
	t.Run("local inbox", func(t *testing.T) { testAutomaticLiveEdition(t, true) })
}

func testAutomaticLiveEdition(t *testing.T, local bool) {
	models := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			Model    string
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		if compressionNoop(t, w, in.Messages[0].Content, in.Messages[1].Content) || fixtureSelectLimerick(w, in.Messages[0].Content) {
			return
		}
		switch in.Model {
		case "evidence":
			modelResponse(w, `{"coverage":[{"cue":1,"status":"evidence"},{"cue":2,"status":"no_event"},{"cue":3,"status":"no_event"}],"facts":[{"fact":"Someone says hello.","citations":[{"cue":1,"quote":"Hello."}]}]}`)
		case "writer":
			var d DocumentInput
			if err := json.Unmarshal([]byte(in.Messages[1].Content), &d); err != nil {
				t.Error(err)
				return
			}
			switch {
			case d.Style == "limerick":
				if len(d.Stanzas) > 0 {
					modelResponse(w, `{"edits":[]}`)
				} else {
					modelResponse(w, "One\nTwo\nThree\nFour\nFive")
				}
			case d.Kind == "teaser":
				modelResponse(w, "A greeting\n\nA synthetic tale.")
			default:
				modelResponse(w, "The party exchanged greetings.")
			}
		case "reviewer":
			modelResponse(w, `{"verdict":"clean","findings":[]}`)
		default:
			t.Error("unexpected model")
		}
	})
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	modelBytes, err := toml.Marshal(models)
	if err != nil {
		t.Fatal(err)
	}
	settings := CampaignSettings{Mode: "full", ObsidianFolder: "Synthetic", GuildID: "111", RecordingChannelID: "222"}
	cast := []CastMember{{DiscordID: "333", IsGM: true, CharacterName: "GM"}, {DiscordID: "444", CharacterName: "PC"}, {DiscordID: "555", CharacterName: "Silent PC"}}
	settingsRaw, _ := json.Marshal(settings)
	castRaw, _ := json.Marshal(cast)
	rules := json.RawMessage(`[]`)
	wf := SchedulerWorkflow{Status: "active", Settings: settingsRaw, Cast: castRaw, Rules: rules}
	one := 1
	slot := SchedulerSession{ID: "slot", Number: &one, StartsAt: "2026-06-01T20:00:00Z", Duration: 60, Processing: SchedulerProcessing{Status: "pending"}}
	var mu sync.Mutex
	claims, results := 0, 0
	scheduler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v1/campaigns":
			json.NewEncoder(w).Encode([]SchedulerCampaign{{ID: "c", Name: "Synthetic", Status: "active"}})
		case "GET /api/v1/campaigns/c/workflow":
			json.NewEncoder(w).Encode(wf)
		case "GET /api/v1/campaigns/c/sessions":
			json.NewEncoder(w).Encode(map[string]any{"rows": []SchedulerSession{slot}, "more": false})
		case "POST /api/v1/campaigns/c/sessions/slot/processing/start":
			claims++
			slot.Processing = SchedulerProcessing{Status: "processing", Attempts: 1}
			json.NewEncoder(w).Encode(SchedulerStart{ID: "slot", CampaignID: "c", Number: &one, ProcessStatus: "processing", Attempts: 1})
		case "PUT /api/v1/campaigns/c/sessions/slot/processing/result":
			results++
			var result SchedulerResult
			if err := json.NewDecoder(req.Body).Decode(&result); err != nil || result.Attempt != 1 || result.Status != "succeeded" {
				t.Error("bad result", err, result)
			}
			slot.Processing = SchedulerProcessing{Status: result.Status, Attempts: result.Attempt, Reason: result.Reason}
			w.WriteHeader(204)
		case "PUT /api/v1/campaigns/c/sessions/slot/processing/progress":
			w.WriteHeader(204)
		default:
			t.Error("unexpected scheduler request", req.Method, req.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer scheduler.Close()
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0700); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(dir, "inbox")
	if local {
		if err := os.Mkdir(inbox, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := testAuthConfig(t, dir, Config{State: filepath.Join(dir, "state"), Vault: vault, Models: write("models.toml", modelBytes), Automation: true, AutoCampaigns: []string{"c"}, AutoPublish: true, FirstManagedDate: "2026-01-01", SchedulerURL: scheduler.URL + "/api/v1", SchedulerTokenFile: write("scheduler", []byte("synthetic")), ModelEndpoints: models.AllowedEndpoints, ModelCredentials: map[string]string{"CHRONICLER_TEST_KEY": models.Writer.Endpoint}})
	if local {
		cfg.LocalInbox, cfg.LocalCampaigns = inbox, []string{"c"}
	} else {
		cfg.DriveFolder = "folder"
	}
	a, err := openApp(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	info := strings.NewReplacer("alice#0", "mira", "bob#0", "mira22#0").Replace(fixtureInfo) + "\tquiet (555)\n"
	srt := strings.NewReplacer("Alice", "Mira", "Bobby", "Mira22").Replace(fixtureSRT)
	archive := makeSourceArchive(t, map[string]string{"info.txt": info, "source.srt": srt})
	b, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	var originalPath string
	var originalInfo os.FileInfo
	if local {
		originalPath = filepath.Join(inbox, "source.zip")
		if err := os.WriteFile(originalPath, b, 0600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-10 * time.Minute)
		if err := os.Chtimes(originalPath, old, old); err != nil {
			t.Fatal(err)
		}
		if originalInfo, err = os.Stat(originalPath); err != nil {
			t.Fatal(err)
		}
	}
	var drive *DriveClient
	if !local {
		driveServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/files":
				json.NewEncoder(w).Encode(map[string]any{"files": []DriveFile{{ID: "synthetic", Name: "source.zip", HeadRevisionID: "rev", Parents: []string{"folder"}, SHA256Checksum: hash(b), Size: strconv.Itoa(len(b)), ModifiedTime: "2026-06-01T22:00:00Z"}}})
			case "/files/synthetic/revisions/rev":
				w.Write(b)
			default:
				t.Error("unexpected Drive request", req.URL.Path)
				w.WriteHeader(404)
			}
		}))
		defer driveServer.Close()
		drive, err = NewDriveClient(driveServer.URL, "synthetic")
		if err != nil {
			t.Fatal(err)
		}
	}
	sc, err := NewSchedulerClient(scheduler.URL+"/api/v1", "synthetic", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.scanSources(context.Background(), sc, drive); err != nil {
		t.Fatal(err)
	}
	runs, err := a.runs()
	if err != nil || len(runs) != 1 {
		t.Fatal("scan failed to admit run", runs, err)
	}
	r := runs[0]
	if len(r.Mapping) != 2 || r.Mapping["Mira"] != "333" || r.Mapping["Mira22"] != "444" {
		t.Fatal("first recording not matched", r.Mapping, r.Reason)
	}
	var count int
	if err := a.db.QueryRow(`SELECT count(*) FROM settings WHERE key=?`, mappingKey("c")).Scan(&count); err != nil || count != 0 {
		t.Fatal("inferred mapping persisted", count, err)
	}
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		busy := a.active[r.ID]
		a.mu.Unlock()
		if !busy {
			break
		}
		select {
		case <-deadline:
			t.Fatal("automatic work did not finish")
		case <-ticker.C:
		}
	}
	stored, err := a.load(r.ID)
	if err != nil || stored.Status != "completed" || !stored.Approved || stored.OperatorAssisted || !cleanEdition(stored) || receiptState(stored, schedulerResultDestination) != "verified" {
		t.Fatal("automatic work not completed", stored.Status, stored.Reason, err)
	}
	data, err := runData(stored)
	if d := findDoc(&stored, "dramatic"); err != nil || !data.Dramatic || d == nil || d.State != "accepted" {
		t.Fatal("managed automatic edition missing accepted dramatic recap", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if claims != 1 || results != 1 {
		t.Fatal("unexpected scheduler side effects", claims, results)
	}
	if _, err := os.Stat(filepath.Join(vault, "RPG", "Campaigns", "Synthetic", "Session 1", "Full.md")); err != nil {
		t.Fatal(err)
	}
	if local {
		data, err := runData(stored)
		if err != nil || !data.LocalInbox || data.DriveID != "" || data.DriveParent != "" || data.DriveRevision != "" || data.SourceHash != hash(b) || receiptState(stored, driveTrashDestination) != "skipped" {
			t.Fatal("local inbox run not isolated from Drive", data, stored.Receipts, err)
		}
		unchanged := func() {
			info, err := os.Stat(originalPath)
			if err != nil || !info.ModTime().Equal(originalInfo.ModTime()) || info.Size() != int64(len(b)) {
				t.Fatal("local inbox original changed", err)
			}
			got, err := os.ReadFile(originalPath)
			entries, readErr := os.ReadDir(inbox)
			if err != nil || readErr != nil || !bytes.Equal(got, b) || len(entries) != 1 || entries[0].Name() != "source.zip" {
				t.Fatal("local inbox original changed or cleaned up", err, readErr)
			}
		}
		unchanged()
		if driveCleanupReady(stored, data) {
			t.Fatal("local inbox run eligible for Drive cleanup")
		}
		a.cfg.LocalInbox, a.cfg.LocalCampaigns = "", nil
		a.cfg.DriveFolder, a.cfg.TrashAfterDelivery = "folder", true
		if err := a.trashAfterDelivery(&stored); err != nil || receiptState(stored, driveTrashDestination) != "skipped" {
			t.Fatal("local inbox cleanup after config switch", err, stored.Receipts)
		}
		unchanged()
	}
}
