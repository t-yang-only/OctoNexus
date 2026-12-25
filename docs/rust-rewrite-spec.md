# OctoNexus Rust Rewrite Specification (Contract Freeze)

- Status: Phase 0 frozen
- Branch: `feat/rust-rewrite`
- Go baseline (read-only oracle): current `main` @ `9f4a03e` (kept untouched until acceptance)
- Target crate: `rust-backend/` (package `octonexus`, binary `octonexus`)
- Staging target: `HK4H8G` (`beta.yangonly.com`), `/opt/octonexus-beta/`, `octonexus-beta.service`, data `/var/lib/octonexus-beta/`, HTTP `127.0.0.1:18088`, sing-box `127.0.0.1:10808`
- Production (`api.yangonly.com`, `octopus-api.service`, `127.0.0.1:8080`) is **never touched**.

This document is the architecture contract. Item-by-item parity is tracked in
`docs/parity-checklist.md`. Either document may only be changed together with a
matching update to the other and a note in the commit message.

---

## 1. Hard Constraints (from task brief)

| # | Constraint | Enforcement |
|---|---|---|
| R1 | Zero production impact | Only `/opt/octonexus-beta/`, `/var/lib/octonexus-beta/`, `octonexus-beta.service`, port `18088`, upstream `beta.yangonly.com`. No writes to `/opt/octopus-api`, `octopus-api.service`, `127.0.0.1:8080`, prod DB. |
| R2 | Native Linux deployment only | Static/dynamic binary + systemd unit. No Docker/Compose/containers. |
| R3 | Public repo hygiene | No secrets, `.env`, subscription URLs, DB credentials, SSH keys, or real test keys in git or test fixtures. Tests use synthetic values only. |
| R4 | No fake passes | No `unwrap()`/`expect()` on request-handling paths (`#![deny(clippy::unwrap_used, clippy::expect_used)]` in `src/`; tests may use them). No deleting/mocking-away real-chain tests. Each Gate must pass before next phase. |
| R5 | Go baseline retained | `internal/`, `cmd/`, `main.go` stay in the tree read-only until all Gates pass. Frontend `web/` is reused as-is; only `static/out` is rebuilt/embedded. |

---

## 2. Stack Decision Matrix

| Concern | Crate / approach | Notes |
|---|---|---|
| Runtime | `tokio` 1.x (full features needed: rt-multi-thread, macros, net, fs, process, signal, time, sync) | |
| Web | `axum` 0.8 + `tower-http` (cors, compression, limit, request-id) | Route groups via `Router::nest` / `merge`; middleware via `route_layer`/`layer`. |
| Upstream HTTP | `reqwest` with **`rustls-tls`** (no native-tls), `http2`, `stream`, `socks`, `json`, `multipart` features | `Client::builder().timeout(Duration::ZERO)` so SSE is never cut; per-round timeout enforced via `tokio::time::timeout` + cancel. |
| DB | `sqlx` 0.8 (`runtime-tokio`, `sqlite`, `mysql`, `postgres`, `chrono`, `json`) | Runtime queries (`sqlx::query` / `query_as`) for portability; migrations are SQL strings applied idempotently. |
| Password hash | `bcrypt` crate | Must verify existing `$2a$`/`$2b$` bcrypt hashes created by Go (`golang.org/x/crypto/bcrypt`). Default cost 10. |
| JWT | `jsonwebtoken` crate (HS256) | Claims `iat`, `nbf`, `exp`, `iss="octopus"`. Cookie `auth` (HttpOnly=false to match Go `SetCookie("auth", token, maxAge, "/", "", false, false)` — path `/`, no Secure, no HttpOnly). |
| Regex | `fancy-regex` (backtracking, ECMAScript-ish) for `match_regex`/`model_filter` | Go uses `regexp2` ECMAScript mode. `fancy-regex` supports look-around/backrefs; document any unsupported corner. |
| Static embed | `rust-embed` 8 (`RustEmbed` on `../static/out`) with `compression` feature or manual `.gz` lookup | Match Go's behavior: serve `name.gz` when client accepts gzip with `Content-Encoding: gzip`; else raw; `Cache-Control: public,max-age=31536000,immutable` for `/assets/*`, else `no-cache`; `Vary: Accept-Encoding` when gz path used. SPA fallback: non-`/api`, non-static path → `index.html`. |
| Logging | `tracing` + `tracing-subscriber` (env-filter, fmt) to stdout | `RUST_LOG`/config level; never log secrets (subscription URLs, singbox password, jwt secret, channel keys). |
| Time | `chrono` + `chrono-tz` | `TZ=Asia/Shanghai` in systemd; Go uses `time.Local` for schedule & day buckets. |
| YAML | `serde_yaml` or `serde_yml` for Clash subscription YAML | Base64 decode fallback (`base64` crate). |
| Crypto random | `rand` 0.8/0.9 | API key `sk-octopus-` + 48 chars from `[0-9a-zA-Z]`. |
| CLI | `clap` 4 (derive) | Subcommands `start [--config]`, `passwd <password>`, `version`. Config default `./data/config.json`, env prefix `OCTOPUS_` with `.`→`_`. |
| Rate/semaphore | `tokio::sync::Semaphore`, `Notify`, `RwLock`, `Mutex` | Key concurrency limiter per channel_key id. |

`Cargo.toml` profile: `[profile.release] lto = "thin"`, `codegen-units = 1`, `strip = "symbols"`, `panic = "abort"` (no unwind needed; panic hook logs). For musl builds add target `x86_64-unknown-linux-musl` on server or local if toolchain available.

---

## 3. Module Layout (`rust-backend/`)

```
rust-backend/
├── Cargo.toml
├── build.rs                      # optional: none (rust-embed reads ../static/out at compile time)
├── src/
│   ├── main.rs                   # clap CLI, tracing init, global state, graceful shutdown
│   ├── config.rs                 # Config { server{host,port}, log{level}, database{type,path} }, env OCTOPUS_*
│   ├── error.rs                  # AppError (status, code, message, params), IntoResponse, protocol error envelopes
│   ├── resp.rs                   # ResponseStruct {code,message,data} + app_error envelope {code,error_code,message,params}
│   ├── db/
│   │   ├── mod.rs                # Pool enum (Sqlite/MySql/Postgres), PRAGMAs, connect
│   │   ├── migrate.rs            # MigrationRecord(version,status), before/after auto-migrate, idempotent SQL migrations 003..029
│   │   ├── schema.rs             # CREATE TABLE IF NOT EXISTS / column backfills matching GORM AutoMigrate output
│   │   └── models.rs             # sqlx row structs for all 27 tables (+ TextBody, time helpers)
│   ├── state.rs                  # AppState: db pool, caches (settings, channels, groups, api keys, llm, stats, request logs), relay state, proxy manager, task registry
│   ├── cache.rs                  # RwLock caches + dirty sets; InitCache(), SaveCache()
│   ├── settings.rs               # SettingKey enum, DefaultSettings(), Validate(), get/set string/int/bool
│   ├── auth.rs                   # JWT secret (env OCTOPUS_AUTH_JWT_SECRET > settings.jwt_secret > generate), Generate/Verify, bcrypt verify/hash, API key generation
│   ├── middleware/
│   │   ├── auth.rs               # Auth (cookie auth) + APIKeyAuth (x-api-key or Bearer, enabled/expiry/max_cost)
│   │   ├── cors.rs               # dynamic allow-origin from settings.cors_allow_origins
│   │   └── require_json.rs       # 415 unless Content-Type contains application/json (skip GET/DELETE/OPTIONS)
│   ├── static_files.rs           # rust-embed handler + SPA fallback
│   ├── routes/
│   │   ├── mod.rs                # builds full Router with all route groups + middleware order
│   │   ├── user.rs  apikey.rs  channel.rs  group.rs  model.rs  setting.rs
│   │   ├── stats.rs  log.rs  monitor.rs  proxy.rs  update.rs
│   │   ├── site.rs  site_channel.rs
│   │   └── relay.rs              # /v1/* API-key auth group
│   ├── handlers/                 # one module per route file, DTOs + logic (mirrors Go handlers)
│   ├── op/
│   │   ├── channel.rs group.rs group_nested.rs group_auto_group.rs route_policy.rs
│   │   ├── apikey.rs llm.rs stats.rs stats_monitor.rs requestlog.rs requestlog_monitor.rs
│   │   ├── backup.rs backup_legacy.rs channel_balance.rs channel_probe.rs
│   │   ├── site.rs site_channel.rs site_import.rs
│   │   └── proxy_pool.rs
│   ├── relay/
│   │   ├── mod.rs                # Forward + ForwardImage handlers; /v1/responses GET WS
│   │   ├── state.rs              # RequestState registry, SSE watchers, Interrupt/CancelRequest, bodies
│   │   ├── route.rs              # RouteState (active item, cooldown, affinity, probe, load balance)
│   │   ├── key_concurrency.rs    # per-key semaphore limiter with Notify
│   │   ├── protocol.rs           # protocol candidates, passthrough/converted pipeline, video placeholder restore
│   │   ├── upstream.rs           # reqwest send, SSE frame parser, conversion middleware
│   │   ├── reasoning.rs          # extractEffectiveReasoningEffort
│   │   ├── client_info.rs        # ClientInfo IP/type/User-Agent classifier
│   │   ├── log_capture.rs        # header redaction, effective URL sanitization, upstream capture
│   │   ├── responses_replay.rs   # previous_response_id replay store (TTL 1h)
│   │   ├── image.rs              # images endpoints + bodycache replay + multipart model rewrite + usage scan
│   │   ├── bodycache.rs          # 16MB RAM / 256MB spill / env configurable
│   │   └── ws.rs                 # /v1/responses WebSocket client & upstream WS (auto/off)
│   ├── transformer/              # protocol conversion between OpenAI Chat / Responses / Anthropic Messages
│   │   ├── mod.rs                # Inbound/Outbound traits, error envelope builders per protocol
│   │   ├── openai_chat.rs  openai_responses.rs  anthropic.rs
│   │   └── stream.rs             # SSE event accumulate/aggregate to response + usage
│   ├── proxyengine/
│   │   ├── mod.rs                # types: ProxyGroup, ConfigOptions, GeneratedConfig, EngineStatus, ApplyResult, RuntimeSnapshot
│   │   ├── clash_parser.rs       # FetchSubscription, UserInfo parser, ParseClashSubscription, node converters, region classifier
│   │   ├── config_gen.rs         # GenerateSingboxConfig, DeriveURLTestGroups, auth_user scheme
│   │   ├── manager.rs            # binary resolve, version probe, sing-box check, start/stop/sighup/restart, supervisor
│   │   ├── proc.rs               # #[cfg(unix)] setsid/Pdeathsig/killpg; #[cfg(windows)] kill
│   │   ├── resolver.rs           # ResolveEffectiveProxy, BuildSinglePortProxyURL
│   │   └── tester.rs             # TestExitThroughSinglePort + 3 fallback endpoints, semaphore 4
│   ├── sitesync/
│   │   ├── mod.rs  core.rs  detect.rs  http.rs  sync.rs  sync_fetch.rs
│   │   ├── project.rs  create_key.rs  balance.rs  route_probe.rs  model_fetch.rs
│   │   ├── sub2api_auth.rs  anyrouter.rs  agentrouter.rs  suspend.rs
│   │   └── sanitize.rs  errors.rs  schedule.rs
│   ├── task.rs                   # task registry with dynamic intervals: price_update, stats_save, log_cleanup, proxy_subscription_refresh, site_sync, site_checkin + backfills
│   ├── rhttp.rs                  # direct client, system proxy client, LRU pooled custom proxy clients (cap 128), ResetLocalProxyPort
│   └── price.rs                  # static preset map (from internal/price/presets.go) + models.dev updater + GetLLMPrice matching
└── tests/
    ├── parity/                   # golden JSON snapshots compared against Go binary output on fixtures
    ├── db_snapshot.rs            # real DB snapshot CRUD (env-var gated path; skips if absent)
    └── mock_upstream.rs          # local axum mock: JSON, SSE chunks, mid-stream drop, 5xx retry, multipart
```

---

## 4. Configuration & Startup Contract

### 4.1 Config file (`data/config.json` or `--config`)
Same shape as Go:
```json
{ "server": {"host":"0.0.0.0","port":8080}, "log": {"level":"info"}, "database": {"type":"sqlite","path":"data/data.db"} }
```
- Defaults: host `0.0.0.0`, port `8080`, db type `sqlite`, path `data/data.db`, log level `info`.
- Env override: prefix `OCTOPUS_`, keys with `.` → `_`, e.g. `OCTOPUS_SERVER_PORT`, `OCTOPUS_DATABASE_PATH`. `OCTOPUS_AUTH_JWT_SECRET` is read directly by auth.
- Missing file: create `data/config.json` with defaults (and `data/` dir), log info, continue.
- Database types: `sqlite` (default), `mysql` (DSN `user:pass@tcp(host:port)/db?params`, append `charset=utf8mb4&parseTime=True&loc=Local` if no `?`), `postgres`/`postgresql` (libpq DSN). Unsupported → fatal error.

### 4.2 SQLite PRAGMAs (every connection)
`journal_mode(WAL)`, `synchronous(NORMAL)`, `cache_size(10000)`, `busy_timeout(5000)`, `foreign_keys(ON)`, `auto_vacuum(INCREMENTAL)`, `mmap_size(268435456)`, `locking_mode(NORMAL)`.
Pool: max 100 connections, max idle 10, lifetime 1h, idle timeout 10min (sqlx pool options; SQLite write serialization via pool/semaphore or single writer connection where needed).

### 4.3 Startup order (must match Go)
1. Banner + config + log level.
2. `InitDB`: before-migrations → AutoMigrate equivalent (create missing tables/indexes, add missing columns) → after-migrations `003..029`.
3. `InitCache`: settings (insert missing defaults), channels, groups, api keys, llm, stats (total/daily/hourly/apikey from DB), monitor cache; start request-log async writer (`queue 4096`, batch 200, flush 1s).
4. `UserInit`: if no user row, create `admin`/`admin` bcrypt hash, log initial credentials.
5. `ProxyPoolInit`: ensure `singbox_auth_password` (generate 32-byte random hex/base64url-safe without `:@ ` if empty), warm node cache, `ProxyEngineSync` (warn on failure, don't block).
6. Start HTTP server (`host:port`).
7. Start task scheduler (see §9) and async backfills (`StatsSiteModelBackfill`, `StatsMonitorBackfill`).
8. Shutdown (SIGINT/SIGTERM, LIFO): stop accepting & drain HTTP/SSE (up to 25s) → `ProxyPoolStop` (SIGTERM process group, wait 3s, SIGKILL, reap) → flush request logs → save stats & site-model hourly → save monitor; `db.Close()`.

### 4.4 CLI
- `octonexus start [--config PATH]`
- `octonexus passwd <password>` (load config, init db, first user, bcrypt-hash & update, print message)
- `octonexus version` (built-at, rust version, commit, version)
Banner on start (ASCII optional, preserve version string `v0.13.13`).

### 4.5 Login Anti-Bruteforce Guard (`src/login_guard.rs`)
Protects `POST /api/v1/user/login`, `GET /api/v1/apikey/login`, and `POST /api/v1/user/change-password` with bounded in-memory failure tracking (paired with reverse-proxy/nginx rate limiting, avoiding SQLite write-amplification and schema divergence):

- **Buckets**:
  1. Per `(scope, SHA-256(normalized_account_or_key), client_ip)` with progressive exponential lockout (`base * 2^(strikes - 1)`, capped at `max_lockout`); cleared on successful auth.
  2. Aggregate per `client_ip` bucket across all three auth endpoints to stop multi-account / multi-key spraying.
- **Response**: HTTP `429 Too Many Requests` + `Retry-After` header + `{"code":429,"message":"Too many failed authentication attempts. Please try again later."}`. Active lockouts reject requests before credential verification (including valid credentials).
- **Safe client IP extraction**: `X-Real-IP` and rightmost untrusted `X-Forwarded-For` are honored **only** when the direct TCP peer matches `OCTOPUS_AUTH_TRUSTED_PROXIES` (default loopback `127.0.0.1/32,::1/128`); untrusted peers cannot spoof proxy headers.
- **Secret hygiene & bounded memory**: Raw usernames, passwords, and API keys are never stored in guard maps or logs (SHA-256 digests only). Each map is capped at `OCTOPUS_AUTH_MAX_TRACKED_ENTRIES` with expiration pruning and unlocked-first eviction.
- **Environment overrides**:
  - `OCTOPUS_AUTH_LOCKOUT_ENABLED` (default `true`)
  - `OCTOPUS_AUTH_MAX_FAILURES` (default `5`)
  - `OCTOPUS_AUTH_FAILURE_WINDOW_SECS` (default `600`)
  - `OCTOPUS_AUTH_BASE_LOCKOUT_SECS` (default `30`)
  - `OCTOPUS_AUTH_MAX_LOCKOUT_SECS` (default `900`)
  - `OCTOPUS_AUTH_IP_MAX_FAILURES` (default `20`)
  - `OCTOPUS_AUTH_IP_BASE_LOCKOUT_SECS` (default `60`)
  - `OCTOPUS_AUTH_MAX_TRACKED_ENTRIES` (default `10000`, min `16`)
  - `OCTOPUS_AUTH_TRUSTED_PROXIES` (default `127.0.0.1/32,::1/128`; `none` disables proxy header trust)

---

## 5. Database Contract

The authoritative SQLite schema is the staging dump captured in Phase 0 (27 tables + `migration_records`). Rust MUST open an existing Go-created DB unchanged (no destructive rebuild of data) and MUST write rows Go can read.

### 5.1 Table list & key semantics

| Table | PK / unique | Notable columns & JSON encoding |
|---|---|---|
| `users` | `id` PK; unique `username` | `password` bcrypt hash |
| `channels` | `id` PK; unique `name` | `enabled` bool numeric; paths with defaults; `custom_header` JSON array `[{header_key,header_value}]`; `schedule_days` JSON int array; `route_policy` JSON object (nullable pointers, omitempty); `param_override` text; `proxy` bool; `channel_proxy`; `proxy_mode`/`proxy_target`/`proxy_fallback`; `ws_mode`; `match_regex`; `auto_group` int; stats columns (`input_token`,`output_token`,`input_cost`,`output_cost`,`wait_time`,`request_success`,`request_failed`) |
| `channel_keys` | `id` PK; unique `(channel_id,name)` | `key` (secret), `enabled`, `max_concurrency` default 0, `proxy_mode` default `inherit`, `proxy_url`, `proxy_target`, `proxy_fallback` default `inherit`, stats cols |
| `channel_models` | `id` PK; unique `(channel_id,name)` | `max_context_tokens`, `max_output_tokens`, `capabilities` JSON string array, stats cols |
| `channel_grants` | `id` PK; unique `(channel_model_id,channel_key_id)` | `protocols` bitmask uint8; FK cascade to model/key |
| `groups` | `id` PK; unique `name` | `mode` manual/failover/load_balance; `active_item_id`; `relay_config` JSON (7 ints); `match_regex`; `route_policy_mode` custom/inherit |
| `group_items` | `id` PK; index `(group_id,channel_grant_id)`, index `child_group_id` | `channel_grant_id` (0 for child group), `child_group_id` nullable, `priority`; FK group_id→groups cascade |
| `llm_infos` | `name` PK | `input`,`output`,`cache_read`,`cache_write` float |
| `api_keys` | `id` PK | `name`, `api_key`, `enabled`, `expire_at` int64, `max_cost` float64, `supported_models` JSON string array |
| `settings` | `key` PK | `value` text; all defaults from §6 |
| `stats_totals` | `id` PK (always 1) | metrics |
| `stats_dailies` | `date` PK (`YYYYMMDD` local) | metrics |
| `stats_hourlies` | `hour` PK (0–23) | `date` + metrics (only today's 24 rows persisted) |
| `stats_api_keys` | `api_key_id` PK | metrics |
| `stats_group_dailies` | PK `(date, group_key)` | group_id, group_name, input/output/cached/write_cached tokens, input/output cost, wait_time, success/failed |
| `stats_key_dailies` | PK `(date, key_key)` | channel_id/name, key_id/name, tokens, costs, wait, success/failed |
| `stats_site_model_hourlies` | PK `(hour, site_account_id, group_key, model_name)` | `date` varchar(8), `last_request_at`, metrics; index `(site_account_id,hour)` |
| `request_logs` | `id` PK | see §5.2; indexes incl. `(started_at,id)`, `(status,started_at,id)`, `(channel_id,started_at,id)` |
| `sites` | `id` PK; unique `name` | `platform` varchar(32); `proxy`/`site_proxy`/`use_system_proxy` (hidden from JSON!); `global_weight`; `custom_header` JSON; `route_base_urls` JSON; `default_route_type`; `tags` JSON; `archived`, `archived_at` |
| `site_accounts` | `id` PK; index `site_id` | credential fields; `account_proxy` hidden from JSON; `platform_user_id` nullable; status enums; FKs |
| `site_tokens` | `id` PK; indexes `site_account_id`, `group_key` | `value_status` ready/masked_pending; `token` |
| `site_user_groups` | `id` PK; unique `(site_account_id,group_key)` | projection flags + model sync status fields; indexes on `projection_suspended`, `model_sync_status` |
| `site_models` | `id` PK; unique `(site_account_id,group_key,model_name)` | route_type/source/manual_override/route_raw_payload/route_updated_at/disabled; indexes route_type, disabled |
| `site_channel_bindings` | `id` PK; unique `(site_account_id,group_key)`, unique `channel_id`; index site_id | `site_user_group_id` nullable |
| `proxy_subscriptions` | `id` PK; unique `name` | `url` (secret, never returned), enabled, fetch_via_proxy, user_agent, update_interval_minutes, node_count/skipped_count, traffic/expire, last_synced_at, last_error, timestamps |
| `proxy_nodes` | `id` PK; unique `node_key`; indexes sub/region/status | `outbound_json` (secret, never returned), protocol/server/port/region, status active/missing, last_latency_ms, last_exit_ip, last_checked_at, timestamps |
| `migration_records` | `version` PK | `status` 1=success, 2=failed |

### 5.2 `request_logs` columns (exact)
`id` PK, `request_id` int, `status` text (`success|failed|canceled`), `started_at` datetime (store as RFC3339/`2006-01-02 15:04:05` text in SQLite compatible with Go GORM), `duration`,`first_token_duration`,`stream_duration`,`response_duration` (nanoseconds), `model`, `client_reasoning_effort`, `reasoning_effort`, `protocol` int (client protocol bit), `group_id`, `api_key_id`, `api_key_name`, `prompt_tokens`,`completion_tokens`,`cached_tokens`,`write_cached_tokens`, `cost` real default 0, `output_chars`, `round`, `channel_id`, `channel_name`, `key_name`, `target_channel_key` (`"<channel> · <key>"`), `target_model`, `target_protocol`, `cleared` bool default false, `error`, `request_body` TEXT, `response_body` TEXT, `effective_request_body` TEXT, `effective_request_headers` TEXT, `effective_request_url` text, `upstream_response_body` TEXT, `client_ip` text, `client_type` text, `user_agent` text.

JSON rules:
- List API (`GET /api/v1/log/list`) returns `items` WITHOUT body columns; detail API adds `request_body`,`response_body`,`effective_request_body`,`effective_request_headers`,`effective_request_url`,`upstream_response_body` (each decoded as string). `cleared` is `json:"-"` (not exposed).
- Bodies before persist: binary (`\0` or invalid UTF-8) → `<binary body omitted: N bytes>`; truncate to 512 KiB on UTF-8 boundary + `\n...(truncated)`; URL truncate 2048.
- Timestamps: Go `time.Time` JSON is RFC3339Nano. Use `chrono::DateTime<Utc>` serialized RFC3339; store local/UTC consistently (Go stores `time.Now()` with offset in SQLite text `2006-01-02 15:04:05.999999999-07:00` via glebarez driver). Rust must parse both offset-less and offset forms when reading; write RFC3339 with offset (or UTC `+00:00`).

### 5.3 Migrations
- Keep `migration_records` (version, status). On boot run before-scripts (`003,004,008,010,011,012`) then ensure schema/columns/indexes, then after-scripts (`005..007,009,013..029`) in version order, skipping `status=1`.
- Each migration must be implemented idempotently against SQLite (primary target), with MySQL/Postgres DDL branches only where required; full behavioral parity of legacy data transforms (003–012 legacy upgrades, `#361` legacy `channel_keys` rebuild, `#105` `groups.match_regex`, `024` log fidelity columns, `026` monitor tables, `029` proxy tables/columns) is reproduced, verified by migration tests built from the Go test fixtures (`011_upgrade_09x_test.go`, `013..029` tests).
- New/empty DB path: create all tables/indexes directly in final shape (equivalent to Go AutoMigrate + migrations), record migrations `3..29` as success.

---

## 6. Settings Contract

All keys in `settings` with defaults; `GET /api/v1/setting/list` returns `[{key,value}]` with `singbox_auth_password` value blanked; `jwt_secret` is NOT blanked by Go (only singbox password is) — keep identical.

| Key | Default | Validation |
|---|---|---|
| `proxy_url` | `""` | empty or URL scheme `http|https|socks5|socks5h` with host |
| `stats_save_interval` | `10` | int (minutes) |
| `model_info_update_interval` | `24` | int (hours) |
| `log_retention_days` | `7` | int 0..3650; setting triggers async cleanup |
| `jwt_secret` | `""` | any string |
| `cors_allow_origins` | `""` | `""` none, `"*"` all, else comma list matching origin or host (trailing `/` trimmed) |
| `model_filter` | `""` | ECMAScript regex |
| `route_policy_defaults` | JSON of `DefaultGroupRelayConfig()` | normalized JSON via `ParseRoutePolicyDefaults` |
| `site_sync_interval` | `12` | int > 0 (hours) |
| `site_checkin_interval` | `24` | int > 0 |
| `projected_channel_auto_group_enabled` | `0` | `0|1|2|3|true|false` |
| `stats_site_model_backfilled` | `false` | bool |
| `singbox_enabled` | `false` | bool |
| `singbox_binary_path` | `""` | no control chars |
| `singbox_listen_port` | `10808` | int 1024..65535 |
| `singbox_auth_password` | `""` | empty or no `:@ \t\r\n`; set via API rejected (`singbox_auth_password is managed automatically`) |
| `singbox_urltest_interval` | `5m` | duration 5m..60m |
| `stats_monitor_backfilled` | `false` | bool |
| `monitor_channel_status_targets` | `[]` | JSON array of `{channel_id,model_name,label}`, max 100, dedupe, label ≤ 48 chars |
| `monitor_channel_status_mode` | `auto` | `auto|manual` |
| `monitor_channel_status_dismissed` | `{}` | JSON map `<channel_id>:<model_name>`→unix ts, max 500 |

`POST /api/v1/setting/set` body `{key,value}`: validate → persist → update cache → side-effects: `model_info_update_interval`/`site_sync_interval`/`site_checkin_interval` update task interval; `log_retention_days` triggers async cleanup. Unknown key → `SettingSetString` returns `setting not found` (500).

---

## 7. HTTP API Contract

### 7.1 Envelope & error format
- Success: HTTP 200 `{"code":200,"message":"success","data":<data>}` (data omitted when null/None? Go `omitempty` on interface: `nil` omits `data`; empty slice/map still emitted if non-nil).
- Error: HTTP `<status>` `{"code":<status>,"message":"<msg>"}` (no `data`).
- AppError endpoints (resp.ErrorWithAppError): `{"code":status,"error_code":"...","message":"...","params":{...}}` — Go currently uses this only for `InvalidJSON`/`InvalidParam` helpers where handlers call them; most handlers call `resp.Error`. Check parity per handler and reproduce.
- `RequireJSON` middleware: non-GET/DELETE/OPTIONS without `Content-Type` containing `application/json` → 415 `{"code":415,"message":"Invalid JSON format"}`.

### 7.2 Route table (authoritative list in `parity-checklist.md` §2)

Groups & middleware:
- `/v1/*` relay: `APIKeyAuth` (header `x-api-key` first, else `Authorization` stripping literal `Bearer `). Errors: 401 `Authentication failed`; disabled `API key is disabled`; expired `API key has expired`; max cost `API key has reached the max cost`. Exposes `api_key_id`, `supported_models`.
- `/api/v1/user/login`: `RequireJSON`. `/api/v1/user/{change-password,change-username,status}`: Auth + RequireJSON.
- `/api/v1/apikey/{create,list,update,delete/:id}`: Auth + RequireJSON. `/api/v1/apikey/{stats,login}`: APIKeyAuth.
- `/api/v1/channel/*`: Auth + RequireJSON (balance: Auth only).
- `/api/v1/group/*`, `/api/v1/group/auto-group/*`: Auth + RequireJSON.
- `/api/v1/log/*`: Auth only.
- `/api/v1/model/*`: Auth + RequireJSON. `/v1/models`: APIKeyAuth.
- `/api/v1/monitor/*`: Auth only.
- `/api/v1/proxy/*`: Auth; per-route RequireJSON on PUT/POST JSON bodies (`engine/config`, `subscriptions` POST/PUT, `nodes/test`).
- `/api/v1/setting/*`: Auth; RequireJSON on `/set`; export/import no RequireJSON.
- `/api/v1/site/*`: Auth; GET/DELETE no RequireJSON, POST/PUT require JSON (import endpoints accept raw/multipart? check Go: they are on group without RequireJSON for GET group and with RequireJSON for POST group — mirror exactly as registered).
- `/api/v1/site-channel/*`: Auth; mutations RequireJSON.
- `/api/v1/stats/*`, `/api/v1/update/*`: Auth.
- Static: all other paths → static files / SPA fallback.

### 7.3 Auth details
- `POST /api/v1/user/login` body `{username,password,expire}`: bcrypt verify; `expire>0` → seconds; `-1` → 30 days; else 15 minutes. Sets cookie `auth=<jwt>; Path=/; Max-Age=<maxAge>` (Go uses `http.SetCookie`: Path `/`, no HttpOnly, no Secure, SameSite default unset). Response `data: "login successfully"`. Failures: 400 invalid JSON; 401 `Authentication failed`.
- JWT HS256 claims: `iat`, `nbf`, `exp`, `iss: "octopus"`. Verify signature+exp; reject alg≠HS256.
- `change-password`: verify old password; on wrong old → Go returns 500 `Database operation failed` (op returns error wrapped as resp.ErrDatabase) — mirror. `change-username`: error 500 with error message (`new username is the same as the old username`).
- API key generation: `sk-octopus-` + 48 chars `[0-9a-zA-Z]`.
- Admin cookie value may also be sent? No — APIKeyAuth reads only headers; Auth reads only cookie.

### 7.4 DTO shapes
DTO field names and `omitempty` semantics are frozen from Go model structs. Highlights (full list in checklist):
- `ChannelDetail` includes flattened `ChannelConfig` + `id`, `keys: [ChannelKeyConfig]`, `models: [string]`, `grants: [{model_name,key_name,protocols}]`, `model_meta` map (omitted when empty; present-as-`{}` on submit clears all metadata).
- `ChannelStats` includes schedule fields, `in_schedule`, `effective_enabled`, `next_schedule_change_at` (Unix ms or null), `proxy_missing` omitempty, `models: [ChannelModelStats]`, embedded metrics.
- `Group` includes `items` always array; `GroupItem` enrichment (`channel_id,channel_name,model_name,key_name,protocols,max_context_tokens?,max_output_tokens?,capabilities?,available,child_group_name?`).
- `APIKey.supported_models` always serialized as array (Go serializer json on nil slice marshals `null`; when DB null → nil → JSON `null`; preserve: null DB → `null`? Verify against Go golden; see parity note).
- `LLMInfo` flattened `{name,input,output,cache_read,cache_write}`.
- `Setting` `{key,value}`.
- `RequestState` (SSE log stream) field list in §8.4.
- Proxy DTOs in §10.5.
- Site DTOs in §11.4.

### 7.5 Backup export/import
- `GET /api/v1/setting/export?format=json|zip&include_logs=bool&include_stats=bool` (defaults false/false/json; invalid format → 400 `invalid format`).
  - JSON: `Content-Type: application/json`, `Content-Disposition: attachment; filename="octonexus-export-YYYYMMDDHHMMSS.json"`, `X-Content-Type-Options: nosniff`; body is raw `DBDump` (NOT wrapped in envelope).
  - ZIP: `application/zip`, filename `octonexus-export-<ts>.zip`; streaming; contains JSON config + `request_logs.ndjson` when `include_logs`.
- `POST /api/v1/setting/import`: raw JSON body or `multipart/form-data` field `file`. Unwraps `{code,message,data}` envelope when present (no top-level `version`/`channels`). Lowercases/trims LLM names, rejects empty/duplicates; normalizes group mode (default manual), route policy mode, relay config; validates. Incremental import with natural-key skip/overwrite; response `DBImportResult {rows_affected: {table: n}}`; then `InitCache()` and `ProxyPoolInit()`.
- `DBDump` fields: `version` (6), `exported_at`, `include_logs?`, `include_stats?`, `channels?`, `channel_keys?`, `channel_models?`, `channel_grants?`, `groups?`, `group_items?`, `llm_infos?`, `api_keys?`, `settings?`, `sites?`, `site_accounts?`, `site_tokens?`, `site_user_groups?`, `site_models?`, `site_channel_bindings?`, `proxy_subscriptions?`, `proxy_nodes?`, `stats_total?`, `stats_daily?`, `stats_hourly?`, `stats_api_key?`, `stats_site_model_hourly?`, `stats_group_daily?`, `stats_key_daily?`, `request_logs?`.

### 7.6 Update endpoints
- `GET /api/v1/update`: returns latest release info from GitHub (`t-yang-only/OctoNexus` or upstream per `internal/update/update.go` — mirror implementation).
- `GET /api/v1/update/now-version`: `data: "v0.13.13"` (string).
- `POST /api/v1/update`: performs self-update core; 500 on error.

---

## 8. Relay Engine Contract (core)

### 8.1 Endpoints & auth
- `POST /v1/chat/completions` (format OpenAI Chat, protocol bit `1<<1`)
- `POST /v1/responses` (OpenAI Responses, `1<<2`)
- `GET /v1/responses` (WebSocket Responses ingress; same API key auth; handshake upgrade; `ws_mode` auto/off)
- `POST /v1/messages` (Anthropic Messages, `1<<3`)
- `POST /v1/images/{generations,edits,variations}` (OpenAI Image, `1<<4`)
- `GET /v1/models` (API-key auth; `x-api-key` header → Anthropic list shape `{data:[{id,created_at:"2024-01-01T00:00:00Z",display_name,type:"model"}],has_more:false,first_id?,last_id?}`; otherwise OpenAI shape `{success:true,data:[{id,object:"model",created:1763395200,owned_by:"octopus"}],object:"list"}`). Models = group names filtered by `supported_models`.

### 8.2 Forward flow (text)
1. Read full request body (limit per body size protection; reject invalid JSON 400 in inbound protocol error envelope).
2. Parse `{model, stream}`. Check `supported_models` (if non-empty and not contains → reject `model not supported by this api key`).
3. `GroupGetByNameForRelay(model)` incl. nested groups resolution; missing → `model not found`.
4. Parse `reasoningEffort` with inbound transformer (`output_config.effort`, `reasoning.effort`, `reasoning_effort`, `thinking` mapping); invalid parse ignored.
5. Create `RequestState` (process-local auto-increment id), store original body, client info.
6. Responses replay: if `previous_response_id` known locally → rebuild body & drop replay field.
7. Loop (max total attempts, default 8):
   - Re-read group each iteration; if missing → count attempt, fail if limit, wait retry interval.
   - Resolve route policy (`custom` → group config; `inherit` → global defaults + channel `route_policy` override).
   - Pick group item with capacity (manual: active item first then priority overflow when key concurrency full; failover: priority skipping disabled/cooldown/capacity-full; load_balance: round-robin skipping cooldown/capacity-full). Nested child groups expand recursively.
   - No item: if capacity-blocked wait on notify without consuming attempt; else count attempt, wait retry, fail after max.
   - Load grant (`ChannelGrantGet` validates model/key enabled & exist); channel; schedule availability (if outside window record failure and pick next).
   - Rewrite `model` to channel model name; for OpenAI Chat streaming set `stream_options.include_usage=true`.
   - Build protocol candidates: passthrough if client protocol supported by grant; else declared protocols converted; then main chat protocols fallback; learned compatibility order (`protocolCompatCache` TTL 30m: incompatible protocols moved to end; working ones preferred).
   - For each candidate: start round (record channel/key/model/protocol, reset reasoning effort to client value, clear effective/upstream bodies), total attempt++, wait first response with `MemberNonStreamResponseTimeoutSeconds` / `MemberStreamFirstEventTimeoutSeconds` (cancel round ctx on timeout). Passthrough: send original body with channel param override/custom headers/URL; Converted: transform inbound→canonical→outbound protocol, including video placeholder conversion/restore.
   - Failure handling: capture upstream error body; on client cancel → mark canceled; on manual interrupt → re-pick; video input/restore errors → 400 immediately; protocol incompatibility (401/403 auth mismatch, 404 endpoint, specific messages) with next candidate & budget → record incompatible & try next candidate without member failure; else member failure → update channel/model/key stats (`wait_time`, `request_failed`), `recordRouteFailure` (cooldown when member attempts exhausted for failover; affinity reset), release slot; if total attempts reached → fail with mapped status (503 no available / 504 timeout / 502 other); wait retry interval unless cooled → re-pick.
   - Success: record protocol working, `recordRouteSuccess` (affinity etc.), copy upstream response headers, then:
     - Non-stream: cancel round, release slot, record stats (usage metrics, wait time, success), store replay turn if applicable, write status+body (set `Content-Type: application/json` if absent), mark succeeded (enqueue RequestLog).
     - Stream: set `Content-Type: text/event-stream` if absent; iterate SSE events: encode as SSE (id/event/data), write & flush each; `addOutput()`; inspect terminal events per protocol (e.g. `data: [DONE]` for OpenAI Chat, `response.completed`/`error` for Responses, `message_stop` for Anthropic); after last/end close upstream (drop reqwest stream → cancels immediately), aggregate chunks via inbound transformer to get response body + usage, record stats success/failed, mark succeeded/failed/canceled.
8. Error responses use client inbound protocol error envelope:
   - OpenAI Chat: `{"error":{"message":...,"type":"invalid_request_error|server_error|upstream_error","code":...}}` (mirror axonhub/openai transformer).
   - Responses: `{"error":{"message":...,"type":...,"code":...}}` matching `responses` transformer.
   - Anthropic: `{"type":"error","error":{"type":"invalid_request_error|api_error|...","message":...}}` — top-level `type:"error"`.
   Exact shape verified by parity golden tests against Go.

### 8.3 Protocol conversions (transformer)
Implement canonical `LlmRequest`/`LlmResponse`/`LlmUsage` equivalent to `axonhub/llm` used by project:
- OpenAI Chat ↔ OpenAI Responses ↔ Anthropic Messages for requests and non-stream responses.
- Streaming: parse upstream SSE per protocol into canonical stream events, re-encode to client protocol SSE; inspect terminal event and errors; aggregate to full response + usage (prompt/completion/cached/write-cached tokens, reasoning effort).
- Details required for parity (see Go tests as oracle): developer role normalization for OpenAI (chat→developer only for Responses; `normalizeDeveloperRole`), reasoning content (`reasoning_content` vs `reasoning` vs thinking blocks), cache token fields (`prompt_tokens_details.cached_tokens`, `cache_read_input_tokens`, `cache_creation_input_tokens`), usage `write_cached_tokens`, tool calls/tool results, multi-modal content parts including video placeholder conversion (`video.go`).
- Converted path applies channel param override before outbound transform and updates effective reasoning effort from final outbound body (`extractEffectiveReasoningEffort`: `output_config.effort`, `reasoning.effort`, `reasoning_effort`, `thinking` mapping high/medium/low) → `RequestState.setReasoningEffort`.
- `applyChannelConfig`: merge `ParamOverride` (JSON merge semantics via sjson-like deep set — `applyParamOverride` behavior: parse override JSON, set fields path-by-path? Read Go `internal/relay/channel.go` and mirror exactly), custom headers with `{client_header:<name>}` placeholder substitution from client request headers; replace `Authorization`/`x-api-key` appropriately per protocol.
- Client info classification (client_type): classify user agent/headers into (Claude Code, Codex CLI, Cursor, cURL, etc. — mirror `client_info.go` patterns); truncate User-Agent 512; IP extraction order (mirror).
- Log capture: `effective_request_headers` redacts sensitive headers (`authorization`, `x-api-key`, `api-key`, `cookie`, `proxy-authorization`, `set-cookie` etc.), URL sanitizes secret query params & userinfo, truncates 2048.
- Responses replay store: `sync.Map` keyed `apiKeyID|groupID|requestModel|responseID`, TTL 1h, size-capped, sweeper; stores request snapshot & output items; on `previous_response_id` hit rebuild prior conversation input; unknown id passed through; `previous_response_not_found` errors normalized.

### 8.4 RequestState (SSE `/api/v1/log/overview/stream`)
JSON fields (camel/snake as Go): `id`, `status` (`running|committed|success|failed|canceled`), `started_at`, `duration` (ns), `first_token_duration`, `stream_duration`, `response_duration`, `model`, `client_reasoning_effort?`, `reasoning_effort`, `protocol`, `group_id`, `api_key_name`, `client_ip?`, `client_type?`, `user_agent?`, `usage` (llm.Usage JSON shape: `prompt_tokens`, `completion_tokens`, `total_tokens`, `prompt_tokens_details{cached_tokens,...}`, `completion_tokens_details{...}` — verify against Go emitted JSON), `cost`, `output_chars`, `round`, `round_started_at`, `target_channel_key`, `target_model`, `target_protocol`, `channel_id?`, `channel_name?`, `key_id?`, `key_name?`, `sending`, `error?`.
- Registry keeps all live + last 50 finished requests; `OpenRequestStream` sends snapshot then updates on buffered channels (cap 16, non-blocking drop). Stream emits `event: log\ndata: <json>\n\n`; empty snapshot sends `: connected\n\n`; heartbeat `: ping\n\n` every 15s; headers `text/event-stream`, `Cache-Control: no-cache`, `Connection: keep-alive`, `X-Accel-Buffering: no`.
- `POST /api/v1/log/stop/:id` and `/stop/:id/:round` → 204 No Content always (even if not found).
- `GET /api/v1/log/request-body/:id` / `response-body/:id`: in-memory by process request id; fallback DB by request ID (`op.RequestLogBodies`). `log-response-body/:id`: DB by log primary key; 404 `log not found`.
- `DELETE /api/v1/log/clear`: `relay.Clear()` (clears finished in-memory states) + soft clear DB (`cleared=true`, blank bodies, keep metrics) → `{deleted}`; Go calls runtime.GC (skip in Rust).
- `POST /api/v1/log/cleanup`: natural-day cutoff deletion by `log_retention_days` → `{deleted, retention}`.
- `GET /api/v1/log/list` / `summary` query: `start_at`,`end_at` (unix sec; started_at >= start, <= end), `status`, `model` (exact), `channel` (channel_name exact), `channel_ids` CSV ints (invalid → 400), `api_key_id`, `keyword` (LIKE across model,target_model,channel_name,target_channel_key,api_key_name,client_ip,client_type,error; escape `\`,`%`,`_`), `page` (default 1, <1→1), `page_size` (default 30, max 200). Order `started_at DESC, id DESC`. `summary` includes cleared rows; list excludes cleared. Summary fields: `requests,success,failed,canceled,input_token,cached_token,output_token,cost,wait_time,avg_wait_time,first_token_time,channel_count,model_count,first_started_at,last_started_at,by_model[],by_channel[],by_day[]`; buckets `{name,requests,success,failed,input,cached,output,cost,wait_time}` sorted requests DESC (verify tie-break); days `{date:YYYYMMDD,requests,success,failed,input,output,cost,wait_time}` asc for days with data (frontend fills missing). `first_token_time` avg ms over success requests with first_token_duration>0.
- `GET /api/v1/log/stats`: `{total,oldest_at,newest_at,retention}` (non-cleared only; timestamps unix sec, 0 if empty).
- `GET /api/v1/log/detail/:id`: full detail incl. bodies; 404 `log not found` if missing.
- `GET /api/v1/log/site-action-targets?channel_ids=...|ids=...`: map of channel-id → site channel action metadata (see `op.RequestLogSiteActionTargets`); empty when no ids; >200 ids → 400 `too many channel ids`; invalid id → 400 `invalid channel id`.
- Async writer: queue 4096 non-blocking drop + warn; batch 200; flush every 1s; `RequestLogFlush` on shutdown; `RequestLogBodies` checks in-memory states first.

### 8.5 Image forwarding
- Generations: JSON body ≤ 32 MiB else 413 `{"error":{"message":"image request body too large: max=33554432 bytes","type":"invalid_request_error","code":"request_too_large"}}`; invalid/empty/non-object → 400; `model` required string.
- Edits/Variations: `Content-Type` must parse to `multipart/form-data` with boundary (case-insensitive media type); body cached in bodycache (RAM ≤ 16 MiB, spill temp file ≤ 256 MiB, env overrides `OCTOPUS_IMAGES_BODY_MAX_MB`, `OCTOPUS_IMAGES_BODY_MEMORY_THRESHOLD_MB`, `OCTOPUS_IMAGES_BODY_TMP_DIR`, `OCTOPUS_IMAGES_BODY_TMP_CLEANUP_HOURS`), overflow → 413 `request_too_large`; multipart model part (`name="model"`, no filename) required.
- Same group selection/grant/cooldown/retry loop as text; only image protocol bit grants eligible.
- Upstream: preserve method/body/headers (skip hop-by-hop + client auth/content-type/accept/accept-encoding/host/cookie); multipart streaming rewrite of non-file `model` part to channel model name with original boundary (`writeMultipartWithModel` via pipe/streaming; retries rewind from cache); URL from channel base + kind path (generations/edit/variation), preserve raw query.
- Response: copy headers except hop-by-hop + Content-Length; strip Transfer-Encoding/Connection; set `Cache-Control: no-cache`, `X-Accel-Buffering: no`; stream with 32 KiB buffer & flush per write (SSE-like when `text/event-stream`, case-insensitive); never buffer huge images; optional usage scanner only for `application/json` / `text/event-stream`.
- Error mapping: retryable statuses (429/5xx/408? check `isRetryableImageStatus`) vs deterministic 400 no-retry; final error JSON uses upstream body if JSON else synthesized OpenAI error.
- Logging: `RequestLog` body placeholders `<image request body omitted: N bytes>`, response placeholder `<image response N bytes>` or scanned JSON usage.
- `ProtocolOpenAIImage = 1<<4` accepted in channel protocols mask; `definedProtocols` includes it.

### 8.6 Cancellation & resource discipline
- Client disconnect (axum drops response future / `Body` dropped) must abort round: upstream reqwest future/stream dropped immediately closes/half-closes connection; `RequestState` marked `canceled` with `ctx.Err()` equivalent (`client disconnected` or `canceled`). In Rust hold `CancellationToken` per request + per round; `tokio::select!` on client disconnect (hyper body drop propagates when response stream dropped — for streaming responses implement `Stream` wrapper with Drop guard that cancels round token and finalizes state if not finished). For non-stream use `axum::extract::Request` + `with_cancellation`? Pattern: spawn work with `tokio::select!` on `Body` completion? Simpler: use `CancellationToken` attached via `RequestState`; for streaming response wrap body stream in a struct whose `Drop` triggers `round_cancel.cancel()` and `mark_canceled` if not yet finished. For non-stream responses axum handler future is dropped on disconnect → use a guard struct whose `Drop` cancels and marks canceled. Mandatory regression test: mock upstream slow SSE, client aborts after first chunk, assert upstream connection closed (mock notifies) and DB log status `canceled`.
- `Stop` endpoints cancel via token registry (round or full request).

---

## 9. Background Tasks

| Task name | Interval source | runOnStart | Behavior |
|---|---|---|---|
| `model_info_update_interval` (price update) | `model_info_update_interval` hours | true | `price::update_llm_price()` fetch `https://models.dev/api.json` (direct then system proxy), filter developer families text-output models, update in-memory map + last_update_time |
| `stats_save` | `stats_save_interval` minutes | false | persist total/daily(today)/hourly(today 24 rows)/dirty channels/models/keys/apikeys + monitor daily tables; on failure restore dirty sets |
| `log_cleanup` | 1 hour | true | read `log_retention_days` at runtime; delete rows `started_at < start_of_day(now - days)` natural-day cutoff (0 = skip) |
| `proxy_subscription_refresh` | 5 minutes | false | for enabled subs with `update_interval_minutes>0` and due (`last_synced_at` nil or elapsed) → refresh |
| `site_sync_interval` | hours (default 12) | true | sync all enabled sites' auto_sync accounts; 500ms between accounts; Cloudflare backoff handling |
| `site_checkin_interval` | hours (default 24) | true | checkin eligible accounts with random-window schedule support |
| backfills | once on boot (async) | — | `StatsSiteModelBackfill`, `StatsMonitorBackfill` |

Dynamic `task.Update(name, interval)`: 0 removes task; otherwise replaces interval (recreate sleep loop). Stats save also called on shutdown (`SaveCache`). Stats caches update on each completed relay/Image request: total, daily (rollover persists previous day), hourly (rollover resets slot), api key, per-channel/model/key metrics, monitor group/key daily; dirty sets track which rows to persist. Pricing: cost = (prompt - cached - write_cached?) see `usageMetrics` in `relay/state.go` — mirror exact formula: input cost uses `input` price for uncached, `cache_read` for cached, `cache_write` for write-cached, `output` for completion; `stats` input_cost/output_cost split (verify in Go `usageMetrics` and `op/stats.go`).

---

## 10. `proxyengine` & `/api/v1/proxy`

### 10.1 sing-box config generation (deterministic)
- Inputs: listen port (1024..65535), auth password (non-empty, no `:@ \t\r\n`), urltest interval (5m..60m default 5m), active nodes (`status == active`, non-empty `node_key`/`outbound_json`, node_key no `:@ \t\r\n`), sub names, `LegacyDNS` flag (sing-box version 1.11 needs legacy DNS `{address:"local"}`; ≥1.12 `{type:"local"}` + `route.default_domain_resolver`).
- Output JSON (indented 2 spaces, key order deterministic via building `serde_json::Value` with sorted/preserved key ordering — Go `json.MarshalIndent` sorts map keys alphabetically; use `BTreeMap`/`preserve_order` carefully to match hash determinism; hash only needs determinism across Rust runs, not byte-equality with Go).
- Structure: `log{level:"warn",timestamp:true}`, `dns{servers:[...],strategy:"prefer_ipv4"}`, `inbounds:[{type:"mixed",tag:"mixed-in",listen:"127.0.0.1",listen_port, users?:[{username,password}]}]`, `outbounds`: each active node outbound with `tag=node_key`, then derived `urltest` groups (≥2 nodes per sub for `g_sub{id}_all`, ≥2 per region excluding Other for `g_sub{id}_{lower(region)}`), each `{type:"urltest",tag:auth_user,outbounds:[member node_keys],url:"https://www.gstatic.com/generate_204",interval,tolerance:50,interrupt_exist_connections:false}`; rules: per node `{auth_user:[node_key],outbound:node_key}`, per group `{auth_user:[auth_user],outbound:auth_user}`, final `{action:"reject"}`; if no outbounds → placeholder `{type:"direct",tag:"unused-placeholder"}`.
- `auth_user` scheme: node key `n_<12hex>[_N]`, group `g_sub<id>_all` / `g_sub<id>_<region-lower>`; no colons. Never include node display names or subscription traffic metadata in generated config (hash stability).
- `GeneratedConfig{JSON, Hash(sha256 hex), ActiveNodeCount, Groups, ActiveUsers}`.

### 10.2 Clash subscription parsing
- `FetchSubscription`: HTTP GET with UA (default from Go; user_agent override), parse `subscription-userinfo` header (`upload=`, `download=`, `total=`, `expire=`), body limit (mirror Go), accept base64-encoded YAML (`decodeMaybeBase64YAML`: try raw YAML with `proxies:`; else base64 decode then YAML).
- Parse `proxies:` list; convert Clash proxy types to sing-box outbound JSON: `ss`(Shadowsocks), `vmess`, `vless`, `trojan`, `hysteria2`/`hy2`, `tuic`, `socks5`/`socks`, `http` (forceTLS if tls true). TLS config (sni, insecure/utls, alpn, fingerprint), transport (ws/grpc/h2/httpupgrade) fields matching Go converter output; skip unsupported/invalid entries and count `skipped_count`.
- Stable node key: sha256 over subscription id + host + port + protocol + credential/identity fingerprint (mirror `computeStableNodeKey`/`nodeFingerprintMeta` fields), first 12 hex, with `_N` suffix for collisions (second node with same key? — Go: `computeStableNodeKey` returns `n_<12hex>` plus duplicate index handling; read exact lines).
- Region classifier (`ClassifyRegion(name)`): mirrors Go regex rules (`regionRule` list, HK/TW/JP/SG/US/UK/DE/... default `Other`).
- Nodes upserted by `node_key`; nodes missing in refreshed subscription marked `missing` (not deleted); zero parsed nodes with existing active → keep existing & record `last_error` with `preserved N existing active nodes`; update subscription traffic/expire only when any >0; `last_synced_at` set; clear `last_error`.

### 10.3 Process manager
- Binary resolve: configured path (must exist file) → `<dataDir>/bin/sing-box` → PATH lookup (`sing-box`/`sing-box.exe`).
- Version probe: `sing-box version`, regex `sing-box version\s+([0-9]+)\.([0-9]+)(?:\.([0-9A-Za-z._-]+))?`; `legacyDNS = major==1 && minor<12`.
- `ApplyConfig(enabled, configuredBinary, opts)`:
  - disabled → stop process, mode `stopped`, clear active users/groups.
  - binary missing → error `sing-box binary not found (checked configured path, data/bin/sing-box, and PATH)`.
  - generate; 0 active nodes → stop, mode `standby`, `config_hash=""`, action `standby`.
  - unchanged (running && same hash && same binary && same port) → update groups meta, mode `unchanged`, action `unchanged`.
  - write `<dataDir>/singbox/config.tmp.json` (dir 0700, file 0600) → `sing-box check -c tmp` (10s timeout; failure keeps old process, records redacted error, returns error) → rename to `config.json` → if same runtime & running: send SIGHUP, wait 350ms, check waitDone not closed & TCP ready within 1.5s → action `sighup`; else stop old & start `sing-box run -c config.json`, wait TCP ready `127.0.0.1:<port>` up to 5s (failure → stop, error `sing-box did not become ready on 127.0.0.1:<port>: ...`) → action `restart`; call transport reset hook for old/new ports after releasing lock.
- Process spawn platform:
  - Unix: `setsid` + `prctl(PR_SET_PDEATHSIG, SIGTERM)` (via `std::os::unix::process::CommandExt::pre_exec` + `libc::prctl`); inherit stdio pipes captured line-by-line (cap 128 KiB line, keep last 50 redacted lines).
  - Terminate: `kill(-pgid, SIGTERM)`, wait up to 3s for child wait completion, then `kill(-pgid, SIGKILL)`, wait up to 2s; always reap child (no zombies).
  - SIGHUP for reload.
  - Windows (dev): `child.kill()`; reload unsupported → restart.
- Supervisor: if child exits unexpectedly while enabled & not stopping → mark not running, record error `sing-box exited unexpectedly: ...` or `sing-box exited unexpectedly`, restart count reset if ran ≥60s, increment, backoff 1s/2s/5s/15s (attempts 1/2/3/4+), restart after backoff if still enabled & not stopping & not running; wait ready + reset hook.
- `Status(configuredBinary)` → `EngineStatus` (fields in §10.5; timestamps `started_at`, `last_reload_at` serialized RFC3339 omitempty).
- `SnapshotRuntime` → `{Enabled, Running, ListenPort, AuthPassword, ActiveUsers, Groups}`.

### 10.4 Proxy resolution (`ResolveEffectiveProxy`)
Priority: key-level (`proxy_mode != "" && != inherit`) > channel-level (empty legacy mode derived: `proxy=false`→direct; `proxy=true && channel_proxy==""`→system; else manual) > — note: when channel effective is `direct` and key inherits, global proxy is NOT used? Verify Go: `selectEffectiveRule` returns direct/system/manual/node from channel; `system` uses `settings.proxy_url`. Global proxy only via `system` mode.
- manual: `channel_proxy` (channel) or key `proxy_url`; empty → error `manual proxy url is empty`.
- node: parse `node:<key>` / `group:<key>`; if engine running & authUser in ActiveUsers → `http://<authUser>:<password>@127.0.0.1:<port>` with `AuthUser`; else fallback:
  - `fail` (default): error (`sing-box proxy engine is not running for target ...` or `proxy target ... is missing or inactive`).
  - `direct`: direct mode with `FallbackUsed="direct"`.
  - `group`: derive subID/region from node lookup (DB node cache) or group auth user; try same-sub same-region group (if region non-empty & not Other/ALL), then all group; if found in ActiveUsers → node mode with fallback target; else error `... (group fallback unavailable)`.
- Fallback inheritance: channel fallback empty/`inherit` → `fail`; key fallback empty/`inherit` keeps channel fallback.
- HTTP clients (`rhttp` equivalent): direct client (no env proxy; `resp(Header)Timeout=0`, dial 30s, keepalive 30s, HTTP/2 enabled), system proxy client cached by current `proxy_url`, pooled custom proxy clients LRU 128 keyed by full proxy URL incl. credentials; `http`/`https` via reqwest `Proxy::all`, `socks5`/`socks5h` via `Proxy::all` socks5/reqwest `socks5h` (hint=remote for socks5h? Go treats both identically via x/net/proxy which resolves remotely; use `socks5h://` scheme in reqwest), context-aware dialing; `ResetLocalProxyPort(port)`: drop pooled clients pointing to loopback with matching port (or all loopback if port=0) and close idle connections.

### 10.5 `/api/v1/proxy` routes & DTOs (Auth middleware)
- `GET /engine/status` → `{status: EngineStatus, configured_path, urltest_interval}`.
- `PUT /engine/config` (RequireJSON) body `{enabled?,binary_path?,listen_port?,urltest_interval?}`: validate+persist each (settings validation errors 400 with message), then `ProxyEngineSync`; on error 400 sanitized text; response = status payload + `reload_action` (if result).
- `POST /engine/restart`: reload node cache, `Manager.Restart`; if not enabled/configured → try full sync; error 502 sanitized; success status payload.
- `GET /subscriptions` → `[ProxySubscriptionView]` including `referenced_channels`, `referenced_keys`; `masked_url` via `MaskSubscriptionURL` (scheme://host, `***@` for userinfo, path segments >12 chars masked first4+`****`+last3, query → `?[REDACTED]`; invalid/empty host → `[REDACTED_URL]`).
- `POST /subscriptions` (RequireJSON) body `{name,url,enabled?,fetch_via_proxy?,user_agent?,update_interval_minutes?,refresh_now?}`: name required; URL validate (`http`/`https` only, host present? mirror `validateSubscriptionURL`); interval 0..43200; create; if `refresh_now` → refresh result; else `{subscription, reload_action:"unchanged"}`. Errors 400 sanitized (URL itself redacted).
- `PUT /subscriptions/:id` body same; URL empty keeps old; reject masked placeholder URL (`****`/`[REDACTED]`? mirror); toggling enabled reloads cache + engine sync; returns view.
- `DELETE /subscriptions/:id` → deletes nodes+sub, reloads engine, returns `{affected_channels, affected_keys}` (counts of channel/key references by `proxy_target`/`proxy_mode=node` — mirror `countSubscriptionReferences`).
- `POST /subscriptions/:id/refresh` → refresh (fetch; parse; preserve on zero; upsert/missing; update meta; reload cache; engine sync if enabled ⇒ `reload_action`; warning if sync fails) → `{subscription, parsed_count, skipped_count, reload_action, warning?}`; error 502 sanitized.
- `GET /nodes` → `{nodes:[ProxyNodeView], groups:[ProxyGroup]}`; node view fields `id, subscription_id, subscription_name, node_key, target, name, protocol, server, port, region, status, last_latency_ms, last_exit_ip?, last_checked_at?`; effective status `missing` if subscription disabled; sorted `subscription_id ASC, region ASC, name ASC`; groups derived from enabled active nodes; never include `outbound_json`.
- `POST /nodes/test` (RequireJSON) body `{target?, targets?}`: collect targets (targets else [target]); empty → 400 `at least one target is required`; >15 → 400 `at most 15 targets can be tested per request`; engine must be running → else 400 `sing-box proxy engine is not running`; per target parse target (`node:`/`group:`), if not active → result `{auth_user:..., latency_ms:-1, error:"target is not active in sing-box"}`; else concurrent probe (`TestExitThroughSinglePort` semaphore 4, 10s timeout, endpoints ipify→cloudflare-trace→ifconfig, DisableKeepAlives, UA `OctoNexus-ProxyProbe/1.0`, validate IP) → update node row (`last_latency_ms`, `last_checked_at`, `last_exit_ip` if ok) for `node` kind; response `{results:[NodeTestResult]}`.
- Auto-refresh task every 5m.
- `ProxyEngineConfigInput` etc. sanitization: `SanitizeProxyText` redacts URL credentials (`scheme://user:pass@`→`[REDACTED]`), singbox auth password occurrences, explicit extra secrets (subscription URL).

---

## 11. `sitesync` & Site Management

### 11.1 Platforms & credentials
Platforms: `new-api`, `anyrouter`, `agentrouter`, `one-api`, `one-hub`, `done-hub`, `sub2api`, `api`. Credential types: `username_password`, `access_token`, `api_key`. Execution status: `idle|success|partial|failed|skipped`. Group model sync status enum (9 values in §5). Model route types: `openai_chat, openai_response, anthropic, gemini, volcengine, openai_embedding, unknown`; route sources: `sync_inferred, manual_override, runtime_learned, default_assigned`. Route type→protocol: chat→`1<<1`, response→`1<<2`, anthropic→`1<<3`; others not projectable. `InferSiteModelRouteType(name)`: contains `claude`→anthropic, `gemini`→gemini, `embed`→openai_embedding, else openai_chat. `SiteModelRouteTypeSuffix/Name/CompactName` mappings mirror Go (used in managed channel names `<site>/<account>/<group>-<CompactName>`).

### 11.2 Platform detection (`POST /api/v1/site/detect {url}`)
URL hints (openai/anthropic/googleapis → `api` + default route type), else GET page (10s timeout, UA `Mozilla/5.0 (compatible; Octopus/1.0)`, Accept `text/html, */*`, 64 KiB) match title/body keywords (anyrouter, agent router, done hub/donehub, one hub/onehub, sub2api, new api/newapi, one api/oneapi), else GET `<base>/api/status` (16 KiB; keywords or JSON success/data → new-api). Failure → error `could not detect platform for <url>`. Response `SiteDetectResult` (see handler/model in Go `ops/site*`; mirror).

### 11.3 Sync/Checkin/Projection
- `SyncAccount(ctx, accountID)`: load site+account (with children); choose platform flow:
  - management platforms (new-api/one-api/one-hub/done-hub/agentrouter/anyrouter/...): resolve access token (login with username/password → access_token; refresh via refresh_token if expired; cookie-like token handling; `New-Api-User` header + discover user id if required); fetch tokens (`/api/token/`), groups (`/api/user/self/groups` etc.), models per group/token; balance/quota/today income; checkin endpoints.
  - sub2api: login/refresh → tokens/groups via sub2api endpoints with envelope unwrap; models per token; balance.
  - `api`/direct tokens (api_key / access_token): fetch `/v1/models` with token across base URLs; no management group/token listing.
  - Response/request parsing mirrors Go `http.go`/`sync_fetch.go`; sanitize errors (never leak tokens/passwords; truncate).
  - Persist snapshot: upsert tokens, user groups, site_models (respecting `manual_override` route updates & `disabled`), update account balance/cache/status/message/last_sync_at, site model sync status per group; mark projection stale on failure.
  - `ProjectAccount(ctx, accountID)` → materialize channels per active group (and per route type bucket if `ShouldSplitSiteChannels`), names `<site>/<account>/<group>-<compactRouteName>` uniquified `(2)`; keys from ready+enabled tokens (masked_pending excluded); grants protocol mask; preserve user-maintained `param_override`, `match_regex`, `auto_group`, `ws_mode`; proxy mode derived from site proxy flags; update/disable/delete stale bindings (system-paused groups → disable channel); apply auto-group (`EffectiveProjectedChannelAutoGroup` + `ChannelAutoGroupWithMode`) incl. `#105` regex-first rule; sync model prices to `llm_infos`.
  - Sites disabled or accounts disabled → disable all bound channels.
- `CheckinAccount`: platform-specific checkin; random checkin scheduling (`next_auto_checkin_at` within interval ± window); status success/skipped/failed; messages sanitized.
- `SyncAll`/`CheckinAll` batch with 500ms interval, Cloudflare protection detection (status 403/503 + cf headers/HTML, `Retry-After`) skip same-site accounts & wait; summary + last batch time in memory (`LastSyncAllTime`/`LastCheckinAllTime`, RFC3339 or zero `"0001-01-01T00:00:00Z"` — verify Go JSON for zero time.Time: Go marshals zero as `"0001-01-01T00:00:00Z"`; `GET /last-sync-time` returns that string).
- `CreateAccountToken`: create token on platform for group (management/sub2api/anyrouter flows), then resync account.
- Route probe / model fetch helpers (`route_probe.go`, `model_fetch.go`, `suspend.go`, `balance.go`, `sanitize.go`, `schedule.go`) ported 1:1.

### 11.4 Site routes/DTOs
All site routes Auth; JSON body mutations RequireJSON as registered in Go. DTO structs frozen from `internal/model/site*.go` (see checklist §2.4). Note hidden JSON fields: `Site.proxy`, `Site.site_proxy`, `Site.use_system_proxy`, `SiteAccount.account_proxy` have `json:"-"` but are accepted in input via custom `UnmarshalJSON`; `Site.EnabledSet`/`*Set` flags track presence for PATCH-like updates (pointer request structs handle presence; for Site create/update bodies mirror semantics).
- `GET /api/v1/site/list` → `[Site]` with accounts+children (ordered per Go `SiteList`: mirror ORDER BY — check Go code).
- `GET /api/v1/site/archived`; `GET /api/v1/site/:id/available-models` → `SiteAvailableModelsResult` (mirror); `GET /last-sync-time`, `/last-checkin-time`.
- `POST /create`, `/update`, `/enable` `{id,enabled}`; `DELETE /delete/:id` (also deletes managed channels); `POST /archive/:id`, `/restore/:id`; `/batch` `{ids,action}` (actions mirror Go batch ops; `SiteBatchResult`); `/batch/edit`; `/detect`; `/import/all-api-hub`, `/import/metapi` raw/multipart payload; `/account/create|update|enable|sync/:id|checkin/:id|delete/:id`; `/sync-all`, `/checkin-all`.
- `site-channel` routes listed in checklist §2.4; DTOs `SiteChannelCard/Account/Group/SourceKey/ProjectedChannelSettings/ProjectedKey/SiteChannelModel/History*` frozen from `model/site_channel.go`; `SiteChannelListWithOptions(include_history)`; mutations reproject account after change.

---

## 12. Concurrency & Cancellation Strategy

| Concern | Design |
|---|---|
| Shared caches | `Arc<AppState>`; `RwLock<HashMap<...>>` for settings/channels/groups/keys/models/apikeys/llm; stats caches with `Mutex` + dirty sets; snapshot copies under lock then persist outside lock. |
| Request log writer | `tokio::sync::mpsc::channel(4096)`; `try_send` drop+warn counter; writer task batches up to 200 or every 1s; explicit flush channel (`oneshot`) awaited in `SaveCache`; DB batch insert in transaction. |
| Route state | Per-group `RouteState` (active item, per-item cooldown-until ms, failure count in-flight, probe leases, affinity-until & affinity item, load-balance cursor, affinity timer); guarded by `Mutex`; broadcast via `tokio::sync::watch`/`Notify` (channel cap 16 non-blocking `try_send` for SSE watchers). |
| Key concurrency | Per channel_key id `Semaphore`-like counter `(active, limit)` in `Mutex<HashMap<i32, usize>>` + `Notify` broadcast; `try_acquire`/release; capacity targets derived from group items' keys (nested groups). |
| Per-request lifecycle | `RequestState` in `Mutex<HashMap<u64, Arc<RequestState>>>`, id monotonic; round token `CancellationToken`; `wait_secs` select on request token; stream loop select on client drop & upstream next; `Drop` guard finalizes canceled. |
| SSE relay | Zero-buffer: forward each parsed frame immediately (write + flush); do not collect whole stream; aggregate usage into `UsageAccumulator` (bounded). Client drop → drop upstream `reqwest::Response` stream → connection closed. |
| SSE log overview | Per-connection `mpsc(16)` watcher registered/unregistered; snapshot clone first; 15s heartbeat interval; comment frame when empty; drop removes watcher. |
| Proxy manager | `tokio::sync::Mutex<Manager>` (async for process ops) or `std::sync::Mutex` + spawn_blocking for check/version; serialize apply/restart/stop; supervisor task per process with `Notify`; transport reset hook releases lock; `RwLock<RuntimeSnapshot>` for fast resolver reads. |
| Tasks | Registry `Mutex<HashMap<String, TaskHandle>>` with cancel token + interval watch; `task::update(name, Option<Duration>)`. |
| Graceful shutdown | `CancellationToken` root; axum `with_graceful_shutdown`; wait 25s for in-flight; then proxy stop; then flush. `KillMode=control-group` in systemd as belt-and-braces for sing-box. |
| Relay retry waits | `tokio::time::sleep` select on request cancellation. |

---

## 13. Error Code Mapping (relay)

| Condition | HTTP | Body family |
|---|---|---|
| invalid JSON / parse error | 400 | inbound error envelope (`invalid_request_error`) |
| model not supported by key | 400 | invalid_request_error |
| model not found / group missing | 400 (Go `rejectRequest` → 400; note image uses 404 `model_not_found`) | invalid_request_error |
| malformed video input / video restore error | 400 | invalid_request_error |
| previous_response_not_found (upstream) | upstream status (e.g. 400) with detail | OpenAI error |
| no available channel / not found | 503 | upstream_error / server_error |
| timeout (`context deadline exceeded` or message contains `timeout`) | 504 | upstream_error |
| other upstream failure | 502 | upstream_error (`type:"error"` for Anthropic) |
| image: model/group not found | 404 | `{"error":{"message":"model not found","type":"invalid_request_error","code":"model_not_found"}}` |
| image: too large | 413 | `error.type=invalid_request_error, code=request_too_large` |
| image: malformed | 400 | `code=invalid_request_error` |
| image: no available channel | 503 | `code=service_unavailable_error` |
| image: all upstream attempts failed | 502 | `code=upstream_error` |

Rate-limit/cooldown: failover member cooldown `MemberCooldownSeconds` after `MemberMaxAttempts` failures in one request; load balance skips cooled; manual re-picks active item; affinity keeps last-success member for `MemberAffinitySeconds` when configured (verify exact algorithm in `route.go` while porting).

---

## 14. Deployment Design (Phase 3 preview)

- Build: Linux `x86_64-unknown-linux-gnu` release on server (`cargo build --release`) or cross musl; binary stripped; size recorded for report.
- Target dir `/opt/octonexus-beta/octonexus` (binary only); data `/var/lib/octonexus-beta/` (`config.json`, `octonexus.db`, `singbox/config.json`); user `octonexus`.
- `octonexus-beta.service`:
  ```ini
  [Unit]
  Description=OctoNexus Rust beta (isolated)
  After=network-online.target
  Wants=network-online.target
  [Service]
  Type=simple
  User=octonexus
  Group=octonexus
  WorkingDirectory=/var/lib/octonexus-beta
  ExecStart=/opt/octonexus-beta/octonexus start --config /var/lib/octonexus-beta/config.json
  Restart=on-failure
  RestartSec=5
  KillMode=control-group
  TimeoutStopSec=45
  LimitNOFILE=65536
  Environment=TZ=Asia/Shanghai
  NoNewPrivileges=true
  PrivateTmp=true
  ProtectSystem=strict
  ProtectHome=true
  ReadWritePaths=/var/lib/octonexus-beta
  RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
  [Install]
  WantedBy=multi-user.target
  ```
  (Existing Go beta unit uses `Restart=always`, `KillMode=mixed`; Phase 3 replaces unit with `Restart=on-failure`, `KillMode=control-group` per brief while keeping rollback copy of Go binary `octonexus.bak` and unit.)
- Data isolation: copy of staging DB snapshot to new file (never modify prod `/opt/octopus-api` or `api.yangonly.com`); keep prod excluded. Port `18088` (already beta), sing-box `10808` on loopback already exclusive to beta (prod `octopus-api` on `8080` has no sing-box; verified `pgrep` shows only `/opt/octonexus-beta` sing-box). Record this fact.
- Reverse proxy: existing beta vhost (Caddy/Nginx on server) must add `proxy_buffering off` / `X-Accel-Buffering: no` and long read timeouts for SSE; inspect and adjust beta vhost only.
- Health: `GET /` returns HTML 200; add no new endpoint required for Gate (Go has none); E2E health check = `GET /` 200 + `GET /api/v1/user/status` 401 (or login 200).
- Rollback: `systemctl stop octonexus-beta`, restore previous binary/unit from `/opt/octonexus-beta/octonexus.bak` or deploy Go beta binary, `systemctl start octonexus-beta`; document one-liner.

---

## 15. Testing Strategy

- Unit tests per module (DTO serde golden, validation, schedule, route policy, reasoning extraction, user info parsing, clash parser, config generation determinism, redaction, IP classify, signal formatting).
- Integration tests with in-process axum app + SQLite temp DB + mock upstream server (axum):
  - non-stream, SSE chunked (delayed frames to assert incremental delivery), mid-stream disconnect, 5xx retry, protocol conversion matrix (3 in × 3 out), usage aggregation & cost, request log persistence & fields, cancellation (client abort → mock observed close + DB canceled), multipart edits/variations with image bytes, image 413, responses replay, stop endpoints, ws responses (if feasible local echo).
- DB snapshot test: copy staging DB (path via env `OCTONEXUS_SNAPSHOT_DB`, not committed) — verify read of all 27 tables & round-trip CRUD on a temp copy.
- Parity golden: run Go binary and Rust binary on identical fixtures (mock upstream), compare JSON shapes/values for key API endpoints (statuses, headers, envelope, body). Store golden JSON in tests (synthetic data only).

---

## 16. Out of Scope / Known Non-Goals
- Rebuilding frontend UI (reuse `static/out`; only rebuild if Go repo assets stale — they are current from commit `9f4a03e`).
- Legacy Go code removal (kept as oracle until acceptance).
- Docker/containers (explicitly forbidden).
- Rewriting hureru/joysuff omitted subsystems (not present in Go repo).
