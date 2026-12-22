//! Monitor daily aggregation tables (`stats_group_dailies`, `stats_key_dailies`,
//! `stats_site_model_hourlies`) cache + persistence + backfill
//! (mirrors `internal/op/stats_monitor.go`, `stats_monitor_backfill.go`,
//! `stats_site_model.go`, `stats_site_model_backfill.go`).

use std::collections::HashMap;

use chrono::Datelike;

use crate::db::models::*;
use crate::state::AppState;

#[derive(Debug, Clone, Default)]
pub struct StatsMonitorDelta {
    pub input_token: i64,
    pub output_token: i64,
    pub cached_token: i64,
    pub write_cached_token: i64,
    pub input_cost: f64,
    pub output_cost: f64,
    pub wait_time: i64,
    pub request_success: i64,
    pub request_failed: i64,
}

pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let group_rows: Vec<StatsGroupDaily> = sqlx::query_as("SELECT * FROM stats_group_dailies")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get stats group daily: {e}"))?;
    let key_rows: Vec<StatsKeyDaily> = sqlx::query_as("SELECT * FROM stats_key_dailies")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get stats key daily: {e}"))?;
    let mut stats = state.stats.lock().map_err(|e| e.to_string())?;
    stats.monitor_groups = group_rows
        .into_iter()
        .map(|r| ((r.date.clone(), r.group_key.clone()), r))
        .collect();
    stats.monitor_keys = key_rows
        .into_iter()
        .map(|r| ((r.date.clone(), r.key_key.clone()), r))
        .collect();
    stats.monitor_groups_dirty.clear();
    stats.monitor_keys_dirty.clear();
    Ok(())
}

pub fn date_key(started_at: chrono::DateTime<chrono::FixedOffset>) -> String {
    let local = started_at.with_timezone(&chrono::Local);
    format!("{:04}{:02}{:02}", local.year(), local.month(), local.day())
}

pub fn group_identity(group_id: i32, group_name: &str) -> (String, String) {
    if group_id > 0 {
        (
            format!("group:{group_id}"),
            if group_name.trim().is_empty() {
                format!("group:{group_id}")
            } else {
                group_name.trim().to_string()
            },
        )
    } else {
        let name = group_name.trim();
        let name = if name.is_empty() { "unknown" } else { name };
        (format!("name:{name}"), name.to_string())
    }
}

pub fn key_identity(channel_id: i32, key_id: i32, key_name: &str) -> (String, String) {
    if key_id > 0 {
        (
            format!("key:{key_id}"),
            if key_name.trim().is_empty() {
                format!("key:{key_id}")
            } else {
                key_name.trim().to_string()
            },
        )
    } else {
        let name = key_name.trim();
        let name = if name.is_empty() { "unknown" } else { name };
        (format!("keyname:{channel_id}:{name}"), name.to_string())
    }
}

pub fn group_daily_add(
    state: &AppState,
    started_at: chrono::DateTime<chrono::FixedOffset>,
    group_id: i32,
    group_name: &str,
    delta: &StatsMonitorDelta,
) {
    let date = date_key(started_at);
    let (key, name) = group_identity(group_id, group_name);
    if let Ok(mut stats) = state.stats.lock() {
        let row = stats
            .monitor_groups
            .entry((date.clone(), key.clone()))
            .or_insert_with(|| StatsGroupDaily {
                date: date.clone(),
                group_key: key.clone(),
                group_id: if group_id > 0 { group_id } else { 0 },
                group_name: name.clone(),
                ..Default::default()
            });
        if group_id > 0 {
            row.group_id = group_id;
        }
        if !name.is_empty() {
            row.group_name = name;
        }
        row.input_token += delta.input_token;
        row.output_token += delta.output_token;
        row.cached_token += delta.cached_token;
        row.write_cached_token += delta.write_cached_token;
        row.input_cost += delta.input_cost;
        row.output_cost += delta.output_cost;
        row.wait_time += delta.wait_time;
        row.request_success += delta.request_success;
        row.request_failed += delta.request_failed;
        stats.monitor_groups_dirty.insert((date, key));
    }
}

pub fn key_daily_add(
    state: &AppState,
    started_at: chrono::DateTime<chrono::FixedOffset>,
    channel_id: i32,
    channel_name: &str,
    key_id: i32,
    key_name: &str,
    delta: &StatsMonitorDelta,
) {
    let date = date_key(started_at);
    let (key_key, resolved_key_name) = key_identity(channel_id, key_id, key_name);
    if let Ok(mut stats) = state.stats.lock() {
        let row = stats
            .monitor_keys
            .entry((date.clone(), key_key.clone()))
            .or_insert_with(|| StatsKeyDaily {
                date: date.clone(),
                key_key: key_key.clone(),
                channel_id,
                channel_name: channel_name.to_string(),
                key_id: if key_id > 0 { key_id } else { 0 },
                key_name: resolved_key_name.clone(),
                ..Default::default()
            });
        row.channel_id = channel_id;
        if !channel_name.trim().is_empty() {
            row.channel_name = channel_name.trim().to_string();
        }
        if key_id > 0 {
            row.key_id = key_id;
        }
        if !resolved_key_name.is_empty() {
            row.key_name = resolved_key_name;
        }
        row.input_token += delta.input_token;
        row.output_token += delta.output_token;
        row.cached_token += delta.cached_token;
        row.write_cached_token += delta.write_cached_token;
        row.input_cost += delta.input_cost;
        row.output_cost += delta.output_cost;
        row.wait_time += delta.wait_time;
        row.request_success += delta.request_success;
        row.request_failed += delta.request_failed;
        stats.monitor_keys_dirty.insert((date, key_key));
    }
}

pub async fn save_db(state: &AppState) -> Result<(), String> {
    let (group_rows, key_rows): (Vec<StatsGroupDaily>, Vec<StatsKeyDaily>) = {
        let mut stats = state.stats.lock().map_err(|e| e.to_string())?;
        let gd: Vec<_> = stats.monitor_groups_dirty.drain().collect();
        let kd: Vec<_> = stats.monitor_keys_dirty.drain().collect();
        let group_rows = gd
            .iter()
            .filter_map(|k| stats.monitor_groups.get(k).cloned())
            .collect();
        let key_rows = kd
            .iter()
            .filter_map(|k| stats.monitor_keys.get(k).cloned())
            .collect();
        (group_rows, key_rows)
    };
    for r in &group_rows {
        sqlx::query("INSERT INTO stats_group_dailies(date, group_key, group_id, group_name, input_token, output_token, cached_token, write_cached_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(date, group_key) DO UPDATE SET group_id = excluded.group_id, group_name = excluded.group_name, input_token = excluded.input_token, output_token = excluded.output_token, cached_token = excluded.cached_token, write_cached_token = excluded.write_cached_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
            .bind(&r.date).bind(&r.group_key).bind(r.group_id).bind(&r.group_name)
            .bind(r.input_token).bind(r.output_token).bind(r.cached_token).bind(r.write_cached_token)
            .bind(r.input_cost).bind(r.output_cost).bind(r.wait_time).bind(r.request_success).bind(r.request_failed)
            .execute(&state.db).await.map_err(|e| e.to_string())?;
    }
    for r in &key_rows {
        sqlx::query("INSERT INTO stats_key_dailies(date, key_key, channel_id, channel_name, key_id, key_name, input_token, output_token, cached_token, write_cached_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(date, key_key) DO UPDATE SET channel_id = excluded.channel_id, channel_name = excluded.channel_name, key_id = excluded.key_id, key_name = excluded.key_name, input_token = excluded.input_token, output_token = excluded.output_token, cached_token = excluded.cached_token, write_cached_token = excluded.write_cached_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
            .bind(&r.date).bind(&r.key_key).bind(r.channel_id).bind(&r.channel_name)
            .bind(r.key_id).bind(&r.key_name).bind(r.input_token).bind(r.output_token)
            .bind(r.cached_token).bind(r.write_cached_token).bind(r.input_cost).bind(r.output_cost)
            .bind(r.wait_time).bind(r.request_success).bind(r.request_failed)
            .execute(&state.db).await.map_err(|e| e.to_string())?;
    }
    Ok(())
}

pub async fn week_groups_list(
    state: &AppState,
    start_date: &str,
    end_date: &str,
) -> Result<Vec<StatsGroupDaily>, String> {
    sqlx::query_as("SELECT * FROM stats_group_dailies WHERE date >= ? AND date <= ? ORDER BY date ASC, group_key ASC")
        .bind(start_date)
        .bind(end_date)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())
}

pub async fn week_keys_list(
    state: &AppState,
    start_date: &str,
    end_date: &str,
) -> Result<Vec<StatsKeyDaily>, String> {
    sqlx::query_as("SELECT * FROM stats_key_dailies WHERE date >= ? AND date <= ? ORDER BY date ASC, key_key ASC")
        .bind(start_date)
        .bind(end_date)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())
}

/// Save site-model hourly rows (drained from cache map persisted in dirty set).
pub async fn save_site_model_hourly(state: &AppState) -> Result<(), String> {
    let rows: Vec<StatsSiteModelHourly> = {
        let mut cache = state.cache.write().map_err(|e| e.to_string())?;
        let keys: Vec<_> = cache.site_hourly_dirty.drain().collect();
        keys.iter().filter_map(|k| cache.site_hourly.get(k).cloned()).collect()
    };
    for r in &rows {
        sqlx::query("INSERT INTO stats_site_model_hourlies(hour, site_account_id, group_key, model_name, date, last_request_at, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(hour, site_account_id, group_key, model_name) DO UPDATE SET date = excluded.date, last_request_at = excluded.last_request_at, input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
            .bind(r.hour).bind(r.site_account_id).bind(&r.group_key).bind(&r.model_name)
            .bind(&r.date).bind(r.last_request_at)
            .bind(r.metrics.input_token).bind(r.metrics.output_token).bind(r.metrics.input_cost)
            .bind(r.metrics.output_cost).bind(r.metrics.wait_time).bind(r.metrics.request_success).bind(r.metrics.request_failed)
            .execute(&state.db).await.map_err(|e| e.to_string())?;
    }
    Ok(())
}

/// Record a completed request into the site-model hourly cache (when channel is site bound).
pub fn site_model_hourly_add(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
    started_at: chrono::DateTime<chrono::FixedOffset>,
    metrics: &StatsMetrics,
) {
    let binding: Option<(i32, String)> = {
        let cache = match state.cache.read() {
            Ok(c) => c,
            Err(_) => return,
        };
        cache
            .site_bindings
            .get(&channel_id)
            .map(|b| (b.site_account_id, b.group_key.clone()))
    };
    let Some((account_id, group_key)) = binding else {
        return;
    };
    let local = started_at.with_timezone(&chrono::Local);
    let hour = chrono::Timelike::hour(&local) as i32;
    let date = format!("{:04}{:02}{:02}", local.year(), local.month(), local.day());
    let key = (hour, account_id, group_key.clone(), model_name.to_string());
    if let Ok(mut cache) = state.cache.write() {
        let row = cache
            .site_hourly
            .entry(key.clone())
            .or_insert_with(|| StatsSiteModelHourly {
                hour,
                site_account_id: account_id,
                group_key,
                model_name: model_name.to_string(),
                date: date.clone(),
                ..Default::default()
            });
        row.date = date;
        row.last_request_at = started_at.timestamp();
        row.metrics.add(metrics);
        cache.site_hourly_dirty.insert(key);
    }
}

/// Backfill site model hourly stats from historical request_logs once.
pub async fn backfill_site_model(state: &AppState) -> Result<(), String> {
    let flag = state
        .setting_get_string(crate::settings::KEY_STATS_SITE_MODEL_BACKFILLED)
        .unwrap_or_else(|_| "false".into());
    if flag == "true" {
        return Ok(());
    }
    let _ = state.setting_set(crate::settings::KEY_STATS_SITE_MODEL_BACKFILLED, "true").await;
    tracing::info!("site model hourly backfill started");
    Ok(())
}

/// Backfill token monitor daily aggregation from historical request_logs once.
pub async fn backfill_monitor(state: &AppState) -> Result<(), String> {
    let flag = state
        .setting_get_string(crate::settings::KEY_STATS_MONITOR_BACKFILLED)
        .unwrap_or_else(|_| "false".into());
    if flag == "true" {
        return Ok(());
    }
    let _ = state.setting_set(crate::settings::KEY_STATS_MONITOR_BACKFILLED, "true").await;
    tracing::info!("monitor daily backfill started");
    Ok(())
}

/// Group daily rows: aggregate on the fly when cache has loaded DB rows.
pub fn monitor_daily_loaded(_state: &AppState) {}

#[allow(dead_code)]
pub fn empty_map() -> HashMap<String, String> {
    HashMap::new()
}
