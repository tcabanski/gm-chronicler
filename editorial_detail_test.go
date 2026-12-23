// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"errors"
	"testing"
)

func TestEditorialFailureDetail(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		status        int
		want          string
	}{
		{"HTTP failure", "model returned HTTP 503", 503, "HTTP failure (HTTP 503)"},
		{"unauthorized", "PRIVATE_PROVIDER", 401, "authentication or credential failure (HTTP 401)"},
		{"forbidden", "PRIVATE_PROVIDER", 403, "authentication or credential failure (HTTP 403)"},
		{"rate limit", "PRIVATE_PROVIDER", 429, "HTTP rate limit (HTTP 429)"},
		{"redirect", "PRIVATE_PROVIDER", 302, "HTTP failure (HTTP 302)"},
		{"unexpected success status", "model returned HTTP 201", 201, "HTTP failure (HTTP 201)"},
		{"minimum status", "PRIVATE_PROVIDER", 100, "unclassified model failure (HTTP 100)"},
		{"maximum status", "PRIVATE_PROVIDER", 599, "HTTP failure (HTTP 599)"},
		{"below status range", "PRIVATE_PROVIDER", 99, "unclassified model failure"},
		{"above status range", "PRIVATE_PROVIDER", 600, "HTTP failure"},
		{"unknown", "PRIVATE_PROVIDER", 0, "unclassified model failure"},
		{"credential", "missing or invalid credential reference", 0, "authentication or credential failure"},
		{"timeout", "timeout: PRIVATE_PROVIDER", 200, "timeout (HTTP 200)"},
		{"transport", "transport: PRIVATE_PROVIDER", 200, "transport failure (HTTP 200)"},
		{"no status", "transport: PRIVATE_PROVIDER", 0, "transport failure"},
		{"refusal", "model refusal", 200, "model refusal (HTTP 200)"},
		{"missing content", "missing content", 200, "missing content (HTTP 200)"},
		{"length", "incomplete finish reason: length", 200, "incomplete finish reason: length (HTTP 200)"},
		{"content filter", "incomplete finish reason: content_filter", 200, "incomplete finish reason: content_filter (HTTP 200)"},
		{"tool calls", "incomplete finish reason: tool_calls", 200, "incomplete finish reason: tool_calls (HTTP 200)"},
		{"function call", "incomplete finish reason: function_call", 200, "incomplete finish reason: function_call (HTTP 200)"},
		{"missing finish", "incomplete finish reason: missing", 200, "incomplete finish reason: missing (HTTP 200)"},
		{"unknown finish", "incomplete finish reason: unknown", 200, "incomplete finish reason: unknown (HTTP 200)"},
		{"tool/function call", "incomplete choice: tool/function call", 200, "incomplete response (tool/function call) (HTTP 200)"},
		{"response size limit", "incomplete response: size limit exceeded", 200, "incomplete response (size limit exceeded) (HTTP 200)"},
		{"input size limit", "model request exceeds input size limit", 0, "input size limit"},
		{"unrecognized finish", "incomplete finish reason: PRIVATE_PROVIDER", 200, "incomplete finish (HTTP 200)"},
		{"finish with suffix", "incomplete finish reason: length PRIVATE_PROVIDER", 200, "incomplete finish (HTTP 200)"},
		{"size with suffix", "incomplete response: size limit exceeded PRIVATE_PROVIDER", 200, "incomplete response (HTTP 200)"},
		{"malformed", "malformed/schema: PRIVATE_PROVIDER", 200, "malformed response (HTTP 200)"},
		{"unsafe output", "unsafe model output", 200, "unsafe output (HTTP 200)"},
		{"response error", "model response contains error", 200, "model response contains error (HTTP 200)"},
		{"duplicate review source cue", "duplicate review source cue", 0, "duplicate review source cue"},
		{"invalid document input", "missing document title", 0, "invalid document input"},
	} {
		for _, role := range []string{"Writer", "Independent review"} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				u := UsageReceipt{HTTPStatus: tc.status, Endpoint: "PRIVATE_ENDPOINT", Model: "PRIVATE_MODEL", RequestID: "PRIVATE_REQUEST"}
				got := editorialFailure(role, u, errors.New(tc.message)).Error()
				want := role + " did not complete: " + tc.want + "; reconcile before retrying"
				if got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			})
		}
	}
}
