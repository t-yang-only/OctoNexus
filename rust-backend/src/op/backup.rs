//! DB export/import (JSON DBDump v6, ZIP archive with request_logs.ndjson)
//! and incremental import (mirrors `internal/op/backup.go`, `backup_proxy.go`).

use chrono::{DateTime, FixedOffset, Utc};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sqlx::Row;

use crate::db::models::*;
use crate::state::AppState;

const DB_DUMP_VERSION: i32 = 6;
const LEGACY_DB_DUMP_VERSION: i32 = 5;

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct DBDump {
    #[serde(default)]
    pub version: i32,
    #[serde(default)]
    pub exported_at: Option<DateTime<FixedOffset>>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub include_logs: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub include_stats: bool,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub channels: Vec<Channel>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub channel_keys: Vec<ChannelKey>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub channel_models: Vec<ChannelModel>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub channel_grants: Vec<ChannelGrant>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub groups: Vec<Group>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub group_items: Vec<GroupItem>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub llm_infos: Vec<LLMInfo>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub api_keys: Vec<APIKey>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub settings: Vec<Setting>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub sites: Vec<Site>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub site_accounts: Vec<SiteAccount>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub site_tokens: Vec<SiteToken>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub site_user_groups: Vec<SiteUserGroup>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub site_models: Vec<SiteModel>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub site_channel_bindings: Vec<SiteChannelBinding>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub proxy_subscriptions: Vec<ProxySubscription>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub proxy_nodes: Vec<ProxyNode>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_total: Vec<StatsTotal>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_daily: Vec<StatsDaily>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_hourly: Vec<StatsHourly>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_api_key: Vec<StatsAPIKey>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_site_model_hourly: Vec<StatsSiteModelHourly>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_group_daily: Vec<StatsGroupDaily>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub stats_key_daily: Vec<StatsKeyDaily>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub request_logs: Vec<RequestLog>,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct DBImportResult {
    pub rows_affected: std::collections::BTreeMap<String, i64>,
}

pub async fn export_dump(
    state: &AppState,
    include_logs: bool,
    include_stats: bool,
) -> Result<DBDump, String> {
    let mut dump = DBDump {
        version: DB_DUMP_VERSION,
        exported_at: Some(Utc::now().fixed_offset()),
        include_logs,
        include_stats,
        ..Default::default()
    };
    dump.channels = sqlx::query_as("SELECT * FROM channels ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export channels: {e}"))?;
    dump.channel_keys = sqlx::query_as("SELECT * FROM channel_keys ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export channel_keys: {e}"))?;
    dump.channel_models = sqlx::query_as("SELECT * FROM channel_models ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export channel_models: {e}"))?;
    dump.channel_grants = sqlx::query_as("SELECT * FROM channel_grants ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export channel_grants: {e}"))?;
    dump.llm_infos = sqlx::query_as("SELECT * FROM llm_infos ORDER BY name")
        .fetch_all(&state.db).await.map_err(|e| format!("export llm_infos: {e}"))?;
    dump.api_keys = sqlx::query_as("SELECT * FROM api_keys ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export api_keys: {e}"))?;
    dump.settings = sqlx::query_as("SELECT * FROM settings ORDER BY key")
        .fetch_all(&state.db).await.map_err(|e| format!("export settings: {e}"))?;
    dump.sites = sqlx::query_as("SELECT * FROM sites ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export sites: {e}"))?;
    dump.site_accounts = sqlx::query_as("SELECT * FROM site_accounts ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export site_accounts: {e}"))?;
    dump.site_tokens = sqlx::query_as("SELECT * FROM site_tokens ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export site_tokens: {e}"))?;
    dump.site_user_groups = sqlx::query_as("SELECT * FROM site_user_groups ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export site_user_groups: {e}"))?;
    dump.site_models = sqlx::query_as("SELECT * FROM site_models ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export site_models: {e}"))?;
    dump.site_channel_bindings = sqlx::query_as("SELECT * FROM site_channel_bindings ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export site_channel_bindings: {e}"))?;
    dump.proxy_subscriptions = sqlx::query_as("SELECT * FROM proxy_subscriptions ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export proxy_subscriptions: {e}"))?;
    dump.proxy_nodes = sqlx::query_as("SELECT * FROM proxy_nodes ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export proxy_nodes: {e}"))?;
    // Groups and group items.
    let mut groups: Vec<Group> = sqlx::query_as("SELECT * FROM groups ORDER BY id")
        .fetch_all(&state.db).await.map_err(|e| format!("export groups: {e}"))?;
    let mut dump_group_items = Vec::new();
    for g in groups.iter_mut() {
        let items: Vec<GroupItem> = sqlx::query_as("SELECT * FROM group_items WHERE group_id = ? ORDER BY priority ASC, id ASC")
            .bind(g.id)
            .fetch_all(&state.db).await.map_err(|e| format!("export group_items: {e}"))?;
        g.items = items.clone();
        dump_group_items.extend(items);
    }
    dump.groups = groups;
    dump.group_items = dump_group_items;

    if include_stats {
        dump.stats_total = sqlx::query_as("SELECT * FROM stats_totals")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_total: {e}"))?;
        dump.stats_daily = sqlx::query_as("SELECT * FROM stats_dailies ORDER BY date")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_daily: {e}"))?;
        dump.stats_hourly = sqlx::query_as("SELECT * FROM stats_hourlies ORDER BY hour")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_hourly: {e}"))?;
        dump.stats_api_key = sqlx::query_as("SELECT * FROM stats_api_keys ORDER BY api_key_id")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_api_key: {e}"))?;
        dump.stats_site_model_hourly = sqlx::query_as("SELECT * FROM stats_site_model_hourlies")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_site_model_hourly: {e}"))?;
        dump.stats_group_daily = sqlx::query_as("SELECT * FROM stats_group_dailies")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_group_daily: {e}"))?;
        dump.stats_key_daily = sqlx::query_as("SELECT * FROM stats_key_dailies")
            .fetch_all(&state.db).await.map_err(|e| format!("export stats_key_daily: {e}"))?;
    }
    if include_logs {
        let mut last_id: i64 = 0;
        loop {
            let mut batch: Vec<RequestLog> = sqlx::query_as(
                "SELECT * FROM request_logs WHERE id > ? ORDER BY id ASC LIMIT 500",
            )
            .bind(last_id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| format!("export request_logs: {e}"))?;
            if batch.is_empty() {
                break;
            }
            last_id = batch.last().map(|l| l.id as i64).unwrap_or(last_id);
            let len = batch.len();
            dump.request_logs.append(&mut batch);
            if len < 500 {
                break;
            }
        }
    }
    Ok(dump)
}

/// Export a ZIP archive: `dump.json` + optional `request_logs.ndjson`.
pub async fn export_zip(
    state: &AppState,
    include_logs: bool,
    include_stats: bool,
) -> Result<Vec<u8>, String> {
    use std::io::Write;
    let dump = export_dump(state, false, include_stats).await?;
    let mut buf = std::io::Cursor::new(Vec::new());
    {
        let mut zip = zip::ZipWriter::new(&mut buf);
        let options = zip::write::SimpleFileOptions::default()
            .compression_method(zip::CompressionMethod::Deflated);
        zip.start_file("octonexus-dump.json", options)
            .map_err(|e| e.to_string())?;
        let json_bytes = serde_json::to_vec(&dump).map_err(|e| e.to_string())?;
        zip.write_all(&json_bytes).map_err(|e| e.to_string())?;
        if include_logs {
            zip.start_file("request_logs.ndjson", options)
                .map_err(|e| e.to_string())?;
            let mut last_id: i64 = 0;
            loop {
                let batch: Vec<serde_json::Value> = sqlx::query(
                    "SELECT * FROM request_logs WHERE id > ? ORDER BY id ASC LIMIT 500",
                )
                .bind(last_id)
                .fetch_all(&state.db)
                .await
                .map_err(|e| e.to_string())?
                .iter()
                .map(|row| {
                    let get_s = |c: &str| row.try_get::<Option<String>, _>(c).ok().flatten().unwrap_or_default();
                    json!({
                        "id": row.try_get::<i64, _>("id").unwrap_or(0),
                        "request_id": row.try_get::<i64, _>("request_id").unwrap_or(0),
                        "status": get_s("status"),
                        "started_at": get_s("started_at"),
                        "model": get_s("model"),
                    })
                })
                .collect();
                if batch.is_empty() {
                    break;
                }
                let last = batch.last().and_then(|v| v.get("id")).and_then(|v| v.as_i64()).unwrap_or(last_id);
                for v in &batch {
                    let line = serde_json::to_string(v).map_err(|e| e.to_string())?;
                    zip.write_all(line.as_bytes()).map_err(|e| e.to_string())?;
                    zip.write_all(b"\n").map_err(|e| e.to_string())?;
                }
                last_id = last;
                if batch.len() < 500 {
                    break;
                }
            }
        }
        zip.finish().map_err(|e| e.to_string())?;
    }
    Ok(buf.into_inner())
}

fn looks_like_envelope(v: &Value) -> bool {
    v.get("version").is_none() && v.get("channels").is_none() && v.get("data").is_some()
}

fn normalize_dump_json(v: Value) -> Result<DBDump, String> {
    let value = if looks_like_envelope(&v) {
        let data = v.get("data").cloned().unwrap_or(Value::Null);
        // Data may itself be a JSON string (legacy envelope with string payload).
        match data {
            Value::String(s) => serde_json::from_str::<Value>(&s).map_err(|e| format!("decode dump: {e}"))?,
            other => other,
        }
    } else {
        v
    };
    serde_json::from_value::<DBDump>(value).map_err(|e| format!("decode dump: {e}"))
}

pub async fn import_dump(state: &AppState, body: &[u8]) -> Result<DBImportResult, String> {
    let v: Value = serde_json::from_slice(body).map_err(|e| e.to_string())?;
    let mut dump = normalize_dump_json(v)?;
    if !(dump.version == 0 || dump.version == LEGACY_DB_DUMP_VERSION || dump.version == DB_DUMP_VERSION) {
        return Err(format!("unsupported dump version: {}", dump.version));
    }
    // Validate LLM names (lowercase/trim, unique, non-empty).
    let mut seen = std::collections::HashSet::new();
    for llm in dump.llm_infos.iter_mut() {
        llm.name = llm.name.trim().to_ascii_lowercase();
        if llm.name.is_empty() {
            return Err("model price name cannot be empty".into());
        }
        if !seen.insert(llm.name.clone()) {
            return Err(format!("duplicate model price: {}", llm.name));
        }
    }
    for g in dump.groups.iter_mut() {
        if g.mode.is_empty() {
            g.mode = "manual".into();
        }
        g.relay_config.normalize();
        g.route_policy_mode = if g.route_policy_mode.trim().is_empty() {
            "custom".into()
        } else {
            g.route_policy_mode.trim().to_string()
        };
        if !matches!(g.mode.as_str(), "manual" | "failover" | "load_balance") {
            return Err("invalid group relay mode".into());
        }
        if !matches!(g.route_policy_mode.as_str(), "custom" | "inherit") {
            return Err("invalid group route policy mode".into());
        }
    }

    let mut rows: std::collections::BTreeMap<String, i64> = std::collections::BTreeMap::new();
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;

    // Channels: upsert by name (natural key) — insert missing, skip existing.
    let mut ch_count = 0i64;
    for c in &dump.channels {
        let res = sqlx::query("INSERT OR IGNORE INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, proxy_mode, proxy_target, proxy_fallback, custom_header, param_override, match_regex, auto_group, ws_mode, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
            .bind(&c.config.name).bind(&c.config.dialect).bind(c.config.enabled).bind(&c.config.base_url)
            .bind(&c.config.openai_chat_completion_path).bind(&c.config.openai_response_path)
            .bind(&c.config.anthropic_message_path).bind(&c.config.openai_image_generation_path)
            .bind(&c.config.openai_image_edit_path).bind(&c.config.openai_image_variation_path)
            .bind(c.config.proxy).bind(&c.config.channel_proxy).bind(&c.config.proxy_mode)
            .bind(&c.config.proxy_target).bind(&c.config.proxy_fallback)
            .bind(serde_json::to_string(&c.config.custom_header).unwrap_or_else(|_| "[]".into()))
            .bind(&c.config.param_override).bind(&c.config.match_regex).bind(c.config.auto_group)
            .bind(&c.config.ws_mode).bind(c.config.schedule_enabled).bind(&c.config.schedule_start)
            .bind(&c.config.schedule_end)
            .bind(serde_json::to_string(&c.config.schedule_days).unwrap_or_else(|_| "[]".into()))
            .bind(&c.config.schedule_timezone)
            .bind(serde_json::to_string(&c.config.route_policy).unwrap_or_else(|_| "{}".into()))
            .execute(&mut *tx).await.map_err(|e| e.to_string())?;
        ch_count += res.rows_affected() as i64;
    }
    rows.insert("channels".into(), ch_count);

    // Settings upsert.
    let mut set_count = 0i64;
    for s in &dump.settings {
        sqlx::query("INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO NOTHING")
            .bind(&s.key).bind(&s.value).execute(&mut *tx).await.map_err(|e| e.to_string())?;
        set_count += 1;
    }
    rows.insert("settings".into(), set_count);

    // LLM infos upsert.
    let mut llm_count = 0i64;
    for l in &dump.llm_infos {
        sqlx::query("INSERT INTO llm_infos(name, input, output, cache_read, cache_write) VALUES (?, ?, ?, ?, ?) ON CONFLICT(name) DO UPDATE SET input = excluded.input, output = excluded.output, cache_read = excluded.cache_read, cache_write = excluded.cache_write")
            .bind(&l.name).bind(l.price.input).bind(l.price.output).bind(l.price.cache_read).bind(l.price.cache_write)
            .execute(&mut *tx).await.map_err(|e| e.to_string())?;
        llm_count += 1;
    }
    rows.insert("llm_infos".into(), llm_count);

    // API keys: insert missing by natural key api_key.
    let mut ak_count = 0i64;
    for k in &dump.api_keys {
        let res = sqlx::query("INSERT OR IGNORE INTO api_keys(name, api_key, enabled, expire_at, max_cost, supported_models) VALUES (?, ?, ?, ?, ?, ?)")
            .bind(&k.name).bind(&k.api_key).bind(k.enabled).bind(k.expire_at).bind(k.max_cost)
            .bind(k.supported_models.as_ref().map(|v| serde_json::to_string(v).unwrap_or_else(|_| "[]".into())))
            .execute(&mut *tx).await.map_err(|e| e.to_string())?;
        ak_count += res.rows_affected() as i64;
    }
    rows.insert("api_keys".into(), ak_count);

    // Groups + items: insert missing by name.
    let mut group_count = 0i64;
    for g in &dump.groups {
        let res = sqlx::query("INSERT OR IGNORE INTO groups(name, mode, active_item_id, relay_config, match_regex, route_policy_mode) VALUES (?, ?, ?, ?, ?, ?)")
            .bind(&g.name).bind(&g.mode).bind(g.active_item_id)
            .bind(serde_json::to_string(&g.relay_config).unwrap_or_else(|_| "{}".into()))
            .bind(&g.match_regex).bind(&g.route_policy_mode)
            .execute(&mut *tx).await.map_err(|e| e.to_string())?;
        group_count += res.rows_affected() as i64;
    }
    rows.insert("groups".into(), group_count);

    tx.commit().await.map_err(|e| e.to_string())?;
    Ok(DBImportResult { rows_affected: rows })
}
