// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	sessionCookieName = "gm_chronicler_session"
	oauthStateCookie  = "gm_chronicler_state"
	sessionTTL        = 7 * 24 * time.Hour
	oauthStateTTL     = 10 * time.Minute
	maxOAuthStates    = 1024
	maxSessions       = 2048
	maxAuthResponse   = 64 << 10

	discordAuthorizeEndpoint = "https://discord.com/oauth2/authorize"
	discordTokenEndpoint     = "https://discord.com/api/oauth2/token"
	discordUserEndpoint      = "https://discord.com/api/v10/users/@me"
)

type adminEntry struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
}

type authSession struct {
	csrf    string
	expires time.Time
}

type requestAuth struct {
	id   string
	csrf string
}

type authContextKey struct{}

func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func validDiscordID(s string) bool {
	return len(s) >= 17 && len(s) <= 20 && strings.Trim(s, "0123456789") == ""
}

func normalizeOrigin(raw string) (string, error) {
	bad := errors.New("valid app_origin required")
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", bad
	}
	i := strings.Index(raw, "://")
	if i <= 0 {
		return "", bad
	}
	if strings.ContainsAny(raw[i+3:], "/?#\\@%") {
		return "", errors.New("app_origin must not contain userinfo, path, query or fragment")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", bad
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if scheme != "https" && scheme != "http" {
		return "", errors.New("app_origin must use https")
	}
	if strings.HasSuffix(host, ":") {
		return "", bad
	}
	if scheme == "http" {
		h := strings.ToLower(u.Hostname())
		if h != "localhost" && h != "127.0.0.1" && h != "::1" {
			return "", errors.New("app_origin http is only allowed for localhost")
		}
	}
	return scheme + "://" + host, nil
}

func loadAdmins(file string) (map[string]struct{}, error) {
	if file == "" {
		return nil, errors.New("admins_file required")
	}
	bad := errors.New("valid admins file required")
	b, err := os.ReadFile(file)
	if err != nil || len(b) == 0 || len(b) > 1<<20 || !utf8.Valid(b) {
		return nil, bad
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var entries []adminEntry
	if err := dec.Decode(&entries); err != nil {
		return nil, bad
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("admins file must contain one JSON array")
	}
	if len(entries) == 0 {
		return nil, errors.New("admins file must contain at least one admin")
	}
	ids := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if !validDiscordID(entry.ID) {
			return nil, errors.New("admin id must be 17-20 ASCII digits")
		}
		if _, duplicate := ids[entry.ID]; duplicate {
			return nil, errors.New("duplicate admin id")
		}
		handle := strings.TrimSpace(entry.Handle)
		if handle == "" || utf8.RuneCountInString(handle) > 100 {
			return nil, errors.New("admin handle must be 1-100 characters")
		}
		ids[entry.ID] = struct{}{}
	}
	return ids, nil
}

func loadAuthConfig(c *Config) (string, map[string]struct{}, error) {
	origin, err := normalizeOrigin(c.AppOrigin)
	if err != nil {
		return "", nil, err
	}
	if !validDiscordID(c.DiscordClientID) {
		return "", nil, errors.New("discord_client_id must be 17-20 ASCII digits")
	}
	clientSecret, err := secret(c.DiscordClientSecretFile)
	if err != nil {
		return "", nil, err
	}
	if len(clientSecret) < 16 {
		return "", nil, errors.New("discord client secret of at least 16 characters required")
	}
	adminIDs, err := loadAdmins(c.AdminsFile)
	if err != nil {
		return "", nil, err
	}
	c.AppOrigin = origin
	return clientSecret, adminIDs, nil
}

func newAuthHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns, tr.MaxIdleConnsPerHost, tr.MaxConnsPerHost = 4, 2, 2
	tr.IdleConnTimeout = 30 * time.Second
	return &http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (a *App) secureCookies() bool { return strings.HasPrefix(a.cfg.AppOrigin, "https://") }

func (a *App) setAuthCookie(w http.ResponseWriter, name, value, cookiePath string, maxAge int) {
	c := &http.Cookie{Name: name, Value: value, Path: cookiePath, MaxAge: maxAge, HttpOnly: true, Secure: a.secureCookies(), SameSite: http.SameSiteLaxMode}
	if maxAge > 0 {
		c.Expires = time.Now().Add(time.Duration(maxAge) * time.Second)
	} else if maxAge < 0 {
		c.Expires = time.Unix(1, 0)
	}
	http.SetCookie(w, c)
}

func (a *App) clearAuthCookie(w http.ResponseWriter, name, cookiePath string) {
	a.setAuthCookie(w, name, "", cookiePath, -1)
}

func (a *App) pruneAuthLocked(now time.Time) {
	for id, expires := range a.authStates {
		if !now.Before(expires) {
			delete(a.authStates, id)
		}
	}
	for id, s := range a.sessions {
		if !now.Before(s.expires) {
			delete(a.sessions, id)
		}
	}
}

func requestSession(r *http.Request) (requestAuth, bool) {
	s, ok := r.Context().Value(authContextKey{}).(requestAuth)
	return s, ok
}

func (a *App) sessionByID(id string, now time.Time) (authSession, bool) {
	if id == "" {
		return authSession{}, false
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	s, ok := a.sessions[id]
	if !ok || !now.Before(s.expires) {
		delete(a.sessions, id)
		return authSession{}, false
	}
	return s, true
}

func (a *App) sessionActive(id string) bool { _, ok := a.sessionByID(id, time.Now()); return ok }

func (a *App) revokeSession(id string) {
	if id == "" {
		return
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	delete(a.sessions, id)
	a.pruneAuthLocked(time.Now())
}

func (a *App) takeState(r *http.Request) bool {
	state := r.URL.Query().Get("state")
	c, err := r.Cookie(oauthStateCookie)
	if state == "" || err != nil || c.Value == "" || !equal(state, c.Value) {
		return false
	}
	now := time.Now()
	a.authMu.Lock()
	defer a.authMu.Unlock()
	expires, ok := a.authStates[state]
	delete(a.authStates, state)
	a.pruneAuthLocked(now)
	return ok && now.Before(expires)
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	state, now := randomID(), time.Now()
	a.authMu.Lock()
	a.pruneAuthLocked(now)
	if len(a.authStates) >= maxOAuthStates {
		a.authMu.Unlock()
		problem(w, http.StatusTooManyRequests, "Too many pending sign-ins")
		return
	}
	a.authStates[state] = now.Add(oauthStateTTL)
	a.authMu.Unlock()
	a.setAuthCookie(w, oauthStateCookie, state, "/auth", int(oauthStateTTL/time.Second))
	q := url.Values{"client_id": {a.cfg.DiscordClientID}, "response_type": {"code"}, "redirect_uri": {a.cfg.AppOrigin + "/auth/callback"}, "scope": {"identify"}, "state": {state}}
	http.Redirect(w, r, discordAuthorizeEndpoint+"?"+q.Encode(), http.StatusFound)
}

func (a *App) authJSON(ctx context.Context, method, endpoint string, form url.Values, bearer string, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	client := a.authHTTP
	if client == nil {
		client = newAuthHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAuthResponse+1))
		return errors.New("unexpected OAuth response status")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAuthResponse+1))
	if err != nil {
		return err
	}
	if len(data) > maxAuthResponse {
		return errors.New("OAuth response too large")
	}
	return json.Unmarshal(data, out)
}

func (a *App) exchangeDiscordCode(ctx context.Context, code string) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {a.cfg.AppOrigin + "/auth/callback"}, "client_id": {a.cfg.DiscordClientID}, "client_secret": {a.clientSecret}}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := a.authJSON(ctx, http.MethodPost, discordTokenEndpoint, form, "", &tok); err != nil || tok.AccessToken == "" {
		return "", errors.New("Discord token exchange failed")
	}
	return tok.AccessToken, nil
}

func (a *App) discordUserID(ctx context.Context, token string) (string, error) {
	var user struct {
		ID string `json:"id"`
	}
	if err := a.authJSON(ctx, http.MethodGet, discordUserEndpoint, nil, token, &user); err != nil || !validDiscordID(user.ID) {
		return "", errors.New("Discord identity unavailable")
	}
	return user.ID, nil
}

func (a *App) createSession(w http.ResponseWriter, r *http.Request) bool {
	var replaced string
	if c, err := r.Cookie(sessionCookieName); err == nil {
		replaced = c.Value
	}
	id, csrf, now := randomID(), randomID(), time.Now()
	a.authMu.Lock()
	a.pruneAuthLocked(now)
	delete(a.sessions, replaced)
	if len(a.sessions) >= maxSessions {
		a.authMu.Unlock()
		return false
	}
	a.sessions[id] = authSession{csrf: csrf, expires: now.Add(sessionTTL)}
	a.authMu.Unlock()
	a.setAuthCookie(w, sessionCookieName, id, "/", int(sessionTTL/time.Second))
	return true
}

func (a *App) callback(w http.ResponseWriter, r *http.Request) {
	a.clearAuthCookie(w, oauthStateCookie, "/auth")
	redirect := func(target string) { http.Redirect(w, r, target, http.StatusFound) }
	if !a.takeState(r) {
		redirect("/?auth=failed")
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			redirect("/?auth=cancelled")
		} else {
			redirect("/?auth=failed")
		}
		return
	}
	code := q.Get("code")
	if code == "" || len(code) > 2048 {
		redirect("/?auth=failed")
		return
	}
	accessToken, err := a.exchangeDiscordCode(r.Context(), code)
	if err != nil {
		redirect("/?auth=failed")
		return
	}
	userID, err := a.discordUserID(r.Context(), accessToken)
	if err != nil {
		redirect("/?auth=failed")
		return
	}
	if _, ok := a.adminIDs[userID]; !ok {
		redirect("/?auth=denied")
		return
	}
	if !a.createSession(w, r) {
		redirect("/?auth=failed")
		return
	}
	redirect("/")
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	if s, ok := requestSession(r); ok {
		a.revokeSession(s.id)
	}
	a.clearAuthCookie(w, sessionCookieName, "/")
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id string
		if c, err := r.Cookie(sessionCookieName); err == nil {
			id = c.Value
		}
		session, ok := a.sessionByID(id, time.Now())
		if !ok {
			if id != "" {
				a.clearAuthCookie(w, sessionCookieName, "/")
			}
			problem(w, http.StatusUnauthorized, "Authentication required")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			(r.Header.Get("Origin") != a.cfg.AppOrigin || r.Header.Get("Sec-Fetch-Site") == "cross-site" || !equal(r.Header.Get("X-CSRF-Token"), session.csrf)) {
			problem(w, http.StatusForbidden, "Cross-origin or invalid CSRF request rejected")
			return
		}
		ctx := context.WithValue(r.Context(), authContextKey{}, requestAuth{id: id, csrf: session.csrf})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func publicAssetPath(p string) bool {
	if p == "/" || p == "/index.html" {
		return true
	}
	return strings.HasPrefix(p, "/assets/") && len(p) > len("/assets/") && !strings.ContainsAny(p, "\\\x00") && path.Clean(p) == p
}
