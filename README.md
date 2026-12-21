# GM Chronicler

Single-operator, local-first editorial service for tabletop session recaps. Go, SQLite, TOML and an embedded React UI. GPL-3.0-or-later; see LICENSE.

## Docker-only operation

1. Create project-local `config`, `vault` and `secrets` directories. Copy `config.example.toml` to `config/config.toml` and `models.example.toml` to `config/models.toml`. Mount your Obsidian vault at `/vault` by adjusting Compose. Never commit the vault or secrets.
2. Create `secrets/operator_password` with a unique random password of at least 16 characters. The container runs as UID/GID 10001: arrange private secret read access, config write access for model revisions, and vault write access for managed releases. State is a separate persistent Docker volume; back it up consistently with SQLite stopped or via a database backup mechanism.
3. Configure an OpenAI-compatible chat-completions endpoint and distinct writer/reviewer models. Put provider keys in protected files beneath `secrets/`. Set the exact endpoint/credential references in the installation allowlist in `config.toml`; never put plaintext keys in model TOML.
4. `docker compose up --build -d` then open `http://127.0.0.1:8080`. Authenticate with the installation operator name and password. The HTTP port is published on loopback only. No host service, ASR, Node runtime or database server is needed.

Start with `test_mode = true`, `automation = false`, `auto_publish = false`. Import a private Craig ZIP or standalone SRT/VTT, confirm voices, draft, correct and review documents before approving the edition. Private imports and test-mode scanned runs cannot claim Scheduler attempts, publish, or trash Drive sources even if test mode is later disabled. Model requests are real, may cost money and contain private material even in test mode. Get informed consent for Craig and the model provider before uploading or drafting.

## Google Drive authorization

1. In Google Cloud configure the OAuth consent screen, enable the Drive API, create a **Desktop app** OAuth client and download its installed-client JSON to `secrets/drive-client.json`. Authorize only a dedicated account with the recordings it should manage. The OAuth grant is full Drive scope (access to all Drive files for the authorized account); Chronicler uses it for reading and conditional trashing, never permanent deletion. Google OAuth apps with an External audience and Testing publishing status issue refresh tokens that expire after seven days for this Drive scope, even with regular use. Move the consent screen to Production, complete any required verification and reauthorize for unattended use.
2. Set `drive_folder` to the exact Craig recording folder ID, `drive_client_file` to `/run/secrets/drive-client.json`, and `drive_token_file` to `/state/drive-token.json` (the default). The client is a read-only secret; the refresh token is written atomically as a mode-0600 JSON file in the writable persistent state volume. Do not place the token in the config or read-only secrets directory.
3. On the Docker host where the browser will run, stop the service before authorizing (or reauthorizing):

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

   Use the actual Compose state volume name (usually `<project>_chronicler-state`); the CLI and service must share that same volume and configuration. The command prints a browser authorization URL; open it, consent, and let Google return to the temporary `127.0.0.1` callback. It uses PKCE and a random state value; never paste credentials or the callback into logs. Host networking is for this temporary Linux authorization command only, not normal service operation. After authorization, subsequent Drive requests refresh expiring access tokens and persist any rotated refresh token automatically. Stop the service before repeating authorization if Google revokes the grant. Treat state backups as secrets.

## Managed workflow

- Set `scheduler_url` to the Scheduler API base including `/api/v1`, and `scheduler_token_file` to its scoped API key file. Grant only `workflow:read` (all campaign, workflow and session reads), `processing:write` (claims, progress and results), `notes:write` (PDF delivery and receipt readback), and `content:write` (next-session title and teaser). Keys are installation-wide, not campaign-restricted; `auto_campaigns` is a local Chronicler automation control only. Set `first_managed_date` and reconcile prior processed sessions before enabling automation. Chronicler never accesses Scheduler storage directly.
- A scan admits the oldest eligible numbered, ended full-mode slot per active campaign. It verifies the recording route, metadata and slot timing, waits for a stable upload and holds ambiguous recordings. Drive ZIPs are streamed into private storage (4 GiB and 15 minutes per download); the provider SHA-256 and exact size must match the downloaded archive. Immutable revision media is preferred; if Google refuses access to that revision, current media is accepted only if it matches the same frozen size and SHA-256. No revision-retention changes, missing-checksum fallback or whole archive buffering. Ensure sufficient state volume space. Manual/nightly scans use the same admission gate; neither authorizes administrative retry.
- Confirm recorded identity mappings against Craig tracks and the frozen Scheduler roster. Live operator confirmations persist per campaign; unattended reuse requires the same exact subtitle labels, unique Craig track names and user IDs, and complete one-to-one roster mapping. Changes or collisions hold for manual confirmation. Test/private confirmations are never reused. Scoped vault context: `RPG/Campaigns/{obsidianFolder}/Cast.md`, `Glossary.md`, `Corrections.md`, `Campaign Corrections.md`, `Boundaries.md`, `Player Boundaries.md`, `Campaign Corrections and Player Boundaries.md` and `Session Notes.md` when present. No prep traversal or arbitrary path selection. Standalone subtitles have locally assigned labels, not authenticated identities.
- All cues, including the last, enter bounded extraction windows with coverage and source citations; frozen windows are revalidated against the source when generation resumes. Opening recaps are not new events. The full recap is reviewed first, then variants, campaign-so-far and teaser use the accepted full recap as their backbone. Review results, revision history, rewrite reservations and usage decisions persist in SQLite. Operators may omit optional documents, edit/recheck, authorize rewrite or accept verified nonmaterial exceptions; full correction conservatively reopens dependent candidates.
- Managed live mode claims a Scheduler attempt before drafting. Explicit release approval is the default. Unattended clean-reviewed publication requires `automation = true`, exact campaign IDs in `auto_campaigns`, **and** `auto_publish = true` (default false), with test mode disabled. Holds, uncertain delivery, manual intervention and non-clean review require operator attention. Unknown or changed Scheduler workflow settings/rules fail closed for unattended work. A stopped worker holds interrupted work rather than automatically replaying calls. A review/model verdict is not a guarantee of factual truth.
- Release revalidates Scheduler policy, roster, slot and attempt; journals and verifies canonical Markdown/aggregate; sends approved PDF notes through Scheduler (no direct Discord credentials or API) and reads back matching attachment digests. Only unlocked next-content fields may be updated, and readback is required. Foundry bridge delivery uses an explicitly configured GM client timezone; a queue receipt is **not** proof of application. Scheduler result is read back for the owned attempt after required delivery work. Uncertain mutations are not blindly repeated.
- `trash_after_delivery = false` by default. With it explicitly enabled, a managed run can move its original Drive archive to trash only after all required deliveries and final Scheduler result are verified. Disabled destinations may be skipped; an enabled Foundry queue-only handoff leaves the source retained. The frozen Drive folder, file and SHA-256 must still match, and the retained local archive must verify. Only an owned, unshared ZIP with exactly the expected parent can be conditionally trashed; mutation requires a strong ETag and fresh confirmation. Errors or missing identity prevent cleanup. No permanent deletion, and the private frozen local archive is retained.

## Editorial settings

`models.example.toml` documents the configuration pinned to each run. Evidence, writer and independent reviewer routes have their own `prompt` preferences; document-level `prompt` adds writer style preferences only. These cannot override grounding, privacy, player boundaries or required output formats. Full recaps cover actual played events; snarky variants use affectionate humor, dramatic variants use observed tension, and limericks require five-line stanzas with AABBA rhyme and appropriate meter. The cumulative writer uses only the played aggregate and accepted full recap; the teaser writer uses only the accepted full recap, with a plain title (at most 150 characters), blank line and player-safe hook. Empty documents, invalid stanza line counts and invalid teaser structure fail mechanical checks independently of the reviewer.

- `[documents.<kind>]` supports `max_rewrites`, `acceptance_policy`, `prompt` and complete `writer`/`reviewer` route overrides. Exact kinds inherit category settings (`variant` for snarky, limerick and dramatic; `cumulative` for `campaign so far`). Rewrite caps default to 3 for full and variants, 2 for cumulative and teaser; a global `max_rewrites` supplies an optional fallback. Caps range from 0 to 5, excluding the initial draft.
- `acceptance_policy = "hold"` (default) holds unresolved candidates at the cap. `accept_minor` permits automatic acceptance with warnings only for independently verified nonmaterial spelling, punctuation, grammar or formatting findings without evidence citations. `accept_eligible` additionally permits harmless style polish. Neither policy permits factual, privacy, boundary, spoiler, mechanical, unverified or major findings. Warnings are persisted and still require explicit release approval.
- `[[documents.<kind>.writer_escalation]]` selects a complete writer route starting at `from_rewrite` (initial draft is 0); the route remains active until the next threshold. Thresholds must increase within the rewrite cap; an exact-kind schedule replaces the category schedule. Escalated routes must keep the original writer endpoint and credential reference and remain distinct from the reviewer. Routes support optional `reasoning_effort` (`low`, `medium`, `high`, or omitted for provider defaults); use models that support it.

## Safety and current limitations

This is a functional pilot, not unattended-production certification. Real automatic Craig ZIPs and actual delivered PDFs have not been supplied or validated; synthetic fixtures do not establish the live contract. Historical roster dating, multipart reconciliation and visitor exclusions require external operator resolution. Archive parsing verifies selected metadata/subtitles, not every ignored audio payload. Manual uploads have a 512 MiB limit. Missing recordings wait for later scans. Reconcile uncertain requests using readback where supported; no general operator receipt adoption/remote owner takeover UI. Never delete the database to force delivery. Progress writes are advisory and asynchronous, using durable run-version sequences for active owned claims. Intermediate updates may be coalesced or lost on connection failure; the local ledger stays authoritative. Uncertain claims are not automatically replayed.

Supports full, snarky, limerick, campaign-so-far and teaser recaps, with optional player variant omission. Managed dramatic selection (private imports can opt in), cost pricing, historical model rollback UI, book/PDF extraction, granular factual dependencies, automatic local retention and a durable applied-state Foundry bridge are not implemented. No multi-GM tenancy, public hosting or remote TLS setup. All browser pages require authentication and mutations require CSRF protection and same-origin checks. Provider context limits and font glyph coverage may prevent generation/rendering unusually large or multilingual inputs.

## Local verification (development only)

Go 1.26+, Node 22.12+ or 24 LTS, npm. Dependencies use `go.sum` and `web/package-lock.json`; production builds embed the UI. No live services needed:

```sh
export GOCACHE="$PWD/.cache/go" GOMODCACHE="$PWD/.cache/gomod" GOPATH="$PWD/.cache/gopath"
(cd web && npm_config_cache=../.cache/npm npm ci && npm run build)
go test ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -o .cache/gm-chronicler .
# Optional isolated UI test, with existing Chromium installation:
(cd web && CHROME_BIN="$(command -v chromium)" npm_config_cache=../.cache/npm npm test)
```

Tests use synthetic recordings, mock HTTP integrations, temporary SQLite/vault directories and rendered PDFs. Docker runtime is not exercised by local tests. No production credentials, user content or archive fixtures are included.
