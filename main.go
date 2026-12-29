// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"gm-chronicler/internal/driveauth"

	"github.com/pelletier/go-toml/v2"
	_ "modernc.org/sqlite"
)

//go:embed web/dist
var assets embed.FS

type Config struct {
	Listen                  string                    `toml:"listen"`
	State                   string                    `toml:"state"`
	Vault                   string                    `toml:"vault"`
	Models                  string                    `toml:"models"`
	AppOrigin               string                    `toml:"app_origin"`
	DiscordClientID         string                    `toml:"discord_client_id"`
	DiscordClientSecretFile string                    `toml:"discord_client_secret_file"`
	AdminsFile              string                    `toml:"admins_file"`
	Timezone                string                    `toml:"timezone"`
	Nightly                 string                    `toml:"nightly"`
	Automation              bool                      `toml:"automation"`
	AutoPublish             bool                      `toml:"auto_publish"`
	AutoCampaigns           []string                  `toml:"auto_campaigns"`
	FirstManagedDate        string                    `toml:"first_managed_date"`
	TestMode                bool                      `toml:"test_mode"`
	SchedulerURL            string                    `toml:"scheduler_url"`
	SchedulerTokenFile      string                    `toml:"scheduler_token_file"`
	DiscordTokenFile        string                    `toml:"discord_token_file"`
	DriveFolder             string                    `toml:"drive_folder"`
	DriveClientFile         string                    `toml:"drive_client_file"`
	DriveTokenFile          string                    `toml:"drive_token_file"`
	LocalInbox              string                    `toml:"local_inbox"`
	LocalCampaigns          []string                  `toml:"local_campaigns"`
	TrashAfterDelivery      bool                      `toml:"trash_after_delivery"`
	FoundryURL              string                    `toml:"foundry_url"`
	FoundryTimezone         string                    `toml:"foundry_timezone"`
	ModelEndpoints          []string                  `toml:"model_endpoints"`
	ModelCredentials        map[string]string         `toml:"model_credentials"`
	ModelTokenizers         map[string]ModelTokenizer `toml:"model_tokenizers"`
}

type SourceView struct {
	Format    string      `json:"format"`
	Recording string      `json:"recording"`
	Voices    []string    `json:"voices"`
	Tracks    []TrackView `json:"tracks"`
	CueCount  int         `json:"cueCount"`
}
type TrackView struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}
type Document struct {
	Kind         string          `json:"kind"`
	Text         string          `json:"text"`
	Revision     int             `json:"revision"`
	State        string          `json:"state"`
	Used         int             `json:"used"`
	Max          int             `json:"max"`
	Findings     []string        `json:"findings"`
	Review       json.RawMessage `json:"review,omitempty"`
	History      []Candidate     `json:"history,omitempty"`
	Continuation bool            `json:"continuation,omitempty"`
}
type Candidate struct {
	Revision int    `json:"revision"`
	Text     string `json:"text"`
	State    string `json:"state"`
}
type Receipt struct {
	Destination string `json:"destination"`
	State       string `json:"state"`
	Detail      string `json:"detail"`
}
type Run struct {
	ID               string            `json:"id"`
	Campaign         string            `json:"campaign"`
	CampaignID       string            `json:"campaignId"`
	Slot             string            `json:"slot"`
	Date             string            `json:"date"`
	Number           int               `json:"number"`
	Status           string            `json:"status"`
	Reason           string            `json:"reason"`
	Version          int               `json:"version"`
	Source           SourceView        `json:"source"`
	Mapping          map[string]string `json:"mapping"`
	Documents        []Document        `json:"documents"`
	Receipts         []Receipt         `json:"receipts"`
	ModelRevision    string            `json:"modelRevision"`
	Approved         bool              `json:"approved"`
	Private          bool              `json:"private"`
	Standalone       bool              `json:"standalone"`
	Destination      string            `json:"destination"`
	Attempt          int               `json:"attempt"`
	Updated          string            `json:"updated"`
	OperatorAssisted bool              `json:"operatorAssisted"`
	CanRetryEvidence bool              `json:"canRetryEvidence"`
	CanStop          bool              `json:"canStop"`
	CanResume        bool              `json:"canResume"`
	ResumeBlocked    bool              `json:"resumeBlocked,omitempty"`
	StopResume       string            `json:"stopResume,omitempty"`
	StopUncertain    bool              `json:"stopUncertain,omitempty"`
	VariantProgress  []VariantProgress `json:"variantProgress,omitempty"`
	Internal         json.RawMessage   `json:"internal,omitempty"`
	branch           *variantBranch
}

type Event struct {
	Sequence int64        `json:"sequence"`
	Run      string       `json:"run"`
	At       string       `json:"at"`
	Stage    string       `json:"stage"`
	Detail   string       `json:"detail"`
	Review   *EventReview `json:"review,omitempty"`
}
type EventReview struct {
	Kind     string         `json:"kind"`
	Revision int            `json:"revision"`
	State    string         `json:"state"`
	Highest  string         `json:"highest"`
	Findings []EventFinding `json:"findings"`
}
type EventFinding struct {
	Severity    string `json:"severity"`
	Code        string `json:"code"`
	Description string `json:"description"`
}
type verdictDetail struct {
	Detail string       `json:"detail"`
	Review *EventReview `json:"review"`
}
type Action struct {
	Action    string            `json:"action"`
	Version   int               `json:"version"`
	ActionID  string            `json:"actionId"`
	Kind      string            `json:"kind"`
	Revision  int               `json:"revision"`
	Text      string            `json:"text"`
	Reason    string            `json:"reason"`
	Mapping   map[string]string `json:"mapping"`
	NextToken string            `json:"nextToken,omitempty"`
}
type App struct {
	cfg              Config
	db               *sql.DB
	clientSecret     string
	adminIDs         map[string]struct{}
	authMu           sync.Mutex
	authStates       map[string]time.Time
	sessions         map[string]authSession
	authHTTP         *http.Client
	loc              *time.Location
	mu               sync.Mutex // serializes state transitions and admission, never remote calls
	scanning         bool
	active           map[string]bool
	liveActive       map[string]bool
	lock             *os.File
	driveMu          sync.Mutex
	driveAuth        *driveauth.Source
	progressMu       sync.Mutex
	progressPending  map[string]SchedulerProgress
	testModeOverride atomic.Pointer[bool]
}

const (
	testModeSettingKey   = "test_mode"
	testModeScanBusy     = "Wait for the current scan to finish before changing Test mode."
	testModeWorkBusy     = "Wait for in-progress session work or publication to finish before changing Test mode."
	testModeProgressBusy = "Wait for in-progress Scheduler progress updates to finish before changing Test mode."
)

// TOML supplies the bootstrap default. A saved runtime override takes precedence.
func (a *App) testModeEnabled() bool {
	if v := a.testModeOverride.Load(); v != nil {
		return *v
	}
	return a.cfg.TestMode
}

func (a *App) setTestModeOverride(v bool) {
	a.testModeOverride.Store(&v)
}

func (a *App) loadTestMode() error {
	var raw string
	err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, testModeSettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	switch raw {
	case "true":
		a.setTestModeOverride(true)
	case "false":
		a.setTestModeOverride(false)
	default:
		log.Print("invalid stored test mode; failing closed with test mode enabled")
		a.setTestModeOverride(true)
	}
	return nil
}

func (a *App) markActiveLocked(id string, live bool) {
	if a.active == nil {
		a.active = map[string]bool{}
	}
	a.active[id] = true
	if live {
		if a.liveActive == nil {
			a.liveActive = map[string]bool{}
		}
		a.liveActive[id] = true
	}
}

func (a *App) clearActiveLocked(id string) {
	delete(a.active, id)
	delete(a.liveActive, id)
}

// Caller holds a.mu. progressMu may be acquired only after a.mu.
func (a *App) testModeWorkBlockedLocked() string {
	if a.scanning {
		return testModeScanBusy
	}
	if len(a.liveActive) > 0 {
		return testModeWorkBusy
	}
	return ""
}

func (a *App) testModeBlockedLocked() string {
	if reason := a.testModeWorkBlockedLocked(); reason != "" {
		return reason
	}
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	if len(a.progressPending) > 0 {
		return testModeProgressBusy
	}
	return ""
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func hash(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func stamp() string        { return time.Now().UTC().Format(time.RFC3339Nano) }
func secret(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return "", errors.New("credential file unavailable")
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", errors.New("empty credential file")
	}
	return s, nil
}
func atomicFile(path string, b []byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".chronicler-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func openApp(c Config) (*App, error) {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if c.Nightly == "" {
		c.Nightly = "03:00"
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	loc, e := time.LoadLocation(c.Timezone)
	if e != nil {
		return nil, errors.New("invalid timezone")
	}
	if _, e = time.Parse("15:04", c.Nightly); e != nil {
		return nil, errors.New("invalid nightly time")
	}
	if e = validateLocalConfig(c); e != nil {
		return nil, e
	}
	if e = validateModelTokenizers(c); e != nil {
		return nil, e
	}
	if c.Automation {
		if _, e = time.Parse("2006-01-02", c.FirstManagedDate); e != nil {
			return nil, errors.New("automation requires first_managed_date")
		}
	}
	clientSecret, adminIDs, e := loadAuthConfig(&c)
	if e != nil {
		return nil, e
	}
	if c.State == "" || c.Vault == "" || c.Models == "" {
		return nil, errors.New("state, vault and models paths required")
	}
	state, e := filepath.Abs(c.State)
	if e != nil {
		return nil, e
	}
	vault, e := filepath.Abs(c.Vault)
	if e != nil {
		return nil, e
	}
	if state == vault || strings.HasPrefix(state, vault+string(filepath.Separator)) || strings.HasPrefix(vault, state+string(filepath.Separator)) {
		return nil, errors.New("state and vault must be separate")
	}
	if e = os.MkdirAll(c.State, 0700); e != nil {
		return nil, e
	}
	if e = os.Chmod(c.State, 0700); e != nil {
		return nil, e
	}
	lock, e := os.OpenFile(filepath.Join(c.State, "instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		lock.Close()
		return nil, errors.New("Another Chronicler instance owns this state")
	}
	success := false
	defer func() {
		if !success {
			lock.Close()
		}
	}()
	db, e := sql.Open("sqlite", filepath.Join(c.State, "chronicler.sqlite"))
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY, campaign TEXT NOT NULL, slot TEXT NOT NULL, body BLOB NOT NULL, UNIQUE(campaign,slot));
 CREATE TABLE IF NOT EXISTS events(sequence INTEGER PRIMARY KEY AUTOINCREMENT,run TEXT NOT NULL,at TEXT NOT NULL,stage TEXT NOT NULL,detail TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS actions(id TEXT PRIMARY KEY,run TEXT NOT NULL,body_hash TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS local_campaigns(id TEXT PRIMARY KEY,name TEXT NOT NULL COLLATE NOCASE UNIQUE,folder TEXT NOT NULL COLLATE NOCASE UNIQUE,body BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS model_versions(revision TEXT PRIMARY KEY,body BLOB NOT NULL,created TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS model_bindings(revision TEXT NOT NULL,endpoint TEXT NOT NULL,ref_hash TEXT NOT NULL,PRIMARY KEY(revision,endpoint,ref_hash));` + librarySchema)
	if e != nil {
		db.Close()
		return nil, e
	}
	a := &App{cfg: c, db: db, clientSecret: clientSecret, adminIDs: adminIDs, authStates: map[string]time.Time{}, sessions: map[string]authSession{}, authHTTP: newAuthHTTPClient(), loc: loc, active: map[string]bool{}, lock: lock}
	if e = a.loadTestMode(); e != nil {
		db.Close()
		return nil, e
	}
	if _, _, e = a.currentModels(); e != nil {
		db.Close()
		return nil, e
	}
	runs, e := a.runs()
	if e != nil {
		db.Close()
		return nil, e
	}
	for i := range runs {
		r := &runs[i]
		if r.Status == "stopping" {
			r.Status, r.Reason = "stopped", stopUncertainReason
			r.StopUncertain, r.StopResume = true, ""
			if e = a.save(r, "stopped", r.Reason); e != nil {
				db.Close()
				return nil, e
			}
			continue
		}
		if r.Status == "running" || r.Status == "releasing" {
			// Research boundaries and the final verified ledger have no in-flight request.
			if r.Status == "running" && len(r.Documents) == 0 && !unknownReceipt(*r) && !hasEffects(*r) && !r.Approved {
				data, err := runData(*r)
				if err == nil && data.Analysis != nil && (data.Analysis.Complete || data.Analysis.ResearchResume) {
					if data.Outline != nil && data.Outline.Status == "held" && data.Outline.Accepted == nil {
						r.Status, r.Reason = "held", "Outline held"
						if e = a.save(r, "outline held", r.Reason); e != nil {
							db.Close()
							return nil, e
						}
						continue
					}
					if outlineReady(data) {
						models, modelErr := a.pinnedModelSettings(*r)
						if cues, err := a.cues(*r); err == nil && modelErr == nil && models.Verifier != nil && (finishedAnalysis(data, cues) || data.Analysis.canResumeResearch(cues)) {
							r.Status, r.Reason = "ready", "Verified analysis saved; explicitly generate to continue with drafting"
							if data.Analysis.ResearchResume {
								r.Reason = "Private research checkpoint saved; explicitly generate to continue"
							}
							if e = a.save(r, "checkpoint", r.Reason); e != nil {
								db.Close()
								return nil, e
							}
							continue
						}
					}
				}
			}
			r.Status = "interrupted"
			r.Reason = "Service stopped during work. Review checkpoint before continuing; uncertain requests are not repeated."
			if e = a.save(r, "interrupted", r.Reason); e != nil {
				db.Close()
				return nil, e
			}
		}
	}
	success = true
	return a, nil
}
func (a *App) close() { a.db.Close(); a.lock.Close() }
func (a *App) load(id string) (Run, error) {
	var b []byte
	e := a.db.QueryRow(`SELECT body FROM runs WHERE id=?`, id).Scan(&b)
	var r Run
	if e == nil {
		e = json.Unmarshal(b, &r)
	}
	return r, e
}
func (a *App) runs() ([]Run, error) {
	rows, e := a.db.Query(`SELECT body FROM runs ORDER BY rowid DESC`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var b []byte
		var r Run
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (a *App) saveTx(tx *sql.Tx, r *Run, stage, detail string) error {
	if r.branch == nil {
		syncVariantProgress(r)
	}
	r.Version++
	r.Updated = stamp()
	persisted := *r
	persisted.ResumeBlocked = false
	b, e := json.Marshal(&persisted)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT INTO runs(id,campaign,slot,body) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body`, r.ID, r.CampaignID, r.Slot, b); e != nil {
		return e
	}
	_, e = tx.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`, r.ID, r.Updated, stage, detail)
	return e
}
func (a *App) save(r *Run, stage, detail string) error {
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = a.saveTx(tx, r, stage, detail); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	a.queueProgress(*r, stage)
	return nil
}
func (a *App) event(run, stage, detail string) {
	if _, e := a.db.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`, run, stamp(), stage, detail); e != nil {
		log.Print("failed to store event")
	}
}
func (a *App) events(after int64, limit int) ([]Event, error) {
	rows, e := a.db.Query(`SELECT sequence,run,at,stage,detail FROM events WHERE sequence>? ORDER BY sequence LIMIT ?`, after, limit)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var v Event
		if e = rows.Scan(&v.Sequence, &v.Run, &v.At, &v.Stage, &v.Detail); e != nil {
			return nil, e
		}
		// Only the internal verdict writer emits structured review details.
		if v.Stage == "verdict" {
			var detail verdictDetail
			if json.Unmarshal([]byte(v.Detail), &detail) == nil && detail.Review != nil {
				v.Detail, v.Review = detail.Detail, detail.Review
			}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (a *App) currentModels() ([]byte, string, error) {
	b, e := os.ReadFile(a.cfg.Models)
	if e != nil {
		return nil, "", errors.New("model file unavailable")
	}
	if len(b) > 64<<10 {
		return nil, "", errors.New("model file too large")
	}
	if validateModelText(b, a.cfg) != nil {
		return nil, "", errors.New("Model configuration or installation allowlist invalid")
	}
	rev := hash(b)
	tier, _ := hasTierConfig(b)
	role, _ := hasRoleConfig(b)
	structured := tier || role
	var bindings []modelBinding
	var tierDoc *modelDocument
	if structured {
		doc, err := decodeModelTextForConfig(b, a.cfg)
		if err != nil {
			return nil, "", err
		}
		tierDoc = doc
		bindings = modelBindings(doc)
	}
	tx, e := a.db.Begin()
	if e != nil {
		return b, rev, e
	}
	defer tx.Rollback()
	res, e := tx.Exec(`INSERT OR IGNORE INTO model_versions VALUES(?,?,?)`, rev, b, stamp())
	if e != nil {
		return b, rev, e
	}
	inserted, e := res.RowsAffected()
	if e != nil {
		return b, rev, e
	}
	if inserted > 0 {
		for _, binding := range bindings {
			if _, e = tx.Exec(`INSERT INTO model_bindings VALUES(?,?,?)`, rev, binding.endpoint, binding.refHash); e != nil {
				return b, rev, e
			}
		}
	} else if structured {
		rows, e := tx.Query(`SELECT endpoint,ref_hash FROM model_bindings WHERE revision=?`, rev)
		if e != nil {
			return nil, "", e
		}
		actual := map[modelBinding]bool{}
		for rows.Next() {
			var v modelBinding
			if e = rows.Scan(&v.endpoint, &v.refHash); e != nil {
				rows.Close()
				return nil, "", e
			}
			actual[v] = true
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, "", e
		}
		matched := bindingsMatch(actual, bindings)
		if !matched && tier && !tierHasExplicitConnections(tierDoc.Tier) {
			matched = bindingsMatch(actual, routeOnlyModelBindings(tierDoc))
		}
		if !matched {
			return nil, "", errors.New("Model revision credential bindings differ from installed selection")
		}
	}
	if e = tx.Commit(); e != nil {
		return b, rev, e
	}
	return b, rev, nil
}
func (a *App) resumable(r Run) bool {
	if r.Status != "stopped" || r.Approved || r.StopUncertain || r.ResumeBlocked || hasEffects(r) || unknownReceipt(r) {
		return false
	}
	if a.testModeEnabled() && !r.Private {
		return false
	}
	data, err := runData(r)
	if err != nil {
		return false
	}
	if data.Outline != nil && data.Outline.InFlight {
		return false
	}
	if s := data.Analysis; s != nil && !s.Complete {
		if !s.ResearchResume || len(s.Batches) == 0 || len(s.VerifiedRanges) != 0 || s.ResearchReady != (len(s.ResearchFollowUp) != 0) {
			return false
		}
		cues, err := a.cues(r)
		if err != nil || !s.canResumeResearch(cues) {
			return false
		}
	}
	for _, d := range r.Documents {
		if d.State == "drafting" {
			return false
		}
	}
	for _, p := range r.VariantProgress {
		if p.State == "uncertain" || p.State == "drafting" {
			return false
		}
	}
	return true
}

func (a *App) canStop(r Run) bool {
	if r.Status != "running" || r.Approved || hasEffects(r) || unknownReceipt(r) {
		return false
	}
	if a.workRequiresClaim(r) && r.Attempt == 0 {
		return false
	}
	return !a.testModeEnabled() || r.Private
}

func (a *App) publicRun(r Run) Run {
	r.CanRetryEvidence = false
	r.CanStop = a.canStop(r)
	r.CanResume = a.resumable(r)
	r.ResumeBlocked = r.Status == "stopped" && !r.CanResume
	r.StopResume, r.StopUncertain = "", false
	data, err := runData(r)
	if evidenceRetryCandidate(r) && !a.active[r.ID] && (!a.testModeEnabled() || r.Private) && err == nil && a.localManagedAllowed(r, data) {
		_, _, _, _, _, _, retryErr := a.evidenceRetryInputs(r)
		r.CanRetryEvidence = retryErr == nil
	}
	if r.Destination == "" && err == nil && (r.Private || data.Settings.ObsidianFolder != "") {
		r.Destination = destination(r, data.Settings)
	}
	hasPrior := err == nil && data.Chronicle != nil && strings.TrimSpace(visibleHistory(data.Chronicle.Text)) != ""
	r.Documents = slices.Clone(r.Documents)
	for i := range r.Documents {
		r.Documents[i].Continuation = hasPrior && r.Documents[i].Kind == "campaign so far"
	}
	r.VariantProgress = slices.Clone(r.VariantProgress)
	r.Internal = nil
	return r
}
func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if e := json.NewEncoder(w).Encode(v); e != nil {
		return
	}
}
func problem(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	respond(w, map[string]string{"error": msg})
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("extra JSON")
	}
	return nil
}
func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("GET /api/snapshot", a.snapshot)
	mux.HandleFunc("GET /api/events", a.stream)
	mux.HandleFunc("GET /api/models", a.getModels)
	mux.HandleFunc("PUT /api/models", a.putModels)
	mux.HandleFunc("GET /api/models/preferences", a.getModelPreferences)
	mux.HandleFunc("PUT /api/models/preferences", a.putModelPreferences)
	mux.HandleFunc("PUT /api/settings/test-mode", a.putTestMode)
	mux.HandleFunc("POST /api/import", a.importRun)
	mux.HandleFunc("GET /api/campaigns", a.getCampaigns)
	mux.HandleFunc("GET /api/campaigns/{id}/sessions", a.getLinkedSessions)
	mux.HandleFunc("POST /api/campaigns", a.saveCampaign)
	mux.HandleFunc("POST /api/scan", a.scanHTTP)
	mux.HandleFunc("POST /api/runs/{id}/action", a.actionHTTP)
	mux.HandleFunc("GET /api/runs/{id}/documents/{kind}/pdf", a.pdfHTTP)
	mux.HandleFunc("GET /api/library", a.libraryList)
	mux.HandleFunc("POST /api/library", a.libraryUpload)
	mux.HandleFunc("PUT /api/library", a.libraryUpdate)
	mux.HandleFunc("GET /api/library/file", a.libraryFile)
	mux.HandleFunc("GET /api/library/import", a.libraryImportPreview)
	mux.HandleFunc("POST /api/library/import", a.libraryImport)
	mux.HandleFunc("POST /api/library/share", a.libraryShare)
	mux.HandleFunc("GET /api/runs/{id}/research", a.libraryRunResearch)
	mux.HandleFunc("GET /api/runs/{id}/next-preview", a.nextPreviewHTTP)
	mux.HandleFunc("GET /api/workflow", a.getWorkflowHTTP)
	mux.HandleFunc("GET /api/runs/{id}/processing", a.processingHTTP)
	sub, _ := fs.Sub(assets, "web/dist")
	files := http.FileServerFS(sub)
	guarded := a.guard(mux)
	return securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/auth/login":
				a.login(w, r)
				return
			case "/auth/callback":
				a.callback(w, r)
				return
			}
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && publicAssetPath(r.URL.Path) {
			files.ServeHTTP(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	}))
}
func (a *App) managedCampaignAllowed(id string) bool {
	if a.cfg.LocalInbox == "" {
		return true
	}
	return slices.Contains(a.cfg.LocalCampaigns, id)
}
func (a *App) localManagedAllowed(r Run, data RunData) bool {
	if !data.LocalInbox {
		return true
	}
	if a.cfg.LocalInbox == "" {
		return false
	}
	if a.managedCampaignAllowed(r.CampaignID) {
		return true
	}
	for _, id := range a.cfg.LocalCampaigns {
		if r.CampaignID == "test-"+hash([]byte(id)) {
			return true
		}
	}
	return false
}
func (a *App) managedRecording(r Run, data RunData) bool {
	if data.SourceHash == "" {
		return false
	}
	if data.ManualUpload {
		return !r.Private && !r.Standalone && !data.LocalInbox && data.LinkedCampaignID != "" && linkedID(r.CampaignID) && r.CampaignID == data.LinkedCampaignID && data.DriveID == "" && data.DriveRevision == "" && data.DriveParent == ""
	}
	if data.LocalInbox {
		return data.DriveID == "" && data.DriveRevision == "" && data.DriveParent == "" && a.localManagedAllowed(r, data)
	}
	return data.DriveID != "" && data.DriveRevision != ""
}
func (a *App) scanConfigured() bool {
	c := a.cfg
	if c.LocalInbox != "" {
		if validateLocalConfig(c) != nil {
			return false
		}
		for _, v := range []string{c.SchedulerURL, c.SchedulerTokenFile} {
			if strings.TrimSpace(v) == "" {
				return false
			}
		}
		return validLocalManagedDate(c.FirstManagedDate)
	}
	if len(c.LocalCampaigns) > 0 {
		return false
	}
	for _, v := range []string{c.SchedulerURL, c.SchedulerTokenFile, c.FirstManagedDate, c.DriveFolder, c.DriveClientFile, c.DriveTokenFile} {
		if strings.TrimSpace(v) == "" {
			return false
		}
	}
	return true
}
func (a *App) snapshot(w http.ResponseWriter, r *http.Request) {
	session, ok := requestSession(r)
	if !ok {
		problem(w, 401, "Authentication required")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	runs, e := a.runs()
	if e != nil {
		problem(w, 500, "Snapshot unavailable")
		return
	}
	for i := range runs {
		runs[i] = a.publicRun(runs[i])
	}
	var seq int64
	if e = a.db.QueryRow(`SELECT COALESCE(MAX(sequence),0) FROM events`).Scan(&seq); e != nil {
		problem(w, 500, "Snapshot unavailable")
		return
	}
	ev, e := a.events(max(0, seq-500), 500)
	if e != nil {
		problem(w, 500, "Activity unavailable")
		return
	}
	_, rev, e := a.currentModels()
	if e != nil {
		problem(w, 500, "Model revision unavailable")
		return
	}
	respond(w, map[string]any{"runs": runs, "events": ev, "sequence": seq, "nextScan": a.nextScan(time.Now()).Format(time.RFC3339), "csrf": session.csrf, "modelsRevision": rev, "testMode": a.testModeEnabled(), "testModeBlocked": a.testModeBlockedLocked(), "automation": a.cfg.Automation, "scanning": a.scanning, "scanConfigured": a.scanConfigured()})
}

func (a *App) putTestMode(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if decode(w, r, &raw) != nil {
		problem(w, 400, "Test mode must be true or false")
		return
	}
	value := strings.TrimSpace(string(raw))
	if value != "true" && value != "false" {
		problem(w, 400, "Test mode must be true or false")
		return
	}
	enabled := value == "true"
	a.mu.Lock()
	defer a.mu.Unlock()
	if reason := a.testModeWorkBlockedLocked(); reason != "" {
		problem(w, 409, reason)
		return
	}
	a.progressMu.Lock()
	defer a.progressMu.Unlock()
	if len(a.progressPending) > 0 {
		problem(w, 409, testModeProgressBusy)
		return
	}
	detail := "Operator disabled test mode"
	if enabled {
		detail = "Operator enabled test mode"
	}
	tx, err := a.db.Begin()
	if err != nil {
		problem(w, 500, "Test mode not saved")
		return
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, testModeSettingKey, value); err != nil {
		problem(w, 500, "Test mode not saved")
		return
	}
	if _, err = tx.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`, "", stamp(), "test mode", detail); err != nil {
		problem(w, 500, "Test mode not saved")
		return
	}
	if err = tx.Commit(); err != nil {
		problem(w, 500, "Test mode not saved")
		return
	}
	a.setTestModeOverride(enabled)
	respond(w, map[string]any{"testMode": enabled, "testModeBlocked": ""})
}
func (a *App) stream(w http.ResponseWriter, r *http.Request) {
	session, ok := requestSession(r)
	if !ok {
		problem(w, 401, "Authentication required")
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		problem(w, 500, "Event stream unavailable")
		return
	}
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if after == 0 {
		after, _ = strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	fl := w.(http.Flusher)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		rows, e := a.events(after, 200)
		if e != nil {
			return
		}
		if _, e = fmt.Fprint(w, ": contact\n\n"); e != nil {
			return
		}
		for _, v := range rows {
			b, _ := json.Marshal(v)
			if _, e = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", v.Sequence, b); e != nil {
				return
			}
			after = v.Sequence
		}
		fl.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if !a.sessionActive(session.id) {
				return
			}
		}
	}
}

func (a *App) nextScan(now time.Time) time.Time {
	n := now.In(a.loc)
	target := a.cfg.Nightly
	last := a.lastNight()
	for i := 0; i < 3*24*60; i++ {
		v := n.Truncate(time.Minute).Add(time.Duration(i) * time.Minute)
		if v.Format("15:04") >= target && v.Format("2006-01-02") != last {
			return v
		}
	}
	return n.Add(24 * time.Hour)
}
func (a *App) lastNight() string {
	var s string
	_ = a.db.QueryRow(`SELECT value FROM settings WHERE key='nightly'`).Scan(&s)
	return s
}
func (a *App) nightly(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if a.cfg.Automation {
			n := time.Now().In(a.loc)
			if n.Format("15:04") >= a.cfg.Nightly {
				a.mu.Lock()
				date := n.Format("2006-01-02")
				if date != a.lastNight() && !a.scanning {
					if _, e := a.db.Exec(`INSERT INTO settings VALUES('nightly',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, date); e == nil {
						a.startScanLocked()
					}
				}
				a.mu.Unlock()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
func (a *App) scanHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.scanConfigured() {
		problem(w, http.StatusConflict, "Manual scan requires Scheduler URL and token file, first managed date, and either Drive folder, client and token files or a valid local inbox and campaign allowlist to be configured")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	already := a.scanning
	if !already {
		a.startScanLocked()
	}
	respond(w, map[string]any{"running": true, "existing": already})
}
func (a *App) startScanLocked() {
	a.scanning = true
	go func() {
		defer func() { a.mu.Lock(); a.scanning = false; a.mu.Unlock() }()
		a.event("", "scan", "Scan started")
		if e := a.scan(); e != nil {
			a.event("", "attention", "Scan stopped: "+e.Error())
		} else {
			a.event("", "scan", "Scan finished")
		}
	}()
}
func main() {
	path := os.Getenv("CHRONICLER_CONFIG")
	if path == "" {
		path = "/config/config.toml"
	}
	b, e := os.ReadFile(path)
	if e != nil {
		log.Fatal("configuration unavailable")
	}
	c := Config{TestMode: true}
	if e = toml.Unmarshal(b, &c); e != nil {
		log.Fatal("invalid configuration")
	}
	if len(os.Args) > 1 {
		if len(os.Args) != 2 || os.Args[1] != "authorize-drive" {
			log.Fatal("usage: gm-chronicler [authorize-drive]")
		}
		if e = authorizeDrive(c); e != nil {
			log.Fatal("Drive authorization failed: ", e)
		}
		return
	}
	a, e := openApp(c)
	if e != nil {
		log.Fatal("startup failed: ", e)
	}
	defer a.close()
	go a.nightly(context.Background())
	server := &http.Server{Addr: a.cfg.Listen, Handler: a.routes(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Print("GM Chronicler ready")
	if e = server.ListenAndServe(); e != nil {
		log.Fatal("HTTP service stopped")
	}
}
