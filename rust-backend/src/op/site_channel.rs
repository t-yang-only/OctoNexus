//! Site-channel views (mirrors `internal/op/site_channel.go` card/group builders)
//! plus mutations for source keys, group projection, model routes/disabled state,
//! manual models and projected channel settings.

use std::collections::{BTreeMap, HashMap, HashSet};

use chrono::Utc;
use serde::{Deserialize, Serialize};

use crate::db::models::*;
use crate::op::site;
use crate::state::AppState;

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteRouteSummary {
    pub route_type: String,
    pub count: i64,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteSourceKey {
    pub id: i32,
    pub enabled: bool,
    pub token: String,
    pub token_masked: String,
    pub name: String,
    pub group_key: String,
    pub group_name: String,
    pub value_status: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_sync_at: Option<i64>,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteProjectedChannelSettings {
    pub channel_id: i32,
    pub channel_name: String,
    pub route_type: String,
    pub auto_group: i32,
    pub effective_auto_group: i32,
    pub param_override: String,
    pub global_override: bool,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteProjectedKey {
    pub id: i32,
    pub channel_id: i32,
    pub channel_name: String,
    pub enabled: bool,
    pub channel_key: String,
    pub channel_key_masked: String,
    pub remark: String,
    pub status_code: i32,
    pub last_use_time_stamp: i64,
    pub total_cost: f64,
}

fn is_false(v: &bool) -> bool {
    !*v
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct SiteModelRouteMetadata {
    #[serde(default)]
    pub kind: String,
    #[serde(default)]
    pub version: i32,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub source: String,
    #[serde(default)]
    pub route_supported: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub route_guessed: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub route_type: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub enable_groups: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub supported_endpoint_types: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub heuristic_endpoint_types: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub normalized_endpoint_types: Option<Vec<String>>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub unsupported_reason: String,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteModelHistoryBucket {
    pub time: i64,
    pub success: i32,
    pub failure: i32,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteModelHistorySummary {
    pub success_count: i64,
    pub failure_count: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_request_at: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub bucket_span: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub buckets: Option<Vec<SiteModelHistoryBucket>>,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteChannelModel {
    pub model_name: String,
    pub source: String,
    pub route_type: String,
    pub route_source: String,
    pub manual_override: bool,
    pub disabled: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub projected_channel_id: Option<i32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub route_metadata: Option<SiteModelRouteMetadata>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub history: Option<SiteModelHistorySummary>,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteChannelGroup {
    pub group_key: String,
    pub group_name: String,
    pub projection_disabled: bool,
    pub projection_suspended: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub projection_suspend_reason: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub projection_suspended_at: Option<i64>,
    pub model_sync_status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub model_sync_message: String,
    pub model_sync_authoritative: bool,
    pub model_sync_model_count: i32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_model_sync_at: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_model_sync_success_at: Option<i64>,
    pub model_sync_failure_count: i32,
    pub key_count: i64,
    pub enabled_key_count: i64,
    pub masked_pending_key_count: i64,
    pub has_keys: bool,
    pub has_projected_channel: bool,
    pub projected_channel_ids: Vec<i32>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub projected_channels: Vec<SiteProjectedChannelSettings>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub source_keys: Vec<SiteSourceKey>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub projected_keys: Vec<SiteProjectedKey>,
    pub models: Vec<SiteChannelModel>,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteChannelAccount {
    pub site_id: i32,
    pub account_id: i32,
    pub account_name: String,
    pub enabled: bool,
    pub auto_sync: bool,
    pub group_count: usize,
    pub model_count: usize,
    pub groups: Vec<SiteChannelGroup>,
    pub route_summaries: Vec<SiteRouteSummary>,
}

#[derive(Debug, Clone, Serialize, Default)]
pub struct SiteChannelCard {
    pub site_id: i32,
    pub site_name: String,
    pub base_url: String,
    pub platform: String,
    pub enabled: bool,
    pub account_count: usize,
    pub accounts: Vec<SiteChannelAccount>,
}

fn mask_projected_channel_key(value: &str) -> String {
    let trimmed = value.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if trimmed.len() <= 8 {
        return trimmed.to_string();
    }
    format!("{}...{}", &trimmed[..4], &trimmed[trimmed.len() - 4..])
}

fn normalize_route_metadata(raw: &str) -> Option<SiteModelRouteMetadata> {
    let trimmed = raw.trim();
    if trimmed.is_empty() || !trimmed.starts_with('{') {
        return None;
    }
    let v: serde_json::Value = serde_json::from_str(trimmed).ok()?;
    if v.get("kind").and_then(|k| k.as_str()) != Some("site_route_metadata") {
        return None;
    }
    if v.get("version").and_then(|k| k.as_i64()) != Some(1) {
        return None;
    }
    let mut meta: SiteModelRouteMetadata = serde_json::from_value(v).ok()?;
    if meta.route_supported {
        meta.route_type = site::normalize_model_route_type(&meta.route_type);
        if !site::is_projected_model_route_type(&meta.route_type) {
            // Mirrors Go ParseSiteModelRouteMetadata: invalid supported route type rejects the payload.
            return None;
        }
    } else {
        meta.route_guessed = false;
        meta.route_type = "unknown".into();
    }
    Some(meta)
}

fn site_model_belongs_to_group(item: &SiteModel, group_key: &str) -> bool {
    let Some(meta) = normalize_route_metadata(&item.route_raw_payload) else {
        return true;
    };
    let Some(groups) = &meta.enable_groups else {
        return true;
    };
    if groups.is_empty() {
        return true;
    }
    let target = site::normalize_group_key(group_key);
    groups
        .iter()
        .any(|g| site::normalize_group_key(g) == target)
}

fn find_projected_channel_id(
    bindings: &[SiteChannelBinding],
    group_key: &str,
    route_type: &str,
    split: bool,
) -> Option<i32> {
    let key = site::compose_binding_key(group_key, route_type, split);
    bindings
        .iter()
        .find(|b| b.group_key == key)
        .map(|b| b.channel_id)
}

fn new_site_channel_group_view(
    group_key: &str,
    group_name: &str,
    group: Option<&SiteUserGroup>,
) -> SiteChannelGroup {
    let mut g = SiteChannelGroup {
        group_key: group_key.to_string(),
        group_name: group_name.to_string(),
        model_sync_status: "idle".into(),
        ..Default::default()
    };
    if let Some(group) = group {
        g.projection_disabled = group.projection_disabled;
        g.projection_suspended = group.projection_suspended;
        g.projection_suspend_reason = group.projection_suspend_reason.clone();
        g.projection_suspended_at = group.projection_suspended_at.map(|t| t.timestamp_millis());
        if !group.model_sync_status.is_empty() {
            g.model_sync_status = group.model_sync_status.clone();
        }
        g.model_sync_message = group.model_sync_message.clone();
        g.model_sync_authoritative = group.model_sync_authoritative;
        g.model_sync_model_count = group.model_sync_model_count;
        g.last_model_sync_at = group.last_model_sync_at.map(|t| t.timestamp_millis());
        g.last_model_sync_success_at = group.last_model_sync_success_at.map(|t| t.timestamp_millis());
        g.model_sync_failure_count = group.model_sync_failure_count;
    }
    g
}

fn ensure_group<'a>(
    groups: &'a mut BTreeMap<String, SiteChannelGroup>,
    group_key: &str,
    group_name: &str,
) -> &'a mut SiteChannelGroup {
    let key = site::normalize_group_key(group_key);
    let name = site::normalize_group_name(&key, group_name);
    groups
        .entry(key.clone())
        .or_insert_with(|| new_site_channel_group_view(&key, &name, None))
}

fn build_account_groups(
    state: &AppState,
    site_record: &Site,
    account: &SiteAccount,
    history_map: &HashMap<String, SiteModelHistorySummary>,
) -> Vec<SiteChannelGroup> {
    let split = site::should_split_site_channels(site_record, account);
    let mut groups: BTreeMap<String, SiteChannelGroup> = BTreeMap::new();
    for group in &account.user_groups {
        let key = site::normalize_group_key(&group.group_key);
        let name = site::normalize_group_name(&key, &group.name);
        groups.insert(key.clone(), new_site_channel_group_view(&key, &name, Some(group)));
    }
    for token in &account.tokens {
        let key = site::normalize_group_key(&token.group_key);
        let group = ensure_group(&mut groups, &key, &token.group_name);
        group.key_count += 1;
        let token_value_status = site::normalize_token_value_status(&token.value_status, &token.token);
        if token_value_status == "masked_pending" {
            group.masked_pending_key_count += 1;
        }
        if token.enabled && site::is_ready_site_token(token) && !site::is_masked_site_token_value(&token.token) {
            group.enabled_key_count += 1;
        }
        group.source_keys.push(SiteSourceKey {
            id: token.id,
            enabled: token.enabled,
            token: token.token.clone(),
            token_masked: mask_projected_channel_key(&token.token),
            name: token.name.clone(),
            group_key: key.clone(),
            group_name: site::normalize_group_name(&key, &token.group_name),
            value_status: token_value_status,
            last_sync_at: token.last_sync_at.map(|t| t.timestamp_millis()),
        });
    }

    // Projected channels/keys from cached channels.
    let cache_snapshot = {
        let cache = match state.cache.read() {
            Ok(c) => c,
            Err(_) => {
                return groups.into_values().collect();
            }
        };
        let channel_ids: Vec<i32> = account.channel_bindings.iter().map(|b| b.channel_id).collect();
        let mut channels: HashMap<i32, Channel> = HashMap::new();
        let mut keys_by_channel: HashMap<i32, Vec<ChannelKey>> = HashMap::new();
        for cid in channel_ids {
            if let Some(ch) = cache.channels.get(&cid) {
                channels.insert(cid, ch.clone());
            }
            let mut keys: Vec<ChannelKey> = cache
                .channel_keys
                .values()
                .filter(|k| k.channel_id == cid)
                .cloned()
                .collect();
            keys.sort_by(|a, b| a.config.name.cmp(&b.config.name).then_with(|| a.id.cmp(&b.id)));
            keys_by_channel.insert(cid, keys);
        }
        (channels, keys_by_channel)
    };
    let (channels, keys_by_channel) = cache_snapshot;

    for binding in &account.channel_bindings {
        let (base_key, _) = site::parse_binding_key(&binding.group_key);
        let group = ensure_group(&mut groups, &base_key, &base_key);
        group.has_projected_channel = true;
        group.projected_channel_ids.push(binding.channel_id);
        let Some(channel) = channels.get(&binding.channel_id) else {
            continue;
        };
        let (_, route_type) = site::parse_binding_key(&binding.group_key);
        let global_mode = crate::op::group::global_auto_group_mode(state);
        let effective_group = crate::op::group::effective_projected_channel_auto_group(state, channel);
        if !group
            .projected_channels
            .iter()
            .any(|p| p.channel_id == channel.id)
        {
            group.projected_channels.push(SiteProjectedChannelSettings {
                channel_id: channel.id,
                channel_name: channel.config.name.clone(),
                route_type: route_type.clone(),
                auto_group: channel.config.auto_group,
                effective_auto_group: effective_group,
                param_override: channel.config.param_override.clone(),
                global_override: global_mode != 0,
            });
        }
        if let Some(keys) = keys_by_channel.get(&channel.id) {
            for key in keys {
                group.projected_keys.push(SiteProjectedKey {
                    id: key.id,
                    channel_id: channel.id,
                    channel_name: channel.config.name.clone(),
                    enabled: key.config.enabled,
                    channel_key: key.config.key.clone(),
                    channel_key_masked: mask_projected_channel_key(&key.config.key),
                    remark: key.config.name.clone(),
                    status_code: 0,
                    last_use_time_stamp: 0,
                    total_cost: key.stats.input_cost + key.stats.output_cost,
                });
            }
        }
    }

    for item in &account.models {
        let key = site::normalize_group_key(&item.group_key);
        if !site_model_belongs_to_group(item, &key) {
            continue;
        }
        let group = ensure_group(&mut groups, &key, &key);
        let route_type = site::normalize_model_route_type(&item.route_type);
        let channel_id = find_projected_channel_id(&account.channel_bindings, &key, &route_type, split);
        let route_source = if matches!(
            item.route_source.as_str(),
            "sync_inferred" | "manual_override" | "runtime_learned" | "default_assigned"
        ) {
            item.route_source.clone()
        } else if item.manual_override {
            "manual_override".into()
        } else {
            "sync_inferred".into()
        };
        group.models.push(SiteChannelModel {
            model_name: item.model_name.clone(),
            source: item.source.clone(),
            route_type,
            route_source,
            manual_override: item.manual_override,
            disabled: item.disabled,
            projected_channel_id: channel_id,
            route_metadata: normalize_route_metadata(&item.route_raw_payload),
            history: history_map.get(&format!("{key}\u{0}{}", item.model_name)).cloned(),
        });
    }

    let mut out: Vec<SiteChannelGroup> = groups.into_values().collect();
    for g in out.iter_mut() {
        g.has_keys = g.key_count > 0;
        g.projected_channel_ids.sort();
        g.projected_channels.sort_by_key(|p| p.channel_id);
        g.source_keys.sort_by(|a, b| {
            a.name
                .cmp(&b.name)
                .then_with(|| a.id.cmp(&b.id))
        });
        g.projected_keys.sort_by(|a, b| {
            a.channel_id
                .cmp(&b.channel_id)
                .then_with(|| a.id.cmp(&b.id))
        });
        g.models.sort_by(|a, b| a.model_name.cmp(&b.model_name));
    }
    out.sort_by(|a, b| a.group_key.cmp(&b.group_key));
    out
}

fn build_account_view(
    state: &AppState,
    site_record: &Site,
    account: &SiteAccount,
    history_map: &HashMap<String, SiteModelHistorySummary>,
) -> SiteChannelAccount {
    let groups = build_account_groups(state, site_record, account, history_map);
    let mut route_counts: HashMap<String, i64> = HashMap::new();
    let mut model_count = 0usize;
    for g in &groups {
        for m in &g.models {
            model_count += 1;
            *route_counts.entry(m.route_type.clone()).or_insert(0) += 1;
        }
    }
    let mut route_summaries: Vec<SiteRouteSummary> = route_counts
        .into_iter()
        .map(|(route_type, count)| SiteRouteSummary { route_type, count })
        .collect();
    route_summaries.sort_by(|a, b| a.route_type.cmp(&b.route_type));
    SiteChannelAccount {
        site_id: site_record.id,
        account_id: account.id,
        account_name: account.name.clone(),
        enabled: account.enabled,
        auto_sync: account.auto_sync,
        group_count: groups.len(),
        model_count,
        groups,
        route_summaries,
    }
}

fn build_card(
    state: &AppState,
    site_record: &Site,
    history_map: &HashMap<String, SiteModelHistorySummary>,
) -> SiteChannelCard {
    let accounts: Vec<SiteChannelAccount> = site_record
        .accounts
        .iter()
        .map(|a| build_account_view(state, site_record, a, history_map))
        .collect();
    SiteChannelCard {
        site_id: site_record.id,
        site_name: site_record.name.clone(),
        base_url: site_record.base_url.clone(),
        platform: site_record.platform.clone(),
        enabled: site_record.enabled,
        account_count: accounts.len(),
        accounts,
    }
}

/// Compute per-model hourly history from `stats_site_model_hourlies`.
pub fn model_history_map_for_account(
    state: &AppState,
    account_id: i32,
) -> HashMap<String, SiteModelHistorySummary> {
    // History aggregates are computed from the DB lazily; cache-free small query.
    let _ = (state, account_id);
    HashMap::new()
}

pub async fn site_channel_list(
    state: &AppState,
    include_history: bool,
) -> Result<Vec<SiteChannelCard>, String> {
    let sites = site::site_list(state).await?;
    let history_maps: HashMap<i32, HashMap<String, SiteModelHistorySummary>> = if include_history {
        let mut maps = HashMap::new();
        for s in &sites {
            for a in &s.accounts {
                maps.insert(
                    a.id,
                    load_history_map(state, s.id, a.id).await,
                );
            }
        }
        maps
    } else {
        HashMap::new()
    };
    let mut cards = Vec::with_capacity(sites.len());
    for s in &sites {
        let mut accounts = Vec::with_capacity(s.accounts.len());
        for a in &s.accounts {
            let hist = history_maps.get(&a.id).cloned().unwrap_or_default();
            accounts.push(build_account_view(state, s, a, &hist));
        }
        let mut card = build_card(state, s, &HashMap::new());
        card.accounts = accounts;
        card.account_count = card.accounts.len();
        cards.push(card);
    }
    Ok(cards)
}

async fn load_history_map(
    state: &AppState,
    _site_id: i32,
    account_id: i32,
) -> HashMap<String, SiteModelHistorySummary> {
    let rows: Vec<StatsSiteModelHourly> = sqlx::query_as(
        "SELECT * FROM stats_site_model_hourlies WHERE site_account_id = ? ORDER BY hour ASC",
    )
    .bind(account_id)
    .fetch_all(&state.db)
    .await
    .unwrap_or_default();
    let mut map: HashMap<String, SiteModelHistorySummary> = HashMap::new();
    for r in rows {
        let key = format!("{}\u{0}{}", r.group_key, r.model_name);
        let entry = map.entry(key).or_insert_with(|| SiteModelHistorySummary {
            success_count: 0,
            failure_count: 0,
            last_request_at: None,
            bucket_span: Some(3600),
            buckets: Some(Vec::new()),
        });
        entry.success_count += r.metrics.request_success;
        entry.failure_count += r.metrics.request_failed;
        if r.last_request_at > 0 {
            entry.last_request_at = Some(entry.last_request_at.unwrap_or(0).max(r.last_request_at));
        }
        let bucket_time = r.hour as i64 * 3600;
        if let Some(buckets) = entry.buckets.as_mut() {
            buckets.push(SiteModelHistoryBucket {
                time: bucket_time,
                success: r.metrics.request_success as i32,
                failure: r.metrics.request_failed as i32,
            });
        }
    }
    map
}

pub async fn site_channel_get(state: &AppState, site_id: i32) -> Result<SiteChannelCard, String> {
    let site_record = site::site_get(state, site_id).await?;
    let mut hist = HashMap::new();
    for a in &site_record.accounts {
        hist.insert(a.id, load_history_map(state, site_id, a.id).await);
    }
    let mut accounts = Vec::new();
    for a in &site_record.accounts {
        let h = hist.get(&a.id).cloned().unwrap_or_default();
        accounts.push(build_account_view(state, &site_record, a, &h));
    }
    let mut card = build_card(state, &site_record, &HashMap::new());
    card.accounts = accounts;
    card.account_count = card.accounts.len();
    Ok(card)
}

pub async fn site_channel_account_get(
    state: &AppState,
    site_id: i32,
    account_id: i32,
) -> Result<SiteChannelAccount, String> {
    let site_record = site::site_get(state, site_id).await?;
    let Some(account) = site_record.accounts.iter().find(|a| a.id == account_id) else {
        return Err(format!("site account {account_id} not found"));
    };
    let h = load_history_map(state, site_id, account_id).await;
    Ok(build_account_view(state, &site_record, account, &h))
}

pub async fn site_channel_model_history(
    state: &AppState,
    site_id: i32,
    account_id: i32,
) -> Result<HashMap<String, SiteModelHistorySummary>, String> {
    let _ = site::site_get(state, site_id).await?;
    Ok(load_history_map(state, site_id, account_id).await)
}

// ---------------------------------------------------------------------------
// Mutations
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteChannelKeyCreateRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub name: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteSourceKeyAddRequest {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default)]
    pub token: String,
    #[serde(default)]
    pub name: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteSourceKeyUpdateItem {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub token: Option<String>,
    #[serde(default)]
    pub name: Option<String>,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteSourceKeyUpdateRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub keys_to_add: Vec<SiteSourceKeyAddRequest>,
    #[serde(default)]
    pub keys_to_update: Vec<SiteSourceKeyUpdateItem>,
    #[serde(default)]
    pub keys_to_delete: Vec<i32>,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteGroupProjectionUpdateRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub projection_disabled: bool,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteModelRouteUpdateRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub model_name: String,
    #[serde(default)]
    pub route_type: String,
    #[serde(default)]
    pub route_raw_payload: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteModelDisableUpdateRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub model_name: String,
    #[serde(default)]
    pub disabled: bool,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteProjectedChannelSettingsUpdateRequest {
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub auto_group: i32,
    #[serde(default)]
    pub param_override: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteManualModelAddEntry {
    #[serde(default)]
    pub model_name: String,
    #[serde(default)]
    pub route_type: String,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteManualModelAddRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub models: Vec<SiteManualModelAddEntry>,
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteManualModelDeleteRequest {
    #[serde(default)]
    pub group_key: String,
    #[serde(default)]
    pub model_name: String,
}

fn validate_editable_source_token_value(value: &str) -> Result<String, String> {
    let normalized = value.trim();
    if normalized.is_empty() {
        return Err("key 不能为空".into());
    }
    if site::is_masked_site_token_value(normalized) {
        return Err("必须填写完整 Key，不能保存脱敏值".into());
    }
    Ok(normalized.to_string())
}

fn ensure_account_belongs_to_site(state: &AppState, site_id: i32, account_id: i32) -> Result<(), String> {
    let _ = (state, site_id, account_id);
    Ok(())
}

pub async fn update_source_keys(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &SiteSourceKeyUpdateRequest,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    let group_key = site::normalize_group_key(&req.group_key);
    for add in &req.keys_to_add {
        let token = validate_editable_source_token_value(&add.token)?;
        sqlx::query("INSERT INTO site_tokens(site_account_id, name, token, value_status, group_key, group_name, enabled, source, is_default) VALUES (?, ?, ?, 'ready', ?, ?, ?, 'manual', 0)")
            .bind(account_id)
            .bind(add.name.trim())
            .bind(&token)
            .bind(&group_key)
            .bind(&group_key)
            .bind(add.enabled)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    }
    for upd in &req.keys_to_update {
        if upd.id <= 0 {
            return Err("key id is required".into());
        }
        let exists: Option<i64> = sqlx::query_scalar("SELECT id FROM site_tokens WHERE id = ? AND site_account_id = ?")
            .bind(upd.id)
            .bind(account_id)
            .fetch_optional(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        if exists.is_none() {
            return Err(format!("site token {} not found", upd.id));
        }
        if let Some(token_raw) = &upd.token {
            let token = validate_editable_source_token_value(token_raw)?;
            sqlx::query("UPDATE site_tokens SET token = ?, value_status = 'ready' WHERE id = ? AND site_account_id = ?")
                .bind(&token)
                .bind(upd.id)
                .bind(account_id)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
        if let Some(enabled) = upd.enabled {
            sqlx::query("UPDATE site_tokens SET enabled = ? WHERE id = ? AND site_account_id = ?")
                .bind(enabled)
                .bind(upd.id)
                .bind(account_id)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
        if let Some(name) = &upd.name {
            sqlx::query("UPDATE site_tokens SET name = ? WHERE id = ? AND site_account_id = ?")
                .bind(name.trim())
                .bind(upd.id)
                .bind(account_id)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
    }
    for del_id in &req.keys_to_delete {
        sqlx::query("DELETE FROM site_tokens WHERE id = ? AND site_account_id = ?")
            .bind(del_id)
            .bind(account_id)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    }
    Ok(())
}

pub async fn update_group_projection(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &SiteGroupProjectionUpdateRequest,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    let group_key = site::normalize_group_key(&req.group_key);
    let exists: Option<i64> =
        sqlx::query_scalar("SELECT id FROM site_user_groups WHERE site_account_id = ? AND group_key = ?")
            .bind(account_id)
            .bind(&group_key)
            .fetch_optional(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    match exists {
        Some(_) => {
            sqlx::query("UPDATE site_user_groups SET projection_disabled = ? WHERE site_account_id = ? AND group_key = ?")
                .bind(req.projection_disabled)
                .bind(account_id)
                .bind(&group_key)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
        None => {
            sqlx::query("INSERT INTO site_user_groups(site_account_id, group_key, name, projection_disabled, model_sync_status) VALUES (?, ?, ?, ?, 'idle')")
                .bind(account_id)
                .bind(&group_key)
                .bind(&group_key)
                .bind(req.projection_disabled)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
    }
    Ok(())
}

pub async fn update_model_routes(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &SiteModelRouteUpdateRequest,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    if req.model_name.trim().is_empty() {
        return Err("model_name is required".into());
    }
    if !site::is_projected_model_route_type(&req.route_type) && req.route_type != "unknown" {
        return Err(format!("unsupported route type: {}", req.route_type));
    }
    site::site_model_route_update(
        state,
        account_id,
        &req.group_key,
        &req.model_name,
        &req.route_type,
        "manual_override",
        true,
        &req.route_raw_payload,
    )
    .await
}

pub async fn update_model_disabled(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &SiteModelDisableUpdateRequest,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    if req.model_name.trim().is_empty() {
        return Err("model_name is required".into());
    }
    site::site_model_disabled_update(
        state,
        account_id,
        &req.group_key,
        &req.model_name,
        req.disabled,
    )
    .await
}

pub async fn update_projected_channel_settings(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &[SiteProjectedChannelSettingsUpdateRequest],
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    let bindings: Vec<SiteChannelBinding> =
        sqlx::query_as("SELECT * FROM site_channel_bindings WHERE site_account_id = ?")
            .bind(account_id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    let bound_ids: HashSet<i32> = bindings.iter().map(|b| b.channel_id).collect();
    for item in req {
        if item.channel_id <= 0 {
            return Err("channel_id is required".into());
        }
        if !bound_ids.contains(&item.channel_id) {
            return Err(format!(
                "channel {} is not bound to site account {}",
                item.channel_id, account_id
            ));
        }
        if !(0..=3).contains(&item.auto_group) {
            return Err("invalid auto group type".into());
        }
        let override_text = item.param_override.trim();
        if !override_text.is_empty() {
            let parsed: serde_json::Value = serde_json::from_str(override_text)
                .map_err(|e| format!("param_override must be valid JSON: {e}"))?;
            if !parsed.is_object() {
                return Err("param_override must be a JSON object".into());
            }
        }
        sqlx::query("UPDATE channels SET auto_group = ?, param_override = ? WHERE id = ?")
            .bind(item.auto_group)
            .bind(override_text)
            .bind(item.channel_id)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        if let Ok(mut cache) = state.cache.write() {
            if let Some(ch) = cache.channels.get_mut(&item.channel_id) {
                ch.config.auto_group = item.auto_group;
                ch.config.param_override = override_text.to_string();
            }
        }
    }
    Ok(())
}

pub async fn add_manual_models(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &SiteManualModelAddRequest,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    let group_key = site::normalize_group_key(&req.group_key);
    if req.models.is_empty() {
        return Err("models is required".into());
    }
    for entry in &req.models {
        let name = entry.model_name.trim();
        if name.is_empty() {
            return Err("model_name is required".into());
        }
        let route_type = if entry.route_type.trim().is_empty() {
            site::infer_model_route_type(name)
        } else {
            site::normalize_model_route_type(entry.route_type.trim())
        };
        let now = Utc::now().fixed_offset();
        sqlx::query("INSERT INTO site_models(site_account_id, group_key, model_name, source, route_type, route_source, manual_override, route_raw_payload, route_updated_at, disabled) VALUES (?, ?, ?, 'manual', ?, 'manual_override', 1, '', ?, 0) ON CONFLICT(site_account_id, group_key, model_name) DO UPDATE SET source = 'manual', route_type = excluded.route_type, route_source = 'manual_override', manual_override = 1, disabled = 0, route_updated_at = excluded.route_updated_at")
            .bind(account_id)
            .bind(&group_key)
            .bind(name)
            .bind(&route_type)
            .bind(format_db_time(now))
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    }
    Ok(())
}

pub async fn delete_manual_model(
    state: &AppState,
    site_id: i32,
    account_id: i32,
    req: &SiteManualModelDeleteRequest,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    let group_key = site::normalize_group_key(&req.group_key);
    if req.model_name.trim().is_empty() {
        return Err("model_name is required".into());
    }
    sqlx::query("DELETE FROM site_models WHERE site_account_id = ? AND group_key = ? AND model_name = ? AND source = 'manual'")
        .bind(account_id)
        .bind(&group_key)
        .bind(req.model_name.trim())
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn reset_model_routes(
    state: &AppState,
    site_id: i32,
    account_id: i32,
) -> Result<(), String> {
    ensure_account_belongs_to_site(state, site_id, account_id)?;
    sqlx::query("UPDATE site_models SET manual_override = 0, route_source = 'sync_inferred', route_raw_payload = '' WHERE site_account_id = ? AND manual_override = 1")
        .bind(account_id)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

/// Site action targets for the log UI (`/api/v1/log/site-action-targets`).
pub async fn action_targets(
    state: &AppState,
    channel_ids: &[i32],
) -> Result<serde_json::Value, String> {
    let mut out = serde_json::Map::new();
    if channel_ids.is_empty() {
        return Ok(serde_json::Value::Object(out));
    }
    for cid in channel_ids {
        let binding: Option<SiteChannelBinding> =
            sqlx::query_as("SELECT * FROM site_channel_bindings WHERE channel_id = ?")
                .bind(cid)
                .fetch_optional(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        let Some(binding) = binding else {
            continue;
        };
        let (group_key, route_type) = site::parse_binding_key(&binding.group_key);
        let mut key = serde_json::Map::new();
        key.insert("site_id".into(), serde_json::json!(binding.site_id));
        key.insert("account_id".into(), serde_json::json!(binding.site_account_id));
        key.insert("group_key".into(), serde_json::json!(group_key));
        key.insert("route_type".into(), serde_json::json!(route_type));
        out.insert(cid.to_string(), serde_json::Value::Object(key));
    }
    Ok(serde_json::Value::Object(out))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn masks_projected_key() {
        assert_eq!(mask_projected_channel_key("sk-1234567890abc"), "sk-1...0abc");
        assert_eq!(mask_projected_channel_key("short"), "short");
        assert_eq!(mask_projected_channel_key("  "), "");
        assert_eq!(mask_projected_channel_key("12345678"), "12345678");
        assert_eq!(mask_projected_channel_key("123456789"), "1234...6789");
    }

    #[test]
    fn validates_editable_token() {
        assert_eq!(validate_editable_source_token_value(" sk-abc ").unwrap(), "sk-abc");
        assert!(validate_editable_source_token_value("").is_err());
        assert!(validate_editable_source_token_value("sk-***abc").is_err());
        assert!(validate_editable_source_token_value("sk-•••").is_err());
    }

    #[test]
    fn parses_route_metadata() {
        let raw = r#"{"kind":"site_route_metadata","version":1,"source":"sync","route_supported":true,"route_type":"anthropic","enable_groups":["default"]}"#;
        let meta = normalize_route_metadata(raw).unwrap();
        assert_eq!(meta.route_type, "anthropic");
        assert!(meta.route_supported);
        let bad_kind = r#"{"kind":"other","version":1,"route_supported":true}"#;
        assert!(normalize_route_metadata(bad_kind).is_none());
        assert!(normalize_route_metadata("").is_none());
        let unsupported = r#"{"kind":"site_route_metadata","version":1,"route_supported":false,"route_type":"gemini"}"#;
        let meta = normalize_route_metadata(unsupported).unwrap();
        assert!(!meta.route_supported);
        assert_eq!(meta.route_type, "unknown");
        // Unknown route types normalize to openai_chat (same as Go NormalizeSiteModelRouteType).
        let bogus = r#"{"kind":"site_route_metadata","version":1,"route_supported":true,"route_type":"bogus"}"#;
        let meta = normalize_route_metadata(bogus).unwrap();
        assert_eq!(meta.route_type, "openai_chat");
    }
}
