// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testAdminID      = "123456789012345678"
	testAdminHandle  = "operator"
	testClientID     = "234567890123456789"
	testAppOrigin    = "http://localhost:8080"
	testClientSecret = "synthetic-password-only"
	testSessionID    = "synthetic-test-session"
	testCSRF         = "synthetic-test-csrf"
	testOAuthCode    = "synthetic-code"
	testAccessToken  = "synthetic-access-token"
)

func testAuthConfig(t *testing.T, dir string, c Config) Config {
	t.Helper()
	admins := filepath.Join(dir, "admins.json")
	if err := os.WriteFile(admins, []byte(`[{"id":"`+testAdminID+`","handle":"`+testAdminHandle+`"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "password")
	if err := os.WriteFile(secret, []byte(testClientSecret), 0600); err != nil {
		t.Fatal(err)
	}
	c.AppOrigin = testAppOrigin
	c.DiscordClientID = testClientID
	c.DiscordClientSecretFile = secret
	c.AdminsFile = admins
	return c
}

func testSession(a *App) {
	a.authMu.Lock()
	defer a.authMu.Unlock()
	if a.sessions == nil {
		a.sessions = map[string]authSession{}
	}
	a.sessions[testSessionID] = authSession{csrf: testCSRF, expires: time.Now().Add(sessionTTL)}
}

func testAuthRequest(a *App, req *http.Request, csrf string) *http.Request {
	testSession(a)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: testSessionID})
	req.Header.Set("Origin", a.cfg.AppOrigin)
	req.Header.Set("X-CSRF-Token", csrf)
	return req
}

type authTestRoundTripper func(*http.Request) (*http.Response, error)

func (f authTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func authTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func testLogin(t *testing.T, a *App) (string, string) {
	t.Helper()
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if w.Code != http.StatusFound {
		t.Fatalf("login status %d: %s", w.Code, w.Body.String())
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || loc.Scheme != "https" || loc.Host != "discord.com" || loc.Path != "/oauth2/authorize" {
		t.Fatalf("login redirect %q: %v", w.Header().Get("Location"), err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatal("missing OAuth state")
	}
	want := url.Values{"client_id": {testClientID}, "response_type": {"code"}, "redirect_uri": {testAppOrigin + "/auth/callback"}, "scope": {"identify"}, "state": {state}}
	if loc.RawQuery != want.Encode() {
		t.Fatalf("authorize query %q, want %q", loc.RawQuery, want.Encode())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name != oauthStateCookie {
			continue
		}
		if c.Value != state || c.Path != "/auth" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure {
			t.Fatalf("state cookie %#v", c)
		}
		return state, c.Value
	}
	t.Fatal("missing state cookie")
	return "", ""
}

func authCallback(a *App, query url.Values, stateCookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?"+query.Encode(), nil)
	if stateCookie != "" {
		req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: stateCookie})
	}
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	return w
}

func forbidAuthNetwork(t *testing.T, a *App) {
	t.Helper()
	a.authHTTP.Transport = authTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		t.Errorf("unexpected OAuth network request: %s %s", req.Method, req.URL)
		return authTestResponse(http.StatusInternalServerError, `{}`), nil
	})
}

func mockDiscordAuth(t *testing.T, a *App, userID, username string, calls *int) {
	t.Helper()
	a.authHTTP.Transport = authTestRoundTripper(func(req *http.Request) (*http.Response, error) {
		*calls = *calls + 1
		if strings.HasPrefix(req.Header.Get("Authorization"), "Basic ") || req.URL.User != nil {
			t.Errorf("OAuth request used Basic auth: %s %s", req.Method, req.URL)
		}
		switch *calls {
		case 1:
			if req.Method != http.MethodPost || req.URL.String() != discordTokenEndpoint || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.Header.Get("Accept") != "application/json" || req.Header.Get("Authorization") != "" {
				t.Errorf("wrong token request: %s %s %v", req.Method, req.URL, req.Header)
			}
			raw, _ := io.ReadAll(req.Body)
			form, _ := url.ParseQuery(string(raw))
			want := url.Values{"grant_type": {"authorization_code"}, "code": {testOAuthCode}, "redirect_uri": {testAppOrigin + "/auth/callback"}, "client_id": {testClientID}, "client_secret": {testClientSecret}}
			if form.Encode() != want.Encode() {
				t.Errorf("token form %q, want %q", form.Encode(), want.Encode())
			}
			return authTestResponse(http.StatusOK, `{"access_token":"`+testAccessToken+`"}`), nil
		case 2:
			if req.Method != http.MethodGet || req.URL.String() != discordUserEndpoint || req.Header.Get("Authorization") != "Bearer "+testAccessToken || req.Header.Get("Content-Type") != "" || req.Header.Get("Accept") != "application/json" {
				t.Errorf("wrong identity request: %s %s %v", req.Method, req.URL, req.Header)
			}
			return authTestResponse(http.StatusOK, `{"id":"`+userID+`","username":"`+username+`","global_name":"`+username+`"}`), nil
		default:
			t.Errorf("unexpected OAuth request %d: %s %s", *calls, req.Method, req.URL)
			return authTestResponse(http.StatusInternalServerError, `{}`), nil
		}
	})
}

func TestAuthLoginCallbackAllowedIDDifferentName(t *testing.T) {
	a := privateTestApp(t)
	state, stateCookie := testLogin(t, a)
	calls := 0
	mockDiscordAuth(t, a, testAdminID, "Different Synthetic Name", &calls)
	w := authCallback(a, url.Values{"code": {testOAuthCode}, "state": {state}}, stateCookie)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" {
		t.Fatalf("callback %d %q %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if calls != 2 {
		t.Fatalf("OAuth calls %d", calls)
	}
	var sessionCookie *http.Cookie
	stateCleared := false
	for _, c := range w.Result().Cookies() {
		if c.Name == oauthStateCookie && c.Value == "" && c.Expires.Before(time.Now()) {
			stateCleared = true
		}
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if !stateCleared {
		t.Fatal("state cookie not cleared")
	}
	if sessionCookie == nil || sessionCookie.Value == "" || sessionCookie.Path != "/" || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Secure {
		t.Fatalf("session cookie %#v", sessionCookie)
	}
	a.authMu.Lock()
	session, ok := a.sessions[sessionCookie.Value]
	count := len(a.sessions)
	a.authMu.Unlock()
	if !ok || count != 1 || session.csrf == "" || !time.Now().Before(session.expires) {
		t.Fatalf("session %#v ok=%t count=%d", session, ok, count)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionCookie.Value})
	w = httptest.NewRecorder()
	a.routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("snapshot %d %s", w.Code, w.Body.String())
	}
	var snapshot struct {
		CSRF string `json:"csrf"`
	}
	if json.Unmarshal(w.Body.Bytes(), &snapshot) != nil || snapshot.CSRF != session.csrf {
		t.Fatalf("snapshot csrf %q, expected %q", snapshot.CSRF, session.csrf)
	}
}

func TestAuthCallbackDeniedIDMatchingHandle(t *testing.T) {
	a := privateTestApp(t)
	state, stateCookie := testLogin(t, a)
	calls := 0
	mockDiscordAuth(t, a, "987654321098765432", testAdminHandle, &calls)
	w := authCallback(a, url.Values{"code": {testOAuthCode}, "state": {state}}, stateCookie)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/?auth=denied" {
		t.Fatalf("denied callback %d %q %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if calls != 2 {
		t.Fatalf("OAuth calls %d", calls)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookieName {
			t.Fatalf("denied session cookie %#v", c)
		}
	}
	a.authMu.Lock()
	count := len(a.sessions)
	a.authMu.Unlock()
	if count != 0 {
		t.Fatalf("denied sessions %d", count)
	}
}

func TestAuthCallbackCancellationAndState(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		a := privateTestApp(t)
		state, stateCookie := testLogin(t, a)
		forbidAuthNetwork(t, a)
		w := authCallback(a, url.Values{"error": {"access_denied"}, "state": {state}}, stateCookie)
		if w.Code != http.StatusFound || w.Header().Get("Location") != "/?auth=cancelled" {
			t.Fatalf("cancelled callback %d %q", w.Code, w.Header().Get("Location"))
		}
	})
	t.Run("invalid state", func(t *testing.T) {
		a := privateTestApp(t)
		forbidAuthNetwork(t, a)
		w := authCallback(a, url.Values{"code": {testOAuthCode}, "state": {"synthetic-invalid-state"}}, "synthetic-invalid-state")
		if w.Code != http.StatusFound || w.Header().Get("Location") != "/?auth=failed" {
			t.Fatalf("invalid state callback %d %q", w.Code, w.Header().Get("Location"))
		}
	})
	t.Run("expired state", func(t *testing.T) {
		a := privateTestApp(t)
		forbidAuthNetwork(t, a)
		state := "synthetic-expired-state"
		a.authMu.Lock()
		a.authStates[state] = time.Now().Add(-time.Second)
		a.authMu.Unlock()
		w := authCallback(a, url.Values{"code": {testOAuthCode}, "state": {state}}, state)
		if w.Code != http.StatusFound || w.Header().Get("Location") != "/?auth=failed" {
			t.Fatalf("expired state callback %d %q", w.Code, w.Header().Get("Location"))
		}
	})
	t.Run("replayed state", func(t *testing.T) {
		a := privateTestApp(t)
		state, stateCookie := testLogin(t, a)
		calls := 0
		mockDiscordAuth(t, a, testAdminID, "Synthetic Name", &calls)
		if w := authCallback(a, url.Values{"code": {testOAuthCode}, "state": {state}}, stateCookie); w.Code != http.StatusFound || w.Header().Get("Location") != "/" {
			t.Fatalf("first callback %d %q", w.Code, w.Header().Get("Location"))
		}
		if w := authCallback(a, url.Values{"code": {testOAuthCode}, "state": {state}}, stateCookie); w.Code != http.StatusFound || w.Header().Get("Location") != "/?auth=failed" {
			t.Fatalf("replayed callback %d %q", w.Code, w.Header().Get("Location"))
		}
		a.authMu.Lock()
		count := len(a.sessions)
		a.authMu.Unlock()
		if calls != 2 || count != 1 {
			t.Fatalf("replay calls=%d sessions=%d", calls, count)
		}
	})
}

func TestAuthCSRFAndLogoutRevocation(t *testing.T) {
	a := privateTestApp(t)
	testSession(a)
	handler := a.routes()
	do := func(method, path, origin, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: testSessionID})
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	if w := do(http.MethodPost, "/api/logout", a.cfg.AppOrigin, "wrong-csrf"); w.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF status %d", w.Code)
	}
	if !a.sessionActive(testSessionID) {
		t.Fatal("bad CSRF revoked session")
	}
	if w := do(http.MethodPost, "/api/logout", a.cfg.AppOrigin, ""); w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status %d", w.Code)
	}
	if !a.sessionActive(testSessionID) {
		t.Fatal("missing CSRF revoked session")
	}
	if w := do(http.MethodPost, "/api/logout", "https://evil.example", testCSRF); w.Code != http.StatusForbidden {
		t.Fatalf("bad origin status %d", w.Code)
	}
	if !a.sessionActive(testSessionID) {
		t.Fatal("bad origin revoked session")
	}
	if w := do(http.MethodGet, "/api/snapshot", "", ""); w.Code != http.StatusOK {
		t.Fatalf("GET without CSRF status %d", w.Code)
	}
	w := do(http.MethodPost, "/api/logout", a.cfg.AppOrigin, testCSRF)
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout status %d", w.Code)
	}
	if a.sessionActive(testSessionID) {
		t.Fatal("logout did not revoke session")
	}
	if w := do(http.MethodGet, "/api/snapshot", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session status %d", w.Code)
	}
}

func TestAuthBadConfig(t *testing.T) {
	dir := t.TempDir()
	valid := testAuthConfig(t, dir, Config{})
	if _, _, err := loadAuthConfig(&valid); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	shortSecret := write("short-secret", "short")
	emptyAdmins := write("empty-admins.json", "[]")
	malformedAdmins := write("malformed-admins.json", "not json")
	badIDAdmins := write("bad-id-admins.json", `[{"id":"123","handle":"operator"}]`)
	duplicateAdmins := write("duplicate-admins.json", `[{"id":"`+testAdminID+`","handle":"one"},{"id":"`+testAdminID+`","handle":"two"}]`)
	badHandleAdmins := write("bad-handle-admins.json", `[{"id":"`+testAdminID+`","handle":" "}]`)
	unknownFieldAdmins := write("unknown-field-admins.json", `[{"id":"`+testAdminID+`","handle":"operator","extra":true}]`)
	for _, tc := range []struct {
		name string
		edit func(*Config)
	}{
		{"missing origin", func(c *Config) { c.AppOrigin = "" }},
		{"origin path", func(c *Config) { c.AppOrigin = "http://localhost:8080/path" }},
		{"remote http origin", func(c *Config) { c.AppOrigin = "http://example.invalid" }},
		{"invalid client id", func(c *Config) { c.DiscordClientID = "1234567890123456x" }},
		{"missing secret", func(c *Config) { c.DiscordClientSecretFile = filepath.Join(dir, "missing-secret") }},
		{"short secret", func(c *Config) { c.DiscordClientSecretFile = shortSecret }},
		{"missing admins", func(c *Config) { c.AdminsFile = "" }},
		{"empty admins", func(c *Config) { c.AdminsFile = emptyAdmins }},
		{"malformed admins", func(c *Config) { c.AdminsFile = malformedAdmins }},
		{"bad admin id", func(c *Config) { c.AdminsFile = badIDAdmins }},
		{"duplicate admin id", func(c *Config) { c.AdminsFile = duplicateAdmins }},
		{"bad admin handle", func(c *Config) { c.AdminsFile = badHandleAdmins }},
		{"unknown admin field", func(c *Config) { c.AdminsFile = unknownFieldAdmins }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := valid
			tc.edit(&c)
			if _, _, err := loadAuthConfig(&c); err == nil {
				t.Fatal("invalid auth config accepted")
			}
		})
	}
}
