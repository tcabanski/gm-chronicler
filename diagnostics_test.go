// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStructuredRejectionClassification(t *testing.T) {
	if category, _ := classifyRejection("\xff", "", ""); category != "invalid_utf8" {
		t.Fatal(category)
	}
	if category, offset := classifyRejection(`{"coverage":`, "", ""); category != "invalid_json_syntax" || offset == nil || *offset < 1 {
		t.Fatal(category, offset)
	}
	if category, _ := classifyRejection(`{"value":"\ud800"}`, "", ""); category != "unicode_surrogate" {
		t.Fatal(category)
	}
	if category, _ := classifyRejection(`{"coverage":[]}`, "", ""); category != "schema_mismatch" {
		t.Fatal(category)
	}
	if category, _ := classifyRejection(`{"edits":[{"before":"missing","after":"x"}]}`, editJSON(`{"edits":[{"before":"missing","after":"x"}]}`), "patch_rejected"); category != "patch_rejected" {
		t.Fatal(category)
	}
	if category, _ := classifyRejection(`{"adopt":false,"verdict":"clean","findings":[]}`, "", "comparison_declined"); category != "comparison_declined" {
		t.Fatal(category)
	}
}

func TestWriterRejectionArtifactKeepsExactBoundedOutput(t *testing.T) {
	a, r := evidenceTestRun(t, func(http.ResponseWriter, *http.Request) {}, 1)
	const fenced = "```json\n{\"edits\":[{\"before\":\"missing\",\"after\":\"replacement\"}]}\n```"
	const raw = "\n \t" + fenced + "  \n"
	m := modelFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		modelResponse(w, raw)
	})
	_, receipt, err := m.Write(context.Background(), DocumentInput{Kind: "full", Title: "Synthetic", Previous: "Present.", Rewrite: 1, Evidence: []Evidence{{}}})
	if err == nil || receipt.rejected == nil || receipt.rejected.text != fenced || receipt.rawContent != raw {
		t.Fatal("writer rejection did not keep trimmed call text and exact untrimmed receipt", err, receipt.rejected)
	}
	receipt.DocumentKind, receipt.DocumentRevision, receipt.RewriteAttempt = "full", intPointer(2), intPointer(1)
	normalized, explicit := editDiagnosticInput(receipt.rejected.text, err.Error())
	name := "writer-rejected-test.txt"
	receipt.Operation = "writer"
	receipt.FinishReason = "stop"
	a.retainRejection(r, m, "writer", "writer", name, receipt.rejected.text, receipt, err.Error(), normalized, explicit)
	data, readErr := os.ReadFile(filepath.Join(a.cfg.State, name))
	header, body, split := strings.Cut(string(data), "\n")
	if readErr != nil || !split || body != raw {
		t.Fatal("artifact did not retain exact raw output", readErr)
	}
	var meta rejectedArtifactMeta
	if json.Unmarshal([]byte(header), &meta) != nil || meta.Category != "patch_rejected" || meta.Operation != "writer" ||
		meta.PromptVersion == "" || meta.Model != "writer" || meta.RunIDHash != hash([]byte(r.ID)) || meta.RunVersion != r.Version ||
		meta.DocumentRevision == nil || *meta.DocumentRevision != 2 || meta.RewriteAttempt == nil || *meta.RewriteAttempt != 1 ||
		meta.OutputBytes != len(raw) || meta.StoredBytes != len(raw) || meta.Truncated || meta.FinishReason != "stop" || meta.MaxTokens != 1200 {
		t.Fatalf("bad metadata: %+v", meta)
	}
	st, statErr := os.Stat(filepath.Join(a.cfg.State, name))
	if statErr != nil || st.Mode().Perm() != 0600 {
		t.Fatal("artifact permissions wrong", statErr)
	}
	public, _ := json.Marshal(receipt)
	if strings.Contains(string(public), "missing") || strings.Contains(string(public), raw) {
		t.Fatal("rejected output exposed in receipt JSON")
	}
	events, _ := a.events(0, 100)
	for _, event := range events {
		if strings.Contains(event.Detail, "missing") || strings.Contains(event.Detail, "replacement") {
			t.Fatal("rejected output exposed in event")
		}
	}
}

func TestRejectionArtifactNormalizedOffsetExplicit(t *testing.T) {
	a, r := evidenceTestRun(t, func(http.ResponseWriter, *http.Request) {}, 1)
	m := modelFixture(t, func(http.ResponseWriter, *http.Request) {})
	u := UsageReceipt{Operation: "writer", Model: "evidence", PromptVersion: "test-v1", FinishReason: "stop"}
	const raw = "\n  {\"edits\":[\n"
	normalized := editJSON(raw)
	a.retainRejection(r, m, "writer", "writer", "writer-rejected-offset.txt", raw, u, "", normalized, "")
	data, err := os.ReadFile(filepath.Join(a.cfg.State, "writer-rejected-offset.txt"))
	if err != nil {
		t.Fatal(err)
	}
	header, body, split := strings.Cut(string(data), "\n")
	var meta rejectedArtifactMeta
	if !split || body != raw || json.Unmarshal([]byte(header), &meta) != nil || meta.Category != "invalid_json_syntax" ||
		meta.JSONSyntaxOffset == nil || !meta.JSONSyntaxOffsetNormalized || *meta.JSONSyntaxOffset != *jsonSyntaxOffset(normalized) {
		t.Fatalf("normalized offset not explicit: %+v", meta)
	}
}

func TestRejectionArtifactBoundsScreensAndPrunes(t *testing.T) {
	a, r := evidenceTestRun(t, func(http.ResponseWriter, *http.Request) {}, 1)
	m := modelFixture(t, func(http.ResponseWriter, *http.Request) {})
	large := strings.Repeat("x", maxRejectedResponseBytes+128)
	u := UsageReceipt{Operation: "analysis", Model: "evidence", PromptVersion: "test-v1", FinishReason: "stop"}
	a.retainRejection(r, m, "analyst", "analysis", "analysis-rejected-large.txt", large, u, "", "", "")
	data, err := os.ReadFile(filepath.Join(a.cfg.State, "analysis-rejected-large.txt"))
	if err != nil {
		t.Fatal(err)
	}
	header, body, split := strings.Cut(string(data), "\n")
	var meta rejectedArtifactMeta
	if !split || json.Unmarshal([]byte(header), &meta) != nil || len(body) != maxRejectedResponseBytes ||
		!meta.Truncated || meta.OutputBytes != len(large) || meta.StoredBytes != maxRejectedResponseBytes {
		t.Fatal("artifact not bounded with truncation metadata", len(body), meta)
	}
	a.retainRejection(r, m, "analyst", "analysis", "analysis-rejected-secret.txt", `{"private":"synthetic-secret"}`, u, "", "", "")
	if _, err := os.Stat(filepath.Join(a.cfg.State, "analysis-rejected-secret.txt")); !os.IsNotExist(err) {
		t.Fatal("credential-bearing output retained")
	}
	legacy := filepath.Join(a.cfg.State, "evidence-rejected-legacy.txt")
	if err := os.WriteFile(legacy, []byte("{\"coverage\":[]}\nlegacy"), 0600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(a.cfg.State, "non-chronicler-rejected-notes.txt")
	if err := os.WriteFile(unrelated, []byte("{\"schema_version\":1,\"role\":\"synthetic\"}\nunrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxRejectedArtifacts+3; i++ {
		name := "analysis-rejected-prune-" + randomID() + ".txt"
		a.retainRejection(r, m, "analyst", "analysis", name, `{"coverage":`, u, "", "", "")
	}
	ownedCount := func() int {
		files, _ := filepath.Glob(filepath.Join(a.cfg.State, "*-rejected-*.txt"))
		count := 0
		for _, file := range files {
			if ownedRejectedArtifact(file) {
				count++
			}
		}
		return count
	}
	before := ownedCount()
	if before > maxRejectedArtifacts {
		t.Fatal("unbounded rejected diagnostics", before)
	}
	for _, path := range []string{legacy, unrelated} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal("preexisting file pruned", path, err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(a.cfg.State, "*-rejected-*.txt"))
	existing := ""
	for _, file := range files {
		if ownedRejectedArtifact(file) {
			existing = filepath.Base(file)
			break
		}
	}
	if existing == "" {
		t.Fatal("missing retained artifact")
	}
	a.retainRejection(r, m, "analyst", "analysis", existing, `{"coverage":`, u, "", "", "")
	if after := ownedCount(); after != before {
		t.Fatal("failed write pruned artifacts", before, after)
	}
	for _, path := range []string{legacy, unrelated} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal("failed write pruned preexisting file", path, err)
		}
	}
}
