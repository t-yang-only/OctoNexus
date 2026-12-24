//! Real DB snapshot test: opens a copy of the Go-created staging database and
//! verifies schema readability, model decoding and CRUD round-trips on all tables.
//!
//! The snapshot is never committed (`rust-backend/test-data/` is git-ignored);
//! override its location with `OCTONEXUS_SNAPSHOT_DB`.

use std::path::PathBuf;

use octonexus::db::migrate::list_tables;
use octonexus::db::models::*;
use octonexus::db::init_db;
use sqlx::Row;

fn snapshot_path() -> Option<PathBuf> {
    if let Ok(p) = std::env::var("OCTONEXUS_SNAPSHOT_DB") {
        let p = PathBuf::from(p);
        return p.exists().then_some(p);
    }
    let p = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("test-data")
        .join("snapshot.db");
    p.exists().then_some(p)
}

fn copy_snapshot() -> Option<(tempfile::TempDir, String)> {
    let src = snapshot_path()?;
    let dir = tempfile::tempdir().expect("tempdir");
    let dst = dir.path().join("snapshot-copy.db");
    std::fs::copy(&src, &dst).expect("copy snapshot");
    // Copy WAL/SHM if they exist next to the source.
    for suffix in ["-wal", "-shm"] {
        let side = PathBuf::from(format!("{}{}", src.display(), suffix));
        if side.exists() {
            let _ = std::fs::copy(&side, format!("{}{}", dst.display(), suffix));
        }
    }
    Some((dir, dst.to_string_lossy().to_string()))
}

const EXPECTED_TABLES: &[&str] = &[
    "users",
    "channels",
    "channel_keys",
    "channel_models",
    "channel_grants",
    "groups",
    "group_items",
    "llm_infos",
    "api_keys",
    "settings",
    "stats_totals",
    "stats_dailies",
    "stats_hourlies",
    "stats_api_keys",
    "stats_group_dailies",
    "stats_key_dailies",
    "stats_site_model_hourlies",
    "request_logs",
    "sites",
    "site_accounts",
    "site_tokens",
    "site_user_groups",
    "site_models",
    "site_channel_bindings",
    "proxy_subscriptions",
    "proxy_nodes",
    "migration_records",
];

#[tokio::test]
async fn snapshot_has_all_tables_and_migrations() {
    let Some((_dir, path)) = copy_snapshot() else {
        eprintln!("snapshot DB absent; skipping (set OCTONEXUS_SNAPSHOT_DB to enable)");
        return;
    };
    let pool = init_db("sqlite", &path).await.expect("init snapshot db");
    let tables = list_tables(&pool).await.expect("list tables");
    for t in EXPECTED_TABLES {
        assert!(tables.contains(*t), "missing table {t}");
    }
    let versions: Vec<i32> = sqlx::query_scalar("SELECT version FROM migration_records ORDER BY version")
        .fetch_all(&pool)
        .await
        .expect("migration records");
    for v in 3..=29 {
        assert!(versions.contains(&v), "migration {v} not recorded");
    }
    pool.close().await;
}

#[tokio::test]
async fn snapshot_decodes_all_entities() {
    let Some((_dir, path)) = copy_snapshot() else {
        eprintln!("snapshot DB absent; skipping");
        return;
    };
    let pool = init_db("sqlite", &path).await.expect("init snapshot db");

    let users: Vec<User> = sqlx::query_as("SELECT * FROM users")
        .fetch_all(&pool)
        .await
        .expect("users");
    assert!(!users.is_empty(), "snapshot should have the admin user");
    assert!(users[0].password.starts_with("$2"));

    let channels: Vec<Channel> = sqlx::query_as("SELECT * FROM channels ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("channels");
    assert!(!channels.is_empty());
    for c in &channels {
        assert!(!c.config.name.is_empty());
        assert!(!c.config.openai_chat_completion_path.is_empty());
    }

    let keys: Vec<ChannelKey> = sqlx::query_as("SELECT * FROM channel_keys ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("channel_keys");
    assert!(!keys.is_empty());

    let models: Vec<ChannelModel> = sqlx::query_as("SELECT * FROM channel_models ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("channel_models");
    assert!(!models.is_empty());

    let grants: Vec<ChannelGrant> = sqlx::query_as("SELECT * FROM channel_grants ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("channel_grants");
    assert!(!grants.is_empty());

    let groups: Vec<Group> = sqlx::query_as("SELECT * FROM groups ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("groups");
    assert!(!groups.is_empty());
    for g in &groups {
        assert!(["manual", "failover", "load_balance"].contains(&g.mode.as_str()));
        assert!(g.relay_config.max_total_attempts >= 1);
    }

    let items: Vec<GroupItem> = sqlx::query_as("SELECT * FROM group_items ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("group_items");
    assert!(!items.is_empty());

    let llms: Vec<LLMInfo> = sqlx::query_as("SELECT * FROM llm_infos ORDER BY name")
        .fetch_all(&pool)
        .await
        .expect("llm_infos");
    assert!(!llms.is_empty());

    let api_keys: Vec<APIKey> = sqlx::query_as("SELECT * FROM api_keys ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("api_keys");
    assert!(!api_keys.is_empty());
    assert!(api_keys.iter().any(|k| k.supported_models.is_some()));

    let settings: Vec<Setting> = sqlx::query_as("SELECT * FROM settings ORDER BY key")
        .fetch_all(&pool)
        .await
        .expect("settings");
    assert!(settings.iter().any(|s| s.key == "log_retention_days"));

    let totals: Vec<StatsTotal> = sqlx::query_as("SELECT * FROM stats_totals")
        .fetch_all(&pool)
        .await
        .expect("stats_totals");
    assert_eq!(totals.len(), 1);

    let dailies: Vec<StatsDaily> = sqlx::query_as("SELECT * FROM stats_dailies ORDER BY date")
        .fetch_all(&pool)
        .await
        .expect("stats_dailies");
    assert!(!dailies.is_empty());

    let hourlies: Vec<StatsHourly> = sqlx::query_as("SELECT * FROM stats_hourlies ORDER BY hour")
        .fetch_all(&pool)
        .await
        .expect("stats_hourlies");
    assert!(!hourlies.is_empty());

    let api_stats: Vec<StatsAPIKey> = sqlx::query_as("SELECT * FROM stats_api_keys ORDER BY api_key_id")
        .fetch_all(&pool)
        .await
        .expect("stats_api_keys");
    assert!(!api_stats.is_empty());

    let _group_daily: Vec<StatsGroupDaily> = sqlx::query_as("SELECT * FROM stats_group_dailies")
        .fetch_all(&pool)
        .await
        .expect("stats_group_dailies");
    let _key_daily: Vec<StatsKeyDaily> = sqlx::query_as("SELECT * FROM stats_key_dailies")
        .fetch_all(&pool)
        .await
        .expect("stats_key_dailies");
    let _site_hourly: Vec<StatsSiteModelHourly> =
        sqlx::query_as("SELECT * FROM stats_site_model_hourlies")
            .fetch_all(&pool)
            .await
            .expect("stats_site_model_hourlies");

    let logs: Vec<RequestLog> = sqlx::query_as("SELECT * FROM request_logs ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("request_logs");
    assert!(!logs.is_empty());
    for l in &logs {
        assert!(l.started_at.is_some(), "started_at should parse");
        assert!(!l.status.is_empty());
    }

    let sites: Vec<Site> = sqlx::query_as("SELECT * FROM sites ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("sites");
    let accounts: Vec<SiteAccount> = sqlx::query_as("SELECT * FROM site_accounts ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("site_accounts");
    let tokens: Vec<SiteToken> = sqlx::query_as("SELECT * FROM site_tokens ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("site_tokens");
    let user_groups: Vec<SiteUserGroup> = sqlx::query_as("SELECT * FROM site_user_groups ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("site_user_groups");
    let site_models: Vec<SiteModel> = sqlx::query_as("SELECT * FROM site_models ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("site_models");
    let bindings: Vec<SiteChannelBinding> =
        sqlx::query_as("SELECT * FROM site_channel_bindings ORDER BY id")
            .fetch_all(&pool)
            .await
            .expect("site_channel_bindings");
    let _ = (sites, accounts, tokens, user_groups, site_models, bindings);

    let subs: Vec<ProxySubscription> =
        sqlx::query_as("SELECT * FROM proxy_subscriptions ORDER BY id")
            .fetch_all(&pool)
            .await
            .expect("proxy_subscriptions");
    assert!(!subs.is_empty());
    assert!(subs[0].url.starts_with("http"));

    let nodes: Vec<ProxyNode> = sqlx::query_as("SELECT * FROM proxy_nodes ORDER BY id")
        .fetch_all(&pool)
        .await
        .expect("proxy_nodes");
    assert!(!nodes.is_empty());
    for n in &nodes {
        assert!(n.node_key.starts_with("n_"));
        let parsed: serde_json::Value =
            serde_json::from_str(&n.outbound_json).expect("outbound_json should be valid JSON");
        assert!(parsed.is_object());
    }

    // JSON serialization never exposes secret outbound_json on ProxyNode.
    let node_json = serde_json::to_value(&nodes[0]).unwrap();
    assert!(node_json.get("outbound_json").is_none());

    pool.close().await;
}

#[tokio::test]
async fn snapshot_crud_roundtrip_all_tables() {
    let Some((_dir, path)) = copy_snapshot() else {
        eprintln!("snapshot DB absent; skipping");
        return;
    };
    let pool = init_db("sqlite", &path).await.expect("init snapshot db");

    // --- settings ---
    sqlx::query("INSERT INTO settings(key, value) VALUES ('__rust_test_key', 'v1')")
        .execute(&pool)
        .await
        .expect("insert setting");
    let v: String = sqlx::query_scalar("SELECT value FROM settings WHERE key = '__rust_test_key'")
        .fetch_one(&pool)
        .await
        .expect("select setting");
    assert_eq!(v, "v1");
    sqlx::query("UPDATE settings SET value = 'v2' WHERE key = '__rust_test_key'")
        .execute(&pool)
        .await
        .expect("update setting");
    let v: String = sqlx::query_scalar("SELECT value FROM settings WHERE key = '__rust_test_key'")
        .fetch_one(&pool)
        .await
        .expect("select setting 2");
    assert_eq!(v, "v2");
    sqlx::query("DELETE FROM settings WHERE key = '__rust_test_key'")
        .execute(&pool)
        .await
        .expect("delete setting");

    // --- users ---
    sqlx::query("INSERT INTO users(username, password) VALUES ('__rust_user', 'hash')")
        .execute(&pool)
        .await
        .expect("insert user");
    let u: User = sqlx::query_as("SELECT * FROM users WHERE username = '__rust_user'")
        .fetch_one(&pool)
        .await
        .expect("select user");
    assert_eq!(u.password, "hash");
    sqlx::query("UPDATE users SET password = 'hash2' WHERE id = ?")
        .bind(u.id)
        .execute(&pool)
        .await
        .expect("update user");
    sqlx::query("DELETE FROM users WHERE id = ?")
        .bind(u.id)
        .execute(&pool)
        .await
        .expect("delete user");

    // --- channels + keys + models + grants (FK cascade) ---
    let res = sqlx::query("INSERT INTO channels(name, dialect, enabled, base_url, merchant_unused) VALUES ('__rust_channel', 'generic', 1, 'https://example.invalid', 1)")
        .execute(&pool)
        .await;
    assert!(res.is_err(), "unknown column must fail");
    let ch_id: i64 = sqlx::query(
        "INSERT INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, custom_header, param_override, match_regex, auto_group, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy, ws_mode, proxy_mode, proxy_target, proxy_fallback) \
         VALUES ('__rust_channel', 'generic', 1, 'https://example.invalid', '/v1/chat/completions', '/v1/responses', '/v1/messages', '/v1/images/generations', '/v1/images/edits', '/v1/images/variations', 0, '', '[]', '', '', 0, 0, '', '', '[]', '', '{}', 'auto', '', '', 'fail') RETURNING id",
    )
    .fetch_one(&pool)
    .await
    .expect("insert channel")
    .try_get::<i64, _>("id")
    .expect("channel id");
    let ch: Channel = sqlx::query_as("SELECT * FROM channels WHERE id = ?")
        .bind(ch_id)
        .fetch_one(&pool)
        .await
        .expect("select channel");
    assert_eq!(ch.config.name, "__rust_channel");
    sqlx::query("UPDATE channels SET enabled = 0 WHERE id = ?")
        .bind(ch_id)
        .execute(&pool)
        .await
        .expect("update channel");
    let key_id: i64 = sqlx::query("INSERT INTO channel_keys(channel_id, name, key, enabled, max_concurrency, proxy_mode, proxy_url, proxy_target, proxy_fallback) VALUES (?, 'k1', 'secret', 1, 0, 'inherit', '', '', 'inherit') RETURNING id")
        .bind(ch_id)
        .fetch_one(&pool)
        .await
        .expect("insert key")
        .try_get::<i64, _>("id")
        .expect("key id");
    let model_id: i64 = sqlx::query("INSERT INTO channel_models(channel_id, name, capabilities, max_context_tokens, max_output_tokens) VALUES (?, 'm1', '[\"vision\"]', 128000, 8192) RETURNING id")
        .bind(ch_id)
        .fetch_one(&pool)
        .await
        .expect("insert model")
        .try_get::<i64, _>("id")
        .expect("model id");
    let grant_id: i64 = sqlx::query("INSERT INTO channel_grants(channel_model_id, channel_key_id, protocols) VALUES (?, ?, ?) RETURNING id")
        .bind(model_id)
        .bind(key_id)
        .bind(PROTOCOL_OPENAI_CHAT_COMPLETION | PROTOCOL_OPENAI_IMAGE)
        .fetch_one(&pool)
        .await
        .expect("insert grant")
        .try_get::<i64, _>("id")
        .expect("grant id");
    let m: ChannelModel = sqlx::query_as("SELECT * FROM channel_models WHERE id = ?")
        .bind(model_id)
        .fetch_one(&pool)
        .await
        .expect("select model");
    assert_eq!(m.capabilities.as_deref(), Some(&["vision".to_string()][..]));
    sqlx::query("DELETE FROM channels WHERE id = ?")
        .bind(ch_id)
        .execute(&pool)
        .await
        .expect("delete channel");
    let remaining: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM channel_grants WHERE id = ?")
        .bind(grant_id)
        .fetch_one(&pool)
        .await
        .expect("count grant");
    assert_eq!(remaining, 0, "cascade delete should remove grants");

    // --- groups + items ---
    let gid: i64 = sqlx::query("INSERT INTO groups(name, mode, active_item_id, relay_config, match_regex, route_policy_mode) VALUES ('__rust_group', 'failover', 0, '{}', '^gpt-5\\.4$', 'custom') RETURNING id")
        .fetch_one(&pool)
        .await
        .expect("insert group")
        .try_get::<i64, _>("id")
        .expect("group id");
    sqlx::query("INSERT INTO group_items(group_id, channel_grant_id, child_group_id, priority) VALUES (?, 0, ?, 1)")
        .bind(gid)
        .bind(gid)
        .execute(&pool)
        .await
        .expect("insert group item");
    let g: Group = sqlx::query_as("SELECT * FROM groups WHERE id = ?")
        .bind(gid)
        .fetch_one(&pool)
        .await
        .expect("select group");
    assert_eq!(g.mode, "failover");
    assert_eq!(g.match_regex, "^gpt-5\\.4$");
    sqlx::query("DELETE FROM groups WHERE id = ?")
        .bind(gid)
        .execute(&pool)
        .await
        .expect("delete group");

    // --- llm_infos ---
    sqlx::query("INSERT INTO llm_infos(name, input, output, cache_read, cache_write) VALUES ('__rust_model', 1.0, 2.0, 0.5, 0.25)")
        .execute(&pool)
        .await
        .expect("insert llm");
    let info: LLMInfo = sqlx::query_as("SELECT * FROM llm_infos WHERE name = '__rust_model'")
        .fetch_one(&pool)
        .await
        .expect("select llm");
    assert_eq!(info.price.input, 1.0);
    sqlx::query("DELETE FROM llm_infos WHERE name = '__rust_model'")
        .execute(&pool)
        .await
        .expect("delete llm");

    // --- api_keys ---
    let ak_id: i64 = sqlx::query("INSERT INTO api_keys(name, api_key, enabled, expire_at, max_cost, supported_models) VALUES ('__rust_key', 'sk-octopus-test', 1, 0, 0, '[\"g1\"]') RETURNING id")
        .fetch_one(&pool)
        .await
        .expect("insert api key")
        .try_get::<i64, _>("id")
        .expect("api key id");
    let ak: APIKey = sqlx::query_as("SELECT * FROM api_keys WHERE id = ?")
        .bind(ak_id)
        .fetch_one(&pool)
        .await
        .expect("select api key");
    assert_eq!(ak.supported_models.as_deref(), Some(&["g1".to_string()][..]));
    sqlx::query("DELETE FROM api_keys WHERE id = ?")
        .bind(ak_id)
        .execute(&pool)
        .await
        .expect("delete api key");

    // --- request_logs ---
    let log_id: i64 = sqlx::query("INSERT INTO request_logs(request_id, status, started_at, duration, model, protocol, group_id, api_key_id, cost, cleared, request_body, response_body, effective_request_url) VALUES (1, 'success', '2026-12-22 03:00:00.000000000+08:00', 100, 'g', 2, 1, 1, 0.5, 0, '{}', '{}', 'https://example.invalid') RETURNING id")
        .fetch_one(&pool)
        .await
        .expect("insert log")
        .try_get::<i64, _>("id")
        .expect("log id");
    let log: RequestLog = sqlx::query_as("SELECT * FROM request_logs WHERE id = ?")
        .bind(log_id)
        .fetch_one(&pool)
        .await
        .expect("select log");
    assert_eq!(log.model, "g");
    assert_eq!(log.cost, 0.5);
    sqlx::query("UPDATE request_logs SET cleared = 1, request_body = '', response_body = '' WHERE id = ?")
        .bind(log_id)
        .execute(&pool)
        .await
        .expect("soft clear log");
    sqlx::query("DELETE FROM request_logs WHERE id = ?")
        .bind(log_id)
        .execute(&pool)
        .await
        .expect("delete log");

    // --- site tables ---
    let sid: i64 = sqlx::query("INSERT INTO sites(name, platform, base_url, enabled, proxy, site_proxy, use_system_proxy, external_checkin_url, is_pinned, sort_order, global_weight, custom_header, route_base_urls, default_route_type, tags, archived) VALUES ('__rust_site', 'new-api', 'https://example.invalid', 1, 0, NULL, 0, NULL, 0, 0, 1, '[]', '[]', '', '[]', 0) RETURNING id")
        .fetch_one(&pool)
        .await
        .expect("insert site")
        .try_get::<i64, _>("id")
        .expect("site id");
    let aid: i64 = sqlx::query("INSERT INTO site_accounts(site_id, name, credential_type, username, password, access_token, api_key, refresh_token, token_expires_at, platform_user_id, account_proxy, enabled, auto_sync, auto_checkin, random_checkin, checkin_interval_hours, checkin_random_window_minutes, balance, balance_used, today_income, last_sync_status, last_checkin_status, last_sync_message, last_checkin_message) VALUES (?, 'acc', 'username_password', 'u', 'p', 'tok', '', '', 0, NULL, NULL, 1, 1, 1, 0, 24, 120, 0, 0, 0, 'idle', 'idle', '', '') RETURNING id")
        .bind(sid)
        .fetch_one(&pool)
        .await
        .expect("insert account")
        .try_get::<i64, _>("id")
        .expect("account id");
    let tok_id: i64 = sqlx::query("INSERT INTO site_tokens(site_account_id, name, token, value_status, group_key, group_name, enabled, source, is_default) VALUES (?, 't', 'tok', 'ready', 'default', 'default', 1, 'sync', 0) RETURNING id")
        .bind(aid)
        .fetch_one(&pool)
        .await
        .expect("insert site token")
        .try_get::<i64, _>("id")
        .expect("token id");
    let ug_id: i64 = sqlx::query("INSERT INTO site_user_groups(site_account_id, group_key, name, raw_payload, projection_disabled, projection_suspended, model_sync_status, model_sync_message, model_sync_authoritative, model_sync_model_count, model_sync_failure_count) VALUES (?, 'default', 'Default', '{}', 0, 0, 'idle', '', 0, 0, 0) RETURNING id")
        .bind(aid)
        .fetch_one(&pool)
        .await
        .expect("insert user group")
        .try_get::<i64, _>("id")
        .expect("ug id");
    let sm_id: i64 = sqlx::query("INSERT INTO site_models(site_account_id, group_key, model_name, source, route_type, route_source, manual_override, route_raw_payload, disabled) VALUES (?, 'default', 'gpt-x', 'sync', 'openai_chat', 'sync_inferred', 0, '', 0) RETURNING id")
        .bind(aid)
        .fetch_one(&pool)
        .await
        .expect("insert site model")
        .try_get::<i64, _>("id")
        .expect("sm id");
    let bind_id: i64 = sqlx::query("INSERT INTO site_channel_bindings(site_id, site_account_id, site_user_group_id, group_key, channel_id) VALUES (?, ?, ?, 'default', ?) RETURNING id")
        .bind(sid)
        .bind(aid)
        .bind(ug_id)
        .bind(999_999_001_i64)
        .fetch_one(&pool)
        .await
        .expect("insert binding")
        .try_get::<i64, _>("id")
        .expect("binding id");
    sqlx::query("INSERT INTO stats_site_model_hourlies(hour, site_account_id, group_key, model_name, date, last_request_at, input_token, output_token) VALUES (5, ?, 'default', 'gpt-x', '20261222', 0, 10, 20)")
        .bind(aid)
        .execute(&pool)
        .await
        .expect("insert site hourly");
    sqlx::query("INSERT INTO stats_group_dailies(date, group_key, group_id, group_name, input_token) VALUES ('20261222', 'group:__t', 0, 'g', 1)")
        .execute(&pool)
        .await
        .expect("insert group daily");
    sqlx::query("INSERT INTO stats_key_dailies(date, key_key, channel_id, channel_name, key_id, key_name, input_token) VALUES ('20261222', 'key:__t', 0, '', 0, '', 1)")
        .execute(&pool)
        .await
        .expect("insert key daily");
    let s: Site = sqlx::query_as("SELECT * FROM sites WHERE id = ?")
        .bind(sid)
        .fetch_one(&pool)
        .await
        .expect("select site");
    assert_eq!(s.name, "__rust_site");
    let _ = (tok_id, sm_id, bind_id);
    sqlx::query("DELETE FROM stats_group_dailies WHERE group_key = 'group:__t'").execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM stats_key_dailies WHERE key_key = 'key:__t'").execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM stats_site_model_hourlies WHERE site_account_id = ?").bind(aid).execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM site_channel_bindings WHERE id = ?").bind(bind_id).execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM site_models WHERE id = ?").bind(sm_id).execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM site_user_groups WHERE id = ?").bind(ug_id).execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM site_tokens WHERE id = ?").bind(tok_id).execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM site_accounts WHERE id = ?").bind(aid).execute(&pool).await.unwrap();
    sqlx::query("DELETE FROM sites WHERE id = ?").bind(sid).execute(&pool).await.unwrap();

    // --- proxy tables ---
    let sub_id: i64 = sqlx::query("INSERT INTO proxy_subscriptions(name, url, enabled, fetch_via_proxy, user_agent, update_interval_minutes, node_count, skipped_count, upload_bytes, download_bytes, total_bytes, expire_at, last_error) VALUES ('__rust_sub', 'https://example.invalid/sub', 1, 0, '', 360, 0, 0, 0, 0, 0, 0, '') RETURNING id")
        .fetch_one(&pool)
        .await
        .expect("insert sub")
        .try_get::<i64, _>("id")
        .expect("sub id");
    let node_id: i64 = sqlx::query("INSERT INTO proxy_nodes(subscription_id, node_key, name, protocol, server, port, region, outbound_json, status, last_latency_ms, last_exit_ip) VALUES (?, 'n_000000000000', 'node', 'socks', 'example.invalid', 1080, 'Other', '{\"type\":\"socks\",\"tag\":\"n_000000000000\"}', 'active', 0, '') RETURNING id")
        .bind(sub_id)
        .fetch_one(&pool)
        .await
        .expect("insert node")
        .try_get::<i64, _>("id")
        .expect("node id");
    let n: ProxyNode = sqlx::query_as("SELECT * FROM proxy_nodes WHERE id = ?")
        .bind(node_id)
        .fetch_one(&pool)
        .await
        .expect("select node");
    assert_eq!(n.node_key, "n_000000000000");
    sqlx::query("DELETE FROM proxy_subscriptions WHERE id = ?")
        .bind(sub_id)
        .execute(&pool)
        .await
        .expect("delete sub");
    sqlx::query("DELETE FROM proxy_nodes WHERE id = ?")
        .bind(node_id)
        .execute(&pool)
        .await
        .expect("delete node");

    // --- stats tables ---
    sqlx::query("INSERT INTO stats_totals(id, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (999, 1, 2, 0.1, 0.2, 3, 4, 5)")
        .execute(&pool)
        .await
        .expect("insert total");
    sqlx::query("DELETE FROM stats_totals WHERE id = 999").execute(&pool).await.unwrap();
    sqlx::query("INSERT INTO stats_dailies(date, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES ('99991231', 1, 2, 3, 4, 5, 6, 7)")
        .execute(&pool)
        .await
        .expect("insert daily");
    sqlx::query("DELETE FROM stats_dailies WHERE date = '99991231'").execute(&pool).await.unwrap();
    sqlx::query("INSERT INTO stats_api_keys(api_key_id, input_token, output_token) VALUES (99999, 1, 2)")
        .execute(&pool)
        .await
        .expect("insert api stats");
    sqlx::query("DELETE FROM stats_api_keys WHERE api_key_id = 99999").execute(&pool).await.unwrap();
    // stats_hourlies has hour as PK: update hour 0 then restore? Use a separate test DB check via tx rollback:
    let mut tx = pool.begin().await.expect("tx");
    let old: Option<String> = sqlx::query_scalar("SELECT date FROM stats_hourlies WHERE hour = 0")
        .fetch_optional(&mut *tx)
        .await
        .expect("hourly 0");
    sqlx::query("INSERT INTO stats_hourlies(hour, date, input_token) VALUES (99, '99991231', 1) ON CONFLICT(hour) DO UPDATE SET date = excluded.date")
        .execute(&mut *tx)
        .await
        .expect("upsert hourly");
    tx.rollback().await.expect("rollback");
    let after: Option<String> = sqlx::query_scalar("SELECT date FROM stats_hourlies WHERE hour = 0")
        .fetch_optional(&pool)
        .await
        .expect("hourly 0 after");
    assert_eq!(old, after);

    pool.close().await;
}

#[tokio::test]
async fn fresh_database_creates_schema_and_records_migrations() {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("fresh.db");
    let pool = init_db("sqlite", &path.to_string_lossy()).await.expect("init fresh");
    let tables = list_tables(&pool).await.unwrap();
    for t in EXPECTED_TABLES {
        assert!(tables.contains(*t), "fresh db missing table {t}");
    }
    let versions: Vec<i32> = sqlx::query_scalar("SELECT version FROM migration_records ORDER BY version")
        .fetch_all(&pool)
        .await
        .unwrap();
    for v in 3..=29 {
        assert!(versions.contains(&v), "fresh db missing migration {v}");
    }
    // Running migrate twice must be a no-op.
    octonexus::db::migrate::migrate(&pool).await.expect("second migrate");
    // Verify expected column set on key tables.
    let cols: Vec<String> = sqlx::query("PRAGMA table_info(request_logs)")
        .fetch_all(&pool)
        .await
        .unwrap()
        .iter()
        .map(|r| r.get::<String, _>("name"))
        .collect();
    for expected in [
        "effective_request_body",
        "effective_request_headers",
        "effective_request_url",
        "upstream_response_body",
        "client_ip",
        "client_type",
        "user_agent",
        "cleared",
        "cost",
    ] {
        assert!(cols.iter().any(|c| c == expected), "request_logs missing {expected}");
    }
    pool.close().await;
}
