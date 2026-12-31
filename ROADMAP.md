# Open Stream Dashboard Roadmap

## Project Goal

Build a free, local-first, open-source (`AGPL-3.0-only`) Windows streamer dashboard and OBS overlay suite for Twitch — with zero subscriptions, zero recurring fees, and no mandatory cloud backend.

## How to Use This Roadmap

- Each sub-stage (`X.Y`) is scoped as an independent ~1-PR unit of work.
- Sub-stages list exact packages, routes, overlays, storage changes, Twitch OAuth scopes, dependencies, deliverables, and a verification criterion (`Done when`).
- We can reorder, trim, split, or tune any sub-stage before implementing it.
- Keep checkboxes updated as work lands: `[ ]` planned, `[x]` completed.

## Architecture & Engineering Guardrails

- **Loopback-only single binary.** Go HTTP server listens strictly on `127.0.0.1:8787` (with a narrow `GET` exception for `localhost:8787/twitch/callback`). Preserve `Host` and `Origin` checks and `X-Frame-Options: SAMEORIGIN`. Embed `web/` into `open-stream-dashboard.exe`.
- **Modular Go packages.** Add each subsystem under `internal/<module>` and wire it through `Register(...)` inside `handler` in `main.go`. Broadcast live updates over `internal/events.Bus` to SSE (`GET /events`).
- **SQLite & write-before-publish.** Persist state and settings via `internal/storage` using versioned migrations (`PRAGMA user_version`). Commit SQLite writes before publishing events to `events.Bus`. Protect credentials and tokens with Windows DPAPI (`session_windows.go`); keep them in-memory off Windows (`session_other.go`).
- **Safe rendering & file handling.** Render all untrusted text (chat, donations, quotes, AI output) strictly as DOM text nodes — never `innerHTML`. Validate URLs against allowlists for emote/media images and guard custom theme ZIP extraction against path traversal (`zip slip`), symlinks, and excessive size.
- **BYOK & local-first integrations.** External APIs (optional Twitch Client ID override, AI providers, Yandex SpeechKit, Telegram/Discord/VK bots, donation provider tokens) use the user's own keys or run fully locally (Piper, Vosk, Ollama/LM Studio, Stable Diffusion). For Twitch login, an optional built-in default Public PKCE `Client ID` (no Client Secret required) may be bundled so streamers can sign in with one click while still letting power users supply their own Client ID in Advanced settings.
- **Streamer-first UX & zero-friction onboarding.** Assume non-technical users: ship working one-click defaults and starter presets, separate Simple vs. Advanced settings (hide slugs, local paths, raw scopes, and manual Client IDs under Advanced), display human-friendly units (minutes + presets instead of raw seconds), offer clickable template variable chips, support 1-click helper/model downloads, and never require terminal usage on Windows.
- **Progressive Twitch OAuth scopes.** Currently only `user:read:chat` is requested. Add new scopes incrementally only when the user enables modules that require them, and handle re-authorization cleanly.
- **Verification baseline.** Target Go 1.26+. Run `gofmt` on changed Go files, `go test ./...`, and `go vet ./...`. Write behavior-named tests using `testing` and `net/http/httptest` (reproduce bugs in a test before fixing). Use 2-space indentation in JS and CSS.

## Phase 0 — Baseline Prototype (Completed)

- [x] Loopback HTTP/SSE server (`main.go`) with `eventFrame` multiline SSE encoding, `Host`/`Origin` guards, `X-Frame-Options: SAMEORIGIN`, and embedded `web/`.
- [x] Pub/sub event bus (`internal/events`) with non-blocking slow-consumer disconnect and reconnect resync.
- [x] SQLite key-value settings store (`internal/storage`, `modernc.org/sqlite`) with Windows legacy DB path compatibility (`StreamKit/streamkit.db` -> `Open Stream Dashboard/open-stream-dashboard.db`).
- [x] Live chat font-size setting (12–64 px) with `GET /settings` and `PUT /settings` (`internal/settings`).
- [x] Demo chat endpoint `POST /demo` (`internal/chat`), dashboard UI (`web/index.html`, `web/twitch.js`), and basic transparent overlay (`web/chat.html`).
- [x] Twitch OAuth 2.0 + PKCE (`internal/twitch`, scope `user:read:chat`, periodic validate/refresh loop, Windows DPAPI session storage).
- [x] GNU AGPL v3 license (`LICENSE`) and repository workflow guidelines (`AGENTS.md`).

---

## Phase 1 — Live Twitch Chat, Emotes, Bot & TTS

### 1.1 Structured Chat Protocol & Core Platform Upgrades

- **Goal:** Replace raw demo strings with versioned JSON events, expose Twitch session data to sibling modules, and harden SSE + SQLite foundations.
- **Packages:** `internal/twitch`, `internal/storage`, `internal/chat`, `main.go`, `web/chat.html`, `web/index.html`
- **Endpoints / Overlays:** `POST /demo` (configurable body), `GET /events` (keep-alive + JSON `chat` frames), `web/chat.html`
- **Storage / Scopes:** SQLite `PRAGMA user_version` migration runner in `internal/storage`; no new Twitch scopes.
- **Depends on:** Phase 0
- **Deliverables:**
  - [x] Add an idempotent SQLite migration runner (`PRAGMA user_version`) in `internal/storage`.
  - [x] Expose read-only session access (`ClientID`, `UserID`, `Login`, valid OAuth token provider, session change callbacks) from `internal/twitch`.
  - [x] Upgrade `chat` SSE topic payload to structured JSON (`id`, `source`, `author`, `login`, `color`, `badges`, `text`, `emotes`, `replyTo`, `timestamp`, `kind`).
  - [x] Accept optional custom JSON payload (`author`, `color`, `text`, `kind`) in `POST /demo` with strict validation and length limits.
  - [x] Add periodic SSE keep-alive comment frames (`: ping`) in `main.go` to detect dead connections promptly.
  - [x] Fix `web/chat.html` pruning (`chat.firstElementChild.remove()`) and reconnect state resync; render structured JSON fields strictly via text nodes.
- **Done when:** Custom demo messages (including multiline text and HTML/JS payloads) render safely as structured text in both the dashboard preview and `/chat.html`, SSE pings keep idle streams alive, and `go test ./... && go vet ./...` pass.

### 1.2 Live Twitch Chat Ingestion (EventSub WebSocket)

- **Goal:** Stream real-time Twitch chat and moderation actions into the local event bus using the existing `user:read:chat` scope.
- **Packages:** `internal/twitch` (EventSub WebSocket client + chat adapter), `internal/chat`, `web/index.html`
- **Endpoints / Overlays:** `GET /chat/status` (connection state, channel, reconnect count, last error); existing `GET /events`
- **Storage / Scopes:** No new DB tables; existing `user:read:chat` scope.
- **Depends on:** 1.1
- **Deliverables:**
  - [x] Implement Twitch EventSub WebSocket client (`wss://eventsub.wss.twitch.tv/ws`) with keepalive monitoring, `session_reconnect` seamless handoff, and exponential backoff.
  - [x] Subscribe to `channel.chat.message`, `channel.chat.message_delete`, `channel.chat.clear`, and `channel.chat.clear_user_messages` for the signed-in broadcaster.
  - [x] Map EventSub payloads (display name, login, color, badges, text/emote fragments, reply metadata, timestamp) into structured `chat` events.
  - [x] Publish moderation deletion/clear events (`chat.delete`, `chat.clear`) and remove matching DOM elements in `web/chat.html`.
  - [x] Lifecycle-bind connection to Twitch login/logout/token refresh and display live chat connection status in `web/index.html`.
- **Done when:** Unit tests with a local mock WebSocket server verify message parsing, delete/clear events, `session_reconnect`, and backoff; live messages appear in dashboard preview and `/chat.html`.

### 1.3 Chat History, Search & Bot Filtering

- **Goal:** Persist chat messages/events locally for search and establish a single bot exclusion list reused across overlays and analytics.
- **Packages:** `internal/chat`, `internal/storage`, `internal/settings`, `web/index.html`
- **Endpoints / Overlays:** `GET /chat/history` (query, author, kind, pagination), `DELETE /chat/history`, `GET/PUT /settings/bots`
- **Storage / Scopes:** SQLite `chat_messages` table with indexes on `(timestamp)` and `(login)`; `bot_filter` setting; no new Twitch scopes.
- **Depends on:** 1.2
- **Deliverables:**
  - [x] Add migration creating `chat_messages` table with `10,000`-message retention cap and manual clear action.
  - [x] Persist incoming chat messages and soft-delete moderation flags before broadcasting; keep overlay reload clean (no backfill).
  - [x] Add dashboard History tab with text search, author/event-type filter, and clear button.
  - [x] Implement shared global bot ignore list (built-in common bots + custom user nicknames) exposed via helper API for overlays, credits, stats, and achievements.
- **Done when:** Messages survive server restarts, search filters accurately, clear removes stored rows, and listed bots are excluded cleanly from filtered views.

### 1.4 Multi-Screen Chat Overlays, Themes & Custom Templates

- **Goal:** Let streamers configure multiple independent chat overlays for different OBS scenes using built-in themes or custom local HTML/CSS/JS packages.
- **Packages:** `internal/chat`, `internal/themes`, `internal/storage`, `web/chat.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/chat/<id>` (keeping `/chat.html` as default alias), `GET/POST/PUT/DELETE /chat/screens`, `GET/POST/DELETE /themes`
- **Storage / Scopes:** SQLite `chat_screens` table; custom theme files under app data dir `themes/chat/<slug>`; no new Twitch scopes.
- **Depends on:** 1.1, 1.3
- **Deliverables:**
  - [x] Support multiple named chat screens, each with independent font size, line height, max visible lines, auto-fade timeout, role color highlight, badge/timestamp/channel-event toggles, and bot filter toggle.
  - [x] Ship built-in themes: Classic, Compact, Bubbles, and Single-line Horizontal Ticker.
  - [x] Add custom theme loader accepting a local folder or ZIP archive (strict validation against path traversal, symlinks, and archive bombs) with safe text-only event bridge API.
  - [x] Provide live preview selector and copyable per-screen OBS URL in `web/index.html`.
- **Done when:** Two `/overlay/chat/<id>` screens display the same stream with distinct themes and settings simultaneously, and malformed ZIP uploads are rejected by tests.

### 1.5 Emotes & Animated GIF Rendering (Twitch, 7TV, BTTV, FFZ)

- **Goal:** Render native and third-party static/animated emotes safely without `innerHTML`.
- **Packages:** `internal/emotes`, `internal/chat`, `web/chat.html`
- **Endpoints / Overlays:** `GET /emotes/catalog`, `POST /emotes/refresh`; emote metadata attached to chat events or resolved via local catalog
- **Storage / Scopes:** SQLite or disk cache with TTL and manual refresh; no new Twitch scopes.
- **Depends on:** 1.1, 1.4
- **Deliverables:**
  - [x] Implement `internal/emotes` fetcher + in-memory/disk cache for Twitch emote URLs (from EventSub fragments) plus global & channel sets from 7TV, BTTV, and FFZ with graceful provider fallback.
  - [x] Build safe DOM fragment renderer (`document.createTextNode` + `<img>` with `https:` host allowlist, `alt` fallback text, `loading="lazy"`, zero `innerHTML`).
  - [x] Add per-provider enable toggles and emote scale factor per chat screen.
  - [x] Support graceful reload when a streamer updates channel emotes (`POST /emotes/refresh`).
- **Done when:** Mocked provider responses verify caching/fallback/URL filtering, and mixed text + emote + hostile markup strings render emotes cleanly while escaping markup as text.

### 1.6 Chat Bot (Commands, Timers & Event Auto-Replies)

- **Goal:** Provide a centralized local Twitch chat bot with a shared command registry for all future modules.
- **Packages:** `internal/bot`, `internal/twitch`, `internal/storage`, `web/index.html`
- **Endpoints / Overlays:** `GET/POST/PUT/DELETE /bot/commands`, `GET/POST/PUT/DELETE /bot/timers`, `GET/PUT /bot/replies`, `GET/POST /bot/status`
- **Storage / Scopes:** SQLite tables `bot_commands`, `bot_timers`, `bot_event_replies`; progressive Twitch scopes: `user:write:chat` (and `user:bot` if needed for separate bot flows).
- **Depends on:** 1.2, 1.3
- **Deliverables:**
  - [x] Add progressive OAuth scope upgrade flow so existing users can grant `user:write:chat` cleanly (with optional separate bot account or broadcaster identity).
  - [x] Build unified `internal/bot` command registry allowing other modules to register built-in commands (`!commands`, `!deaths`, `!tts`, `!quote`, etc.) alongside user-defined commands.
  - [x] Support command variables (`{user}`, `{1}`, `{args}`, `{uptime}`, `{viewers}`), role permissions (everyone, subscriber, VIP, moderator, broadcaster), global & per-user cooldowns, and search/group filters in dashboard UI.
  - [x] Implement periodic timers with interval, minimum chat activity threshold, and "only while stream is live" guard.
  - [x] Implement event auto-replies (stream start/end, follow, sub, resub, gift sub, raid, bits, donation) with 2-second burst spacing to respect rate limits.
- **Done when:** Command parser, template substitution, permissions, cooldowns, and burst throttling pass unit tests; bot replies work in chat when write scope is authorized.

### 1.7 Chat Text-to-Speech (TTS)

- **Goal:** Read selected chat messages aloud via a dedicated audio-only OBS Browser Source with offline and BYOK engines.
- **Packages:** `internal/tts`, `internal/bot`, `internal/storage`, `web/tts.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/tts` (recommended `300x100`), `GET/PUT /tts/settings`, `POST /tts/skip`, `POST /tts/test`, `GET/POST /tts/bans`
- **Storage / Scopes:** SQLite `tts_settings`, `tts_bans`; DPAPI-protected API key for Yandex SpeechKit; optional `channel:read:redemptions` if using Channel Point reward trigger.
- **Depends on:** 1.2, 1.5, 1.6
- **Deliverables:**
  - [x] Build playback queue (`internal/tts`) with pause/resume, current-item skip button, and bot command `!ttsskip`.
  - [x] Support triggers: all messages, command prefix (e.g. `!tts` or custom symbol prefix), and Channel Point reward with text input.
  - [x] Add moderation filters: allowed roles, per-user mute/ban list, min/max length, emote stripping, URL removal/replacement, and cooldowns.
  - [x] Implement pluggable engine interface: offline **Piper** (1-click voice model download/install from the dashboard, no manual archive extraction + license notice for CC BY-NC-SA voices), offline **Vosk TTS** (lazy-loaded with memory/size warning), and BYOK **Yandex SpeechKit**.
  - [x] Serve `/overlay/tts` as an independent audio-only Browser Source so volume can be mixed separately in OBS.
- **Done when:** Queue ordering, filters, skip, mute list, and mock engine synthesis pass tests; `/overlay/tts` plays test speech with independent volume control.

### 1.8 Streamer Onboarding, UX Polish & Windows Packaging

- **Goal:** Make Open Stream Dashboard effortless for non-technical streamers: 1-click Twitch sign-in, no console window, automatic browser launch, guided 3-step setup, clean sidebar navigation, plain-Russian controls, and ready-to-run Windows releases.
- **Packages:** `internal/tray` (Windows system tray + browser auto-launch; headless no-op off Windows), `internal/twitch` (default Public PKCE Client ID with Advanced override), `main.go`, `web/index.html`, `web/*.js`, `.github/workflows/release.yml`
- **Endpoints / Overlays:** `GET /favicon.ico`, `GET/PUT /settings/onboarding`, first-run 3-step setup wizard, sidebar navigation layout, Simple vs. Advanced disclosure
- **Storage / Scopes:** SQLite `onboarding.completed` and UI mode settings; no new Twitch scopes.
- **Depends on:** 1.1–1.7
- **Deliverables:**
  - [x] Ship an optional built-in default Public PKCE Twitch `Client ID` (still overridable under Advanced settings) so streamers sign in with one click without opening Twitch Developer Console.
  - [x] Add a Windows system tray icon (`Open Dashboard`, `Autostart with Windows`, `Quit`), hide the console window on Windows GUI builds (`-H=windowsgui`), and auto-open `http://127.0.0.1:8787/` on launch (no-op off Windows).
  - [x] Build a 3-step first-run onboarding wizard ("1. Connect Twitch" → "2. Copy link into OBS Browser Source" → "3. Send test message") persisted in SQLite and reopenable from Settings.
  - [x] Reorganize `web/index.html` into a left sidebar layout with Simple vs. Advanced disclosure (hide `slug`, local folder paths, manual Client ID, and raw scope names under Advanced), human-friendly time controls (minutes + presets instead of raw seconds), clickable variable chips (`{user}`, `{uptime}`, etc.), and 1-click starter command/timer templates (`!discord`, `!tg`, `!uptime`).
  - [x] Complete Phase 1 polish & distribution: serve `/favicon.ico`, fix preview `<iframe>` transparent dark-mode backdrop, refresh `README.md` and `AGENTS.md`, and add GitHub Actions workflow publishing Windows 64-bit `open-stream-dashboard.exe` release binaries plus a non-intrusive "new version available" banner.
- **Done when:** A non-technical Windows streamer can double-click `open-stream-dashboard.exe`, log into Twitch in one click, paste one URL into OBS, and verify live chat, bot, and TTS in under 2 minutes without opening a terminal or Twitch Developer Console.

---

## Phase 2 — Donations, Alerts, Goals, Leaderboards & Analytics

### 2.1 Unified Event & Donation Ingestion Layer

- **Goal:** Normalize Twitch channel events and external donation providers into a single deduplicated SQLite ledger and `events.Bus` stream.
- **Packages:** `internal/donations`, `internal/twitch`, `internal/storage`, `internal/events`, `web/index.html`
- **Endpoints / Overlays:** `GET/PUT /donations/providers`, `POST /donations/import`, `POST /donations/test`
- **Storage / Scopes:** SQLite `donations` and `channel_events` tables with unique `(provider, external_id)` constraints; DPAPI-protected provider tokens; progressive Twitch scopes (`moderator:read:followers`, `channel:read:subscriptions`, `bits:read`, `channel:read:redemptions`).
- **Depends on:** 1.1, 1.2
- **Deliverables:**
  - [x] Expand Twitch EventSub client with follows, subscriptions, resubs, gift subs, raids, bits/cheers, and Channel Point redemptions.
  - [x] Add pluggable provider connectors in `internal/donations`: **DonationAlerts**, **DonatePay.ru**, **DonatePay.eu**, **DonateX**, and **Fetta** (including gift items with photo/price metadata).
  - [x] Implement deduplication by `(provider, external_id)`, 5-second fallback polling on stream drop, startup missed-donation backfill, and one-shot historical import.
  - [x] Publish normalized `donation` and `channel.event` payloads to `events.Bus` after SQLite commit.
- **Done when:** Duplicate deliveries from streaming + polling store exactly one row, mock connector tests cover all payload formats and reconnects, and test events propagate to `events.Bus`.

### 2.2 Alerts Overlay & Rule Engine

- **Goal:** Display customizable on-stream alerts for donations, gifts, and Twitch events with tiered rules and optional TTS.
- **Packages:** `internal/alerts`, `internal/tts`, `internal/storage`, `web/alerts.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/donate/alerts` (recommended `1920x1080`), `GET/PUT /alerts/rules`, `POST /alerts/test`, `POST /alerts/queue/{pause|skip|replay}`, `POST /alerts/import`
- **Storage / Scopes:** SQLite `alert_rules` table; local media files under app data dir `media/alerts/`; no new Twitch scopes.
- **Depends on:** 1.7, 2.1
- **Deliverables:**
  - [x] Implement serial alert queue with pause, skip, replay, configurable duration, and test simulator ("test without real donation").
  - [x] Support donation amount tiers (e.g. ≥100, ≥500, ≥1000) with custom image/GIF/video, sound, volume, colors, font, text template (`{user}`, `{amount}`, `{message}`), and min amount threshold.
  - [x] Support multiple alert variants for a single Twitch event type (e.g. Prime sub vs Tier 1, or specific viewer override).
  - [x] Add dedicated gift-item settings (hide photo/price toggles, custom copy, item-name TTS readout).
  - [x] Provide independent media-size and text-size sliders, directional enter/exit animations, TTS engine selector (provider voice / Piper / Vosk / Yandex), and rule import from DA / DonatePay / DonateX.
- **Done when:** Tier matching selects the highest qualifying rule, queue controls work mid-playback, and mock alerts render safely in `/overlay/donate/alerts`.

### 2.3 Fundraising Goal Overlay

- **Goal:** Render a real-time fundraising progress bar backed by the local donation ledger or external widget links.
- **Packages:** `internal/goal`, `internal/donations`, `internal/themes`, `internal/storage`, `web/goal.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/goal`, `GET/PUT /goal/settings`, `POST /goal/test`
- **Storage / Scopes:** SQLite `goal_settings` table; custom themes under `themes/goal/`; no new Twitch scopes.
- **Depends on:** 1.4, 2.1
- **Deliverables:**
  - [x] Support goal title, target amount, starting offset, currency formatting, and "include gift items" toggle.
  - [x] Support internal SQLite ledger source (live-updated on `donation` events) and optional external DonationAlerts / DonateX widget sync.
  - [x] Ship built-in bar styles plus custom folder/ZIP theme loader reusing `internal/themes`.
  - [x] Add quick test buttons (`+500`, `+2000`, reset test delta) in the dashboard without mutating real donation history.
- **Done when:** Progress updates in real time on donations, external sync handles network failures gracefully, and test increments do not pollute SQLite `donations`.

### 2.4 Donation Leaderboards, Records & Stream Summaries

- **Goal:** Offer multi-instance donation stat widgets for OBS and automated milestone/record/summary announcements.
- **Packages:** `internal/donatestats`, `internal/donations`, `internal/bot`, `internal/storage`, `web/donate-stats.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/donate/stats/<id>`, `GET/POST/PUT/DELETE /donate/stats/widgets`, `GET/PUT /donate/stats/announcements`
- **Storage / Scopes:** SQLite `donate_stat_widgets` table; no new Twitch scopes.
- **Depends on:** 1.6, 2.1
- **Deliverables:**
  - [x] Support widget modes: top donors, biggest donation, latest donation, recent list, period total, and rotating multi-block carousel.
  - [x] Support time windows: current stream, today, this week, this month, last 7 days, last 30 days, and all time.
  - [x] Ship visual presets (list, single-line ticker, podium, card, neon, gold frame) with options for anonymous donors, max name length, currency format, colors, and sequential vs simultaneous ranking reveal.
  - [x] Add automated triggers (OBS overlay flash, sound, and/or chat message) for step/target thresholds, new record (`{previous}`), and new leaderboard leader.
  - [x] Add end-of-stream summary template supporting `{donors}`, `{total}`, `{count}`, `{top}`, `{biggest}`, and `{date}`.
- **Done when:** Aggregation queries pass unit tests across time zones and alias merges, and widgets live-update on new donations without reload.

### 2.5 Donation History, Donor Curation & CSV Export

- **Goal:** Give streamers accurate local accounting and manual cleanup tools for donation analytics.
- **Packages:** `internal/donatestats`, `internal/donations`, `internal/storage`, `web/index.html`
- **Endpoints / Overlays:** `GET /donate/history`, `POST /donate/manual`, `PATCH /donate/{id}`, `POST /donate/aliases`, `POST /donate/streams/{start|end}`, `GET /donate/export.csv`
- **Storage / Scopes:** SQLite `donor_aliases`, `donor_flags`, `manual_streams` tables; no new Twitch scopes.
- **Depends on:** 2.1, 2.4
- **Deliverables:**
  - [x] Build dashboard History view with period summaries (total, count, average, largest, daily & per-provider breakdown) and search by nickname/message.
  - [x] Support merging multiple nicknames into one donor identity, hiding specific donors from leaderboards, excluding individual donations, and adding manual entries (e.g. direct transfers).
  - [x] Add manual "Start Stream" / "End Stream" session markers so donation stats also work for non-Twitch broadcasts.
  - [x] Implement UTF-8 CSV export (with formula-injection escaping for spreadsheet safety).
- **Done when:** Merged aliases aggregate consistently across leaderboards and summaries, manual entries appear in CSV export, and CSV cells starting with `=`, `+`, `-`, `@` are neutralized.

---

## Phase 3 — OBS Automation, Counters & Subathon, Credits, Polls & Backups

### 3.1 OBS WebSocket Client & Multi-PC Profiles

- **Goal:** Eliminate manual OBS setup by connecting via OBS WebSocket v5 for one-click source/dock creation and scene/stream control.
- **Packages:** `internal/obs`, `internal/storage`, `web/index.html`
- **Endpoints / Overlays:** `GET/POST/PUT/DELETE /obs/profiles`, `GET /obs/status`, `POST /obs/add-source`, `POST /obs/add-dock`, `POST /obs/scene`, `POST /obs/stop-stream`
- **Storage / Scopes:** SQLite `obs_profiles` table with DPAPI-protected passwords; no new Twitch scopes.
- **Depends on:** Phase 0
- **Deliverables:**
  - [x] Implement OBS WebSocket v5 client (challenge-response auth, auto-reconnect, version negotiation).
  - [x] Support multiple saved OBS/PC profiles, auto-connecting to the first reachable instance and updating widget URLs dynamically when switching hosts.
  - [x] Implement one-click "Add to OBS" Browser Source creation (correct dimensions per overlay) and scene/source visibility & reload helpers.
  - [x] Add custom Browser Dock registration helper for compact control panels (counters, queues, stream-end cancel) inside OBS.
  - [x] Expose internal Go API (`SwitchScene`, `StopStream`, `RefreshBrowserSource`) for downstream modules.
- **Done when:** Mock WebSocket v5 handshake and request tests pass, and "Add to OBS" creates/updates Browser Sources cleanly against a live OBS instance.

### 3.2 Counters, Timers & Subathon

- **Goal:** Provide persistent numeric counters, stream timers, and crash-safe subathon timers driven by chat, events, and OBS docks.
- **Packages:** `internal/counters`, `internal/obs`, `internal/bot`, `internal/storage`, `web/counter.html`, `web/dock-counters.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/counter/<id>`, `/dock/counters`, `GET/POST/PUT/DELETE /counters`, `POST /counters/{id}/adjust`, `GET /counters/{id}/log`
- **Storage / Scopes:** SQLite `counters`, `counter_bindings`, `counter_log` tables; no new Twitch scopes.
- **Depends on:** 1.6, 2.1, 3.1
- **Deliverables:**
  - [x] Implement numeric counters with initial value, reset, min/max bounds, audit log, dashboard/OBS-dock `+`/`-` buttons, and chat commands (e.g. `!deaths+`, `!deaths =10`, `!deaths reset`).
  - [x] Implement timer modes: Twitch stream uptime, countdown, stopwatch, and persistent **Subathon** (survives restarts via SQLite target/remaining state, optional "only tick while live", commands `start`, `pause`, `reset`, `+5m`, `-30s`, `=10m`).
  - [x] Support automatic event bindings (donation, sub, resub, gift sub, bits, Channel Point reward, raid, follow): per event or per N units with fractional remainder carry-over, amount min/max bounds, keyword match, and reward-title substring match.
  - [x] Support zero-reached actions: built-in or custom audio (`mp3`/`wav`/`ogg`), final text, chat message, and OBS scene switch.
  - [x] Ship built-in themes (Badge, Big Number, Neon, Scoreboard) plus custom folder/ZIP theme support.
- **Done when:** Remainder carry-over math and restart persistence are covered by unit tests, and timer zero-actions trigger cleanly via mocked OBS and bot interfaces.

### 3.3 Special Event Overlays (Stream-End Countdown & Raid Overlay)

- **Goal:** Ship interactive high-impact stream-moment overlays tied to donation thresholds and incoming raids.
- **Packages:** `internal/overlays`, `internal/obs`, `internal/donations`, `internal/bot`, `web/end-stream.html`, `web/raid.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/end-stream`, `/overlay/raid`, `GET/PUT /overlays/end-stream`, `POST /overlays/end-stream/cancel`, `GET/PUT /overlays/raid`
- **Storage / Scopes:** SQLite `special_overlay_settings`; no new Twitch scopes.
- **Depends on:** 2.1, 3.1, 3.2
- **Deliverables:**
  - [x] Build Stream-End Countdown overlay triggered by a single donation ≥ threshold OR cumulative stream donations ≥ threshold.
  - [x] Show countdown + final screen, then execute configurable OBS action (stop stream or switch to credits/ending scene); support cancel from dashboard, OBS dock, or configurable chat command.
  - [x] Build animated Raid celebration overlay triggered by `channel.raid` events with raider name, viewer count, custom media/sound, and test trigger.
- **Done when:** Threshold tests verify single vs cumulative triggers, cancel prevents OBS stop/scene-switch execution, and mock raids play cleanly in `/overlay/raid`.

### 3.4 End-of-Stream Credits & Social Image Export

- **Goal:** Auto-compile everyone who participated in the stream into cinematic rolling credits and export shareable recap images.
- **Packages:** `internal/credits`, `internal/chat`, `internal/donations`, `internal/storage`, `web/credits.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/credits` (recommended `1920x1080`), `GET/PUT /credits/settings`, `GET /credits/data`, `POST /credits/export`
- **Storage / Scopes:** SQLite `credits_settings`; local backgrounds/music under `media/credits/`; no new Twitch scopes.
- **Depends on:** 1.3, 2.1, 3.1
- **Deliverables:**
  - [x] Auto-collect sections from local DB: followers, subscribers, gift-sub givers, raiders, cheerers, donors, top chatters, first chatter, moderators, achievement earners, gacha leaders (hooks filled in Phase 4), plus custom manual sections.
  - [x] Provide per-section toggles, custom titles, item limits, sorting/order, nickname exclusions, and automatic bot filtering.
  - [x] Support bottom-to-top scroll (by duration or speed) and paged mode; configurable header/footer/subtitle, columns, fonts, colors, image/video background with dim, and background music with volume.
  - [x] Support triggering on OBS source activation, chat command (`!credits`), or OBS scene switch.
  - [x] Export recap image in social aspect ratios: 4:5 (`1080x1350`), 1:1 (`1080x1080`), and 9:16 (`1080x1920`).
- **Done when:** Credits data merges live session records accurately with bots excluded, and all three export aspect ratios produce valid downloadable PNG images.

### 3.5 Live Twitch Polls & Predictions Overlay

- **Goal:** Display active Twitch polls and predictions in real time with minimal configuration.
- **Packages:** `internal/polls`, `internal/twitch`, `web/polls.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/polls`, `GET/PUT /polls/settings`, `GET /polls/active`
- **Storage / Scopes:** Progressive Twitch scopes: `channel:read:polls`, `channel:read:predictions`.
- **Depends on:** 1.4, 2.1
- **Deliverables:**
  - [x] Subscribe to EventSub poll and prediction lifecycle events (`begin`, `progress`, `end`).
  - [x] Render live vote/point counts, percentages, progress bars, countdown timer, winner highlight, and configurable post-end auto-hide delay.
  - [x] Support built-in styles plus custom theme packages via `internal/themes`.
- **Done when:** Simulated `begin`/`progress`/`end` EventSub payloads animate percentages accurately and auto-hide after completion.

### 3.6 Backups, Restore & Portability

- **Goal:** Protect local history, themes, and configuration with reliable backups and safe PC-to-PC migration.
- **Packages:** `internal/backup`, `internal/storage`, `web/index.html`
- **Endpoints / Overlays:** `GET /backups`, `POST /backups/create`, `POST /backups/restore`, `GET /backups/{id}/download`, `DELETE /backups/{id}`
- **Storage / Scopes:** Backup archives under app data dir `backups/` (manifest + consistent SQLite snapshot + custom themes/media); no new Twitch scopes.
- **Depends on:** Phase 0 (extended automatically as new tables/media dirs land)
- **Deliverables:**
  - [x] Snapshot SQLite safely using `VACUUM INTO` (no live file corruption) and bundle custom themes/media with a JSON manifest and checksums.
  - [x] Run daily automatic backups keeping the last 10 archives, plus one-click manual backup creation.
  - [x] Support selective section restore (settings, chat history, donations, counters, themes, etc.) with pre-restore safety snapshot.
  - [x] Exclude machine-bound DPAPI-encrypted secrets from portable exports and prompt users to re-authenticate cleanly on a new PC.
- **Done when:** Backup/restore round-trip test preserves selected tables while skipping unselected ones and verifies archive checksums before applying.

---

## Phase 4 — Viewer Interactivity, AI Assistants, Channel Automation & VTuber

### 4.1 Quote Book & Media Queue (Channel Points)

- **Goal:** Manage channel quotes and viewer-triggered memes/videos/audio through a single controllable playback queue.
- **Packages:** `internal/media`, `internal/twitch`, `internal/obs`, `internal/bot`, `internal/storage`, `web/media.html`, `web/dock-media.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/media`, `/dock/media`, `GET/POST/PUT/DELETE /quotes`, `GET/POST/PUT/DELETE /media/items`, `POST /media/queue/{pause|skip|replay}`
- **Storage / Scopes:** SQLite `quotes`, `media_items`, `media_queue` tables; local assets under `media/library/`; progressive Twitch scope: `channel:manage:redemptions` (for creating/binding Channel Point rewards).
- **Depends on:** 1.6, 2.1, 3.1
- **Deliverables:**
  - [ ] Implement SQLite quote book with search (text, author, submitter), moderation status (pending/approved/rejected), `!quote` submission command (approval queue or auto-approve), and random quote playback.
  - [ ] Bind/create Twitch Channel Point rewards for media playback (image/GIF/video + sound + text), saving a quote, or showing a random quote.
  - [ ] Route all media and quote popups through one serial playback queue with pause, skip, and free replay (no point deduction) available in both dashboard and OBS dock.
  - [ ] Ship 6 visual presets: Classic, Card, Subtitles, Neon, Note, and Comic.
- **Done when:** Concurrent redemptions play serially without overlap, quote approval blocks unapproved items, and free replay works from `/dock/media`.

### 4.2 Viewer Achievements System

- **Goal:** Reward viewer engagement with platform-style achievement unlocks, rarity tracking, and retroactive calculation.
- **Packages:** `internal/achievements`, `internal/bot`, `internal/storage`, `web/achievements.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/achievements` (recommended `520x140`), `GET/POST/PUT/DELETE /achievements`, `POST /achievements/recalculate`, `GET /achievements/export`
- **Storage / Scopes:** SQLite `achievements`, `viewer_achievements` tables; no new Twitch scopes.
- **Depends on:** 1.3, 1.6, 2.1
- **Deliverables:**
  - [ ] Implement event-driven rule engine evaluating chat counts, donations, raids, subs, bits, and optional gacha pulls (hooked in 4.3).
  - [ ] Ship ~50–60 built-in achievements plus a custom builder (condition, threshold, title, description, emoji/image, tier bronze/silver/gold, secret flag, optional bonus reward).
  - [ ] Compute rarity percentage across active viewers (excluding bots) and add one-click retroactive recalculation from stored SQLite history.
  - [ ] Build queued `/overlay/achievements` toast notifications (position, duration, sound, font, colors), chat announcements, `!achievements` bot command, and optional static HTML/JSON export.
- **Done when:** Rule evaluator is idempotent (no duplicate unlocks on recalculate) and bot accounts never earn or skew rarity percentages.

### 4.3 Collectible Card Gacha

- **Goal:** Let viewers collect, dust, and craft custom cards via Channel Points, donations, or manual streamer triggers.
- **Packages:** `internal/gacha`, `internal/themes`, `internal/achievements`, `internal/twitch`, `internal/storage`, `web/gacha.html`, `web/gacha-collection.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/gacha`, `/gacha/collections`, `GET/POST/PUT/DELETE /gacha/sets`, `POST /gacha/pull`, `POST /gacha/dust`, `POST /gacha/craft`, `GET /gacha/export`
- **Storage / Scopes:** SQLite `gacha_sets`, `gacha_cards`, `gacha_inventory`, `gacha_pulls` tables; assets under `media/gacha/`; optional `channel:manage:redemptions`.
- **Depends on:** 1.4, 2.1, 4.2
- **Deliverables:**
  - [ ] Manage card sets (images/videos, card back, rarity tiers, configurable drop weights, pity options) and full pull history.
  - [ ] Implement duplicate dusting into currency and crafting missing cards with atomic SQLite transactions.
  - [ ] Wire triggers from Channel Point rewards, donations, achievement bonus pulls, and manual streamer pulls.
  - [ ] Render animated card reveals on `/overlay/gacha` (with custom folder/ZIP theme support) and provide a local viewer + static collection export for sharing.
- **Done when:** Weighted RNG distribution matches configured probabilities in statistical unit tests, and dusting/crafting transactions never yield negative balances.

### 4.4 AI Assistant & Media Generation (BYOK + Local Models)

- **Goal:** Add optional viewer-facing and streamer-facing AI tools running solely on user API keys or local models with strong moderation and budget controls.
- **Packages:** `internal/ai`, `internal/tts`, `internal/bot`, `internal/storage`, `web/ai.html`, `web/dock-ai.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/ai` (recommended `1280x720`), `/dock/ai`, `GET/PUT /ai/providers`, `GET/PUT /ai/moderation`, `POST /ai/queue/{approve|reject}`, `POST /ai/assistant`, `GET /ai/gallery`
- **Storage / Scopes:** SQLite `ai_settings`, `ai_queue`, `ai_cost_log`, `ai_references` tables; DPAPI-protected API keys; generated images under `media/ai/`; no mandatory new Twitch scopes.
- **Depends on:** 1.6, 1.7, 2.1, 3.1
- **Deliverables:**
  - [ ] Add pluggable LLM providers: **OpenRouter**, **OpenAI**, **Anthropic**, **Gemini**, and OpenAI-compatible local servers (**LM Studio**, **Ollama**).
  - [ ] Add image-generation backends: API providers + local **Stable Diffusion (AUTOMATIC1111 / Forge)** with saved character reference images.
  - [ ] Ship viewer features: `!draw`, `!ask`, `!fact` (explicitly labeled as AI opinion), donation commentator (with optional TTS), foreign-language chat translation, and chat recap ("what did chat talk about?").
  - [ ] Ship streamer assistant: suggest stream titles, social announcement drafts, poll options, and clip titles.
  - [ ] Enforce input/output blocklists, manual approval queue (Approve/Reject in dashboard & OBS dock, optional auto-approve for mods/VIPs), per-stream and daily spend caps, cost log, and per-stream generated-image gallery.
- **Done when:** Spend cap blocks calls once exceeded, blocklisted output never reaches chat or `/overlay/ai`, and mock provider tests cover timeout/error fallback cleanly.

### 4.5 Stream Schedule, Auto-Category & Social Announcements

- **Goal:** Automate Twitch schedule upkeep, active-game category updates on Windows, weekly schedule graphics, and cross-platform announcements.
- **Packages:** `internal/schedule`, `internal/ai`, `internal/twitch`, `internal/storage`, `web/index.html`
- **Endpoints / Overlays:** `GET/POST/PUT/DELETE /schedule`, `POST /schedule/sync`, `GET/PUT /schedule/autocategory`, `GET/PUT /announce/channels`, `POST /announce/test`, `GET /announce/log`
- **Storage / Scopes:** SQLite `schedule_entries`, `announce_channels`, `announce_log` tables; DPAPI-protected bot/webhook tokens; progressive Twitch scopes: `channel:manage:schedule`, `channel:manage:broadcast`.
- **Depends on:** 1.4, 2.1
- **Deliverables:**
  - [ ] Sync weekly/one-off schedule entries (including cancellations and timezone selector) to Twitch Schedule API.
  - [ ] Implement Windows foreground-process/window detector mapping games to Twitch categories/title templates with debounce delay and override rules (no-op stub off Windows).
  - [ ] Generate weekly schedule graphics from built-in layouts, custom photo, AI background (optional 4.4 hook), or custom HTML/CSS/JS template, with scheduled export.
  - [ ] Send templated announcements ("starting soon", "live", "reminder" with repeat, "ended") supporting `{channel}`, `{link}`, `{title}`, `{game}`, `{uptime}`, `{viewers}`, `{duration}`, `{weekday}`, `{date}`, `{start}` plus attached image preview and delivery log.
  - [ ] Support BYOK/self-hosted destinations: **Telegram** (user bot token), **Discord** (webhook or user bot), **VK** (community admin token), and custom **JSON webhook**.
- **Done when:** Template rendering, debounce logic, and webhook retry/logging pass tests; secret tokens are never written to logs or exported backups.

### 4.6 VTube Studio Integration

- **Goal:** Trigger Live2D model reactions, thrown items, effects, and text stickers in response to stream events via VTube Studio's local API.
- **Packages:** `internal/vtube`, `internal/obs`, `internal/storage`, `web/vtube-audio.html`, `web/dock-vtube.html`, `web/index.html`
- **Endpoints / Overlays:** `/overlay/vtube-audio`, `/dock/vtube`, `GET/PUT /vtube/config`, `GET/POST/PUT/DELETE /vtube/rules`, `POST /vtube/expressions`, `POST /vtube/queue/cancel`
- **Storage / Scopes:** SQLite `vtube_rules` table; DPAPI-protected VTS auth token; optional `channel:manage:redemptions`.
- **Depends on:** 1.2, 2.1, 3.1
- **Deliverables:**
  - [ ] Implement VTube Studio local WebSocket client (default port `8001`, pairing handshake, reconnect, DPAPI-saved auth token).
  - [ ] Build rule engine supporting 50+ rules scoped to specific or any loaded model (auto-enabling/disabling linked Twitch rewards on model switch), event/amount/keyword filters, and global/per-user cooldowns.
  - [ ] Support actions: expressions/hotkeys (smooth transitions), thrown items (built-in or custom images, count/size/target, separate OBS audio overlay, flash/wince reaction, wide/close-up scale calibration), visual effects (rainbow, tinted art meshes, wind, shake, bounce), and text stickers on chosen `art mesh` (`{user}`, `{amount}`, `{message}`) with profanity/stem filter.
  - [ ] Implement priority queues (`0–100`): parallel ("immediate") or serial (preempting lower priority and resuming after) with cancel control in `/dock/vtube`.
  - [ ] Add visual expression/outfit builder reading live model parameters and writing expression files safely into the configured model directory.
- **Done when:** Mock VTS WebSocket tests validate pairing, priority preemption, profanity filtering, and cooldowns without needing VTube Studio running.

---

## Sub-Stage Execution Matrix

| ID | Sub-Stage | Packages | Overlay / UI | Twitch Scopes | Depends On | Status |
| --- | --- | --- | --- | --- | --- | --- |
| 0 | Baseline Prototype | `events`, `storage`, `settings`, `chat`, `twitch` | `web/index.html`, `/chat.html`, `GET /events` | `user:read:chat` | — | Done |
| 1.1 | Structured Chat Protocol & Core Upgrades | `twitch`, `storage`, `chat`, `main.go` | `/chat.html`, `POST /demo` | — | 0 | Done |
| 1.2 | Live Twitch Chat Ingestion | `twitch`, `chat` | `GET /chat/status`, `/chat.html` | `user:read:chat` | 1.1 | Done |
| 1.3 | Chat History, Search & Bot Filtering | `chat`, `storage`, `settings` | Dashboard History tab, `/settings/bots` | — | 1.2 | Done |
| 1.4 | Multi-Screen Chat Overlays & Themes | `chat`, `themes`, `storage` | `/overlay/chat/<id>`, `/chat.html` | — | 1.1, 1.3 | Done |
| 1.5 | Emotes & Animated GIFs | `emotes`, `chat` | `/overlay/chat/<id>` | — | 1.1, 1.4 | Done |
| 1.6 | Chat Bot (Commands, Timers, Replies) | `bot`, `twitch`, `storage` | Dashboard Bot tab | `+user:write:chat` (opt. `user:bot`) | 1.2, 1.3 | Done |
| 1.7 | Chat Text-to-Speech (TTS) | `tts`, `bot`, `storage` | `/overlay/tts` | opt. `channel:read:redemptions` | 1.2, 1.5, 1.6 | Done |
| 1.8 | Streamer Onboarding, UX Polish & Windows Packaging | `tray`, `twitch`, `main.go`, `web/*` | Sidebar UI, Setup Wizard, Windows Tray | — | 1.1–1.7 | Done |
| 2.1 | Unified Event & Donation Ingestion | `donations`, `twitch`, `storage`, `events` | Dashboard Providers tab | `+moderator:read:followers`, `channel:read:subscriptions`, `bits:read`, `channel:read:redemptions` | 1.1, 1.2 | Done |
| 2.2 | Alerts Overlay & Rule Engine | `alerts`, `tts`, `storage` | `/overlay/donate/alerts` | — | 1.7, 2.1 | Done |
| 2.3 | Fundraising Goal Overlay | `goal`, `donations`, `themes`, `storage` | `/overlay/goal` | — | 1.4, 2.1 | Done |
| 2.4 | Donation Leaderboards & Summaries | `donatestats`, `donations`, `bot`, `storage` | `/overlay/donate/stats/<id>` | — | 1.6, 2.1 | Done |
| 2.5 | Donation History, Curation & CSV | `donatestats`, `donations`, `storage` | Dashboard History, `/donate/export.csv` | — | 2.1, 2.4 | Done |
| 3.1 | OBS WebSocket Client & Profiles | `obs`, `storage` | Dashboard OBS tab, docks | — | 0 | Done |
| 3.2 | Counters, Timers & Subathon | `counters`, `obs`, `bot`, `storage` | `/overlay/counter/<id>`, `/dock/counters` | — | 1.6, 2.1, 3.1 | Done |
| 3.3 | Stream-End Countdown & Raid Overlay | `overlays`, `obs`, `donations`, `bot` | `/overlay/end-stream`, `/overlay/raid` | — | 2.1, 3.1, 3.2 | Done |
| 3.4 | End-of-Stream Credits & Image Export | `credits`, `chat`, `donations`, `storage` | `/overlay/credits` | — | 1.3, 2.1, 3.1 | Done |
| 3.5 | Live Twitch Polls & Predictions | `polls`, `twitch` | `/overlay/polls` | `+channel:read:polls`, `channel:read:predictions` | 1.4, 2.1 | Done |
| 3.6 | Backups, Restore & Portability | `backup`, `storage` | Dashboard Backups tab | — | 0 | Done |
| 4.1 | Quote Book & Media Queue | `media`, `twitch`, `obs`, `bot`, `storage` | `/overlay/media`, `/dock/media` | `+channel:manage:redemptions` | 1.6, 2.1, 3.1 | Planned |
| 4.2 | Viewer Achievements System | `achievements`, `bot`, `storage` | `/overlay/achievements` | — | 1.3, 1.6, 2.1 | Planned |
| 4.3 | Collectible Card Gacha | `gacha`, `themes`, `achievements`, `twitch`, `storage` | `/overlay/gacha`, `/gacha/collections` | opt. `channel:manage:redemptions` | 1.4, 2.1, 4.2 | Planned |
| 4.4 | AI Assistant & Media Generation | `ai`, `tts`, `bot`, `storage` | `/overlay/ai`, `/dock/ai` | — | 1.6, 1.7, 2.1, 3.1 | Planned |
| 4.5 | Schedule, Auto-Category & Announcements | `schedule`, `ai`, `twitch`, `storage` | Dashboard Schedule & Social tab | `+channel:manage:schedule`, `channel:manage:broadcast` | 1.4, 2.1 | Planned |
| 4.6 | VTube Studio Integration | `vtube`, `obs`, `storage` | `/overlay/vtube-audio`, `/dock/vtube` | opt. `channel:manage:redemptions` | 1.2, 2.1, 3.1 | Planned |
