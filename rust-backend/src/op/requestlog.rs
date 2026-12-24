//! Request log persistence: async writer (queue 4096, batch 200, 1s flush),
//! list/summary/stats/detail/clear/cleanup queries (mirrors `internal/op/requestlog.go`).

use std::collections::{HashMap, HashSet};
use std::sync::atomic::Ordering;
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, FixedOffset, Local, NaiveDate, TimeZone, Utc};
use futures_util::TryStreamExt;
use serde::{Deserialize, Serialize};
use sqlx::Row;

use crate::db::models::*;
use crate::settings;
use crate::state::AppState;

pub const QUEUE_SIZE: usize = 4096;
pub const BATCH_SIZE: usize = 200;
pub const FLUSH_INTERVAL: Duration = Duration::from_secs(1);
pub const BODY_LIMIT: usize = 512 * 1024;
pub const URL_LIMIT: usize = 2048;
/// Flush a log batch early when its payload grows large, so a few multi-megabyte
/// logs do not create a single huge transaction / WAL burst.
const MAX_BATCH_BYTES: usize = 16 * 1024 * 1024;
const DEFAULT_LOG_RETENTION_DAYS: i64 = 7;
const DEFAULT_LOG_PAGE_SIZE: i64 = 30;
const MAX_LOG_PAGE_SIZE: i64 = 200;

/// Spawn the async request-log writer task (queue → batch → DB).
pub fn spawn_writer(state: Arc<AppState>, mut rx: tokio::sync::mpsc::Receiver<RequestLog>) {
    tokio::spawn(async move {
        let mut batch: Vec<RequestLog> = Vec::with_capacity(BATCH_SIZE);
        let mut batch_bytes = 0usize;
        let mut ticker = tokio::time::interval(FLUSH_INTERVAL);
        ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
        loop {
            tokio::select! {
                maybe = rx.recv() => {
                    match maybe {
                        Some(entry) => {
                            batch_bytes += request_log_entry_bytes(&entry);
                            batch.push(entry);
                            if batch.len() >= BATCH_SIZE || batch_bytes >= MAX_BATCH_BYTES {
                                persist_batch(&state, &mut batch).await;
                                batch_bytes = 0;
                            }
                        }
                        None => {
                            persist_batch(&state, &mut batch).await;
                            break;
                        }
                    }
                }
                _ = ticker.tick() => {
                    persist_batch(&state, &mut batch).await;
                    batch_bytes = 0;
                    let dropped = state.log_dropped.swap(0, Ordering::SeqCst);
                    if dropped > 0 {
                        tracing::warn!("request log queue full, dropped {dropped} entries");
                    }
                }
            }
        }
    });
}

fn request_log_entry_bytes(entry: &RequestLog) -> usize {
    let opt_len = |value: &Option<String>| value.as_ref().map_or(0, String::len);
    opt_len(&entry.request_body)
        + opt_len(&entry.response_body)
        + opt_len(&entry.effective_request_body)
        + opt_len(&entry.effective_request_headers)
        + opt_len(&entry.upstream_response_body)
        + entry.effective_request_url.len()
        + 512
}

async fn persist_batch(state: &AppState, batch: &mut Vec<RequestLog>) {
    if batch.is_empty() {
        return;
    }
    let entries: Vec<RequestLog> = std::mem::take(batch);
    if let Err(e) = persist_entries(&state.db, &entries).await {
        tracing::error!("request log persist failed: {e}");
    }
}

async fn persist_entries(pool: &sqlx::SqlitePool, entries: &[RequestLog]) -> Result<(), String> {
    let mut tx = pool.begin().await.map_err(|e| e.to_string())?;
    for entry in entries {
        insert_request_log(&mut tx, entry).await?;
    }
    tx.commit().await.map_err(|e| e.to_string())
}

pub async fn insert_request_log(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    e: &RequestLog,
) -> Result<(), String> {
    let started_at = e
        .started_at
        .map(format_db_time)
        .unwrap_or_else(format_db_time_now);
    let request_body = compact_log_body_opt(&e.request_body);
    let response_body = compact_log_body_opt(&e.response_body);
    let effective_request_body = compact_log_body_opt(&e.effective_request_body);
    let effective_request_headers = compact_log_body_opt(&e.effective_request_headers);
    let upstream_response_body = compact_log_body_opt(&e.upstream_response_body);
    let effective_request_url = truncate_log_url(&e.effective_request_url);
    sqlx::query(
        "INSERT INTO request_logs(request_id, status, started_at, duration, first_token_duration, stream_duration, response_duration, model, client_reasoning_effort, reasoning_effort, protocol, group_id, api_key_id, api_key_name, prompt_tokens, completion_tokens, cached_tokens, write_cached_tokens, cost, output_chars, round, channel_id, channel_name, key_name, target_channel_key, target_model, target_protocol, cleared, error, request_body, response_body, effective_request_body, effective_request_headers, effective_request_url, upstream_response_body, client_ip, client_type, user_agent) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
    )
    .bind(e.request_id as i64)
    .bind(&e.status)
    .bind(&started_at)
    .bind(e.duration)
    .bind(e.first_token_duration)
    .bind(e.stream_duration)
    .bind(e.response_duration)
    .bind(&e.model)
    .bind(&e.client_reasoning_effort)
    .bind(&e.reasoning_effort)
    .bind(e.protocol)
    .bind(e.group_id)
    .bind(e.api_key_id)
    .bind(&e.api_key_name)
    .bind(e.prompt_tokens)
    .bind(e.completion_tokens)
    .bind(e.cached_tokens)
    .bind(e.write_cached_tokens)
    .bind(e.cost)
    .bind(e.output_chars)
    .bind(e.round)
    .bind(e.channel_id)
    .bind(&e.channel_name)
    .bind(&e.key_name)
    .bind(&e.target_channel_key)
    .bind(&e.target_model)
    .bind(e.target_protocol)
    .bind(e.cleared)
    .bind(&e.error)
    .bind(request_body)
    .bind(response_body)
    .bind(effective_request_body)
    .bind(effective_request_headers)
    .bind(effective_request_url)
    .bind(upstream_response_body)
    .bind(&e.client_ip)
    .bind(&e.client_type)
    .bind(&e.user_agent)
    .execute(&mut **tx)
    .await
    .map_err(|err| format!("insert request log: {err}"))?;
    Ok(())
}

/// Enqueue a finished request log without blocking the relay path.
/// Bodies are compacted before queueing so a slow writer cannot retain
/// unbounded raw request/response payloads in memory.
pub fn enqueue(state: &AppState, mut entry: RequestLog) {
    entry.request_body = Some(compact_log_body_opt(&entry.request_body));
    entry.response_body = Some(compact_log_body_opt(&entry.response_body));
    entry.effective_request_body = Some(compact_log_body_opt(&entry.effective_request_body));
    entry.effective_request_headers = Some(compact_log_body_opt(&entry.effective_request_headers));
    entry.upstream_response_body = Some(compact_log_body_opt(&entry.upstream_response_body));
    entry.effective_request_url = truncate_log_url(&entry.effective_request_url);
    match state.log_tx.try_send(entry) {
        Ok(()) => {}
        Err(tokio::sync::mpsc::error::TrySendError::Full(_)) => {
            state.log_dropped.fetch_add(1, Ordering::SeqCst);
        }
        Err(tokio::sync::mpsc::error::TrySendError::Closed(_)) => {
            state.log_dropped.fetch_add(1, Ordering::SeqCst);
        }
    }
}

/// Flush pending logs (used on shutdown). Waits up to 25s for queue drain.
pub async fn flush(state: &AppState) -> Result<(), String> {
    // With an mpsc channel we cannot synchronously drain what is in-flight;
    // wait briefly for the queue to empty (writer flushes every second).
    let deadline = tokio::time::Instant::now() + Duration::from_secs(25);
    loop {
        if state.log_tx.capacity() == QUEUE_SIZE {
            // Queue empty; give the writer a tick to persist the last batch.
            tokio::time::sleep(Duration::from_millis(1200)).await;
            return Ok(());
        }
        if tokio::time::Instant::now() >= deadline {
            return Ok(());
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
}

pub fn compact_log_body_opt(body: &Option<String>) -> String {
    match body {
        Some(b) => compact_log_body(b),
        None => String::new(),
    }
}

pub fn compact_log_body(body: &str) -> String {
    if body.is_empty() {
        return String::new();
    }
    if body.as_bytes().contains(&0) || !is_valid_utf8_lossless(body) {
        return format!("<binary body omitted: {} bytes>", body.len());
    }
    truncate_log_body(body)
}

fn is_valid_utf8_lossless(s: &str) -> bool {
    // Rust &str is always valid UTF-8; this mirrors Go's check for lossy input
    // that reaches us as bytes decoded with from_utf8_lossy (which inserts U+FFFD).
    !s.contains('\u{FFFD}')
}

pub fn truncate_log_body(body: &str) -> String {
    if body.len() <= BODY_LIMIT {
        return body.to_string();
    }
    let mut cut = BODY_LIMIT;
    while cut > 0 && !body.is_char_boundary(cut) {
        cut -= 1;
    }
    format!("{}\n...(truncated)", &body[..cut])
}

pub fn truncate_log_url(value: &str) -> String {
    if value.len() <= URL_LIMIT {
        return value.to_string();
    }
    const MARKER: &str = "...(truncated)";
    let mut cut = URL_LIMIT - MARKER.len();
    while cut > 0 && !value.is_char_boundary(cut) {
        cut -= 1;
    }
    format!("{}{}", &value[..cut], MARKER)
}

fn escape_like(value: &str) -> String {
    value
        .replace('\\', "\\\\")
        .replace('%', "\\%")
        .replace('_', "\\_")
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct LogQuery {
    pub start_at: i64,
    pub end_at: i64,
    pub status: String,
    pub model: String,
    pub channel: String,
    pub channel_ids: Vec<i32>,
    pub api_key_id: i32,
    pub keyword: String,
    pub page: i64,
    pub page_size: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct LogListResult {
    pub items: Vec<RequestLog>,
    pub total: i64,
    pub page: i64,
    pub page_size: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct LogBucket {
    pub name: String,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub input: i64,
    pub cached: i64,
    pub output: i64,
    pub cost: f64,
    pub wait_time: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct LogDayPoint {
    pub date: String,
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub input: i64,
    pub output: i64,
    pub cost: f64,
    pub wait_time: i64,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct LogSummary {
    pub requests: i64,
    pub success: i64,
    pub failed: i64,
    pub canceled: i64,
    pub input_token: i64,
    pub cached_token: i64,
    pub output_token: i64,
    pub cost: f64,
    pub wait_time: i64,
    pub avg_wait_time: i64,
    pub first_token_time: i64,
    pub channel_count: i64,
    pub model_count: i64,
    pub first_started_at: i64,
    pub last_started_at: i64,
    pub by_model: Vec<LogBucket>,
    pub by_channel: Vec<LogBucket>,
    pub by_day: Vec<LogDayPoint>,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct LogStats {
    pub total: i64,
    pub oldest_at: i64,
    pub newest_at: i64,
    pub retention: i64,
}

fn filter_query(state: &AppState, filter: &LogQuery, include_cleared: bool) -> String {
    let _ = state;
    let mut clauses: Vec<String> = Vec::new();
    if !include_cleared {
        clauses.push("cleared = 0".to_string());
    }
    if filter.start_at > 0 {
        clauses.push(format!("started_at >= '{}'", sql_escape_time(filter.start_at)));
    }
    if filter.end_at > 0 {
        clauses.push(format!("started_at <= '{}'", sql_escape_time(filter.end_at)));
    }
    if !filter.status.is_empty() {
        clauses.push(format!("status = '{}'", sql_escape(&filter.status)));
    }
    if !filter.model.is_empty() {
        clauses.push(format!("model = '{}'", sql_escape(&filter.model)));
    }
    if !filter.channel.is_empty() {
        clauses.push(format!("channel_name = '{}'", sql_escape(&filter.channel)));
    }
    if !filter.channel_ids.is_empty() {
        let ids: Vec<String> = filter.channel_ids.iter().map(|i| i.to_string()).collect();
        clauses.push(format!("channel_id IN ({})", ids.join(",")));
    }
    if filter.api_key_id > 0 {
        clauses.push(format!("api_key_id = {}", filter.api_key_id));
    }
    let keyword = filter.keyword.trim();
    if !keyword.is_empty() {
        let like = format!("%{}%", escape_like(keyword));
        let l = sql_escape(&like);
        clauses.push(format!(
            "(model LIKE '{l}' ESCAPE '\\' OR target_model LIKE '{l}' ESCAPE '\\' OR channel_name LIKE '{l}' ESCAPE '\\' OR target_channel_key LIKE '{l}' ESCAPE '\\' OR api_key_name LIKE '{l}' ESCAPE '\\' OR client_ip LIKE '{l}' ESCAPE '\\' OR client_type LIKE '{l}' ESCAPE '\\' OR error LIKE '{l}' ESCAPE '\\')"
        ));
    }
    if clauses.is_empty() {
        " WHERE 1=1".to_string()
    } else {
        format!(" WHERE {}", clauses.join(" AND "))
    }
}

fn sql_escape(s: &str) -> String {
    s.replace('\'', "''")
}

fn sql_escape_time(unix: i64) -> String {
    let dt = Utc.timestamp_opt(unix, 0).single().unwrap_or_else(Utc::now);
    format_db_time(dt.fixed_offset()).replace('\'', "''")
}

const LOG_COLUMNS_NO_BODY: &str = "id, request_id, status, started_at, duration, first_token_duration, stream_duration, response_duration, model, client_reasoning_effort, reasoning_effort, protocol, group_id, api_key_id, api_key_name, prompt_tokens, completion_tokens, cached_tokens, write_cached_tokens, cost, output_chars, round, channel_id, channel_name, key_name, target_channel_key, target_model, target_protocol, cleared, error, client_ip, client_type, user_agent";

fn normalize_paging(page: i64, page_size: i64) -> (i64, i64) {
    let page = if page < 1 { 1 } else { page };
    let mut page_size = if page_size <= 0 {
        DEFAULT_LOG_PAGE_SIZE
    } else {
        page_size
    };
    if page_size > MAX_LOG_PAGE_SIZE {
        page_size = MAX_LOG_PAGE_SIZE;
    }
    (page, page_size)
}

fn row_to_request_log(row: &sqlx::sqlite::SqliteRow, with_body: bool) -> RequestLog {
    let get_str = |col: &str| row.try_get::<Option<String>, _>(col).ok().flatten().unwrap_or_default();
    let get_i = |col: &str| row.try_get::<i64, _>(col).unwrap_or(0);
    let get_f = |col: &str| row.try_get::<f64, _>(col).unwrap_or(0.0);
    let started_raw = get_str("started_at");
    RequestLog {
        id: get_i("id") as u64,
        request_id: get_i("request_id") as u64,
        status: get_str("status"),
        started_at: parse_db_time(&started_raw),
        duration: get_i("duration"),
        first_token_duration: get_i("first_token_duration"),
        stream_duration: get_i("stream_duration"),
        response_duration: get_i("response_duration"),
        model: get_str("model"),
        client_reasoning_effort: get_str("client_reasoning_effort"),
        reasoning_effort: get_str("reasoning_effort"),
        protocol: get_i("protocol") as i32,
        group_id: get_i("group_id") as i32,
        api_key_id: get_i("api_key_id") as i32,
        api_key_name: get_str("api_key_name"),
        prompt_tokens: get_i("prompt_tokens"),
        completion_tokens: get_i("completion_tokens"),
        cached_tokens: get_i("cached_tokens"),
        write_cached_tokens: get_i("write_cached_tokens"),
        cost: get_f("cost"),
        output_chars: get_i("output_chars") as i32,
        round: get_i("round") as i32,
        channel_id: get_i("channel_id") as i32,
        channel_name: get_str("channel_name"),
        key_name: get_str("key_name"),
        target_channel_key: get_str("target_channel_key"),
        target_model: get_str("target_model"),
        target_protocol: get_i("target_protocol") as i32,
        client_ip: get_str("client_ip"),
        client_type: get_str("client_type"),
        user_agent: get_str("user_agent"),
        cleared: get_i("cleared") != 0,
        error: get_str("error"),
        request_body: if with_body { Some(get_str("request_body")) } else { None },
        response_body: if with_body { Some(get_str("response_body")) } else { None },
        effective_request_body: if with_body { Some(get_str("effective_request_body")) } else { None },
        effective_request_headers: if with_body { Some(get_str("effective_request_headers")) } else { None },
        effective_request_url: if with_body { get_str("effective_request_url") } else { String::new() },
        upstream_response_body: if with_body { Some(get_str("upstream_response_body")) } else { None },
    }
}

pub async fn list(state: &AppState, filter: &LogQuery) -> Result<LogListResult, String> {
    let (page, page_size) = normalize_paging(filter.page, filter.page_size);
    let where_sql = filter_query(state, filter, false);
    let total: i64 = sqlx::query_scalar(&format!("SELECT COUNT(*) FROM request_logs{where_sql}"))
        .fetch_one(&state.db)
        .await
        .map_err(|e| format!("count request logs: {e}"))?;
    let mut items: Vec<RequestLog> = Vec::new();
    if total > 0 {
        let offset = (page - 1) * page_size;
        let sql = format!(
            "SELECT {LOG_COLUMNS_NO_BODY} FROM request_logs{where_sql} ORDER BY started_at DESC, id DESC LIMIT {page_size} OFFSET {offset}"
        );
        let rows = sqlx::query(&sql)
            .fetch_all(&state.db)
            .await
            .map_err(|e| format!("list request logs: {e}"))?;
        for row in &rows {
            items.push(row_to_request_log(row, false));
        }
    }
    Ok(LogListResult {
        items,
        total,
        page,
        page_size,
    })
}

#[derive(Debug, Clone, Serialize)]
pub struct RequestLogDetail {
    #[serde(flatten)]
    pub log: RequestLog,
    pub request_body: String,
    pub response_body: String,
    pub effective_request_body: String,
    pub effective_request_headers: String,
    pub effective_request_url: String,
    pub upstream_response_body: String,
}

pub async fn detail(state: &AppState, id: u64) -> Result<Option<RequestLogDetail>, String> {
    let sql = format!("SELECT {LOG_COLUMNS_NO_BODY}, request_body, response_body, effective_request_body, effective_request_headers, effective_request_url, upstream_response_body FROM request_logs WHERE id = ?");
    let row = sqlx::query(&sql)
        .bind(id as i64)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    let Some(row) = row else {
        return Ok(None);
    };
    let log = row_to_request_log(&row, true);
    Ok(Some(RequestLogDetail {
        request_body: log.request_body.clone().unwrap_or_default(),
        response_body: log.response_body.clone().unwrap_or_default(),
        effective_request_body: log.effective_request_body.clone().unwrap_or_default(),
        effective_request_headers: log.effective_request_headers.clone().unwrap_or_default(),
        effective_request_url: log.effective_request_url.clone(),
        upstream_response_body: log.upstream_response_body.clone().unwrap_or_default(),
        log,
    }))
}

pub async fn response_body(state: &AppState, id: u64) -> Result<Option<String>, String> {
    let row = sqlx::query("SELECT response_body FROM request_logs WHERE id = ?")
        .bind(id as i64)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(row.map(|r| r.try_get::<Option<String>, _>("response_body").ok().flatten().unwrap_or_default()))
}

pub async fn bodies(state: &AppState, request_id: u64) -> (String, String) {
    let row = sqlx::query("SELECT request_body, response_body FROM request_logs WHERE request_id = ? ORDER BY id DESC LIMIT 1")
        .bind(request_id as i64)
        .fetch_optional(&state.db)
        .await
        .ok()
        .flatten();
    match row {
        Some(r) => (
            r.try_get::<Option<String>, _>("request_body").ok().flatten().unwrap_or_default(),
            r.try_get::<Option<String>, _>("response_body").ok().flatten().unwrap_or_default(),
        ),
        None => (String::new(), String::new()),
    }
}

#[derive(Default)]
struct BucketAcc {
    requests: i64,
    success: i64,
    failed: i64,
    input: i64,
    cached: i64,
    output: i64,
    cost: f64,
    wait_time_ns: i64,
}

impl BucketAcc {
    fn add(&mut self, status: &str, input: i64, cached: i64, output: i64, cost: f64, duration: i64) {
        self.requests += 1;
        match status {
            "success" => self.success += 1,
            "failed" => self.failed += 1,
            _ => {}
        }
        self.input += input;
        self.cached += cached;
        self.output += output;
        self.cost += cost;
        self.wait_time_ns += duration;
    }

    fn into_bucket(self, name: String) -> LogBucket {
        LogBucket {
            name,
            requests: self.requests,
            success: self.success,
            failed: self.failed,
            input: self.input,
            cached: self.cached,
            output: self.output,
            cost: self.cost,
            wait_time: self.wait_time_ns / 1_000_000,
        }
    }
}

/// Summarize filtered logs in a single table pass. The previous implementation
/// ran seven separate aggregate queries (main stats, two edge queries, model /
/// channel / day groupings), each re-reading the body-heavy table; under pool
/// pressure a monitor refresh could take seconds to minutes.
pub async fn summary(state: &AppState, filter: &LogQuery) -> Result<LogSummary, String> {
    let where_sql = filter_query(state, filter, true);
    let summary_sql = format!(
        "SELECT status, target_model, channel_name, started_at, \
         COALESCE(prompt_tokens, 0) AS prompt_tokens, \
         COALESCE(cached_tokens, 0) AS cached_tokens, \
         COALESCE(completion_tokens, 0) AS completion_tokens, \
         COALESCE(cost, 0) AS cost, \
         COALESCE(duration, 0) AS duration, \
         COALESCE(first_token_duration, 0) AS first_token_duration \
         FROM request_logs{where_sql}"
    );
    let mut rows = sqlx::query(&summary_sql).fetch(&state.db);

    let mut summary = LogSummary::default();
    let mut model_acc: HashMap<Option<String>, BucketAcc> = HashMap::new();
    let mut channel_acc: HashMap<Option<String>, BucketAcc> = HashMap::new();
    let mut day_acc: HashMap<String, BucketAcc> = HashMap::new();
    let mut distinct_channels: HashSet<String> = HashSet::new();
    let mut distinct_models: HashSet<String> = HashSet::new();
    let mut wait_time_ns: i64 = 0;
    let mut first_token_ns: i64 = 0;
    let mut first_token_hits: i64 = 0;
    let mut first_started_at: Option<i64> = None;
    let mut last_started_at: Option<i64> = None;

    while let Some(row) = rows
        .try_next()
        .await
        .map_err(|e| format!("summarize request logs: {e}"))?
    {
        let status: String = row
            .try_get::<Option<String>, _>("status")
            .ok()
            .flatten()
            .unwrap_or_default();
        let target_model: Option<String> = row.try_get("target_model").ok().flatten();
        let channel_name: Option<String> = row.try_get("channel_name").ok().flatten();
        let started_raw: Option<String> = row.try_get("started_at").ok().flatten();
        let input: i64 = row.try_get("prompt_tokens").unwrap_or(0);
        let cached: i64 = row.try_get("cached_tokens").unwrap_or(0);
        let output: i64 = row.try_get("completion_tokens").unwrap_or(0);
        let cost: f64 = row.try_get("cost").unwrap_or(0.0);
        let duration: i64 = row.try_get("duration").unwrap_or(0);
        let first_token: i64 = row.try_get("first_token_duration").unwrap_or(0);

        summary.requests += 1;
        match status.as_str() {
            "success" => summary.success += 1,
            "failed" => summary.failed += 1,
            "canceled" => summary.canceled += 1,
            _ => {}
        }
        summary.input_token += input;
        summary.cached_token += cached;
        summary.output_token += output;
        summary.cost += cost;
        wait_time_ns += duration;
        first_token_ns += first_token;
        if first_token > 0 {
            first_token_hits += 1;
        }
        if let Some(name) = &target_model {
            distinct_models.insert(name.clone());
        }
        if let Some(name) = &channel_name {
            distinct_channels.insert(name.clone());
        }
        model_acc
            .entry(target_model)
            .or_default()
            .add(&status, input, cached, output, cost, duration);
        channel_acc
            .entry(channel_name)
            .or_default()
            .add(&status, input, cached, output, cost, duration);
        if let Some(raw) = started_raw {
            if let Some(dt) = parse_db_time(&raw) {
                let ts = dt.timestamp();
                first_started_at = Some(first_started_at.map_or(ts, |v| v.min(ts)));
                last_started_at = Some(last_started_at.map_or(ts, |v| v.max(ts)));
                let date = dt.format("%Y%m%d").to_string();
                day_acc
                    .entry(date)
                    .or_default()
                    .add(&status, input, cached, output, cost, duration);
            }
        }
    }

    summary.wait_time = wait_time_ns / 1_000_000;
    summary.channel_count = distinct_channels.len() as i64;
    summary.model_count = distinct_models.len() as i64;
    summary.first_started_at = first_started_at.unwrap_or(0);
    summary.last_started_at = last_started_at.unwrap_or(0);
    if summary.requests > 0 {
        summary.avg_wait_time = wait_time_ns / summary.requests / 1_000_000;
    }
    if first_token_hits > 0 {
        summary.first_token_time = first_token_ns / first_token_hits / 1_000_000;
    }
    if summary.requests == 0 {
        return Ok(summary);
    }

    let sort_buckets = |acc: HashMap<Option<String>, BucketAcc>| -> Vec<LogBucket> {
        let mut items: Vec<(Option<String>, BucketAcc)> = acc.into_iter().collect();
        items.sort_by(|a, b| {
            b.1.requests
                .cmp(&a.1.requests)
                .then_with(|| a.0.as_deref().unwrap_or("").cmp(b.0.as_deref().unwrap_or("")))
        });
        items
            .into_iter()
            .take(10)
            .map(|(name, acc)| acc.into_bucket(name.unwrap_or_default()))
            .collect()
    };
    summary.by_model = sort_buckets(model_acc);
    summary.by_channel = sort_buckets(channel_acc);

    let mut days: Vec<(String, BucketAcc)> = day_acc.into_iter().collect();
    days.sort_by(|a, b| a.0.cmp(&b.0));
    summary.by_day = days
        .into_iter()
        .take(400)
        .map(|(date, acc)| LogDayPoint {
            date,
            requests: acc.requests,
            success: acc.success,
            failed: acc.failed,
            input: acc.input,
            output: acc.output,
            cost: acc.cost,
            wait_time: acc.wait_time_ns / 1_000_000,
        })
        .collect();
    Ok(summary)
}

pub fn retention_days(state: &AppState) -> i64 {
    match state.setting_get_int(settings::KEY_LOG_RETENTION_DAYS) {
        Ok(days) if days >= 0 => days,
        _ => DEFAULT_LOG_RETENTION_DAYS,
    }
}

pub async fn stats(state: &AppState) -> Result<LogStats, String> {
    let row = sqlx::query(
        "SELECT COUNT(*) AS total, MIN(started_at) AS oldest, MAX(started_at) AS newest \
         FROM request_logs WHERE cleared = 0",
    )
    .fetch_one(&state.db)
    .await
    .map_err(|e| format!("count request logs: {e}"))?;
    let total: i64 = row.try_get("total").unwrap_or(0);
    let mut out = LogStats {
        total,
        oldest_at: 0,
        newest_at: 0,
        retention: retention_days(state),
    };
    if total == 0 {
        return Ok(out);
    }
    let oldest: Option<String> = row.try_get("oldest").ok().flatten();
    let newest: Option<String> = row.try_get("newest").ok().flatten();
    out.oldest_at = oldest
        .and_then(|raw| parse_db_time(&raw))
        .map(|dt| dt.timestamp())
        .unwrap_or(0);
    out.newest_at = newest
        .and_then(|raw| parse_db_time(&raw))
        .map(|dt| dt.timestamp())
        .unwrap_or(0);
    Ok(out)
}

pub async fn clear(state: &AppState) -> Result<i64, String> {
    let result = sqlx::query(
        "UPDATE request_logs SET cleared = 1, request_body = '', response_body = '', effective_request_body = '', effective_request_headers = '', effective_request_url = '', upstream_response_body = '' WHERE cleared = 0",
    )
    .execute(&state.db)
    .await
    .map_err(|e| format!("clear request logs: {e}"))?;
    Ok(result.rows_affected() as i64)
}

fn local_midnight_minus_days(days: i64) -> DateTime<FixedOffset> {
    let now = Local::now();
    let date: NaiveDate = now.date_naive() - chrono::Duration::days(days);
    let naive = date.and_hms_opt(0, 0, 0).unwrap_or(now.naive_local());
    Local
        .from_local_datetime(&naive)
        .single()
        .map(|d| d.fixed_offset())
        .unwrap_or_else(|| now.fixed_offset())
}

pub async fn delete_before(state: &AppState, before: DateTime<FixedOffset>) -> Result<i64, String> {
    let res = sqlx::query("DELETE FROM request_logs WHERE started_at < ?")
        .bind(format_db_time(before))
        .execute(&state.db)
        .await
        .map_err(|e| format!("delete request logs before {}: {e}", before.to_rfc3339()))?;
    Ok(res.rows_affected() as i64)
}

pub async fn cleanup(state: &AppState) -> Result<(i64, i64), String> {
    let days = retention_days(state);
    if days <= 0 {
        return Ok((0, 0));
    }
    let cutoff = local_midnight_minus_days(days);
    let deleted = delete_before(state, cutoff).await?;
    Ok((deleted, days))
}

pub async fn cleanup_task(state: &AppState) -> Result<(), String> {
    let (deleted, days) = cleanup(state).await?;
    if days > 0 && deleted > 0 {
        tracing::info!("request log cleanup removed {deleted} entries");
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn compacts_and_truncates_bodies() {
        assert_eq!(compact_log_body(""), "");
        assert_eq!(compact_log_body("hello"), "hello");
        assert_eq!(compact_log_body("a\0b"), "<binary body omitted: 3 bytes>");
        assert_eq!(compact_log_body(&"x".repeat(BODY_LIMIT + 10)).len(), BODY_LIMIT + "\n...(truncated)".len());
        assert!(compact_log_body(&"x".repeat(BODY_LIMIT + 10)).ends_with("\n...(truncated)"));
        assert_eq!(truncate_log_url("short"), "short");
        let long = "https://example.com/".to_string() + &"a".repeat(3000);
        let out = truncate_log_url(&long);
        assert_eq!(out.len(), URL_LIMIT);
        assert!(out.ends_with("...(truncated)"));
    }

    #[test]
    fn escapes_like_wildcards() {
        assert_eq!(escape_like("50%_a\\b"), "50\\%\\_a\\\\b");
    }

    #[test]
    fn normalizes_paging() {
        assert_eq!(normalize_paging(0, 0), (1, 30));
        assert_eq!(normalize_paging(2, 500), (2, 200));
        assert_eq!(normalize_paging(-5, 10), (1, 10));
    }

    async fn setup_state() -> Arc<AppState> {
        let db = crate::db::memory_db().await;
        crate::state::AppState::init(db, crate::config::Config::default())
            .await
            .unwrap()
    }

    #[allow(clippy::too_many_arguments)]
    async fn insert_log(
        db: &sqlx::SqlitePool,
        started_at: &str,
        status: &str,
        target_model: &str,
        channel_id: i32,
        channel_name: &str,
        cleared: i64,
        prompt_tokens: i64,
        cached_tokens: i64,
        completion_tokens: i64,
        cost: f64,
        duration: i64,
        first_token_duration: i64,
    ) {
        sqlx::query(
            "INSERT INTO request_logs(request_id, status, started_at, model, group_id, api_key_id, api_key_name, prompt_tokens, completion_tokens, cached_tokens, cost, duration, first_token_duration, channel_id, channel_name, target_model, cleared, error) \
             VALUES (1, ?, ?, 'g', 1, 1, 'key', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')",
        )
        .bind(status)
        .bind(started_at)
        .bind(prompt_tokens)
        .bind(completion_tokens)
        .bind(cached_tokens)
        .bind(cost)
        .bind(duration)
        .bind(first_token_duration)
        .bind(channel_id)
        .bind(channel_name)
        .bind(target_model)
        .bind(cleared)
        .execute(db)
        .await
        .unwrap();
    }

    #[tokio::test]
    async fn list_and_stats_exclude_cleared_and_use_active_index() {
        let state = setup_state().await;
        insert_log(
            &state.db,
            "2026-12-22 10:00:00.000000000+08:00",
            "success",
            "m1",
            1,
            "c1",
            0,
            100,
            10,
            20,
            0.5,
            1_000_000_000,
            200_000_000,
        )
        .await;
        insert_log(
            &state.db,
            "2026-12-23 11:00:00.000000000+08:00",
            "failed",
            "m2",
            1,
            "c1",
            0,
            50,
            0,
            0,
            0.0,
            2_000_000_000,
            0,
        )
        .await;
        insert_log(
            &state.db,
            "2026-12-23 12:00:00.000000000+08:00",
            "canceled",
            "m1",
            2,
            "c2",
            1,
            0,
            0,
            0,
            0.0,
            0,
            0,
        )
        .await;

        let page = list(&state, &LogQuery::default()).await.unwrap();
        assert_eq!(page.total, 2);
        assert_eq!(page.items.len(), 2);
        assert_eq!(page.items[0].target_model, "m2");
        assert_eq!(page.items[1].target_model, "m1");

        let filtered = list(
            &state,
            &LogQuery {
                model: "g".into(),
                channel_ids: vec![1],
                ..Default::default()
            },
        )
        .await
        .unwrap();
        assert_eq!(filtered.total, 2);

        let stats = stats(&state).await.unwrap();
        assert_eq!(stats.total, 2);
        assert_eq!(
            stats.oldest_at,
            parse_db_time("2026-12-22 10:00:00.000000000+08:00")
                .unwrap()
                .timestamp()
        );
        assert_eq!(
            stats.newest_at,
            parse_db_time("2026-12-23 11:00:00.000000000+08:00")
                .unwrap()
                .timestamp()
        );

        let plan_rows = sqlx::query(
            "EXPLAIN QUERY PLAN SELECT id FROM request_logs WHERE cleared = 0 ORDER BY started_at DESC, id DESC LIMIT 20",
        )
        .fetch_all(&state.db)
        .await
        .unwrap();
        let details: Vec<String> = plan_rows
            .iter()
            .map(|row| row.try_get::<String, _>("detail").unwrap_or_default())
            .collect();
        assert!(
            details
                .iter()
                .any(|detail| detail.contains("idx_request_log_active_started_at_id")),
            "expected active partial index in query plan, got {details:?}"
        );
    }

    #[tokio::test]
    async fn summary_aggregates_single_pass_including_cleared() {
        let state = setup_state().await;
        insert_log(
            &state.db,
            "2026-12-22 10:00:00.000000000+08:00",
            "success",
            "m1",
            1,
            "c1",
            0,
            100,
            10,
            20,
            0.5,
            1_000_000_000,
            200_000_000,
        )
        .await;
        insert_log(
            &state.db,
            "2026-12-23 11:00:00.000000000+08:00",
            "failed",
            "m2",
            1,
            "c1",
            0,
            50,
            0,
            0,
            0.0,
            2_000_000_000,
            0,
        )
        .await;
        insert_log(
            &state.db,
            "2026-12-23 12:00:00.000000000+08:00",
            "canceled",
            "m1",
            2,
            "c2",
            1,
            0,
            0,
            0,
            0.0,
            0,
            0,
        )
        .await;

        let all = summary(&state, &LogQuery::default()).await.unwrap();
        assert_eq!(all.requests, 3);
        assert_eq!(all.success, 1);
        assert_eq!(all.failed, 1);
        assert_eq!(all.canceled, 1);
        assert_eq!(all.input_token, 150);
        assert_eq!(all.cached_token, 10);
        assert_eq!(all.output_token, 20);
        assert!((all.cost - 0.5).abs() < 1e-9);
        assert_eq!(all.wait_time, 3000);
        assert_eq!(all.avg_wait_time, 1000);
        assert_eq!(all.first_token_time, 200);
        assert_eq!(all.channel_count, 2);
        assert_eq!(all.model_count, 2);
        assert_eq!(
            all.first_started_at,
            parse_db_time("2026-12-22 10:00:00.000000000+08:00")
                .unwrap()
                .timestamp()
        );
        assert_eq!(
            all.last_started_at,
            parse_db_time("2026-12-23 12:00:00.000000000+08:00")
                .unwrap()
                .timestamp()
        );
        assert_eq!(all.by_model.len(), 2);
        assert_eq!(all.by_model[0].name, "m1");
        assert_eq!(all.by_model[0].requests, 2);
        assert_eq!(all.by_model[1].name, "m2");
        assert_eq!(all.by_channel.len(), 2);
        assert_eq!(all.by_channel[0].name, "c1");
        assert_eq!(all.by_channel[0].requests, 2);
        assert_eq!(all.by_day.len(), 2);
        assert_eq!(all.by_day[0].date, "20261222");
        assert_eq!(all.by_day[0].requests, 1);
        assert_eq!(all.by_day[1].date, "20261223");
        assert_eq!(all.by_day[1].requests, 2);

        let filtered = summary(
            &state,
            &LogQuery {
                status: "failed".into(),
                ..Default::default()
            },
        )
        .await
        .unwrap();
        assert_eq!(filtered.requests, 1);
        assert_eq!(filtered.failed, 1);
        assert_eq!(filtered.by_model.len(), 1);
        assert_eq!(filtered.by_model[0].name, "m2");
        assert_eq!(filtered.channel_count, 1);
    }
}
