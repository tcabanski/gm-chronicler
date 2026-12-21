// SPDX-License-Identifier: GPL-3.0-or-later

package driveauth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type credentials struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
}

type savedToken struct {
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry"`
}

const maxJSON = 1 << 20

func decode(r io.Reader, dst any) error {
	b, err := io.ReadAll(io.LimitReader(r, maxJSON+1))
	if err != nil || len(b) > maxJSON || json.Unmarshal(b, dst) != nil {
		return errors.New("invalid or oversized JSON")
	}
	return nil
}

// Reject parent traversals before filepath.Abs can clean away a symlink.
func absolutePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("missing file path")
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return "", errors.New("parent traversal in credential path")
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New("invalid file path")
	}
	return abs, nil
}

// Open the parent one component at a time, rejecting symlinks and anchoring
// subsequent operations to directory handles rather than mutable path strings.
// ponytail: use a caller-controlled directory; portable rename cannot atomically
// require that an existing destination is not a symlink under hostile writers.
func fileRoot(path string) (*os.Root, string, error) {
	abs, err := absolutePath(path)
	if err != nil {
		return nil, "", errors.New("invalid file path")
	}
	parent, name := filepath.Dir(abs), filepath.Base(abs)
	volume := filepath.VolumeName(parent) + string(filepath.Separator)
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, "", errors.New("cannot open file directory")
	}
	for _, part := range strings.Split(strings.TrimPrefix(parent, volume), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		before, err := root.Lstat(part)
		if err != nil || !before.IsDir() {
			root.Close()
			return nil, "", errors.New("unsafe file directory")
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, "", errors.New("cannot open file directory")
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			next.Close()
			return nil, "", errors.New("file directory changed")
		}
		root = next
	}
	return root, name, nil
}

func regular(root *os.Root, name string, private bool) (os.FileInfo, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil || !info.Mode().IsRegular() || (private && info.Mode() != 0600) {
		return nil, errors.New("unsafe file (token must be regular and mode 0600)")
	}
	return info, nil
}

func readFile(path string, private bool, dst any) error {
	root, name, err := fileRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	before, err := regular(root, name, private)
	if err != nil {
		return err
	}
	f, err := root.Open(name)
	if err != nil {
		return errors.New("cannot open credential file")
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || (private && after.Mode() != 0600) {
		return errors.New("credential file changed")
	}
	return decode(f, dst)
}

func loadClient(path string) (credentials, error) {
	var data struct {
		Installed credentials `json:"installed"`
	}
	if err := readFile(path, false, &data); err != nil {
		return credentials{}, err
	}
	if strings.TrimSpace(data.Installed.ID) == "" || strings.TrimSpace(data.Installed.Secret) == "" {
		return credentials{}, errors.New("installed OAuth client ID and secret required")
	}
	return data.Installed, nil
}

func checkTokenFile(path string) error {
	root, name, err := fileRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = regular(root, name, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func saveToken(path string, token savedToken) error {
	root, name, err := fileRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := regular(root, name, true); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return errors.New("cannot generate temporary filename")
	}
	tmp := ".driveauth-" + hex.EncodeToString(random[:])
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create temporary token file")
	}
	defer root.Remove(tmp)
	defer f.Close()
	if f.Chmod(0600) != nil || json.NewEncoder(f).Encode(token) != nil || f.Sync() != nil || f.Close() != nil {
		return errors.New("cannot write token file")
	}
	if _, err := regular(root, name, true); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		return errors.New("cannot replace token file")
	}
	dir, err := root.Open(".")
	if err != nil {
		return errors.New("cannot open token directory for sync")
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return errors.New("cannot sync token directory")
	}
	return nil
}
