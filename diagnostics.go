// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxRejectedResponseBytes = 64 << 10
	maxRejectedArtifacts     = 64
	maxRejectedHeaderBytes   = 4096
)

var rejectedArtifactMu sync.Mutex

type rejectedArtifactMeta struct {
	SchemaVersion              int    `json:"schema_version"`
	Role                       string `json:"role"`
	Operation                  string `json:"operation,omitempty"`
	Model                      string `json:"model,omitempty"`
	PromptVersion              string `json:"prompt_version,omitempty"`
	RunIDHash                  string `json:"run_id_hash"`
	Nonce                      string `json:"nonce"`
	RunVersion                 int    `json:"run_version"`
	DocumentKind               string `json:"document_kind,omitempty"`
	DocumentRevision           *int   `json:"document_revision,omitempty"`
	RewriteAttempt             *int   `json:"rewrite_attempt,omitempty"`
	Category                   string `json:"category"`
	JSONSyntaxOffset           *int   `json:"json_syntax_offset,omitempty"`
	JSONSyntaxOffsetNormalized bool   `json:"json_syntax_offset_normalized,omitempty"`
	ValidationDetail           string `json:"validation_detail,omitempty"`
	OutputBytes                int    `json:"output_bytes"`
	StoredBytes                int    `json:"stored_bytes"`
	Truncated                  bool   `json:"truncated"`
	FinishReason               string `json:"finish_reason,omitempty"`
	MaxTokens                  int    `json:"max_tokens,omitempty"`
	PromptTokens               *int   `json:"prompt_tokens,omitempty"`
	OutputTokens               *int   `json:"output_tokens,omitempty"`
	TotalTokens                *int   `json:"total_tokens,omitempty"`
}

func (a *App) rejectionSecrets(m *Models) ([]string, bool) {
	secrets := []string{}
	if a.clientSecret != "" {
		secrets = append(secrets, a.clientSecret)
	}
	if m != nil {
		for _, route := range m.Routes() {
			value, err := credential(route)
			if err != nil {
				return nil, false
			}
			if value != "" {
				secrets = append(secrets, value)
			}
		}
	}
	return secrets, true
}

func hasAnySecret(text string, secrets []string) bool {
	for _, secret := range secrets {
		if escapedSecret(text, secret) {
			return true
		}
	}
	return false
}

func jsonSyntaxOffset(text string) *int {
	var value any
	err := json.Unmarshal([]byte(text), &value)
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) && syntax.Offset >= 0 && syntax.Offset <= int64(len(text)+1) {
		offset := int(syntax.Offset)
		return &offset
	}
	return nil
}

// Classify a completed structured response without retaining or exposing its content.
func classifyRejection(raw, normalized, explicit string) (string, *int) {
	if !utf8.ValidString(raw) || normalized != "" && !utf8.ValidString(normalized) {
		return "invalid_utf8", nil
	}
	candidate := normalized
	if candidate == "" {
		candidate = raw
		if !json.Valid([]byte(candidate)) {
			if stripped := editJSON(raw); stripped != candidate && json.Valid([]byte(stripped)) {
				candidate = stripped
			}
		}
	}
	if !json.Valid([]byte(candidate)) {
		return "invalid_json_syntax", jsonSyntaxOffset(candidate)
	}
	if !pairedJSONSurrogates(candidate) {
		return "unicode_surrogate", nil
	}
	if explicit != "" {
		return explicit, nil
	}
	return "schema_mismatch", nil
}

func editDiagnosticInput(raw, detail string) (string, string) {
	normalized := editJSON(raw)
	switch detail {
	case "invalid writer edits JSON syntax or encoding", "invalid writer edits JSON contract", "invalid scene replacements":
		return normalized, ""
	default:
		return normalized, "patch_rejected"
	}
}

func safeArtifactString(value string, secrets []string) string {
	if value == "" || hasAnySecret(value, secrets) {
		return ""
	}
	return value
}

func cloneToken(value *int) *int {
	if value == nil || *value < 0 || *value > 1_000_000_000 {
		return nil
	}
	v := *value
	return &v
}

func artifactNonce(name string) string {
	base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	if i := strings.LastIndex(base, "-"); i >= 0 {
		return base[i+1:]
	}
	return base
}

func controlledRejectionDetail(detail string, secrets []string) string {
	if detail == "" || len(detail) > 240 {
		return ""
	}
	if _, ok := safeReviewReason(detail, secrets); ok {
		return detail
	}
	if outlineValidationReasonPattern.MatchString(detail) {
		return detail
	}
	return ""
}

func ownedRejectedArtifact(path string) bool {
	base := filepath.Base(path)
	if !strings.Contains(base, "-rejected-") {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxRejectedHeaderBytes))
	closeErr := f.Close()
	if readErr != nil || closeErr != nil {
		return false
	}
	header, _, ok := strings.Cut(string(data), "\n")
	if !ok {
		return false
	}
	var meta rejectedArtifactMeta
	if json.Unmarshal([]byte(header), &meta) != nil || meta.SchemaVersion != 1 || meta.Role == "" ||
		len(meta.RunIDHash) != 64 || meta.Nonce == "" || meta.Nonce != artifactNonce(base) ||
		meta.StoredBytes < 0 || meta.StoredBytes > maxRejectedResponseBytes ||
		meta.OutputBytes < meta.StoredBytes || meta.Truncated != (meta.OutputBytes > meta.StoredBytes) {
		return false
	}
	switch meta.Category {
	case "invalid_utf8", "invalid_json_syntax", "unicode_surrogate", "schema_mismatch", "patch_rejected",
		"comparison_declined", "comparison_rejected", "selection_rejected":
	default:
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() == int64(len(header)+1+meta.StoredBytes)
}

func pruneRejectedArtifacts(dir, keep string) {
	files, err := filepath.Glob(filepath.Join(dir, "*-rejected-*.txt"))
	if err != nil {
		return
	}
	type entry struct {
		path string
		mod  time.Time
	}
	entries := make([]entry, 0, len(files))
	for _, path := range files {
		if filepath.Base(path) == keep || !ownedRejectedArtifact(path) {
			continue
		}
		if info, err := os.Stat(path); err == nil {
			entries = append(entries, entry{path, info.ModTime()})
		}
	}
	if len(entries) < maxRejectedArtifacts {
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].mod.Equal(entries[j].mod) {
			return entries[i].path < entries[j].path
		}
		return entries[i].mod.Before(entries[j].mod)
	})
	for len(entries) >= maxRejectedArtifacts {
		_ = os.Remove(entries[0].path)
		entries = entries[1:]
	}
}

func (a *App) writeRejectedArtifact(r Run, m *Models, role, name, content string, meta rejectedArtifactMeta, secrets []string) {
	if len(content) > maxRejectedResponseBytes {
		content = content[:maxRejectedResponseBytes]
	}
	meta.StoredBytes = len(content)
	header, err := json.Marshal(meta)
	if err != nil || hasAnySecret(string(header), secrets) {
		return
	}
	rejectedArtifactMu.Lock()
	defer rejectedArtifactMu.Unlock()
	f, err := os.OpenFile(filepath.Join(a.cfg.State, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = f.Write(append(append(header, '\n'), []byte(content)...))
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		a.event(r.ID, role+" retention", "Rejected "+role+" artifact could not be saved")
		return
	}
	pruneRejectedArtifacts(a.cfg.State, filepath.Base(name))
}

// Retain one completed, credential-safe rejected structured response with a
// bounded metadata header followed by the exact raw response bytes.
func (a *App) retainRejection(r Run, m *Models, role, operation, name, content string, u UsageReceipt, detail, normalized, explicit string) {
	secrets, ok := a.rejectionSecrets(m)
	if !ok {
		return
	}
	if trimmed := strings.TrimSpace(content); u.rawContent != "" && trimmed != "" && strings.TrimSpace(u.rawContent) == trimmed {
		content = u.rawContent
	}
	if hasAnySecret(content, secrets) {
		return
	}
	category, offset := classifyRejection(content, normalized, explicit)
	offsetNormalized := offset != nil && normalized != ""
	if operation == "" {
		operation = u.Operation
	}
	if role == "" {
		role = "model"
	}
	stored := content
	truncated := false
	if len(stored) > maxRejectedResponseBytes {
		stored = stored[:maxRejectedResponseBytes]
		truncated = true
	}
	meta := rejectedArtifactMeta{
		SchemaVersion:              1,
		Role:                       safeArtifactString(role, secrets),
		Operation:                  safeArtifactString(operation, secrets),
		Model:                      safeArtifactString(u.Model, secrets),
		PromptVersion:              safeArtifactString(u.PromptVersion, secrets),
		RunIDHash:                  hash([]byte(r.ID)),
		Nonce:                      artifactNonce(name),
		RunVersion:                 r.Version,
		DocumentKind:               safeArtifactString(u.DocumentKind, secrets),
		DocumentRevision:           u.DocumentRevision,
		RewriteAttempt:             u.RewriteAttempt,
		Category:                   category,
		JSONSyntaxOffset:           offset,
		JSONSyntaxOffsetNormalized: offsetNormalized,
		ValidationDetail:           controlledRejectionDetail(detail, secrets),
		OutputBytes:                len(content),
		StoredBytes:                len(stored),
		Truncated:                  truncated,
		FinishReason:               safeFinishReason(u.FinishReason),
		MaxTokens:                  u.MaxTokens,
		PromptTokens:               cloneToken(u.PromptTokens),
		OutputTokens:               cloneToken(u.OutputTokens),
		TotalTokens:                cloneToken(u.TotalTokens),
	}
	a.writeRejectedArtifact(r, m, role, name, stored, meta, secrets)
	eventDetail := safeArtifactString(role, secrets) + ": " + category
	if offset != nil {
		eventDetail += fmt.Sprintf(" at byte %d", *offset)
		if offsetNormalized {
			eventDetail += " of normalized JSON"
		}
	}
	a.event(r.ID, "response diagnostic", eventDetail)
}
