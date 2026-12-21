// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDriveUsesPersistentOAuthSource(t *testing.T) {
	state := t.TempDir()
	clientFile := filepath.Join(state, "client.json")
	if err := os.WriteFile(clientFile, []byte(`{"installed":{"client_id":"synthetic-client","client_secret":"synthetic-secret"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	token, _ := json.Marshal(map[string]any{"client_id": "synthetic-client", "access_token": "synthetic-access", "refresh_token": "synthetic-refresh", "expiry": time.Now().Add(time.Hour)})
	if err := os.WriteFile(filepath.Join(state, "drive-token.json"), token, 0600); err != nil {
		t.Fatal(err)
	}
	a := App{cfg: Config{State: state, DriveClientFile: clientFile, DriveFolder: "folder"}}
	d, err := a.drive()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-access" {
			t.Error("cached OAuth token not used")
		}
		fmt.Fprint(w, `{"files":[{"id":"file","parents":["other"]}]}`)
	}))
	defer server.Close()
	d.http.base = server.URL
	if _, err := d.ListFiles(context.Background(), "folder"); err == nil {
		t.Fatal("wrong parent accepted")
	}
	d2, err := a.drive()
	if err != nil || d.source != d2.source {
		t.Fatal("OAuth source not shared", err)
	}
}
