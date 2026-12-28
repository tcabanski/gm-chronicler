// SPDX-License-Identifier: GPL-3.0-or-later
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

type nextPreviewField struct {
	Action   string `json:"action"`
	Current  string `json:"current"`
	Proposed string `json:"proposed"`
}

type nextPreview struct {
	State      string           `json:"state"`
	Number     *int             `json:"number,omitempty"`
	StartsAt   string           `json:"startsAt,omitempty"`
	Title      nextPreviewField `json:"title"`
	Teaser     nextPreviewField `json:"teaser"`
	Message    string           `json:"message,omitempty"`
	Token      string           `json:"token"`
	patch      SchedulerNextContent
	superseded bool
}

func previewField(enabled, manual bool, current, proposed string, fixed bool) nextPreviewField {
	f := nextPreviewField{Current: current, Proposed: current}
	switch {
	case !enabled:
		f.Action = "Off"
	case manual:
		f.Action = "Keep GM edit"
	case fixed:
		f.Action = "Fixed text"
		f.Proposed = proposed
	case proposed == current:
		f.Action = "Unchanged"
		f.Proposed = proposed
	default:
		f.Action = "Update"
		f.Proposed = proposed
	}
	return f
}

func nextPreviewFor(r Run, next *SchedulerSession, superseded bool) (nextPreview, error) {
	data, err := runData(r)
	if err != nil {
		return nextPreview{}, err
	}
	settings := data.Settings
	p := nextPreview{superseded: superseded}
	updates := settings.UpdateNextTitle || settings.UpdateNextTeaser
	hasTarget := next != nil && next.Number != nil
	var currentTitle, currentTeaser string
	var titleManual, teaserManual bool
	if next != nil {
		currentTitle, currentTeaser = next.Content.Title, next.Content.Teaser
		titleManual, teaserManual = next.Content.TitleManual, next.Content.TeaserManual
		if hasTarget {
			number := *next.Number
			p.Number = &number
			p.StartsAt = next.StartsAt
			p.patch = SchedulerNextContent{SlotID: next.ID, Number: number}
		}
	}
	switch {
	case !updates:
		p.State = "Off"
	case !hasTarget:
		p.State = "Waiting for a date"
		p.Message = "Waiting for a dated, numbered next Scheduler slot; refresh after the next game is scheduled."
	default:
		p.State = "Ready"
	}

	docText := ""
	if d := findDoc(&r, "teaser"); d != nil {
		docText = strings.TrimSpace(d.Text)
	}
	title, teaser, _ := strings.Cut(docText, "\n\n")

	proposedTitle := title
	if hasTarget && settings.UpdateNextTitle && !titleManual {
		var finding string
		proposedTitle, finding = teaserSubtitle(title, settings.TitlePrefix, *next.Number)
		if finding != "" {
			proposedTitle = title
			p.State = "Review next game"
			p.Message = fmt.Sprintf("%s. Edit the teaser title to match next Session %d before approval.", finding, *next.Number)
		} else if proposedTitle != currentTitle {
			p.patch.Title = &proposedTitle
		}
	}
	p.Title = previewField(settings.UpdateNextTitle, titleManual, currentTitle, proposedTitle, false)

	proposedTeaser := teaser
	fixed := settings.UpdateNextTeaser && !teaserManual && settings.FixedTeaser != ""
	if fixed {
		proposedTeaser = settings.FixedTeaser
	}
	if hasTarget && settings.UpdateNextTeaser && !teaserManual && proposedTeaser != currentTeaser {
		p.patch.Teaser = &proposedTeaser
	}
	p.Teaser = previewField(settings.UpdateNextTeaser, teaserManual, currentTeaser, proposedTeaser, fixed)
	if next == nil && superseded {
		p.State = "Off"
		p.Title = nextPreviewField{Action: "Off"}
		p.Teaser = nextPreviewField{Action: "Off"}
		p.Message = "Intervening session already started"
	}

	plan := nextPreviewTarget(p)
	p.Token = hash([]byte(r.ID + "\n" + strconv.Itoa(r.Version) + "\n" + r.Slot + "\n" + plan))
	return p, nil
}

func nextPreviewTarget(p nextPreview) string {
	plan, _ := json.Marshal(struct {
		State      string               `json:"state"`
		Number     *int                 `json:"number,omitempty"`
		StartsAt   string               `json:"startsAt,omitempty"`
		Title      nextPreviewField     `json:"title"`
		Teaser     nextPreviewField     `json:"teaser"`
		Patch      SchedulerNextContent `json:"patch"`
		Superseded bool                 `json:"superseded"`
	}{p.State, p.Number, p.StartsAt, p.Title, p.Teaser, p.patch, p.superseded})
	return string(plan)
}

func nextContentDetail(preview nextPreview) string {
	return fmt.Sprintf("title: %s; teaser: %s", preview.Title.Action, preview.Teaser.Action)
}

// Read-only preview of next-slot content updates for managed linked runs.
func (a *App) nextPreviewHTTP(w http.ResponseWriter, req *http.Request) {
	a.mu.Lock()
	run, err := a.load(req.PathValue("id"))
	a.mu.Unlock()
	if err != nil {
		problem(w, 404, "Run not found")
		return
	}
	if run.Private || run.Standalone || a.testModeEnabled() || !linkedID(run.CampaignID) {
		problem(w, 404, "Managed linked run not found")
		return
	}
	run.OperatorAssisted = true
	_, _, next, superseded, err := a.authorityState(run)
	if err != nil {
		problem(w, 409, "Scheduler authority unavailable")
		return
	}
	preview, err := nextPreviewFor(run, next, superseded)
	if err != nil {
		problem(w, 422, err.Error())
		return
	}
	respond(w, preview)
}
