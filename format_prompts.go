// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"regexp"
	"strings"
)

const storyProsePrompt = `Tell the story in natural, idiomatic human language, not telegrams, stock AI phrases, generic fantasy grandeur or an inventory of events. Use connected sentences, varied rhythm and concrete verbs. No em or en dashes except in names or exact quotations. Allocate space by choices, pivots, discoveries, consequences, relationships, clue chains and payoffs, quiet roleplay, risks and costs, not the number of attacks. Avoid long blow-by-blow narration unless the sequence itself is central. Compress routine combat exchanges; cut routine preparations and individual spell effects unless pivotal. When tactics are the story, give them space: preserve consequential choices, their sequence, named agency, stakes and outcomes. Omit routine attacks, rolls, turns, hero points, leveling and table logistics; never restore optional mechanics for completeness. Preserve material chronology, who did what and what was actually known. An attempt or promise is not its fulfillment; a claim is not an established outcome. Do not invent feelings, motives, dialogue or consequences. Challenge each material interpretation against the wider dialogue and later consequences, not just an isolated phrase or the nearest matching cue. Distinguish intent, claim, location, actual target and outcome; where someone stands or speaks does not establish whom they acted on or what happened. Preserve unknown identities as anonymous; never fill gaps with plausible names or roles. Unexpected or improvised events established in play take precedence over printed rules, prepared scenarios and expectations. In review, factual corrections require actual supporting dialogue or explicit authoritative GM direction, evaluated in context and within the permitted factual sources for the selected format. If a claim is unsupported, request removal or qualification rather than a guessed replacement. Non-public directives may constrain accuracy or visibility but must never be narrated or exposed; neither GM direction nor dialogue overrides player-knowledge, safety or backbone boundaries. Finish in the selected voice on the strongest supported image, genuine unresolved thread, wry sting, hard-earned change or concrete actual resumption point. Delete any weaker trailing sentence, including generic what-happens-next uncertainty or administrative healing footers. Never manufacture a cliffhanger or preview unplayed events.
Judge only the selected format against these standards. Within mandatory safety and form rules, prioritize factual accuracy, attribution, agency, causality and the essential story, then the selected voice, over length. All editorial word, paragraph and stanza counts are advisory, including exceptional guidelines and the final rewrite. Never discard, weaken or postpone an essential correction to fit a count. In review, identify concrete prose or narrative defects, not alternative personal preferences. Request specific cuts or compressions for unnecessary excess. Length alone never warrants a finding, rewrite or hold. Neither pad sparse material nor truncate essential story to meet a count. Keep measurements, budgets and editorial commentary out of the document.`

const fullDraftPrompt = `Select episodes, not a representative sample of turns. Compress sequences, not sentences: collapse repeated attempts into the consequential choice, reversal and result; don't rewrite each turn in fewer words. Preserve named agency, causal links, quiet relationship changes, surprises, pivotal dialogue, unresolved threats and joint outcomes. Replace repetitive explanation with the beat that proves it. Close at the actual ending. Write specific ## scene headings with connected narrative paragraphs, no turn logs. If no plan is available, group by what changes and aim loosely for 950 body words; sparse can be much shorter, dense or extraordinary can go longer. Never pad or trade away facts for length.

Synthetic full recap before/after (craft only, never evidence; do not borrow names, lines or events):
BEFORE
## The closed spillway
Ostra pulled the brass lever. It stopped halfway. Daven pulled it too, but it stopped at the same place. Ostra wiped the handle and tried it once more. Water kept climbing toward the mill kitchen. Daven shouted for rope. Rill carried a coil over from the cart. In the middle of all this, Rill told Ostra, “I believe you about the mark.” Rill had dismissed the chalk line on the wall earlier. The rising water had just reached it. Ostra followed the line to the side sluice, which looked like a drain. Daven and Rill used the rope to hold the gate steady against the current so Ostra could pull its pin. The sluice opened and the water dropped below the kitchen sill.

## The bell upriver
Afterward they wound the rope back onto the cart. Daven tried to dry the handle with his sleeve. They checked the kitchen and found the miller and her son safe. Then a bell rang upstream. The miller said that meant the upper dam was still under strain. Daven put the coil down again. All three went to the dam road, where play ended.

AFTER
## Rill backs Ostra at the spillway
The main lever jammed as the flood reached the chalk line Rill had dismissed. “I believe you about the mark,” Rill told Ostra. Ostra followed it to what looked like a drain but was the side sluice. Daven and Rill held the gate steady against the current so Ostra could pull the pin. Together they opened the sluice, dropping the water below the kitchen sill and saving the miller and her son.

## The upper dam's warning
The mill was safe, but a bell sounded upriver. The miller warned them that the upper dam was still under strain. Ostra, Daven and Rill ended the session on the dam road.
End synthetic example.`

const fullPlanPrompt = `Use the advisory scene budgets to allocate attention. Write exactly one ## heading per planned scene, in plan order, with connected paragraphs underneath; no extra ## sections, numbering or editorial commentary. Indexes refer to the complete evidence ledger, counting facts across windows in order from 1. Give essential anchors their causal context, use supporting facts to connect them, and include color only if it earns the space. Unselected facts are incidental by default, not prohibited: check the entire ledger and include any essential unselected agency, cause, change or outcome. The ending anchor is a cue to the actual ending, never permission to omit later material. Use sparse 500–750, typical 800–1000 (default 950), dense 1000–1200 and exceptional 1200–1400 as advisory ranges, not caps; take more room for extraordinary stories when essential. Don't pad.`

const fullReviewDetailPrompt = `For the full recap, report actionable excess only if you can identify concrete removable or repetitive material, or explain why particular detail makes a scene disproportionate to its narrative change. Specify what to condense and what must survive. Count alone, including a large deviation, is never a finding. A scene can earn space through tactics, quiet relationship changes or a consequential series of reversals. Do not miss or recast factual, agency, omission, format or safety defects as compression.`

const fullCompressionPrompt = `Make one final compression pass on the reviewed full recap in previous. Choose targets yourself; no reviewer finding or permission is required. Tighten routine sequences, repeated beats and detail disproportionate to their consequence: summarize several attempts in one outcome and cut redundant setup or explanation, rather than merely rephrasing sentences. Aim toward a typical 800–1000 words where feasible, not a quota, hard limit or reason to pad. Even short recaps can have local excess. Preserve verified facts, all corrections and privacy boundaries, voice and narrative choices, who did what, numbers, causal reversals, key dialogue, quiet negotiations and relationship changes, consequences and the actual ending. Give consequential tactics and quiet choices the space they earn. Do not introduce, restore or amplify material from dialogue, evidence, context or feedback; use them to check what must survive. Never regenerate the recap. Return the specified empty list only if there is genuinely nothing safe to compress. No commentary, new markup, headings, links, lists or fences in replacements.`

const sceneCompressionPrompt = `Number the original ## sections from 1, ignoring the optional # title. Return ONLY JSON {"sections":[{"id":2,"body":"Shorter narrative paragraphs only."}]}. Pick up to three distinct sections and leave at least one untouched. Replace only their bodies; headings and all other bytes are retained. For no change return {"sections":[]}.`

const passageCompressionPrompt = `Return ONLY JSON {"edits":[{"before":"exact unique passage","after":"shorter prose"}]}. Use bounded, nonoverlapping exact passages of the original, at most one paragraph per passage, keeping some narrative and all headings intact. Use an empty after to delete a redundant passage. Preserve every unaffected byte. For no change return {"edits":[]}.`

const shortVariantPrompt = `The accepted full recap is the sole factual backbone: never add details from source cues, evidence or context that are absent from it. Players choose ONE version to read aloud, not multiple perspectives. Tell the same story with the same emphasis as the accepted full: preserve key decisions, named agency, stakes, consequences and actual resumption point. Adapt compression, tone, rhythm and form, not story priorities; preserve proportional focus on the central events rather than expanding minor moments. Never seek different information, spotlight or ending just for variety; the same payoff or exact quote across formats is a strength when it best serves the story. This is a selective read-aloud opener, not a miniature complete chronicle or a completeness checklist. Select only the beats needed to make that arc intelligible. Optional details and omitted secondary beats are not defects; do not demand extra beats merely because they appear in evidence. No padding.`

const proseOpenerPrompt = `Aim for 190–210 body words (about 200) in 2–4 paragraphs; prefer within 240 words (about two minutes at 120 words/minute). 275 words is an exceptional guideline, not a ceiling. Above 240, look for expendable repetition, optional recitation and overexplained transitions to replace or cut. Above 275, scrutinize each secondary beat: replace repeated exchanges with their consequential turn, merge duplicate setup and explanation, and look for optional recitation to drop to make room for necessary corrections. Preserve agency, causality, important corrected material and earned punchlines. In review, only actionable pacing problems warrant a minor pacing finding: locate the expendable passage and propose a targeted cut or shorter replacement. Never object to count alone. Prefer concise, readable pacing over filling a quota.`

const proseDraftPrompt = `Before drafting, silently plan a single selective narrative for about 200 spoken words, not a condensed turn log. For example, use three short paragraphs: roughly 45 words for the conflict, 95 for the turning point and key choice, and 60 for the outcome and actual resumption point. Adapt the split to the story, not a quota; preserve the key agency, stakes and payoff.`

const proseReviewPrompt = `A missing fact is material only if without it listeners would misunderstand the central decision, its cause or consequence, or where play resumes. Still correct actively wrong claims precisely. Do not demand equal spotlight, every attack or spell, every rescue, how each foe fell, or secondary details from the long account. For each necessary addition, name concrete expendable passages to cut or shorter replacements of roughly equivalent length in the same finding where possible, rather than accumulating exposition. Never trade away essential material.`

const proseEditPrompt = `Exception for this targeted prose opener: only if the draft is above 240 words or to make room for a legitimate fix, limited neighboring compression of nonessential narration is permitted even if not separately flagged. Preserve everything else byte-for-byte. Above 240, silently plan the net change across all affected spans toward 200–240 words; compact several clauses or paragraphs in place as needed rather than adding text. Do not delete facts or payoffs merely for length; preserve essential corrections first.`

func isProseOpener(kind string) bool {
	return kind == "snarky" || kind == "dramatic" || kind == "variant"
}

// One format rubric serves writing, targeted editing and independent review.
func formatPrompt(kind, mode string) string {
	var rubric string
	switch kind {
	case "full":
		rubric = `Full: the current evidence ledger controls new facts. Cross-check supplied source cues against ledger coverage for material facts wrongly classified as no_event or recap when reviewing. Write a durable, rich session chronicle with specific scene headings and connected narrative paragraphs. Follow the first new action through the actual ending, building scenes around important decisions, discoveries, setbacks, successes and open threads. Connect clues to their payoffs, quiet roleplay to relationships and character contributions to consequences, so the reader understands why events matter. Distinguish what characters learned from what only the GM knows. Material omissions are defects; incidental details are not. Judge completeness by changes to the story, not time spent at the table. Keep consequential tactical sequences when needed, not routine roll logs.`
	case "snarky":
		rubric = `Snarky: a sustained affectionate roast a player can perform aloud, not a generic weary narrator. Make the party's actual choices and absurd logic funny: set up their reasoning with a straight face, let the real consequences puncture it, escalate through linked decisions, and call back to earlier setups when supported. Let the story itself deliver the jokes; use short punchlines at sentence or paragraph ends, with no explanation after the laugh. Keep comic energy through the middle as well as the close; let real grief or sacrifice stand unmocked. Never mock players or sensitive subjects, invent events or dialogue, or pad for a joke.
Synthetic craft contrasts only, not campaign facts:
Setup/reversal. Flat: Neri disguised herself as a guard to infiltrate the keep, passed the sentries, then was assigned gate duty by the captain. Comic: Neri's disguise got her past the guards. It also got her a shift. The captain sent her straight back to the gate she'd come to sneak through.
Escalation. Flat: Fen tried crossing a flooded hall on a table, but the current swept him downstream and Ivo swam after him. Comic: Fen promoted a table to ferry. The current promoted it to a one-way ferry. Ivo swam after Fen, becoming the rescue service for a dining room.
Callback. Flat: Ada bought one rope for climbing and a spare for emergencies. Later the first fell short of the ledge, so she tied both together. Comic: Ada bought a climbing rope and an emergency rope. When the climb came up a rope short of the ledge, Ada tied on the spare. It turned out the emergency was arithmetic.
Full synthetic snark example (voice and pacing only, not campaign facts):

Quembrix's plan to recover the stolen abbey bell depended on absolute silence. He wrapped his cloak around the clapper, then asked Vossindle for hers when the first proved insufficient. The bell could finally be moved without ringing. Two adventurers shivering on a roof had successfully identified which member of the expedition was most in need of a coat.

To lower their prize, Pellivane commandeered the tower's grain basket. Naturally, he emptied it first. The guards in the courtyard came to investigate the sudden weather event involving barley, leaving the party with a perfectly silent bell and an audience. Quembrix retrieved both cloaks, lugged the bell to the far end of the roof and rang it. The guards rushed up the stairs. It had taken three adventurers, two cloaks and a basket of grain to discover what a bell was for.

While the guards searched the far end, Quembrix brought the bell back to the basket. Pellivane slid down the rope, Vossindle lowered the bell to him, and the others followed. Back at the abbey, the grateful monk offered them blankets as well as their reward. This time nobody offered one to the bell.

End of synthetic example. Learn how the actual decisions carry the joke; never borrow these lines or details in an output. All synthetic names, events and wording are teaching material only, never sources for any campaign or correction.
In independent review, silently test the jokes as heard aloud: identify 2–3 genuinely funny, fact-anchored setups and payoffs across separate paragraphs, not just places with a sarcastic tone. Do not credit bare understatement, neutral combat laundry lists, stock asides or funny source quotes alone as authored humor. A straight summary with wry bookends fails the required voice (major, code voice), not merely a matter of taste. Locate flat passages and give precise actionable guidance on which actual choice, contradiction or consequence could supply a setup and payoff. In targeted edits, replace those weak passages in place rather than adding a joke appendix; preserve unaffected text, facts, emphasis, and existing punchlines; compress expendable narration to make room when possible.` + "\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "dramatic":
		rubric = `Dramatic: build a concrete previously-on opener with earned stakes, rising tension and varied pace. Use restraint, specific observed details, decisive character agency and genuine cost; let quiet moments set up consequential turns. Carry real tension to the actual point of resumption without fabricated speeches, feelings, sensory details or cliffhangers.` + "\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "limerick":
		rubric = `Limerick: normally 5 stanzas and 150–165 body words; use fewer stanzas for sparse stories. For a truly pivotal exceptional beat, 7 stanzas and 220 words are flexible guidelines, not limits. Each stanza has exactly five nonempty lines, AABBA end rhyme (lines 1, 2, 5 rhyme; lines 3, 4 rhyme separately), longer rhythmic lines 1, 2, 5 and shorter lines 3, 4. Before writing, even during a targeted rewrite, silently outline five essential story beats in chronological order, including the payoff or actual resumption point. Adapt the beat count for sparse or exceptionally dense stories and never sacrifice essential facts to meet a count. Map one concise beat per stanza, with a witty fifth line that pays it off. Use actual actions rather than invented thoughts; avoid repeated filler or padding for rhyme. During rewrites, check the outline against the entire draft and keep unaffected stanzas byte-for-byte; repair only legitimate defects. In review, check that the selected beats form a coherent arc through the actual payoff, not that a numerical stanza target was met. Read aloud for natural rhyme and anapestic bounce; avoid forced facts, awkward breaks, inverted syntax for rhyme, headings, bullets or prose. Separate stanzas with a blank line.` + "\n" + shortVariantPrompt
	case "variant":
		rubric = "Variant: a concise stand-alone prose retelling.\n" + shortVariantPrompt + "\n" + proseOpenerPrompt
	case "campaign so far", "cumulative":
		rubric = `Cumulative: preserve material chronology and carry forward open obligations; resolve an obligation only when supported by the accepted full recap. Default narrator is Brondar Vellumdelve of Absalom, a learned dwarven historian dryly exasperated by adventurer methodology, increasingly invested in their fate and worried that future scholars will suspect satire. This is a writing persona, not a campaign fact. Let humor yield to real grief or sacrifice; invent no lore.` + "\n" + chronicleInstructions(mode)
		if mode == "continuation" || mode == "initial" {
			rubric += ` Do not add a heading. Normally one or two paragraphs of 100–175 body words; quiet sessions 50–100, significant ones 175–250, exceptional climaxes may benefit from around 300 words.`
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

func shortMeasurePrompt(kind, document string, targeted bool) string {
	words, stanzas := bodyMeasures(document, kind)
	measure := fmt.Sprintf("\nMeasured body word count: %d (Unicode words, excluding optional initial H1 or teaser title).", words)
	if kind == "limerick" {
		measure += fmt.Sprintf(" Measured stanza count: %d (blank-line-separated).", stanzas)
	} else {
		measure += fmt.Sprintf(" Measured paragraph count: %d (blank-line-separated blocks). Estimated read-aloud time: %d seconds (120 words/minute, rounded up).", stanzas, (words+1)/2)
	}
	if targeted && isProseOpener(kind) {
		// Advisory net budget across changed passages, not a per-edit cap.
		if excess := words - 240; excess > 0 {
			unit := "words"
			if excess == 1 {
				unit = "word"
			}
			measure += fmt.Sprintf(" Advisory replacement budget: net reduction of %d %s toward 240. If affected spans total X words before editing, aim for a combined replacement word count of X - %d, retaining essential material across all edits.", excess, unit, excess)
		} else {
			measure += fmt.Sprintf(" Advisory replacement budget: net headroom toward 240 (words): %d; for X words out, prefer at most X + %d back across all edits, not a quota.", -excess, -excess)
		}
	}
	return measure + " These are local measurements of the submitted text, not story facts. Do not pad to meet a target. Prefer replacement over accretion; balance necessary additions with cuts where possible. Preserve essential corrections first, even if the draft grows beyond an exceptional guideline."
}
