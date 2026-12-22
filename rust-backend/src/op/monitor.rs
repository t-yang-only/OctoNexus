//! Monitor operations (mirrors `internal/op/requestlog_monitor.go`):
//! token monitor totals, channel-model status cards, client analytics, and
//! monitor setting persistence (targets / mode / dismissed).

use std::collections::{HashMap, HashSet};
use std::sync::Arc;

use chrono::{DateTime, FixedOffset, Local, NaiveDate, TimeZone, Utc};
use serde::Serialize;
use sqlx::Row;

use crate::db::models::*;
use crate::settings::{
    ChannelStatusTarget, normalize_monitor_mode, normalize_monitor_targets,
    parse_monitor_dismissed, parse_monitor_targets,
};
use crate::state::AppState;

pub const DEFAULT_CHANNEL_STATUS_RECENT_LIMIT: usize = 60;
pub const MAX_CHANNEL_STATUS_RECENT_LIMIT: usize = 120;
pub const MAX_AUTO_DISCOVERED_STATUS_TARGETS: usize = 24;
pub const MAX_CLIENT_ANALYTICS_IP_ROWS: usize = 200;
const UNKNOWN_NAME: &str = "unknown";
const CHANNEL_KEY_SEPARATOR: &str = " · ";

// ---------------------------------------------------------------------------
// Settings persistence
// ---------------------------------------------------------------------------

pub async fn read_monitor_setting(state: &AppState, key: &str) -> String {
    if let Ok(raw) = state.setting_get_string(key) {
        return raw;
    }
    let row: Option<(String,)> = sqlx::query_as("SELECT value FROM settings WHERE key = ?")
        .bind(key)
        .fetch_optional(&state.db)
        .await
        .ok()
        .flatten();
    row.map(|(v,)| v).unwrap_or_default()
}

async fn upsert_monitor_setting(state: &AppState, key: &str, value: &str) -> Result<(), String> {
    if state.setting_set(key, value).await.is_ok() {
        return Ok(());
    }
    sqlx::query("INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value")
        .bind(key)
        .bind(value)
        .execute(&state.db)
        .await
        .map_err(|e| format!("save {key}: {e}"))?;
    if let Ok(mut cache) = state.cache.write() {
        cache.settings.insert(key.to_string(), value.to_string());
    }
    Ok(())
}

pub async fn channel_status_mode_get(state: &AppState) -> String {
    let raw = read_monitor_setting(state, crate::settings::KEY_MONITOR_CHANNEL_STATUS_MODE).await;
    normalize_monitor_mode(&raw).unwrap_or_else(|_| "auto".to_string())
}

pub async fn channel_status_mode_save(state: &AppState, raw: &str) -> Result<String, String> {
    let mode = normalize_monitor_mode(raw)?;
    upsert_monitor_setting(state, crate::settings::KEY_MONITOR_CHANNEL_STATUS_MODE, &mode).await?;
    Ok(mode)
}

pub async fn channel_status_targets_get(state: &AppState) -> Result<Vec<ChannelStatusTarget>, String> {
    let raw = read_monitor_setting(state, crate::settings::KEY_MONITOR_CHANNEL_STATUS_TARGETS).await;
    match parse_monitor_targets(&raw) {
        Ok(v) => Ok(v),
        Err(_) => Ok(Vec::new()),
    }
}

pub async fn channel_status_targets_save(
    state: &AppState,
    items: &[ChannelStatusTarget],
) -> Result<Vec<ChannelStatusTarget>, String> {
    let normalized = normalize_monitor_targets(items)?;
    let encoded = serde_json::to_string(&normalized).map_err(|e| e.to_string())?;
    upsert_monitor_setting(state, crate::settings::KEY_MONITOR_CHANNEL_STATUS_TARGETS, &encoded).await?;
    Ok(normalized)
}

pub async fn channel_status_dismissed_get(state: &AppState) -> std::collections::BTreeMap<String, i64> {
    let raw = read_monitor_setting(state, crate::settings::KEY_MONITOR_CHANNEL_STATUS_DISMISSED).await;
    parse_monitor_dismissed(&raw).unwrap_or_default()
}

async fn channel_status_dismissed_save(
    state: &AppState,
    m: &std::collections::BTreeMap<String, i64>,
) -> Result<(), String> {
    let mut map = m.clone();
    if map.len() > 500 {
        let mut list: Vec<(String, i64)> = map.into_iter().collect();
        list.sort_by_key(|item| std::cmp::Reverse(item.1));
        map = list.into_iter().take(500).collect();
    }
    let encoded = serde_json::to_string(&map).map_err(|e| e.to_string())?;
    upsert_monitor_setting(state, crate::settings::KEY_MONITOR_CHANNEL_STATUS_DISMISSED, &encoded).await
}

/// Delete a monitor item: removes a pinned target if present, otherwise records a
/// dismissed timestamp for auto-discovered cards.
pub async fn channel_status_item_delete(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
) -> Result<Vec<ChannelStatusTarget>, String> {
    let model = model_name.trim();
    if channel_id <= 0 || model.is_empty() {
        return Err("channel_id and model_name are required".into());
    }
    let targets = channel_status_targets_get(state).await?;
    let mut removed = false;
    let remaining: Vec<ChannelStatusTarget> = targets
        .iter()
        .filter(|t| {
            if t.channel_id == channel_id && t.model_name == model {
                removed = true;
                false
            } else {
                true
            }
        })
        .cloned()
        .collect();
    if removed {
        channel_status_targets_save(state, &remaining).await?;
    }
    let mut dismissed = channel_status_dismissed_get(state).await;
    let key = format!("{channel_id}:{model}");
    if !removed {
        dismissed.insert(key, Utc::now().timestamp());
        channel_status_dismissed_save(state, &dismissed).await?;
    } else {
        dismissed.remove(&key);
        channel_status_dismissed_save(state, &dismissed).await?;
    }
    Ok(remaining)
}

// ---------------------------------------------------------------------------
// Channel status monitor
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Serialize)]
pub struct ChannelStatusRecentRecord {
    pub id: u64,
    pub started_at: String,
    pub status: String,
    pub latency_ms: i64,
    pub ttft_ms: i64,
    pub tps: f64,
    pub tokens: i64,
    pub protocol: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub client_ip: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub client_type: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct ChannelModelStatusCard {
    pub channel_id: i32,
    pub channel_name: String,
    pub channel_enabled: bool,
    pub model_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub label: String,
    pub protocols: i32,
    pub pinned: bool,
    pub health: String,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub canceled: i64,
    pub availability: f64,
    pub error_rate: f64,
    pub avg_latency_ms: i64,
    pub p50_latency_ms: i64,
    pub p95_latency_ms: i64,
    pub avg_ttft_ms: i64,
    pub p95_ttft_ms: i64,
    pub avg_tps: f64,
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cached_tokens: i64,
    pub cost: f64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub last_status: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub last_error: String,
    pub last_request_at: i64,
    pub recent: Vec<ChannelStatusRecentRecord>,
}

#[derive(Debug, Clone, Serialize)]
pub struct ChannelStatusMonitorResult {
    pub days: i64,
    pub mode: String,
    pub discovery_mode: String,
    pub overall_status: String,
    pub generated_at: i64,
    pub targets: Vec<ChannelStatusTarget>,
    pub items: Vec<ChannelModelStatusCard>,
}

#[derive(Debug, Clone)]
struct StatusLogRow {
    id: u64,
    status: String,
    started_at: DateTime<FixedOffset>,
    duration: i64,
    first_token_duration: i64,
    stream_duration: i64,
    response_duration: i64,
    #[allow(dead_code)]
    model: String,
    #[allow(dead_code)]
    api_key_name: String,
    prompt_tokens: i64,
    completion_tokens: i64,
    cached_tokens: i64,
    cost: f64,
    channel_id: i32,
    channel_name: String,
    target_model: String,
    target_protocol: i32,
    client_ip: String,
    client_type: String,
    error: String,
}

fn effective_output_duration_sec(row: &StatusLogRow) -> f64 {
    if row.stream_duration > 0 {
        return row.stream_duration as f64 / 1e9;
    }
    if row.response_duration > 0 {
        return row.response_duration as f64 / 1e9;
    }
    if row.duration > 0 {
        return row.duration as f64 / 1e9;
    }
    0.0
}

fn percentile_int64(sorted: &[i64], p: f64) -> i64 {
    if sorted.is_empty() {
        return 0;
    }
    let idx = ((sorted.len() as f64 - 1.0) * p).round() as usize;
    sorted[idx.min(sorted.len() - 1)]
}

fn round1(v: f64) -> f64 {
    (v * 10.0).round() / 10.0
}

fn round2(v: f64) -> f64 {
    (v * 100.0).round() / 100.0
}

fn truncate_runes(s: &str, limit: usize) -> String {
    let chars: Vec<char> = s.chars().collect();
    if chars.len() <= limit {
        s.to_string()
    } else {
        chars[..limit].iter().collect()
    }
}

fn pick_top_key(counts: &HashMap<String, i64>) -> String {
    let mut best: Option<(String, i64)> = None;
    for (k, v) in counts {
        match &best {
            None => best = Some((k.clone(), *v)),
            Some((bk, bv)) => {
                if *v > *bv || (*v == *bv && k < bk) {
                    best = Some((k.clone(), *v));
                }
            }
        }
    }
    best.map(|(k, _)| k).unwrap_or_default()
}

fn pick_top_keys(counts: &HashMap<String, i64>, limit: usize) -> Vec<String> {
    let mut items: Vec<(String, i64)> = counts.iter().map(|(k, v)| (k.clone(), *v)).collect();
    items.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(&b.0)));
    items.into_iter().take(limit).map(|(k, _)| k).collect()
}

struct ChannelMetaSnapshot {
    name: String,
    enabled: bool,
    model_proto_map: HashMap<String, i32>,
}

async fn load_channel_meta_snapshots(state: &AppState) -> HashMap<i32, ChannelMetaSnapshot> {
    let mut out: HashMap<i32, ChannelMetaSnapshot> = HashMap::new();
    {
        let cache = match state.cache.read() {
            Ok(c) => c,
            Err(_) => return out,
        };
        for ch in cache.channels.values() {
            out.insert(
                ch.id,
                ChannelMetaSnapshot {
                    name: ch.config.name.clone(),
                    enabled: ch.config.enabled,
                    model_proto_map: HashMap::new(),
                },
            );
        }
        for grant in cache.channel_grants.values() {
            if let Some(model) = cache.channel_models.get(&grant.channel_model_id) {
                if let Some(meta) = out.get_mut(&model.channel_id) {
                    let e = meta.model_proto_map.entry(model.name.clone()).or_insert(0);
                    *e |= grant.protocols;
                }
            }
        }
    }
    out
}

fn build_status_card(
    target: &ChannelStatusTarget,
    bucket: &[StatusLogRow],
    meta: Option<&ChannelMetaSnapshot>,
    pinned: bool,
    recent_limit: usize,
) -> ChannelModelStatusCard {
    let mut card = ChannelModelStatusCard {
        channel_id: target.channel_id,
        channel_name: format!("#{}", target.channel_id),
        channel_enabled: false,
        model_name: target.model_name.clone(),
        label: target.label.clone(),
        protocols: 0,
        pinned,
        health: "nodata".into(),
        requests: 0,
        success: 0,
        failed: 0,
        canceled: 0,
        availability: 0.0,
        error_rate: 0.0,
        avg_latency_ms: 0,
        p50_latency_ms: 0,
        p95_latency_ms: 0,
        avg_ttft_ms: 0,
        p95_ttft_ms: 0,
        avg_tps: 0.0,
        total_tokens: 0,
        input_tokens: 0,
        output_tokens: 0,
        cached_tokens: 0,
        cost: 0.0,
        last_status: String::new(),
        last_error: String::new(),
        last_request_at: 0,
        recent: Vec::new(),
    };
    if let Some(meta) = meta {
        if !meta.name.trim().is_empty() {
            card.channel_name = meta.name.clone();
        }
        card.channel_enabled = meta.enabled;
        card.protocols = meta.model_proto_map.get(&target.model_name).copied().unwrap_or(0);
    }
    if bucket.is_empty() {
        return card;
    }
    let mut latencies: Vec<i64> = Vec::new();
    let mut ttfts: Vec<i64> = Vec::new();
    let mut latency_sum: i64 = 0;
    let mut ttft_sum: i64 = 0;
    let mut tps_tokens: i64 = 0;
    let mut tps_seconds: f64 = 0.0;
    let default_name = format!("#{}", target.channel_id);

    for row in bucket {
        if card.channel_name == default_name && !row.channel_name.trim().is_empty() {
            card.channel_name = row.channel_name.clone();
        }
        if row.target_protocol != 0 {
            card.protocols |= row.target_protocol;
        }
        card.requests += 1;
        match row.status.as_str() {
            "success" => card.success += 1,
            "canceled" => card.canceled += 1,
            _ => card.failed += 1,
        }
        card.input_tokens += row.prompt_tokens;
        card.output_tokens += row.completion_tokens;
        card.cached_tokens += row.cached_tokens;
        card.total_tokens += row.prompt_tokens + row.completion_tokens;
        card.cost += row.cost;
        if row.duration > 0 {
            let ms = row.duration / 1_000_000;
            latencies.push(ms);
            latency_sum += ms;
        }
        if row.first_token_duration > 0 {
            let ms = row.first_token_duration / 1_000_000;
            ttfts.push(ms);
            ttft_sum += ms;
        }
        let sec = effective_output_duration_sec(row);
        if row.completion_tokens > 0 && sec > 0.0 {
            tps_tokens += row.completion_tokens;
            tps_seconds += sec;
        }
    }
    let last_row = bucket.last();
    if let Some(row) = last_row {
        card.last_status = row.status.clone();
        card.last_request_at = row.started_at.timestamp();
    }
    for row in bucket.iter().rev() {
        if !row.error.trim().is_empty() {
            card.last_error = truncate_runes(row.error.trim(), 240);
            break;
        }
    }
    if card.requests > 0 {
        card.availability = round2(card.success as f64 * 100.0 / card.requests as f64);
        card.error_rate = round2((card.failed + card.canceled) as f64 * 100.0 / card.requests as f64);
    }
    if !latencies.is_empty() {
        card.avg_latency_ms = latency_sum / latencies.len() as i64;
        latencies.sort_unstable();
        card.p50_latency_ms = percentile_int64(&latencies, 0.50);
        card.p95_latency_ms = percentile_int64(&latencies, 0.95);
    }
    if !ttfts.is_empty() {
        card.avg_ttft_ms = ttft_sum / ttfts.len() as i64;
        ttfts.sort_unstable();
        card.p95_ttft_ms = percentile_int64(&ttfts, 0.95);
    }
    if tps_seconds > 0.0 {
        card.avg_tps = round1(tps_tokens as f64 / tps_seconds);
    }
    let tail_window = bucket.len().min(3);
    let mut tail_failures = 0;
    for row in &bucket[bucket.len() - tail_window..] {
        if row.status != "success" {
            tail_failures += 1;
        }
    }
    card.health = if card.availability < 80.0 || (tail_window >= 3 && tail_failures == tail_window) {
        "outage".into()
    } else if card.availability < 97.0 || card.last_status != "success" {
        "degraded".into()
    } else {
        "operational".into()
    };

    let start_idx = if bucket.len() > recent_limit {
        bucket.len() - recent_limit
    } else {
        0
    };
    for row in &bucket[start_idx..] {
        let mut row_tps = 0.0;
        let sec = effective_output_duration_sec(row);
        if row.completion_tokens > 0 && sec > 0.0 {
            row_tps = round1(row.completion_tokens as f64 / sec);
        }
        card.recent.push(ChannelStatusRecentRecord {
            id: row.id,
            started_at: row.started_at.to_rfc3339(),
            status: row.status.clone(),
            latency_ms: row.duration / 1_000_000,
            ttft_ms: row.first_token_duration / 1_000_000,
            tps: row_tps,
            tokens: row.prompt_tokens + row.completion_tokens,
            protocol: row.target_protocol,
            client_ip: row.client_ip.clone(),
            client_type: row.client_type.clone(),
            error: truncate_runes(row.error.trim(), 160),
        });
    }
    card
}

pub async fn request_log_channel_model_status(
    state: &Arc<AppState>,
    days: i64,
    recent_limit: usize,
) -> Result<ChannelStatusMonitorResult, String> {
    let days = if days < 1 { 7 } else { days };
    let recent_limit = if recent_limit == 0 {
        DEFAULT_CHANNEL_STATUS_RECENT_LIMIT
    } else {
        recent_limit.min(MAX_CHANNEL_STATUS_RECENT_LIMIT)
    };
    let now = Utc::now().fixed_offset();
    let cutoff = now - chrono::Duration::hours(days * 24);
    let saved_targets = channel_status_targets_get(state).await?;
    let discovery_mode = channel_status_mode_get(state).await;
    let dismissed = channel_status_dismissed_get(state).await;

    let rows_raw = sqlx::query(
        "SELECT id, status, started_at, duration, first_token_duration, stream_duration, response_duration, model, api_key_name, prompt_tokens, completion_tokens, cached_tokens, cost, channel_id, channel_name, target_model, target_protocol, client_ip, client_type, error FROM request_logs WHERE started_at >= ? AND channel_id > 0 ORDER BY started_at ASC, id ASC",
    )
    .bind(format_db_time(cutoff))
    .fetch_all(&state.db)
    .await
    .map_err(|e| format!("query channel status logs: {e}"))?;

    let mut rows: Vec<StatusLogRow> = Vec::with_capacity(rows_raw.len());
    for r in rows_raw {
        let get_s = |c: &str| r.try_get::<Option<String>, _>(c).ok().flatten().unwrap_or_default();
        let started_raw = get_s("started_at");
        let Some(started_at) = parse_db_time(&started_raw) else {
            continue;
        };
        rows.push(StatusLogRow {
            id: r.try_get::<i64, _>("id").unwrap_or(0).max(0) as u64,
            status: get_s("status"),
            started_at,
            duration: r.try_get::<i64, _>("duration").unwrap_or(0),
            first_token_duration: r.try_get::<i64, _>("first_token_duration").unwrap_or(0),
            stream_duration: r.try_get::<i64, _>("stream_duration").unwrap_or(0),
            response_duration: r.try_get::<i64, _>("response_duration").unwrap_or(0),
            model: get_s("model"),
            api_key_name: get_s("api_key_name"),
            prompt_tokens: r.try_get::<i64, _>("prompt_tokens").unwrap_or(0),
            completion_tokens: r.try_get::<i64, _>("completion_tokens").unwrap_or(0),
            cached_tokens: r.try_get::<i64, _>("cached_tokens").unwrap_or(0),
            cost: r.try_get::<f64, _>("cost").unwrap_or(0.0),
            channel_id: r.try_get::<i64, _>("channel_id").unwrap_or(0) as i32,
            channel_name: get_s("channel_name"),
            target_model: get_s("target_model"),
            target_protocol: r.try_get::<i64, _>("target_protocol").unwrap_or(0) as i32,
            client_ip: get_s("client_ip"),
            client_type: get_s("client_type"),
            error: get_s("error"),
        });
    }

    let channel_meta = load_channel_meta_snapshots(state).await;

    // Pinned entries come first, in configured order (explicit channel+model).
    let mut entries: Vec<(ChannelStatusTarget, bool)> = Vec::new();
    let mut pinned_channels: HashSet<i32> = HashSet::new();
    for t in &saved_targets {
        pinned_channels.insert(t.channel_id);
        entries.push((t.clone(), true));
    }

    let mode = if discovery_mode == "manual" || !saved_targets.is_empty() {
        "pinned".to_string()
    } else {
        "auto".to_string()
    };

    // Rows grouped by channel+model for pinned cards.
    let mut grouped_pm: HashMap<(i32, String), Vec<StatusLogRow>> = HashMap::new();
    for row in &rows {
        let model_name = row.target_model.trim().to_string();
        if model_name.is_empty() {
            continue;
        }
        grouped_pm
            .entry((row.channel_id, model_name))
            .or_default()
            .push(row.clone());
    }
    // Auto mode: one card per channel; the card's displayed model is the latest
    // target_model called on that channel (not every historical model).
    let mut auto_buckets: HashMap<i32, Vec<StatusLogRow>> = HashMap::new();
    let mut auto_models: HashMap<i32, String> = HashMap::new();
    let mut pinned_buckets: HashMap<(i32, String), Vec<StatusLogRow>> = HashMap::new();
    for (target, pinned) in &entries {
        if *pinned {
            let bucket = grouped_pm
                .get(&(target.channel_id, target.model_name.clone()))
                .cloned()
                .unwrap_or_default();
            pinned_buckets.insert((target.channel_id, target.model_name.clone()), bucket);
        }
    }
    if discovery_mode == "auto" {
        let mut channel_rows: HashMap<i32, Vec<StatusLogRow>> = HashMap::new();
        for row in &rows {
            if row.target_model.trim().is_empty() {
                continue;
            }
            // Only discover channels that still exist; logs from deleted channels must not resurface.
            if !channel_meta.contains_key(&row.channel_id) {
                continue;
            }
            if pinned_channels.contains(&row.channel_id) {
                continue;
            }
            channel_rows.entry(row.channel_id).or_default().push(row.clone());
        }
        let mut extra: Vec<(i32, String, usize, DateTime<FixedOffset>)> = Vec::new();
        for (channel_id, bucket) in channel_rows {
            if bucket.is_empty() {
                continue;
            }
            let latest_model = bucket
                .last()
                .map(|r| r.target_model.trim().to_string())
                .unwrap_or_default();
            if latest_model.is_empty() {
                continue;
            }
            let dismissed_key = format!("{channel_id}:{latest_model}");
            let effective: Vec<StatusLogRow> = match dismissed.get(&dismissed_key) {
                Some(&ts) if ts > 0 => bucket
                    .iter()
                    .filter(|r| r.started_at.timestamp() > ts)
                    .cloned()
                    .collect(),
                _ => bucket.clone(),
            };
            if effective.is_empty() {
                continue;
            }
            let latest_model = effective
                .last()
                .map(|r| r.target_model.trim().to_string())
                .unwrap_or(latest_model);
            let last = effective.last().map(|r| r.started_at).unwrap_or(now);
            auto_models.insert(channel_id, latest_model);
            auto_buckets.insert(channel_id, effective.clone());
            extra.push((channel_id, String::new(), effective.len(), last));
        }
        extra.sort_by(|a, b| {
            if a.2 != b.2 {
                return b.2.cmp(&a.2);
            }
            if a.3 != b.3 {
                return b.3.cmp(&a.3);
            }
            a.0.cmp(&b.0)
        });
        extra.truncate(MAX_AUTO_DISCOVERED_STATUS_TARGETS);
        for (channel_id, _, _, _) in extra {
            let model_name = auto_models.get(&channel_id).cloned().unwrap_or_default();
            entries.push((
                ChannelStatusTarget {
                    channel_id,
                    model_name,
                    label: String::new(),
                },
                false,
            ));
        }
    }

    let mut items = Vec::with_capacity(entries.len());
    let mut has_any_data = false;
    let mut any_outage = false;
    let mut any_degraded = false;
    let mut overall_total: i64 = 0;
    let mut overall_success: i64 = 0;
    for (target, pinned) in &entries {
        let key = (target.channel_id, target.model_name.clone());
        let bucket: Vec<StatusLogRow> = if !pinned {
            auto_buckets.get(&target.channel_id).cloned().unwrap_or_default()
        } else {
            pinned_buckets.get(&key).cloned().unwrap_or_default()
        };
        let card = build_status_card(
            target,
            &bucket,
            channel_meta.get(&target.channel_id),
            *pinned,
            recent_limit,
        );
        if card.requests > 0 {
            has_any_data = true;
            overall_total += card.requests;
            overall_success += card.success;
        }
        match card.health.as_str() {
            "outage" => any_outage = true,
            "degraded" => any_degraded = true,
            _ => {}
        }
        items.push(card);
    }
    let overall_status = if has_any_data {
        let overall_avail = if overall_total > 0 {
            overall_success as f64 * 100.0 / overall_total as f64
        } else {
            100.0
        };
        if any_outage || overall_avail < 80.0 {
            "outage"
        } else if any_degraded || overall_avail < 97.0 {
            "degraded"
        } else {
            "operational"
        }
    } else {
        "nodata"
    };

    Ok(ChannelStatusMonitorResult {
        days,
        mode,
        discovery_mode,
        overall_status: overall_status.into(),
        generated_at: now.timestamp(),
        targets: saved_targets,
        items,
    })
}

// ---------------------------------------------------------------------------
// Client analytics
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, Serialize)]
pub struct ClientAnalyticsSummary {
    pub total_requests: i64,
    pub success: i64,
    pub failed: i64,
    pub canceled: i64,
    pub error_rate: f64,
    pub unique_ips: usize,
    pub unique_client_types: usize,
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cached_tokens: i64,
    pub cost: f64,
    pub avg_latency_ms: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct ClientTypeStat {
    pub client_type: String,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub canceled: i64,
    pub error_rate: f64,
    pub share: f64,
    pub unique_ips: usize,
    pub avg_latency_ms: i64,
    pub avg_ttft_ms: i64,
    pub avg_tps: f64,
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cost: f64,
    pub top_model: String,
    pub last_seen_at: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct ClientIPStat {
    pub client_ip: String,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub canceled: i64,
    pub error_rate: f64,
    pub share: f64,
    pub avg_latency_ms: i64,
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cost: f64,
    pub top_client_type: String,
    pub client_types: Vec<String>,
    pub top_model: String,
    pub top_api_key: String,
    pub last_seen_at: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct ClientAnalyticsResult {
    pub days: i64,
    pub start_at: i64,
    pub end_at: i64,
    pub summary: ClientAnalyticsSummary,
    pub by_client_type: Vec<ClientTypeStat>,
    pub by_client_ip: Vec<ClientIPStat>,
}

struct TypeAcc {
    requests: i64,
    success: i64,
    failed: i64,
    canceled: i64,
    latency_sum: i64,
    latency_count: i64,
    ttft_sum: i64,
    ttft_count: i64,
    tps_tokens: i64,
    tps_seconds: f64,
    input_tokens: i64,
    output_tokens: i64,
    cost: f64,
    ips: HashSet<String>,
    model_counts: HashMap<String, i64>,
    last_seen: i64,
}

struct IpAcc {
    requests: i64,
    success: i64,
    failed: i64,
    canceled: i64,
    latency_sum: i64,
    latency_count: i64,
    input_tokens: i64,
    output_tokens: i64,
    cost: f64,
    type_counts: HashMap<String, i64>,
    model_counts: HashMap<String, i64>,
    key_counts: HashMap<String, i64>,
    last_seen: i64,
}

pub async fn request_log_client_analytics(
    state: &AppState,
    days: i64,
) -> Result<ClientAnalyticsResult, String> {
    let days = if days < 1 { 7 } else { days };
    let now = Utc::now().fixed_offset();
    let cutoff = now - chrono::Duration::hours(days * 24);
    let rows = sqlx::query(
        "SELECT id, status, started_at, duration, first_token_duration, stream_duration, response_duration, model, target_model, api_key_name, prompt_tokens, completion_tokens, cached_tokens, cost, client_ip, client_type FROM request_logs WHERE started_at >= ?",
    )
    .bind(format_db_time(cutoff))
    .fetch_all(&state.db)
    .await
    .map_err(|e| format!("query client analytics logs: {e}"))?;

    let mut type_map: HashMap<String, TypeAcc> = HashMap::new();
    let mut ip_map: HashMap<String, IpAcc> = HashMap::new();
    let mut unique_ips: HashSet<String> = HashSet::new();
    let mut unique_types: HashSet<String> = HashSet::new();
    let mut summary = ClientAnalyticsSummary::default();
    let mut total_latency_sum: i64 = 0;
    let mut total_latency_count: i64 = 0;

    let get_s = |r: &sqlx::sqlite::SqliteRow, c: &str| -> String {
        r.try_get::<Option<String>, _>(c).ok().flatten().unwrap_or_default()
    };

    for r in &rows {
        let status = get_s(r, "status");
        let started_at = parse_db_time(&get_s(r, "started_at")).unwrap_or(now);
        let duration = r.try_get::<i64, _>("duration").unwrap_or(0);
        let first_token_duration = r.try_get::<i64, _>("first_token_duration").unwrap_or(0);
        let stream_duration = r.try_get::<i64, _>("stream_duration").unwrap_or(0);
        let response_duration = r.try_get::<i64, _>("response_duration").unwrap_or(0);
        let prompt_tokens = r.try_get::<i64, _>("prompt_tokens").unwrap_or(0);
        let completion_tokens = r.try_get::<i64, _>("completion_tokens").unwrap_or(0);
        let cached_tokens = r.try_get::<i64, _>("cached_tokens").unwrap_or(0);
        let cost = r.try_get::<f64, _>("cost").unwrap_or(0.0);
        let model_field = get_s(r, "model");
        let api_key_name = get_s(r, "api_key_name");

        let mut client_type = get_s(r, "client_type").trim().to_string();
        if client_type.is_empty() {
            client_type = "Unknown".into();
        }
        let mut client_ip = get_s(r, "client_ip").trim().to_string();
        if client_ip.is_empty() {
            client_ip = "Unknown".into();
        } else {
            unique_ips.insert(client_ip.clone());
        }
        if client_type != "Unknown" {
            unique_types.insert(client_type.clone());
        }

        summary.total_requests += 1;
        match status.as_str() {
            "success" => summary.success += 1,
            "canceled" => summary.canceled += 1,
            _ => summary.failed += 1,
        }
        summary.input_tokens += prompt_tokens;
        summary.output_tokens += completion_tokens;
        summary.cached_tokens += cached_tokens;
        summary.total_tokens += prompt_tokens + completion_tokens;
        summary.cost += cost;
        if duration > 0 {
            total_latency_sum += duration / 1_000_000;
            total_latency_count += 1;
        }
        let seen_at = started_at.timestamp();
        let model_name = if !model_field.trim().is_empty() {
            model_field.trim().to_string()
        } else {
            get_s(r, "target_model").trim().to_string()
        };
        let eff_sec = if stream_duration > 0 {
            stream_duration as f64 / 1e9
        } else if response_duration > 0 {
            response_duration as f64 / 1e9
        } else if duration > 0 {
            duration as f64 / 1e9
        } else {
            0.0
        };

        let ta = type_map.entry(client_type.clone()).or_insert_with(|| TypeAcc {
            requests: 0,
            success: 0,
            failed: 0,
            canceled: 0,
            latency_sum: 0,
            latency_count: 0,
            ttft_sum: 0,
            ttft_count: 0,
            tps_tokens: 0,
            tps_seconds: 0.0,
            input_tokens: 0,
            output_tokens: 0,
            cost: 0.0,
            ips: HashSet::new(),
            model_counts: HashMap::new(),
            last_seen: 0,
        });
        ta.requests += 1;
        match status.as_str() {
            "success" => ta.success += 1,
            "canceled" => ta.canceled += 1,
            _ => ta.failed += 1,
        }
        if duration > 0 {
            ta.latency_sum += duration / 1_000_000;
            ta.latency_count += 1;
        }
        if first_token_duration > 0 {
            ta.ttft_sum += first_token_duration / 1_000_000;
            ta.ttft_count += 1;
        }
        if completion_tokens > 0 && eff_sec > 0.0 {
            ta.tps_tokens += completion_tokens;
            ta.tps_seconds += eff_sec;
        }
        ta.input_tokens += prompt_tokens;
        ta.output_tokens += completion_tokens;
        ta.cost += cost;
        if client_ip != "Unknown" {
            ta.ips.insert(client_ip.clone());
        }
        if !model_name.is_empty() {
            *ta.model_counts.entry(model_name.clone()).or_insert(0) += 1;
        }
        if seen_at > ta.last_seen {
            ta.last_seen = seen_at;
        }

        let ia = ip_map.entry(client_ip.clone()).or_insert_with(|| IpAcc {
            requests: 0,
            success: 0,
            failed: 0,
            canceled: 0,
            latency_sum: 0,
            latency_count: 0,
            input_tokens: 0,
            output_tokens: 0,
            cost: 0.0,
            type_counts: HashMap::new(),
            model_counts: HashMap::new(),
            key_counts: HashMap::new(),
            last_seen: 0,
        });
        ia.requests += 1;
        match status.as_str() {
            "success" => ia.success += 1,
            "canceled" => ia.canceled += 1,
            _ => ia.failed += 1,
        }
        if duration > 0 {
            ia.latency_sum += duration / 1_000_000;
            ia.latency_count += 1;
        }
        ia.input_tokens += prompt_tokens;
        ia.output_tokens += completion_tokens;
        ia.cost += cost;
        *ia.type_counts.entry(client_type.clone()).or_insert(0) += 1;
        if !model_name.is_empty() {
            *ia.model_counts.entry(model_name).or_insert(0) += 1;
        }
        if !api_key_name.trim().is_empty() {
            *ia.key_counts.entry(api_key_name).or_insert(0) += 1;
        }
        if seen_at > ia.last_seen {
            ia.last_seen = seen_at;
        }
    }

    summary.unique_ips = unique_ips.len();
    summary.unique_client_types = if unique_types.is_empty() {
        type_map.len()
    } else {
        unique_types.len()
    };
    if summary.total_requests > 0 {
        summary.error_rate = round2((summary.failed + summary.canceled) as f64 * 100.0 / summary.total_requests as f64);
        summary.avg_latency_ms = total_latency_sum / total_latency_count.max(1);
    }

    let total_requests = summary.total_requests.max(1);
    let mut by_type: Vec<ClientTypeStat> = type_map
        .into_iter()
        .map(|(client_type, acc)| ClientTypeStat {
            client_type,
            requests: acc.requests,
            success: acc.success,
            failed: acc.failed,
            canceled: acc.canceled,
            error_rate: if acc.requests > 0 {
                round2((acc.failed + acc.canceled) as f64 * 100.0 / acc.requests as f64)
            } else {
                0.0
            },
            share: round2(acc.requests as f64 * 100.0 / total_requests as f64),
            unique_ips: acc.ips.len(),
            avg_latency_ms: acc.latency_sum / acc.latency_count.max(1),
            avg_ttft_ms: acc.ttft_sum / acc.ttft_count.max(1),
            avg_tps: if acc.tps_seconds > 0.0 {
                round1(acc.tps_tokens as f64 / acc.tps_seconds)
            } else {
                0.0
            },
            total_tokens: acc.input_tokens + acc.output_tokens,
            input_tokens: acc.input_tokens,
            output_tokens: acc.output_tokens,
            cost: acc.cost,
            top_model: pick_top_key(&acc.model_counts),
            last_seen_at: acc.last_seen,
        })
        .collect();
    by_type.sort_by(|a, b| b.requests.cmp(&a.requests).then_with(|| a.client_type.cmp(&b.client_type)));

    let mut by_ip: Vec<ClientIPStat> = ip_map
        .into_iter()
        .map(|(client_ip, acc)| ClientIPStat {
            client_ip,
            requests: acc.requests,
            success: acc.success,
            failed: acc.failed,
            canceled: acc.canceled,
            error_rate: if acc.requests > 0 {
                round2((acc.failed + acc.canceled) as f64 * 100.0 / acc.requests as f64)
            } else {
                0.0
            },
            share: round2(acc.requests as f64 * 100.0 / total_requests as f64),
            avg_latency_ms: acc.latency_sum / acc.latency_count.max(1),
            total_tokens: acc.input_tokens + acc.output_tokens,
            input_tokens: acc.input_tokens,
            output_tokens: acc.output_tokens,
            cost: acc.cost,
            top_client_type: pick_top_key(&acc.type_counts),
            client_types: pick_top_keys(&acc.type_counts, 8),
            top_model: pick_top_key(&acc.model_counts),
            top_api_key: pick_top_key(&acc.key_counts),
            last_seen_at: acc.last_seen,
        })
        .collect();
    by_ip.sort_by(|a, b| b.requests.cmp(&a.requests).then_with(|| a.client_ip.cmp(&b.client_ip)));
    by_ip.truncate(MAX_CLIENT_ANALYTICS_IP_ROWS);

    Ok(ClientAnalyticsResult {
        days,
        start_at: cutoff.timestamp(),
        end_at: now.timestamp(),
        summary,
        by_client_type: by_type,
        by_client_ip: by_ip,
    })
}

// ---------------------------------------------------------------------------
// Token monitor (daily group/key aggregates)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, Serialize)]
pub struct MonitorTokenSummary {
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cached_tokens: i64,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub cost: f64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct MonitorTokenSeries {
    pub id: String,
    pub name: String,
    pub group_id: i32,
    pub channel_id: i32,
    pub key_id: i32,
    pub channel_name: String,
    pub key_name: String,
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cached_tokens: i64,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub cost: f64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct MonitorTokenDayValue {
    pub series_id: String,
    pub name: String,
    pub total_tokens: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct MonitorTokenDay {
    pub date: String,
    pub total_tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub cached_tokens: i64,
    pub requests: i64,
    pub cost: f64,
    pub values: Vec<MonitorTokenDayValue>,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct MonitorTokenResponse {
    pub dimension: String,
    pub start_date: String,
    pub end_date: String,
    pub summary: MonitorTokenSummary,
    pub series: Vec<MonitorTokenSeries>,
    pub days: Vec<MonitorTokenDay>,
}

#[derive(Debug, Clone)]
pub struct MonitorTokenQuery {
    pub dimension: String,
    pub start_date: String,
    pub end_date: String,
    pub limit: usize,
}

fn parse_monitor_date(raw: &str) -> Result<NaiveDate, String> {
    if raw.len() != 8 {
        return Err(format!("invalid date \"{raw}\": expected YYYYMMDD"));
    }
    NaiveDate::parse_from_str(raw, "%Y%m%d")
        .map_err(|_| format!("invalid date: \"{raw}\""))
        .and_then(|d| {
            if d.format("%Y%m%d").to_string() == raw {
                Ok(d)
            } else {
                Err(format!("invalid date: \"{raw}\""))
            }
        })
}

pub fn parse_monitor_token_query(
    query: &str,
    query_param: &dyn Fn(&str, &str) -> Option<String>,
) -> Result<MonitorTokenQuery, String> {
    let _ = query;
    let dimension = query_param(query, "dimension")
        .map(|v| v.trim().to_string())
        .filter(|v| !v.is_empty())
        .unwrap_or_else(|| "group".to_string());
    if dimension != "group" && dimension != "key" {
        return Err(format!("invalid dimension \"{dimension}\": must be group or key"));
    }
    let mut limit = 0usize;
    if let Some(raw) = query_param(query, "limit").map(|v| v.trim().to_string()).filter(|v| !v.is_empty()) {
        match raw.parse::<i64>() {
            Ok(v) if v >= 0 => limit = v as usize,
            _ => return Err(format!("invalid limit \"{raw}\": must be a non-negative integer")),
        }
    }
    let raw_start = query_param(query, "start_date").map(|v| v.trim().to_string()).unwrap_or_default();
    let raw_end = query_param(query, "end_date").map(|v| v.trim().to_string()).unwrap_or_default();
    let today = Local::now().date_naive();
    let days = || -> Result<i64, String> {
        match query_param(query, "days").map(|v| v.trim().to_string()) {
            None => Ok(7),
            Some(raw) if raw.is_empty() => Ok(7),
            Some(raw) => match raw.parse::<i64>() {
                Ok(d) if (1..=365).contains(&d) => Ok(d),
                _ => Err(format!("invalid days \"{raw}\": must be an integer between 1 and 365")),
            },
        }
    };
    let (start, end) = match (raw_start.is_empty(), raw_end.is_empty()) {
        (false, false) => (parse_monitor_date(&raw_start)?, parse_monitor_date(&raw_end)?),
        (false, true) => (parse_monitor_date(&raw_start)?, today),
        (true, false) => {
            let end = parse_monitor_date(&raw_end)?;
            (end - chrono::Duration::days(days()? - 1), end)
        }
        (true, true) => {
            let end = today;
            (end - chrono::Duration::days(days()? - 1), end)
        }
    };
    if start > end {
        return Err("start_date must be less than or equal to end_date".into());
    }
    Ok(MonitorTokenQuery {
        dimension,
        start_date: start.format("%Y%m%d").to_string(),
        end_date: end.format("%Y%m%d").to_string(),
        limit,
    })
}

async fn load_group_daily_rows(
    state: &AppState,
    start: &str,
    end: &str,
) -> Vec<StatsGroupDaily> {
    let db_rows: Vec<StatsGroupDaily> =
        sqlx::query_as("SELECT * FROM stats_group_dailies WHERE date >= ? AND date <= ?")
            .bind(start)
            .bind(end)
            .fetch_all(&state.db)
            .await
            .unwrap_or_default();
    let mut merged: HashMap<(String, String), StatsGroupDaily> = db_rows
        .into_iter()
        .map(|r| ((r.date.clone(), r.group_key.clone()), r))
        .collect();
    if let Ok(stats) = state.stats.lock() {
        for ((date, key), row) in &stats.monitor_groups {
            if date.as_str() >= start && date.as_str() <= end {
                merged.insert((date.clone(), key.clone()), row.clone());
            }
        }
    }
    merged.into_values().collect()
}

async fn load_key_daily_rows(state: &AppState, start: &str, end: &str) -> Vec<StatsKeyDaily> {
    let db_rows: Vec<StatsKeyDaily> =
        sqlx::query_as("SELECT * FROM stats_key_dailies WHERE date >= ? AND date <= ?")
            .bind(start)
            .bind(end)
            .fetch_all(&state.db)
            .await
            .unwrap_or_default();
    let mut merged: HashMap<(String, String), StatsKeyDaily> = db_rows
        .into_iter()
        .map(|r| ((r.date.clone(), r.key_key.clone()), r))
        .collect();
    if let Ok(stats) = state.stats.lock() {
        for ((date, key), row) in &stats.monitor_keys {
            if date.as_str() >= start && date.as_str() <= end {
                merged.insert((date.clone(), key.clone()), row.clone());
            }
        }
    }
    merged.into_values().collect()
}

struct SeriesState {
    series: MonitorTokenSeries,
    latest_date: String,
    latest_group_id: i32,
    latest_group_name: String,
    latest_channel_id: i32,
    latest_key_id: i32,
    latest_channel_name: String,
    latest_key_name: String,
}

#[derive(Default)]
struct DayTotals {
    total_tokens: i64,
    input_tokens: i64,
    output_tokens: i64,
    cached_tokens: i64,
    requests: i64,
    cost: f64,
}

pub async fn build_monitor_token_response(
    state: &AppState,
    query: &MonitorTokenQuery,
) -> Result<MonitorTokenResponse, String> {
    let mut states: HashMap<String, SeriesState> = HashMap::new();
    let mut day_totals: HashMap<String, DayTotals> = HashMap::new();
    let mut day_series_tokens: HashMap<String, HashMap<String, i64>> = HashMap::new();
    let mut summary = MonitorTokenSummary::default();

    #[allow(clippy::too_many_arguments)]
    fn accumulate(
        states: &mut HashMap<String, SeriesState>,
        summary: &mut MonitorTokenSummary,
        day_totals: &mut HashMap<String, DayTotals>,
        day_series_tokens: &mut HashMap<String, HashMap<String, i64>>,
        series_id: &str,
        date: &str,
        input_token: i64,
        output_token: i64,
        cached_token: i64,
        success: i64,
        failed: i64,
        cost: f64,
    ) {
        let total_tokens = input_token + output_token;
        let requests = success + failed;
        let state_entry = states.entry(series_id.to_string()).or_insert_with(|| SeriesState {
            series: MonitorTokenSeries {
                id: series_id.to_string(),
                ..Default::default()
            },
            latest_date: String::new(),
            latest_group_id: 0,
            latest_group_name: String::new(),
            latest_channel_id: 0,
            latest_key_id: 0,
            latest_channel_name: String::new(),
            latest_key_name: String::new(),
        });
        state_entry.series.input_tokens += input_token;
        state_entry.series.output_tokens += output_token;
        state_entry.series.total_tokens += total_tokens;
        state_entry.series.cached_tokens += cached_token;
        state_entry.series.success += success;
        state_entry.series.failed += failed;
        state_entry.series.requests += requests;
        state_entry.series.cost += cost;

        summary.input_tokens += input_token;
        summary.output_tokens += output_token;
        summary.total_tokens += total_tokens;
        summary.cached_tokens += cached_token;
        summary.success += success;
        summary.failed += failed;
        summary.requests += requests;
        summary.cost += cost;

        let totals = day_totals.entry(date.to_string()).or_default();
        totals.total_tokens += total_tokens;
        totals.input_tokens += input_token;
        totals.output_tokens += output_token;
        totals.cached_tokens += cached_token;
        totals.requests += requests;
        totals.cost += cost;

        *day_series_tokens
            .entry(date.to_string())
            .or_default()
            .entry(series_id.to_string())
            .or_insert(0) += total_tokens;
    }

    if query.dimension == "group" {
        let rows = load_group_daily_rows(state, &query.start_date, &query.end_date).await;
        for row in rows {
            let group_name = if row.group_name.trim().is_empty() {
                UNKNOWN_NAME.to_string()
            } else {
                row.group_name.trim().to_string()
            };
            let series_id = if !row.group_key.trim().is_empty() {
                row.group_key.trim().to_string()
            } else if row.group_id > 0 {
                format!("group:{}", row.group_id)
            } else {
                format!("name:{group_name}")
            };
            accumulate(
                &mut states,
                &mut summary,
                &mut day_totals,
                &mut day_series_tokens,
                &series_id,
                &row.date,
                row.input_token,
                row.output_token,
                row.cached_token,
                row.request_success,
                row.request_failed,
                row.input_cost + row.output_cost,
            );
            if let Some(st) = states.get_mut(&series_id) {
                if row.date >= st.latest_date {
                    st.latest_date = row.date.clone();
                    if row.group_id > 0 {
                        st.latest_group_id = row.group_id;
                    }
                    let trimmed = row.group_name.trim();
                    if !trimmed.is_empty()
                        && (trimmed != UNKNOWN_NAME || st.latest_group_name.is_empty())
                    {
                        st.latest_group_name = trimmed.to_string();
                    }
                }
            }
        }
        for st in states.values_mut() {
            st.series.group_id = st.latest_group_id;
            st.series.name = if st.latest_group_name.is_empty() {
                UNKNOWN_NAME.to_string()
            } else {
                st.latest_group_name.clone()
            };
        }
    } else {
        let rows = load_key_daily_rows(state, &query.start_date, &query.end_date).await;
        for row in rows {
            let key_name = if row.key_name.trim().is_empty() {
                UNKNOWN_NAME.to_string()
            } else {
                row.key_name.trim().to_string()
            };
            let channel_name = row.channel_name.trim().to_string();
            let series_id = if !row.key_key.trim().is_empty() {
                row.key_key.trim().to_string()
            } else if row.key_id > 0 {
                format!("key:{}", row.key_id)
            } else {
                format!("keyname:{}:{}", row.channel_id, key_name)
            };
            accumulate(
                &mut states,
                &mut summary,
                &mut day_totals,
                &mut day_series_tokens,
                &series_id,
                &row.date,
                row.input_token,
                row.output_token,
                row.cached_token,
                row.request_success,
                row.request_failed,
                row.input_cost + row.output_cost,
            );
            if let Some(st) = states.get_mut(&series_id) {
                if row.date >= st.latest_date {
                    st.latest_date = row.date.clone();
                    if row.channel_id > 0 {
                        st.latest_channel_id = row.channel_id;
                    }
                    if row.key_id > 0 {
                        st.latest_key_id = row.key_id;
                    }
                    if !channel_name.is_empty() {
                        st.latest_channel_name = channel_name;
                    }
                    let raw = row.key_name.trim();
                    if !raw.is_empty() && (raw != UNKNOWN_NAME || st.latest_key_name.is_empty()) {
                        st.latest_key_name = raw.to_string();
                    }
                }
            }
        }
        for st in states.values_mut() {
            let channel_name = st.latest_channel_name.trim().to_string();
            let key_name = if st.latest_key_name.trim().is_empty() {
                UNKNOWN_NAME.to_string()
            } else {
                st.latest_key_name.trim().to_string()
            };
            st.series.channel_id = st.latest_channel_id;
            st.series.key_id = st.latest_key_id;
            st.series.channel_name = channel_name.clone();
            st.series.key_name = key_name.clone();
            st.series.name = if !channel_name.is_empty() {
                format!("{channel_name}{CHANNEL_KEY_SEPARATOR}{key_name}")
            } else {
                key_name
            };
        }
    }

    let mut series: Vec<MonitorTokenSeries> = states.into_values().map(|s| s.series).collect();
    series.sort_by(|a, b| {
        b.total_tokens
            .cmp(&a.total_tokens)
            .then_with(|| a.name.cmp(&b.name))
            .then_with(|| a.id.cmp(&b.id))
    });
    if query.limit > 0 && series.len() > query.limit {
        series.truncate(query.limit);
    }
    let start_date = parse_monitor_date(&query.start_date)?;
    let end_date = parse_monitor_date(&query.end_date)?;
    let mut days = Vec::new();
    let mut day = start_date;
    while day <= end_date {
        let date = day.format("%Y%m%d").to_string();
        let mut entry = MonitorTokenDay {
            date: date.clone(),
            values: Vec::with_capacity(series.len()),
            ..Default::default()
        };
        if let Some(t) = day_totals.get(&date) {
            entry.total_tokens = t.total_tokens;
            entry.input_tokens = t.input_tokens;
            entry.output_tokens = t.output_tokens;
            entry.cached_tokens = t.cached_tokens;
            entry.requests = t.requests;
            entry.cost = t.cost;
        }
        let tokens_by_series = day_series_tokens.get(&date);
        for item in &series {
            let value = tokens_by_series
                .and_then(|m| m.get(&item.id))
                .copied()
                .unwrap_or(0);
            entry.values.push(MonitorTokenDayValue {
                series_id: item.id.clone(),
                name: item.name.clone(),
                total_tokens: value,
            });
        }
        days.push(entry);
        day += chrono::Duration::days(1);
    }
    Ok(MonitorTokenResponse {
        dimension: query.dimension.clone(),
        start_date: query.start_date.clone(),
        end_date: query.end_date.clone(),
        summary,
        series,
        days,
    })
}

/// Ensure a setting key exists in cache/DB (used by monitor tests / save).
#[allow(dead_code)]
pub async fn ensure_monitor_setting(state: &AppState, key: &str, default_value: &str) {
    let raw = read_monitor_setting(state, key).await;
    if raw.is_empty() && state.setting_get_string(key).is_err() {
        let _ = upsert_monitor_setting(state, key, default_value).await;
    }
}

#[allow(dead_code)]
pub fn local_midnight(now: DateTime<FixedOffset>) -> DateTime<FixedOffset> {
    let d = now.with_timezone(&Local).date_naive();
    Local
        .from_local_datetime(&d.and_hms_opt(0, 0, 0).unwrap_or_default())
        .single()
        .map(|x| x.fixed_offset())
        .unwrap_or(now)
}

#[cfg(test)]
mod tests {
    use super::*;

    async fn setup_state() -> Arc<AppState> {
        let db = crate::db::memory_db().await;
        let state = crate::state::AppState::init(db.clone(), crate::config::Config::default())
            .await
            .unwrap();
        sqlx::query("INSERT INTO channels(id, name, dialect, enabled, base_url) VALUES (1, 'ch-one', 'generic', 1, 'http://x')")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO channels(id, name, dialect, enabled, base_url) VALUES (2, 'ch-two', 'generic', 1, 'http://x')")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO channel_keys(id, channel_id, name, key, enabled) VALUES (11, 1, 'k', 'sk-x', 1)")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO groups(id, name, mode) VALUES (1, 'g', 'failover')")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO api_keys(id, name, api_key, enabled) VALUES (1, 'key', 'sk-octopus-x', 1)")
            .execute(&db)
            .await
            .unwrap();
        crate::op::channel::refresh_cache(&state).await.unwrap();
        crate::op::group::refresh_cache(&state).await.unwrap();
        state
    }

    async fn insert_log(db: &sqlx::SqlitePool, started: &str, channel_id: i32, channel_name: &str, target_model: &str, status: &str) {
        sqlx::query("INSERT INTO request_logs(request_id, status, started_at, model, group_id, api_key_id, api_key_name, prompt_tokens, completion_tokens, cached_tokens, write_cached_tokens, cost, output_chars, round, channel_id, channel_name, key_name, target_channel_key, target_model, target_protocol, cleared, error, request_body, response_body, effective_request_body, effective_request_headers, effective_request_url, upstream_response_body) VALUES (1, ?, ?, 'g', 1, 1, 'key', 10, 5, 0, 0, 0.0, 0, 1, ?, ?, 'k', 'ch · k', ?, 2, 0, '', '', '', '', '', '', '')")
            .bind(status)
            .bind(started)
            .bind(channel_id)
            .bind(channel_name)
            .bind(target_model)
            .execute(db)
            .await
            .unwrap();
    }

    #[tokio::test]
    async fn channel_status_groups_per_channel_and_shows_latest_model() {
        let state = setup_state().await;
        let now = Utc::now().fixed_offset();
        let ts = |secs: i64| format_db_time(now - chrono::Duration::seconds(secs));
        insert_log(&state.db, &ts(30), 1, "ch-one", "model-old", "success").await;
        insert_log(&state.db, &ts(20), 1, "ch-one", "model-old", "success").await;
        insert_log(&state.db, &ts(10), 1, "ch-one", "model-new", "success").await;
        insert_log(&state.db, &ts(5), 2, "ch-two", "other-model", "failed").await;
        let result = request_log_channel_model_status(&state, 7, 60).await.unwrap();
        assert_eq!(result.discovery_mode, "auto");
        assert_eq!(result.items.len(), 2, "one card per channel, not per historical model");
        let ch1 = result.items.iter().find(|c| c.channel_id == 1).unwrap();
        assert_eq!(ch1.model_name, "model-new");
        assert_eq!(ch1.requests, 3);
        assert_eq!(ch1.success, 3);
        assert_eq!(ch1.channel_name, "ch-one");
        // Recent records keep the channel's request history across model changes.
        assert_eq!(ch1.recent.len(), 3);
        let ch2 = result.items.iter().find(|c| c.channel_id == 2).unwrap();
        assert_eq!(ch2.model_name, "other-model");
        assert_eq!(ch2.requests, 1);
        assert_eq!(ch2.failed, 1);
    }

    #[tokio::test]
    async fn channel_status_hides_deleted_channel_history() {
        let state = setup_state().await;
        let now = Utc::now().fixed_offset();
        let started = format_db_time(now - chrono::Duration::seconds(10));
        insert_log(&state.db, &started, 999, "deleted-channel", "ghost-model", "success").await;
        let result = request_log_channel_model_status(&state, 7, 60).await.unwrap();
        assert!(result.items.iter().all(|c| c.channel_id != 999), "deleted channel history must not auto-discover a card");
    }
}
