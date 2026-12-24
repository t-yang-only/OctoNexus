//! Channel operations mirroring `internal/op/channel.go` (cache-backed CRUD,
//! normalization, child sync, grant candidates).

use std::collections::{HashMap, HashSet};

use chrono::{FixedOffset, Utc};

use crate::db::models::*;
use crate::proxy_mode::*;
use crate::schedule;
use crate::state::AppState;

pub const DEFINED_PROTOCOLS: i32 = PROTOCOL_OPENAI_CHAT_COMPLETION as i32
    | PROTOCOL_OPENAI_RESPONSE as i32
    | PROTOCOL_ANTHROPIC_MESSAGE as i32
    | PROTOCOL_OPENAI_IMAGE as i32;

const MAX_MODEL_CAPABILITIES: usize = 32;
const MAX_MODEL_CAPABILITY_LENGTH: usize = 64;

pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let channels: Vec<Channel> = sqlx::query_as("SELECT * FROM channels ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get channels: {e}"))?;
    let keys: Vec<ChannelKey> = sqlx::query_as("SELECT * FROM channel_keys ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get channel keys: {e}"))?;
    let models: Vec<ChannelModel> = sqlx::query_as("SELECT * FROM channel_models ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get channel models: {e}"))?;
    let grants: Vec<ChannelGrant> = sqlx::query_as("SELECT * FROM channel_grants ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get channel grants: {e}"))?;
    if let Ok(mut cache) = state.cache.write() {
        cache.channels.clear();
        cache.channel_keys.clear();
        cache.channel_models.clear();
        cache.channel_grants.clear();
        for c in channels {
            cache.channels.insert(c.id, c);
        }
        for k in keys {
            cache.channel_keys.insert(k.id, k);
        }
        for m in models {
            cache.channel_models.insert(m.id, m);
        }
        for g in grants {
            cache.channel_grants.insert(g.id, g);
        }
    }
    Ok(())
}

pub async fn reload_channel_children(state: &AppState, channel_id: i32) -> Result<(), String> {
    let keys: Vec<ChannelKey> =
        sqlx::query_as("SELECT * FROM channel_keys WHERE channel_id = ? ORDER BY id")
            .bind(channel_id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| format!("failed to load channel keys: {e}"))?;
    let models: Vec<ChannelModel> =
        sqlx::query_as("SELECT * FROM channel_models WHERE channel_id = ? ORDER BY id")
            .bind(channel_id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| format!("failed to load channel models: {e}"))?;
    let model_ids: Vec<i32> = models.iter().map(|m| m.id).collect();
    let mut grants: Vec<ChannelGrant> = Vec::new();
    for mid in &model_ids {
        let mut part: Vec<ChannelGrant> =
            sqlx::query_as("SELECT * FROM channel_grants WHERE channel_model_id = ? ORDER BY id")
                .bind(mid)
                .fetch_all(&state.db)
                .await
                .map_err(|e| format!("failed to load channel grants: {e}"))?;
        grants.append(&mut part);
    }
    let mut cache = state.cache.write().map_err(|e| e.to_string())?;
    // Keys: replace config, keep cached stats (may be newer than DB).
    let live_keys: HashSet<i32> = keys.iter().map(|k| k.id).collect();
    for mut k in keys {
        if let Some(cached) = cache.channel_keys.get(&k.id) {
            k.stats = cached.stats;
        }
        cache.channel_keys.insert(k.id, k);
    }
    let stale_keys: Vec<i32> = cache
        .channel_keys
        .values()
        .filter(|k| k.channel_id == channel_id && !live_keys.contains(&k.id))
        .map(|k| k.id)
        .collect();
    for id in stale_keys {
        cache.channel_keys.remove(&id);
    }
    // Models.
    let live_models: HashSet<i32> = models.iter().map(|m| m.id).collect();
    for mut m in models {
        if let Some(cached) = cache.channel_models.get(&m.id) {
            m.stats = cached.stats;
        }
        cache.channel_models.insert(m.id, m);
    }
    let stale_models: Vec<i32> = cache
        .channel_models
        .values()
        .filter(|m| m.channel_id == channel_id && !live_models.contains(&m.id))
        .map(|m| m.id)
        .collect();
    for id in stale_models {
        cache.channel_models.remove(&id);
    }
    // Grants: replace entirely for this channel.
    let old_grant_ids: Vec<i32> = cache
        .channel_grants
        .values()
        .filter(|g| {
            cache
                .channel_models
                .get(&g.channel_model_id)
                .map(|m| m.channel_id == channel_id)
                .unwrap_or(false)
        })
        .map(|g| g.id)
        .collect();
    for id in old_grant_ids {
        cache.channel_grants.remove(&id);
    }
    for g in grants {
        cache.channel_grants.insert(g.id, g);
    }
    Ok(())
}

fn channel_detail_from_cache(
    cache: &crate::state::ConfigCache,
    channel: &Channel,
) -> ChannelDetail {
    let mut keys: Vec<ChannelKeyConfig> = cache
        .channel_keys
        .values()
        .filter(|k| k.channel_id == channel.id)
        .map(|k| k.config.clone())
        .collect();
    keys.sort_by(|a, b| a.name.cmp(&b.name));

    let mut models: Vec<String> = Vec::new();
    let mut model_name_by_id: HashMap<i32, String> = HashMap::new();
    let mut model_meta: Option<std::collections::BTreeMap<String, ChannelModelMeta>> = None;
    for m in cache
        .channel_models
        .values()
        .filter(|m| m.channel_id == channel.id)
    {
        models.push(m.name.clone());
        model_name_by_id.insert(m.id, m.name.clone());
        let caps_empty = m
            .capabilities
            .as_ref()
            .map(|c| c.is_empty())
            .unwrap_or(true);
        if m.max_context_tokens == 0 && m.max_output_tokens == 0 && caps_empty {
            continue;
        }
        let entry = model_meta.get_or_insert_with(Default::default);
        entry.insert(
            m.name.clone(),
            ChannelModelMeta {
                max_context_tokens: m.max_context_tokens,
                max_output_tokens: m.max_output_tokens,
                capabilities: m.capabilities.clone().unwrap_or_default(),
            },
        );
    }
    models.sort();

    let key_name_by_id: HashMap<i32, String> = cache
        .channel_keys
        .values()
        .filter(|k| k.channel_id == channel.id)
        .map(|k| (k.id, k.config.name.clone()))
        .collect();

    let mut grants: Vec<ChannelGrantConfig> = Vec::new();
    for g in cache.channel_grants.values() {
        let Some(model_name) = model_name_by_id.get(&g.channel_model_id) else {
            continue;
        };
        let Some(key_name) = key_name_by_id.get(&g.channel_key_id) else {
            continue;
        };
        grants.push(ChannelGrantConfig {
            model_name: model_name.clone(),
            key_name: key_name.clone(),
            protocols: g.protocols,
        });
    }
    grants.sort_by(|a, b| {
        a.model_name
            .cmp(&b.model_name)
            .then_with(|| a.key_name.cmp(&b.key_name))
    });

    ChannelDetail {
        id: channel.id,
        config: channel.config.clone(),
        keys,
        models,
        grants,
        model_meta,
    }
}

pub fn detail_get(state: &AppState, id: i32) -> Result<ChannelDetail, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    let channel = cache
        .channels
        .get(&id)
        .ok_or_else(|| "channel not found".to_string())?;
    Ok(channel_detail_from_cache(&cache, channel))
}

pub fn stats_list(state: &AppState) -> Vec<ChannelStats> {
    let cache = match state.cache.read() {
        Ok(c) => c,
        Err(_) => return Vec::new(),
    };
    let mut models_by_channel: HashMap<i32, Vec<ChannelModelStats>> = HashMap::new();
    for m in cache.channel_models.values() {
        models_by_channel
            .entry(m.channel_id)
            .or_default()
            .push(ChannelModelStats {
                model_id: m.id,
                model_name: m.name.clone(),
                max_context_tokens: m.max_context_tokens,
                max_output_tokens: m.max_output_tokens,
                capabilities: m.capabilities.clone().unwrap_or_default(),
                stats: m.stats,
            });
    }
    let now = Utc::now().fixed_offset();
    let mut stats: Vec<ChannelStats> = Vec::with_capacity(cache.channels.len());
    for channel in cache.channels.values() {
        let models = models_by_channel.remove(&channel.id).unwrap_or_default();
        let schedule_days = channel.config.schedule_days.clone();
        let next = schedule::next_schedule_change_at(
            channel.config.schedule_enabled,
            &channel.config.schedule_start,
            &channel.config.schedule_end,
            &channel.config.schedule_days,
            &channel.config.schedule_timezone,
            now,
        );
        stats.push(ChannelStats {
            channel_id: channel.id,
            channel_name: channel.config.name.clone(),
            enabled: channel.config.enabled,
            schedule_enabled: channel.config.schedule_enabled,
            schedule_start: channel.config.schedule_start.clone(),
            schedule_end: channel.config.schedule_end.clone(),
            schedule_days,
            schedule_timezone: channel.config.schedule_timezone.clone(),
            in_schedule: schedule::is_in_schedule_at(
                channel.config.schedule_enabled,
                &channel.config.schedule_start,
                &channel.config.schedule_end,
                &channel.config.schedule_days,
                &channel.config.schedule_timezone,
                now,
            ),
            effective_enabled: schedule::is_available_at(
                channel.config.enabled,
                channel.config.schedule_enabled,
                &channel.config.schedule_start,
                &channel.config.schedule_end,
                &channel.config.schedule_days,
                &channel.config.schedule_timezone,
                now,
            ),
            next_schedule_change_at: next,
            proxy_missing: false,
            models,
            stats: channel.stats,
        });
    }
    stats.sort_by_key(|s| s.channel_id);
    stats
}

/// Populate `proxy_missing` on stats list using the proxy node cache (state-aware).
pub fn stats_list_with_proxy_state(state: &AppState) -> Vec<ChannelStats> {
    let mut stats = stats_list(state);
    for s in stats.iter_mut() {
        let channel = {
            let cache = match state.cache.read() {
                Ok(c) => c,
                Err(_) => continue,
            };
            cache.channels.get(&s.channel_id).cloned()
        };
        if let Some(ch) = channel {
            s.proxy_missing = is_channel_or_key_proxy_missing_state(state, &ch);
        }
    }
    stats
}

pub fn is_channel_or_key_proxy_missing_state(state: &AppState, channel: &Channel) -> bool {
    let node_cache = match state.proxy_node_cache.read() {
        Ok(c) => c,
        Err(_) => return false,
    };
    let check_target = |mode: &str, target: &str| -> bool {
        let Ok(normalized) = normalize_channel_proxy_mode(mode) else {
            return false;
        };
        if normalized != PROXY_MODE_NODE {
            return false;
        }
        let Ok((kind, key)) = parse_proxy_target(target) else {
            return true;
        };
        if key.is_empty() {
            return true;
        }
        if kind == "node" {
            return match node_cache.get(&key) {
                Some(n) => n.status != PROXY_NODE_STATUS_ACTIVE,
                None => true,
            };
        }
        if kind == "group" {
            let active: Vec<ProxyNode> = node_cache
                .values()
                .filter(|n| n.status == PROXY_NODE_STATUS_ACTIVE)
                .cloned()
                .collect();
            for grp in
                crate::proxyengine::derive_url_test_groups(&active, &Default::default())
            {
                if grp.auth_user == key || grp.target == target {
                    return false;
                }
            }
            return true;
        }
        true
    };

    if check_target(&channel.config.proxy_mode, &channel.config.proxy_target) {
        return true;
    }
    let Ok(cache) = state.cache.read() else {
        return false;
    };
    for k in cache.channel_keys.values() {
        if k.channel_id != channel.id || !k.config.enabled {
            continue;
        }
        if let Ok(key_mode) = normalize_key_proxy_mode(&k.config.proxy_mode) {
            if key_mode == PROXY_MODE_NODE
                && check_target(PROXY_MODE_NODE, &k.config.proxy_target)
            {
                return true;
            }
        }
    }
    false
}

fn normalized_path(value: &str, fallback: &str) -> Result<String, String> {
    let v = value.trim();
    if v.is_empty() {
        return Ok(fallback.to_string());
    }
    if !v.starts_with('/') {
        return Err(format!("channel path \"{v}\" must start with /"));
    }
    Ok(v.to_string())
}

pub fn normalize_channel_config(mut config: ChannelConfig) -> Result<ChannelConfig, String> {
    config.name = config.name.trim().to_string();
    if config.name.is_empty() {
        return Err("channel name is required".into());
    }
    config.base_url = config.base_url.trim().to_string();
    if config.base_url.is_empty() {
        return Err("channel base url is required".into());
    }
    config.dialect = if config.dialect.is_empty() {
        "generic".into()
    } else {
        config.dialect.trim().to_string()
    };
    config.openai_chat_completion_path =
        normalized_path(&config.openai_chat_completion_path, "/v1/chat/completions")?;
    config.openai_response_path = normalized_path(&config.openai_response_path, "/v1/responses")?;
    config.anthropic_message_path =
        normalized_path(&config.anthropic_message_path, "/v1/messages")?;
    config.openai_image_generation_path = normalized_path(
        &config.openai_image_generation_path,
        "/v1/images/generations",
    )?;
    config.openai_image_edit_path =
        normalized_path(&config.openai_image_edit_path, "/v1/images/edits")?;
    config.openai_image_variation_path =
        normalized_path(&config.openai_image_variation_path, "/v1/images/variations")?;

    config.channel_proxy = config.channel_proxy.trim().to_string();
    config.proxy_mode = normalize_channel_proxy_mode(&config.proxy_mode)?;
    config.proxy_target = config.proxy_target.trim().to_string();
    if config.proxy_mode == PROXY_MODE_NODE {
        parse_proxy_target(&config.proxy_target)
            .map_err(|e| format!("invalid channel proxy_target: {e}"))?;
    }
    config.proxy_fallback = normalize_proxy_fallback(&config.proxy_fallback, false)?;
    match config.proxy_mode.as_str() {
        PROXY_MODE_DIRECT => config.proxy = false,
        PROXY_MODE_SYSTEM | PROXY_MODE_MANUAL | PROXY_MODE_NODE => config.proxy = true,
        _ => {}
    }
    config.param_override = config.param_override.trim().to_string();
    config.match_regex = config.match_regex.trim().to_string();
    config.ws_mode = normalize_channel_ws_mode(&config.ws_mode)?;
    if !(0..=3).contains(&config.auto_group) {
        return Err("invalid auto group type".into());
    }
    let (s, e, d, tz) = schedule::normalize_schedule(
        config.schedule_enabled,
        &config.schedule_start,
        &config.schedule_end,
        &config.schedule_days,
        &config.schedule_timezone,
    )?;
    config.schedule_start = s;
    config.schedule_end = e;
    config.schedule_days = d;
    config.schedule_timezone = tz;
    config
        .route_policy
        .validate()
        .map_err(|e| format!("invalid route policy: {e}"))?;
    Ok(config)
}

fn normalize_model_capabilities(capabilities: &[String]) -> Result<Vec<String>, String> {
    let mut normalized = Vec::with_capacity(capabilities.len());
    let mut seen = HashSet::new();
    for cap in capabilities {
        let c = cap.trim().to_ascii_lowercase();
        if c.is_empty() {
            continue;
        }
        if c.chars().count() > MAX_MODEL_CAPABILITY_LENGTH {
            return Err(format!(
                "capability \"{c}\" exceeds {MAX_MODEL_CAPABILITY_LENGTH} characters"
            ));
        }
        if !seen.insert(c.clone()) {
            continue;
        }
        normalized.push(c);
    }
    if normalized.len() > MAX_MODEL_CAPABILITIES {
        return Err(format!(
            "too many capabilities: {} exceeds {MAX_MODEL_CAPABILITIES}",
            normalized.len()
        ));
    }
    Ok(normalized)
}

fn normalize_model_meta(
    models: &[String],
    meta: &std::collections::BTreeMap<String, ChannelModelMeta>,
) -> Result<std::collections::BTreeMap<String, ChannelModelMeta>, String> {
    let model_names: HashSet<&str> = models.iter().map(|m| m.as_str()).collect();
    let mut normalized = std::collections::BTreeMap::new();
    for (key, entry) in meta {
        let name = key.trim();
        if name.is_empty() {
            return Err("channel model meta key is required".into());
        }
        if !model_names.contains(name) {
            return Err(format!(
                "channel model meta key \"{key}\" does not belong to channel models"
            ));
        }
        if normalized.contains_key(name) {
            return Err(format!("duplicate channel model meta key \"{name}\""));
        }
        if entry.max_context_tokens < 0 {
            return Err(format!(
                "channel model \"{name}\" max_context_tokens must be non-negative"
            ));
        }
        if entry.max_output_tokens < 0 {
            return Err(format!(
                "channel model \"{name}\" max_output_tokens must be non-negative"
            ));
        }
        let capabilities = normalize_model_capabilities(&entry.capabilities)
            .map_err(|e| format!("channel model \"{name}\": {e}"))?;
        normalized.insert(
            name.to_string(),
            ChannelModelMeta {
                max_context_tokens: entry.max_context_tokens,
                max_output_tokens: entry.max_output_tokens,
                capabilities,
            },
        );
    }
    Ok(normalized)
}

pub fn normalize_channel_detail(detail: &mut ChannelDetail) -> Result<(), String> {
    detail.config = normalize_channel_config(std::mem::take(&mut detail.config))?;
    for key in detail.keys.iter_mut() {
        key.name = key.name.trim().to_string();
        if key.name.is_empty() {
            return Err("channel key name is required".into());
        }
        key.key = key.key.trim().to_string();
        if key.max_concurrency < 0 {
            return Err(format!(
                "channel key \"{}\" max_concurrency must be non-negative",
                key.name
            ));
        }
        key.proxy_mode = normalize_key_proxy_mode(&key.proxy_mode)
            .map_err(|e| format!("channel key \"{}\": {e}", key.name))?;
        key.proxy_url = key.proxy_url.trim().to_string();
        key.proxy_target = key.proxy_target.trim().to_string();
        if key.proxy_mode == PROXY_MODE_NODE {
            parse_proxy_target(&key.proxy_target)
                .map_err(|e| format!("channel key \"{}\" invalid proxy_target: {e}", key.name))?;
        }
        key.proxy_fallback = normalize_proxy_fallback(&key.proxy_fallback, true)
            .map_err(|e| format!("channel key \"{}\": {e}", key.name))?;
    }
    for m in detail.models.iter_mut() {
        *m = m.trim().to_string();
        if m.is_empty() {
            return Err("channel model name is required".into());
        }
    }
    if let Some(meta) = &detail.model_meta {
        detail.model_meta = Some(normalize_model_meta(&detail.models, meta)?);
    }
    for g in detail.grants.iter_mut() {
        g.model_name = g.model_name.trim().to_string();
        g.key_name = g.key_name.trim().to_string();
    }
    Ok(())
}

async fn clear_active_items_for_grants(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    grant_ids: &[i32],
) -> Result<(), String> {
    if grant_ids.is_empty() {
        return Ok(());
    }
    for gid in grant_ids {
        let item_ids: Vec<i32> =
            sqlx::query_scalar("SELECT id FROM group_items WHERE channel_grant_id = ?")
                .bind(gid)
                .fetch_all(&mut **tx)
                .await
                .map_err(|e| e.to_string())?;
        for item_id in item_ids {
            sqlx::query("UPDATE groups SET active_item_id = 0 WHERE active_item_id = ?")
                .bind(item_id)
                .execute(&mut **tx)
                .await
                .map_err(|e| e.to_string())?;
        }
        sqlx::query("DELETE FROM group_items WHERE channel_grant_id = ?")
            .bind(gid)
            .execute(&mut **tx)
            .await
            .map_err(|e| e.to_string())?;
    }
    Ok(())
}

async fn grants_by_column(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    column: &str,
    ids: &[i32],
) -> Result<Vec<i32>, String> {
    if ids.is_empty() {
        return Ok(Vec::new());
    }
    let mut out = Vec::new();
    for id in ids {
        let sql = format!("SELECT id FROM channel_grants WHERE {column} = ?");
        let mut rows: Vec<i32> = sqlx::query_scalar(&sql)
            .bind(id)
            .fetch_all(&mut **tx)
            .await
            .map_err(|e| e.to_string())?;
        out.append(&mut rows);
    }
    Ok(out)
}

async fn sync_channel_keys(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    channel_id: i32,
    requested: &[ChannelKeyConfig],
) -> Result<(), String> {
    let existing: Vec<ChannelKey> =
        sqlx::query_as("SELECT * FROM channel_keys WHERE channel_id = ?")
            .bind(channel_id)
            .fetch_all(&mut **tx)
            .await
            .map_err(|e| format!("failed to load channel keys: {e}"))?;
    let mut existing_by_name: HashMap<String, ChannelKey> =
        existing.into_iter().map(|k| (k.config.name.clone(), k)).collect();
    for req in requested {
        if let Some(current) = existing_by_name.remove(&req.name) {
            if current.config.key != req.key
                || current.config.enabled != req.enabled
                || current.config.max_concurrency != req.max_concurrency
                || current.config.proxy_mode != req.proxy_mode
                || current.config.proxy_url != req.proxy_url
                || current.config.proxy_target != req.proxy_target
                || current.config.proxy_fallback != req.proxy_fallback
            {
                sqlx::query("UPDATE channel_keys SET key = ?, enabled = ?, max_concurrency = ?, proxy_mode = ?, proxy_url = ?, proxy_target = ?, proxy_fallback = ? WHERE id = ?")
                    .bind(&req.key)
                    .bind(req.enabled)
                    .bind(req.max_concurrency)
                    .bind(&req.proxy_mode)
                    .bind(&req.proxy_url)
                    .bind(&req.proxy_target)
                    .bind(&req.proxy_fallback)
                    .bind(current.id)
                    .execute(&mut **tx)
                    .await
                    .map_err(|e| format!("failed to update channel key: {e}"))?;
            }
            continue;
        }
        sqlx::query("INSERT INTO channel_keys(channel_id, name, key, enabled, max_concurrency, proxy_mode, proxy_url, proxy_target, proxy_fallback) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)")
            .bind(channel_id)
            .bind(&req.name)
            .bind(&req.key)
            .bind(req.enabled)
            .bind(req.max_concurrency)
            .bind(&req.proxy_mode)
            .bind(&req.proxy_url)
            .bind(&req.proxy_target)
            .bind(&req.proxy_fallback)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to create channel key: {e}"))?;
    }
    let deleted: Vec<i32> = existing_by_name.values().map(|k| k.id).collect();
    if deleted.is_empty() {
        return Ok(());
    }
    let grants = grants_by_column(tx, "channel_key_id", &deleted).await?;
    clear_active_items_for_grants(tx, &grants).await?;
    for id in deleted {
        sqlx::query("DELETE FROM channel_keys WHERE id = ?")
            .bind(id)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to delete channel key: {e}"))?;
    }
    Ok(())
}

async fn sync_channel_models(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    channel_id: i32,
    requested: &[String],
    meta: &Option<std::collections::BTreeMap<String, ChannelModelMeta>>,
) -> Result<(), String> {
    let existing: Vec<ChannelModel> =
        sqlx::query_as("SELECT * FROM channel_models WHERE channel_id = ?")
            .bind(channel_id)
            .fetch_all(&mut **tx)
            .await
            .map_err(|e| format!("failed to load channel models: {e}"))?;
    let mut existing_by_name: HashMap<String, ChannelModel> =
        existing.into_iter().map(|m| (m.name.clone(), m)).collect();
    for req in requested {
        if let Some(current) = existing_by_name.remove(req) {
            if let Some(meta) = meta {
                let desired = meta.get(req).cloned().unwrap_or_default();
                let current_caps = current.capabilities.clone().unwrap_or_default();
                if current.max_context_tokens != desired.max_context_tokens
                    || current.max_output_tokens != desired.max_output_tokens
                    || current_caps != desired.capabilities
                {
                    let caps_json = serde_json::to_string(&desired.capabilities)
                        .unwrap_or_else(|_| "[]".into());
                    sqlx::query("UPDATE channel_models SET max_context_tokens = ?, max_output_tokens = ?, capabilities = ? WHERE id = ?")
                        .bind(desired.max_context_tokens)
                        .bind(desired.max_output_tokens)
                        .bind(caps_json)
                        .bind(current.id)
                        .execute(&mut **tx)
                        .await
                        .map_err(|e| format!("failed to update channel model: {e}"))?;
                }
            }
            continue;
        }
        let (max_ctx, max_out, caps_json) = match meta {
            Some(meta) => {
                let desired = meta.get(req).cloned().unwrap_or_default();
                (
                    desired.max_context_tokens,
                    desired.max_output_tokens,
                    serde_json::to_string(&desired.capabilities)
                        .unwrap_or_else(|_| "[]".into()),
                )
            }
            None => (0, 0, "null".to_string()),
        };
        sqlx::query("INSERT INTO channel_models(channel_id, name, max_context_tokens, max_output_tokens, capabilities) VALUES (?, ?, ?, ?, ?)")
            .bind(channel_id)
            .bind(req)
            .bind(max_ctx)
            .bind(max_out)
            .bind(&caps_json)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to create channel model: {e}"))?;
    }
    let deleted: Vec<i32> = existing_by_name.values().map(|m| m.id).collect();
    if deleted.is_empty() {
        return Ok(());
    }
    let grants = grants_by_column(tx, "channel_model_id", &deleted).await?;
    clear_active_items_for_grants(tx, &grants).await?;
    for id in deleted {
        sqlx::query("DELETE FROM channel_models WHERE id = ?")
            .bind(id)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to delete channel model: {e}"))?;
    }
    Ok(())
}

async fn sync_channel_grants(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    channel_id: i32,
    requested: &[ChannelGrantConfig],
) -> Result<(), String> {
    let models: Vec<ChannelModel> =
        sqlx::query_as("SELECT * FROM channel_models WHERE channel_id = ?")
            .bind(channel_id)
            .fetch_all(&mut **tx)
            .await
            .map_err(|e| format!("failed to load channel models: {e}"))?;
    let model_id_by_name: HashMap<String, i32> =
        models.iter().map(|m| (m.name.clone(), m.id)).collect();
    let model_ids: Vec<i32> = models.iter().map(|m| m.id).collect();
    let keys: Vec<ChannelKey> = sqlx::query_as("SELECT * FROM channel_keys WHERE channel_id = ?")
        .bind(channel_id)
        .fetch_all(&mut **tx)
        .await
        .map_err(|e| format!("failed to load channel keys: {e}"))?;
    let key_id_by_name: HashMap<String, i32> =
        keys.iter().map(|k| (k.config.name.clone(), k.id)).collect();

    let mut existing: Vec<ChannelGrant> = Vec::new();
    for mid in &model_ids {
        let mut part: Vec<ChannelGrant> =
            sqlx::query_as("SELECT * FROM channel_grants WHERE channel_model_id = ?")
                .bind(mid)
                .fetch_all(&mut **tx)
                .await
                .map_err(|e| format!("failed to load channel grants: {e}"))?;
        existing.append(&mut part);
    }
    let mut existing_by_key: HashMap<(i32, i32), ChannelGrant> = existing
        .into_iter()
        .map(|g| ((g.channel_model_id, g.channel_key_id), g))
        .collect();

    for req in requested {
        let Some(&model_id) = model_id_by_name.get(&req.model_name) else {
            return Err(format!(
                "channel model \"{}\" does not belong to channel {channel_id}",
                req.model_name
            ));
        };
        let Some(&key_id) = key_id_by_name.get(&req.key_name) else {
            return Err(format!(
                "channel key \"{}\" does not belong to channel {channel_id}",
                req.key_name
            ));
        };
        if req.protocols == 0 || (req.protocols & !DEFINED_PROTOCOLS) != 0 {
            return Err(format!(
                "channel grant protocols {} is empty or contains undefined bits",
                req.protocols
            ));
        }
        if let Some(current) = existing_by_key.remove(&(model_id, key_id)) {
            if current.protocols != req.protocols {
                sqlx::query("UPDATE channel_grants SET protocols = ? WHERE id = ?")
                    .bind(req.protocols)
                    .bind(current.id)
                    .execute(&mut **tx)
                    .await
                    .map_err(|e| format!("failed to update channel grant: {e}"))?;
            }
            continue;
        }
        sqlx::query("INSERT INTO channel_grants(channel_model_id, channel_key_id, protocols) VALUES (?, ?, ?)")
            .bind(model_id)
            .bind(key_id)
            .bind(req.protocols)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to create channel grant: {e}"))?;
    }
    let deleted: Vec<i32> = existing_by_key.values().map(|g| g.id).collect();
    if deleted.is_empty() {
        return Ok(());
    }
    clear_active_items_for_grants(tx, &deleted).await?;
    for id in deleted {
        sqlx::query("DELETE FROM channel_grants WHERE id = ?")
            .bind(id)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to delete channel grants: {e}"))?;
    }
    Ok(())
}

async fn sync_channel_children(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    channel_id: i32,
    detail: &ChannelDetail,
) -> Result<(), String> {
    sync_channel_keys(tx, channel_id, &detail.keys).await?;
    sync_channel_models(tx, channel_id, &detail.models, &detail.model_meta).await?;
    sync_channel_grants(tx, channel_id, &detail.grants).await
}

pub async fn create(
    state: &AppState,
    mut detail: ChannelDetail,
) -> Result<ChannelDetail, String> {
    normalize_channel_detail(&mut detail)?;
    let cfg = detail.config.clone();
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, proxy_mode, proxy_target, proxy_fallback, custom_header, param_override, match_regex, auto_group, ws_mode, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
    )
    .bind(&cfg.name)
    .bind(&cfg.dialect)
    .bind(cfg.enabled)
    .bind(&cfg.base_url)
    .bind(&cfg.openai_chat_completion_path)
    .bind(&cfg.openai_response_path)
    .bind(&cfg.anthropic_message_path)
    .bind(&cfg.openai_image_generation_path)
    .bind(&cfg.openai_image_edit_path)
    .bind(&cfg.openai_image_variation_path)
    .bind(cfg.proxy)
    .bind(&cfg.channel_proxy)
    .bind(&cfg.proxy_mode)
    .bind(&cfg.proxy_target)
    .bind(&cfg.proxy_fallback)
    .bind(serde_json::to_string(&cfg.custom_header).unwrap_or_else(|_| "[]".into()))
    .bind(&cfg.param_override)
    .bind(&cfg.match_regex)
    .bind(cfg.auto_group)
    .bind(&cfg.ws_mode)
    .bind(cfg.schedule_enabled)
    .bind(&cfg.schedule_start)
    .bind(&cfg.schedule_end)
    .bind(serde_json::to_string(&cfg.schedule_days).unwrap_or_else(|_| "[]".into()))
    .bind(&cfg.schedule_timezone)
    .bind(serde_json::to_string(&cfg.route_policy).unwrap_or_else(|_| "{}".into()))
    .fetch_one(&mut *tx)
    .await
    .map_err(|e| format!("failed to create channel: {e}"))?;
    sync_channel_children(&mut tx, id as i32, &detail).await?;
    tx.commit().await.map_err(|e| e.to_string())?;
    if let Ok(mut cache) = state.cache.write() {
        cache
            .channels
            .insert(id as i32, Channel::from_config(id as i32, cfg));
    }
    reload_channel_children(state, id as i32).await?;
    detail.id = id as i32;
    detail_get(state, id as i32)
}

pub async fn update(
    state: &AppState,
    mut detail: ChannelDetail,
) -> Result<ChannelDetail, String> {
    {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        if !cache.channels.contains_key(&detail.id) {
            return Err("channel not found".into());
        }
    }
    normalize_channel_detail(&mut detail)?;
    let cfg = detail.config.clone();
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    sqlx::query("UPDATE channels SET name = ?, dialect = ?, enabled = ?, base_url = ?, openai_chat_completion_path = ?, openai_response_path = ?, anthropic_message_path = ?, openai_image_generation_path = ?, openai_image_edit_path = ?, openai_image_variation_path = ?, proxy = ?, channel_proxy = ?, proxy_mode = ?, proxy_target = ?, proxy_fallback = ?, custom_header = ?, param_override = ?, match_regex = ?, auto_group = ?, ws_mode = ?, schedule_enabled = ?, schedule_start = ?, schedule_end = ?, schedule_days = ?, schedule_timezone = ?, route_policy = ? WHERE id = ?")
        .bind(&cfg.name)
        .bind(&cfg.dialect)
        .bind(cfg.enabled)
        .bind(&cfg.base_url)
        .bind(&cfg.openai_chat_completion_path)
        .bind(&cfg.openai_response_path)
        .bind(&cfg.anthropic_message_path)
        .bind(&cfg.openai_image_generation_path)
        .bind(&cfg.openai_image_edit_path)
        .bind(&cfg.openai_image_variation_path)
        .bind(cfg.proxy)
        .bind(&cfg.channel_proxy)
        .bind(&cfg.proxy_mode)
        .bind(&cfg.proxy_target)
        .bind(&cfg.proxy_fallback)
        .bind(serde_json::to_string(&cfg.custom_header).unwrap_or_else(|_| "[]".into()))
        .bind(&cfg.param_override)
        .bind(&cfg.match_regex)
        .bind(cfg.auto_group)
        .bind(&cfg.ws_mode)
        .bind(cfg.schedule_enabled)
        .bind(&cfg.schedule_start)
        .bind(&cfg.schedule_end)
        .bind(serde_json::to_string(&cfg.schedule_days).unwrap_or_else(|_| "[]".into()))
        .bind(&cfg.schedule_timezone)
        .bind(serde_json::to_string(&cfg.route_policy).unwrap_or_else(|_| "{}".into()))
        .bind(detail.id)
        .execute(&mut *tx)
        .await
        .map_err(|e| format!("failed to update channel: {e}"))?;
    sync_channel_children(&mut tx, detail.id, &detail).await?;
    tx.commit().await.map_err(|e| e.to_string())?;

    if let Ok(mut cache) = state.cache.write() {
        let mut ch = Channel::from_config(detail.id, cfg);
        if let Some(cached) = cache.channels.get(&detail.id) {
            ch.stats = cached.stats;
        }
        cache.channels.insert(detail.id, ch);
    }
    reload_channel_children(state, detail.id).await?;
    crate::op::group::refresh_cache(state).await?;
    detail_get(state, detail.id)
}

pub async fn set_enabled(state: &AppState, id: i32, enabled: bool) -> Result<(), String> {
    {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        if !cache.channels.contains_key(&id) {
            return Err("channel not found".into());
        }
    }
    sqlx::query("UPDATE channels SET enabled = ? WHERE id = ?")
        .bind(enabled)
        .bind(id)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut cache) = state.cache.write() {
        if let Some(ch) = cache.channels.get_mut(&id) {
            ch.config.enabled = enabled;
        }
    }
    Ok(())
}

pub async fn delete(state: &AppState, id: i32) -> Result<(), String> {
    let grant_ids: Vec<i32>;
    {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        if !cache.channels.contains_key(&id) {
            return Err("channel not found".into());
        }
        let model_ids: HashSet<i32> = cache
            .channel_models
            .values()
            .filter(|m| m.channel_id == id)
            .map(|m| m.id)
            .collect();
        grant_ids = cache
            .channel_grants
            .values()
            .filter(|g| model_ids.contains(&g.channel_model_id))
            .map(|g| g.id)
            .collect();
    }
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    clear_active_items_for_grants(&mut tx, &grant_ids).await?;
    sqlx::query("DELETE FROM channels WHERE id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| format!("failed to delete channel: {e}"))?;
    tx.commit().await.map_err(|e| e.to_string())?;

    let removed_key_ids: Vec<i32>;
    let removed_model_ids: Vec<i32>;
    {
        let mut cache = state.cache.write().map_err(|e| e.to_string())?;
        cache.channels.remove(&id);
        removed_key_ids = cache
            .channel_keys
            .values()
            .filter(|k| k.channel_id == id)
            .map(|k| k.id)
            .collect();
        removed_model_ids = cache
            .channel_models
            .values()
            .filter(|m| m.channel_id == id)
            .map(|m| m.id)
            .collect();
        cache.channel_keys.retain(|_, k| k.channel_id != id);
        cache.channel_models.retain(|_, m| m.channel_id != id);
        for gid in &grant_ids {
            cache.channel_grants.remove(gid);
        }
    }
    if let Ok(mut stats) = state.stats.lock() {
        stats.dirty_channels.remove(&id);
        for kid in removed_key_ids {
            stats.dirty_keys.remove(&kid);
        }
        for mid in removed_model_ids {
            stats.dirty_models.remove(&mid);
        }
    }
    crate::op::group::refresh_cache(state).await?;
    Ok(())
}

pub fn get(state: &AppState, id: i32) -> Result<Channel, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    cache
        .channels
        .get(&id)
        .cloned()
        .ok_or_else(|| "channel not found".to_string())
}

/// Grant with model and key attached; validates key enabled and existence.
pub fn grant_get(state: &AppState, id: i32) -> Result<ChannelGrant, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    let grant = cache
        .channel_grants
        .get(&id)
        .cloned()
        .ok_or_else(|| "channel grant not found".to_string())?;
    let model = cache
        .channel_models
        .get(&grant.channel_model_id)
        .cloned()
        .ok_or_else(|| format!("channel model {} not found", grant.channel_model_id))?;
    let key = cache
        .channel_keys
        .get(&grant.channel_key_id)
        .cloned()
        .ok_or_else(|| format!("channel key {} not found", grant.channel_key_id))?;
    if !key.config.enabled {
        return Err(format!("channel key {} is disabled", key.id));
    }
    let mut out = grant;
    out.channel_model = Some(Box::new(model));
    out.channel_key = Some(Box::new(key));
    Ok(out)
}

pub fn grant_candidates(state: &AppState) -> Vec<ChannelGrantCandidate> {
    let cache = match state.cache.read() {
        Ok(c) => c,
        Err(_) => return Vec::new(),
    };
    let now = Utc::now().fixed_offset();
    let mut candidates = Vec::new();
    for grant in cache.channel_grants.values() {
        let (Some(model), Some(key)) = (
            cache.channel_models.get(&grant.channel_model_id),
            cache.channel_keys.get(&grant.channel_key_id),
        ) else {
            continue;
        };
        let Some(channel) = cache.channels.get(&model.channel_id) else {
            continue;
        };
        candidates.push(ChannelGrantCandidate {
            id: grant.id,
            channel_id: channel.id,
            channel_name: channel.config.name.clone(),
            model_name: model.name.clone(),
            key_name: key.config.name.clone(),
            protocols: grant.protocols,
            max_context_tokens: model.max_context_tokens,
            max_output_tokens: model.max_output_tokens,
            capabilities: model.capabilities.clone().unwrap_or_default(),
            available: schedule::is_available_at(
                channel.config.enabled,
                channel.config.schedule_enabled,
                &channel.config.schedule_start,
                &channel.config.schedule_end,
                &channel.config.schedule_days,
                &channel.config.schedule_timezone,
                now,
            ) && key.config.enabled,
        });
    }
    candidates.sort_by(|a, b| {
        a.channel_id
            .cmp(&b.channel_id)
            .then_with(|| a.model_name.cmp(&b.model_name))
            .then_with(|| a.key_name.cmp(&b.key_name))
    });
    candidates
}

/// Resolve an HTTP client for a channel/key using current state caches (async runtime snapshot).
pub async fn resolve_http_client_async(
    state: &AppState,
    channel: &Channel,
    key: Option<&ChannelKey>,
) -> Result<(reqwest::Client, bool), String> {
    let global_proxy = state
        .setting_get_string(crate::settings::KEY_PROXY_URL)
        .unwrap_or_default();
    let runtime = match state.proxy_engine.lock().ok().and_then(|g| g.clone()) {
        Some(mgr) => mgr.snapshot_runtime().await,
        None => crate::proxyengine::RuntimeSnapshot::default(),
    };
    let node_lookup: &(dyn Fn(&str) -> Option<ProxyNode> + Sync) = &|node_key: &str| {
        state
            .proxy_node_cache
            .read()
            .ok()
            .and_then(|c| c.get(node_key).cloned())
    };
    crate::rhttp::resolve_client(
        &state.rhttp,
        channel,
        key,
        &global_proxy,
        &runtime,
        node_lookup,
    )
}

/// Active channel check using current time.
pub fn channel_is_available(channel: &Channel) -> bool {
    schedule::is_available_at(
        channel.config.enabled,
        channel.config.schedule_enabled,
        &channel.config.schedule_start,
        &channel.config.schedule_end,
        &channel.config.schedule_days,
        &channel.config.schedule_timezone,
        Utc::now().fixed_offset(),
    )
}

pub fn now_fixed() -> chrono::DateTime<FixedOffset> {
    Utc::now().fixed_offset()
}
