// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"time"
)

const localDiscordReceiptName = "Standalone Discord"
const localDiscordAPI = "https://discord.com/api/v10"

var errLocalDiscordUncertain = errors.New("Standalone Discord delivery uncertain; reconcile manually before continuing, do not resend")

func (a *App) deliverLocalNotes(ctx context.Context, r *Run, files []SchedulerAttachment) error {
	if !r.Standalone || r.Private || a.testModeEnabled() || r.Attempt != 0 || receiptState(*r, "Scheduler claim") != "" || !r.Approved || !allAccepted(*r) {
		return errors.New("Approved standalone edition required for Discord delivery")
	}
	switch receiptState(*r, localDiscordReceiptName) {
	case "verified":
		return nil
	case "":
	default:
		return errLocalDiscordUncertain
	}
	data, err := runData(*r)
	if err != nil {
		return errors.New("Standalone Discord settings unavailable")
	}
	settings := data.Settings
	if !settings.NotesDelivery || !snowflake(settings.GuildID) || !snowflake(settings.NotesChannelID) {
		return errors.New("Standalone Discord requires enabled notes and a configured guild and channel")
	}
	if err := a.validateLocal(*r); err != nil {
		return err
	}
	token, err := secret(a.cfg.DiscordTokenFile)
	if err != nil || token == "" {
		return errors.New("Standalone Discord bot credential unavailable")
	}
	h, err := newIntegrationHTTP(localDiscordReceiptName, localDiscordAPI, "Bot "+token)
	if err != nil {
		return err
	}
	defer h.client.CloseIdleConnections()
	return a.sendLocalNotes(ctx, r, files, settings, h)
}

// Called only after the standalone authorization and frozen settings checks.
func (a *App) sendLocalNotes(ctx context.Context, r *Run, files []SchedulerAttachment, settings CampaignSettings, h *integrationHTTP) error {
	want, err := notesDigests(files)
	if err != nil {
		return errors.New("Standalone Discord invalid PDF attachments")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	endpoint := "/channels/" + settings.NotesChannelID
	var channel struct {
		ID      string `json:"id"`
		GuildID string `json:"guild_id"`
		Type    *int   `json:"type"`
	}
	if err := h.json(ctx, http.MethodGet, endpoint, nil, &channel); err != nil {
		return err
	}
	if channel.ID != settings.NotesChannelID || channel.GuildID != settings.GuildID {
		return errors.New("Standalone Discord channel does not belong to the configured guild")
	}
	if channel.Type == nil || (*channel.Type != 0 && *channel.Type != 5) {
		return errors.New("Standalone Discord requires a guild text or announcement channel")
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	type attachment struct {
		ID       int    `json:"id"`
		Filename string `json:"filename"`
	}
	attachments := make([]attachment, 0, len(files))
	for i, file := range files {
		part, err := writer.CreateFormFile(fmt.Sprintf("files[%d]", i), file.Filename)
		if err != nil {
			return errors.New("Standalone Discord multipart preparation failed")
		}
		if _, err := part.Write(file.Bytes); err != nil {
			return errors.New("Standalone Discord multipart preparation failed")
		}
		attachments = append(attachments, attachment{i, file.Filename})
	}
	payload, err := json.Marshal(map[string]any{
		"attachments":      attachments,
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	if err != nil || writer.WriteField("payload_json", string(payload)) != nil || writer.Close() != nil {
		return errors.New("Standalone Discord multipart preparation failed")
	}

	intent, _ := json.Marshal(want)
	if err := a.receipt(r, localDiscordReceiptName, "intent", fmt.Sprintf("Guild %s, channel %s; %s", settings.GuildID, settings.NotesChannelID, intent)); err != nil {
		return err
	}
	// Even a failed POST or crash after the intent may have created a message.
	// ponytail: manual reconciliation only; add a read-only message lookup if needed.
	response, err := h.request(ctx, http.MethodPost, h.base+endpoint+"/messages", writer.FormDataContentType(), h.auth, &body, integrationJSONLimit)
	if err != nil {
		return errLocalDiscordUncertain
	}
	var message struct {
		ID          string `json:"id"`
		ChannelID   string `json:"channel_id"`
		Attachments []struct {
			Filename string `json:"filename"`
			URL      string `json:"url"`
		} `json:"attachments"`
	}
	if json.Unmarshal(response, &message) != nil || !snowflake(message.ID) {
		return errLocalDiscordUncertain
	}
	detail := fmt.Sprintf("Guild %s, channel %s, message %s; %s", settings.GuildID, settings.NotesChannelID, message.ID, intent)
	if err := a.receipt(r, localDiscordReceiptName, "intent", detail); err != nil {
		return errLocalDiscordUncertain
	}
	if message.ChannelID != settings.NotesChannelID || len(message.Attachments) != len(want) {
		return errLocalDiscordUncertain
	}
	remaining := make(map[string]string, len(want))
	for _, file := range want {
		remaining[file.Filename] = file.SHA256
	}
	for _, file := range message.Attachments {
		digest, ok := remaining[file.Filename]
		if !ok || !trustedDiscordAttachment(file.URL) {
			return errLocalDiscordUncertain
		}
		// Never authenticate CDN requests, even to a Discord-owned host.
		b, err := h.request(ctx, http.MethodGet, file.URL, "", "", nil, 8<<20)
		if err != nil || integrationDigest(b) != digest {
			return errLocalDiscordUncertain
		}
		delete(remaining, file.Filename)
	}
	return a.receipt(r, localDiscordReceiptName, "verified", detail)
}

func trustedDiscordAttachment(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Fragment == "" && (u.Host == "cdn.discordapp.com" || u.Host == "media.discordapp.net")
}
