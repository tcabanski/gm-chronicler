// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gm-chronicler/internal/driveauth"
)

const driveArchiveLimit = 4 << 30
const driveDownloadTimeout = 15 * time.Minute

// Drive source identity uses an immutable binary revision, never a mutable file download.
type DriveFile struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	MimeType       string   `json:"mimeType"`
	HeadRevisionID string   `json:"headRevisionId"`
	MD5Checksum    string   `json:"md5Checksum"`
	SHA256Checksum string   `json:"sha256Checksum"`
	Size           string   `json:"size"`
	ModifiedTime   string   `json:"modifiedTime"`
	Parents        []string `json:"parents"`
}

type DriveClient struct {
	http   *integrationHTTP
	source *driveauth.Source
}

func NewDriveClient(base, token string) (*DriveClient, error) {
	h, err := newIntegrationHTTP("drive", base, "Bearer "+token)
	if err != nil {
		return nil, err
	}
	return &DriveClient{http: h}, nil
}

func validDriveID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-')
	}) == -1
}

func validDriveSHA(digest string) bool {
	_, err := hex.DecodeString(digest)
	return len(digest) == 64 && err == nil
}

func driveTokenPath(c Config) (string, error) {
	if c.State == "" {
		return "", errors.New("Drive requires private state directory")
	}
	if c.DriveTokenFile == "" {
		return filepath.Join(c.State, "drive-token.json"), nil
	}
	state, e := filepath.Abs(c.State)
	if e != nil {
		return "", errors.New("invalid Drive state path")
	}
	token, e := filepath.Abs(c.DriveTokenFile)
	if e != nil || !strings.HasPrefix(token, strings.TrimRight(state, string(filepath.Separator))+string(filepath.Separator)) {
		return "", errors.New("Drive token file must be under state directory")
	}
	return c.DriveTokenFile, nil
}

func (a *App) drive() (*DriveClient, error) {
	if !validDriveID(a.cfg.DriveFolder) || a.cfg.DriveClientFile == "" {
		return nil, errors.New("Drive connection not configured")
	}
	path, err := driveTokenPath(a.cfg)
	if err != nil {
		return nil, err
	}
	a.driveMu.Lock()
	defer a.driveMu.Unlock()
	if a.driveAuth == nil {
		source, err := driveauth.New(a.cfg.DriveClientFile, path)
		if err != nil {
			return nil, err
		}
		a.driveAuth = source
	}
	d, err := NewDriveClient("https://www.googleapis.com/drive/v3", "")
	if err == nil {
		d.source = a.driveAuth
	}
	return d, err
}

func authorizeDrive(c Config) error {
	path, err := driveTokenPath(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.State, 0700); err != nil {
		return errors.New("Cannot create private Drive state")
	}
	if info, err := os.Lstat(c.State); err != nil || !info.IsDir() || os.Chmod(c.State, 0700) != nil {
		return errors.New("Unsafe Drive state directory")
	}
	// Do not overwrite the persistent source while a running app may refresh it.
	lock, err := os.OpenFile(filepath.Join(c.State, "instance.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errors.New("Cannot lock Drive state")
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("Stop Chronicler before authorizing Drive")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	return driveauth.Authorize(ctx, c.DriveClientFile, path, os.Stdout)
}

// Authenticate each request so a long scan cannot use an expired access token.
func (d *DriveClient) authenticated(ctx context.Context) (integrationHTTP, error) {
	h := *d.http
	if d.source != nil {
		token, err := d.source.Token(ctx)
		if err != nil {
			return h, err
		}
		h.auth = "Bearer " + token
	}
	return h, nil
}

func (d *DriveClient) ListFiles(ctx context.Context, folderID string) ([]DriveFile, error) {
	if !validDriveID(folderID) {
		return nil, errors.New("drive invalid folder ID")
	}
	query := url.Values{
		"q":        {"'" + folderID + "' in parents and trashed = false"},
		"fields":   {"nextPageToken,files(id,name,mimeType,headRevisionId,md5Checksum,sha256Checksum,size,modifiedTime,parents)"},
		"pageSize": {"1000"}, "supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"},
	}
	out := []DriveFile{}
	seen := map[string]bool{}
	for range integrationPageLimit {
		var page struct {
			Files         []DriveFile `json:"files"`
			NextPageToken string      `json:"nextPageToken"`
		}
		h, err := d.authenticated(ctx)
		if err != nil {
			return nil, err
		}
		if err := h.json(ctx, http.MethodGet, "/files?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, file := range page.Files {
			if !validDriveID(file.ID) || len(file.Parents) != 1 || file.Parents[0] != folderID {
				return nil, errors.New("drive invalid file ID or parent")
			}
		}
		out = append(out, page.Files...)
		if page.NextPageToken == "" {
			return out, nil
		}
		if seen[page.NextPageToken] {
			return nil, errors.New("drive repeated page token")
		}
		seen[page.NextPageToken] = true
		query.Set("pageToken", page.NextPageToken)
	}
	return nil, errors.New("drive file page limit exceeded")
}

// FreezeRevision streams a binary revision into an owned private file, avoiding audio in RAM.
func (d *DriveClient) FreezeRevision(ctx context.Context, file DriveFile, dst io.Writer) (string, error) {
	if !validDriveID(file.ID) || !validDriveID(file.HeadRevisionID) || !validDriveSHA(file.SHA256Checksum) {
		return "", errors.New("drive immutable revision and provider SHA-256 required")
	}
	size, e := strconv.ParseInt(file.Size, 10, 64)
	if e != nil || size <= 0 || size > driveArchiveLimit {
		return "", errors.New("drive invalid archive size")
	}
	ctx, cancel := context.WithTimeout(ctx, driveDownloadTimeout)
	defer cancel()
	h, e := d.authenticated(ctx)
	if e != nil {
		return "", e
	}
	endpoint := h.base + "/files/" + url.PathEscape(file.ID) + "/revisions/" + url.PathEscape(file.HeadRevisionID) + "?alt=media"
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return "", errors.New("drive invalid request")
	}
	req.Header.Set("Authorization", h.auth)
	client := *h.client
	client.Timeout = driveDownloadTimeout
	resp, e := client.Do(req)
	if e != nil {
		return "", errors.New("drive revision download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		// Drive may require Keep Forever for revision media. Current media is
		// safe only when it matches the frozen provider size and SHA-256 below.
		resp.Body.Close()
		req, e = http.NewRequestWithContext(ctx, http.MethodGet, h.base+"/files/"+url.PathEscape(file.ID)+"?alt=media", nil)
		if e != nil {
			return "", errors.New("drive invalid request")
		}
		req.Header.Set("Authorization", h.auth)
		resp, e = client.Do(req)
		if e != nil {
			return "", errors.New("drive archive download failed")
		}
		defer resp.Body.Close()
	}
	if resp.StatusCode != 200 {
		return "", errors.New("drive archive download rejected")
	}
	sha, md := sha256.New(), md5.New()
	n, e := io.Copy(io.MultiWriter(dst, sha, md), io.LimitReader(resp.Body, size))
	digest := fmt.Sprintf("%x", sha.Sum(nil))
	if e != nil || n != size || !strings.EqualFold(file.SHA256Checksum, digest) || file.MD5Checksum != "" && !strings.EqualFold(file.MD5Checksum, fmt.Sprintf("%x", md.Sum(nil))) {
		return "", errors.New("drive revision content mismatch")
	}
	// Check for trailing bytes without writing past the declared archive size.
	var extra [1]byte
	if _, tail := io.ReadFull(resp.Body, extra[:]); tail != io.EOF {
		return "", errors.New("drive revision content mismatch")
	}
	return digest, nil
}

const driveTrashDestination = "Drive trash"

func driveCleanupReady(r Run, data RunData) bool {
	if data.LocalInbox || data.ManualUpload || r.Standalone || !r.Approved || r.Attempt < 1 || receiptState(r, "Vault") != "verified" || receiptState(r, schedulerResultDestination) != "verified" {
		return false
	}
	notes := receiptState(r, schedulerNotesDestination)
	if data.Settings.NotesDelivery && notes != "verified" || !data.Settings.NotesDelivery && notes != "skipped" {
		return false
	}
	var next *SchedulerSession
	if json.Unmarshal(data.Next, &next) != nil {
		return false
	}
	nextContent := receiptState(r, "Scheduler next content")
	needsUpdate := next != nil && (data.Settings.UpdateNextTitle && !next.Content.TitleManual || data.Settings.UpdateNextTeaser && !next.Content.TeaserManual)
	if nextContent != "verified" && (nextContent != "skipped" || needsUpdate) {
		return false
	}
	foundry := receiptState(r, "Foundry")
	return foundry == "verified" || foundry == "skipped" && (!data.Settings.FoundryPosting || next == nil)
}

// Trash only after verified delivery. Retain the frozen private archive either way.
func (a *App) trashAfterDelivery(r *Run) error {
	if r.Private || r.Standalone || a.testModeEnabled() {
		return nil
	}
	data, err := runData(*r)
	if err != nil {
		return err
	}
	if data.ManualUpload {
		return a.receipt(r, driveTrashDestination, "skipped", "Manual upload sources are never cleaned up")
	}
	if receiptState(*r, driveTrashDestination) == "verified" {
		return nil
	}
	if data.LocalInbox {
		return a.receipt(r, driveTrashDestination, "skipped", "Local inbox sources are never cleaned up")
	}
	if !a.cfg.TrashAfterDelivery {
		return a.receipt(r, driveTrashDestination, "skipped", "Drive cleanup disabled")
	}
	if !driveCleanupReady(*r, data) {
		return a.receipt(r, driveTrashDestination, "skipped", "Not all required deliveries verified; source retained")
	}
	if !validDriveID(data.DriveID) || !validDriveID(data.DriveParent) || data.DriveParent != a.cfg.DriveFolder || !validDriveID(data.DriveRevision) || !validDriveSHA(data.SourceHash) {
		return errors.New("Frozen Drive identity unavailable or changed; source retained")
	}
	if err := a.verifySource(*r); err != nil {
		return err
	}
	d, err := a.drive()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	token, err := d.source.Token(ctx)
	if err != nil {
		return err
	}
	if err := a.receipt(r, driveTrashDestination, "intent", "Verified source cleanup reserved"); err != nil {
		return err
	}
	if err := driveauth.TrashVerified(ctx, token, data.DriveID, data.DriveParent, data.SourceHash); err != nil {
		// Retrying is safe: TrashVerified checks current identity and treats an
		// already-trashed matching file as success. Never force a mutation.
		if saveErr := a.receipt(r, driveTrashDestination, "held", "Drive cleanup not confirmed; inspect source"); saveErr != nil {
			return saveErr
		}
		return err
	}
	return a.receipt(r, driveTrashDestination, "verified", "Matching Drive archive moved to trash; local frozen copy retained")
}
