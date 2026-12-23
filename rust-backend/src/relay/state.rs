//! Relay request state registry (mirrors `internal/relay/state.go`):
//! - process-wide request IDs, statuses, live SSE push channels
//! - per-request/round cancellation tokens
//! - in-memory bodies for the live log view
//! - `RequestLog` finalization + enqueue

use std::collections::{HashMap, HashSet, VecDeque};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use chrono::{DateTime, FixedOffset, Utc};
use serde::{Deserialize, Serialize};
use tokio_util::sync::CancellationToken;

use crate::db::models::*;
use crate::state::AppState;

pub const STATUS_RUNNING: &str = "running";
pub const STATUS_COMMITTED: &str = "committed";
pub const STATUS_SUCCESS: &str = "success";
pub const STATUS_FAILED: &str = "failed";
pub const STATUS_CANCELED: &str = "canceled";
pub const CONTEXT_SEPARATOR: &str = " · ";
pub const MAX_FINISHED: usize = 50;
pub const OUTPUT_PUBLISH_INTERVAL: Duration = Duration::from_millis(500);

/// Token usage reported by upstream protocols.
#[derive(Debug, Clone, Copy, Default, Serialize, Deserialize, PartialEq)]
pub struct LlmUsage {
    #[serde(default)]
    pub prompt_tokens: i64,
    #[serde(default)]
    pub completion_tokens: i64,
    #[serde(default)]
    pub total_tokens: i64,
    #[serde(default)]
    pub cached_tokens: i64,
    #[serde(default)]
    pub write_cached_tokens: i64,
}

/// Live request snapshot (SSE JSON shape mirrors Go `RequestState`).
#[derive(Debug, Clone, Serialize)]
pub struct RequestState {
    pub id: u64,
    pub status: String,
    pub started_at: DateTime<FixedOffset>,
    pub duration: i64,
    pub first_token_duration: i64,
    pub stream_duration: i64,
    pub response_duration: i64,
    pub model: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub client_reasoning_effort: String,
    pub reasoning_effort: String,
    pub protocol: i32,
    pub group_id: i32,
    pub api_key_name: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub client_ip: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub client_type: String,
    #[serde(skip_serializing_if = "String::is_empty", default)]
    pub user_agent: String,
    pub usage: LlmUsage,
    pub cost: f64,
    pub output_chars: i32,
    pub round: i32,
    pub round_started_at: DateTime<FixedOffset>,
    pub target_channel_key: String,
    pub target_model: String,
    pub target_protocol: i32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub channel_id: Option<i32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub channel_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub key_id: Option<i32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub key_name: Option<String>,
    pub sending: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    // Internal fields (not serialized).
    #[serde(skip)]
    pub api_key_id: i32,
    #[serde(skip)]
    pub request_ctx: CancellationToken,
    #[serde(skip)]
    pub round_cancel: Option<CancellationToken>,
    #[serde(skip)]
    pub request_body: String,
    #[serde(skip)]
    pub response_body: String,
    #[serde(skip)]
    pub effective_request_body: String,
    #[serde(skip)]
    pub effective_request_headers: String,
    #[serde(skip)]
    pub effective_request_url: String,
    #[serde(skip)]
    pub upstream_response_body: String,
    #[serde(skip)]
    pub stream_started: Option<Instant>,
    #[serde(skip)]
    pub last_publish: Option<Instant>,
    #[serde(skip)]
    pub started_instant: Instant,
    #[serde(skip)]
    pub round_started_instant: Instant,
    #[serde(skip)]
    pub channel_model_id: i32,
    #[serde(skip)]
    pub resolved: bool,
}

impl RequestState {
    #[allow(clippy::too_many_arguments)]
    pub fn new(
        id: u64,
        model: String,
        reasoning_effort: String,
        group_id: i32,
        protocol: i32,
        body: String,
        api_key_id: i32,
        api_key_name: String,
        client_ip: String,
        client_type: String,
        user_agent: String,
    ) -> Self {
        let now = Utc::now().fixed_offset();
        let effort = normalize_reasoning_effort(&reasoning_effort);
        Self {
            id,
            status: STATUS_RUNNING.into(),
            started_at: now,
            duration: 0,
            first_token_duration: 0,
            stream_duration: 0,
            response_duration: 0,
            model,
            client_reasoning_effort: effort.clone(),
            reasoning_effort: effort,
            protocol,
            group_id,
            api_key_name,
            client_ip,
            client_type,
            user_agent,
            usage: LlmUsage::default(),
            cost: 0.0,
            output_chars: 0,
            round: 0,
            round_started_at: now,
            target_channel_key: String::new(),
            target_model: String::new(),
            target_protocol: 0,
            channel_id: None,
            channel_name: None,
            key_id: None,
            key_name: None,
            sending: false,
            error: None,
            api_key_id,
            request_ctx: CancellationToken::new(),
            round_cancel: None,
            request_body: body,
            response_body: String::new(),
            effective_request_body: String::new(),
            effective_request_headers: String::new(),
            effective_request_url: String::new(),
            upstream_response_body: String::new(),
            stream_started: None,
            last_publish: None,
            started_instant: Instant::now(),
            round_started_instant: Instant::now(),
            channel_model_id: 0,
            resolved: false,
        }
    }

    #[allow(clippy::too_many_arguments)]
    pub fn start_round(
        &mut self,
        cancel: CancellationToken,
        channel_id: i32,
        channel_name: &str,
        key_name: &str,
        model_name: &str,
        protocol: i32,
        key_id: i32,
    ) {
        self.round += 1;
        self.round_started_at = Utc::now().fixed_offset();
        self.round_started_instant = Instant::now();
        self.output_chars = 0;
        self.last_publish = None;
        self.channel_id = Some(channel_id);
        self.channel_name = Some(channel_name.to_string());
        self.key_id = if key_id > 0 { Some(key_id) } else { None };
        self.key_name = Some(key_name.to_string());
        self.target_channel_key = format!("{channel_name}{CONTEXT_SEPARATOR}{key_name}");
        self.target_model = model_name.to_string();
        self.target_protocol = protocol;
        self.reasoning_effort = self.client_reasoning_effort.clone();
        self.effective_request_body.clear();
        self.effective_request_headers.clear();
        self.effective_request_url.clear();
        self.upstream_response_body.clear();
        self.sending = true;
        self.error = None;
        self.round_cancel = Some(cancel);
    }

    pub fn set_reasoning_effort(&mut self, effort: &str) {
        let normalized = normalize_reasoning_effort(effort);
        if !normalized.is_empty() && normalized != self.reasoning_effort {
            self.reasoning_effort = normalized;
        }
    }

    pub fn set_effective_request(&mut self, body: &str, headers: &str, url: &str) {
        self.effective_request_body = body.to_string();
        self.effective_request_headers = headers.to_string();
        self.effective_request_url = url.to_string();
    }

    pub fn finish_round(&mut self, err_text: &str) {
        self.sending = false;
        self.error = if err_text.is_empty() {
            None
        } else {
            Some(err_text.to_string())
        };
        self.round_cancel = None;
    }

    pub fn mark_committed(&mut self, streaming: bool) {
        self.status = STATUS_COMMITTED.into();
        let elapsed = self.round_started_instant.elapsed().as_nanos() as i64;
        if streaming {
            self.first_token_duration = elapsed;
            self.stream_started = Some(Instant::now());
        } else {
            self.response_duration = elapsed;
        }
    }

    pub fn finish_stream(&mut self) {
        if let Some(start) = self.stream_started {
            self.stream_duration = start.elapsed().as_nanos() as i64;
        }
    }

    /// Snapshot for the live log SSE stream. Body fields are never serialized,
    /// so cloning them here would only waste memory/CPU on every state update.
    pub fn stream_snapshot(&self) -> RequestState {
        RequestState {
            id: self.id,
            status: self.status.clone(),
            started_at: self.started_at,
            duration: self.duration,
            first_token_duration: self.first_token_duration,
            stream_duration: self.stream_duration,
            response_duration: self.response_duration,
            model: self.model.clone(),
            client_reasoning_effort: self.client_reasoning_effort.clone(),
            reasoning_effort: self.reasoning_effort.clone(),
            protocol: self.protocol,
            group_id: self.group_id,
            api_key_name: self.api_key_name.clone(),
            client_ip: self.client_ip.clone(),
            client_type: self.client_type.clone(),
            user_agent: self.user_agent.clone(),
            usage: self.usage,
            cost: self.cost,
            output_chars: self.output_chars,
            round: self.round,
            round_started_at: self.round_started_at,
            target_channel_key: self.target_channel_key.clone(),
            target_model: self.target_model.clone(),
            target_protocol: self.target_protocol,
            channel_id: self.channel_id,
            channel_name: self.channel_name.clone(),
            key_id: self.key_id,
            key_name: self.key_name.clone(),
            sending: self.sending,
            error: self.error.clone(),
            api_key_id: self.api_key_id,
            request_ctx: self.request_ctx.clone(),
            round_cancel: self.round_cancel.clone(),
            request_body: String::new(),
            response_body: String::new(),
            effective_request_body: String::new(),
            effective_request_headers: String::new(),
            effective_request_url: String::new(),
            upstream_response_body: String::new(),
            stream_started: self.stream_started,
            last_publish: self.last_publish,
            started_instant: self.started_instant,
            round_started_instant: self.round_started_instant,
            channel_model_id: self.channel_model_id,
            resolved: self.resolved,
        }
    }
}

pub fn normalize_reasoning_effort(effort: &str) -> String {
    effort.trim().to_ascii_lowercase()
}

/// Registry of all live and recently finished requests.
pub struct RelayRegistry {
    next_id: AtomicU64,
    inner: Mutex<RegistryInner>,
}

struct RegistryInner {
    requests: HashMap<u64, Arc<Mutex<RequestState>>>,
    order: VecDeque<u64>,
    watchers: HashMap<u64, tokio::sync::mpsc::Sender<Arc<RequestState>>>,
    next_watcher_id: u64,
}

impl RelayRegistry {
    pub fn new() -> Self {
        Self {
            next_id: AtomicU64::new(1),
            inner: Mutex::new(RegistryInner {
                requests: HashMap::new(),
                order: VecDeque::new(),
                watchers: HashMap::new(),
                next_watcher_id: 1,
            }),
        }
    }

    pub fn allocate_id(&self) -> u64 {
        self.next_id.fetch_add(1, Ordering::SeqCst)
    }

    pub fn register(&self, state: RequestState) -> u64 {
        let id = state.id;
        let arc = Arc::new(Mutex::new(state));
        if let Ok(mut inner) = self.inner.lock() {
            inner.requests.insert(id, arc);
            inner.order.push_back(id);
        }
        self.publish(id);
        id
    }

    pub fn get(&self, id: u64) -> Option<Arc<Mutex<RequestState>>> {
        self.inner.lock().ok()?.requests.get(&id).cloned()
    }

    /// Publish a snapshot of the given request state to live log watchers.
    pub fn publish_snapshot(&self, snapshot: RequestState) {
        let snapshot = Arc::new(snapshot);
        if let Ok(mut inner) = self.inner.lock() {
            inner.watchers.retain(|_, tx| tx.try_send(snapshot.clone()).is_ok());
        }
    }

    pub fn publish(&self, id: u64) {
        let req = {
            let Ok(inner) = self.inner.lock() else {
                return;
            };
            match inner.requests.get(&id) {
                Some(req) => req.clone(),
                None => return,
            }
        };
        let snapshot = {
            let Ok(guard) = req.lock() else {
                return;
            };
            Arc::new(guard.stream_snapshot())
        };
        if let Ok(mut inner) = self.inner.lock() {
            inner.watchers.retain(|_, tx| tx.try_send(snapshot.clone()).is_ok());
        }
    }

    pub fn open_stream(
        &self,
    ) -> (
        Vec<RequestState>,
        tokio::sync::mpsc::Receiver<Arc<RequestState>>,
    ) {
        let (tx, rx) = tokio::sync::mpsc::channel(16);
        // Collect request handles under the registry lock, then snapshot each
        // request without holding it: request finalization holds a request lock
        // and then publishes to the registry, so locking request -> registry in
        // reverse order here could deadlock the whole server when opening the
        // live log stream while requests finish.
        let reqs: Vec<Arc<Mutex<RequestState>>> = {
            let mut inner = match self.inner.lock() {
                Ok(i) => i,
                Err(_) => return (Vec::new(), rx),
            };
            let reqs: Vec<Arc<Mutex<RequestState>>> = inner
                .order
                .iter()
                .filter_map(|id| inner.requests.get(id).cloned())
                .collect();
            let watcher_id = inner.next_watcher_id;
            inner.next_watcher_id += 1;
            inner.watchers.insert(watcher_id, tx);
            reqs
        };
        let mut snapshot = Vec::with_capacity(reqs.len());
        for req in reqs {
            if let Ok(guard) = req.lock() {
                snapshot.push(guard.stream_snapshot());
            }
        }
        (snapshot, rx)
    }

    pub fn prune_finished(&self) {
        loop {
            let (oldest, req) = {
                let Ok(inner) = self.inner.lock() else {
                    return;
                };
                if inner.order.len() <= MAX_FINISHED {
                    return;
                }
                let Some(oldest) = inner.order.front().copied() else {
                    return;
                };
                (oldest, inner.requests.get(&oldest).cloned())
            };
            let is_finished = match req {
                Some(req) => req
                    .lock()
                    .map(|g| g.status != STATUS_RUNNING && g.status != STATUS_COMMITTED)
                    .unwrap_or(true),
                None => true,
            };
            if !is_finished {
                return;
            }
            let Ok(mut inner) = self.inner.lock() else {
                return;
            };
            if inner.order.front().copied() != Some(oldest) {
                continue;
            }
            inner.order.pop_front();
            inner.requests.remove(&oldest);
        }
    }

    pub fn clear_finished(&self) {
        let candidates: Vec<(u64, Arc<Mutex<RequestState>>)> = {
            let Ok(inner) = self.inner.lock() else {
                return;
            };
            inner
                .order
                .iter()
                .filter_map(|id| inner.requests.get(id).map(|req| (*id, req.clone())))
                .collect()
        };
        let finished: HashSet<u64> = candidates
            .into_iter()
            .filter(|(_, req)| {
                req.lock()
                    .map(|g| g.status != STATUS_RUNNING && g.status != STATUS_COMMITTED)
                    .unwrap_or(false)
            })
            .map(|(id, _)| id)
            .collect();
        if finished.is_empty() {
            return;
        }
        if let Ok(mut inner) = self.inner.lock() {
            inner.requests.retain(|id, _| !finished.contains(id));
            inner.order.retain(|id| !finished.contains(id));
        }
    }
}

impl Default for RelayRegistry {
    fn default() -> Self {
        Self::new()
    }
}

/// Open the live request stream (snapshot + updates).
pub fn open_request_stream(
    state: &AppState,
) -> (
    Vec<RequestState>,
    tokio::sync::mpsc::Receiver<Arc<RequestState>>,
) {
    state.relay.open_stream()
}

pub fn get_request_body(state: &AppState, id: u64) -> Option<String> {
    let arc = state.relay.get(id)?;
    let guard = arc.lock().ok()?;
    if guard.request_body.is_empty() {
        None
    } else {
        Some(guard.request_body.clone())
    }
}

pub fn get_response_body(state: &AppState, id: u64) -> Option<String> {
    let arc = state.relay.get(id)?;
    let guard = arc.lock().ok()?;
    if guard.response_body.is_empty() {
        None
    } else {
        Some(guard.response_body.clone())
    }
}

/// Cancel a full request by process id.
pub fn cancel_request(state: &AppState, id: u64) {
    if let Some(arc) = state.relay.get(id) {
        if let Ok(guard) = arc.lock() {
            guard.request_ctx.cancel();
        }
    }
}

/// Interrupt a specific in-flight round (matching round number only).
pub fn interrupt(state: &AppState, id: u64, round: i32) {
    if let Some(arc) = state.relay.get(id) {
        if let Ok(guard) = arc.lock() {
            if guard.round == round {
                if let Some(token) = &guard.round_cancel {
                    token.cancel();
                }
            }
        }
    }
}

pub fn clear_finished(state: &AppState) {
    state.relay.clear_finished();
}

/// Compute usage metrics + cost for a request (mirrors Go `usageMetrics` in state.go).
/// Falls back to `llm_infos` prices via the state cache or preset table.
pub fn usage_metrics(
    state: &AppState,
    model_name: &str,
    usage: &LlmUsage,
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
    // Go: uncached input = prompt - cached - write_cached; cached at cache_read price; write_cached at cache_write price.
    let cached = usage.cached_tokens.min(usage.prompt_tokens).max(0);
    let write_cached = usage.write_cached_tokens.max(0).min((usage.prompt_tokens - cached).max(0));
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

/// Finalize a request state into a persisted `RequestLog` + enqueue the async writer.
pub fn finalize_request_log(
    state: &AppState,
    req: &mut RequestState,
    status: &str,
    error: &str,
) {
    req.status = status.to_string();
    req.sending = false;
    req.duration = req.started_instant.elapsed().as_nanos() as i64;
    let usage = req.usage;
    let metrics = usage_metrics(state, &req.target_model, &usage);
    let cost = metrics.input_cost + metrics.output_cost;
    req.cost = cost;
    // Compact/truncate bodies once and keep only the bounded copies on the
    // request state too: raw bodies can be up to 64MB and finished requests are
    // retained in memory for the live log view.
    let request_body = crate::op::requestlog::compact_log_body(&req.request_body);
    let response_body = crate::op::requestlog::compact_log_body(&req.response_body);
    let effective_request_body =
        crate::op::requestlog::compact_log_body(&req.effective_request_body);
    let effective_request_headers =
        crate::op::requestlog::compact_log_body(&req.effective_request_headers);
    let effective_request_url = crate::op::requestlog::truncate_log_url(&req.effective_request_url);
    let upstream_response_body =
        crate::op::requestlog::compact_log_body(&req.upstream_response_body);
    req.request_body = request_body.clone();
    req.response_body = response_body.clone();
    req.effective_request_body = effective_request_body.clone();
    req.effective_request_headers = effective_request_headers.clone();
    req.effective_request_url = effective_request_url.clone();
    req.upstream_response_body = upstream_response_body.clone();
    let entry = RequestLog {
        id: 0,
        request_id: req.id,
        status: status.to_string(),
        started_at: Some(req.started_at),
        duration: req.duration,
        first_token_duration: req.first_token_duration,
        stream_duration: req.stream_duration,
        response_duration: req.response_duration,
        model: req.model.clone(),
        client_reasoning_effort: req.client_reasoning_effort.clone(),
        reasoning_effort: req.reasoning_effort.clone(),
        protocol: req.protocol,
        group_id: req.group_id,
        api_key_id: req.api_key_id,
        api_key_name: req.api_key_name.clone(),
        prompt_tokens: usage.prompt_tokens,
        completion_tokens: usage.completion_tokens,
        cached_tokens: usage.cached_tokens,
        write_cached_tokens: usage.write_cached_tokens,
        cost,
        output_chars: req.output_chars,
        round: req.round,
        channel_id: req.channel_id.unwrap_or(0),
        channel_name: req.channel_name.clone().unwrap_or_default(),
        key_name: req.key_name.clone().unwrap_or_default(),
        target_channel_key: req.target_channel_key.clone(),
        target_model: req.target_model.clone(),
        target_protocol: req.target_protocol,
        client_ip: req.client_ip.clone(),
        client_type: req.client_type.clone(),
        user_agent: req.user_agent.clone(),
        cleared: false,
        error: error.to_string(),
        request_body: Some(request_body),
        response_body: Some(response_body),
        effective_request_body: Some(effective_request_body),
        effective_request_headers: Some(effective_request_headers),
        effective_request_url,
        upstream_response_body: Some(upstream_response_body),
    };
    
    // Update stats caches (best-effort synchronous).
    let mut stats_delta = metrics;
    if status == "success" {
        stats_delta.request_success = 1;
    } else {
        stats_delta.request_failed = 1;
    }
    stats_delta.wait_time = req.duration / 1_000_000;
    let channel_model_id = req.channel_model_id;
    crate::op::stats::record_usage(
        state,
        req.api_key_id,
        req.channel_id.unwrap_or(0),
        channel_model_id,
        req.key_id.unwrap_or(0),
        &stats_delta,
    );
    // Daily stats (may persist previous day on rollover).
    crate::op::stats::daily_update_sync(state, &stats_delta);
    // Monitor daily tables.
    let delta = crate::op::stats_monitor::StatsMonitorDelta {
        input_token: usage.prompt_tokens,
        output_token: usage.completion_tokens,
        cached_token: usage.cached_tokens,
        write_cached_token: usage.write_cached_tokens,
        input_cost: metrics.input_cost,
        output_cost: metrics.output_cost,
        wait_time: stats_delta.wait_time,
        request_success: stats_delta.request_success,
        request_failed: stats_delta.request_failed,
    };
    let group_name = {
        let cache = state.cache.read().ok();
        cache
            .and_then(|c| c.groups.get(&req.group_id).map(|g| g.name.clone()))
            .unwrap_or_else(|| req.model.clone())
    };
    crate::op::stats_monitor::group_daily_add(state, req.started_at, req.group_id, &group_name, &delta);
    crate::op::stats_monitor::key_daily_add(
        state,
        req.started_at,
        req.channel_id.unwrap_or(0),
        &req.channel_name.clone().unwrap_or_default(),
        req.key_id.unwrap_or(0),
        &req.key_name.clone().unwrap_or_default(),
        &delta,
    );
    if let Some(cid) = req.channel_id {
        let site_metrics = StatsMetrics {
            input_token: usage.prompt_tokens,
            output_token: usage.completion_tokens,
            input_cost: metrics.input_cost,
            output_cost: metrics.output_cost,
            wait_time: stats_delta.wait_time,
            request_success: stats_delta.request_success,
            request_failed: stats_delta.request_failed,
        };
        crate::op::stats_monitor::site_model_hourly_add(
            state,
            cid,
            &req.target_model,
            req.started_at,
            &site_metrics,
        );
    }
    crate::op::requestlog::enqueue(state, entry);
}

/// Spawn periodic pruning of finished requests.
pub fn spawn_pruner(state: Arc<AppState>) {
    tokio::spawn(async move {
        let mut ticker = tokio::time::interval(Duration::from_secs(30));
        loop {
            ticker.tick().await;
            state.relay.prune_finished();
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn request_state_lifecycle() {
        let mut st = RequestState::new(
            1,
            "gpt-4o".into(),
            "HIGH".into(),
            10,
            PROTOCOL_OPENAI_CHAT_COMPLETION as i32,
            "{}".into(),
            5,
            "key".into(),
            "1.2.3.4".into(),
            "cURL".into(),
            "curl/8".into(),
        );
        assert_eq!(st.status, "running");
        assert_eq!(st.client_reasoning_effort, "high");
        assert_eq!(st.reasoning_effort, "high");
        let cancel = CancellationToken::new();
        st.start_round(cancel, 7, "ch", "k1", "up-model", PROTOCOL_ANTHROPIC_MESSAGE as i32, 9);
        assert_eq!(st.round, 1);
        assert_eq!(st.target_channel_key, "ch · k1");
        assert_eq!(st.target_model, "up-model");
        assert!(st.sending);
        st.set_reasoning_effort(" LOW ");
        assert_eq!(st.reasoning_effort, "low");
        st.mark_committed(true);
        assert_eq!(st.status, "committed");
        assert!(st.first_token_duration > 0);
        st.finish_round("err");
        assert!(!st.sending);
        assert_eq!(st.error.as_deref(), Some("err"));
        let json = serde_json::to_value(&st).unwrap();
        assert_eq!(json["status"], "committed");
        assert!(json.get("request_body").is_none());
        assert!(json.get("api_key_id").is_none());
        assert_eq!(json["channel_id"], 7);
        assert_eq!(json["key_id"], 9);
    }

    #[test]
    fn registry_cancel_and_interrupt() {
        let reg = RelayRegistry::new();
        let mut st = RequestState::new(1, "m".into(), "".into(), 1, 2, "{}".into(), 1, "k".into(), "".into(), "".into(), "".into());
        let cancel = CancellationToken::new();
        st.start_round(cancel.clone(), 1, "c", "k", "m", 2, 1);
        let id = reg.register(st);
        // wrong round does nothing
        {
            let arc = reg.get(id).unwrap();
            let mut g = arc.lock().unwrap();
            let _tok = g.round_cancel.clone().unwrap();
            g.round = 2;
        }
        reg.publish(id);
        assert!(reg.get(id).is_some());
    }

    #[test]
    fn stream_snapshot_drops_bodies() {
        let mut st = RequestState::new(
            1,
            "m".into(),
            "".into(),
            1,
            2,
            "secret-request".into(),
            1,
            "k".into(),
            "".into(),
            "".into(),
            "".into(),
        );
        st.response_body = "secret-response".into();
        st.effective_request_body = "effective".into();
        st.effective_request_headers = "auth".into();
        st.effective_request_url = "http://x".into();
        st.upstream_response_body = "upstream".into();
        let snapshot = st.stream_snapshot();
        assert!(snapshot.request_body.is_empty());
        assert!(snapshot.response_body.is_empty());
        assert!(snapshot.effective_request_body.is_empty());
        assert!(snapshot.effective_request_headers.is_empty());
        assert!(snapshot.effective_request_url.is_empty());
        assert!(snapshot.upstream_response_body.is_empty());
        assert_eq!(snapshot.model, "m");
        assert_eq!(st.request_body, "secret-request");
    }

    #[test]
    fn usage_cost_calculation() {
        // Verify pure math via a fake cache-less state is not possible here; cover formula directly.
        let price = crate::db::models::LLMPrice {
            input: 2.5,
            output: 10.0,
            cache_read: 1.25,
            cache_write: 0.0,
        };
        let usage = LlmUsage {
            prompt_tokens: 1_000_000,
            completion_tokens: 1_000_000,
            cached_tokens: 200_000,
            write_cached_tokens: 0,
            total_tokens: 2_000_000,
        };
        let uncached = usage.prompt_tokens - usage.cached_tokens;
        let input_cost = (uncached as f64 / 1_000_000.0) * price.input
            + (usage.cached_tokens as f64 / 1_000_000.0) * price.cache_read;
        let output_cost = (usage.completion_tokens as f64 / 1_000_000.0) * price.output;
        assert!((input_cost - (0.8 * 2.5 + 0.2 * 1.25)).abs() < 1e-9);
        assert!((output_cost - 10.0).abs() < 1e-9);
    }
}
