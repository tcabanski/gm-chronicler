// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPublicRunContinuation(t *testing.T) {
	for _, tc := range []struct {
		name string
		base *ChronicleBase
		want bool
	}{
		{"legacy", nil, false},
		{"empty", &ChronicleBase{}, false},
		{"whitespace", &ChronicleBase{Text: " \n\t"}, false},
		{"prior", &ChronicleBase{Text: "Private prior chronicle"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Run{Documents: []Document{
				{Kind: "campaign so far", Continuation: !tc.want},
				{Kind: "full", Continuation: true},
			}}
			setData(&r, RunData{Chronicle: tc.base, Context: "Private context"})
			pub := (&App{}).publicRun(r)
			if pub.Documents[0].Continuation != tc.want || pub.Documents[1].Continuation {
				t.Fatalf("unexpected continuation flags: %+v", pub.Documents)
			}
			if r.Documents[0].Continuation != !tc.want || !r.Documents[1].Continuation || r.Internal == nil {
				t.Fatal("publicRun mutated caller")
			}
			b, err := json.Marshal(pub)
			if err != nil {
				t.Fatal(err)
			}
			if pub.Internal != nil || strings.Contains(string(b), `"internal"`) || strings.Contains(string(b), "Private ") {
				t.Fatalf("internal data leaked: %s", b)
			}
			if n := strings.Count(string(b), `"continuation"`); (tc.want && n != 1) || (!tc.want && n != 0) {
				t.Fatalf("unexpected continuation JSON: %s", b)
			}
		})
	}
}
