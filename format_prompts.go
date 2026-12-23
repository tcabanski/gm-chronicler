// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"strings"
)

const shortVariantPrompt = `The accepted full recap is the sole factual backbone: never add details from source cues, evidence or context that are absent from it. This is a selective read-aloud opener, not a miniature complete chronicle or a completeness checklist. Preserve pivotal choices, core outcome and actual resumption point. Select only the beats needed to make that arc intelligible. Optional details and omitted secondary beats are not defects; do not demand extra beats merely because they appear in evidence. No padding.`

const proseOpenerPrompt = `Aim for 180–220 body words (tight aim 200) in 2–4 paragraphs. Ordinary upper limit 240 words; only a truly pivotal exceptional beat justifies up to 275. Prefer concise, readable pacing over filling a quota.`

// One format rubric serves writing, targeted editing and independent review.
func formatPrompt(kind string) string {
	switch kind {
	case "full":
		return `Full: the current evidence ledger controls new facts. Cross-check supplied source cues against ledger coverage for material facts wrongly classified as no_event or recap when reviewing. A durable, rich, readable player-facing session chronicle with specific scene headings and connected narrative paragraphs. Cover the first new action through the actual ending, material actions, important choices, discoveries, encounters, setbacks, successes, quiet roleplay, character agency and contributions, consequences and open threads. Show stakes through observed decisions and consequences rather than generic fantasy prose or a combat log. Distinguish what characters learned from what only the GM knows. Material omissions are defects; incidental details are not.`
	case "snarky":
		return "Snarky: sustained affectionate, table-specific deadpan about the party's actual choices and mishaps, not about people. Punch up the irony, never mock players or sensitive subjects.\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "dramatic":
		return "Dramatic: evocative pacing and earned stakes and tension using observed details, never fabricated speeches, feelings, sensory details or cliffhangers.\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "limerick":
		return `Limerick: aim for 4–6 stanzas and 130–180 body words; only a truly pivotal exceptional beat justifies up to 7 stanzas and 220 words. Each stanza has exactly five nonempty lines, AABBA end rhyme (lines 1, 2, 5 rhyme; lines 3, 4 rhyme separately), longer rhythmic lines 1, 2, 5 and shorter lines 3, 4. Aim for natural anapestic bounce and a witty fifth line, no forced facts, headings, bullets or prose; separate stanzas with a blank line.
` + shortVariantPrompt
	case "variant":
		return "Variant: a concise stand-alone prose retelling.\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "campaign so far", "cumulative":
		return `Cumulative: use only the played campaign aggregate and accepted full recap as history. Integrate major arcs and open obligations chronologically, retain important earlier arcs and unresolved threads, update outcomes that actually changed, avoid duplication or rewriting established facts. Make a useful campaign reference rather than a new session recap alone. Not every encounter needs inclusion.`
	case "teaser":
		return `Teaser: only an inviting, spoiler-free short hook for the next session using the accepted player-facing recap. Refer to the party's known situation or stakes without revealing answers, secrets, upcoming encounters, identities, twists, or guessing what happens next. Prefer one short vivid paragraph, a standalone plain title (one line, at most 150 characters), then a blank line and body. Omit anything of uncertain player visibility. Do not expose or solicit private context. Omitted details are not defects.`
	}
	return ""
}

// ponytail: whitespace-delimited words and blank-line-separated stanzas, not
// linguistic tokenization or Markdown rendering. Ignore an optional initial H1.
func bodyMeasures(document string) (words, stanzas int) {
	body := strings.TrimSpace(document)
	if strings.HasPrefix(body, "# ") || strings.HasPrefix(body, "#\t") {
		_, body, _ = strings.Cut(body, "\n")
	}
	words = len(strings.Fields(body))
	inStanza := false
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "" {
			inStanza = false
		} else if !inStanza {
			stanzas++
			inStanza = true
		}
	}
	return
}

func shortMeasurePrompt(kind, document string) string {
	if category(kind) != "variant" {
		return ""
	}
	words, stanzas := bodyMeasures(document)
	measure := fmt.Sprintf("\nMeasured body word count: %d (whitespace-delimited, excluding optional initial H1).", words)
	if kind == "limerick" {
		measure += fmt.Sprintf(" Measured stanza count: %d (blank-line-separated).", stanzas)
	}
	return measure + " These are local measurements of the submitted text, not story facts. Do not pad to meet a target. Prefer replacement over accretion; balance necessary additions with cuts."
}

func checkShortEditGrowth(kind, original, document string) error {
	if category(kind) != "variant" {
		return nil
	}
	oldWords, oldStanzas := bodyMeasures(original)
	words, stanzas := bodyMeasures(document)
	ceiling := 275
	if kind == "limerick" {
		ceiling = 220
		if stanzas > 7 && stanzas > oldStanzas {
			return rejectedEdit("writer edits exceed exceptional stanza limit")
		}
	}
	if words > ceiling && words > oldWords {
		return rejectedEdit("writer edits exceed exceptional word limit")
	}
	return nil
}
