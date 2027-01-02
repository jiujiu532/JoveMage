<p align="center">
  <img src="frontend/public/logo.svg?v=1.0.0" width="96" alt="JoveMage logo">
</p>

<h1 align="center">JoveMage</h1>

<p align="center">
  Pure-Go single-process multi-channel AI image generation gateway & React 19 admin console
</p>

<p align="center">
  <a href="https://github.com/jiujiu532/JoveMage/stargazers"><img src="https://img.shields.io/github/stars/jiujiu532/JoveMage?style=flat-square&logo=github" alt="GitHub stars"></a>
  <a href="VERSION"><img src="https://img.shields.io/badge/version-v1.0.0-2563eb?style=flat-square" alt="Version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-f97316?style=flat-square" alt="License"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.24-00add8?style=flat-square&logo=go&logoColor=white" alt="Go"></a>
  <a href="https://react.dev/"><img src="https://img.shields.io/badge/React-19-149eca?style=flat-square&logo=react&logoColor=white" alt="React"></a>
  <a href="https://github.com/jiujiu532/JoveMage/pkgs/container/jovemage"><img src="https://img.shields.io/badge/GHCR-jiujiu532%2Fjovemage-black?style=flat-square&logo=docker&logoColor=white" alt="GHCR"></a>
</p>

<p align="center">
  <a href="README.md">中文</a> ·
  <a href="README.en.md">English</a> ·
  <a href="https://github.com/jiujiu532/JoveMage/releases">Releases</a>
</p>

---

**JoveMage** is a self-hosted **pure-Go single-process multi-channel image generation gateway and React 19 (DawmUI v4.4) operations console**:

- **Zero Python Runtime**: One static Go binary serves the OpenAI-compatible `/v1` image endpoints, existing-account pool governance, proxy routing, risk cooldowns, and the compiled React 19 console (legacy `web-vue/` remains available as a same-binary rollback UI until retirement).
- **3 Channels, 4 Execution Lines (17 default image models)**:
  - **ChatGPT (`web` + `codex` lines)**: Exposes 1 hot-configurable unified image model name (default `gpt-image-2.6`), automatically inspects each account's JWT `client_id` to identify Web / Codex accounts, and routes requests according to optional per-key `allowed_routes` (Auto / Web-only / Codex-only); supports text-to-image, multi-reference image editing with local PNG alpha mask compositing, per-account daily soft limit, one-click cooldown clearing, singleflight OAuth refresh, and remote quota probing.
  - **Vivify**: 8 `vivify-*` models for text-to-image, session refresh, and credits probing.
  - **igly**: 8 `igly-*` models for synchronous/queued text-to-image and credits probing.
- **Single-Admin Session + Multiple Scoped API Keys**:
  - Admin console protected by `HttpOnly` session cookies, RFC 6454 origin checks, `X-CSRF-Token`, and PBKDF2-HMAC-SHA256 password hashing.
  - Independent roleless application API keys (`Authorization: Bearer <key>`) with per-channel (`allowed_channels`) and ChatGPT route (`allowed_routes`) scoping, enable/disable toggle, one-time plaintext reveal, instant rotation, isolated usage accounting, and ownership-gated `/images/*` access.
- **Strict Egress, Idempotent Accounting & Ops Recovery**:
  - Mandatory proxy enforcement: requests bound to a proxy or proxy group fail closed (`503`) if the proxy is unavailable and never silently fall back to a direct connection.
  - Five-category upstream risk classification with dual-track dynamic cooldowns (upload cooldown, image generation cooldown, explicit rejection, and manual verification pause with one-click cooldown clearing) plus `pending_verification` post-submit disconnect protection. Startup and an in-process bounded recovery worker prioritize already-saved gallery results and perform read-only original-task polling for accepted Vivify tasks and igly queued jobs (zero resubmission, zero missing-image backfill, zero account switching, zero proxy downgrade), while keeping `resolution_token`-guarded manual verdicts (`confirm_failed` / `allow_retry`) as a safe fallback.

> **Container image**: `ghcr.io/jiujiu532/jovemage` (`linux/amd64`, `linux/arm64`)<br>
> **Current version**: `v1.0.0`

## Channel & Capability Matrix

| Channel / Execution Line | Text-to-Image (`/v1/images/generations`) | Image Editing (`/v1/images/edits`) | Quota Probe | Auth Refresh |
|---|:---:|:---:|:---:|:---:|
| **ChatGPT Web** (default `gpt-image-2.6`, hot-configurable) | ✅ | ✅ | ✅ | ✅ |
| **ChatGPT Codex** (default `gpt-image-2.6`, hot-configurable; auto / `allowed_routes` routing) | ✅ | ✅ | ✅ | ✅ |
| **Vivify** (`vivify-*`, 8 models) | ✅ | — | ✅ | ✅ |
| **igly** (`igly-*`, 8 models) | ✅ | — | ✅ | — |

## Public HTTP Endpoints

### Business Endpoints (`Authorization: Bearer <api_key>`)

| Endpoint | Purpose |
|---|---|
| `GET /v1/models` | Lists wired image models authorized for the caller's API key |
| `POST /v1/images/generations` | OpenAI-compatible text-to-image (`url` or `b64_json`) |
| `POST /v1/images/edits` | OpenAI-compatible reference-image generation & mask editing (`multipart/form-data` or JSON Base64) |

### Health Check

| Endpoint | Purpose |
|---|---|
| `GET /health`, `HEAD /health` | Minimal readiness probe: `200 {"status":"ok"}` or `503 {"status":"unavailable"}` with zero internal detail leakage |

## Quick Start

> **Fresh Install Only**: This release targets fresh data directories and fresh empty databases (SQLite by default with zero external services; MySQL and PostgreSQL are first-class production options). Legacy Python and legacy pure-Go JSON business files/archives are not migrated; startup fails closed without mutating existing files if legacy markers, unknown non-empty directories, or non-empty foreign databases are detected.

> **First-Launch Setup & Persistence Notes**:
> - When launched without a pre-configured admin password, open the root URL to complete single-page web setup (default SQLite only asks for the admin password twice; for MySQL/PostgreSQL, pre-create an empty database or dedicated empty schema). Setup closes immediately upon completion without restarting.
> - **Public Exposure Warning**: If an uninitialized instance is exposed directly to the public internet, the first submitter claims admin access. Complete setup on a private network or pre-seed `JOVEMAGE_ADMIN_PASSWORD` for unattended auto-initialization.
> - **Persistent Directories**: Persist both `./config` and `./data` (even when using an external database, `./data` stores the instance identity marker so missing config cannot silently reopen setup).

### Option 1: Lifecycle Script (Linux + Docker)

```bash
bash <(curl -sL https://raw.githubusercontent.com/jiujiu532/JoveMage/main/install.sh)
```

### Option 2: Docker Compose (Web Setup or Unattended Env)

> **Config Directory Mount**: By default Docker Compose mounts `./config:/app/config` with `CHATGPT2API_CONFIG=/app/config/config.json` so `config.json` and same-directory temp files stay on the same filesystem, preserving atomic `rename` writes instead of hitting Linux single-file bind-mount `EBUSY`/`EXDEV` fallbacks.

```bash
mkdir -p /opt/jovemage/config /opt/jovemage/data && cd /opt/jovemage
curl -fsSLO https://raw.githubusercontent.com/jiujiu532/JoveMage/main/docker-compose.yml

# Start and complete single-page setup in your browser (SQLite default, optional MySQL/PostgreSQL):
docker compose up -d

# Or auto-initialize unattended via environment variables (recommended for public deployments):
# JOVEMAGE_ADMIN_PASSWORD="replace-with-a-strong-admin-password" docker compose up -d
```

Sign in to the admin console after setup completes, create scoped application API keys on the top-level **API Keys** (`/keys`) page, and configure global IPv4/IPv6/CIDR allow/deny lists and trusted reverse proxies under **System Settings → Access Control** (`/settings/security`).

### Option 3: Local Source Build & Development

Requirements: **Go 1.24+**, **Node.js 22.12+ (24.x recommended)**, and **pnpm 12.28+**. Pure Go (`CGO_ENABLED=0`), no Python installation required.

```bash
# 1. Build default React 19 frontend assets (vite.config.ts sets emptyOutDir: false; clear ./dist before rebuilding)
cd frontend
pnpm install --frozen-lockfile
rm -rf ./dist
pnpm run build --base / --outDir ./dist
pnpm run build:check-isolation ./dist --expect-mode=real
cd ..

# 2. Build and run the Go single-process gateway (defaults to 127.0.0.1:8000; auto-detects web_dist then frontend/dist)
go build -o jovemage ./cmd/jovemage
# Interactive first-launch setup at http://127.0.0.1:8000:
./jovemage -config ./config.json -data-dir ./data -web-root ./frontend/dist
# Or unattended auto-init (optional STORAGE_BACKEND=sqlite|mysql|postgres & STORAGE_DSN):
# export JOVEMAGE_ADMIN_PASSWORD="local-dev-admin-password"
# ./jovemage -config ./config.json -data-dir ./data -web-root ./frontend/dist

# Same-binary UI rollback to legacy Vue 3 console if needed:
# ./jovemage -config ./config.json -data-dir ./data -web-root ./web-vue/dist

# Frontend dev server (:5173 proxied to localhost:8000)
cd frontend && pnpm run dev
```

### Verification Commands

The [Test workflow](.github/workflows/test.yml) runs on pushes to `dev`, `feat/**`, `fix/**`, and `refactor/**`, and supports manual dispatch. `checks` runs Go tests, strict contracts, race detection, legacy Vue rollback package checks, and cross-platform builds. `frontend` validates React 19 OpenAPI contract parity, typecheck, lint, unit/contract tests, and dual-base isolation builds. `integration` runs SQLite, MySQL, PostgreSQL, three storage modes, and nine restore directions sequentially on a disposable Linux runner. It does not publish images or need production credentials.

> Live fixtures drop tables. Only use isolated empty databases, never development or production databases. Loopback measurements are specific to the runner, simulated images and rate limits. Default and test-only budgets are reported separately; a green workflow does not certify production throughput of 10,000 RPM.

```bash
# Windows/Linux smoke checks with temporary SQLite and local mocks
node --test .github/scripts/p7.test.mjs
node .github/scripts/p7.mjs smoke

go test -count=1 ./cmd/... ./internal/...
go vet ./cmd/... ./internal/...

cd frontend
pnpm run api:check
pnpm run typecheck
pnpm run lint
pnpm run test
rm -rf ./dist
pnpm run build --base / --outDir ./dist
pnpm run build:check-isolation ./dist --expect-mode=real
```

## Configuration & Backups

See [config.example.yaml](config.example.yaml) and [.env.example](.env.example) for full reference.

- **Three-Database Business Persistence (Schema v6)**: All business domains (accounts, account groups, scoped API keys, dual-layer global + per-key IP/CIDR allow/deny lists & trusted proxies, image execution with recovery checkpoints & anti-dedup ledger, channel usage, gallery index/tags, persistent WebDAV sync jobs, and bounded async batched call logs) plus 4 instance-local console side tables (admin operation/audit headers, frozen batch target items, bounded operation events, and external `/v1` call records with `console_generation` restore isolation) run on SQLite, MySQL, or PostgreSQL using short transactions that never hold DB connections across upstream generation, original-task polling, or disk I/O.
- **Ops Tracing, Unified Call Logs, Task Audit & Bounded Auto-Recovery**: Overview summarizes full-pool effective account states via `/api/accounts/summary` (no 1,000-account cap, matching `/api/accounts?status_mode=effective`) with direct drill-down links; **Call Logs** (`/logs`, with one-hop compatibility mapping from legacy `/logs/tasks`) unifies external `/v1` stage traces, generation/billing settlement, per-image storage replica states, and on-demand private media preview/download, while **Task Logs** (`/task-logs`) tracks parallel admin batch jobs and single-action admin audits. An in-process bounded `ImageRecoveryWorker` prioritizes saved gallery results and performs read-only original-task polling for accepted Vivify / igly queued jobs (zero resubmission, zero backfill, zero account switching, mandatory proxy preserved), while manual verdicts require explicit `action` + `resolution_token` CAS protection.
- **Private Image Storage, Multi-Node WebDAV & Independent Retention**: Supports `local` (default), `webdav`, and `both` storage modes via the top-level **Storage** workspace (`/storage`, `/storage/sync`, `/storage/maintenance`; legacy `/settings/storage` redirects automatically) with pure-Go stdlib WebDAV support and multiple named storage nodes (single default write node; mode switches only affect new images, historical remote images remain readable from their originally bound nodes without bulk download, historical local images can be batch-synced on demand, and referenced nodes are protected from deletion or URL/root-path mutation). Upload failures in `webdav` mode atomically stage originals in private staging for immediate delivery while a persistent DB worker verifies integrity via streaming SHA-256 and cleans up staging only after verified remote switch. Local originals (15 days), WebDAV remote originals (permanent by default, counted from write-once `first_verified_at_s`, auto-cleanup disabled by default), and auth-gated local thumbnail cache (`/image-thumbnails/*`, 15 days) follow independent retention policies without ever exposing WebDAV URLs or credentials.
- **React 19 History Routing, Shareable Filter Deep Links & Proxy Compatibility**: The console uses TanStack Router History mode mounted at root `/` by default across 5 navigation groups and 13 primary pages (Monitor: `/`, `/monitor`; Resources: `/accounts`, `/keys`, `/proxy`; Images: `/gallery`, `/storage`; Ops: `/logs`, `/task-logs`, `/debug`; System: `/settings` with 7 `/settings/*` sub-routes, `/backups`, `/docs`), preserving one-time migration for legacy `/#/...` bookmarks and legacy routes (`/logs/tasks`, `/settings/storage`, `/settings/backup`) plus URL-synced filters/pagination without placing credentials, free-text search, `task_id`, or `resolution_token` in URLs. Direct access and root reverse proxies work out of the box; for subpath mounts (e.g. `/jovemage/`), build the frontend with a matching base (`pnpm run build --base /jovemage/ --outDir <empty-dir>`), strip the prefix once at the reverse proxy while preserving `Host`/`Origin`/HTTPS headers, rewrite `/index.html` 301 redirects and session cookie paths consistently, and never fall back `/v1/*`, `/api/*`, `/auth/*`, `/images/*`, `/image-thumbnails/*`, or missing static assets to SPA HTML.
- **Cross-DB Logical Backup & Recovery (`jovemage-v3`)**: Built into the top-level **Backups** workspace (`/backups`; legacy `/settings/backup` redirects automatically) with zero external dump tools required, archiving the 12 core business tables (excluding the 4 instance-local console side tables) across all 3×3 SQLite/MySQL/PostgreSQL restore directions for the same JoveMage version, with optional local original images toggle (including unique pending staging copies without downloading remote-only WebDAV objects), optional independent passphrase streaming encryption (`age`), preflight inspection, blank-instance import, and in-place overwrite recovery with maintenance mode, worker/admin-job pausing, pre-restore safety snapshots, automatic upstream-poll disabling on external imports, preserved node bindings & `first_verified_at_s`, anti-double-billing dedup retention, maintenance-epoch & console-generation isolation, and automatic rollback.

## Disclaimer

This project is provided solely for personal learning and non-commercial gateway architecture research. Users are responsible for complying with all applicable laws and upstream Terms of Service.

---

<p align="center">MIT License · Pure Go + React 19</p>
