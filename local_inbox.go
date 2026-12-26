// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func openLocalInboxRoot(dir string) (*os.Root, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("local_inbox must be an absolute directory")
	}
	clean := filepath.Clean(dir)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean {
		return nil, errors.New("local_inbox must be an existing non-symlink directory")
	}
	info, err := os.Lstat(clean)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("local_inbox must be an existing non-symlink directory")
	}
	root, err := os.OpenRoot(clean)
	if err != nil {
		return nil, errors.New("local_inbox is unavailable")
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errors.New("local_inbox is unavailable")
	}
	return root, nil
}

func validLocalManagedDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func validateLocalConfig(c Config) error {
	if c.LocalInbox == "" {
		if len(c.LocalCampaigns) > 0 {
			return errors.New("local_campaigns requires local_inbox")
		}
		return nil
	}
	root, err := openLocalInboxRoot(c.LocalInbox)
	if err != nil {
		return err
	}
	defer root.Close()
	if len(c.LocalCampaigns) == 0 {
		return errors.New("local_inbox requires explicit local_campaigns Scheduler IDs")
	}
	seen := make(map[string]bool, len(c.LocalCampaigns))
	for _, id := range c.LocalCampaigns {
		if !linkedID(id) || seen[id] {
			return errors.New("local_campaigns requires unique explicit Scheduler campaign IDs")
		}
		seen[id] = true
	}
	if strings.TrimSpace(c.DriveFolder) != "" {
		return errors.New("local_inbox and drive_folder are mutually exclusive")
	}
	if c.TrashAfterDelivery {
		return errors.New("trash_after_delivery cannot be used with local_inbox")
	}
	return nil
}

type localScanBackend struct {
	root *os.Root
}

func (b *localScanBackend) list(ctx context.Context) ([]scanEntry, error) {
	if ctx.Err() != nil {
		return nil, errors.New("Local inbox scan cancelled")
	}
	dir, err := b.root.Open(".")
	if err != nil {
		return nil, errors.New("Local inbox unavailable")
	}
	defer dir.Close()
	children, err := dir.ReadDir(-1)
	if err != nil {
		return nil, errors.New("Local inbox unavailable")
	}
	out := []scanEntry{}
	for _, child := range children {
		if ctx.Err() != nil {
			return nil, errors.New("Local inbox scan cancelled")
		}
		name := child.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".zip") {
			continue
		}
		info, err := b.root.Lstat(name)
		if err != nil {
			return nil, errors.New("Local inbox archive unavailable")
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("Local inbox archives must be regular files")
		}
		if info.Size() <= 0 || info.Size() > driveArchiveLimit {
			return nil, errors.New("Local inbox archive size is outside supported limits")
		}
		out = append(out, scanEntry{Name: name, ModifiedTime: info.ModTime().UTC().Format(time.RFC3339Nano), Local: true, LocalInfo: info})
	}
	return out, nil
}

func (b *localScanBackend) freeze(ctx context.Context, x scanEntry, dst io.Writer) (string, error) {
	if x.Name == "" || filepath.Base(x.Name) != x.Name || x.Name == "." || x.Name == ".." || !strings.HasSuffix(strings.ToLower(x.Name), ".zip") {
		return "", errors.New("Local inbox archive invalid")
	}
	if ctx.Err() != nil {
		return "", errors.New("Local inbox snapshot cancelled")
	}
	snap := x.LocalInfo
	if snap == nil || !snap.Mode().IsRegular() || snap.Size() <= 0 || snap.Size() > driveArchiveLimit {
		return "", errors.New("Local inbox archive unavailable")
	}
	before, err := b.root.Lstat(x.Name)
	if err != nil || !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("Local inbox archive unavailable")
	}
	if before.Size() <= 0 || before.Size() > driveArchiveLimit {
		return "", errors.New("Local inbox archive size is outside supported limits")
	}
	if !os.SameFile(snap, before) || before.Size() != snap.Size() || !before.ModTime().Equal(snap.ModTime()) {
		return "", errors.New("Local inbox archive changed before snapshot")
	}
	f, err := b.root.OpenFile(x.Name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errors.New("Local inbox archive cannot be opened safely")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(snap, opened) || opened.Size() != snap.Size() || !opened.ModTime().Equal(snap.ModTime()) {
		return "", errors.New("Local inbox archive changed before snapshot")
	}
	size := opened.Size()
	digest := sha256.New()
	buf := make([]byte, 64<<10)
	var copied int64
	for copied < size {
		if ctx.Err() != nil {
			return "", errors.New("Local inbox snapshot cancelled")
		}
		chunk := buf
		if remaining := size - copied; int64(len(chunk)) > remaining {
			chunk = chunk[:int(remaining)]
		}
		n, readErr := f.Read(chunk)
		if n > 0 {
			if ctx.Err() != nil {
				return "", errors.New("Local inbox snapshot cancelled")
			}
			if _, err := dst.Write(chunk[:n]); err != nil {
				return "", errors.New("Local inbox snapshot write failed")
			}
			_, _ = digest.Write(chunk[:n])
			copied += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil || n == 0 {
			return "", errors.New("Local inbox snapshot read failed")
		}
	}
	if copied != size {
		return "", errors.New("Local inbox archive changed during snapshot")
	}
	if ctx.Err() != nil {
		return "", errors.New("Local inbox snapshot cancelled")
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) || after.Size() != size || !after.ModTime().Equal(opened.ModTime()) {
		return "", errors.New("Local inbox archive changed during snapshot")
	}
	pathAfter, err := b.root.Lstat(x.Name)
	if err != nil || !pathAfter.Mode().IsRegular() || !os.SameFile(before, pathAfter) || pathAfter.Size() != size || !pathAfter.ModTime().Equal(before.ModTime()) {
		return "", errors.New("Local inbox archive changed during snapshot")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
