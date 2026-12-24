//! Proxy pool operations (mirrors `internal/op/proxy_pool.go`):
//! subscriptions CRUD/refresh, node listing, batch exit-IP testing, engine config/sync.

use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

use chrono::{FixedOffset, Utc};
use serde::{Deserialize, Serialize};

use crate::db::models::*;
use crate::proxy_mode::*;
use crate::proxyengine::{ConfigOptions, Manager, ProxyGroup};
use crate::state::AppState;

pub const MAX_PROXY_BATCH_TEST_TARGETS: usize = 15;

#[derive(Debug, Clone, Serialize)]
pub struct ProxySubscriptionView {
    pub id: u32,
    pub name: String,
    pub masked_url: String,
    pub enabled: bool,
    pub fetch_via_proxy: bool,
    pub user_agent: String,
    pub update_interval_minutes: i32,
    pub node_count: i32,
    pub skipped_count: i32,
    pub upload_bytes: i64,
    pub download_bytes: i64,
    pub total_bytes: i64,
    pub expire_at: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_synced_at: Option<chrono::DateTime<chrono::FixedOffset>>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub last_error: String,
    pub referenced_channels: i32,
    pub referenced_keys: i32,
    pub created_at: Option<chrono::DateTime<chrono::FixedOffset>>,
    pub updated_at: Option<chrono::DateTime<chrono::FixedOffset>>,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct ProxySubscriptionInput {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub url: String,
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub fetch_via_proxy: Option<bool>,
    #[serde(default)]
    pub user_agent: String,
    #[serde(default)]
    pub update_interval_minutes: Option<i32>,
    #[serde(default)]
    pub refresh_now: bool,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct ProxyEngineConfigInput {
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub binary_path: Option<String>,
    #[serde(default)]
    pub listen_port: Option<i32>,
    #[serde(default)]
    pub urltest_interval: Option<String>,
}

#[derive(Debug, Clone, Serialize)]
pub struct ProxyNodeView {
    pub id: u32,
    pub subscription_id: u32,
    pub subscription_name: String,
    pub node_key: String,
    pub target: String,
    pub name: String,
    pub protocol: String,
    pub server: String,
    pub port: i32,
    pub region: String,
    pub status: String,
    pub last_latency_ms: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub last_exit_ip: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_checked_at: Option<chrono::DateTime<chrono::FixedOffset>>,
}

#[derive(Debug, Clone, Serialize)]
pub struct ProxyNodesPayload {
    pub nodes: Vec<ProxyNodeView>,
    pub groups: Vec<ProxyGroup>,
}

#[derive(Debug, Clone, Serialize)]
pub struct ProxyRefreshResult {
    pub subscription: ProxySubscriptionView,
    pub parsed_count: usize,
    pub skipped_count: i32,
    pub reload_action: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub warning: String,
}

pub fn resolve_proxy_data_dir(state: &AppState) -> String {
    let db_path = state.config.database.path.trim();
    if !db_path.is_empty() && db_path != ":memory:" {
        if let Some(parent) = std::path::Path::new(db_path).parent() {
            return parent.to_string_lossy().to_string();
        }
    }
    "./data".to_string()
}

pub fn get_proxy_manager(state: &AppState) -> Arc<Manager> {
    if let Ok(mut guard) = state.proxy_engine.lock() {
        if let Some(mgr) = guard.as_ref() {
            return mgr.clone();
        }
        let data_dir = resolve_proxy_data_dir(state);
        let mgr = Manager::new(&data_dir, None);
        *guard = Some(mgr.clone());
        return mgr;
    }
    // Fallback (should not happen unless mutex poisoned)
    Manager::new("./data", None)
}

pub fn get_singbox_listen_port(state: &AppState) -> i32 {
    state
        .setting_get_int(crate::settings::KEY_SINGBOX_LISTEN_PORT)
        .ok()
        .filter(|p| (1024..=65535).contains(p))
        .map(|p| p as i32)
        .unwrap_or(crate::settings::DEFAULT_SINGBOX_LISTEN_PORT)
}

pub fn get_singbox_url_test_interval(state: &AppState) -> String {
    state
        .setting_get_string(crate::settings::KEY_SINGBOX_URLTEST_INTERVAL)
        .unwrap_or_else(|_| crate::settings::DEFAULT_SINGBOX_URLTEST_INTERVAL.to_string())
}

pub async fn ensure_singbox_auth_password(state: &AppState) -> Result<String, String> {
    if let Ok(current) = state.setting_get_string(crate::settings::KEY_SINGBOX_AUTH_PASSWORD) {
        let trimmed = current.trim().to_string();
        if !trimmed.is_empty() {
            return Ok(trimmed);
        }
    }
    let secret = crate::auth::generate_random_hex(16);
    upsert_setting(state, crate::settings::KEY_SINGBOX_AUTH_PASSWORD, &secret).await?;
    Ok(secret)
}

pub async fn upsert_setting(state: &AppState, key: &str, value: &str) -> Result<(), String> {
    if state.setting_set(key, value).await.is_ok() {
        return Ok(());
    }
    sqlx::query("INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value")
        .bind(key)
        .bind(value)
        .execute(&state.db)
        .await
        .map_err(|e| format!("save setting {key}: {e}"))?;
    if let Ok(mut cache) = state.cache.write() {
        cache.settings.insert(key.to_string(), value.to_string());
    }
    Ok(())
}

pub async fn reload_proxy_node_cache(state: &AppState) -> Result<(), String> {
    let nodes: Vec<ProxyNode> = sqlx::query_as("SELECT * FROM proxy_nodes ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("load proxy nodes: {e}"))?;
    if let Ok(mut cache) = state.proxy_node_cache.write() {
        cache.clear();
        for n in nodes {
            cache.insert(n.node_key.clone(), n);
        }
    }
    Ok(())
}

async fn load_enabled_active_proxy_nodes(
    state: &AppState,
) -> Result<(Vec<ProxyNode>, BTreeMap<u32, String>), String> {
    let subs: Vec<ProxySubscription> = sqlx::query_as("SELECT * FROM proxy_subscriptions ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("load proxy subscriptions: {e}"))?;
    let mut enabled = std::collections::HashSet::new();
    let mut sub_names = BTreeMap::new();
    for s in &subs {
        sub_names.insert(s.id, s.name.clone());
        if s.enabled {
            enabled.insert(s.id);
        }
    }
    let all_nodes: Vec<ProxyNode> = sqlx::query_as("SELECT * FROM proxy_nodes ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("load proxy nodes: {e}"))?;
    let active = all_nodes
        .into_iter()
        .filter(|n| enabled.contains(&n.subscription_id) && n.status == PROXY_NODE_STATUS_ACTIVE)
        .collect();
    Ok((active, sub_names))
}

/// Startup init: ensure password, warm node cache, sync engine (warn-only on failure).
pub async fn proxy_pool_init(state: &AppState) -> Result<(), String> {
    ensure_singbox_auth_password(state).await?;
    if let Err(e) = reload_proxy_node_cache(state).await {
        tracing::warn!("proxy node cache warmup failed: {e}");
    }
    if let Err(e) = proxy_engine_sync(state).await {
        tracing::warn!("proxy engine initial sync: {e}");
    }
    Ok(())
}

pub async fn proxy_pool_stop(state: &AppState) -> Result<(), String> {
    let mgr = match state.proxy_engine.lock().ok().and_then(|g| g.clone()) {
        Some(m) => m,
        None => return Ok(()),
    };
    mgr.stop().await
}

pub async fn proxy_engine_status_payload(state: &AppState) -> serde_json::Value {
    let cfg_bin = state
        .setting_get_string(crate::settings::KEY_SINGBOX_BINARY_PATH)
        .unwrap_or_default();
    let enabled = state
        .setting_get_bool(crate::settings::KEY_SINGBOX_ENABLED)
        .unwrap_or(false);
    let port = get_singbox_listen_port(state);
    let interval = get_singbox_url_test_interval(state);
    let mgr = get_proxy_manager(state);
    let mut status = mgr.status(&cfg_bin).await;
    status.enabled = enabled;
    if status.listen_port == 0 {
        status.listen_port = port;
        status.listen_addr = format!("127.0.0.1:{port}");
    }
    serde_json::json!({
        "status": status,
        "configured_path": cfg_bin.trim(),
        "urltest_interval": interval,
    })
}

pub async fn proxy_engine_update_config(
    state: &AppState,
    input: &ProxyEngineConfigInput,
) -> Result<Option<crate::proxyengine::ApplyResult>, String> {
    if let Some(path) = &input.binary_path {
        let trimmed = path.trim().to_string();
        crate::settings::validate_setting(crate::settings::KEY_SINGBOX_BINARY_PATH, &trimmed)?;
        upsert_setting(state, crate::settings::KEY_SINGBOX_BINARY_PATH, &trimmed).await?;
    }
    if let Some(port) = input.listen_port {
        let s = port.to_string();
        crate::settings::validate_setting(crate::settings::KEY_SINGBOX_LISTEN_PORT, &s)?;
        upsert_setting(state, crate::settings::KEY_SINGBOX_LISTEN_PORT, &s).await?;
    }
    if let Some(interval) = &input.urltest_interval {
        let val = interval.trim().to_string();
        crate::settings::validate_setting(crate::settings::KEY_SINGBOX_URLTEST_INTERVAL, &val)?;
        upsert_setting(state, crate::settings::KEY_SINGBOX_URLTEST_INTERVAL, &val).await?;
    }
    if let Some(enabled) = input.enabled {
        upsert_setting(
            state,
            crate::settings::KEY_SINGBOX_ENABLED,
            if enabled { "true" } else { "false" },
        )
        .await?;
    }
    proxy_engine_sync(state).await.map(Some)
}

fn sanitize_text(state: &AppState, text: &str, extra: &[&str]) -> String {
    let pw = state.setting_get_string(crate::settings::KEY_SINGBOX_AUTH_PASSWORD).ok();
    sanitize_proxy_text(text, pw.as_deref(), extra)
}

pub async fn proxy_engine_sync(
    state: &AppState,
) -> Result<crate::proxyengine::ApplyResult, String> {
    let pool_lock = Arc::new(tokio::sync::Mutex::new(()));
    let _guard = pool_lock.lock().await;
    let enabled = state
        .setting_get_bool(crate::settings::KEY_SINGBOX_ENABLED)
        .unwrap_or(false);
    let cfg_bin = state
        .setting_get_string(crate::settings::KEY_SINGBOX_BINARY_PATH)
        .unwrap_or_default();
    let port = get_singbox_listen_port(state);
    let interval = get_singbox_url_test_interval(state);
    let password = ensure_singbox_auth_password(state).await?;
    let (nodes, sub_names) = load_enabled_active_proxy_nodes(state).await?;
    let mgr = get_proxy_manager(state);
    let opts = ConfigOptions {
        listen_port: port,
        auth_password: password,
        url_test_interval: interval,
        nodes,
        sub_names,
        legacy_dns: false,
    };
    let result = mgr.apply_config(enabled, &cfg_bin, opts).await;
    match result {
        Ok(apply) => {
            // Drop pooled loopback proxy clients whenever the engine restarts/reloads.
            if apply.action == "restart" || apply.action == "sighup" {
                state.rhttp.reset_local_proxy_port(port as u16);
            }
            Ok(apply)
        }
        Err(e) => Err(sanitize_text(state, &e, &[])),
    }
}

pub async fn proxy_engine_restart(state: &AppState) -> Result<(), String> {
    reload_proxy_node_cache(state).await?;
    let mgr = get_proxy_manager(state);
    match mgr.restart().await {
        Ok(()) => Ok(()),
        Err(_) => {
            // Not started yet (standby or freshly installed binary): full sync.
            proxy_engine_sync(state).await.map(|_| ())
        }
    }
}

async fn count_subscription_references(state: &AppState) -> (std::collections::HashMap<u32, i32>, std::collections::HashMap<u32, i32>) {
    let mut ch_counts: std::collections::HashMap<u32, i32> = Default::default();
    let mut key_counts: std::collections::HashMap<u32, i32> = Default::default();
    let nodes: Vec<(u32, String)> = sqlx::query_as("SELECT subscription_id, node_key FROM proxy_nodes")
        .fetch_all(&state.db)
        .await
        .unwrap_or_default();
    let node_to_sub: std::collections::HashMap<String, u32> =
        nodes.into_iter().map(|(s, k)| (k, s)).collect();
    let resolve = |target: &str| -> u32 {
        let Ok((kind, auth_user)) = parse_proxy_target(target) else {
            return 0;
        };
        if kind == "node" {
            return node_to_sub.get(&auth_user).copied().unwrap_or(0);
        }
        if let Some(rest) = auth_user.strip_prefix("g_sub") {
            if let Some((id_part, _)) = rest.split_once('_') {
                if let Ok(id) = id_part.parse::<u32>() {
                    return id;
                }
            }
        }
        0
    };
    let channels: Vec<(i32, String, String)> = sqlx::query_as("SELECT id, proxy_mode, proxy_target FROM channels WHERE proxy_mode = 'node' AND proxy_target != ''")
        .fetch_all(&state.db)
        .await
        .unwrap_or_default();
    for (_, _, target) in channels {
        let sub = resolve(&target);
        if sub > 0 {
            *ch_counts.entry(sub).or_default() += 1;
        }
    }
    let keys: Vec<(i32, String, String)> = sqlx::query_as("SELECT id, proxy_target, proxy_mode FROM channel_keys WHERE proxy_mode = 'node' AND proxy_target != ''")
        .fetch_all(&state.db)
        .await
        .unwrap_or_default();
    for (_, target, _) in keys {
        let sub = resolve(&target);
        if sub > 0 {
            *key_counts.entry(sub).or_default() += 1;
        }
    }
    (ch_counts, key_counts)
}

fn to_view(
    sub: &ProxySubscription,
    ref_channels: i32,
    ref_keys: i32,
) -> ProxySubscriptionView {
    ProxySubscriptionView {
        id: sub.id,
        name: sub.name.clone(),
        masked_url: mask_subscription_url(&sub.url),
        enabled: sub.enabled,
        fetch_via_proxy: sub.fetch_via_proxy,
        user_agent: sub.user_agent.clone(),
        update_interval_minutes: sub.update_interval_minutes,
        node_count: sub.node_count,
        skipped_count: sub.skipped_count,
        upload_bytes: sub.upload_bytes,
        download_bytes: sub.download_bytes,
        total_bytes: sub.total_bytes,
        expire_at: sub.expire_at,
        last_synced_at: sub.last_synced_at,
        last_error: sub.last_error.clone(),
        referenced_channels: ref_channels,
        referenced_keys: ref_keys,
        created_at: sub.created_at,
        updated_at: sub.updated_at,
    }
}

pub async fn subscription_list(state: &AppState) -> Result<Vec<ProxySubscriptionView>, String> {
    let subs: Vec<ProxySubscription> = sqlx::query_as("SELECT * FROM proxy_subscriptions ORDER BY id ASC")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("list proxy subscriptions: {e}"))?;
    let (ch, keys) = count_subscription_references(state).await;
    Ok(subs
        .iter()
        .map(|s| {
            to_view(
                s,
                ch.get(&s.id).copied().unwrap_or(0),
                keys.get(&s.id).copied().unwrap_or(0),
            )
        })
        .collect())
}

fn validate_subscription_url(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("subscription url is required".into());
    }
    if trimmed.contains("[REDACTED]") || trimmed.contains("****") {
        return Err("subscription url cannot contain masked placeholder".into());
    }
    let parsed = url::Url::parse(trimmed).map_err(|_| "invalid subscription url".to_string())?;
    if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
        return Err("invalid subscription url".into());
    }
    let scheme = parsed.scheme().to_ascii_lowercase();
    if scheme != "http" && scheme != "https" {
        return Err("subscription url must use http or https".into());
    }
    Ok(trimmed.to_string())
}

pub async fn subscription_create(
    state: &AppState,
    input: &ProxySubscriptionInput,
) -> Result<ProxyRefreshResult, String> {
    let name = input.name.trim().to_string();
    if name.is_empty() {
        return Err("subscription name is required".into());
    }
    let raw_url = validate_subscription_url(&input.url)?;
    let enabled = input.enabled.unwrap_or(true);
    let fetch_via_proxy = input.fetch_via_proxy.unwrap_or(false);
    let mut interval = 360;
    if let Some(v) = input.update_interval_minutes {
        if !(0..=43200).contains(&v) {
            return Err("update_interval_minutes must be between 0 and 43200".into());
        }
        interval = v;
    }
    let now = chrono::Local::now().fixed_offset();
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO proxy_subscriptions(name, url, enabled, fetch_via_proxy, user_agent, update_interval_minutes, node_count, skipped_count, upload_bytes, download_bytes, total_bytes, expire_at, last_error, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 0, 0, 0, 0, 0, 0, '', ?, ?) RETURNING id",
    )
    .bind(&name)
    .bind(&raw_url)
    .bind(enabled)
    .bind(fetch_via_proxy)
    .bind(input.user_agent.trim())
    .bind(interval)
    .bind(format_db_time(now))
    .bind(format_db_time(now))
    .fetch_one(&state.db)
    .await
    .map_err(|e| format!("create proxy subscription: {e}"))?;
    let sub = ProxySubscription {
        id: id as u32,
        name,
        url: raw_url,
        enabled,
        fetch_via_proxy,
        user_agent: input.user_agent.trim().to_string(),
        update_interval_minutes: interval,
        node_count: 0,
        skipped_count: 0,
        upload_bytes: 0,
        download_bytes: 0,
        total_bytes: 0,
        expire_at: 0,
        last_synced_at: None,
        last_error: String::new(),
        created_at: Some(now),
        updated_at: Some(now),
    };
    if input.refresh_now {
        return subscription_refresh(state, sub.id).await;
    }
    Ok(ProxyRefreshResult {
        subscription: to_view(&sub, 0, 0),
        parsed_count: 0,
        skipped_count: 0,
        reload_action: "unchanged".into(),
        warning: String::new(),
    })
}

pub async fn subscription_update(
    state: &AppState,
    id: u32,
    input: &ProxySubscriptionInput,
) -> Result<ProxySubscriptionView, String> {
    let mut sub: ProxySubscription = sqlx::query_as("SELECT * FROM proxy_subscriptions WHERE id = ?")
        .bind(id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "subscription not found".to_string())?;
    let prev_enabled = sub.enabled;
    if !input.name.trim().is_empty() {
        sub.name = input.name.trim().to_string();
    }
    if !input.url.trim().is_empty() {
        sub.url = validate_subscription_url(&input.url)?;
    }
    if let Some(v) = input.enabled {
        sub.enabled = v;
    }
    if let Some(v) = input.fetch_via_proxy {
        sub.fetch_via_proxy = v;
    }
    if !input.user_agent.is_empty() {
        sub.user_agent = input.user_agent.trim().to_string();
    }
    if let Some(v) = input.update_interval_minutes {
        if !(0..=43200).contains(&v) {
            return Err("update_interval_minutes must be between 0 and 43200".into());
        }
        sub.update_interval_minutes = v;
    }
    let now = Utc::now().fixed_offset();
    sqlx::query("UPDATE proxy_subscriptions SET name = ?, url = ?, enabled = ?, fetch_via_proxy = ?, user_agent = ?, update_interval_minutes = ?, updated_at = ? WHERE id = ?")
        .bind(&sub.name)
        .bind(&sub.url)
        .bind(sub.enabled)
        .bind(sub.fetch_via_proxy)
        .bind(&sub.user_agent)
        .bind(sub.update_interval_minutes)
        .bind(format_db_time(now))
        .bind(id)
        .execute(&state.db)
        .await
        .map_err(|e| format!("update proxy subscription: {e}"))?;
    if prev_enabled != sub.enabled {
        let _ = reload_proxy_node_cache(state).await;
        if let Err(e) = proxy_engine_sync(state).await {
            tracing::warn!("sync proxy engine after subscription toggle: {e}");
        }
    }
    let (ch, keys) = count_subscription_references(state).await;
    Ok(to_view(
        &sub,
        ch.get(&id).copied().unwrap_or(0),
        keys.get(&id).copied().unwrap_or(0),
    ))
}

pub async fn subscription_delete(state: &AppState, id: u32) -> Result<(i32, i32), String> {
    let _sub: ProxySubscription = sqlx::query_as("SELECT * FROM proxy_subscriptions WHERE id = ?")
        .bind(id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "subscription not found".to_string())?;
    let (ch, keys) = count_subscription_references(state).await;
    let affected_channels = ch.get(&id).copied().unwrap_or(0);
    let affected_keys = keys.get(&id).copied().unwrap_or(0);
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM proxy_nodes WHERE subscription_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM proxy_subscriptions WHERE id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    tx.commit().await.map_err(|e| e.to_string())?;
    let _ = reload_proxy_node_cache(state).await;
    if let Err(e) = proxy_engine_sync(state).await {
        tracing::warn!("sync proxy engine after subscription delete: {e}");
    }
    Ok((affected_channels, affected_keys))
}

async fn record_subscription_error(state: &AppState, id: u32, message: &str) {
    let now = Utc::now().fixed_offset();
    let _ = sqlx::query("UPDATE proxy_subscriptions SET last_error = ?, updated_at = ? WHERE id = ?")
        .bind(message)
        .bind(format_db_time(now))
        .bind(id)
        .execute(&state.db)
        .await;
}

pub async fn subscription_refresh(
    state: &AppState,
    id: u32,
) -> Result<ProxyRefreshResult, String> {
    let mut sub: ProxySubscription = sqlx::query_as("SELECT * FROM proxy_subscriptions WHERE id = ?")
        .bind(id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "subscription not found".to_string())?;
    let existing_active: i64 = sqlx::query_scalar(
        "SELECT COUNT(*) FROM proxy_nodes WHERE subscription_id = ? AND status = ?",
    )
    .bind(id)
    .bind(PROXY_NODE_STATUS_ACTIVE)
    .fetch_one(&state.db)
    .await
    .unwrap_or(0);

    let client = if sub.fetch_via_proxy {
        let system_proxy = state.setting_get_string(crate::settings::KEY_PROXY_URL).unwrap_or_default();
        match state.rhttp.system(&system_proxy) {
            Ok(c) => c,
            Err(e) => {
                let msg = format!("system proxy unavailable: {e}");
                record_subscription_error(state, id, &msg).await;
                return Err(format!("fetch subscription via system proxy: {e}"));
            }
        }
    } else {
        state.rhttp.direct().map_err(|e| {
            let _ = e;
            "direct client unavailable".to_string()
        })?
    };

    let fetched = match crate::proxyengine::fetch_subscription(&client, &sub.url, &sub.user_agent).await {
        Ok(f) => f,
        Err(e) => {
            let safe = sanitize_text(state, &e, &[&sub.url]);
            record_subscription_error(state, id, &safe).await;
            return Err(safe);
        }
    };
    let parsed = match crate::proxyengine::parse_clash_subscription(sub.id, &fetched.body) {
        Ok(p) if !p.nodes.is_empty() => p,
        Ok(_) | Err(_) => {
            let mut msg = "no valid proxy nodes parsed from subscription".to_string();
            if let Err(e) = crate::proxyengine::parse_clash_subscription(sub.id, &fetched.body) {
                msg = sanitize_text(state, &e, &[&sub.url]);
            }
            if existing_active > 0 {
                msg.push_str(&format!(" (preserved {existing_active} existing active nodes)"));
            }
            record_subscription_error(state, id, &msg).await;
            return Err(msg);
        }
    };

    let now = Utc::now().fixed_offset();
    let active_keys: Vec<String> = parsed.nodes.iter().map(|n| n.node_key.clone()).collect();
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    for pn in &parsed.nodes {
        sqlx::query(
            "INSERT INTO proxy_nodes(subscription_id, node_key, name, protocol, server, port, region, outbound_json, status, last_latency_ms, last_exit_ip, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'active', 0, '', ?, ?) ON CONFLICT(node_key) DO UPDATE SET subscription_id = excluded.subscription_id, name = excluded.name, protocol = excluded.protocol, server = excluded.server, port = excluded.port, region = excluded.region, outbound_json = excluded.outbound_json, status = 'active', updated_at = excluded.updated_at",
        )
        .bind(sub.id)
        .bind(&pn.node_key)
        .bind(&pn.name)
        .bind(&pn.protocol)
        .bind(&pn.server)
        .bind(pn.port)
        .bind(&pn.region)
        .bind(&pn.outbound_json)
        .bind(format_db_time(now))
        .bind(format_db_time(now))
        .execute(&mut *tx)
        .await
        .map_err(|e| format!("upsert proxy node {}: {e}", pn.node_key))?;
    }
    let all_nodes: Vec<(i64, String)> = sqlx::query_as("SELECT id, node_key FROM proxy_nodes WHERE subscription_id = ?")
        .bind(sub.id)
        .fetch_all(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    for (nid, node_key) in all_nodes {
        if !active_keys.contains(&node_key) {
            sqlx::query("UPDATE proxy_nodes SET status = 'missing', updated_at = ? WHERE id = ?")
                .bind(format_db_time(now))
                .bind(nid)
                .execute(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        }
    }
    sub.node_count = parsed.nodes.len() as i32;
    sub.skipped_count = parsed.skipped_count;
    let ui = &fetched.user_info;
    if ui.upload_bytes > 0 || ui.download_bytes > 0 || ui.total_bytes > 0 || ui.expire_at > 0 {
        sub.upload_bytes = ui.upload_bytes;
        sub.download_bytes = ui.download_bytes;
        sub.total_bytes = ui.total_bytes;
        sub.expire_at = ui.expire_at;
    }
    sub.last_synced_at = Some(now);
    sub.last_error.clear();
    sub.updated_at = Some(now);
    sqlx::query("UPDATE proxy_subscriptions SET node_count = ?, skipped_count = ?, upload_bytes = ?, download_bytes = ?, total_bytes = ?, expire_at = ?, last_synced_at = ?, last_error = '', updated_at = ? WHERE id = ?")
        .bind(sub.node_count)
        .bind(sub.skipped_count)
        .bind(sub.upload_bytes)
        .bind(sub.download_bytes)
        .bind(sub.total_bytes)
        .bind(sub.expire_at)
        .bind(format_db_time(now))
        .bind(format_db_time(now))
        .bind(sub.id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    tx.commit().await.map_err(|e| e.to_string())?;

    let _ = reload_proxy_node_cache(state).await;

    let mut reload_action = "unchanged".to_string();
    let mut warning = String::new();
    let enabled = state
        .setting_get_bool(crate::settings::KEY_SINGBOX_ENABLED)
        .unwrap_or(false);
    if enabled {
        match proxy_engine_sync(state).await {
            Ok(res) => reload_action = res.action,
            Err(e) => warning = sanitize_text(state, &e, &[&sub.url]),
        }
    }
    let (ch, keys) = count_subscription_references(state).await;
    Ok(ProxyRefreshResult {
        subscription: to_view(
            &sub,
            ch.get(&id).copied().unwrap_or(0),
            keys.get(&id).copied().unwrap_or(0),
        ),
        parsed_count: parsed.nodes.len(),
        skipped_count: parsed.skipped_count,
        reload_action,
        warning,
    })
}

pub async fn proxy_subscription_auto_refresh_task(state: &AppState) {
    let subs: Vec<ProxySubscription> = sqlx::query_as(
        "SELECT * FROM proxy_subscriptions WHERE enabled = 1 AND update_interval_minutes > 0",
    )
    .fetch_all(&state.db)
    .await
    .unwrap_or_default();
    let now = Utc::now();
    for sub in subs {
        if let Some(last) = sub.last_synced_at {
            if (now - last.with_timezone(&Utc)).num_minutes() < sub.update_interval_minutes as i64 {
                continue;
            }
        }
        if let Err(e) = subscription_refresh(state, sub.id).await {
            tracing::warn!("auto refresh subscription \"{}\" failed: {e}", sub.name);
        }
    }
}

pub async fn nodes_and_groups_list(state: &AppState) -> Result<ProxyNodesPayload, String> {
    let subs: Vec<ProxySubscription> = sqlx::query_as("SELECT * FROM proxy_subscriptions")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("load proxy subscriptions: {e}"))?;
    let mut sub_names: BTreeMap<u32, String> = BTreeMap::new();
    let mut enabled_subs: std::collections::HashSet<u32> = std::collections::HashSet::new();
    for s in &subs {
        sub_names.insert(s.id, s.name.clone());
        if s.enabled {
            enabled_subs.insert(s.id);
        }
    }
    let rows: Vec<ProxyNode> = sqlx::query_as(
        "SELECT * FROM proxy_nodes ORDER BY subscription_id ASC, region ASC, name ASC",
    )
    .fetch_all(&state.db)
    .await
    .map_err(|e| format!("list proxy nodes: {e}"))?;
    let mut enabled_active = Vec::new();
    let mut views = Vec::new();
    for row in &rows {
        let mut effective_status = row.status.clone();
        if !enabled_subs.contains(&row.subscription_id) && effective_status == PROXY_NODE_STATUS_ACTIVE {
            effective_status = PROXY_NODE_STATUS_MISSING.into();
        }
        views.push(ProxyNodeView {
            id: row.id,
            subscription_id: row.subscription_id,
            subscription_name: sub_names.get(&row.subscription_id).cloned().unwrap_or_default(),
            node_key: row.node_key.clone(),
            target: format!("{PROXY_TARGET_PREFIX_NODE}{}", row.node_key),
            name: row.name.clone(),
            protocol: row.protocol.clone(),
            server: row.server.clone(),
            port: row.port,
            region: row.region.clone(),
            status: effective_status,
            last_latency_ms: row.last_latency_ms,
            last_exit_ip: row.last_exit_ip.clone(),
            last_checked_at: row.last_checked_at,
        });
        if enabled_subs.contains(&row.subscription_id) && row.status == PROXY_NODE_STATUS_ACTIVE {
            enabled_active.push(row.clone());
        }
    }
    let groups = crate::proxyengine::derive_url_test_groups(&enabled_active, &sub_names);
    Ok(ProxyNodesPayload { nodes: views, groups })
}

pub async fn targets_test(
    state: &AppState,
    targets_input: &[String],
) -> Result<Vec<crate::proxyengine::NodeTestResult>, String> {
    if targets_input.is_empty() {
        return Err("at least one target is required".into());
    }
    if targets_input.len() > MAX_PROXY_BATCH_TEST_TARGETS {
        return Err(format!(
            "at most {MAX_PROXY_BATCH_TEST_TARGETS} targets can be tested per request"
        ));
    }
    let mgr = get_proxy_manager(state);
    let rt = mgr.snapshot_runtime().await;
    if !rt.enabled || !rt.running || rt.listen_port <= 0 || rt.auth_password.is_empty() {
        return Err("sing-box proxy engine is not running".into());
    }
    let mut results: Vec<crate::proxyengine::NodeTestResult> = Vec::with_capacity(targets_input.len());
    for raw_target in targets_input {
        let parsed = parse_proxy_target(raw_target);
        let (kind, auth_user) = match parsed {
            Ok(v) => v,
            Err(e) => {
                results.push(crate::proxyengine::NodeTestResult {
                    ok: false,
                    auth_user: raw_target.clone(),
                    exit_ip: None,
                    latency_ms: -1,
                    endpoint: None,
                    error: Some(e),
                });
                continue;
            }
        };
        if !rt.active_users.contains(&auth_user) {
            results.push(crate::proxyengine::NodeTestResult {
                ok: false,
                auth_user: auth_user.clone(),
                exit_ip: None,
                latency_ms: -1,
                endpoint: None,
                error: Some("target is not active in sing-box".into()),
            });
            continue;
        }
        let res = crate::proxyengine::test_exit_through_single_port(
            rt.listen_port,
            &auth_user,
            &rt.auth_password,
            &[],
        )
        .await;
        if kind == "node" {
            let now = Utc::now().fixed_offset();
            let _ = sqlx::query("UPDATE proxy_nodes SET last_latency_ms = ?, last_checked_at = ? WHERE node_key = ?")
                .bind(res.latency_ms as i32)
                .bind(format_db_time(now))
                .bind(&auth_user)
                .execute(&state.db)
                .await;
            if res.ok {
                if let Some(ip) = &res.exit_ip {
                    let _ = sqlx::query("UPDATE proxy_nodes SET last_exit_ip = ? WHERE node_key = ?")
                        .bind(ip)
                        .bind(&auth_user)
                        .execute(&state.db)
                        .await;
                }
            }
        }
        results.push(res);
    }
    Ok(results)
}

/// Resolve HTTP client for a channel/key (kept here for reuse).
pub async fn resolve_channel_http_client(
    state: &AppState,
    channel: &Channel,
    key: Option<&ChannelKey>,
) -> Result<(reqwest::Client, bool), String> {
    crate::op::channel::resolve_http_client_async(state, channel, key).await
}

#[allow(dead_code)]
pub fn now_fixed() -> chrono::DateTime<FixedOffset> {
    Utc::now().fixed_offset()
}

#[allow(dead_code)]
pub fn default_duration() -> Duration {
    Duration::from_secs(30)
}
