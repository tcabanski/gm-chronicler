# GM Chronicler

Turn tabletop session transcripts into reviewed recaps for your Obsidian vault, with optional Discord and Foundry delivery. Chronicler is a single-GM, local-first editorial service (Go, SQLite, TOML and an embedded React UI), licensed GPL-3.0-or-later; see [LICENSE](LICENSE).

## Chronicler and Scheduler

Chronicler owns transcripts, editorial work, approvals and its release journal. [GM Scheduler](https://github.com/tcabanski/gm-scheduler) is a separate product and repository that owns campaign scheduling, recording routes and managed session workflow. You can run Chronicler without Scheduler or Google Drive.

Install and secure each service separately. They communicate through outbound, scoped API requests from Chronicler, not a shared database, filesystem or inbound Scheduler callbacks. Scheduler can run on another host; Chronicler's browser UI need not be exposed to it. A disconnected or unavailable Scheduler does not prevent local campaign work. Linked publication still requires live Scheduler authority, and automatic linked work remains gated by Scheduler policy.

## Docker setup

1. Create project-local `config`, `vault` and `secrets` directories. Copy `config.example.toml` to `config/config.toml` and `models.example.toml` to `config/models.toml`. Adjust Compose to mount your Obsidian vault at `/vault`. Never commit secrets, vault content or state.
2. Create `secrets/operator_password` with a unique random password of at least 16 characters. The container runs as UID/GID 10001: grant it private secret read access, config write access for model revisions, and vault write access for releases. Back up the persistent SQLite state volume consistently, with the service stopped or using a SQLite backup mechanism.
3. Configure OpenAI-compatible chat-completions routes with distinct writer and reviewer models. Compatibility depends on the actual endpoint and model, not just the API label. Store provider keys in protected files under `secrets/`, and set exact endpoint and credential references in the installation allowlist in `config.toml`. Never put plaintext keys in model TOML.
4. Run `docker compose up --build -d`, open `http://127.0.0.1:8080` and sign in with the configured operator name and password. The default HTTP port is published on loopback only. No host ASR, Node runtime or database server is needed.

Start with `test_mode = true`, `automation = false`, `auto_publish = false`. Test mode does **not** mock model calls: transcripts and campaign context may be sent to your configured model provider and incur costs. Obtain informed consent for recording and model processing. Treat Chronicler, its vault, state, backups and credentials as trusted access to private campaign material. This is not a public or multi-GM hosting setup; remote access and TLS configuration are not provided.

## Choose how to work

| Mode | Source and destination |
| --- | --- |
| **Test** | Rehearse the editorial workflow without live publication, Scheduler claims or Drive cleanup. Test runs cannot become live later by turning off test mode. |
| **Private** | Manually upload a Craig ZIP, SRT or VTT for private editing. This is the default for uploads without an explicit standalone campaign. No publication, Scheduler claims or Drive cleanup, even outside test mode. |
| **Standalone** | Create a local campaign, manually upload a transcript to it and explicitly approve publication to its vault folder, optionally with Discord and Foundry delivery. Live standalone runs are not private. No Scheduler attempt (attempt stays 0), progress reporting, automation or Drive access. |
| **Linked (managed)** | Discover Scheduler campaigns and admit recordings through the existing managed Drive scan. Scheduler owns campaign settings, workflow policy and publication authority. Human-initiated drafting/editing from already frozen input can proceed offline before a claim; automatic work and live publication cannot bypass the managed gates. |

### Standalone: publish without Scheduler

1. In the ledger, open **Campaigns → New standalone campaign**. Enter a name, Obsidian folder (relative to `RPG/Campaigns/`) and roster. Use separate vault folders for standalone and Scheduler campaigns. The roster is required multiline free text: include player, character and GM details for editorial context. Configure optional delivery destinations on the campaign, not per upload.
2. For Discord, set `discord_token_file` in `config.toml` to a protected bot token file (for example `/run/secrets/discord-token`), and configure the campaign's guild, notes channel and notes delivery setting. Use a bot with access to the intended channel and only the permissions needed for delivery. Linked Discord notes still go through Scheduler, not this token.
3. For Foundry, configure the installation's `foundry_url` and `foundry_timezone`, and the campaign's Foundry world and posting setting. A bridge queue acknowledgment is **not** proof that a change was applied in Foundry.
4. From Campaigns, choose **Import recording** for the standalone campaign (or select it in the Import recording navigation). Upload a Craig ZIP, SRT or VTT (manual upload limit 512 MiB). A private import instead never publishes, even after approval. Supply the session date, number, optional dramatic variant and next-session date/time if Foundry posting is enabled. Confirm who is speaking; labels on standalone subtitles are not authenticated identities.
5. Draft, review and correct the recaps. Check the destination preview, player boundaries, session details and approved documents before releasing. Once ready for live use, disable test mode and create a new live standalone run. Keep automation off if you only use standalone campaigns.
6. In a live standalone session, choose **Approve publication** after accepting the documents, then separately choose **Release approved session** to write the vault and perform enabled deliveries. Chronicler checks the campaign revision and settings against the run and journals delivery. Open live standalone runs lock campaign settings until completed to protect their frozen destinations. If settings changed, resolve the mismatch before publishing; do not assume an old approval permits a new destination. Check outcomes, including `Standalone Discord` receipts and any Foundry queue handoff. Reconcile uncertain delivery before retrying; a failure at one destination does not imply that earlier writes were undone.

### Linked: use GM Scheduler

Set `scheduler_url` to the Scheduler API base including `/api/v1` and `scheduler_token_file` to a protected API key file. Grant only the scopes needed for the managed workflow:

| Scheduler API scope | Purpose |
| --- | --- |
| `workflow:read` | Campaign, workflow and session discovery/reads |
| `processing:write` | Claims, progress and results |
| `notes:write` | PDF delivery and receipt readback |
| `content:write` | Next-session title and teaser |

Keys are installation-wide, not campaign-restricted. `auto_campaigns` is a local automation control, not an API permission. Linked campaign settings are read-only in Chronicler; edit them in Scheduler rather than creating duplicate local settings. Campaign discovery is a bounded, read-only live request; discovery alone does not admit recordings or claim an attempt.

Set `first_managed_date` and reconcile previously processed sessions before activating automation. Configure Drive authorization as described below.

- A manual or nightly scan admits the oldest eligible numbered, ended full-mode slot per active campaign. It verifies the recording route, slot timing, stable upload and metadata, holding ambiguous recordings. Drive downloads are streamed into private storage (4 GiB and 15 minutes per download), with exact size and provider SHA-256 verification. Immutable revision media is preferred; current media is accepted only when it matches the frozen size and hash. Allow sufficient state volume space. Neither scan authorizes administrative retry.
- Managed scans and private Scheduler-linked ZIP imports match subtitle labels to unique Craig `info.txt` handles. Exact operator-confirmed label/track-name/ID aliases take precedence and survive absences; then exact case-insensitive matches ignoring `#0` are reserved before unique matches among remaining handles with trailing ASCII digits removed (never from the label). Every cue must map to a voice, with distinct voices mapped to distinct active roster accounts, including the GM and a strict majority of the active cast. Silent tracks are allowed but do not count toward that majority. All tracks must have unique names and valid, distinct numeric Discord IDs in the active roster, even for manual corrections. Unknown, retired, changed or ambiguous identities hold for confirmation rather than guessing by order. Only explicit live managed confirmations are remembered, never inferred, test or private mappings.
- A successfully matched recording is ready to draft without a mapping click, even on the first recording or with different attendance. The operator may correct the mapping before work starts. An eligible opted-in managed scan immediately starts automatic editorial work; other admissions remain ready for manual drafting. Independent reviews and publication gates are unchanged.
- Manual drafting from frozen input does not require claiming a live attempt first. Live managed publication must still obtain or validate the owned attempt and revalidate Scheduler policy, roster and slot. Explicit approval is the default. Unattended clean-reviewed publication requires `automation = true`, an exact campaign ID in `auto_campaigns`, `auto_publish = true` and test mode off. Unknown/changed workflow rules, holds, uncertain delivery, manual intervention or non-clean review require operator attention.
- Release journals and verifies canonical Markdown and the aggregate recap, sends enabled PDF notes through Scheduler and checks matching attachment digests. Only unlocked next-content fields may be updated, with readback. Foundry bridge delivery uses the configured GM client timezone and acknowledges queueing, not application. The final Scheduler result is read back for the owned attempt after required delivery work. Uncertain mutations or claims are not blindly replayed.
- `trash_after_delivery = false` by default. Enable it only with informed consent: a managed run can move the original Drive ZIP to trash only after required deliveries and the final Scheduler result are verified. A Foundry queue-only handoff leaves the source retained. The frozen Drive folder, file and SHA-256 and the retained local archive must still verify. Only an owned, unshared ZIP with exactly the expected parent can be trashed, subject to a strong ETag and fresh confirmation. Errors or missing identity prevent cleanup. Never permanent deletion; the private frozen local archive remains.

## Google Drive authorization (linked only)

1. In Google Cloud, configure the OAuth consent screen, enable the Drive API and create a **Desktop app** OAuth client. Download its installed-client JSON to `secrets/drive-client.json`. The grant is full Drive scope (access to all files of the authorized account); use a dedicated account containing only the recordings to manage. Chronicler reads and conditionally trashes, never permanently deletes. External-audience apps in Testing issue refresh tokens that expire after seven days with Drive scope. Move the app to Production, complete any required verification and reauthorize for unattended use.
2. Set `drive_folder` to the exact Craig recording folder ID, `drive_client_file` to `/run/secrets/drive-client.json`, and `drive_token_file` to `/state/drive-token.json` (the default). The client file is a read-only secret; the refresh token is written atomically as mode-0600 JSON in the writable persistent state volume.
3. On the Docker host where the browser runs, stop the service before authorizing (or reauthorizing):

```sh
docker compose stop chronicler
docker compose build chronicler
docker run --rm -it --network host \
  --mount type=bind,source="$PWD/config",target=/config \
  --mount type=bind,source="$PWD/secrets",target=/run/secrets,readonly \
  --mount type=volume,source=gm-chronicler_chronicler-state,target=/state \
  gm-chronicler:local authorize-drive
docker compose up -d
```

Use the actual Compose state volume name (usually `<project>_chronicler-state`); the CLI and service must share it. Open the printed browser authorization URL, consent, and let Google return to the temporary `127.0.0.1` callback (PKCE and random state). Never paste credentials or callback URLs into logs. Host networking is for this temporary Linux authorization command only. Subsequent Drive requests refresh expiring access tokens and save rotated refresh tokens automatically. Stop the service before repeating authorization if the grant is revoked.

## Editing and review

The campaign roster and scoped vault context help ground drafts. Under `RPG/Campaigns/{obsidianFolder}/`, Chronicler reads `Cast.md`, `Glossary.md`, `Corrections.md`, `Campaign Corrections.md`, `Boundaries.md`, `Player Boundaries.md`, `Campaign Corrections and Player Boundaries.md` and `Session Notes.md` when present. No arbitrary path selection or prep traversal.

All cues, including the last, enter bounded extraction windows with source citations; frozen windows are checked again on resume. Opening recaps are not new events. The full recap is reviewed first, then the snarky, limerick, optional dramatic, campaign-so-far and teaser documents use accepted material as their backbone. Omit optional documents, edit and recheck, authorize rewrites or accept verified nonmaterial exceptions. Correcting the full recap reopens dependent candidates. Review results, revisions, rewrite reservations and usage decisions persist in SQLite. Each valid completed review records its revision, resulting state, highest severity and all findings (including mechanical checks) in the private authenticated Activity log, without citation quotes, draft or raw provider payload. Later reviews do not replace earlier verdict events; legacy events retain their original summary. A model review is not a guarantee of factual truth.

`models.example.toml` documents the editorial configuration pinned to each run:

- Evidence, writer and independent reviewer routes have their own `prompt` preferences. Document-level prompts set writer style, not grounding, privacy, boundaries or output rules. Each writer, targeted editor and independent reviewer uses only the selected format rubric. Full recaps are durable records of material actions, quiet roleplay, choices, consequences and the actual ending, not combat logs. Short variants are selective read-aloud openers drawn solely from the accepted full recap: preserve pivotal choices, the core outcome and resumption point, not every secondary beat. Snarky recaps use sustained affectionate deadpan about choices; dramatic recaps use earned stakes and pacing. Both aim for 180–220 body words (about 200) in 2–4 paragraphs, ordinarily at most 240 words, exceptionally 275. Limericks aim for 4–6 five-line AABBA stanzas and 130–180 body words, exceptionally 7 stanzas and 220 words. The cumulative recap integrates major arcs and open obligations chronologically from the played aggregate and accepted full recap, not every encounter; the teaser uses only the accepted full recap (plain title up to 150 characters, blank line, player-safe hook). Optional details are not review defects; major findings are reserved for material factual, essential coverage, required format/voice or safety problems. Minor findings remain independently verified nonmaterial copy/style polish; factual defects cannot be downgraded to polish.
- `[documents.<kind>]` supports `max_rewrites`, `acceptance_policy`, `prompt` and complete `writer`/`reviewer` route overrides. Exact kinds inherit category settings (`variant`: snarky, limerick, dramatic; `cumulative`: campaign so far). Rewrite caps default to 2 for every format (initial draft plus two fixes = three reviewed drafts); global `max_rewrites` is an optional fallback. Explicit caps remain honored (0–5, excluding the initial draft).
- `acceptance_policy = "accept_with_warnings"` (default) accepts a candidate at the cap after a valid completed independent review, even with major editorial or factual findings. All findings remain visible and independent formats continue. Safety findings (including privacy, spoilers, boundaries, personal information and secrets), mechanical invalidity, missing, malformed or failed reviews, unresolved source validation and unverified side effects still hold or interrupt work. Explicit old policies are unchanged: `hold` holds unresolved candidates at the cap; `accept_minor` allows only independently verified nonmaterial spelling, punctuation, grammar or formatting findings without evidence citations; `accept_eligible` also allows harmless style polish. Manual warning waivers remain restricted to verified nonmaterial findings. Warnings still require explicit release approval.
- `[[documents.<kind>.writer_escalation]]` selects complete writer routes at increasing `from_rewrite` thresholds (initial draft 0), within the rewrite cap. Exact-kind schedules replace category schedules. Escalation keeps the original writer endpoint and credential reference and remains distinct from the reviewer. Optional `reasoning_effort` (`low`, `medium`, `high`) requires provider/model support; omit it for provider defaults.

### Evidence failures and one-call recovery

Evidence and review models must still return exact verbatim quotes. At ingestion only, a nonexact quote can be replaced with a unique contiguous source substring using conservative whitespace, curly/straight quote, case and trailing period/ellipsis matching, with whole-word boundaries and a substantial word anchor. The sole grammatical exception is an added leading “I” before “have” at the start of the original cue, with a longer matching anchor. Reviews use original non-recap cues when available, otherwise verified evidence fragments (without the leading-I exception). Ambiguous or meaning-changing repairs are rejected; no additional model calls are needed for a successful repair. Saved evidence is always validated verbatim against its source, never repaired on resume.

Each evidence attempt records model usage and, on failure, a local diagnostic with the cue range, attempt (the reserved run version), failure category and applicable cue/index/count details. Usage receipts may include sanitized, bounded provider request and model identifiers on completed, nonempty, credential-safe choices, even if local validation rejects them. Provider response text, arbitrary body fields, finish strings outside the known values and error bodies are not included. A completed choice that fails strict JSON or evidence validation gets one corrective retry, then at most one bisection (one call for each half, stopping on failure). Valid windows are checkpointed in order. Uncertain requests, refusals, missing content, incomplete finishes, HTTP errors, writers and delivery are not automatically retried.

Rejected completed evidence content may be retained privately as `evidence-rejected-<SHA256(run ID)>-<first cue>-<last cue>-<attempt>-<random ID>.txt` directly under the owner-only state directory. Each file is mode 0600, exclusive-create and limited to 64 KiB; it contains only rejected choice content, not the HTTP envelope. Content containing known model credentials or the operator password, including JSON escapes, is not retained. These files can contain private transcript material: never publish or feed them back to models. No API serves them. Diagnostics remain available if retention fails. Stop Chronicler and remove only these files when no longer needed; include them in private-state backup/retention policy.

`POST /api/runs/{id}/action` accepts `{"action":"retry evidence","version":123,"actionId":"unique-operator-decision"}` with existing operator authentication and CSRF header. `canRetryEvidence` in the public run indicates eligibility. The run must be interrupted specifically by rejected evidence validation (or the legacy `Evidence request did not complete; reconcile before retrying` reason), mapped, source-hash verified, pinned to an available model revision, and have valid saved evidence preceding an unsaved window. No documents, approval, delivery receipts or Scheduler claims are allowed. The legacy action explicitly authorizes an additional call despite the old ambiguous reason; reconcile that request before deciding. The action atomically reserves exactly one call for the next unsaved window and stops after it, even on success, without drafting or delivery. Success returns the run to ready; explicitly generate later to continue. Duplicate action IDs replay the current checkpoint, and stale versions are rejected. New uncertain failures and generic crash interruptions are not eligible. This is not a general interrupted-run replay facility.

### Editorial review recovery

Rewrites use targeted JSON edits against unique passages of the previous draft, preserving unaffected text byte-for-byte. Short-variant reviews and targeted edits receive measured body word counts (excluding an optional initial H1) and, for limericks, stanza counts. Replace rather than accumulate text; balance necessary additions with cuts. A precisely applicable edit that increases an already excessive measure or takes it beyond the exceptional ceiling (275 prose words, 220 verse words or 7 stanzas) is locally rejected when the resulting measure exceeds that ceiling. Shortening an overlong draft is allowed; initial drafts and reviews have no new mechanical length gate. Teasers are an exception: regenerate only from accepted player-facing material, without private context, previous drafts or feedback. A completed, safe edit rejected locally consumes its reserved automatic rewrite attempt; the unchanged revision is independently reviewed and work continues within the existing cap, with a content-free rejection diagnostic. Operator-directed rejections hold the candidate for an explicit correction; uncertain or unsafe responses still interrupt work without replay.

Normal generation, automatic editorial work, rewrites and explicit reviews share the same independent review recovery. A completed review rejected by local JSON, verdict or citation validation gets one corrective review call, using only the sanitized validation diagnostic and the same saved candidate and inputs. The correction has its own durable reservation, usage receipt and failure diagnostic; it does not consume a rewrite or change the candidate revision or history. If that review is also locally rejected, the candidate is held with a retryable finding, no valid review and no eligibility for a warning exception. No writer is called to fix a missing valid review.

After the full recap is accepted, held optional variants or campaign-so-far do not block drafting the remaining independent formats. Generate leaves accepted, omitted and held documents untouched; a held full recap still blocks derivatives. Held documents still prevent release (unless an optional document is explicitly omitted or a valid warning exception is accepted). Automatic publication still requires all required clean reviews. Genuine failures pause the run: writer/reviewer diagnostics give safe failure categories, and uncertain requests, refusals, HTTP/authentication failures, incomplete responses, failed checkpoints and delivery are not automatically retried. After reconciling an interrupted review, use the existing **Review** action on the exact saved candidate to explicitly authorize another review; generation never replays interrupted work. Explicit reviews and rewrites revalidate all frozen evidence against every source cue first.

Rejected review content may be saved as `review-rejected-<SHA256(run ID)>-<SHA256(document kind)>-<revision>-<attempt>-<random ID>.txt` in the same private state directory, with the same credential screening, 64 KiB cap, exclusive 0600 creation and no API access as rejected evidence. The attempt is the reserved run version. Never publish or feed these files back to models; stop Chronicler before removing the `review-rejected-*.txt` and `evidence-rejected-*.txt` files when no longer needed, and include both in private-state backup/retention policy.

Editorial inputs omit only the exact final `Session Notes.md` section (delimiter and aggregate text matching its frozen hash) from general played context; cumulative inputs receive the aggregate as prior history instead. Missing or mismatched hashes or delimiters leave context unchanged. Roster, cast, glossary, corrections, boundaries, all source cues and evidence facts remain intact in editorial input construction, and frozen sources are never changed.

### Optional 9Router token-saver bypass

For 9Router upstream v0.5.35, opt in per endpoint in your private installation's `config/models.toml` (or the Models Advanced editor). For example, add these top-level settings before any `[evidence]`, `[writer]` or other table, using your own endpoint:

```toml
allowed_endpoints = ["https://router.example.invalid/v1/chat/completions"]
nine_router_bypass_endpoints = ["https://router.example.invalid/v1/chat/completions"]
```

Keep all other needed allowed endpoints and routes. Each bypass endpoint must exactly match an entry in `allowed_endpoints`; the private installation's `config/config.toml` endpoint and credential allowlists still apply. Omission or an empty list leaves requests unchanged. The option is part of the pinned model revision: saving a new revision does not change existing runs' pinned settings.

For listed endpoints only, Chronicler sends `X-9Router-Token-Saver: off` on every model request (including reviews and rewrites), asking 9Router to disable RTK, Headroom, Ponytail and Caveman. This is a request to the proxy, not a guarantee of proxy behavior, the actual upstream model or billing.

## Upgrading and local API

Back up the existing state, vault and configuration before upgrading. Existing private imports remain private, and existing linked runs remain managed; neither is implicitly converted to a standalone campaign. New local campaigns are explicit, with revisioned settings. Do not duplicate Scheduler campaigns or discard old release/attempt records to get around delivery protections. Existing installations do not need a Discord token unless using standalone Discord delivery.

The same authenticated local operator API serves the UI; mutations require CSRF protection and same-origin checks.

- `GET /api/campaigns` returns `{local, linked, scheduler}`: local editable campaigns, read-only linked discovery (which may contain only IDs and names), and Scheduler status (`disconnected`, `unavailable` or `connected`). Local campaigns remain available even if Scheduler discovery fails.
- `POST /api/campaigns` saves a local campaign as JSON and returns the saved campaign. Fields: `id`, `name`, `obsidianFolder`, `roster`, `guildId`, `notesChannelId`, `notesDelivery`, `foundryWorld`, `foundryPosting`, `revision`. The two delivery flags are booleans, revision is numeric, and the rest are strings. Omit ID and revision on creation; supply both on update.
- `GET /api/campaigns/{id}/sessions` returns a JSON array of `{id, number, date, title}` for ended, non-skipped numbered Scheduler sessions across all pages. Dates use Chronicler's configured local timezone. This is read-only discovery, not a claim.
- `POST /api/import` accepts multipart `file`, `date`, `number`, `dramatic`; explicitly supply `standaloneId` and decimal `standaloneRevision` to select a local campaign, with `nextAt` in RFC3339 when Foundry posting is enabled. Without either linked or standalone selection, existing imports using the private `campaign` field remain private. Uploads cannot override campaign delivery destinations.
- For a private Scheduler-linked import, send only `linkedId` (Scheduler campaign ID), `linkedSlot` (session ID from the lookup), a Craig ZIP as `file`, and optionally `dramatic=on`. The server refetches authoritative campaign, workflow and session data for an active full-mode campaign; verifies recording route and timing; and freezes roster, settings and vault context as for a scan. Mixed modes, stale or mismatched slots, plain subtitles and unavailable Scheduler/context are rejected without fallback. Successful imports are always private in a separate campaign/session namespace, with no Scheduler claim, publication, Drive access, automation or saved mapping updates.

## Safety and limitations

This is a functional pilot, not unattended-production certification. Synthetic tests do not establish real Craig archive, model, Discord, Scheduler or Foundry compatibility or successful live delivery. Check real outcomes before relying on integrations. Historical roster dating, multipart reconciliation and visitor exclusions require operator resolution. Archive parsing verifies selected metadata/subtitles, not every ignored audio payload. Missing recordings wait for later scans.

Interrupted work is held rather than automatically replaying uncertain calls. Use readback where supported; there is no general receipt adoption or remote owner takeover UI. Never delete the database to force redelivery. Managed progress is advisory and asynchronous, may be coalesced or lost on connection failure, and uses durable run-version sequences for active owned claims. The local ledger remains authoritative for Chronicler's work.

Managed dramatic selection, cost pricing, historical model rollback UI, book/PDF extraction, granular factual dependencies, automatic local retention and durable applied-state Foundry receipts are not provided. Model context limits and font glyph coverage may prevent generation/rendering of unusually large or multilingual inputs.

## Local verification (development only)

Go 1.26+, Node 22.12+ or 24 LTS, npm. Dependencies are pinned by `go.sum` and `web/package-lock.json`; production builds embed the UI. Tests use synthetic recordings, mock HTTP integrations, temporary SQLite/vault directories and rendered PDFs. No live services or real campaign fixtures are needed. Local tests do not exercise the Docker runtime.

```sh
export GOCACHE="$PWD/.cache/go" GOMODCACHE="$PWD/.cache/gomod" GOPATH="$PWD/.cache/gopath"
(cd web && npm_config_cache=../.cache/npm npm ci && npm run build)
go test ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -o .cache/gm-chronicler .
# Optional isolated UI test, with existing Chromium installation:
(cd web && CHROME_BIN="$(command -v chromium)" npm_config_cache=../.cache/npm npm test)
```
