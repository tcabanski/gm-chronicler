// SPDX-License-Identifier: GPL-3.0-or-later

package driveauth

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const filesURL = "https://www.googleapis.com/drive/v3/files/"
const fileFields = "id,name,mimeType,parents,sha256Checksum,trashed,shared,ownedByMe,capabilities(canTrash),shortcutDetails"

type driveFile struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	MIME         string   `json:"mimeType"`
	Parents      []string `json:"parents"`
	SHA256       string   `json:"sha256Checksum"`
	Trashed      *bool    `json:"trashed"`
	Shared       *bool    `json:"shared"`
	OwnedByMe    bool     `json:"ownedByMe"`
	Capabilities struct {
		CanTrash bool `json:"canTrash"`
	} `json:"capabilities"`
	ShortcutDetails *struct{} `json:"shortcutDetails"`
}

func validID(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validDigest(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil
}

func (f driveFile) verify(id, parent, digest string) error {
	if f.ID != id || len(f.Parents) != 1 || f.Parents[0] != parent || !validDigest(f.SHA256) || !strings.EqualFold(f.SHA256, digest) {
		return errors.New("Drive file identity, parent or checksum mismatch")
	}
	if f.Shared == nil || *f.Shared || !f.OwnedByMe || f.ShortcutDetails != nil || f.Trashed == nil {
		return errors.New("Drive file ownership, sharing or trash state unsafe")
	}
	// Craig delivers ZIP archives; fail closed on all other file types.
	if len(f.Name) <= len(".zip") || !strings.HasSuffix(strings.ToLower(f.Name), ".zip") || (f.MIME != "application/zip" && f.MIME != "application/x-zip-compressed") {
		return errors.New("Drive file is not a ZIP archive")
	}
	return nil
}

func strongETag(s string) bool {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	for _, c := range []byte(s[1 : len(s)-1]) {
		if c < 0x21 || c == '"' || c == 0x7f {
			return false
		}
	}
	return true
}

func driveRequest(ctx context.Context, method, token, id, etag string) (driveFile, string, error) {
	var file driveFile
	endpoint := filesURL + id + "?" + url.Values{"fields": {fileFields}}.Encode()
	var body *strings.Reader
	if method == http.MethodPatch {
		body = strings.NewReader(`{"trashed":true}`)
	} else {
		body = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return file, "", errors.New("cannot create Drive request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cache-Control", "no-cache")
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("If-Match", etag)
	}
	resp, err := send(req)
	if err != nil {
		return file, "", err
	}
	defer resp.Body.Close()
	if err := decode(resp.Body, &file); err != nil {
		return file, "", err
	}
	return file, resp.Header.Get("ETag"), nil
}

// TrashVerified moves only the specified, owned, unshared ZIP to the trash
// after checking its parent and SHA-256. It never permanently deletes a file.
// An already-trashed matching file is a successful no-op. A strong ETag is
// required for mutation; a fresh GET must confirm the resulting trash state.
func TrashVerified(ctx context.Context, token string, fileID, parentFolderID, sha256Hex string) error {
	if !validBearer(token) || !validID(fileID) || !validID(parentFolderID) || !validDigest(sha256Hex) {
		return errors.New("invalid Drive token, file ID, parent ID or SHA-256")
	}
	file, etag, err := driveRequest(ctx, http.MethodGet, token, fileID, "")
	if err != nil {
		return err
	}
	if err := file.verify(fileID, parentFolderID, sha256Hex); err != nil {
		return err
	}
	if *file.Trashed {
		return nil
	}
	if !file.Capabilities.CanTrash || !strongETag(etag) {
		return errors.New("Drive file cannot be conditionally trashed")
	}
	if _, _, err := driveRequest(ctx, http.MethodPatch, token, fileID, etag); err != nil {
		return err
	}
	file, _, err = driveRequest(ctx, http.MethodGet, token, fileID, "")
	if err != nil {
		return err
	}
	if err := file.verify(fileID, parentFolderID, sha256Hex); err != nil {
		return err
	}
	if !*file.Trashed {
		return errors.New("Drive trash not confirmed")
	}
	return nil
}
