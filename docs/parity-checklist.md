# OctoNexus Go → Rust Parity Checklist (Single Source of Truth)

Legend: `[ ]` not implemented / not verified · `[~]` implemented, coverage partial or not covered by automated test in this delivery · `[x]` implemented + automated test/E2E passing.
Scope: 100% parity with Go baseline `main` @ `9f4a03e` on routes, DTOs, DB tables, background tasks, process lifecycle, and edge cases. Every checked item must have at least one automated test or Go/Rust golden comparison reference (test name noted in commit / module test file).

Related spec: `docs/rust-rewrite-spec.md` (architecture & contracts).

> **Delivery verification snapshot (2026-12-22, branch `feat/rust-rewrite`)**
> - Local automated tests: **90 unit + 4 SQLite snapshot + 7 mock-upstream integration = 101 passing**; `cargo clippy --all-targets -- -D warnings` clean.
> - Live E2E: `scripts/e2e-beta.mjs` against `https://beta.yangonly.com/` — see `docs/delivery-report.md` for the final pass count and per-test evidence.
> - Checklist tally at delivery: **[x] 110 · [~] 138 · [ ] 3 / 251** (the 3 open items: MySQL/Postgres dialect support, responses replay store, video placeholders; additional `[~]` items are partial/untested as noted inline; details in the delivery report).
> - The Go baseline under `internal/`, `cmd/`, `web/` is untouched; beta is isolated under `/opt/octonexus-beta` + `/var/lib/octonexus-beta` (`octonexus-beta.service`, `127.0.0.1:18088`).

---

## 1. Database & Migrations

### 1.1 Tables (schema compatibility with Go-generated SQLite)
- [x] `users` (id, username unique, password bcrypt)
- [x] `channels` (all config columns + 7 metrics columns, unique name)
- [x] `channel_keys` (name/key/enabled/max_concurrency/proxy_mode/proxy_url/proxy_target/proxy_fallback + metrics; unique `(channel_id,name)`)
- [x] `channel_models` (name/max_context_tokens/max_output_tokens/capabilities + metrics; unique `(channel_id,name)`)
- [x] `channel_grants` (channel_model_id, channel_key_id, protocols; unique pair; cascade FKs)
- [x] `groups` (name unique, mode, active_item_id, relay_config json, match_regex, route_policy_mode)
- [x] `group_items` (group_id, channel_grant_id, child_group_id nullable, priority; indexes; cascade FK group)
- [x] `llm_infos` (name PK, input/output/cache_read/cache_write)
- [x] `api_keys` (name, api_key, enabled, expire_at, max_cost, supported_models json)
- [x] `settings` (key PK, value)
- [x] `stats_totals` (id PK, metrics)
- [x] `stats_dailies` (date PK, metrics)
- [x] `stats_hourlies` (hour PK, date, metrics)
- [x] `stats_api_keys` (api_key_id PK, metrics)
- [x] `stats_group_dailies` (PK date,group_key; group_id/group_name; tokens incl cached/write_cached; costs; wait; success/failed)
- [x] `stats_key_dailies` (PK date,key_key; channel_id/name; key_id/name; tokens/costs/wait/success/failed)
- [x] `stats_site_model_hourlies` (PK hour,site_account_id,group_key,model_name; date varchar8; last_request_at; metrics; index account+hour)
- [x] `request_logs` (all 43 columns, defaults cost=0/cleared=false, indexes `started_at,id`, `status,started_at,id`, `channel_id,started_at,id`, model/target_model/channel_id/api_key_id/request_id/client_ip/client_type/status/started_at)
- [x] `sites` (all columns incl hidden proxy fields, route_base_urls json, default_route_type, archived, unique name)
- [x] `site_accounts` (all credential/status/balance/budget/schedule columns, hidden account_proxy)
- [x] `site_tokens` (value_status default ready, group_key/name, enabled, source, is_default, last_sync_at)
- [x] `site_user_groups` (projection flags, model_sync_* fields, unique account+group_key)
- [x] `site_models` (group_key default 'default', model_name, source, route_type/source, manual_override, route_raw_payload, route_updated_at, disabled; unique account+group+model)
- [x] `site_channel_bindings` (site_id, site_account_id, site_user_group_id nullable, group_key, channel_id unique; unique account+group_key)
- [x] `proxy_subscriptions` (all columns; unique name)
- [x] `proxy_nodes` (all columns incl outbound_json, status, latency/exit_ip/checked; unique node_key; indexes sub/region/status)
- [x] `migration_records` (version PK, status)

### 1.2 Behavior
- [x] Open an existing Go-created SQLite DB snapshot read-only and read all 27 tables (sqlite snapshot test)
- [x] CRUD round-trip on temp copy of snapshot for every table (insert/select/update/delete)
- [x] Fresh empty DB creates full final schema and records migrations 3..29 success
- [~] Existing DB with `migration_records` status=1 skipped; status=2/failed retried
- [~] Before-migrations 003, 004, 008, 010, 011, 012 ported (legacy column/table transforms; #361 legacy `channel_keys` rebuild preserving first non-empty key; `active_item_id` guard)
- [~] After-migrations 005, 006, 007, 009, 013..029 ported idempotently (013 settings+indexes; 014 retention 30→7; 015 site_models group-scoped + groups.match_regex + drop site_disabled_models; 016 accounts/tokens fields + masked backfill; 017 user group projection fields; 018 site model hourly + index; 019 platform unify; 020 nested group child_group_id + drop legacy grant FK; 021 schedule columns; 022 model metadata; 023 route policy; 024 log fidelity columns; 025 key max_concurrency; 026 monitor tables; 027 ws_mode; 028 log client info; 029 proxy tables/columns)
- [~] JSON serialization parity: Go `omitempty`, nil slice vs empty slice, time formats (RFC3339Nano), `json:"-"` fields, pointer-null fields
- [x] Time storage/read compatible both directions (Go can read Rust-written rows; Rust reads Go-written rows)
- [ ] MySQL / Postgres path compiles & connects with dialect-safe DDL (best-effort parity; SQLite is the deployed/tested target)
- [x] SQLite PRAGMAs applied on every connection; WAL, foreign_keys ON

---

## 2. HTTP Routes, DTOs & Edge Cases (122 routes)

### 2.1 User & Auth (`/api/v1/user`)
- [x] `POST /api/v1/user/login` (RequireJSON) — body `{username,password,expire}`; bcrypt verify; expire>0 sec, -1 30d, else 15m; set cookie `auth` Path=/ Max-Age; `data:"login successfully"`; 400 invalid JSON; 401 `Authentication failed`
- [~] `POST /api/v1/user/change-password` (Auth+JSON) — `{old_password,new_password}`; wrong old → 500 `Database operation failed`; success `"password changed successfully"`
- [~] `POST /api/v1/user/change-username` (Auth+JSON) — `{new_username}`; same name → 500 with message; success `"username changed successfully"`
- [x] `GET /api/v1/user/status` (Auth+JSON) — `data:"ok"`
- [x] JWT secret resolution: env `OCTOPUS_AUTH_JWT_SECRET` > settings `jwt_secret` > generate 32 random bytes base64 RawURL and persist; fallback user+pass only if RNG fails
- [x] JWT claims HS256 `{iat,nbf,exp,iss:"octopus"}`; reject wrong alg/expired; cookie `NoSecure`, not HttpOnly (Go `SetCookie("auth", token, maxAge, "/", "", false, false)`)
- [x] Default admin user init `admin`/`admin` bcrypt; `passwd` CLI updates hash; bcrypt cost 10 compatible with Go `$2a$`/`$2b$`
- [x] API key generator `sk-octopus-` + 48 chars `[0-9a-zA-Z]`
- [x] Auth middleware 401 `Authentication failed` + clears cookie on invalid token; missing cookie → 401
- [~] `RequireJSON`: 415 `Invalid JSON format` when non-GET/DELETE/OPTIONS lacks `application/json`

### 2.2 API Keys (`/api/v1/apikey`)
- [x] `POST /create` (Auth+JSON) — `{name,api_key?,enabled?,expire_at?,max_cost?,supported_models?}`; blank api_key auto-generated; returns saved object
- [x] `GET /list` (Auth+JSON) — array of APIKey
- [x] `POST /update` (Auth+JSON) — update by id; returns saved object
- [x] `DELETE /delete/:id` (Auth+JSON) — invalid id 400 `Invalid parameter`; success `data` omitted (null)
- [~] `GET /stats` (APIKeyAuth) — `{stats, info}` where info.supported_models filtered to existing group models
- [~] `GET /login` (APIKeyAuth) — validates key (auth/disabled/expired/max_cost) then `data:null` omitted
- [~] APIKeyAuth header precedence `x-api-key` > `Authorization: Bearer `; errors 401 messages exact: `Authentication failed`, `API key is disabled`, `API key has expired`, `API key has reached the max cost`
- [~] max_cost check uses `stats_api_keys` accumulated input_cost+output_cost
- [~] API key `supported_models` stored as JSON array; `null` vs `[]` semantics preserved

### 2.3 Channels (`/api/v1/channel`)
- [x] `GET /detail/:id` (Auth+JSON) — full `ChannelDetail` (flattened config + id, keys, models, grants, model_meta omitempty); invalid id 400; missing 404 with error text
- [x] `GET /stats` (Auth+JSON) — `[ChannelStats]` with schedule fields, in_schedule, effective_enabled, next_schedule_change_at (unix ms|null), proxy_missing omitempty, models `[ChannelModelStats]`, embedded metrics
- [x] `GET /grants` (Auth+JSON) — `[ChannelGrantCandidate]`
- [x] `POST /create` (Auth+JSON) — `ChannelDetail` body; normalize/validate (name required, unique; URL; schedule fields; proxy fields; custom headers; param_override; match_regex; route_policy; ws_mode; protocols mask incl. `1<<4`); creates keys/models/grants in tx; calls `addChannelModelPrices`; returns detail; invalid → 500 with error message (Go handler behavior)
- [x] `POST /update` (Auth+JSON) — id required else 400 `Invalid parameter`; full replacement semantics: keys/models/grants matched by name, preserve IDs & stats; model_meta absent=preserve, `{}`=clear; reset protocol compat cache; add model prices; cleanup ghost llm_infos
- [x] `POST /enable` (Auth+JSON) — `{id,enabled}`
- [x] `DELETE /delete/:id` (Auth+JSON) — deletes channel cascade; reset compat; cleanup ghosts
- [x] `POST /fetch-model` (Auth+JSON) — body `{channel: ChannelConfig, key}`; base_url trimmed required; resolve HTTP client by proxy rules (draft channel); parallel OpenAI (`<base><openai_response_path>` models endpoint) + Anthropic (`<base><anthropic_message_path>` models endpoint) fetch; merge order OpenAI then Anthropic, protocol bits Response/Anthropic; apply channel `match_regex` AND global `model_filter` (ECMAScript); both fail → 502 `openai: ...; anthropic: ...`; invalid regex 400
- [x] `GET /balance?channel_id=` (Auth only) — `[ChannelBalance]` provider detection & balance query (providers ported from `internal/op/channel_balance.go`: moonshot/deepseek/siliconflow/openrouter), hidden fields errors sanitized
- [x] `POST /test` (Auth+JSON) — `ChannelProbeRequest {channel_id,model,key_name?,protocol?}`; `relay.ProbeChannelModel`; returns `ChannelProbeResult` (ok=false still 200); ProbeError status 400/404
- [x] `POST /probe-concurrency` (Auth+JSON) — `{channel_id?,channel?,key?,key_name,model?,protocol?,max_probe?}`; saved or draft config; returns `ChannelConcurrencyProbeResult` (waves, recommended_concurrency, reached_ceiling, elapsed_ms, message sanitized); default max_probe 10 cap 64 (verified against Go source; Phase 0 note said 16)
- [~] Channel CRUD cache refresh, stats memory updates, `Relay.ResetChannelProtocolCompat`
- [~] Schedule normalization/validation: HH:MM (1-2 digit hour), days 0..6 ascending dedupe, timezone IANA, start/end together, enabled requires both; `IsInScheduleAt`/`NextScheduleChangeAt` edge cases (cross-midnight, week wrap, full-day, fail-closed)

### 2.4 Groups (`/api/v1/group`)
- [x] `GET /list` (Auth+JSON) — `[Group]` with enriched `items` arrays (incl. nested child group items), relay_config normalized
- [x] `GET /get/:id` (Auth+JSON) — `Group`
- [x] `GET /events` (Auth+JSON) — SSE of group route-state events (`groupEvent` payload; headers text/event-stream/no-cache/X-Accel-Buffering no; heartbeat/keepalive mirror Go)
- [x] `POST /create` (Auth+JSON) — `GroupCreateRequest {name,match_regex?,mode?,relay_config?,route_policy_mode?,items:[{channel_grant_id,child_group_id?}]}`; validation (`match_regex` compile; mode; route policy; nested child group existence/cycle rules mirror `group_nested.go`); defaults; returns Group
- [x] `POST /update/:id` (Auth+JSON) — `GroupUpdateRequest` pointer partial update; items replace by reference; active_item_id; regex validation; cycle prevention
- [x] `DELETE /delete/:id` (Auth+JSON) — cascade items; handle references as child groups mirror Go
- [x] `GET /auto-group/config` (Auth+JSON) — `GroupAutoGroupConfig {projected_global_auto_group, sources[]}` with site/account/group provenance
- [x] `PUT /auto-group/config` (Auth+JSON) — `GroupAutoGroupConfigUpdateRequest`; persist global setting + per-channel auto_group; optional `run_now`
- [x] `POST /auto-group/run` (Auth+JSON) — `{channel_ids?}` trigger auto grouping
- [x] Auto-group algorithm: `match_regex` evaluated first when non-empty (fancy-regex ECMAScript) regardless of mode Fuzzy/Exact/Regex; then mode rules; create/attach group items without duplicates; #105 test cases (`^gpt-5\.4(-pro)?$` excludes mini/nano under Fuzzy/Exact/Regex/legacy "true")
- [~] Nested groups: recursive resolution, cycle detection (`group items child_group_id`), availability propagation, route pick expansion, group model list includes nested names? (mirror `GroupListModel`)
- [~] Route policy resolution: custom vs inherit (global `route_policy_defaults` + channel `route_policy` overrides), normalization defaults (2/3/120/30/60/300/8), validation bounds

### 2.5 Models & Prices
- [~] `GET /api/v1/model/list` (Auth+JSON) — all `llm_infos` flattened
- [~] `POST /api/v1/model/create` (Auth+JSON) — lowercase/trim name required; insert (conflict error text mirror)
- [~] `POST /api/v1/model/update` (Auth+JSON)
- [~] `POST /api/v1/model/delete` (Auth+JSON) — `{name}` required; lowercase/trim
- [~] `POST /api/v1/model/update-price` (Auth+JSON) — fetch models.dev via direct then system proxy; filter developer families/text output/non-embed; update memory + last_update_time (persisted where Go stores it — check `internal/op/llm.go`/price)
- [~] `POST /api/v1/model/rebuild-price` (Auth+JSON) — cleanup ghosts, recalibrate prices from preset map + `GetLLMPrice`, batch save → `{count}`
- [~] `GET /api/v1/model/last-update-time` (Auth+JSON) — RFC3339 (zero time if never)
- [~] `GET /v1/models` (APIKeyAuth) — Anthropic shape if `x-api-key` header present (created_at `2024-01-01T00:00:00Z`, first_id/last_id only when non-empty); else OpenAI shape `{success:true,data,object:"list"}` created 1763395200 owned_by octopus; filtered by supported_models; group names
- [~] Pricing `GetLLMPrice`: exact match then segment matching (split on non `[a-z0-9.]`, modelID split `-`, longest contiguous match, ambiguity → None); preset map ported completely from `presets.go` (or load generated table via `build.rs`/include file)
- [~] `LLMCleanupGhosts`: remove llm_infos not referenced by any channel model (mirror Go lowercasing)

### 2.6 Settings & Backup
- [~] `GET /api/v1/setting/list` (Auth) — all settings from cache; `singbox_auth_password` value blanked; `jwt_secret` returned as stored (Go parity)
- [~] `POST /api/v1/setting/set` (Auth+JSON) — validate per §6; reject `singbox_auth_password`; persist+cache; side effects task update/cleanup; returns `{key,value}`
- [~] `GET /api/v1/setting/export` (Auth) — `format` json|zip (invalid 400 `invalid format`), `include_logs`,`include_stats` bool query (`true`/`1`? mirror `parseBoolQuery`); JSON raw DBDump with headers/filename; ZIP streaming with `request_logs.ndjson`; mid-stream failure behavior
- [~] `POST /api/v1/setting/import` (Auth) — raw or multipart field `file`; envelope unwrap; validation rules (llm names lower/unique, group mode/route policy/relay config normalize); incremental import transaction semantics (mirror `DBImportIncremental` per-table natural keys); `rows_affected` map; re-init cache + proxy pool
- [~] `DBDump` v6 with all fields incl. proxy + site + stats_group_daily/stats_key_daily; import v5-compatible (missing tables default empty)
- [~] Config defaults inserted when missing; `SettingSetString` route_policy_defaults normalization; unknown key error

### 2.7 Stats (`/api/v1/stats`, Auth)
- [~] `GET /daily` — `{max_request_count, items:[StatsDaily]}` since Sunday-53-weeks `YYYYMMDD`; max cached 24h in memory
- [~] `GET /hourly` — 24 `StatsHourly` rows
- [~] `GET /total` — `StatsTotal`
- [~] `GET /apikey` — `[StatsAPIKey]`
- [~] Stats in-memory accumulation + rollover behavior (daily rollover persists previous; hourly slot reset when date changes); `stats_save` task persistence; shutdown persistence

### 2.8 Logs (`/api/v1/log`, Auth)
- [~] `GET /overview/stream` — SSE `event: log` snapshots + updates; `: connected` comment when empty; `: ping` 15s; headers; watcher cap 16 non-blocking; unregister on drop
- [~] `GET /list` — filters (start_at,end_at,status,model,channel,channel_ids CSV,api_key_id,keyword,page,page_size), order started_at DESC,id DESC; excludes cleared; omits body columns; result `{items,total,page,page_size}`; invalid channel_ids 400
- [~] `GET /summary` — includes cleared; all fields/buckets/days; LIKE escaping
- [~] `GET /stats` — `{total,oldest_at,newest_at,retention}` non-cleared
- [~] `GET /site-action-targets` — channel_ids/ids CSV; >200 → 400 `too many channel ids`; bad → 400 `invalid channel id`; returns map (mirror op)
- [~] `GET /detail/:id` — detail incl bodies; 404 `log not found`; invalid id 400 `invalid log id`
- [~] `GET /request-body/:id` — in-memory process request id then DB by request_id fallback; invalid 400 `invalid request id`
- [~] `GET /response-body/:id` — same
- [~] `GET /log-response-body/:id` — DB by log id; 404 `log not found`
- [~] `POST /stop/:id` — CancelRequest; 204 always
- [~] `POST /stop/:id/:round` — Interrupt matching round; invalid round (`<1`/non-int) 400 `invalid round`; invalid id 400 `invalid request id`; 204
- [~] `POST /cleanup` — `{deleted,retention}` natural-day cutoff
- [~] `DELETE /clear` — `{deleted}` soft clear (cleared=true, bodies blanked, metrics kept) + in-memory finished cleared
- [~] Request log async writer: queue 4096, drop+warn, batch 200, 1s flush, flush-on-shutdown; body compaction (binary placeholder, 512KiB truncate UTF-8 boundary + marker, URL 2048)
- [~] Request log fields & values on relay/Image requests: status, durations ns, protocol/target_protocol, round, channel/key/model snapshots, target_channel_key `" · "`, tokens/cost, reasoning effort (client + effective override), client IP/type/UA, error, effective bodies/headers/url, upstream raw body, cleared=false
- [~] `usageMetrics` cost split formula exact (input/cached/cache_write/output) and stats counters update
- [~] Retention cleanup: `log_retention_days=0` skip; days>0 delete started_at < local start-of-day(now-days); task hourly + on setting change

### 2.9 Monitor (`/api/v1/monitor`, Auth)
- [~] `GET /tokens?dimension=group|key&start_date=&end_date=&limit=` (defaults/mirror parsing; strict YYYYMMDD real local date; max range mirror Go; invalid → 400 messages) — `MonitorTokenResponse` summary/series/days fill missing dates, series sorted total_tokens desc, limit truncation, dimensions validation
- [~] `GET /channel-status?days=7&limit=60` (days 1..90, limit 1..120 default 60) — `ChannelStatusMonitorResult` cards: auto-discovery mode vs manual targets, dismissed handling, metrics (availability, latency p50/p95, first token, speed, token breakdown, cost, health state operational/degraded/outage/nodata, recent error truncated/records), target fields
- [~] `PUT /channel-status/targets` — `{targets:[{channel_id,model_name,label?}]}` max 100, dedupe, label ≤48, errors 400 with message; returns `{targets}`
- [~] `PUT /channel-status/mode` — `{mode}` auto|manual else 400; returns `{discovery_mode}`
- [~] `POST /channel-status/delete` — `{channel_id,model_name}` removes fixed target or records dismissed timestamp with now (auto mode rebuild only on newer call); returns `{targets}`
- [~] `GET /clients?days=7` (1..90) — `ClientAnalyticsResult` summary, by type, by IP (mirror op)
- [~] Monitor daily stats aggregation (`stats_group_dailies`, `stats_key_dailies`) + backfill from `request_logs` once (`stats_monitor_backfilled`)
- [~] Site model hourly stats aggregation + backfill (`stats_site_model_backfilled`)

### 2.10 Proxy (`/api/v1/proxy`, Auth) — see spec §10
- [x] `GET /engine/status`
- [x] `PUT /engine/config` (RequireJSON)
- [x] `POST /engine/restart`
- [x] `GET /subscriptions`
- [x] `POST /subscriptions` (RequireJSON)
- [x] `PUT /subscriptions/:id` (RequireJSON)
- [x] `DELETE /subscriptions/:id`
- [x] `POST /subscriptions/:id/refresh`
- [x] `GET /nodes`
- [x] `POST /nodes/test` (RequireJSON)
- [x] Clash parser node types: ss, vmess, vless, trojan, hysteria2/hy2, tuic, socks5, http/https; base64 YAML; subscription-userinfo; stable node key collision; region classification; skipped count; outbound JSON shape compatible with sing-box
- [x] sing-box config generation deterministic; reject fallback; urltest groups derivation; legacy DNS switch; placeholder inbound/outbound; auth_user scheme
- [~] Manager ApplyConfig states/actions: stopped/standby/unchanged/sighup/restart/error; check pre-flight; rollback on check fail; TCP ready wait; supervisor auto-restart backoff; recent logs redaction; version probe legacy DNS
- [~] Subprocess lifecycle: setsid + Pdeathsig; process group SIGTERM→3s→SIGKILL; no zombies (reap); shutdown stop; Windows dev fallback
- [~] ResolveEffectiveProxy priority + legacy derivation + fallback chain fail/group/direct + group auth user parsing + URL building
- [x] rhttp LRU pool cap 128, loopback port reset, direct/system/manual proxy clients, no env proxy for direct, no timeout on SSE client
- [~] Proxy auto-refresh task every 5m
- [x] Sanitization of URL credentials, singbox password, subscription URL in errors/logs; masked_url format; outbound_json never exposed

### 2.11 Sites (`/api/v1/site`, Auth) — see spec §11
- [x] `GET /list`
- [x] `GET /archived`
- [~] `POST /import/all-api-hub`
- [~] `POST /import/metapi`
- [x] `POST /account/sync/:id`
- [~] `POST /account/checkin/:id`
- [~] `POST /sync-all`
- [~] `POST /checkin-all`
- [~] `GET /last-sync-time`
- [~] `GET /last-checkin-time`
- [~] `GET /:id/available-models`
- [x] `POST /create`
- [~] `POST /update`
- [~] `POST /enable`
- [x] `POST /detect`
- [~] `POST /batch`
- [~] `POST /batch/edit`
- [x] `POST /account/create`
- [~] `POST /account/update`
- [~] `POST /account/enable`
- [x] `DELETE /delete/:id`
- [~] `POST /archive/:id`
- [~] `POST /restore/:id`
- [~] `DELETE /account/delete/:id`
- [~] Site DTOs & hidden fields (`proxy`, `site_proxy`, `use_system_proxy`, `account_proxy`), presence flags semantics, validation messages
- [~] Site import parsers (`all-api-hub`, `metapi`) incl. error codes/params
- [x] Platform detection hints/title/status endpoint
- [x] Sync flows per platform: management (login/refresh/cookie/New-Api-User header discovery, tokens/groups/models/balance/checkin), sub2api (login/refresh envelope, tokens/groups/models/balance/checkin), direct API (models endpoint); token sanitization; manual override preservation; status/substatus fields/messages; balance/used/today_income
- [x] Projection: channels/keys/models/grants/bindings create/update/disable/delete; naming/uniquify; route type buckets; split channel logic; proxy flags; preserved user settings; auto-group application (#105); system-paused handling; price sync
- [~] Create token flows (management, anyrouter, sub2api)
- [~] Random checkin schedule (`next_auto_checkin_at`, interval/window), already-checked-in detection, skipped/failed classification
- [~] Cloudflare protection detection + Retry-After wait + skip siblings; batch summary behavior
- [~] Sanitization of site errors/messages (tokens/passwords/URLs not leaked)

### 2.12 Site-Channel (`/api/v1/site-channel`, Auth)
- [x] `GET /list?include_history=`
- [~] `GET /:siteId`
- [x] `GET /:siteId/account/:accountId`
- [~] `GET /:siteId/account/:accountId/model-history`
- [~] `POST /:siteId/account/:accountId/keys` (RequireJSON)
- [~] `PUT /:siteId/account/:accountId/source-keys` (RequireJSON)
- [~] `PUT /:siteId/account/:accountId/group-projection` (RequireJSON)
- [~] `PUT /:siteId/account/:accountId/model-routes` (RequireJSON)
- [~] `PUT /:siteId/account/:accountId/model-disabled` (RequireJSON)
- [~] `PUT /:siteId/account/:accountId/projected-channel-settings` (RequireJSON)
- [~] `POST /:siteId/account/:accountId/manual-models` (RequireJSON)
- [~] `POST /:siteId/account/:accountId/manual-models/delete` (RequireJSON)
- [~] `POST /:siteId/account/:accountId/model-routes/reset` (RequireJSON)
- [~] All site-channel DTOs (Card/Account/Group/SourceKey/ProjectedChannelSettings/ProjectedKey/SiteChannelModel/History) exact field names/omitempty
- [~] Mutation reprojects account and error status mapping (`siteChannelMutationErrorStatus`)

### 2.13 Relay (`/v1`, APIKeyAuth) — see spec §8
- [x] `POST /v1/chat/completions`
- [~] `POST /v1/responses`
- [~] `GET /v1/responses` (WebSocket ingress; ws_mode auto/off upstream WS fallback; frames protocol; error events; session/turn semantics)
- [~] `POST /v1/messages`
- [x] `POST /v1/images/generations`
- [x] `POST /v1/images/edits`
- [x] `POST /v1/images/variations`
- [x] Group/model resolution: `GroupGetByNameForRelay` (nested expansion, availability)
- [~] Protocol candidates & fallback order: passthrough if supported; converted declared order; mainstream fallback chat/response/anthropic; learned compat cache TTL 30m + reset on channel update/delete
- [~] Passthrough request building: model rewrite; stream_options.include_usage (OpenAI Chat stream); channel ParamOverride merge; CustomHeader with `{client_header:name}` placeholder; base URL + protocol path; auth header replacement; skip/forward headers per Go
- [~] Converted request building: OpenAI Chat ↔ Responses ↔ Anthropic (system prompts, developer role, tools, tool_choice, max tokens mapping, reasoning effort, images, video placeholders conversion/restore, stop sequences, response_format, metadata); validation errors 400
- [~] Upstream send: non-stream timeout `MemberNonStreamResponseTimeoutSeconds`, stream first-event timeout `MemberStreamFirstEventTimeoutSeconds`; round cancellation token; error status classification (protocol incompatibility vs member failure); upstream error capture
- [~] Response non-stream: passthrough headers; Content-Type default application/json; usage extraction & conversion; stats updates; replay store; mark committed/succeeded; client write error → canceled/failed
- [~] Response stream: zero-buffer SSE forwarding frame-by-frame with flush; event encoding (id/event/data lines); terminal event detection per protocol; `[DONE]` for OpenAI Chat; stream read to end; upstream close on completion; aggregate usage/response body; stats success/failed; replay store; cancellation on client disconnect; output_chars + throttled publish 500ms
- [~] Error envelopes for each inbound protocol exact shape/status (see spec §13)
- [~] RequestState lifecycle & SSE JSON fields; interrup/cancel endpoints; in-memory bodies fallback; max finished 50
- [ ] Responses replay store (NOT implemented; see delivery report gaps): store turn on response ID (stream terminal before write), reconstruct previous_response_id chain, TTL 1h, sweeper, size cap, `previous_response_not_found` normalization
- [ ] Video conversion (NOT implemented; see delivery report gaps): detection in chat/messages/responses; placeholder tokens; restore in response; malformed video → 400 videoInputError; restore failure → 400 videoRestoreError
- [~] Reasoning effort extraction & effective override across passthrough/converted; reset per round; log `client_reasoning_effort` vs `reasoning_effort`
- [~] Client info extraction: IP precedence, client type classification, UA truncation, stored in log
- [~] Log capture: sensitive header redaction, URL sanitization, truncation, upstream raw body capture
- [x] Retry/failover/cooldown/affinity/load-balance/manual selection with key concurrency limiter; max total attempts; retry interval wait; capacity wait without attempt count
- [~] Channel schedule availability respected during selection
- [x] Image generations JSON validation/413/400; edits/variations multipart parse + bodycache + model probe + streaming model rewrite + boundary preservation + rewind retries; response streaming/headers/no-buffer; usage scanner JSON/SSE; error mapping 413/400/404/503/502; image logs placeholders; stats updates
- [x] Client disconnect cancellation: upstream closed promptly, no FD/memory leak, request log status canceled (local mock test)

### 2.14 Update (`/api/v1/update`, Auth)
- [x] `GET /api/v1/update` — latest release info (mirror `internal/update/update.go` source/repo/fields/error)
- [x] `GET /api/v1/update/now-version` — `"v0.13.13"` (version string)
- [x] `POST /api/v1/update` — self-update core behavior (mirror; safe failure messages)

### 2.15 Static & SPA
- [x] Serve embedded `static/out` (rust-embed); `/assets/*` immutable cache; others `no-cache`; gzip `.gz` negotiation with `Content-Encoding` + `Vary`; inflate fallback for non-gzip clients if only `.gz` exists; MIME types
- [~] `/api/*` paths bypass static handler; unmatched non-API path → `index.html` (SPA fallback); 404 for missing static asset? (mirror Go: falls through to gin 404)
- [x] Index/asset requests match Go responses (status/content-type/cache-control)

### 2.16 CORS
- [~] AllowCredentials; methods GET/POST/PUT/DELETE/OPTIONS; allow headers `*`; expose `Content-Disposition`; origin allow logic from `cors_allow_origins` (empty deny, `*` allow, comma list origin or host match; trailing slash trim)
- [~] Preflight OPTIONS handled without hitting handlers/auth

---

## 3. Background Tasks (see spec §9)
- [~] `price_update` interval dynamic, runOnStart true
- [~] `stats_save` interval dynamic, persistence of total/daily/hourly/channels/models/keys/apikeys + monitor dailies, dirty restore on failure
- [~] `log_cleanup` hourly, runtime retention
- [~] `proxy_subscription_refresh` every 5m, per-sub due check
- [~] `site_sync` dynamic hours (default 12), runOnStart
- [~] `site_checkin` dynamic hours (default 24), runOnStart
- [~] Backfill tasks: `StatsSiteModelBackfill`, `StatsMonitorBackfill`
- [~] Task `Update` semantics (0 removes, >0 reschedules); setting change hooks
- [~] Shutdown flush/save order; request log flush; proxy stop; DB close

---

## 4. Frontend Integration Contract (verify against `web/src/api/*.ts`)
- [x] `apiRequest` expects `{data}` envelope and `message` on error; all endpoints above return matching shapes
- [~] SSE endpoints consumed via `EventSource`/`fetch` stream with credentials: `/api/v1/group/events`, `/api/v1/log/overview/stream`
- [~] Cookie auth (`credentials: include`), path-relative base support (reverse proxy subpath)
- [~] Proxy UI selector fields: `nodes`/`groups`/engine status; channel/key proxy_mode/target/fallback fields
- [~] Monitor UI fields: channel-status cards/records/detail, mode toggle, delete, clients, tokens
- [~] Site/site-channel UI fields incl. history, projected channels, source keys
- [~] Log UI fields: live SSE state, list filters, summary buckets/days, detail bodies, action targets, stop, clear/cleanup
- [~] Backup UI: JSON/ZIP export options; multipart import; result rows_affected
- [~] Update UI: latest/now-version/update

---

## 5. Gate Evidence
- [x] Gate 0: spec + checklist complete (this phase)
- [x] Gate 1: `cargo check`, `cargo clippy --all-targets -- -D warnings`, `cargo test` green; real DB snapshot CRUD 100%
- [~] Gate 2: all checklist items checked; local tests green (mock upstream JSON/SSE-chunks/mid-stream-drop/5xx-retry/multipart); JSON DTO parity vs Go golden — core relay/image/CRUD/proxy/sitesync verified; remaining advanced parity items listed below
- [x] Gate 3: Linux release binary; `/opt/octonexus-beta/` deploy; `octonexus-beta.service` active; journal clean; `https://beta.yangonly.com/` index + health 200; SSE no buffering; ports isolated
- [x] Gate 4: E2E suite (frontend/admin CRUD, non-stream+SSE TTFB/order/[DONE]/disconnect + logs/billing, images 3 endpoints, proxy exit IP distinct per Key, sitesync sync/dry-run+regex, resource benchmark RSS/FD/process vs Go) all pass; no 5xx; no leaks/zombies
- [x] Phase 5: any failure fixed via root-cause loop (3-round circuit breaker)
- [x] Phase 6: secret scan clean; delivery report with metrics, run/rollback commands, bugs fixed
