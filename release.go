// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

// ReleasePlan is the immutable, serializable snapshot to persist before asking
// for approval. An empty BaseHash denotes a destination that did not exist.
type ReleasePlan struct {
	ID            string        `json:"id"`
	Vault         string        `json:"vault"`
	Files         []ReleaseFile `json:"files"`
	ChroniclePath string        `json:"chroniclePath,omitempty"`
}

type ReleaseFile struct {
	Path     string `json:"path"`
	BaseHash string `json:"baseHash"`
	Data     []byte `json:"data"`
}

type releaseJournal struct {
	Plan ReleasePlan `json:"plan"`
	Done bool        `json:"done"`
}

var ErrReleaseConflict = errors.New("release destination changed since preparation")

func releaseHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func releasePath(path string) bool {
	return filepath.IsLocal(path) && path != "." && filepath.Clean(path) == path && !strings.ContainsAny(path, "\\\x00") && !strings.HasPrefix(filepath.Base(path), ".chronicler-")
}

// Open each component without accepting symlinks. Rooted handles keep reads
// and writes bound to the opened directories, rather than re-resolving paths.
func releaseParent(root *os.Root, path string, create bool) (*os.Root, string, error) {
	if !releasePath(path) {
		return nil, "", fmt.Errorf("invalid release path %q", path)
	}
	parts := strings.Split(path, string(filepath.Separator))
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, "", err
	}
	for _, part := range parts[:len(parts)-1] {
		info, err := parent.Lstat(part)
		if create && errors.Is(err, os.ErrNotExist) {
			err = parent.Mkdir(part, 0755)
			if err == nil || errors.Is(err, os.ErrExist) {
				info, err = parent.Lstat(part)
			}
		}
		if err != nil {
			parent.Close()
			return nil, "", err
		}
		if !info.IsDir() {
			parent.Close()
			return nil, "", fmt.Errorf("unsafe release directory %q", part)
		}
		if create {
			if err := syncReleaseDir(parent); err != nil {
				parent.Close()
				return nil, "", err
			}
		}
		next, err := parent.OpenRoot(part)
		parent.Close()
		if err != nil {
			return nil, "", err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, "", ErrReleaseConflict
		}
		parent = next
	}
	return parent, parts[len(parts)-1], nil
}

func syncReleaseDir(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func readReleaseFile(root *os.Root, name string) ([]byte, string, os.FileMode, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", 0644, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, "", 0, fmt.Errorf("unsafe release file %q", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", 0, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, "", 0, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, "", 0, ErrReleaseConflict
	}
	data, err := io.ReadAll(f)
	return data, releaseHash(data), info.Mode().Perm(), err
}

func snapshotReleaseFile(root *os.Root, path string) ([]byte, string, error) {
	parent, name, err := releaseParent(root, path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	defer parent.Close()
	data, hash, _, err := readReleaseFile(parent, name)
	return data, hash, err
}

func validateReleasePlan(plan ReleasePlan) error {
	if plan.ID == "" || !filepath.IsAbs(plan.Vault) || filepath.Clean(plan.Vault) != plan.Vault || len(plan.Files) < 2 {
		return errors.New("invalid release plan")
	}
	paths := make(map[string]bool)
	for _, f := range plan.Files {
		if !releasePath(f.Path) || paths[f.Path] {
			return fmt.Errorf("invalid or duplicate release path %q", f.Path)
		}
		if f.BaseHash != "" {
			if decoded, err := hex.DecodeString(f.BaseHash); err != nil || len(decoded) != sha256.Size {
				return errors.New("invalid release base hash")
			}
		}
		paths[f.Path] = true
	}
	if plan.ChroniclePath != "" && (!paths[plan.ChroniclePath] || !chronicleFilename(filepath.Base(plan.ChroniclePath))) {
		return errors.New("invalid chronicle release path")
	}
	for path := range paths {
		for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
			if paths[parent] {
				return errors.New("release path is both file and directory")
			}
		}
	}
	return nil
}

// PrepareRelease reads the original destination hashes without changing the
// vault. Full markdown is preserved byte for byte; the aggregate includes a
// stable release marker and the same markdown, exactly once per release ID.
func PrepareRelease(vault, id, fullPath, aggregatePath string, markdown []byte, optional map[string][]byte) (ReleasePlan, error) {
	if id == "" || len(markdown) == 0 || !utf8.Valid(markdown) || !releasePath(fullPath) || !releasePath(aggregatePath) || fullPath == aggregatePath {
		return ReleasePlan{}, errors.New("invalid canonical release")
	}
	vault, err := filepath.Abs(vault)
	if err != nil {
		return ReleasePlan{}, err
	}
	root, err := openReleaseVault(vault)
	if err != nil {
		return ReleasePlan{}, err
	}
	defer root.Close()
	plan := ReleasePlan{ID: id, Vault: vault}
	paths := []string{fullPath, aggregatePath}
	for path := range optional {
		if path == fullPath || path == aggregatePath || !releasePath(path) {
			return ReleasePlan{}, fmt.Errorf("invalid optional path %q", path)
		}
		paths = append(paths, path)
	}
	sort.Strings(paths[2:])
	marker := []byte("<!-- gm-chronicler:" + releaseHash([]byte(id)) + " -->\n")
	if bytes.Contains(markdown, marker) {
		return ReleasePlan{}, errors.New("markdown contains release marker")
	}
	for _, path := range paths {
		base, hash, err := snapshotReleaseFile(root, path)
		if err != nil {
			return ReleasePlan{}, err
		}
		data := optional[path]
		switch path {
		case fullPath:
			data = markdown
		case aggregatePath:
			entry := append(bytes.Clone(marker), markdown...)
			if !bytes.HasSuffix(entry, []byte("\n")) {
				entry = append(entry, '\n')
			}
			if bytes.Contains(base, marker) {
				if bytes.Count(base, marker) != 1 || !bytes.Contains(base, entry) {
					return ReleasePlan{}, ErrReleaseConflict
				}
				data = base
			} else {
				data = bytes.Clone(base)
				if len(data) > 0 {
					if !bytes.HasSuffix(data, []byte("\n")) {
						data = append(data, '\n')
					}
					if !bytes.HasSuffix(data, []byte("\n\n")) {
						data = append(data, '\n')
					}
				}
				data = append(data, entry...)
			}
		}
		plan.Files = append(plan.Files, ReleaseFile{Path: path, BaseHash: hash, Data: bytes.Clone(data)})
	}
	return plan, validateReleasePlan(plan)
}

// writeReleaseFile stages and fsyncs in the destination directory, then atomically
// installs the complete file. New files use a no-clobber hard link.
func writeReleaseFile(root *os.Root, name, baseHash string, data []byte, mode os.FileMode) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	temp := ".chronicler-" + hex.EncodeToString(nonce[:])
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	_, current, _, err := readReleaseFile(root, name)
	if err != nil {
		return err
	}
	if current != baseHash {
		return ErrReleaseConflict
	}
	if baseHash == "" {
		if err = root.Link(temp, name); err == nil {
			err = root.Remove(temp)
		}
	} else {
		// ponytail: external editors do not take our lock; check the hash at
		// commit time. Filesystems do not expose a conditional rename by hash.
		err = root.Rename(temp, name)
	}
	if err != nil {
		return err
	}
	return syncReleaseDir(root)
}

// Check the base snapshot before creating a journal, then allow exact desired
// bytes only while rolling that journal forward or verifying completion.
func checkRelease(root *os.Root, plan ReleasePlan, allowBase, allowDesired bool) error {
	if err := checkChroniclePath(root, plan); err != nil {
		return err
	}
	for _, f := range plan.Files {
		_, current, err := snapshotReleaseFile(root, f.Path)
		if err != nil {
			return err
		}
		if !(allowDesired && current == releaseHash(f.Data)) && !(allowBase && current == f.BaseHash) {
			return fmt.Errorf("%w: %s", ErrReleaseConflict, f.Path)
		}
	}
	return nil
}

func openReleaseVault(vault string) (*os.Root, error) {
	resolved, err := filepath.EvalSymlinks(vault)
	if err != nil {
		return nil, err
	}
	if resolved != vault {
		return nil, errors.New("vault path now contains a symlink")
	}
	info, err := os.Lstat(vault)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(vault)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, ErrReleaseConflict
	}
	return root, nil
}

func VerifyRelease(plan ReleasePlan) error {
	if err := validateReleasePlan(plan); err != nil {
		return err
	}
	root, err := openReleaseVault(plan.Vault)
	if err != nil {
		return err
	}
	defer root.Close()
	return checkRelease(root, plan, false, true)
}

func releaseJournalName(id string) string { return "release-" + releaseHash([]byte(id)) + ".json" }

// Hold one process-wide filesystem lock for all releases sharing private state.
// It is automatically released on process death; the journal survives.
func withReleaseState(stateDir string, execute func(*os.Root) error) error {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("release state directory must be private")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return execute(root)
}

func validateReleaseState(state *os.Root, plan ReleasePlan) error {
	path, err := filepath.Abs(state.Name())
	if err != nil {
		return err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	vaultRel, err := filepath.Rel(path, plan.Vault)
	if err != nil {
		return err
	}
	stateRel, err := filepath.Rel(plan.Vault, path)
	if err != nil {
		return err
	}
	if filepath.IsLocal(vaultRel) || filepath.IsLocal(stateRel) {
		return errors.New("release state must be outside the vault")
	}
	return nil
}

func executeRelease(state *os.Root, name, journalHash string, journal releaseJournal) error {
	plan := journal.Plan
	if err := validateReleaseState(state, plan); err != nil {
		return err
	}
	if err := validateReleasePlan(plan); err != nil {
		return err
	}
	root, err := openReleaseVault(plan.Vault)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := checkRelease(root, plan, !journal.Done, true); err != nil || journal.Done {
		return err
	}
	for _, f := range plan.Files {
		if f.Path == plan.ChroniclePath {
			if err := checkChroniclePath(root, plan); err != nil {
				return err
			}
		}
		parent, name, err := releaseParent(root, f.Path, true)
		if err != nil {
			return err
		}
		_, current, mode, err := readReleaseFile(parent, name)
		if err == nil {
			if current == releaseHash(f.Data) {
				// A crash may have occurred after installation but before directory sync.
				err = syncReleaseDir(parent)
			} else if current != f.BaseHash {
				err = ErrReleaseConflict
			} else {
				err = writeReleaseFile(parent, name, f.BaseHash, f.Data, mode)
			}
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("publish %s: %w", f.Path, err)
		}
	}
	if err := checkRelease(root, plan, false, true); err != nil {
		return err
	}
	journal.Done = true
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	return writeReleaseFile(state, name, journalHash, data, 0600)
}

// PublishRelease records the approved exact plan durably before changing any
// vault file, then rolls forward. A retry cannot append an aggregate twice.
func PublishRelease(stateDir string, plan ReleasePlan) error {
	if err := validateReleasePlan(plan); err != nil {
		return err
	}
	return withReleaseState(stateDir, func(state *os.Root) error {
		if err := validateReleaseState(state, plan); err != nil {
			return err
		}
		name := releaseJournalName(plan.ID)
		previous, hash, _, err := readReleaseFile(state, name)
		if err != nil {
			return err
		}
		journal := releaseJournal{Plan: plan}
		if hash != "" {
			if err := syncReleaseDir(state); err != nil {
				return err
			}
			if err = json.Unmarshal(previous, &journal); err != nil {
				return err
			}
			want, _ := json.Marshal(plan)
			have, _ := json.Marshal(journal.Plan)
			if !bytes.Equal(want, have) {
				return errors.New("release ID already has a different approved plan")
			}
		} else {
			root, err := openReleaseVault(plan.Vault)
			if err != nil {
				return err
			}
			err = checkRelease(root, plan, true, false)
			root.Close()
			if err != nil {
				return err
			}
			data, err := json.Marshal(journal)
			if err != nil {
				return err
			}
			if err := writeReleaseFile(state, name, "", data, 0600); err != nil {
				return err
			}
			hash = releaseHash(data)
		}
		return executeRelease(state, name, hash, journal)
	})
}

// RecoverRelease resumes an explicitly approved release from its durable
// journal, without recomputing destination bases or accepting edited files.
func RecoverRelease(stateDir, id string) error {
	return withReleaseState(stateDir, func(state *os.Root) error {
		name := releaseJournalName(id)
		data, hash, _, err := readReleaseFile(state, name)
		if err != nil {
			return err
		}
		if hash == "" {
			return os.ErrNotExist
		}
		if err := syncReleaseDir(state); err != nil {
			return err
		}
		var journal releaseJournal
		if err := json.Unmarshal(data, &journal); err != nil {
			return err
		}
		if journal.Plan.ID != id {
			return errors.New("release journal ID mismatch")
		}
		return executeRelease(state, name, hash, journal)
	})
}

// RenderPDF embeds Go fonts and lays out markdown headings, paragraph/verse
// lines and page breaks without a browser or host font dependency.
func RenderPDF(title, text string) ([]byte, error) {
	if !utf8.ValidString(title) || !utf8.ValidString(text) || strings.TrimSpace(text) == "" {
		return nil, errors.New("invalid markdown for PDF")
	}
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.AddUTF8FontFromBytes("Go", "", goregular.TTF)
	pdf.AddUTF8FontFromBytes("Go", "B", gobold.TTF)
	pdf.SetMargins(20, 18, 20)
	pdf.SetAutoPageBreak(true, 18)
	pdf.SetTitle(title, true)
	pdf.AddPage()
	if title != "" && !strings.HasPrefix(strings.TrimSpace(text), "# "+title) {
		pdf.SetFont("Go", "B", 21)
		pdf.MultiCell(0, 10, title, "", "L", false)
		pdf.Ln(4)
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			pdf.Ln(3)
			continue
		}
		if text := strings.TrimLeft(line, "#"); text != line && strings.HasPrefix(text, " ") {
			level := len(line) - len(text)
			if level <= 6 {
				size := float64(max(13, 23-2*level))
				if pdf.GetY() > 250 {
					pdf.AddPage()
				}
				pdf.Ln(3)
				pdf.SetFont("Go", "B", size)
				pdf.MultiCell(0, size*0.46, strings.TrimSpace(text), "", "L", false)
				pdf.Ln(2)
				continue
			}
		}
		pdf.SetFont("Go", "", 11)
		pdf.MultiCell(0, 5.8, line, "", "L", false)
	}
	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
