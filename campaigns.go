// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const localPrefix = "local-"
const testLocalPrefix = "test-local-"

type Campaign struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ObsidianFolder string `json:"obsidianFolder"`
	Roster         string `json:"roster"`
	GuildID        string `json:"guildId"`
	NotesChannelID string `json:"notesChannelId"`
	NotesDelivery  bool   `json:"notesDelivery"`
	FoundryWorld   string `json:"foundryWorld"`
	FoundryPosting bool   `json:"foundryPosting"`
	Revision       int    `json:"revision"`
}

func localNamespace(id string) bool {
	return strings.HasPrefix(id, localPrefix) || strings.HasPrefix(id, testLocalPrefix)
}

func localID(id string) bool {
	if !strings.HasPrefix(id, localPrefix) || len(id) != len(localPrefix)+32 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(id, localPrefix))
	return err == nil
}

func (c Campaign) settings() CampaignSettings {
	return CampaignSettings{ObsidianFolder: c.ObsidianFolder, GuildID: c.GuildID, NotesChannelID: c.NotesChannelID, NotesDelivery: c.NotesDelivery, FoundryWorld: c.FoundryWorld, FoundryPosting: c.FoundryPosting}
}

func (a *App) localCampaign(id string) (Campaign, error) {
	var c Campaign
	if !localID(id) {
		return c, errors.New("Not a local campaign ID")
	}
	var b []byte
	if err := a.db.QueryRow(`SELECT body FROM local_campaigns WHERE id=?`, id).Scan(&b); err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func (a *App) localCampaigns() ([]Campaign, error) {
	rows, err := a.db.Query(`SELECT body FROM local_campaigns ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Campaign{}
	for rows.Next() {
		var b []byte
		var c Campaign
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (a *App) getCampaigns(w http.ResponseWriter, r *http.Request) {
	local, err := a.localCampaigns()
	if err != nil {
		problem(w, 500, "Local campaign catalog unavailable")
		return
	}
	linked := []Campaign{}
	state := "disconnected"
	if a.cfg.SchedulerURL != "" && a.cfg.SchedulerTokenFile != "" {
		state = "unavailable"
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if sc, err := a.scheduler(false); err == nil {
			if campaigns, err := sc.Campaigns(ctx); err == nil {
				state = "connected"
				for _, c := range campaigns {
					if linkedID(c.ID) {
						linked = append(linked, Campaign{ID: c.ID, Name: c.Name})
					}
				}
			}
		}
	}
	respond(w, map[string]any{"local": local, "linked": linked, "scheduler": state})
}

func snowflake(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

// Only ordinary directories inside the campaign root are valid. Missing
// directories are allowed: the release journal creates them safely.
func (a *App) localFolder(folder string) error {
	base, err := campaignPath(folder)
	if err != nil || len(folder) > 240 || strings.ContainsAny(folder, `:*?"<>|`) || strings.ContainsFunc(folder, unicode.IsControl) {
		return errors.New("Invalid local vault folder")
	}
	for _, part := range strings.Split(folder, "/") {
		if strings.TrimSpace(part) != part || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") {
			return errors.New("Invalid local vault folder")
		}
	}
	root, err := os.OpenRoot(a.cfg.Vault)
	if err != nil {
		return errors.New("Vault unavailable")
	}
	defer root.Close()
	path := ""
	for _, part := range strings.Split(base, "/") {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return errors.New("Unsafe local vault folder")
		}
	}
	return nil
}

func (a *App) validateCampaign(c Campaign) error {
	if c.Name == "" || len(c.Name) > 200 || strings.ContainsFunc(c.Name, unicode.IsControl) || c.Roster == "" || len(c.Roster) > 64<<10 || strings.ContainsFunc(c.Roster, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) {
		return errors.New("Campaign name and player, character and GM roster required")
	}
	if err := a.localFolder(c.ObsidianFolder); err != nil {
		return err
	}
	if c.GuildID != "" && !snowflake(c.GuildID) || c.NotesChannelID != "" && !snowflake(c.NotesChannelID) || c.NotesDelivery && (c.GuildID == "" || c.NotesChannelID == "" || a.cfg.DiscordTokenFile == "") {
		return errors.New("Discord notes require valid guild and channel IDs and configured bot credentials")
	}
	if len(c.FoundryWorld) > 200 || c.FoundryWorld != "" && !integrationID(c.FoundryWorld) || strings.ContainsFunc(c.FoundryWorld, unicode.IsControl) {
		return errors.New("Invalid Foundry world")
	}
	if c.FoundryPosting {
		if c.FoundryWorld == "" || a.cfg.FoundryURL == "" || a.cfg.FoundryTimezone == "" {
			return errors.New("Foundry posting requires a world, bridge and timezone")
		}
		if _, err := time.LoadLocation(a.cfg.FoundryTimezone); err != nil {
			return errors.New("Invalid Foundry timezone")
		}
		if _, err := NewFoundryClient(a.cfg.FoundryURL, ""); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) saveCampaign(w http.ResponseWriter, r *http.Request) {
	var c Campaign
	if decode(w, r, &c) != nil {
		problem(w, 400, "Invalid campaign")
		return
	}
	c.Name = strings.TrimSpace(c.Name)
	c.ObsidianFolder = strings.TrimSpace(c.ObsidianFolder)
	c.Roster = strings.TrimSpace(c.Roster)
	if err := a.validateCampaign(c); err != nil {
		problem(w, 400, err.Error())
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if c.ID == "" {
		if c.Revision != 0 {
			problem(w, 400, "New campaign cannot have a revision")
			return
		}
		c.ID = localPrefix + randomID()
	} else {
		old, err := a.localCampaign(c.ID)
		if err != nil || old.Revision != c.Revision {
			problem(w, 409, "Local campaign revision changed or campaign is not editable")
			return
		}
		runs, err := a.runs()
		if err != nil {
			problem(w, 500, "Run catalog unavailable")
			return
		}
		for _, run := range runs {
			if run.Standalone && !run.Private && run.CampaignID == c.ID && run.Status != "completed" {
				problem(w, 409, "Complete open live runs before editing this campaign")
				return
			}
		}
	}
	catalog, err := a.localCampaigns()
	if err != nil {
		problem(w, 500, "Local campaign catalog unavailable")
		return
	}
	for _, other := range catalog {
		if other.ID == c.ID {
			continue
		}
		folder, existing := strings.ToLower(c.ObsidianFolder), strings.ToLower(other.ObsidianFolder)
		if strings.EqualFold(c.Name, other.Name) || strings.EqualFold(folder, existing) || strings.HasPrefix(folder, existing+"/") || strings.HasPrefix(existing, folder+"/") {
			problem(w, 409, "Local campaign name and vault folder must be unique")
			return
		}
	}
	c.Revision++
	b, _ := json.Marshal(c)
	if _, err = a.db.Exec(`INSERT INTO local_campaigns(id,name,folder,body) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,folder=excluded.folder,body=excluded.body`, c.ID, c.Name, c.ObsidianFolder, b); err != nil {
		problem(w, 500, "Local campaign could not be saved")
		return
	}
	respond(w, c)
}

func (a *App) validateLocal(r Run) error {
	if !r.Standalone || r.Attempt != 0 || r.Private || a.testModeEnabled() {
		return errors.New("Not a live standalone run")
	}
	c, err := a.localCampaign(r.CampaignID)
	if err != nil {
		return errors.New("Local campaign unavailable")
	}
	data, err := runData(r)
	if err != nil || data.LocalRevision != c.Revision || data.Settings != c.settings() || r.Campaign != c.Name {
		return errors.New("Local campaign settings changed; publication held")
	}
	if data.Settings.FoundryPosting {
		if _, err := time.Parse(time.RFC3339, data.LocalNext); err != nil {
			return errors.New("Frozen next session time invalid")
		}
	}
	return a.validateCampaign(c)
}

func destination(r Run, settings CampaignSettings) string {
	if r.Private {
		return "Private — no publication"
	}
	value := fmt.Sprintf("Vault: RPG/Campaigns/%s/Session %d and Session Notes.md", settings.ObsidianFolder, r.Number)
	if settings.NotesDelivery {
		if r.Standalone {
			value += " · Discord: " + settings.GuildID + "/" + settings.NotesChannelID
		} else {
			value += " · Scheduler notes: " + settings.NotesChannelID
		}
	}
	if settings.FoundryPosting {
		value += " · Foundry: " + settings.FoundryWorld
	}
	return value
}

// Check the selected profile under the same admission lock as saving the run.
func (a *App) freezeLocal(r *Run, data *RunData, fields map[string]string) error {
	c, err := a.localCampaign(fields["standaloneId"])
	if err != nil {
		return errors.New("Select an existing local campaign")
	}
	rev, err := strconv.Atoi(fields["standaloneRevision"])
	if err != nil || rev != c.Revision {
		return errors.New("Local campaign revision changed; refresh before uploading")
	}
	if err = a.validateCampaign(c); err != nil {
		return err
	}
	r.Standalone, r.Private = true, a.testModeEnabled()
	r.Campaign, r.CampaignID = c.Name, c.ID
	if r.Private {
		r.CampaignID = "test-" + c.ID
	}
	// A session number, not an arbitrary client slot or date, is the local key.
	r.Slot = strconv.Itoa(r.Number)
	data.LocalRevision, data.Settings = c.Revision, c.settings()
	if c.FoundryPosting {
		next, err := time.Parse(time.RFC3339, fields["nextAt"])
		if err != nil {
			return errors.New("Foundry posting requires the next session date and time (RFC3339)")
		}
		data.LocalNext = next.Format(time.RFC3339)
	} else if fields["nextAt"] != "" {
		return errors.New("Next session time requires Foundry posting")
	}
	if err = a.vaultContext(data); err != nil {
		return err
	}
	data.Context = "--- Local player, character and GM roster ---\n" + c.Roster + "\n" + data.Context
	data.CastContext = append(data.CastContext, ContextNote{Path: "Frozen local roster", Text: c.Roster})
	r.Destination = destination(*r, data.Settings)
	if !r.Private && data.LocalNext != "" {
		r.Destination += " at " + data.LocalNext
	}
	return nil
}
