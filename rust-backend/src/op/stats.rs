//! Stats cache + persistence (mirrors `internal/op/stats.go`).

use chrono::{Datelike, Timelike, Utc};

use crate::db::models::*;
use crate::state::AppState;

pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let today = chrono::Local::now().format("%Y%m%d").to_string();

    let mut daily: Option<StatsDaily> = sqlx::query_as("SELECT * FROM stats_dailies ORDER BY date DESC LIMIT 1")
        .fetch_optional(&state.db)
        .await
        .map_err(|e| format!("failed to get daily stats: {e}"))?;
    if daily.as_ref().map(|d| d.date != today).unwrap_or(true) {
        daily = Some(StatsDaily {
            date: today.clone(),
            metrics: StatsMetrics::default(),
        });
    }
    let mut total: StatsTotal = sqlx::query_as("SELECT * FROM stats_totals LIMIT 1")
        .fetch_optional(&state.db)
        .await
        .map_err(|e| format!("failed to get total stats: {e}"))?
        .unwrap_or(StatsTotal {
            id: 1,
            metrics: StatsMetrics::default(),
        });
    if total.id == 0 {
        total.id = 1;
    }
    let hourly: Vec<StatsHourly> = sqlx::query_as("SELECT * FROM stats_hourlies ORDER BY hour")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get hourly stats: {e}"))?;
    let api_keys: Vec<StatsAPIKey> = sqlx::query_as("SELECT * FROM stats_api_keys")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get api key stats: {e}"))?;
    // Monitor tables (loaded before locking the stats mutex).
    let group_daily: Vec<StatsGroupDaily> = sqlx::query_as("SELECT * FROM stats_group_dailies")
        .fetch_all(&state.db)
        .await
        .unwrap_or_default();
    let key_daily: Vec<StatsKeyDaily> = sqlx::query_as("SELECT * FROM stats_key_dailies")
        .fetch_all(&state.db)
        .await
        .unwrap_or_default();

    let mut stats = state.stats.lock().map_err(|e| e.to_string())?;
    stats.total = total;
    stats.daily = daily.unwrap_or_default();
    let mut hourly_arr: Vec<StatsHourly> = (0..24)
        .map(|h| StatsHourly {
            hour: h,
            date: String::new(),
            metrics: StatsMetrics::default(),
        })
        .collect();
    for row in hourly {
        let h = row.hour;
        if (0..24).contains(&h) {
            hourly_arr[h as usize] = row;
        }
    }
    stats.hourly = hourly_arr;
    stats.api_keys.clear();
    for k in api_keys {
        stats.api_keys.insert(k.api_key_id, k);
    }
    stats.dirty_api_keys.clear();
    stats.monitor_groups = group_daily
        .into_iter()
        .map(|r| ((r.date.clone(), r.group_key.clone()), r))
        .collect();
    stats.monitor_keys = key_daily
        .into_iter()
        .map(|r| ((r.date.clone(), r.key_key.clone()), r))
        .collect();
    stats.monitor_groups_dirty.clear();
    stats.monitor_keys_dirty.clear();
    Ok(())
}

/// Usage metrics helper (mirrors relay.usageMetrics): tokens + costs from price table.
pub fn _usage_metrics_for(
    state: &AppState,
    model_name: &str,
    usage: &crate::relay::state::LlmUsage,
) -> StatsMetrics {
    let price = {
        let lower = model_name.to_ascii_lowercase();
        let cached = state
            .cache
            .read()
            .ok()
            .and_then(|cache| cache.llms.get(&lower).cloned());
        match cached {
            Some(price)
                if price.input != 0.0
                    || price.output != 0.0
                    || price.cache_read != 0.0
                    || price.cache_write != 0.0 =>
            {
                price
            }
            _ => state.price.get_price(model_name).unwrap_or_default(),
        }
    };
    let cached = usage.cached_tokens.min(usage.prompt_tokens).max(0);
    let write_cached = usage
        .write_cached_tokens
        .max(0)
        .min((usage.prompt_tokens - cached).max(0));
    let uncached = (usage.prompt_tokens - cached - write_cached).max(0);
    let input_cost = (uncached as f64 / 1_000_000.0) * price.input
        + (cached as f64 / 1_000_000.0) * price.cache_read
        + (write_cached as f64 / 1_000_000.0) * price.cache_write;
    let output_cost = (usage.completion_tokens as f64 / 1_000_000.0) * price.output;
    StatsMetrics {
        input_token: usage.prompt_tokens,
        output_token: usage.completion_tokens,
        input_cost,
        output_cost,
        wait_time: 0,
        request_success: 0,
        request_failed: 0,
    }
}

pub fn get_total(state: &AppState) -> StatsTotal {
    state
        .stats
        .lock()
        .map(|s| s.total.clone())
        .unwrap_or_default()
}

pub fn get_daily(state: &AppState, since: &str) -> Result<Vec<StatsDaily>, String> {
    let _ = state;
    let _ = since;
    Ok(Vec::new())
}

pub fn get_hourly(state: &AppState) -> Vec<StatsHourly> {
    let now = chrono::Local::now();
    let current_hour = now.hour() as i32;
    let today = now.format("%Y%m%d").to_string();
    let stats = match state.stats.lock() {
        Ok(s) => s,
        Err(_) => return Vec::new(),
    };
    let mut out = Vec::with_capacity((current_hour + 1) as usize);
    for h in 0..=current_hour {
        let row = stats.hourly.get(h as usize).cloned().unwrap_or(StatsHourly {
            hour: h,
            date: String::new(),
            metrics: StatsMetrics::default(),
        });
        if row.date == today {
            out.push(row);
        } else {
            out.push(StatsHourly {
                hour: h,
                date: today.clone(),
                metrics: StatsMetrics::default(),
            });
        }
    }
    out
}

pub fn list_apikey(state: &AppState) -> Vec<StatsAPIKey> {
    let mut keys: Vec<StatsAPIKey> = state
        .stats
        .lock()
        .map(|s| s.api_keys.values().cloned().collect())
        .unwrap_or_default();
    keys.sort_by_key(|k| k.api_key_id);
    keys
}

pub fn total_update(state: &AppState, delta: &StatsMetrics) {
    if let Ok(mut stats) = state.stats.lock() {
        if stats.total.id == 0 {
            stats.total.id = 1;
        }
        stats.total.metrics.add(delta);
    }
}

pub fn hourly_update(state: &AppState, delta: &StatsMetrics) {
    let now = chrono::Local::now();
    let hour = now.hour() as usize;
    let today = now.format("%Y%m%d").to_string();
    if let Ok(mut stats) = state.stats.lock() {
        if stats.hourly.len() < 24 {
            stats.hourly = (0..24)
                .map(|h| StatsHourly {
                    hour: h,
                    date: String::new(),
                    metrics: StatsMetrics::default(),
                })
                .collect();
        }
        if stats.hourly[hour].date != today {
            stats.hourly[hour] = StatsHourly {
                hour: hour as i32,
                date: today,
                metrics: StatsMetrics::default(),
            };
        }
        stats.hourly[hour].metrics.add(delta);
    }
}

pub fn api_key_update(state: &AppState, api_key_id: i32, delta: &StatsMetrics) {
    if let Ok(mut stats) = state.stats.lock() {
        let entry = stats.api_keys.entry(api_key_id).or_insert(StatsAPIKey {
            api_key_id,
            metrics: StatsMetrics::default(),
        });
        entry.metrics.add(delta);
        stats.dirty_api_keys.insert(api_key_id);
    }
}

/// Synchronous daily update used by the relay finalize path. On day rollover the
/// previous day's snapshot is persisted asynchronously (best-effort).
pub fn daily_update_sync(state: &AppState, delta: &StatsMetrics) {
    let today = chrono::Local::now().format("%Y%m%d").to_string();
    let prev_snapshot: Option<StatsDaily> = {
        match state.stats.lock() {
            Ok(mut stats) => {
                if stats.daily.date == today {
                    stats.daily.metrics.add(delta);
                    None
                } else {
                    let prev = stats.daily.clone();
                    stats.daily = StatsDaily {
                        date: today.clone(),
                        metrics: StatsMetrics::default(),
                    };
                    stats.daily.metrics.add(delta);
                    Some(prev)
                }
            }
            Err(_) => None,
        }
    };
    if let Some(prev) = prev_snapshot {
        if !prev.date.is_empty() {
            let db = state.db.clone();
            if let Ok(handle) = tokio::runtime::Handle::try_current() {
                handle.spawn(async move {
                    let _ = sqlx::query(
                        "INSERT INTO stats_dailies(date, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(date) DO UPDATE SET input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed",
                    )
                    .bind(&prev.date)
                    .bind(prev.metrics.input_token)
                    .bind(prev.metrics.output_token)
                    .bind(prev.metrics.input_cost)
                    .bind(prev.metrics.output_cost)
                    .bind(prev.metrics.wait_time)
                    .bind(prev.metrics.request_success)
                    .bind(prev.metrics.request_failed)
                    .execute(&db)
                    .await;
                });
            }
        }
    }
}

/// Daily metrics update with rollover: when a new day begins, persist the previous
/// day's snapshot to DB and reset today's bucket.
pub async fn daily_update(state: &AppState, delta: &StatsMetrics) {
    let today = chrono::Local::now().format("%Y%m%d").to_string();
    let prev_snapshot: Option<StatsDaily> = {
        match state.stats.lock() {
            Ok(mut stats) => {
                if stats.daily.date == today {
                    stats.daily.metrics.add(delta);
                    None
                } else {
                    let prev = stats.daily.clone();
                    stats.daily = StatsDaily {
                        date: today.clone(),
                        metrics: StatsMetrics::default(),
                    };
                    stats.daily.metrics.add(delta);
                    Some(prev)
                }
            }
            Err(_) => None,
        }
    };
    if let Some(prev) = prev_snapshot {
        if !prev.date.is_empty() {
            let _ = sqlx::query(
                "INSERT INTO stats_dailies(date, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(date) DO UPDATE SET input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed",
            )
            .bind(&prev.date)
            .bind(prev.metrics.input_token)
            .bind(prev.metrics.output_token)
            .bind(prev.metrics.input_cost)
            .bind(prev.metrics.output_cost)
            .bind(prev.metrics.wait_time)
            .bind(prev.metrics.request_success)
            .bind(prev.metrics.request_failed)
            .execute(&state.db)
            .await;
        }
    }
}

pub fn channel_stats_update(state: &AppState, channel_id: i32, delta: &StatsMetrics) {
    if let Ok(mut cache) = state.cache.write() {
        if let Some(ch) = cache.channels.get_mut(&channel_id) {
            ch.stats.add(delta);
            if let Ok(mut stats) = state.stats.lock() {
                stats.dirty_channels.insert(channel_id);
            }
        }
    }
}

pub fn channel_model_stats_update(state: &AppState, model_id: i32, delta: &StatsMetrics) {
    if let Ok(mut cache) = state.cache.write() {
        if let Some(m) = cache.channel_models.get_mut(&model_id) {
            m.stats.add(delta);
            if let Ok(mut stats) = state.stats.lock() {
                stats.dirty_models.insert(model_id);
            }
        }
    }
}

pub fn channel_key_stats_update(state: &AppState, key_id: i32, delta: &StatsMetrics) {
    if let Ok(mut cache) = state.cache.write() {
        if let Some(k) = cache.channel_keys.get_mut(&key_id) {
            k.stats.add(delta);
            if let Ok(mut stats) = state.stats.lock() {
                stats.dirty_keys.insert(key_id);
            }
        }
    }
}

/// Apply a completed request's metrics to request-level stats caches
/// (total/hourly/api-key). Channel/model/key rows are recorded separately by
/// relay rounds, matching the Go server so successes are not double-counted.
pub fn record_usage(
    state: &AppState,
    api_key_id: i32,
    _channel_id: i32,
    _channel_model_id: i32,
    _channel_key_id: i32,
    metrics: &StatsMetrics,
) {
    if metrics.input_token != 0
        || metrics.output_token != 0
        || metrics.input_cost != 0.0
        || metrics.output_cost != 0.0
        || metrics.request_success != 0
        || metrics.request_failed != 0
    {
        total_update(state, metrics);
        hourly_update(state, metrics);
        api_key_update(state, api_key_id, metrics);
    }
}

/// Persist all stats caches + dirty sets to the database (Go `StatsSaveDB`).
pub async fn save_db(state: &AppState) -> Result<(), String> {
    let (total, daily, hourly, api_keys, dirty_channels, dirty_models, dirty_keys, dirty_api_keys) = {
        let mut stats = state.stats.lock().map_err(|e| e.to_string())?;
        let total = stats.total.clone();
        let daily = stats.daily.clone();
        let today = chrono::Local::now().format("%Y%m%d").to_string();
        let hourly: Vec<StatsHourly> = stats
            .hourly
            .iter()
            .filter(|h| h.date == today)
            .cloned()
            .collect();
        let api_keys: Vec<StatsAPIKey> = stats
            .dirty_api_keys
            .iter()
            .filter_map(|id| stats.api_keys.get(id).cloned())
            .collect();
        let dirty_channels: Vec<i32> = stats.dirty_channels.drain().collect();
        let dirty_models: Vec<i32> = stats.dirty_models.drain().collect();
        let dirty_keys: Vec<i32> = stats.dirty_keys.drain().collect();
        let dirty_api_keys: Vec<i32> = stats.dirty_api_keys.drain().collect();
        (
            total,
            daily,
            hourly,
            api_keys,
            dirty_channels,
            dirty_models,
            dirty_keys,
            dirty_api_keys,
        )
    };

    let result: Result<(), String> = async {
        let mut total = total;
        if total.id == 0 {
            total.id = 1;
        }
        sqlx::query("INSERT INTO stats_totals(id, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
            .bind(total.id)
            .bind(total.metrics.input_token)
            .bind(total.metrics.output_token)
            .bind(total.metrics.input_cost)
            .bind(total.metrics.output_cost)
            .bind(total.metrics.wait_time)
            .bind(total.metrics.request_success)
            .bind(total.metrics.request_failed)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        if !daily.date.is_empty() {
            sqlx::query("INSERT INTO stats_dailies(date, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(date) DO UPDATE SET input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
                .bind(&daily.date)
                .bind(daily.metrics.input_token)
                .bind(daily.metrics.output_token)
                .bind(daily.metrics.input_cost)
                .bind(daily.metrics.output_cost)
                .bind(daily.metrics.wait_time)
                .bind(daily.metrics.request_success)
                .bind(daily.metrics.request_failed)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
        for h in &hourly {
            sqlx::query("INSERT INTO stats_hourlies(hour, date, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(hour) DO UPDATE SET date = excluded.date, input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
                .bind(h.hour)
                .bind(&h.date)
                .bind(h.metrics.input_token)
                .bind(h.metrics.output_token)
                .bind(h.metrics.input_cost)
                .bind(h.metrics.output_cost)
                .bind(h.metrics.wait_time)
                .bind(h.metrics.request_success)
                .bind(h.metrics.request_failed)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
        for ak in &api_keys {
            sqlx::query("INSERT INTO stats_api_keys(api_key_id, input_token, output_token, input_cost, output_cost, wait_time, request_success, request_failed) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(api_key_id) DO UPDATE SET input_token = excluded.input_token, output_token = excluded.output_token, input_cost = excluded.input_cost, output_cost = excluded.output_cost, wait_time = excluded.wait_time, request_success = excluded.request_success, request_failed = excluded.request_failed")
                .bind(ak.api_key_id)
                .bind(ak.metrics.input_token)
                .bind(ak.metrics.output_token)
                .bind(ak.metrics.input_cost)
                .bind(ak.metrics.output_cost)
                .bind(ak.metrics.wait_time)
                .bind(ak.metrics.request_success)
                .bind(ak.metrics.request_failed)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        }
        // Dirty channel/model/key rows: read latest stats from cache.
        let snapshot: Vec<(i32, StatsMetrics)> = {
            let cache = state.cache.read().map_err(|e| e.to_string())?;
            dirty_channels
                .iter()
                .filter_map(|id| cache.channels.get(id).map(|c| (*id, c.stats)))
                .collect()
        };
        for (id, m) in snapshot {
            sqlx::query("UPDATE channels SET input_token = ?, output_token = ?, input_cost = ?, output_cost = ?, wait_time = ?, request_success = ?, request_failed = ? WHERE id = ?")
                .bind(m.input_token).bind(m.output_token).bind(m.input_cost).bind(m.output_cost)
                .bind(m.wait_time).bind(m.request_success).bind(m.request_failed).bind(id)
                .execute(&state.db).await.map_err(|e| e.to_string())?;
        }
        let model_snapshot: Vec<(i32, StatsMetrics)> = {
            let cache = state.cache.read().map_err(|e| e.to_string())?;
            dirty_models
                .iter()
                .filter_map(|id| cache.channel_models.get(id).map(|m| (*id, m.stats)))
                .collect()
        };
        for (id, m) in model_snapshot {
            sqlx::query("UPDATE channel_models SET input_token = ?, output_token = ?, input_cost = ?, output_cost = ?, wait_time = ?, request_success = ?, request_failed = ? WHERE id = ?")
                .bind(m.input_token).bind(m.output_token).bind(m.input_cost).bind(m.output_cost)
                .bind(m.wait_time).bind(m.request_success).bind(m.request_failed).bind(id)
                .execute(&state.db).await.map_err(|e| e.to_string())?;
        }
        let key_snapshot: Vec<(i32, StatsMetrics)> = {
            let cache = state.cache.read().map_err(|e| e.to_string())?;
            dirty_keys
                .iter()
                .filter_map(|id| cache.channel_keys.get(id).map(|k| (*id, k.stats)))
                .collect()
        };
        for (id, m) in key_snapshot {
            sqlx::query("UPDATE channel_keys SET input_token = ?, output_token = ?, input_cost = ?, output_cost = ?, wait_time = ?, request_success = ?, request_failed = ? WHERE id = ?")
                .bind(m.input_token).bind(m.output_token).bind(m.input_cost).bind(m.output_cost)
                .bind(m.wait_time).bind(m.request_success).bind(m.request_failed).bind(id)
                .execute(&state.db).await.map_err(|e| e.to_string())?;
        }
        crate::op::stats_monitor::save_db(state).await?;
        Ok(())
    }
    .await;

    if result.is_err() {
        if let Ok(mut stats) = state.stats.lock() {
            for id in dirty_channels {
                stats.dirty_channels.insert(id);
            }
            for id in dirty_models {
                stats.dirty_models.insert(id);
            }
            for id in dirty_keys {
                stats.dirty_keys.insert(id);
            }
            for id in dirty_api_keys {
                stats.dirty_api_keys.insert(id);
            }
        }
    }
    result
}

/// Save size for shutdown (mirrors Go SaveCache).
pub async fn save_cache(state: &AppState) -> Result<(), String> {
    crate::op::requestlog::flush(state).await?;
    crate::op::stats_monitor::save_site_model_hourly(state).await?;
    save_db(state).await
}

#[allow(dead_code)]
pub fn current_local_date() -> String {
    let now = Utc::now();
    format!("{:04}{:02}{:02}", now.year(), now.month(), now.day())
}
