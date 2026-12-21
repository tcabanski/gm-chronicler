// SPDX-License-Identifier: GPL-3.0-or-later

package driveauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mockHTTP(t *testing.T, f roundTrip) {
	t.Helper()
	original := googleHTTP
	client := *original
	client.Transport = f
	googleHTTP = &client
	t.Cleanup(func() { googleHTTP = original })
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func files(t *testing.T, expiry time.Time) (string, string) {
	t.Helper()
	dir := t.TempDir()
	client, token := filepath.Join(dir, "client.json"), filepath.Join(dir, "token.json")
	if err := os.WriteFile(client, []byte(`{"installed":{"client_id":"fake-id","client_secret":"fake-secret","token_uri":"https://evil.invalid"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveToken(token, savedToken{"fake-id", "old-access", "old-refresh", expiry}); err != nil {
		t.Fatal(err)
	}
	return client, token
}

func TestRefreshRestartConcurrent(t *testing.T) {
	client, token := files(t, time.Now().Add(30*time.Second))
	calls := 0
	mockHTTP(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != tokenURL || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Error("unexpected OAuth request")
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("client_id") != "fake-id" || r.Form.Get("client_secret") != "fake-secret" || r.Form.Get("refresh_token") != "old-refresh" {
			t.Error("unexpected refresh form")
		}
		return response(200, `{"access_token":"new-access","refresh_token":"rotated-refresh","expires_in":3600,"token_type":"Bearer"}`), nil
	})
	s, err := New(client, token)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := s.Token(context.Background()); err != nil || got != "new-access" {
				t.Errorf("refresh failed: %v", err)
			}
		}()
	}
	wg.Wait()
	s, err = New(client, token)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Token(context.Background()); err != nil || got != "new-access" || calls != 1 || s.token.RefreshToken != "rotated-refresh" {
		t.Fatalf("restart did not reuse saved rotated token: %v", err)
	}
	info, err := os.Stat(token)
	if err != nil || info.Mode() != 0600 {
		t.Fatal("token file not private")
	}
	entries, err := os.ReadDir(filepath.Dir(token))
	if err != nil || len(entries) != 2 {
		t.Fatal("temporary token file leaked")
	}
	// A later response may omit the refresh token; preserve the rotated value.
	mockHTTP(t, func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil || r.Form.Get("refresh_token") != "rotated-refresh" {
			t.Error("rotation not used")
		}
		return response(200, `{"access_token":"next-access","expires_in":3600,"token_type":"Bearer"}`), nil
	})
	s.token.Expiry = time.Now()
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	s, err = New(client, token)
	if err != nil || s.token.RefreshToken != "rotated-refresh" {
		t.Fatal("omitted refresh token not preserved")
	}
}

func TestStorageRefusalsAndRotationRetry(t *testing.T) {
	client, token := files(t, time.Now().Add(-time.Hour))
	link := filepath.Join(filepath.Dir(token), "link.json")
	if err := os.Symlink(token, link); err != nil {
		t.Fatal(err)
	}
	if _, err := New(client, link); err == nil {
		t.Fatal("accepted symlink token")
	}
	if _, err := New(link, token); err == nil {
		t.Fatal("accepted symlink client")
	}
	if err := saveToken(link, savedToken{}); err == nil {
		t.Fatal("replaced symlink")
	}
	parentLink := filepath.Join(t.TempDir(), "parent")
	if err := os.Symlink(filepath.Dir(token), parentLink); err != nil {
		t.Fatal(err)
	}
	if _, err := New(client, filepath.Join(parentLink, "token.json")); err == nil {
		t.Fatal("accepted symlink parent")
	}
	if err := os.Chmod(token, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(client, token); err == nil {
		t.Fatal("accepted public token file")
	}
	if err := os.Chmod(token, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(client, token)
	if err != nil {
		t.Fatal(err)
	}
	backup := token + ".backup"
	calls := 0
	mockHTTP(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if err := os.Rename(token, backup); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(backup, token); err != nil {
			t.Fatal(err)
		}
		return response(200, `{"access_token":"new-access","refresh_token":"rotated-refresh","expires_in":3600,"token_type":"Bearer"}`), nil
	})
	if got, err := s.Token(context.Background()); err == nil || got != "" {
		t.Fatal("returned unpersisted rotated token")
	}
	var original savedToken
	if err := readFile(backup, true, &original); err != nil || original.RefreshToken != "old-refresh" {
		t.Fatal("modified symlink target")
	}
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, token); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Token(context.Background()); err != nil || got != "new-access" || calls != 1 {
		t.Fatal("failed to persist pending rotation without another exchange")
	}
}

func TestCallbackAndExchange(t *testing.T) {
	state, err := randomURLString()
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := randomURLString()
	if err != nil || len(verifier) != 43 || verifier == state {
		t.Fatal("invalid PKCE verifier")
	}
	results := make(chan callbackResult, 1)
	const host = "127.0.0.1:12345"
	h := callback(host, state, results)
	for _, target := range []string{"/callback?state=wrong&code=fake-code", "/callback?state=" + state + "&state=" + state + "&code=fake-code", "/callback?state=" + state + "&code=fake-code&error=denied", "/wrong?state=" + state + "&code=fake-code"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+target, nil))
		if w.Code < 400 || len(results) != 0 {
			t.Fatal("accepted invalid callback")
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://"+host+"/callback?state="+state+"&code=fake-code", nil)
	h.ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), "fake-code") {
		t.Fatal("callback failed or leaked code")
	}
	result := <-results
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 409 || len(results) != 0 {
		t.Fatal("accepted replay")
	}
	challenge := sha256.Sum256([]byte(verifier))
	consent, err := url.Parse(consentURL("fake-id", "http://"+host+"/callback", state, verifier))
	if err != nil || consent.Scheme != "https" || consent.Host != "accounts.google.com" || consent.Path != "/o/oauth2/v2/auth" {
		t.Fatal("incorrect consent endpoint")
	}
	for key, want := range map[string]string{"client_id": "fake-id", "redirect_uri": "http://" + host + "/callback", "state": state, "response_type": "code", "scope": driveScope, "prompt": "consent", "access_type": "offline", "code_challenge_method": "S256", "code_challenge": base64.RawURLEncoding.EncodeToString(challenge[:])} {
		if consent.Query().Get(key) != want {
			t.Errorf("incorrect consent parameter %s", key)
		}
	}
	if strings.Contains(consent.String(), verifier) || consent.Query().Has("client_secret") {
		t.Fatal("secret in consent URL")
	}
	mockHTTP(t, func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil || r.URL.String() != tokenURL || r.Form.Get("code") != "fake-code" || r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("redirect_uri") != "http://"+host+"/callback" {
			t.Error("invalid consent exchange")
		}
		got := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(got[:]) != base64.RawURLEncoding.EncodeToString(challenge[:]) {
			t.Error("PKCE mismatch")
		}
		return response(200, `{"access_token":"consent-access","refresh_token":"consent-refresh","token_type":"Bearer","expires_in":3600,"scope":"`+driveScope+`"}`), nil
	})
	token, err := exchange(context.Background(), credentials{"fake-id", "fake-secret"}, url.Values{"code": {result.code}, "grant_type": {"authorization_code"}, "redirect_uri": {"http://" + host + "/callback"}, "code_verifier": {verifier}}, "")
	if err != nil || token.RefreshToken != "consent-refresh" {
		t.Fatalf("consent exchange failed: %v", err)
	}
}

func TestOAuthRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"redirect", "", 307},
		{"error", `{"error_description":"fake-secret"}`, 400},
		{"missing refresh", `{"access_token":"fake-secret","token_type":"Bearer","expires_in":3600}`, 200},
		{"wrong scope", `{"access_token":"fake-secret","refresh_token":"fake-refresh","token_type":"Bearer","expires_in":3600,"scope":"https://www.googleapis.com/auth/drive.file"}`, 200},
		{"malformed", `{"access_token":"fake-secret"`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			mockHTTP(t, func(r *http.Request) (*http.Response, error) {
				calls++
				resp := response(tc.status, tc.body)
				resp.Header.Set("Location", "https://evil.invalid/?fake-secret")
				return resp, nil
			})
			_, err := exchange(context.Background(), credentials{"fake-id", "fake-secret"}, url.Values{}, "")
			if err == nil || strings.Contains(err.Error(), "fake-secret") || calls != 1 {
				t.Fatal("OAuth failure not safely refused")
			}
		})
	}
}

const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func metadata() map[string]any {
	return map[string]any{"id": "archive-id", "name": "craig.zip", "mimeType": "application/zip", "parents": []string{"folder-id"}, "sha256Checksum": digest, "trashed": false, "shared": false, "ownedByMe": true, "capabilities": map[string]bool{"canTrash": true}}
}

func driveResponse(t *testing.T, file map[string]any, etag string) *http.Response {
	t.Helper()
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	resp := response(200, string(data))
	resp.Header.Set("ETag", etag)
	return resp
}

func TestTrashAndResume(t *testing.T) {
	file := metadata()
	var methods []string
	mockHTTP(t, func(r *http.Request) (*http.Response, error) {
		methods = append(methods, r.Method)
		if r.URL.Scheme != "https" || r.URL.Host != "www.googleapis.com" || r.URL.Path != "/drive/v3/files/archive-id" || r.URL.Query().Get("fields") != fileFields || r.Header.Get("Authorization") != "Bearer fake-access" {
			t.Error("incorrect Drive request")
		}
		if r.Method == http.MethodPatch {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != `{"trashed":true}` || r.Header.Get("If-Match") != `"version1"` || r.Header.Get("Content-Type") != "application/json" {
				t.Error("unsafe mutation")
			}
			file["trashed"] = true
			file["capabilities"] = map[string]bool{"canTrash": false}
		}
		return driveResponse(t, file, `"version1"`), nil
	})
	for i := 0; i < 2; i++ {
		if err := TrashVerified(context.Background(), "fake-access", "archive-id", "folder-id", strings.ToUpper(digest)); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(methods, ","); got != "GET,PATCH,GET,GET" {
		t.Fatalf("unexpected operations: %s", got)
	}
}

func TestTrashRefusals(t *testing.T) {
	for _, tc := range []struct {
		field string
		value any
	}{
		{"id", "other"}, {"parents", []string{"other"}}, {"parents", []string{"folder-id", "other"}}, {"sha256Checksum", ""}, {"sha256Checksum", strings.Repeat("a", 64)}, {"name", "craig.txt"}, {"mimeType", "application/vnd.google-apps.folder"}, {"mimeType", "application/vnd.google-apps.shortcut"}, {"shortcutDetails", map[string]string{"targetId": "other"}}, {"shared", true}, {"shared", nil}, {"ownedByMe", false}, {"trashed", nil}, {"capabilities", map[string]bool{"canTrash": false}}, {"etag", ""}, {"etag", `W/"weak"`},
	} {
		t.Run(fmt.Sprintf("%s/%v", tc.field, tc.value), func(t *testing.T) {
			file, etag := metadata(), `"tag"`
			if tc.field == "etag" {
				etag = tc.value.(string)
			} else {
				file[tc.field] = tc.value
			}
			calls := 0
			mockHTTP(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet {
					t.Error("unsafe mutation attempted")
				}
				return driveResponse(t, file, etag), nil
			})
			if err := TrashVerified(context.Background(), "fake-access", "archive-id", "folder-id", digest); err == nil || calls != 1 {
				t.Fatal("unsafe metadata accepted")
			}
		})
	}
}

func TestTrashHTTPFailures(t *testing.T) {
	for _, failure := range []string{"redirect", "precondition", "readback", "network", "resumed mismatch", "invalid ID"} {
		t.Run(failure, func(t *testing.T) {
			calls := 0
			mockHTTP(t, func(r *http.Request) (*http.Response, error) {
				calls++
				switch failure {
				case "redirect":
					resp := response(307, "")
					resp.Header.Set("Location", "https://evil.invalid")
					return resp, nil
				case "network":
					return nil, errors.New("fake-access")
				case "precondition":
					if r.Method == http.MethodPatch {
						return response(412, "fake-access"), nil
					}
				case "resumed mismatch":
					file := metadata()
					file["trashed"], file["sha256Checksum"] = true, strings.Repeat("a", 64)
					return driveResponse(t, file, `"tag"`), nil
				}
				return driveResponse(t, metadata(), `"tag"`), nil
			})
			id := "archive-id"
			if failure == "invalid ID" {
				id = "../other"
			}
			err := TrashVerified(context.Background(), "fake-access", id, "folder-id", digest)
			want := map[string]int{"redirect": 1, "precondition": 2, "readback": 3, "network": 1, "resumed mismatch": 1, "invalid ID": 0}[failure]
			if err == nil || strings.Contains(err.Error(), "fake-access") || calls != want {
				t.Fatalf("failure not safely refused; calls=%d", calls)
			}
		})
	}
}
