// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type localDiscordRoundTripper func(*http.Request) (*http.Response, error)

func (f localDiscordRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func localDiscordTestRun() Run {
	r := Run{ID: "synthetic", Standalone: true, Approved: true, Documents: []Document{{Kind: "full", State: "accepted"}, {Kind: "teaser", State: "accepted", Text: "Synthetic title\n\nSynthetic teaser"}}}
	setData(&r, RunData{Settings: CampaignSettings{NotesDelivery: true, GuildID: "123", NotesChannelID: "456"}})
	return r
}

func TestLocalDiscordDeliveryGuards(t *testing.T) {
	for name, change := range map[string]func(*App, *Run){
		"private":    func(a *App, r *Run) { r.Private = true },
		"test":       func(a *App, r *Run) { a.cfg.TestMode = true },
		"linked":     func(a *App, r *Run) { r.Standalone = false },
		"attempt":    func(a *App, r *Run) { r.Attempt = 1 },
		"claim":      func(a *App, r *Run) { r.Receipts = []Receipt{{"Scheduler claim", "intent", ""}} },
		"unapproved": func(a *App, r *Run) { r.Approved = false },
		"unaccepted": func(a *App, r *Run) { r.Documents[0].State = "draft" },
		"disabled": func(a *App, r *Run) {
			setData(r, RunData{Settings: CampaignSettings{GuildID: "123", NotesChannelID: "456"}})
		},
		"bad guild": func(a *App, r *Run) {
			setData(r, RunData{Settings: CampaignSettings{NotesDelivery: true, GuildID: "", NotesChannelID: "456"}})
		},
		"bad channel": func(a *App, r *Run) {
			setData(r, RunData{Settings: CampaignSettings{NotesDelivery: true, GuildID: "123", NotesChannelID: "456/messages"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := &App{}
			r := localDiscordTestRun()
			change(a, &r)
			before := slices.Clone(r.Receipts)
			err := a.deliverLocalNotes(context.Background(), &r, nil)
			want := "Approved standalone edition required"
			if name == "disabled" || name == "bad guild" || name == "bad channel" {
				want = "requires enabled notes and a configured guild and channel"
			}
			if err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(r.Receipts, before) {
				t.Fatal("unauthorized delivery was not blocked", err)
			}
		})
	}
}

func TestLocalDiscordDelivery(t *testing.T) {
	const token = "synthetic-bot-secret"
	const cdn = "https://cdn.discordapp.com/attachments/456/789/"
	files := []SchedulerAttachment{{"full.pdf", []byte("%PDF-synthetic")}, {"limerick.pdf", []byte("%PDF-verse")}}
	for _, mode := range []string{"success", "announcement", "post failure", "invalid message", "missing attachment", "duplicate attachment", "mismatch", "oversized CDN", "untrusted URL", "CDN redirect", "wrong guild", "API redirect", "wrong type", "missing type", "null type", "invalid type"} {
		t.Run(mode, func(t *testing.T) {
			a := publicationTestApp(t)
			a.cfg.TestMode = false
			r := localDiscordTestRun()
			data, _ := runData(r)
			h, err := newIntegrationHTTP(localDiscordReceiptName, localDiscordAPI, "Bot "+token)
			if err != nil {
				t.Fatal(err)
			}
			success := mode == "success" || mode == "announcement"
			posts, downloads, calls := 0, 0, 0
			h.client.Transport = localDiscordRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				response := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				redirect := func() (*http.Response, error) {
					resp, _ := response(302, "")
					resp.Header.Set("Location", "https://untrusted.invalid/"+token)
					return resp, nil
				}
				if req.URL.Scheme != "https" {
					t.Fatal("insecure request")
				}
				if req.URL.Host == "discord.com" {
					if req.Header.Get("Authorization") != "Bot "+token {
						t.Fatal("missing bot auth")
					}
					switch req.Method + " " + req.URL.Path {
					case "GET /api/v10/channels/456":
						switch mode {
						case "wrong guild":
							return response(200, `{"id":"456","guild_id":"999","type":0}`)
						case "API redirect":
							return redirect()
						case "announcement":
							return response(200, `{"id":"456","guild_id":"123","type":5}`)
						case "wrong type":
							return response(200, `{"id":"456","guild_id":"123","type":2}`)
						case "missing type":
							return response(200, `{"id":"456","guild_id":"123"}`)
						case "null type":
							return response(200, `{"id":"456","guild_id":"123","type":null}`)
						case "invalid type":
							return response(200, `{"id":"456","guild_id":"123","type":"0"}`)
						}
						return response(200, `{"id":"456","guild_id":"123","type":0}`)
					case "POST /api/v10/channels/456/messages":
						posts++
						saved, err := a.load(r.ID)
						if err != nil || receiptState(saved, localDiscordReceiptName) != "intent" {
							t.Fatal("delivery not journaled before POST", err)
						}
						if err := req.ParseMultipartForm(1 << 20); err != nil {
							t.Fatal("invalid multipart", err)
						}
						defer req.MultipartForm.RemoveAll()
						var payload map[string]any
						wantAttachments := []any{map[string]any{"id": float64(0), "filename": files[0].Filename}, map[string]any{"id": float64(1), "filename": files[1].Filename}}
						if json.Unmarshal([]byte(req.FormValue("payload_json")), &payload) != nil || !reflect.DeepEqual(payload["allowed_mentions"], map[string]any{"parse": []any{}}) || !reflect.DeepEqual(payload["attachments"], wantAttachments) || len(req.MultipartForm.File) != len(files) {
							t.Fatal("invalid payload or mention policy")
						}
						for i, file := range files {
							parts := req.MultipartForm.File[fmt.Sprintf("files[%d]", i)]
							if len(parts) != 1 || parts[0].Filename != file.Filename {
								t.Fatal("wrong multipart file")
							}
							f, err := parts[0].Open()
							if err != nil {
								t.Fatal(err)
							}
							b, err := io.ReadAll(f)
							f.Close()
							if err != nil || integrationDigest(b) != integrationDigest(file.Bytes) {
								t.Fatal("wrong PDF bytes")
							}
						}
						if mode == "post failure" {
							return nil, errors.New(token)
						}
						if mode == "invalid message" {
							return response(200, `{"id":"789","channel_id":"999"}`)
						}
						attachments := []map[string]string{{"filename": files[1].Filename, "url": cdn + files[1].Filename + "?sig=synthetic"}, {"filename": files[0].Filename, "url": cdn + files[0].Filename}}
						switch mode {
						case "missing attachment":
							attachments = attachments[:1]
						case "duplicate attachment":
							attachments[1] = attachments[0]
						case "untrusted URL":
							attachments[0]["url"] = "https://cdn.discordapp.com.untrusted.invalid/" + token
						}
						b, _ := json.Marshal(map[string]any{"id": "789", "channel_id": "456", "attachments": attachments})
						return response(200, string(b))
					}
				} else if req.URL.Host == "cdn.discordapp.com" && req.Method == http.MethodGet {
					downloads++
					saved, err := a.load(r.ID)
					if err != nil || len(saved.Receipts) != 1 || saved.Receipts[0].State != "intent" || !strings.Contains(saved.Receipts[0].Detail, "message 789;") {
						t.Fatal("message ID not journaled before CDN verification", err)
					}
					if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
						t.Fatal("credential sent to CDN")
					}
					if mode == "CDN redirect" {
						return redirect()
					}
					if mode == "mismatch" {
						return response(200, "%PDF-different")
					}
					if mode == "oversized CDN" {
						return response(200, strings.Repeat("x", (8<<20)+1))
					}
					for _, file := range files {
						if strings.HasSuffix(req.URL.Path, "/"+file.Filename) {
							return response(200, string(file.Bytes))
						}
					}
				}
				t.Fatal("unexpected network request")
				return nil, errors.New("unexpected request")
			})
			err = a.sendLocalNotes(context.Background(), &r, files, data.Settings, h)
			if err != nil && (strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "sig=synthetic")) {
				t.Fatal("credential or signed URL leaked in error")
			}
			if mode == "wrong guild" || mode == "API redirect" || strings.HasSuffix(mode, " type") {
				if err == nil || posts != 0 || calls != 1 || len(r.Receipts) != 0 {
					t.Fatal("invalid channel lookup caused side effects", err)
				}
				return
			}
			if posts != 1 {
				t.Fatal("expected exactly one POST", posts)
			}
			if success {
				if err != nil || downloads != len(files) || receiptState(r, localDiscordReceiptName) != "verified" {
					t.Fatal("delivery was not verified", err)
				}
			} else if !errors.Is(err, errLocalDiscordUncertain) || receiptState(r, localDiscordReceiptName) != "intent" {
				t.Fatal("uncertain delivery was not blocked", err)
			}
			r, err = a.load(r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "post failure" && (len(r.Receipts) != 1 || !strings.Contains(r.Receipts[0].Detail, "message 789;")) {
				t.Fatal("message ID not persisted for reconciliation")
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), token) || strings.Contains(string(b), "sig=synthetic") {
				t.Fatal("credential or signed URL persisted")
			}
			// A restarted worker must stop (or return idempotently) before opening any credential or network connection.
			before := calls
			err = a.deliverLocalNotes(context.Background(), &r, nil)
			if calls != before || (success && err != nil) || (!success && !errors.Is(err, errLocalDiscordUncertain)) {
				t.Fatal("previous delivery did not prevent resend", err)
			}
		})
	}
}
