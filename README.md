# Misfit Bot

A self-hosting Discord bot in Go: a compiled-in core (web dashboard + feature modules) with hot-loadable Lua and Python modules, and a GitHub self-updater.

![Misfit Bot banner](assets/banner.png)

## Features

- **Hot-loadable module system** — Lua scripts (gopher-lua) and Python modules (subprocess IPC with per-module venvs). Load, unload, and reload them at runtime with `/load` / `/unload` / `/reload`. The dashboard and the cleanup/tickets/imagefilter/welcome/moderation/reactionroles/leveling/announce/recorder feature modules are compiled into the single binary instead (core infrastructure, always on).
- **Welcome messages** — per-server join/leave messages with a dashboard embed builder: variables like `{mention}`, `{user}`, `{server}`, `{server(members)}`, `{ord:…}` and `{random: …}`, per-event channels, auto-delete, and a "Send test" button.
- **Moderation** — `/ban`, `/unban`, `/kick`, `/timeout`, `/warn`, `/warnings` and `/unwarn` with role-hierarchy checks, a per-server case audit (dashboard browser + audit-channel posts), warn notifications with the active total/reason, and automatic escalation rules (timeout/kick/ban at warning thresholds).
- **Reaction roles** — post embed panels from the dashboard; members react with Unicode or custom server emojis to receive a role, and removing the reaction removes the role. Reactions are synced when a panel is updated.
- **Leveling** — per-server message/voice XP with cooldowns and ignored channels/roles, `/rank` cards, `/leaderboard`, stacked role rewards, level-up announcements, and offline catch-up. Settings and XP live in a local SQLite database; everything is managed from the dashboard.
- **Meeting recordings** — `/recorder start` and `/recorder stop` (staff only) record a voice channel as one audio track per speaker, which is what makes speaker attribution free downstream: Discord delivers voice as per-user streams, so nobody is ever mixed together and an interruption cannot damage anyone's audio. Recording stops on its own once the channel has been empty for a configurable grace period. Moving the bot between channels is the ungated core `/voice join` / `/voice leave` command, so the shared voice connection works for everyone and for music. Each recording is archived as a zip on the server (per-speaker Opus plus a manifest), listed with download and delete on a dashboard Recordings tab, kept for 30 days by default, and DM'd to whoever started it (over the Discord upload limit the DM carries a dashboard link instead).
- **Announcements** — `/announce` arms a capture-and-confirm flow: post your composed message in the command channel, and the bot forwards it (content, embeds, attachments, stickers) to a target channel after a Send/Discard confirm. Per-guild allowlist, `@everyone` opt-in with a live capability re-check at send time, optional audit-channel embed, draft TTL, an optional embeds-off mode that drops copied embeds and link previews (the confirm and sent states report what was dropped), and a dashboard history tab. `/say` posts a short message as the bot. Configuration lives on the dashboard (Modules page, per server).
- **5 core slash commands**: `ping`, `uptime`, `info`, `help`, `voice` (module lifecycle and settings live on the dashboard).
- **Three-tier permission system** — bot owner/elevated users bypass everything, guild owners bypass Discord permission requirements, everyone else is checked against Discord role permissions.
- **Web dashboard** — Discord OAuth2 login (mutual-guild enforced), 4 RBAC tiers (owner / elevated / staff / regular), live metrics, a permission-filtered command catalog, and per-module settings panels rendered from each module's opt-in `WebConfigurable` schema. No dashboard code changes needed to support a new module's settings.
- **GitHub self-updater** — polls the bot's own repository for new commits and pull requests, posts embed notifications to a Discord channel, and can automatically pull the latest code, rebuild the binary, and self-restart.
- **Voice API for modules** — `VoiceManager` lets modules join voice channels and play audio via FFmpeg.
- **First-run onboarding wizard** — interactive setup of token, owner ID, and bot name.
- **JSON logging** (async, stdout + file), **per-user rate limiting** (owner bypass), **config backups** (create / verify / restore, surfaced owner-only at `/api/backups`).
- **Multi-distro install script** + Nix dev shell.

## Requirements

- **Linux only** — the voice stack (cgo + FFmpeg/Opus) and the install script target Linux servers.
- **Go 1.26.x** — build the single binary from source (`go.mod` pins `go 1.26.4`).
- **git** — required by the self-updater.
- **ffmpeg** — required for voice playback.
- **Python 3 + venv + pip** — required only for Python modules (each gets its own venv).
- **pkg-config + libopus development headers** — required for the cgo Opus dependency (voice).
- **A Discord application** with a bot token. Prefix commands and member-aware features use the privileged `MESSAGE_CONTENT` and `GUILD_MEMBERS` intents — enable them in the Developer Portal or leave them off: the bot detects a rejected privileged intent (close 4014), reconnects without it and runs in gated mode (dashboard restricted to the owner/elevated users). `PRESENCES` is never requested.

## Installation

### Option 1: install script

```bash
./install.sh                    # install system deps, Go toolchain, and build
./install.sh --no-deps          # build only (deps already present)
./install.sh --check            # verify prerequisites without changing anything
./install.sh --skip-imagefilter # skip the image-filter runtime (ONNX + CLIP)
```

`install.sh` also provisions the **image filter** runtime: the ONNX Runtime library and the CLIP `b32` model (both gitignored, so a fresh clone has neither). The **b32 model is downloaded prebuilt** from the bot's GitHub release, so no Python/torch is needed on the host; non-default variants (and a failed download) fall back to a local export. It is idempotent and a no-op once the artifacts exist, and never fails the install — a machine that cannot provision them simply leaves the filter cold, with the reason shown on the dashboard. The same step runs automatically after a self-update, and the bot also runs it **lazily itself**: enabling the filter on a deployment that is missing the artifacts starts the setup in the background (single-flight, `flock`-serialized with the installer) and the server page shows `preparing model` — or the last setup error — until the model warms. Non-default CLIP variants are exported on demand with `scripts/export_clip_onnx.…

Auto-detects the distro; supports apt (Debian/Ubuntu), pacman (Arch), dnf (Fedora/RHEL), zypper (openSUSE), apk (Alpine), xbps (Void), emerge (Gentoo), nix (NixOS), and FreeBSD pkg. Override detection with `DISTRO=<id> ./install.sh`.

### Option 2: Nix

```bash
nix-shell   # drops into a dev shell with everything pinned (shell.nix)
```

### Option 3: manual

```bash
go build -ldflags "-X main.Version=$(./scripts/version.sh)" -o bot ./cmd/bot/
bash scripts/setup_imagefilter.sh   # optional: provisions the image filter runtime
```

The `-ldflags` stamp injects the version from the `VERSION` file (the single
source of truth). Build without it and the bot reports `dev` — harmless, but
the updater then falls back to commit counting instead of release versions.
See [Versioning](#versioning).

### First run

Run `./bot`. If no `config.yml` exists, an interactive onboarding wizard asks for your bot token, owner ID, and bot name — the token is written to `.env` (mode 0600), not `config.yml`. The bot uses slash commands only (no message prefix).

## Configuration

All configuration lives in `config.yml` (auto-created, auto-saved). It is **gitignored** and must never be committed. **Three secrets live in `.env` instead** (mode 0600, also gitignored), not in `config.yml`: `DISCORD_BOT_TOKEN`, `DISCORD_OAUTH_CLIENT_SECRET` and `UPDATER_GITHUB_TOKEN` — written by onboarding or by editing `.env` on the host; the dashboard no longer exposes secret writes. The MCP bearer token stays in `config.yml`.

| Section | Keys |
|---|---|
| `bot` | `owner_id`, `elevated_ids`, `name`, `status` (the `token` lives in `.env`) |
| `modules` | `auto_load`, `path`, `disabled`, `enabled_modules` (gates the compiled-in builtins: cleanup, tickets, imagefilter, welcome, moderation, reactionroles, leveling, announce, recorder) |
| `logging` | `enabled`, `file_path`, `level` |
| `dashboard` | `listen`, `public_url` (optional pins for the dashboard module) |
| `oauth` | *(the client secret lives in `.env` as `DISCORD_OAUTH_CLIENT_SECRET`)* |
| `updater` | `enabled`, `repo`, `branch`, `check_interval`, `auto_pull`, `notify_channels` (per-server map, set per server on the dashboard; the token lives in `.env` as `UPDATER_GITHUB_TOKEN`) |
| `mcp` | `enabled`, `token` (built-in MCP server on the dashboard listener; token auto-generated when empty) |
| `announce` | Per-guild announcement forwarding, edited on the dashboard: `guilds.<id>` entries with `enabled` (absent = on), `allow_everyone`, `allow_users`, `allow_roles`, `audit_channel`, `ttl_seconds`, `suppress_embeds`. The send history lives encrypted under `modules/announce/` (see [docs/builtin-data-paths.md](docs/builtin-data-paths.md)). |

The web dashboard's **Configuration** page manages only presence, intents, logging, updater settings, and the per-server update-notify channel. Owner ID, dashboard `listen`/`public_url`, bot/OAuth/updater/MCP secrets, and the dashboard's own client/session credentials are **file-only**: edit `config.yml` / `.env` on the host and restart. Legal links are derived from the dashboard pages; the old `tos_url`/`privacy_url` keys no longer exist. The `/update set <key> <value>` command remains for updater keys.

## Commands

All user-facing commands are **slash commands** (e.g. `/ping`). The bot registers no text/prefix commands, which keeps it compliant with Discord's message-content policy.

| Command | Description | Access |
|---|---|---|
| `ping` | Check bot latency | Public |
| `uptime` | Check bot uptime | Public |
| `info` | Show bot information | Public |
| `help` | Show available commands (permission-filtered) | Public |
| `modules` | List loaded/available modules, or `enable`/`disable <name>` a compiled-in feature (cleanup/tickets/imagefilter/welcome/moderation/reactionroles/leveling; applies after restart) | Owner |
| `load` / `unload` / `reload` | Manage Lua/Python modules (`all` supported) | Owner |
| `update` | `check` / `now` / `status` / `test` / `set` — self-updater control | Owner |

Elevated-user management lives on the dashboard **Permissions** page; restarts and shutdowns live under **Config → Bot control** (owner + elevated). Rate-limit status/reset is also on **Config** (owner only).

## Modules

The web dashboard and the cleanup/tickets/imagefilter/welcome/moderation/reactionroles/leveling/announce builtins are **compiled into the single binary** and cannot be loaded or unloaded at runtime. The eight builtins are gated by `modules.enabled_modules` (missing key = enabled) and can be toggled with `/modules enable|disable <name>` (all eight; imagefilter is also configured per-server on the dashboard, announce settings and history too). Lua and Python modules stay hot-loadable and live in language folders under `modules/`:

- **Lua** — `modules/Lua/<name>/<name>.lua` (or `main.lua`)
- **Python** — `modules/Python/<name>/main.py` (+ optional `requirements.txt`; per-module venv, auto-`pip install`)

Each Lua/Python module's runtime data (config files, saves, logs) lives inside its own folder and is gitignored; source stays tracked. The compiled-in feature modules get a per-module data directory at `modules/<name>/` — the dashboard is the pinned exception, still using `modules/Go/dashboard/`. See [docs/builtin-data-paths.md](docs/builtin-data-paths.md).

In-repo examples of authorable (hot-loadable) modules: `examples/lua/sample.lua` and `examples/python/samplepy/`. The compiled-in Go sources — not user-loadable — live in `internal/builtin/cleanup/` (9-subcommand message cleanup), `internal/builtin/tickets/` (the ticket system), `internal/builtin/imagefilter/` (the CLIP image filter), `internal/builtin/welcome/` (join/leave messages), `internal/builtin/moderation/` (ban/kick/timeout/warn + case audit), `internal/builtin/reactionroles/` (reaction role panels), `internal/builtin/leveling/` (message/voice XP, rank cards, rewards, catch-up), `internal/builtin/announce/` (announcement forwarding and `/say`), `internal/builtin/recorder/` (per-speaker voice recording) and `internal/dashboard/` (the web dashboard — core subsystem); `modules/voice.go` is the module-facing `VoiceManager` API.

A module can implement the optional `WebConfigurable` interface (declare a schema of typed fields — toggle, text, select, channel, secret, …) and the dashboard renders a settings panel for it automatically, with zero dashboard changes. The same request-time resolution drives the other opt-in module contracts (`modules.TicketProvider` / `TicketAdmin` / `TicketTranscript`): a module that implements the contract gets the dashboard surface, one that doesn't gets a stub or a 404. The tickets module is the reference: its entire management surface (types, panels, questions, per-server log channel, and the closed-ticket archive with per-ticket deletion, selective message deletion and a reason-bearing archive audit) lives on the dashboard, and its only commands are the in-channel end-user actions (close/rename/add/remove). `modules.TicketTranscript.RefreshTranscript` is the tickets module's: it rebuilds the ticket's stored conversation log into its HTML transcript and returns the bytes, which backs `GET /api/tickets/<guild>/<ticket>/transcript` (guild-gated, downloads `ticket-<id>.html`) — so the uploaded `.html` is a cache of the log, regenerated at close and on demand, not a frozen close-time snapshot.

**See [MODULE_GUIDE.md](MODULE_GUIDE.md)** for the full module-authoring guide (Python and Lua).

## Versioning

`VERSION` at the repository root is the **single source of truth** for the bot's
version (currently `0.19.0`). Every build site stamps it into the binary:

```bash
go build -ldflags "-X main.Version=$(./scripts/version.sh)" -o bot ./cmd/bot/
```

`install.sh`, CI and the updater's own self-build all do this. `VERSION` is read
through **one parser** — `scripts/version.sh` for the shell sites and
`updater.ReadVersionFile` (its Go twin) for the self-build — so the tag, the
stamped binary and the release workflow cannot disagree about what the file
says. The script also *validates*: a `VERSION` that is missing, empty or not
bare SemVer fails CI, fails `install.sh` and fails the release workflow, rather
than stamping a value nothing downstream can parse. Build without the stamp and
the bot reports `dev` — an *unknown* version, not `0.0.0`: the updater then
reports commits instead of versions (see below). `/info` shows the
version, and `./bot --version` prints it without touching `config.yml`.

### What the numbers mean

Semantic versioning, in the **0.x era**: `v1.0.0` is *the* release, and it is
not close.

| Bump | Tag | Used for |
|---|---|---|
| **major** | `v1.0.0` | the release itself (reserved — while the major is `0` it stays unused) |
| **minor** | `v0.(Y+1).0` | feature waves and notable reworks (tickets v2, a dashboard redesign) |
| **patch** | `v0.Y.(Z+1)` | small features, bugfixes, subtle fixes — the default |

This is standard pre-`1.0` SemVer: the minor slot carries what would be a major
later, the patch slot carries everything smaller.

### Bumping

Bumping **is part of the PR** — edit `VERSION` in your branch alongside the
change, and the merge to `main` becomes that release. No labels, no separate
release branch, no version to guess after the fact.

```text
fix(tickets): stop double-closing archived tickets   →  VERSION: 0.2.0 → 0.2.1
feat(dashboard): command manager rework              →  VERSION: 0.2.0 → 0.3.0
```

The file holds **one bare version** — `0.2.0`, no `v`, no build metadata (`+`),
no trailing comment. Blank lines and `#` comment lines around it are ignored;
anything that is not a valid SemVer fails the release workflow rather than
publishing a tag the binary's own parser would reject.

CI does not fail when code changes without a bump — it posts a warning, because
pure refactors and docs-only PRs genuinely have nothing to release. Reviewers
treat that warning as a question, not a formality.

### Tagging and releases

`.github/workflows/release.yml` runs on every push to `main`: it reads `VERSION`,
and if `v<VERSION>` does not exist yet it creates the annotated tag and publishes
a GitHub Release with `--generate-notes` (the changelog is the merged PRs since
the previous tag). It is idempotent — a merge that did not bump `VERSION` finds
its tag already there and does nothing.

## Self-updater

The bot polls its own GitHub repository every `check_interval` seconds (default 300):

1. **Notifications** — new open PRs and new commits on the tracked branch get embed notifications (author row → bold title → markdown description) posted to every configured notify channel: each server picks its own channel on the dashboard's per-server **Modules** page (`updater.notify_channels`). Delivery is at-least-once: a failed send is retried on the next poll. Merge commits are skipped and the first poll after enabling seeds silently.
2. **Auto-update** — when `auto_pull` is on (or via `/update now`), the bot fetches the remote (the GitHub token is injected per invocation — never stored in `.git/config`), rebuilds the single binary (dashboard and feature modules included), swaps in the new binary, and self-restarts.

The GitHub token lives **only** in the gitignored `.env` (`UPDATER_GITHUB_TOKEN`) and never appears in any commit.

## Dashboard

The web dashboard runs in-process (compiled into the single binary). Setup:

1. Create a Discord application and note the OAuth2 **client secret** (Dev Portal → OAuth2 → General).
2. Write the OAuth client secret to `.env` on the host as `DISCORD_OAUTH_CLIENT_SECRET=...` (mode 0600).
3. Open the dashboard and complete the **Login with Discord** flow; register the redirect URI it shows in the Dev Portal.
4. The default bind is `http://127.0.0.1:8080`; set `dashboard.listen` in `config.yml` if needed (expose remotely via a reverse proxy/tunnel). `dashboard.public_url` is optional and not required for the normal browser-origin redirect.

Users log in via Discord OAuth2 and must share at least one server with the bot. Access is tiered: **owner** and **elevated** (everything), **staff** (manages ≥1 guild via ManageGuild/Admin/owner — guild-scoped module settings), and **regular** (status and the commands available to them, filtered with the same rules as `/help`).

The dashboard **Commands** tab lists every slash command once, with per-server enable/disable toggles and per-command channel/role/mod-only overrides. It does **not** execute commands: no web surface runs a command or posts to Discord. The JSON catalog (`GET /api/commands`) exposes each command's slash-option schema — subcommand groups, typed options and their choices — for external tools that want to build their own argument forms.

### Terms of Service and Privacy Policy

The login card links two **public** documents (no OAuth required): `/tos` and `/policy`. They are rendered from `legal/terms.md` and `legal/privacy.md` in the bot directory as GitHub-flavoured Markdown (headings, lists, tables, links, code, blockquotes; raw HTML is omitted so a document can never inject markup). The files are seeded with starter text on first request when missing and are read per request, so editing them takes effect immediately — no restart, no rebuild.

```bash
$EDITOR legal/terms.md legal/privacy.md
```

The old `tos_url` / `privacy_url` config keys are gone. `/info` links to these dashboard pages by deriving the base from `dashboard.public_url` when set, otherwise from the Discord application's Dev Portal Terms/Privacy URLs.

### Welcome messages

Each server has its own join and leave messages on **Server → Welcome** (`/g/<id>/welcome`, staff + guild managers). Configure independently:

- **Channel** per event, an **enabled** toggle, and an optional **auto-delete** delay.
- A plain **message** plus an optional **embed** (color, author, title, description, up to 25 fields with inline/reorder, image, thumbnail, footer/icon, timestamp).
- Variables: `{mention}`, `{user}`, `{user(proper)}`, `{user(id)}`, `{username}`, `{nickname}`, `{user(avatar)}`, `{user(created)}`, `{user(joined)}`, `{server}`, `{server(id)}`, `{server(members)}`, `{server(icon)}`, `{ord:{server(members)}}`, `{random: a, b, c}`.
- **Save** validates Discord's limits; **Send test** saves and posts a sample (with you as the joining/leaving member) so you can see the result in the channel.

Messages only mention the affected member — `@everyone`/`@here`/roles in a template never ping. Config lives in `modules/welcome/` (gitignored) as per-server YAML.

### Moderation

Per-server moderation lives on **Server → Moderation** (`/g/<id>/moderation`, staff + guild managers). Enable it per server, then:

- **Commands:** `/ban`, `/unban`, `/kick`, `/timeout`, `/warn`, `/warnings`, `/unwarn`. Role hierarchy is enforced before every punishment (the target must be below both you and the bot; the server owner, yourself and the bot are refused). Bans can delete up to 7 days of recent messages.
- **Audit log:** every action becomes a numbered case with target, moderator, reason and timestamp. Choose an audit channel **or thread**; the dashboard shows the recent 100 cases with type/user filters, and warning cases can be removed (the record stays with a `Removed` status).
- **Warn notifications:** post the warned member, moderator, reason, case number and **total active warnings** to the warn channel/thread (empty = fall back to the audit channel). When both point at the same channel, one embed covers both.
- **Escalation rules:** exact-threshold actions — for example, at 2 active warnings timeout 60 minutes, at 4 warnings ban. Automated actions run through the same hierarchy and bot-permission checks and are recorded as automated cases.
- **Warnings expire** after the configured number of days (0 = never).

Config and cases live in `modules/moderation/` (gitignored); cases are per-server JSON with atomic writes, and the newest 20,000 are kept per server.

### Reaction roles

Server → Reaction Roles (`/g/<id>/reactionroles`, staff + guild managers). Panels are embeds posted by the bot; each mapping binds one reaction emoji to one role.

- **Unicode emojis** (paste 👍) and **custom server emojis** (`name:id`, or pick one from the server emoji list) are supported. Custom emojis match by ID, so renaming one does not break the panel.
- Reacting grants the role; removing the reaction removes it when the panel's **Remove role when the reaction is removed** option is on.
- Updating a panel edits the existing message and syncs the bot's reactions; removed mappings have their bot reaction removed (members' own reactions are untouched). Changing the channel deletes the old message and posts a new one.
- The bot needs **Manage Roles** and a highest role above every assigned role; posting fails with a clear error otherwise. Managed/integration roles and `@everyone` are excluded.
- Multiple panels per server; deleting a panel removes its message too.

Panels live in `modules/reactionroles/` (gitignored).

### Dashboard audit

The dashboard keeps a 30-day activity log at `logs/dashboard-audit.jsonl` (mode 0600) covering:

- **Page visits** — every HTML page, including the public `/tos` and `/policy`; anonymous visitors are recorded with their IP.
- **Logins** — success/failure, user ID/name, level, IP and the failure reason.
- **Logouts** — user, level and IP.
- **Mutations** — every authenticated write (settings, module config, panels, backups, restart/shutdown, etc.) with user, level, IP, the method/path, a short description and the HTTP result.

The **Audit** page (`/audit`, owner + elevated) shows the newest 1,000 entries with event and user filters. Forwarded IP headers (`X-Forwarded-For` / `X-Real-IP`) are trusted only when the request arrives from a loopback/private peer (a local reverse proxy or tunnel); otherwise the direct peer address is stored. Static assets and JSON API reads are not page-logged.

### Connecting an MCP client

The bot ships a built-in **MCP (Model Context Protocol)** server, mounted at `/mcp` on the dashboard listener (it follows `dashboard.listen` — default `http://127.0.0.1:8080`). Register it with:

```bash
claude mcp add -t http misfit http://127.0.0.1:8080/mcp --header "Authorization: Bearer <token from config.yml mcp.token>"
```

The bearer token is **auto-generated on first start** and saved to `config.yml` (`mcp.token`) — read it there, or replace it in that file (the dashboard's core settings API accepts `mcp_token` too). The endpoint exposes 13 tools covering bot status, commands, logs, config, message sending, and command execution. It grants **full owner-level access** (the token *is* the owner identity, and execution results are never posted to Discord), so treat the token as a secret and keep the endpoint loopback-only or behind a reverse proxy.

## Project Structure

```
misfit-bot/
├── cmd/bot/               # Entry point — Discord connection, dispatch, lifecycle
├── commands/              # Command types + 5 core slash commands
├── config/                # YAML config load/save/validate
├── embed/                 # Discord embed helpers
├── logger/                # Async JSON logging (stdout + file)
├── internal/
│   ├── dashboard/         # Web dashboard — compiled-in core subsystem
│   ├── mcpserver/         # Built-in MCP server (mounted at /mcp)
│   ├── builtin/           # Compiled-in feature modules: cleanup, tickets, imagefilter, welcome, moderation, reactionroles, leveling
│   ├── logutil/           # Shared log-file helpers
│   └── util/              # Small shared helpers
├── modules/               # Module loaders + Lua/Python module folders
│   ├── Go/                # data homes for compiled-in modules (gitignored state; dashboard pinned here)
│   ├── Lua/               # Lua modules (modules/Lua/<name>/<name>.lua)
│   ├── Python/            # Python modules (modules/Python/<name>/main.py)
│   ├── voice.go           # VoiceManager API for modules
│   └── lua_loader.go …    # Loader infrastructure (lua/python bridges, ipc)
├── onboarding/            # First-run setup wizard
├── permissions/           # Three-tier permission system
├── ratelimit/             # Per-user rate limiting
├── legal/                 # Editable Terms of Service + Privacy Policy markdown (/tos, /policy)
├── updater/               # GitHub self-updater + notifications
├── sdk/python/misfit/     # Python module SDK
├── examples/              # Sample Lua + Python modules
├── docs/                  # Supplemental documentation
├── assets/                # Banner + static assets
├── install.sh             # Multi-distro install script
├── shell.nix              # Nix dev shell
└── MODULE_GUIDE.md        # Module authoring guide
```

## Development

```bash
go build -ldflags "-X main.Version=$(./scripts/version.sh)" -o bot ./cmd/bot/           # build the single binary (dashboard + feature modules included)
go test ./...                                                  # run all tests
go vet ./...                                                   # static analysis
```

## Contributing

This is a personal project built for the Misfit's Tavern Discord server; pull requests from self-deployed instances or server-specific modifications will not be merged. Bug reports are welcome if they reproduce on a clean upstream setup. See [CONTRIBUTING.md](CONTRIBUTING.md) for details.

## License

[MIT](LICENSE)
