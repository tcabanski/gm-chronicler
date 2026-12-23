// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"regexp"
	"strings"
)

const storyProsePrompt = `Tell the story in natural, idiomatic human language, not telegrams, stock AI phrases, generic fantasy grandeur or an inventory of events. Use connected sentences, varied rhythm and concrete verbs. No em or en dashes except in names or exact quotations. Allocate space by choices, pivots, discoveries, consequences, relationships, clue chains and payoffs, quiet roleplay, risks and costs, not the number of attacks. Compress routine combat exchanges; cut routine preparations and individual spell effects unless pivotal. When tactics are the story, give them space: preserve consequential choices, their sequence, named agency, stakes and outcomes. Omit routine attacks, rolls, turns, hero points, leveling and table logistics; never restore optional mechanics for completeness. Preserve material chronology, who did what and what was actually known. An attempt or promise is not its fulfillment; a claim is not an established outcome. Do not invent feelings, motives, dialogue or consequences. Finish in the selected voice on the strongest supported image, genuine unresolved thread, wry sting, hard-earned change or concrete actual resumption point. Delete any weaker trailing sentence, including generic what-happens-next uncertainty or administrative healing footers. Never manufacture a cliffhanger or preview unplayed events.
Judge only the selected format against these standards. In review, identify concrete prose or narrative defects, not alternative personal preferences. Request specific cuts or compressions for unnecessary excess rather than expanding the draft. Keep normal lengths even after edits. For length exceptions, identify the specific pivotal beat or actual narrative density that warrants the space. Length alone is not grounds for a hard hold. Neither pad sparse material nor truncate essential story to meet a count.`

const shortVariantPrompt = `The accepted full recap is the sole factual backbone: never add details from source cues, evidence or context that are absent from it. Players choose ONE version to read aloud, not multiple perspectives. Tell the same story with the same emphasis as the accepted full: preserve key decisions, named agency, stakes, consequences and actual resumption point. Adapt compression, tone, rhythm and form, not story priorities. Never seek different information, spotlight or ending just for variety; the same payoff or exact quote across formats is a strength when it best serves the story. This is a selective read-aloud opener, not a miniature complete chronicle or a completeness checklist. Select only the beats needed to make that arc intelligible. Optional details and omitted secondary beats are not defects; do not demand extra beats merely because they appear in evidence. No padding.`

const proseOpenerPrompt = `Normally 190–210 body words (aim 200) in 2–4 paragraphs. Only a truly pivotal exceptional beat justifies up to 275 words. Prefer concise, readable pacing over filling a quota.`

// One format rubric serves writing, targeted editing and independent review.
func formatPrompt(kind, mode string) string {
	var rubric string
	switch kind {
	case "full":
		rubric = `Full: the current evidence ledger controls new facts. Cross-check supplied source cues against ledger coverage for material facts wrongly classified as no_event or recap when reviewing. Write a durable, rich session chronicle with specific scene headings and connected narrative paragraphs. Follow the first new action through the actual ending, building scenes around important decisions, discoveries, setbacks, successes and open threads. Connect clues to their payoffs, quiet roleplay to relationships and character contributions to consequences, so the reader understands why events matter. Distinguish what characters learned from what only the GM knows. Material omissions are defects; incidental details are not. Normally 900–1050 body words (aim 950); sparse sessions may be shorter. Only exceptional narrative density justifies up to 1800 words, including consequential tactical sequences when needed, not routine roll logs.`
	case "snarky":
		rubric = `Snarky: a sustained affectionate roast a player can perform aloud, not a generic weary narrator. Make the party's actual choices and absurd logic funny: set up their reasoning with a straight face, let the real consequences puncture it, escalate through linked decisions, and call back to earlier setups when supported. Let the story itself deliver the jokes; use short punchlines at sentence or paragraph ends, with no explanation after the laugh. Keep comic energy through the middle as well as the close; let real grief or sacrifice stand unmocked. Never mock players or sensitive subjects, invent events or dialogue, or pad for a joke.
Synthetic craft example only, not campaign facts. Before: Mira stacked crates against the door to stop pursuers. The party then needed to leave that way, so Dev removed the crates one at a time. After: Mira's solution to people coming through the door was to make it a wall. Next item of business: going through the wall. Dev uninstalled it, one crate at a time. Learn the setup, reversal and punchline placement; never borrow these lines or details in an output.
In independent review, silently test the jokes as heard aloud: identify 2–3 genuinely funny, fact-anchored setups and payoffs across separate paragraphs, not just places with a sarcastic tone. Do not credit bare understatement, neutral combat laundry lists, stock asides or funny source quotes alone as authored humor. A straight summary with wry bookends fails the required voice (major, code voice), not merely a matter of taste. Locate flat passages and give precise actionable guidance on which actual choice, contradiction or consequence could supply a setup and payoff. In targeted edits, replace those weak passages in place rather than adding a joke appendix; preserve unaffected text, facts and emphasis, and stay within length targets.` + "\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "dramatic":
		rubric = `Dramatic: build a concrete previously-on opener with earned stakes, rising tension and varied pace. Use restraint, specific observed details, decisive character agency and genuine cost; let quiet moments set up consequential turns. Carry real tension to the actual point of resumption without fabricated speeches, feelings, sensory details or cliffhangers.` + "\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "limerick":
		rubric = `Limerick: normally 5 stanzas and 150–165 body words; use fewer stanzas for sparse stories. Only a truly pivotal exceptional beat justifies up to 7 stanzas and 220 words. Each stanza has exactly five nonempty lines, AABBA end rhyme (lines 1, 2, 5 rhyme; lines 3, 4 rhyme separately), longer rhythmic lines 1, 2, 5 and shorter lines 3, 4. Give each stanza one story beat and a witty fifth line. Read aloud for natural rhyme and anapestic bounce; avoid forced facts, awkward breaks, inverted syntax for rhyme, headings, bullets or prose. Separate stanzas with a blank line.` + "\n" + shortVariantPrompt
	case "variant":
		rubric = "Variant: a concise stand-alone prose retelling.\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "campaign so far", "cumulative":
		rubric = `Cumulative: preserve material chronology and carry forward open obligations; resolve an obligation only when supported by the accepted full recap. Default narrator is Brondar Vellumdelve of Absalom, a learned dwarven historian dryly exasperated by adventurer methodology, increasingly invested in their fate and worried that future scholars will suspect satire. This is a writing persona, not a campaign fact. Let humor yield to real grief or sacrifice; invent no lore.` + "\n" + chronicleInstructions(mode)
		if mode == "continuation" || mode == "initial" {
			rubric += ` Do not add a heading. Normally one or two paragraphs of 100–175 body words; quiet sessions 50–100, significant ones 175–250, exceptional climaxes up to 300.`
		}
	case "teaser":
		rubric = `Teaser: only an inviting, spoiler-free short hook for the next session using the accepted player-facing recap. Refer to the party's known situation or stakes without revealing answers, secrets, upcoming encounters, identities, twists, or guessing what happens next. Offer a brief, meaningful player-known hook: if a real choice remains, give the players a meaningful decision to anticipate, not a rhetorical yes/no question; otherwise use a concrete known situation without inventing a decision. Prefer one vivid paragraph of 50–80 body words, flexible up to 100, preceded by a distinct evocative plain subtitle only (one line, at most 150 characters) and a blank line. Never include Session N, #N, or a campaign prefix in the subtitle: numbering is automatic. Review must request removal of any such prefix. Omit anything of uncertain player visibility. Do not expose or solicit private context. Omitted details are not defects.`
	default:
		return ""
	}
	return storyProsePrompt + "\n" + rubric
}

// Python's Unicode \w is alphanumeric (letters and numbers) plus underscore.
var bodyWord = regexp.MustCompile(`[\p{L}\p{N}_]+(?:['’-][\p{L}\p{N}_]+)*`)

// Ignore an optional initial H1, or the plain title for a teaser.
func bodyMeasures(document string, kind ...string) (words, stanzas int) {
	body := strings.TrimSpace(document)
	if strings.HasPrefix(body, "# ") || strings.HasPrefix(body, "#\t") || (len(kind) > 0 && kind[0] == "teaser") {
		_, body, _ = strings.Cut(body, "\n")
	}
	words = len(bodyWord.FindAllStringIndex(body, -1))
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
	words, stanzas := bodyMeasures(document, kind)
	measure := fmt.Sprintf("\nMeasured body word count: %d (Unicode words, excluding optional initial H1 or teaser title).", words)
	if kind == "limerick" {
		measure += fmt.Sprintf(" Measured stanza count: %d (blank-line-separated).", stanzas)
	} else {
		measure += fmt.Sprintf(" Measured paragraph count: %d (blank-line-separated blocks).", stanzas)
	}
	return measure + " These are local measurements of the submitted text, not story facts. Do not pad to meet a target. Prefer replacement over accretion; balance necessary additions with cuts. Do not worsen existing excess; allow reductions even if the result remains over the exceptional target."
}

func checkShortEditGrowth(kind, mode, original, document string) error {
	oldWords, oldStanzas := bodyMeasures(original, kind)
	words, stanzas := bodyMeasures(document, kind)
	var ceiling int
	switch kind {
	case "full":
		ceiling = 1800
	case "cumulative", "campaign so far":
		if mode != "continuation" && mode != "initial" {
			return nil // Historical editions are not bounded continuation passages.
		}
		ceiling = 300
	case "limerick":
		ceiling = 220
		if stanzas > 7 && stanzas > oldStanzas {
			return rejectedEdit("writer edits exceed exceptional stanza limit")
		}
	case "variant", "snarky", "dramatic":
		ceiling = 275
	default:
		return nil // Teaser rewrites intentionally never receive a previous draft.
	}
	if words > ceiling && words > oldWords {
		return rejectedEdit("writer edits exceed exceptional word limit")
	}
	return nil
}
