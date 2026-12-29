// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func localTestApp(t *testing.T) *App {
	t.Helper()
	m := modelFixture(t, func(w http.ResponseWriter, req *http.Request) {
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
			var cues []SourceCue
			if json.Unmarshal([]byte(in.Messages[1].Content), &cues) != nil || len(cues) == 0 {
				t.Error("invalid evidence cues")
				return
			}
			e := Evidence{Facts: []EvidenceFact{}}
			for i, cue := range cues {
				status := "no_event"
				if i == 0 && strings.TrimSpace(cue.Text) != "" {
					status = "evidence"
					e.Facts = append(e.Facts, EvidenceFact{Fact: "Someone says hello.", Citations: []Citation{{Cue: cue.Number, Quote: cue.Text}}})
				}
				e.Coverage = append(e.Coverage, CueCoverage{Cue: cue.Number, Status: status})
			}
			b, _ := json.Marshal(e)
			modelResponse(w, string(b))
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
	})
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

func localRequest(a *App, method, path string, body io.Reader, contentType, csrf string) *httptest.ResponseRecorder {
	req := testAuthRequest(a, httptest.NewRequest(method, path, body), csrf)
	req.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	return w
}

func localJSON(a *App, path string, v any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(v)
	return localRequest(a, "POST", path, bytes.NewReader(b), "application/json", testCSRF)
}

func localResult[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func localUpload(t *testing.T, a *App, fields map[string]string, source []byte) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range fields {
		if err := m.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	p, err := m.CreateFormFile("file", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Write(source); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	return localRequest(a, "POST", "/api/import", &b, m.FormDataContentType(), testCSRF)
}

func sampleCampaign() Campaign {
	return Campaign{Name: "Synthetic table", ObsidianFolder: "Synthetic", Roster: "Alice — GM\nBobby — player, Bob the mage"}
}

func TestLocalCampaignCatalog(t *testing.T) {
	a := localTestApp(t)
	c := sampleCampaign()
	b, _ := json.Marshal(c)
	if w := localRequest(a, "POST", "/api/campaigns", bytes.NewReader(b), "application/json", ""); w.Code != 403 {
		t.Fatal("Missing CSRF accepted", w.Code)
	}
	if err := os.MkdirAll(filepath.Join(a.cfg.Vault, "RPG", "Campaigns"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(a.cfg.Vault, "RPG", "Campaigns", "Unsafe")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Campaign{
		{Name: "No roster", ObsidianFolder: "Safe"},
		{Name: "Traversal", ObsidianFolder: "../bad", Roster: c.Roster},
		{Name: "Symlink", ObsidianFolder: "Unsafe/nested", Roster: c.Roster},
		{Name: "Discord", ObsidianFolder: "Safe", Roster: c.Roster, NotesDelivery: true, GuildID: "../bad"},
		{Name: "Foundry", ObsidianFolder: "Safe", Roster: c.Roster, FoundryPosting: true},
	} {
		if w := localJSON(a, "/api/campaigns", bad); w.Code != 400 {
			t.Fatal("Invalid campaign accepted", w.Code, w.Body.String())
		}
	}
	c = localResult[Campaign](t, localJSON(a, "/api/campaigns", c))
	if !localID(c.ID) || c.Revision != 1 {
		t.Fatal(c)
	}
	for _, duplicate := range []Campaign{
		{Name: strings.ToUpper(c.Name), ObsidianFolder: "Different", Roster: c.Roster},
		{Name: "Different", ObsidianFolder: strings.ToLower(c.ObsidianFolder), Roster: c.Roster},
	} {
		if w := localJSON(a, "/api/campaigns", duplicate); w.Code != 409 {
			t.Fatal("Duplicate accepted", w.Code)
		}
	}
	c.Roster += "\nNew player"
	updated := localResult[Campaign](t, localJSON(a, "/api/campaigns", c))
	if updated.ID != c.ID || updated.Revision != 2 {
		t.Fatal(updated)
	}
	if w := localJSON(a, "/api/campaigns", c); w.Code != 409 {
		t.Fatal("Stale edit accepted", w.Code)
	}
	type catalog struct {
		Local, Linked []Campaign
		Scheduler     string
	}
	get := func() catalog {
		return localResult[catalog](t, localRequest(a, "GET", "/api/campaigns", nil, "", ""))
	}
	if v := get(); v.Scheduler != "disconnected" || len(v.Local) != 1 || v.Local[0] != updated || v.Linked == nil || len(v.Linked) != 0 {
		t.Fatal(v)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.Path != "/campaigns" {
			t.Error("Discovery must be read-only", req.Method, req.URL.Path)
		}
		json.NewEncoder(w).Encode([]SchedulerCampaign{{ID: "linked-one", Name: "Linked table"}, {ID: c.ID, Name: "Reserved namespace"}})
	}))
	a.cfg.SchedulerURL = s.URL
	a.cfg.SchedulerTokenFile = a.cfg.DiscordClientSecretFile // synthetic test file only
	if v := get(); v.Scheduler != "connected" || len(v.Linked) != 1 || v.Linked[0].ID != "linked-one" || v.Local[0] != updated {
		t.Fatal(v)
	}
	linked := updated
	linked.ID = "linked-one"
	if w := localJSON(a, "/api/campaigns", linked); w.Code != 409 {
		t.Fatal("Linked edit accepted", w.Code)
	}
	s.Close()
	if v := get(); v.Scheduler != "unavailable" || len(v.Local) != 1 || len(v.Linked) != 0 {
		t.Fatal(v)
	}
	// The catalog is durable, independent of live discovery.
	a.close()
	reopened, err := openApp(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	if saved, err := reopened.localCampaign(c.ID); err != nil || saved != updated {
		t.Fatal(saved, err)
	}
}

func TestStandaloneAdmissionAndMapping(t *testing.T) {
	a := localTestApp(t)
	c := localResult[Campaign](t, localJSON(a, "/api/campaigns", sampleCampaign()))
	base := filepath.Join(a.cfg.Vault, "RPG", "Campaigns", c.ObsidianFolder)
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "Cast.md"), []byte("Frozen synthetic context"), 0600); err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{"standaloneId": c.ID, "standaloneRevision": "1", "date": "2026-06-01", "number": "1"}
	archive, err := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "source.srt": fixtureSRT}))
	if err != nil {
		t.Fatal(err)
	}
	for i, source := range [][]byte{archive, []byte(fixtureSRT), []byte(fixtureVTT)} {
		fields["number"] = strconv.Itoa(i + 1)
		r := localResult[Run](t, localUpload(t, a, fields, source))
		if !r.Standalone || r.Private || r.Attempt != 0 || r.CampaignID != c.ID || r.Destination == "" || r.Internal != nil {
			t.Fatal(r)
		}
		stored, err := a.load(r.ID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := runData(stored)
		if err != nil || data.LocalRevision != c.Revision || !strings.Contains(data.Context, c.Roster) || !strings.Contains(data.Context, "Frozen synthetic context") || !data.Dramatic || data.DriveID != "" {
			t.Fatal(data, err)
		}
		if err := a.validateLocal(stored); err != nil {
			t.Fatal(err)
		}
		bad := data
		bad.LocalRevision++
		setData(&stored, bad)
		if err := a.validateLocal(stored); err == nil {
			t.Fatal("Stale revision permitted")
		}
		mapping := map[string]string{"Alice": r.Source.Tracks[0].ID, "Bobby": r.Source.Tracks[1].ID}
		path := "/api/runs/" + r.ID + "/action"
		if w := localJSON(a, path, Action{Action: "map", ActionID: randomID(), Version: r.Version, Mapping: map[string]string{"Alice": mapping["Alice"]}}); w.Code != 409 {
			t.Fatal("Partial confirmation accepted", w.Code)
		}
		r = localResult[Run](t, localJSON(a, path, Action{Action: "map", ActionID: randomID(), Version: r.Version, Mapping: mapping}))
		if r.Status != "running" {
			t.Fatal("Standalone mapping did not start automatic drafting", r.Status)
		}
		stored = waitManualWork(t, a, r.ID)
		if _, err := a.cues(stored); err != nil || findDoc(&stored, "full") == nil || stored.Approved || stored.Attempt != 0 || len(stored.Receipts) != 0 {
			t.Fatal("Standalone generation did not stay local", stored.Status, stored.Reason, err)
		}
		a.cfg.Automation, a.cfg.AutoPublish, a.cfg.AutoCampaigns = true, true, []string{c.ID}
		if a.automaticEnabled(stored) || stored.Attempt != 0 {
			t.Fatal("Standalone automation or claim")
		}
	}
	var raw string
	if err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, mappingKey(c.ID)).Scan(&raw); err == nil {
		t.Fatal("Standalone mapping reused")
	}
	fields["number"], fields["slot"], fields["date"] = "01", "alternate", "2026-06-02"
	if w := localUpload(t, a, fields, archive); w.Code != 409 {
		t.Fatal("Alternate slot duplicate accepted", w.Code)
	}
	c.Roster += "\nRevised roster"
	if w := localJSON(a, "/api/campaigns", c); w.Code != 409 {
		t.Fatal("Open live campaign changed", w.Code)
	}
	fields["number"], fields["standaloneRevision"] = "4", "0"
	if w := localUpload(t, a, fields, archive); w.Code != 409 {
		t.Fatal("Stale upload accepted", w.Code)
	}
	fields["number"], fields["standaloneRevision"] = "1", "1"
	a.cfg.TestMode = true
	r := localResult[Run](t, localUpload(t, a, fields, archive))
	if !r.Private || !r.Standalone || r.CampaignID == c.ID || !strings.Contains(r.Destination, "Private") {
		t.Fatal("Test import not isolated", r)
	}
	a.cfg.TestMode = false
	if err := a.validateLocal(r); err == nil {
		t.Fatal("Test import became live")
	}
	private := localResult[Run](t, localUpload(t, a, map[string]string{"campaign": c.Name, "date": "2026-06-01", "number": "1"}, archive))
	if !private.Private || private.Standalone || private.CampaignID == c.ID {
		t.Fatal("Default import no longer private", private)
	}
}

func TestStandaloneFrozenRoutes(t *testing.T) {
	a := localTestApp(t)
	a.cfg.DiscordTokenFile = a.cfg.DiscordClientSecretFile
	a.cfg.FoundryURL, a.cfg.FoundryTimezone = "http://127.0.0.1:1", "UTC"
	c := sampleCampaign()
	c.GuildID, c.NotesChannelID, c.NotesDelivery = "111", "222", true
	c.FoundryWorld, c.FoundryPosting = "synthetic-world", true
	c = localResult[Campaign](t, localJSON(a, "/api/campaigns", c))
	fields := map[string]string{"standaloneId": c.ID, "standaloneRevision": "1", "date": "2026-06-01", "number": "0"}
	if w := localUpload(t, a, fields, []byte(fixtureSRT)); w.Code != 409 {
		t.Fatal("Missing Foundry time accepted", w.Code)
	}
	fields["nextAt"] = "2027-01-01T20:00:00-05:00"
	fields["notesChannelId"] = "999" // not an upload-controlled route
	r := localResult[Run](t, localUpload(t, a, fields, []byte(fixtureSRT)))
	stored, err := a.load(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := runData(stored)
	if err != nil || data.LocalNext != fields["nextAt"] || data.Settings != c.settings() || !strings.Contains(r.Destination, "111/222") || !strings.Contains(r.Destination, c.FoundryWorld) {
		t.Fatal(data, err)
	}
	if err := a.validateLocal(stored); err != nil {
		t.Fatal(err)
	}
	data.Settings.NotesChannelID = "999"
	setData(&stored, data)
	if err := a.validateLocal(stored); err == nil {
		t.Fatal("Redirected delivery accepted")
	}
}

func TestDisconnectedLinkedEditorial(t *testing.T) {
	a := localTestApp(t)
	_, rev, err := a.currentModels()
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(makeSourceArchive(t, map[string]string{"info.txt": fixtureInfo, "source.srt": fixtureSRT}))
	if err != nil {
		t.Fatal(err)
	}
	r := Run{ID: randomID(), CampaignID: "linked", Slot: "one", ModelRevision: rev, Status: "held"}
	setData(&r, RunData{SourceHash: hash(archive), Cast: []CastMember{{DiscordID: "333", IsGM: true, CharacterName: "GM"}, {DiscordID: "444", CharacterName: "Mage"}}})
	if err := os.WriteFile(a.archivePath(r), archive, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.save(&r, "admission", "synthetic"); err != nil {
		t.Fatal(err)
	}
	path := "/api/runs/" + r.ID + "/action"
	r = localResult[Run](t, localJSON(a, path, Action{Action: "map", Version: r.Version, ActionID: randomID(), Mapping: map[string]string{"Alice": "333", "Bobby": "444"}}))
	wait := func() Run {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			a.mu.Lock()
			busy := a.active[r.ID]
			a.mu.Unlock()
			if !busy {
				stored, err := a.load(r.ID)
				if err != nil {
					t.Fatal(err)
				}
				return stored
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("Editorial work did not finish")
		return Run{}
	}
	localResult[Run](t, localJSON(a, path, Action{Action: "generate", Version: r.Version, ActionID: randomID()}))
	r = wait()
	full := findDoc(&r, "full")
	if full == nil || full.Text == "" || r.Attempt != 0 || len(r.Receipts) != 0 {
		t.Fatal("Offline generation did not draft", r.Status, r.Reason)
	}
	localResult[Run](t, localJSON(a, path, Action{Action: "review", Version: r.Version, ActionID: randomID(), Kind: "full", Revision: full.Revision}))
	r = wait()
	if r.Attempt != 0 || len(r.Receipts) != 0 || findDoc(&r, "full").State != "accepted" {
		t.Fatal("Offline review failed", r.Status, r.Reason)
	}
	r.Receipts = append(r.Receipts, Receipt{"Scheduler claim", "intent", "uncertain synthetic claim"})
	if err := a.save(&r, "claim", "synthetic"); err != nil {
		t.Fatal(err)
	}
	if w := localJSON(a, path, Action{Action: "review", Version: r.Version, ActionID: randomID(), Kind: "full", Revision: findDoc(&r, "full").Revision}); w.Code != 409 {
		t.Fatal("Uncertain claim bypassed", w.Code)
	}
}
