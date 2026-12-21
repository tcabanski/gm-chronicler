// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	integrationJSONLimit = 4 << 20
	integrationFileLimit = 32 << 20
	integrationPageLimit = 1000
)

// Integration HTTP errors intentionally omit request URLs, response bodies and underlying
// transport errors: all may contain credentials or private campaign data.
type IntegrationError struct {
	Service string
	Status  int
}

func (e *IntegrationError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s request failed (HTTP %d)", e.Service, e.Status)
	}
	return e.Service + " request failed"
}

type integrationHTTP struct {
	service, base, auth string
	client              *http.Client
}

func newIntegrationHTTP(service, base, auth string) (*integrationHTTP, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New(service + " invalid base URL")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &integrationHTTP{service: service, base: strings.TrimRight(u.String(), "/"), auth: auth, client: &http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (h *integrationHTTP) request(ctx context.Context, method, target, contentType, auth string, body io.Reader, limit int64) ([]byte, error) {
	fail := &IntegrationError{Service: h.service}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fail
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fail
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &IntegrationError{Service: h.service, Status: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, fail
	}
	return data, nil
}

func (h *integrationHTTP) json(ctx context.Context, method, endpoint string, in, out any) error {
	var body io.Reader
	var contentType string
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil || len(data) > integrationJSONLimit {
			return &IntegrationError{Service: h.service}
		}
		body = bytes.NewReader(data)
		contentType = "application/json"
	}
	data, err := h.request(ctx, method, h.base+endpoint, contentType, h.auth, body, integrationJSONLimit)
	if err != nil {
		return err
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return &IntegrationError{Service: h.service}
	}
	return nil
}

func integrationID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#%\r\n\t ")
}

func integrationDigest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// SchedulerClient is read-only unless writes are explicitly enabled by the caller.
type SchedulerClient struct {
	http        *integrationHTTP
	allowWrites bool
}

type SchedulerCampaign struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type SchedulerWorkflow struct {
	Status   string          `json:"status"`
	Settings json.RawMessage `json:"settings"`
	Cast     json.RawMessage `json:"cast"`
	Rules    json.RawMessage `json:"rules"`
}

type SchedulerContent struct {
	Title        string `json:"title"`
	Teaser       string `json:"teaser"`
	TitleManual  bool   `json:"titleManual"`
	TeaserManual bool   `json:"teaserManual"`
}

type SchedulerProcessing struct {
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	Reason    string `json:"reason"`
	LastError string `json:"lastError"`
}

type SchedulerSession struct {
	ID          string              `json:"id"`
	CampaignID  string              `json:"campaignId,omitempty"`
	Number      *int                `json:"number"`
	StartsAt    string              `json:"startsAt"`
	Duration    int                 `json:"duration"`
	Skipped     bool                `json:"skipped"`
	SessionZero bool                `json:"sessionZero"`
	Content     SchedulerContent    `json:"content"`
	Processing  SchedulerProcessing `json:"processing"`
}

type SchedulerStart struct {
	ID            string `json:"id"`
	CampaignID    string `json:"campaignId"`
	Number        *int   `json:"number"`
	ProcessStatus string `json:"processStatus"`
	Attempts      int    `json:"attempts"`
}

type SchedulerResult struct {
	Attempt   int    `json:"attempt"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

type SchedulerProgress struct {
	Attempt  int    `json:"attempt"`
	Sequence int    `json:"sequence"`
	Stage    string `json:"stage"`
	State    string `json:"state"`
}

type SchedulerNextContent struct {
	SlotID string  `json:"slotId"`
	Number int     `json:"number"`
	Title  *string `json:"title,omitempty"`
	Teaser *string `json:"teaser,omitempty"`
}

type SchedulerAPI interface {
	Campaigns(context.Context) ([]SchedulerCampaign, error)
	Workflow(context.Context, string) (SchedulerWorkflow, error)
	Sessions(context.Context, string) ([]SchedulerSession, error)
	StartProcessing(context.Context, string, string) (SchedulerStart, error)
	SetResult(context.Context, string, string, SchedulerResult) error
	SetNextContent(context.Context, string, SchedulerNextContent) error
}

func NewSchedulerClient(base, token string, allowWrites bool) (*SchedulerClient, error) {
	h, err := newIntegrationHTTP("scheduler", base, "Bearer "+token)
	if err != nil {
		return nil, err
	}
	return &SchedulerClient{http: h, allowWrites: allowWrites}, nil
}

func (s *SchedulerClient) Campaigns(ctx context.Context) ([]SchedulerCampaign, error) {
	var out []SchedulerCampaign
	err := s.http.json(ctx, http.MethodGet, "/campaigns", nil, &out)
	if err == nil && out == nil {
		err = errors.New("scheduler invalid campaigns")
	}
	return out, err
}

func (s *SchedulerClient) Workflow(ctx context.Context, id string) (SchedulerWorkflow, error) {
	var out SchedulerWorkflow
	if !integrationID(id) {
		return out, errors.New("scheduler invalid campaign ID")
	}
	err := s.http.json(ctx, http.MethodGet, "/campaigns/"+url.PathEscape(id)+"/workflow", nil, &out)
	if err == nil && (out.Settings == nil || out.Cast == nil || out.Rules == nil) {
		err = errors.New("scheduler incomplete workflow")
	}
	return out, err
}

func (s *SchedulerClient) Sessions(ctx context.Context, campaignID string) ([]SchedulerSession, error) {
	if !integrationID(campaignID) {
		return nil, errors.New("scheduler invalid campaign ID")
	}
	out := []SchedulerSession{}
	offset := 0
	seen := map[string]bool{}
	for range integrationPageLimit {
		var page struct {
			Rows []SchedulerSession `json:"rows"`
			More *bool              `json:"more"`
		}
		if err := s.http.json(ctx, http.MethodGet, "/campaigns/"+url.PathEscape(campaignID)+"/sessions?offset="+strconv.Itoa(offset), nil, &page); err != nil {
			return nil, err
		}
		if page.Rows == nil || page.More == nil {
			return nil, errors.New("scheduler invalid session page")
		}
		for _, row := range page.Rows {
			if !integrationID(row.ID) || (row.CampaignID != "" && row.CampaignID != campaignID) || seen[row.ID] {
				return nil, errors.New("scheduler invalid or repeated session row")
			}
			row.CampaignID = campaignID
			seen[row.ID] = true
			out = append(out, row)
		}
		if !*page.More {
			return out, nil
		}
		if len(page.Rows) == 0 {
			return nil, errors.New("scheduler incomplete session page")
		}
		offset += len(page.Rows)
	}
	return nil, errors.New("scheduler session page limit exceeded")
}

func (s *SchedulerClient) requireWrite(id string) error {
	if !s.allowWrites {
		return errors.New("scheduler is read-only")
	}
	if !integrationID(id) {
		return errors.New("scheduler invalid ID")
	}
	return nil
}

func (s *SchedulerClient) StartProcessing(ctx context.Context, campaignID, slotID string) (SchedulerStart, error) {
	var out SchedulerStart
	if err := s.requireWrite(campaignID); err != nil {
		return out, err
	}
	if !integrationID(slotID) {
		return out, errors.New("scheduler invalid slot ID")
	}
	err := s.http.json(ctx, http.MethodPost, "/campaigns/"+url.PathEscape(campaignID)+"/sessions/"+url.PathEscape(slotID)+"/processing/start", nil, &out)
	if err == nil && (out.ID != slotID || out.CampaignID != campaignID || out.Number == nil || *out.Number < 0 || out.Attempts < 1 || out.ProcessStatus != "processing") {
		err = errors.New("scheduler invalid start receipt")
	}
	return out, err
}

func (s *SchedulerClient) SetResult(ctx context.Context, campaignID, slotID string, result SchedulerResult) error {
	if err := s.requireWrite(campaignID); err != nil {
		return err
	}
	if !integrationID(slotID) || result.Attempt < 1 || (result.Status != "succeeded" && result.Status != "failed") || (result.Status == "succeeded" && result.LastError != "") || (result.Status == "failed" && result.Reason == "" && result.LastError == "") {
		return errors.New("scheduler invalid processing result")
	}
	return s.http.json(ctx, http.MethodPut, "/campaigns/"+url.PathEscape(campaignID)+"/sessions/"+url.PathEscape(slotID)+"/processing/result", result, nil)
}

func (s *SchedulerClient) SetNextContent(ctx context.Context, campaignID string, content SchedulerNextContent) error {
	if err := s.requireWrite(campaignID); err != nil {
		return err
	}
	if !integrationID(content.SlotID) || content.Number < 0 || (content.Title == nil && content.Teaser == nil) {
		return errors.New("scheduler invalid next content")
	}
	return s.http.json(ctx, http.MethodPatch, "/campaigns/"+url.PathEscape(campaignID)+"/next-content", content, nil)
}

func (s *SchedulerClient) SetProgress(ctx context.Context, campaignID, slotID string, progress SchedulerProgress) error {
	if err := s.requireWrite(campaignID); err != nil {
		return err
	}
	if !integrationID(slotID) || progress.Attempt < 1 || progress.Attempt > 2147483647 || progress.Sequence < 1 || progress.Sequence > 2147483647 {
		return errors.New("scheduler invalid processing progress")
	}
	switch progress.Stage {
	case "intake", "writing", "review", "publication", "delivery", "cleanup":
	default:
		return errors.New("scheduler invalid progress stage")
	}
	switch progress.State {
	case "running", "waiting", "attention", "interrupted":
	default:
		return errors.New("scheduler invalid progress state")
	}
	return s.http.json(ctx, http.MethodPut, "/campaigns/"+url.PathEscape(campaignID)+"/sessions/"+url.PathEscape(slotID)+"/processing/progress", progress, nil)
}

type SchedulerAttachment struct {
	Filename string
	Bytes    []byte
}

type SchedulerAttachmentDigest struct {
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
}

type SchedulerNotesReceipt struct {
	Status      string                      `json:"status"`
	MessageID   string                      `json:"messageId"`
	Attachments []SchedulerAttachmentDigest `json:"attachments"`
}

var schedulerPDFName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,115}\.pdf$`)

func notesDigests(files []SchedulerAttachment) ([]SchedulerAttachmentDigest, error) {
	if len(files) < 1 || len(files) > 5 {
		return nil, errors.New("scheduler requires 1–5 PDFs")
	}
	var total int
	seen := map[string]bool{}
	want := make([]SchedulerAttachmentDigest, 0, len(files))
	for _, file := range files {
		name := strings.ToLower(file.Filename)
		if !schedulerPDFName.MatchString(file.Filename) || strings.Contains(file.Filename, "..") || seen[name] || !bytes.HasPrefix(file.Bytes, []byte("%PDF-")) || len(file.Bytes) > (8<<20)-total {
			return nil, errors.New("scheduler invalid PDF name, content or size")
		}
		seen[name] = true
		total += len(file.Bytes)
		want = append(want, SchedulerAttachmentDigest{file.Filename, integrationDigest(file.Bytes)})
	}
	return want, nil
}

func (r SchedulerNotesReceipt) verify(want []SchedulerAttachmentDigest) error {
	if r.Status != "verified" || !integrationID(r.MessageID) || len(r.Attachments) != len(want) || len(want) == 0 {
		return errors.New("scheduler notes not verified")
	}
	remaining := map[string]string{}
	for _, file := range want {
		remaining[file.Filename] = file.SHA256
	}
	if len(remaining) != len(want) {
		return errors.New("scheduler duplicate intended notes filename")
	}
	for _, file := range r.Attachments {
		digest, ok := remaining[file.Filename]
		if !ok || digest != file.SHA256 {
			return errors.New("scheduler notes receipt digest mismatch")
		}
		delete(remaining, file.Filename)
	}
	return nil
}

func (s *SchedulerClient) PostNotes(ctx context.Context, campaignID, slotID string, attempt int, files []SchedulerAttachment) error {
	if err := s.requireWrite(campaignID); err != nil {
		return err
	}
	if !integrationID(slotID) || attempt < 1 {
		return errors.New("scheduler invalid notes request")
	}
	if _, err := notesDigests(files); err != nil {
		return err
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("attempt", strconv.Itoa(attempt)); err != nil {
		return err
	}
	for _, file := range files {
		part, err := writer.CreateFormFile("files", file.Filename)
		if err != nil {
			return err
		}
		if _, err = part.Write(file.Bytes); err != nil {
			return err
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	_, err := s.http.request(ctx, http.MethodPost, s.http.base+"/campaigns/"+url.PathEscape(campaignID)+"/sessions/"+url.PathEscape(slotID)+"/notes", writer.FormDataContentType(), s.http.auth, &buf, integrationJSONLimit)
	return err
}

func (s *SchedulerClient) GetNotes(ctx context.Context, campaignID, slotID string, attempt int) (SchedulerNotesReceipt, error) {
	var out SchedulerNotesReceipt
	if !integrationID(campaignID) || !integrationID(slotID) || attempt < 1 {
		return out, errors.New("scheduler invalid notes request")
	}
	err := s.http.json(ctx, http.MethodGet, "/campaigns/"+url.PathEscape(campaignID)+"/sessions/"+url.PathEscape(slotID)+"/notes?attempt="+strconv.Itoa(attempt), nil, &out)
	return out, err
}

type FoundryClient struct{ http *integrationHTTP }

type FoundryUpdate struct {
	World  string `json:"world"`
	Title  string `json:"title"`
	Teaser string `json:"teaser"`
	Date   string `json:"date"`
	Time   string `json:"time"`
}

type FoundryReceipt struct {
	Queued bool `json:"queued"`
}

type FoundryAPI interface {
	QueueUpdate(context.Context, FoundryUpdate) (FoundryReceipt, error)
}

func NewFoundryClient(base, token string) (*FoundryClient, error) {
	auth := ""
	if token != "" {
		auth = "Bearer " + token
	}
	h, err := newIntegrationHTTP("foundry", base, auth)
	if err != nil {
		return nil, err
	}
	return &FoundryClient{http: h}, nil
}

func (f *FoundryClient) QueueUpdate(ctx context.Context, update FoundryUpdate) (FoundryReceipt, error) {
	if update.World == "" || update.Date == "" || update.Time == "" {
		return FoundryReceipt{}, errors.New("foundry incomplete session update")
	}
	var response struct {
		Success bool `json:"success"`
	}
	if err := f.http.json(ctx, http.MethodPost, "/update-session", update, &response); err != nil {
		return FoundryReceipt{}, err
	}
	if !response.Success {
		return FoundryReceipt{}, errors.New("foundry did not acknowledge queueing")
	}
	// The bridge acknowledges queueing, not execution in Foundry.
	return FoundryReceipt{Queued: true}, nil
}
