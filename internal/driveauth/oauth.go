// SPDX-License-Identifier: GPL-3.0-or-later

// Package driveauth provides installed-client Google OAuth and guarded Drive trashing.
package driveauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	authorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenURL     = "https://oauth2.googleapis.com/token"
	driveScope   = "https://www.googleapis.com/auth/drive"
	refreshEarly = time.Minute
)

var googleHTTP = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func send(req *http.Request) (*http.Response, error) {
	resp, err := googleHTTP.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, errors.New("Google request failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("Google request rejected (HTTP %d)", resp.StatusCode)
	}
	return resp, nil
}

func validBearer(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~+/=", c)) {
			return false
		}
	}
	return true
}

func exchange(ctx context.Context, client credentials, form url.Values, previousRefresh string) (savedToken, error) {
	form.Set("client_id", client.ID)
	form.Set("client_secret", client.Secret)
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return savedToken{}, errors.New("cannot create OAuth request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := send(req)
	if err != nil {
		return savedToken{}, err
	}
	defer resp.Body.Close()
	var data struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		TokenType    string  `json:"token_type"`
		ExpiresIn    int64   `json:"expires_in"`
		Scope        *string `json:"scope"`
	}
	if err := decode(resp.Body, &data); err != nil {
		return savedToken{}, err
	}
	if data.Scope != nil && !strings.Contains(" "+strings.Join(strings.Fields(*data.Scope), " ")+" ", " "+driveScope+" ") {
		return savedToken{}, errors.New("Google did not grant full Drive scope")
	}
	if data.RefreshToken == "" {
		data.RefreshToken = previousRefresh
	}
	if !validBearer(data.AccessToken) || strings.TrimSpace(data.RefreshToken) == "" || !strings.EqualFold(data.TokenType, "Bearer") || data.ExpiresIn <= 0 || data.ExpiresIn > int64((1<<63-1)/time.Second) {
		return savedToken{}, errors.New("invalid OAuth token response (offline access required)")
	}
	token := savedToken{client.ID, data.AccessToken, data.RefreshToken, start.Add(time.Duration(data.ExpiresIn) * time.Second)}
	return token, nil
}

// Source supplies access tokens and persists refreshed credentials. Share one
// Source per token file within a process.
type Source struct {
	mu     sync.Mutex
	client credentials
	path   string
	token  savedToken
	dirty  bool
}

// New loads an authorized installed client and its private token file.
func New(clientFile, tokenFile string) (*Source, error) {
	client, err := loadClient(clientFile)
	if err != nil {
		return nil, err
	}
	path, err := absolutePath(tokenFile)
	if err != nil || tokenFile == "" {
		return nil, errors.New("invalid token path")
	}
	var token savedToken
	if err := readFile(path, true, &token); err != nil {
		return nil, err
	}
	if token.ClientID != client.ID || !validBearer(token.AccessToken) || strings.TrimSpace(token.RefreshToken) == "" || token.Expiry.IsZero() {
		return nil, errors.New("invalid token file or mismatched client")
	}
	return &Source{client: client, path: path, token: token}, nil
}

// Token returns a bearer access token, refreshing early when needed.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Save any rotated refresh token before another exchange, even if the
	// previous disk write failed. Never return an unpersisted access token.
	if s.dirty {
		if err := saveToken(s.path, s.token); err != nil {
			return "", err
		}
		s.dirty = false
	}
	if time.Until(s.token.Expiry) > refreshEarly {
		return s.token.AccessToken, nil
	}
	if err := checkTokenFile(s.path); err != nil {
		return "", err
	}
	token, err := exchange(ctx, s.client, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {s.token.RefreshToken},
	}, s.token.RefreshToken)
	if err != nil {
		return "", err
	}
	s.token, s.dirty = token, true
	if err := saveToken(s.path, token); err != nil {
		return "", err
	}
	s.dirty = false
	if !time.Now().Before(token.Expiry) {
		return "", errors.New("received expired access token")
	}
	return token.AccessToken, nil
}

func randomURLString() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("cannot generate OAuth randomness")
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

type callbackResult struct {
	code   string
	denied bool
}

func callback(host, state string, results chan<- callbackResult) http.HandlerFunc {
	var once sync.Once
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet || r.URL.Path != "/callback" || r.Host != host {
			http.NotFound(w, r)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
			return
		}
		code, denied := q.Get("code"), q.Get("error") != ""
		if (code != "") == denied || len(q["code"]) > 1 || len(q["error"]) > 1 {
			http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
			return
		}
		accepted := false
		once.Do(func() {
			accepted = true
			fmt.Fprintln(w, "OAuth response received. Return to the application.")
			_ = http.NewResponseController(w).Flush()
			results <- callbackResult{code, denied}
		})
		if !accepted {
			http.Error(w, "OAuth response already received", http.StatusConflict)
		}
	}
}

func consentURL(clientID, redirect, state, verifier string) string {
	challenge := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {driveScope}, "access_type": {"offline"}, "prompt": {"consent"},
		"state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	return authorizeURL + "?" + query.Encode()
}

// Authorize prints a browser consent URL and waits for the loopback callback.
// The caller should provide a context with a deadline and may cancel it at any time.
func Authorize(ctx context.Context, clientFile, tokenFile string, output io.Writer) error {
	client, err := loadClient(clientFile)
	if err != nil {
		return err
	}
	clientPath, err := absolutePath(clientFile)
	if err != nil {
		return errors.New("invalid client path")
	}
	path, err := absolutePath(tokenFile)
	if err != nil || tokenFile == "" || path == clientPath || output == nil {
		return errors.New("invalid token path or consent output")
	}
	if err := checkTokenFile(path); err != nil {
		return err
	}
	state, err := randomURLString()
	if err != nil {
		return err
	}
	verifier, err := randomURLString()
	if err != nil {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("cannot open OAuth loopback listener")
	}
	defer listener.Close()
	host := listener.Addr().String()
	redirect := "http://" + host + "/callback"
	results := make(chan callbackResult, 1)
	server := &http.Server{Handler: callback(host, state, results), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	defer server.Close()
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	if _, err := fmt.Fprintln(output, consentURL(client.ID, redirect, state, verifier)); err != nil {
		return errors.New("cannot print OAuth consent URL")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-failed:
		return errors.New("OAuth callback server stopped")
	case result := <-results:
		if result.denied {
			return errors.New("Google consent denied")
		}
		token, err := exchange(ctx, client, url.Values{
			"grant_type": {"authorization_code"}, "code": {result.code},
			"redirect_uri": {redirect}, "code_verifier": {verifier},
		}, "")
		if err != nil {
			return err
		}
		return saveToken(path, token)
	}
}
