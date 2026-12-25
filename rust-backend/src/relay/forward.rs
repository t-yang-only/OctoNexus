//! Core text relay engine (mirrors `internal/relay/handler.go`, `protocol.go`,
//! `upstream.go`, `channel.go`): routing across groups/members with failover,
//! retries, protocol candidate fallback, streaming SSE passthrough/conversion,
//! client cancellation, usage accounting and request logging.

use std::collections::{HashMap, HashSet};
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use axum::body::Body;
use axum::http::{header, HeaderMap, HeaderValue, Request, StatusCode};
use axum::response::Response;
use bytes::Bytes;
use futures_util::Stream;
use serde_json::{json, Value};

use crate::db::models::*;
use crate::middleware::ApiKeyAuthInfo;
use crate::relay::client_info::{classify_client_info, extract_client_ip};
use crate::relay::route::{
    self, global_limiter, pick_group_item_with_capacity, release_route_probe,
    record_route_failure, record_route_success, KeyCapacityTarget, PickResult,
};
use crate::relay::state::{
    finalize_request_log, RequestState, STATUS_CANCELED, STATUS_SUCCESS,
};
use crate::relay::transformer::{
    self, convert_request, convert_response, extract_client_reasoning_effort,
    extract_effective_reasoning_effort, extract_usage_from_json, inspect_stream_frame,
    map_error_to_client_envelope, Protocol, SseFrame, SseParser, StreamConverter,
};
use crate::state::AppState;

const CHAT_PROTOCOL_MASK: i32 = PROTOCOL_OPENAI_CHAT_COMPLETION as i32
    | PROTOCOL_OPENAI_RESPONSE as i32
    | PROTOCOL_ANTHROPIC_MESSAGE as i32;
const MAX_BODY_BYTES: usize = 64 * 1024 * 1024;

#[derive(Debug, Clone)]
pub struct OutboundCandidate {
    protocol: Protocol,
    passthrough: bool,
}

/// Build ordered outbound protocol candidates for a grant given the client protocol.
pub fn build_candidates(grant_protocols: i32, want: Protocol) -> Result<Vec<OutboundCandidate>, String> {
    if grant_protocols & CHAT_PROTOCOL_MASK == 0 {
        return Err(format!(
            "channel grant supports no chat protocol: {grant_protocols}"
        ));
    }
    let mut order: Vec<Protocol> = Vec::new();
    let mut seen: HashSet<i32> = HashSet::new();
    let mut add = |p: Protocol| {
        let bit = p.bit();
        if bit & CHAT_PROTOCOL_MASK == 0 || seen.contains(&bit) {
            return;
        }
        seen.insert(bit);
        order.push(p);
    };
    if grant_protocols & want.bit() != 0 {
        add(want);
    }
    for p in [Protocol::Anthropic, Protocol::OpenAIResponse, Protocol::OpenAIChat] {
        if p != want && grant_protocols & p.bit() != 0 {
            add(p);
        }
    }
    for p in [Protocol::OpenAIChat, Protocol::OpenAIResponse, Protocol::Anthropic] {
        add(p);
    }
    Ok(order
        .into_iter()
        .map(|protocol| OutboundCandidate {
            protocol,
            passthrough: protocol == want,
        })
        .collect())
}

fn apply_learned_candidate_order(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
    candidates: Vec<OutboundCandidate>,
) -> Vec<OutboundCandidate> {
    if candidates.len() <= 1 {
        return candidates;
    }
    let protocols: Vec<Protocol> = candidates.iter().map(|c| c.protocol).collect();
    let ordered = crate::relay::protocol_compat::apply_learned_protocol_order(
        state,
        channel_id,
        model_name,
        protocols,
    );
    let mut remaining = candidates;
    let mut out = Vec::with_capacity(remaining.len());
    for protocol in ordered {
        if let Some(pos) = remaining.iter().position(|c| c.protocol == protocol) {
            out.push(remaining.remove(pos));
        }
    }
    out.extend(remaining);
    out
}

fn is_protocol_incompatible_status(status: u16, body: &str) -> bool {
    if status == 401 || status == 403 || status == 404 || status == 405 {
        return true;
    }
    let lower = body.to_ascii_lowercase();
    lower.contains("unsupported protocol")
        || lower.contains("not found")
        || lower.contains("invalid endpoint")
        || lower.contains("unknown endpoint")
}

fn is_timeout_error(message: &str) -> bool {
    let m = message.to_ascii_lowercase();
    m.contains("timeout") || m.contains("timed out") || m.contains("deadline")
}

fn upstream_failure_status(message: &str) -> u16 {
    let lower = message.to_ascii_lowercase();
    if is_timeout_error(&lower) {
        504
    } else if lower.contains("no available channel") || lower.contains("not found") {
        503
    } else {
        502
    }
}

fn client_error_response(client: Protocol, status: u16, message: &str) -> Response {
    let body = map_error_to_client_envelope(client, status, message);
    let code = StatusCode::from_u16(status).unwrap_or(StatusCode::BAD_REQUEST);
    let mut res = (code, axum::Json(body)).into_response();
    res.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    res
}

use axum::response::IntoResponse;

fn protocol_header_map(
    client_headers: &HeaderMap,
    channel: &ChannelConfig,
    key: &ChannelKey,
    protocol: Protocol,
    streaming: bool,
) -> HeaderMap {
    let mut out = HeaderMap::new();
    out.insert(header::CONTENT_TYPE, HeaderValue::from_static("application/json"));
    if let Some(ua) = client_headers.get(header::USER_AGENT) {
        out.insert(header::USER_AGENT, ua.clone());
    }
    match protocol {
        Protocol::OpenAIChat | Protocol::OpenAIResponse => {
            if let Ok(v) = HeaderValue::from_str(&format!("Bearer {}", key.config.key)) {
                out.insert(header::AUTHORIZATION, v);
            }
        }
        Protocol::Anthropic => {
            if let Ok(v) = HeaderValue::from_str(&key.config.key) {
                out.insert("x-api-key", v);
            }
            // Forward the client's Anthropic protocol headers. Some upstreams
            // (e.g. amr-link / Open Design) reject requests that omit
            // `anthropic-version` with 400 "anthropic-version header is required".
            for name in ["anthropic-version", "anthropic-beta"] {
                if let Some(value) = client_headers.get(name) {
                    if !value.is_empty() {
                        out.insert(header::HeaderName::from_static(name), value.clone());
                    }
                }
            }
            if !out.contains_key("anthropic-version") {
                out.insert("anthropic-version", HeaderValue::from_static("2023-06-01"));
            }
        }
    }
    if streaming {
        out.insert(header::ACCEPT, HeaderValue::from_static("text/event-stream"));
        out.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-cache"));
    }
    // Custom headers with {client_header:name} substitution.
    for custom in &channel.custom_header {
        if custom.header_key.trim().is_empty() {
            continue;
        }
        let value = substitute_client_headers(&custom.header_value, client_headers);
        let lower = custom.header_key.to_ascii_lowercase();
        let sensitive = matches!(
            lower.as_str(),
            "authorization" | "x-api-key" | "api-key" | "cookie" | "proxy-authorization"
        );
        if sensitive && out.get(custom.header_key.as_str()).is_some() {
            continue;
        }
        if let (Ok(name), Ok(val)) = (
            header::HeaderName::from_bytes(custom.header_key.trim().as_bytes()),
            HeaderValue::from_str(&value),
        ) {
            out.insert(name, val);
        }
    }
    out
}

fn substitute_client_headers(template: &str, client_headers: &HeaderMap) -> String {
    let mut out = String::with_capacity(template.len());
    let bytes = template.as_bytes();
    let mut i = 0;
    while i < bytes.len() {
        if template[i..].starts_with("{client_header:") {
            if let Some(end_rel) = template[i..].find('}') {
                let name = &template[i + "{client_header:".len()..i + end_rel];
                let value = client_headers
                    .get(name.trim())
                    .and_then(|v| v.to_str().ok())
                    .unwrap_or("");
                out.push_str(value);
                i += end_rel + 1;
                continue;
            }
        }
        let ch = template[i..].chars().next().unwrap_or(' ');
        out.push(ch);
        i += ch.len_utf8();
    }
    out
}

fn apply_param_override(override_text: &str, body: &mut Value) -> Result<(), String> {
    if override_text.trim().is_empty() {
        return Ok(());
    }
    let overrides: serde_json::Map<String, Value> = serde_json::from_str(override_text)
        .map_err(|e| format!("invalid channel parameter override: {e}"))?;
    let Some(obj) = body.as_object_mut() else {
        return Ok(());
    };
    for (key, value) in overrides {
        if key == "model" || key == "stream" {
            continue;
        }
        // Support dotted paths like "output_config.effort" in overrides.
        if key.contains('.') {
            set_nested(obj, &key, value);
        } else {
            obj.insert(key, value);
        }
    }
    Ok(())
}

fn set_nested(obj: &mut serde_json::Map<String, Value>, path: &str, value: Value) {
    let parts: Vec<&str> = path.split('.').collect();
    if parts.is_empty() {
        return;
    }
    let mut current = obj;
    for part in &parts[..parts.len() - 1] {
        let entry = current
            .entry((*part).to_string())
            .or_insert_with(|| Value::Object(serde_json::Map::new()));
        if !entry.is_object() {
            *entry = Value::Object(serde_json::Map::new());
        }
        current = match entry.as_object_mut() {
            Some(map) => map,
            None => return,
        };
    }
    current.insert(parts[parts.len() - 1].to_string(), value);
}

fn substitute_body_model(body: &Value, model: &str) -> Value {
    let mut out = body.clone();
    if let Some(obj) = out.as_object_mut() {
        obj.insert("model".into(), json!(model));
    }
    out
}

/// Apply channel config to an outbound JSON body: param override, then return
/// (body, effective reasoning effort, effective headers string, effective url).
fn prepare_outbound_body(
    channel: &ChannelConfig,
    body: &mut Value,
) -> Result<(), String> {
    apply_param_override(&channel.param_override, body)?;
    Ok(())
}

fn serialize_headers_for_log(headers: &HeaderMap) -> String {
    let mut lines = Vec::new();
    for (name, value) in headers.iter() {
        let lower = name.as_str().to_ascii_lowercase();
        let value_str = if matches!(
            lower.as_str(),
            "authorization" | "x-api-key" | "api-key" | "cookie" | "proxy-authorization"
        ) {
            "[REDACTED]".to_string()
        } else {
            value.to_str().unwrap_or("").to_string()
        };
        lines.push(format!("{}: {}", name.as_str(), value_str));
    }
    lines.join("\n")
}

fn sanitize_url_for_log(raw: &str) -> String {
    let Ok(mut parsed) = url::Url::parse(raw) else {
        return raw.to_string();
    };
    if !parsed.username().is_empty() || parsed.password().is_some() {
        let _ = parsed.set_username("");
        let _ = parsed.set_password(None);
    }
    let pairs: Vec<(String, String)> = parsed
        .query_pairs()
        .map(|(k, v)| {
            let lk = k.to_ascii_lowercase();
            if lk.contains("key") || lk.contains("token") || lk.contains("secret") || lk == "sig" {
                (k.to_string(), "[REDACTED]".to_string())
            } else {
                (k.to_string(), v.to_string())
            }
        })
        .collect();
    if !pairs.is_empty() {
        let mut serializer = parsed.query_pairs_mut();
        serializer.clear();
        for (k, v) in pairs {
            serializer.append_pair(&k, &v);
        }
    }
    parsed.to_string()
}

/// Guard that cancels and finalizes the request as canceled if the handler/stream
/// is dropped before completion (client disconnect).
struct RequestGuard {
    state: Arc<AppState>,
    req: Arc<std::sync::Mutex<RequestState>>,
    finished: bool,
}

impl RequestGuard {
    fn new(state: Arc<AppState>, req: Arc<std::sync::Mutex<RequestState>>) -> Self {
        Self {
            state,
            req,
            finished: false,
        }
    }
    fn finish(&mut self, status: &str, error: &str) {
        if self.finished {
            return;
        }
        self.finished = true;
        let snapshot = if let Ok(mut r) = self.req.lock() {
            finalize_request_log(&self.state, &mut r, status, error);
            Some(r.stream_snapshot())
        } else {
            None
        };
        if let Some(snapshot) = snapshot {
            self.state.relay.publish_snapshot(snapshot);
        }
    }
}

impl Drop for RequestGuard {
    fn drop(&mut self) {
        if !self.finished {
            let snapshot = if let Ok(mut r) = self.req.lock() {
                r.request_ctx.cancel();
                if let Some(tok) = &r.round_cancel {
                    tok.cancel();
                }
                finalize_request_log(&self.state, &mut r, STATUS_CANCELED, "client canceled");
                Some(r.stream_snapshot())
            } else {
                None
            };
            if let Some(snapshot) = snapshot {
                self.state.relay.publish_snapshot(snapshot);
            }
            self.finished = true;
        }
    }
}

fn state_publish(state: &AppState, req: &RequestState) {
    // Publish current state snapshot to live log SSE watchers.
    let _ = state;
    state.relay.publish_snapshot(req.stream_snapshot());
}

fn update_state<F: FnOnce(&mut RequestState)>(state: &AppState, req: &Arc<std::sync::Mutex<RequestState>>, f: F) {
    let snapshot = if let Ok(mut r) = req.lock() {
        f(&mut r);
        Some(r.stream_snapshot())
    } else {
        None
    };
    if let Some(snapshot) = snapshot {
        state.relay.publish_snapshot(snapshot);
    }
}

/// Read the entire request body with a size cap.
async fn read_body_limited(body: Body, limit: usize) -> Result<Vec<u8>, String> {
    match axum::body::to_bytes(body, limit).await {
        Ok(bytes) => Ok(bytes.to_vec()),
        Err(e) => Err(format!("read request body: {e}")),
    }
}

/// Strip query string from a path.
fn raw_query_of(req: &Request<Body>) -> String {
    req.uri().query().unwrap_or("").to_string()
}

pub async fn forward_text(state: Arc<AppState>, req: Request<Body>, client: Protocol) -> Response {
    let peer_ip = req
        .extensions()
        .get::<axum::extract::ConnectInfo<std::net::SocketAddr>>()
        .map(|ci| ci.0);
    let auth_info: ApiKeyAuthInfo = match req.extensions().get::<ApiKeyAuthInfo>() {
        Some(info) => info.clone(),
        None => return client_error_response(client, 401, "Authentication failed"),
    };
    let client_headers = req.headers().clone();
    let raw_query = raw_query_of(&req);
    let body_bytes = match read_body_limited(req.into_body(), MAX_BODY_BYTES).await {
        Ok(b) => b,
        Err(e) => return client_error_response(client, 400, &e),
    };
    let parsed_body: Result<Value, serde_json::Error> = serde_json::from_slice(&body_bytes);
    let raw_body: Value = match parsed_body {
        Ok(v) if v.is_object() => v,
        Ok(_) => return client_error_response(client, 400, "request body must be a JSON object"),
        Err(e) => return client_error_response(client, 400, &format!("invalid JSON: {e}")),
    };
    let model_name = raw_body.get("model").and_then(|m| m.as_str()).unwrap_or("").to_string();
    let streaming = raw_body.get("stream").and_then(|s| s.as_bool()).unwrap_or(false);
    if model_name.is_empty() {
        return client_error_response(client, 400, "model is required");
    }
    if !auth_info.supported_models.is_empty()
        && !auth_info.supported_models.iter().any(|m| m == &model_name)
    {
        return client_error_response(client, 400, "model not supported by this api key");
    }
    let group = match crate::op::group::get_by_name_for_relay(&state, &model_name) {
        Ok(g) => g,
        Err(_) => return client_error_response(client, 400, "model not found"),
    };
    let reasoning_effort = extract_client_reasoning_effort(client, &raw_body);

    let api_key_name = crate::op::apikey::get(&state, auth_info.api_key_id)
        .map(|k| k.name)
        .unwrap_or_default();
    let (client_type, user_agent) = classify_client_info(&client_headers);
    let client_ip = extract_client_ip(&client_headers, peer_ip);

    let request_id = state.relay.allocate_id();
    let mut request_state = RequestState::new(
        request_id,
        model_name.clone(),
        reasoning_effort.clone(),
        group.id,
        client.bit(),
        String::from_utf8_lossy(&body_bytes).to_string(),
        auth_info.api_key_id,
        api_key_name,
        client_ip,
        client_type,
        user_agent,
    );
    let _ = state.relay.register(request_state.clone());
    let req_arc = match state.relay.get(request_id) {
        Some(a) => a,
        None => return client_error_response(client, 500, "internal request registry error"),
    };
    // Mutate the registered state to match the template fields (register consumed a clone).
    request_state = match req_arc.lock() {
        Ok(g) => g.clone(),
        Err(_) => request_state,
    };
    let _ = request_state;

    let mut guard = RequestGuard::new(state.clone(), req_arc.clone());

    let search_aliases = crate::search::tool_aliases(&state);
    let search_tool_requested = crate::search::enabled(&state)
        && crate::search::force_replace(&state)
        && !crate::search::configured_keys(&state).is_empty()
        && crate::relay::search_tools::has_native_search_request(client, &raw_body, &search_aliases);
    let result = if search_tool_requested {
        let mut search_body = raw_body.clone();
        if crate::relay::search_tools::prepare_request(client, &mut search_body, &search_aliases) {
            run_search_relay_loop(
                &state,
                client,
                search_body,
                streaming,
                &client_headers,
                &raw_query,
                &req_arc,
                &mut guard,
            )
            .await
        } else {
            run_relay_loop(
                &state,
                client,
                &raw_body,
                streaming,
                &client_headers,
                &raw_query,
                &req_arc,
                &mut guard,
                false,
            )
            .await
        }
    } else {
        run_relay_loop(
            &state,
            client,
            &raw_body,
            streaming,
            &client_headers,
            &raw_query,
            &req_arc,
            &mut guard,
            false,
        )
        .await
    };
    match result {
        RelayOutcome::Buffered {
            status,
            content_type,
            body,
        } => {
            let mut res = Response::builder()
                .status(status)
                .header(header::CONTENT_TYPE, content_type)
                .body(Body::from(body))
                .unwrap_or_else(|_| Response::new(Body::empty()));
            res.headers_mut().insert(
                "x-accel-buffering",
                HeaderValue::from_static("no"),
            );
            res
        }
        RelayOutcome::Stream {
            stream,
            content_type,
        } => {
            guard.finished = true;
            let body = Body::from_stream(stream);
            let mut res = Response::builder()
                .status(StatusCode::OK)
                .header(header::CONTENT_TYPE, content_type)
                .header(header::CACHE_CONTROL, "no-cache")
                .header("x-accel-buffering", "no")
                .body(body)
                .unwrap_or_else(|_| Response::new(Body::empty()));
            res.headers_mut()
                .insert(header::CONNECTION, HeaderValue::from_static("keep-alive"));
            res
        }
        RelayOutcome::Error {
            status,
            message,
            guard_done,
        } => {
            if guard_done {
                // log already finalized by loop failure path
            } else {
                guard.finish("failed", &message);
            }
            client_error_response(client, status, &message)
        }
    }
}

enum RelayOutcome {
    Buffered {
        status: StatusCode,
        content_type: &'static str,
        body: Vec<u8>,
    },
    Stream {
        stream: Pin<Box<dyn Stream<Item = Result<Bytes, std::convert::Infallible>> + Send>>,
        content_type: &'static str,
    },
    Error {
        status: u16,
        message: String,
        guard_done: bool,
    },
}

/// Run a search-enabled request as a sequence of buffered upstream rounds:
/// native search is replaced by the `web_search` function tool, each call is
/// executed through the unified search API, and the final answer is returned
/// (synthesizing an SSE stream when the client asked for streaming).
#[allow(clippy::too_many_arguments)]
async fn run_search_relay_loop(
    state: &Arc<AppState>,
    client: Protocol,
    mut current_body: Value,
    original_streaming: bool,
    client_headers: &HeaderMap,
    raw_query: &str,
    req_arc: &Arc<std::sync::Mutex<RequestState>>,
    guard: &mut RequestGuard,
) -> RelayOutcome {
    let client_model = current_body
        .get("model")
        .and_then(|m| m.as_str())
        .unwrap_or("")
        .to_string();
    let max_rounds = crate::search::max_rounds(state);
    let mut total_usage = crate::relay::state::LlmUsage::default();

    for _ in 0..max_rounds {
        if let Some(obj) = current_body.as_object_mut() {
            obj.remove("stream");
            obj.remove("stream_options");
        }
        let outcome = run_relay_loop(
            state,
            client,
            &current_body,
            false,
            client_headers,
            raw_query,
            req_arc,
            guard,
            true,
        )
        .await;
        let (status, body) = match outcome {
            RelayOutcome::Buffered { status, body, .. } => (status, body),
            RelayOutcome::Error {
                status,
                message,
                guard_done,
            } => {
                return RelayOutcome::Error {
                    status,
                    message,
                    guard_done,
                };
            }
            RelayOutcome::Stream { .. } => {
                let message = "unexpected stream during unified search round".to_string();
                guard.finish("failed", &message);
                return RelayOutcome::Error {
                    status: 502,
                    message,
                    guard_done: true,
                };
            }
        };
        if status != StatusCode::OK {
            let message = format!("unexpected search round status {status}");
            guard.finish("failed", &message);
            return RelayOutcome::Error {
                status: 502,
                message,
                guard_done: true,
            };
        }
        let response: Value = match serde_json::from_slice(&body) {
            Ok(v) => v,
            Err(e) => {
                let message = format!("upstream returned invalid JSON: {e}");
                guard.finish("failed", &message);
                return RelayOutcome::Error {
                    status: 502,
                    message,
                    guard_done: true,
                };
            }
        };
        let usage = extract_usage_from_json(client, &response);
        total_usage = crate::relay::state::LlmUsage {
            prompt_tokens: total_usage.prompt_tokens + usage.prompt_tokens,
            completion_tokens: total_usage.completion_tokens + usage.completion_tokens,
            total_tokens: total_usage.total_tokens + usage.total_tokens,
            cached_tokens: total_usage.cached_tokens + usage.cached_tokens,
            write_cached_tokens: total_usage.write_cached_tokens + usage.write_cached_tokens,
        };
        let aliases = crate::search::tool_aliases(state);
        let (calls, _other_tools) =
            crate::relay::search_tools::extract_search_calls(client, &response, &aliases);
        if calls.is_empty() {
            let final_bytes = if original_streaming {
                crate::relay::search_tools::response_to_sse(client, &client_model, &response)
            } else {
                body
            };
            let final_text = String::from_utf8_lossy(&final_bytes).to_string();
            update_state(state, req_arc, |r| {
                r.usage = total_usage;
                r.response_body = final_text;
            });
            guard.finish(STATUS_SUCCESS, "");
            if original_streaming {
                let stream = futures_util::stream::once(async move {
                    Ok::<Bytes, std::convert::Infallible>(Bytes::from(final_bytes))
                });
                return RelayOutcome::Stream {
                    stream: Box::pin(stream),
                    content_type: "text/event-stream",
                };
            }
            return RelayOutcome::Buffered {
                status: StatusCode::OK,
                content_type: "application/json",
                body: final_bytes,
            };
        }
        let mut result_texts = Vec::with_capacity(calls.len());
        for call in &calls {
            if call.query.trim().is_empty() {
                result_texts.push(crate::relay::search_tools::format_results(
                    "",
                    &[],
                    Some("empty search query"),
                ));
                continue;
            }
            let request = crate::search::SearchRequest {
                query: call.query.clone(),
                max_results: call.max_results,
                include_domains: call.include_domains.clone(),
                exclude_domains: call.exclude_domains.clone(),
                days: call.days,
                ..Default::default()
            };
            match crate::search::search_results(state, &request).await {
                Ok((query, results)) => result_texts.push(
                    crate::relay::search_tools::format_results(&query, &results, None),
                ),
                Err(err) => result_texts.push(crate::relay::search_tools::format_results(
                    &call.query,
                    &[],
                    Some(&err.message),
                )),
            }
        }
        if !crate::relay::search_tools::append_search_round(
            client,
            &mut current_body,
            &response,
            &calls,
            &result_texts,
        ) {
            let message = "failed to append unified search results".to_string();
            guard.finish("failed", &message);
            return RelayOutcome::Error {
                status: 502,
                message,
                guard_done: true,
            };
        }
    }
    let message = "unified web search exceeded the maximum number of rounds".to_string();
    guard.finish("failed", &message);
    RelayOutcome::Error {
        status: 502,
        message,
        guard_done: true,
    }
}

#[allow(clippy::too_many_arguments)]
async fn run_relay_loop(
    state: &Arc<AppState>,
    client: Protocol,
    raw_body: &Value,
    streaming: bool,
    client_headers: &HeaderMap,
    raw_query: &str,
    req_arc: &Arc<std::sync::Mutex<RequestState>>,
    guard: &mut RequestGuard,
    defer_finalize: bool,
) -> RelayOutcome {
    let model_name = raw_body
        .get("model")
        .and_then(|m| m.as_str())
        .unwrap_or("")
        .to_string();
    let limiter = global_limiter();
    let mut failures_by_item: HashMap<i32, i32> = HashMap::new();
    let mut total_attempts: i32 = 0;
    let mut last_err: Option<String> = None;
    let request_ctx_token = match req_arc.lock() {
        Ok(r) => r.request_ctx.clone(),
        Err(_) => return RelayOutcome::Error { status: 500, message: "request state poisoned".into(), guard_done: false },
    };

    loop {
        if request_ctx_token.is_cancelled() {
            guard.finish(STATUS_CANCELED, "context canceled");
            return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
        }
        // Re-read the group each round.
        let group = match crate::op::group::get_by_name_for_relay(state, &model_name) {
            Ok(g) => g,
            Err(_) => {
                let policy = GroupRelayConfig::defaults();
                total_attempts += 1;
                last_err = Some("model not found".into());
                if total_attempts >= policy.max_total_attempts {
                    let msg = last_err.clone().unwrap_or_default();
                    guard.finish("failed", &msg);
                    return RelayOutcome::Error { status: 400, message: msg, guard_done: true };
                }
                if !sleep_with_cancel(Duration::from_secs(policy.member_retry_interval_seconds.max(1) as u64), &request_ctx_token).await {
                    guard.finish(STATUS_CANCELED, "context canceled");
                    return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                }
                continue;
            }
        };
        let loop_policy = route::resolve_policy_for_state(state, &group, None);
        let targets: HashMap<i32, KeyCapacityTarget> =
            route::resolve_key_capacity_targets(state, &group.items);
        let pick = pick_group_item_with_capacity(&limiter, &group, &targets);
        let (item, mut slot) = match pick {
            PickResult::Picked { item, slot } => (item, slot),
            PickResult::CapacityBlocked => {
                let _ = tokio::time::timeout(Duration::from_secs(30), limiter.wait()).await;
                if request_ctx_token.is_cancelled() {
                    guard.finish(STATUS_CANCELED, "context canceled");
                    return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                }
                continue;
            }
            PickResult::None => {
                total_attempts += 1;
                if last_err.is_none() {
                    last_err = Some("no available channel for request".into());
                }
                if total_attempts >= loop_policy.max_total_attempts {
                    let msg = last_err.clone().unwrap_or_default();
                    guard.finish("failed", &msg);
                    return RelayOutcome::Error {
                        status: upstream_failure_status(&msg),
                        message: msg,
                        guard_done: true,
                    };
                }
                if !sleep_with_cancel(
                    Duration::from_secs(loop_policy.member_retry_interval_seconds.max(1) as u64),
                    &request_ctx_token,
                )
                .await
                {
                    guard.finish(STATUS_CANCELED, "context canceled");
                    return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                }
                continue;
            }
        };

        let grant = match crate::op::channel::grant_get(state, item.channel_grant_id) {
            Ok(g) => g,
            Err(e) => {
                release_route_probe(&group, item.id);
                slot.release();
                total_attempts += 1;
                last_err = Some(e);
                if total_attempts >= loop_policy.max_total_attempts {
                    let msg = last_err.clone().unwrap_or_default();
                    guard.finish("failed", &msg);
                    return RelayOutcome::Error { status: upstream_failure_status(&msg), message: msg, guard_done: true };
                }
                if !sleep_with_cancel(
                    Duration::from_secs(loop_policy.member_retry_interval_seconds.max(1) as u64),
                    &request_ctx_token,
                )
                .await
                {
                    guard.finish(STATUS_CANCELED, "context canceled");
                    return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                }
                continue;
            }
        };
        let (Some(channel_model), Some(channel_key)) = (grant.channel_model.clone(), grant.channel_key.clone()) else {
            release_route_probe(&group, item.id);
            slot.release();
            total_attempts += 1;
            last_err = Some("member is missing its model or key".into());
            continue;
        };
        let channel = match crate::op::channel::get(state, channel_model.channel_id) {
            Ok(c) => c,
            Err(e) => {
                release_route_probe(&group, item.id);
                slot.release();
                total_attempts += 1;
                last_err = Some(e);
                if total_attempts >= loop_policy.max_total_attempts {
                    let msg = last_err.clone().unwrap_or_default();
                    guard.finish("failed", &msg);
                    return RelayOutcome::Error { status: upstream_failure_status(&msg), message: msg, guard_done: true };
                }
                continue;
            }
        };
        let policy = route::resolve_policy_for_state(state, &group, Some(&channel));
        if !crate::op::channel::channel_is_available(&channel) {
            release_route_probe(&group, item.id);
            record_route_failure(&group, item.id, policy.member_max_attempts, policy.clone());
            slot.release();
            last_err = Some(format!("channel \"{}\" is not available at this time", channel.config.name));
            continue;
        }

        // Rewrite model to upstream model.
        let mut round_body = substitute_body_model(raw_body, &channel_model.name);
        if streaming && client == Protocol::OpenAIChat {
            if let Some(obj) = round_body.as_object_mut() {
                obj.insert("stream".into(), json!(true));
                obj.insert("stream_options".into(), json!({"include_usage": true}));
            }
        }

        let candidates = match build_candidates(grant.protocols, client) {
            Ok(c) => c,
            Err(e) => {
                let round_token = request_ctx_token.child_token();
                let key_id = channel_key.id;
                update_state(state, req_arc, |r| {
                    r.channel_model_id = channel_model.id;
                    r.start_round(round_token, channel.id, &channel.config.name, &channel_key.config.name, &channel_model.name, 0, key_id);
                });
                total_attempts += 1;
                record_route_failure(&group, item.id, policy.member_max_attempts, policy.clone());
                slot.release();
                last_err = Some(e);
                if total_attempts >= policy.max_total_attempts {
                    let msg = last_err.clone().unwrap_or_default();
                    guard.finish("failed", &msg);
                    return RelayOutcome::Error { status: upstream_failure_status(&msg), message: msg, guard_done: true };
                }
                if !sleep_with_cancel(
                    Duration::from_secs(policy.member_retry_interval_seconds.max(1) as u64),
                    &request_ctx_token,
                )
                .await
                {
                    guard.finish(STATUS_CANCELED, "context canceled");
                    return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                }
                continue;
            }
        };
        let candidates = apply_learned_candidate_order(
            state,
            channel.id,
            &channel_model.name,
            candidates,
        );

        let mut round_ctx_token;
        let mut round_started = std::time::Instant::now();
        let mut final_error: Option<String> = None;

        for (cand_index, candidate) in candidates.iter().enumerate() {
            round_ctx_token = request_ctx_token.child_token();
            round_started = std::time::Instant::now();
            let _ = &round_ctx_token;
            let key_id = channel_key.id;
            update_state(state, req_arc, |r| {
                r.channel_model_id = channel_model.id;
                r.start_round(
                    round_ctx_token.clone(),
                    channel.id,
                    &channel.config.name,
                    &channel_key.config.name,
                    &channel_model.name,
                    candidate.protocol.bit(),
                    key_id,
                );
            });
            total_attempts += 1;

            let timeout_secs = if streaming {
                policy.member_stream_first_event_timeout_seconds.max(1) as u64
            } else {
                policy.member_non_stream_response_timeout_seconds.max(1) as u64
            };

            // Resolve HTTP client for the channel/key.
            let http_client = match crate::op::channel::resolve_http_client_async(state, &channel, Some(&channel_key)).await {
                Ok((c, _)) => c,
                Err(e) => {
                    final_error = Some(e);
                    break;
                }
            };

            let url = {
                let mut u = transformer::build_upstream_url(&channel.config, candidate.protocol);
                if !raw_query.is_empty() {
                    if u.contains('?') {
                        u.push('&');
                    } else {
                        u.push('?');
                    }
                    u.push_str(raw_query);
                }
                u
            };
            let headers = protocol_header_map(client_headers, &channel.config, &channel_key, candidate.protocol, streaming);
            // Prepare outbound body.
            let mut outbound_body = match convert_request(
                client,
                candidate.protocol,
                &round_body,
                &channel_model.name,
                streaming,
            ) {
                Ok(b) => b,
                Err(e) => {
                    final_error = Some(e);
                    break;
                }
            };
            if let Err(e) = prepare_outbound_body(&channel.config, &mut outbound_body) {
                final_error = Some(e);
                break;
            }
            // Effective reasoning effort.
            let effective_effort = extract_effective_reasoning_effort(&outbound_body);
            // Effective request snapshot for log.
            let body_text = serde_json::to_string(&outbound_body).unwrap_or_default();
            let headers_text = serialize_headers_for_log(&headers);
            let url_text = sanitize_url_for_log(&url);
            update_state(state, req_arc, |r| {
                if !effective_effort.is_empty() {
                    r.set_reasoning_effort(&effective_effort);
                }
                r.set_effective_request(&body_text, &headers_text, &url_text);
            });

            let mut rb = http_client
                .post(&url)
                .headers(headers)
                .body(body_text.into_bytes());
            if streaming && candidate.protocol == Protocol::OpenAIChat {
                // Already handled in body rewrite for client chat passthrough; converted requests handled in convert_request.
            }
            let _ = &mut rb;
            let send_future = rb.send();
            let send_result = tokio::select! {
                _ = request_ctx_token.cancelled() => {
                    release_route_probe(&group, item.id);
                    slot.release();
                    guard.finish(STATUS_CANCELED, "context canceled");
                    return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                }
                _ = round_ctx_token.cancelled() => {
                    Err("round canceled".to_string())
                }
                res = tokio::time::timeout(Duration::from_secs(timeout_secs), send_future) => {
                    match res {
                        Ok(Ok(resp)) => Ok(resp),
                        Ok(Err(e)) => Err(e.to_string()),
                        Err(_) => Err(if streaming { "upstream stream first event timeout".to_string() } else { "upstream non-stream response timeout".to_string() }),
                    }
                }
            };

            match send_result {
                Ok(resp) => {
                    let status = resp.status();
                    if status.is_client_error() || status.is_server_error() {
                        let code = status.as_u16();
                        let err_body = resp.text().await.unwrap_or_default();
                        let snippet: String = err_body.chars().take(2048).collect();
                        update_state(state, req_arc, |r| {
                            r.upstream_response_body = snippet.clone();
                        });
                        let msg = if snippet.trim().is_empty() {
                            format!("upstream responded {status}")
                        } else {
                            format!("upstream responded {status}: {}", snippet.trim())
                        };
                        let incompatible = is_protocol_incompatible_status(code, &err_body);
                        // Protocol fallback to next candidate when budget allows.
                        if incompatible
                            && cand_index + 1 < candidates.len()
                            && total_attempts < policy.max_total_attempts
                        {
                            crate::relay::protocol_compat::record_protocol_incompatible(
                                state,
                                channel.id,
                                &channel_model.name,
                                candidate.protocol.bit(),
                            );
                            update_state(state, req_arc, |r| r.finish_round(&msg));
                            final_error = Some(msg);
                            continue;
                        }
                        final_error = Some(msg);
                        break;
                    }

                    crate::relay::protocol_compat::record_protocol_working(
                        state,
                        channel.id,
                        &channel_model.name,
                        candidate.protocol.bit(),
                    );

                    // Success status (2xx). Decide stream vs buffered.
                    if streaming {
                        let content_type = resp
                            .headers()
                            .get(header::CONTENT_TYPE)
                            .and_then(|v| v.to_str().ok())
                            .unwrap_or("text/event-stream")
                            .to_string();
                        let is_sse = content_type.to_ascii_lowercase().contains("text/event-stream");
                        if !is_sse {
                            // Upstream did not return SSE despite stream=true: buffer as JSON.
                            let bytes = resp.bytes().await.map(|b| b.to_vec()).unwrap_or_default();
                            let parsed: Option<Value> = serde_json::from_slice(&bytes).ok();
                            let usage = parsed
                                .as_ref()
                                .map(|v| extract_usage_from_json(candidate.protocol, v))
                                .unwrap_or_default();
                            if let Some(v) = &parsed {
                                let effective_effort = extract_effective_reasoning_effort(v);
                                update_state(state, req_arc, |r| {
                                    if !effective_effort.is_empty() {
                                        r.set_reasoning_effort(&effective_effort);
                                    }
                                });
                            }
                            let round_wait = round_started.elapsed().as_millis() as i64;
                            record_round_success(state, req_arc, &group, item.id, &channel, &channel_model, &channel_key, &policy, usage, round_wait, false);
                            record_route_success(&group, item.id, policy.clone());
                            slot.release();
                            update_state(state, req_arc, |r| r.response_body = String::from_utf8_lossy(&bytes).to_string());
                            guard.finish(STATUS_SUCCESS, "");
                            return RelayOutcome::Buffered {
                                status: StatusCode::OK,
                                content_type: "application/json",
                                body: bytes,
                            };
                        }
                        // Stream path: build frame converter.
                        let stream = build_stream(state.clone(), req_arc.clone(), resp, candidate, client, &channel_model.name, &channel, &channel_model, &channel_key);
                        // Commit round and return streaming body; the GuardedBodyStream
                        // takes ownership of the guard and finalizes on completion/drop.
                        let round_wait = round_started.elapsed().as_millis() as i64;
                        record_route_success(&group, item.id, policy.clone());
                        update_state(state, req_arc, |r| {
                            r.finish_round("");
                            r.mark_committed(true);
                        });
                        slot.release();
                        // Transferred guard into stream: mark outer guard finished so its Drop is a no-op.
                        guard.finished = true;
                        let guard_for_stream = RequestGuard::new(state.clone(), req_arc.clone());
                        let state_for_stream = state.clone();
                        let usage_holder = Arc::new(std::sync::Mutex::new(StreamFinishInfo {
                            round_wait_ms: round_wait,
                            group,
                            item_id: item.id,
                            policy,
                            channel,
                            channel_model: *channel_model,
                            channel_key: *channel_key,
                            success: false,
                        }));
                        let stream = wrap_stream_with_finalize(
                            stream,
                            StreamWrap {
                                state: state_for_stream,
                                req: req_arc.clone(),
                                guard: guard_for_stream,
                                info: usage_holder,
                            },
                        );
                        return RelayOutcome::Stream {
                            stream,
                            content_type: "text/event-stream",
                        };
                    } else {
                        // Non-stream buffered response.
                        let bytes = match resp.bytes().await {
                            Ok(b) => b.to_vec(),
                            Err(e) => {
                                final_error = Some(format!("read upstream body: {e}"));
                                break;
                            }
                        };
                        let parsed: Value = match serde_json::from_slice(&bytes) {
                            Ok(v) => v,
                            Err(_) => {
                                final_error = Some("upstream returned invalid JSON".into());
                                break;
                            }
                        };
                        let (converted, usage) = match convert_response(client, candidate.protocol, &parsed, &model_name) {
                            Ok(v) => v,
                            Err(e) => {
                                final_error = Some(e);
                                break;
                            }
                        };
                        // Effective reasoning effort from response (none); use outbound effort already set.
                        let out_bytes = serde_json::to_vec(&converted).unwrap_or_default();
                        let round_wait = round_started.elapsed().as_millis() as i64;
                        update_state(state, req_arc, |r| {
                            r.finish_round("");
                            r.upstream_response_body = String::from_utf8_lossy(&bytes).to_string();
                        });
                        record_round_success(state, req_arc, &group, item.id, &channel, &channel_model, &channel_key, &policy, usage, round_wait, true);
                        record_route_success(&group, item.id, policy.clone());
                        slot.release();
                        update_state(state, req_arc, |r| r.response_body = String::from_utf8_lossy(&out_bytes).to_string());
                        if !defer_finalize {
                            guard.finish(STATUS_SUCCESS, "");
                        }
                        return RelayOutcome::Buffered {
                            status: StatusCode::OK,
                            content_type: "application/json",
                            body: out_bytes,
                        };
                    }
                }
                Err(e) => {
                    if request_ctx_token.is_cancelled() {
                        release_route_probe(&group, item.id);
                        slot.release();
                        guard.finish(STATUS_CANCELED, "context canceled");
                        return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
                    }
                    update_state(state, req_arc, |r| r.finish_round(&e));
                    final_error = Some(e);
                    // Network/timeout failure: stop trying candidates, treat as member failure.
                    break;
                }
            }
        }

        // All candidates failed for this member.
        let err_msg = final_error.unwrap_or_else(|| "upstream request failed".into());
        last_err = Some(err_msg.clone());
        let metrics = StatsMetrics {
            wait_time: round_started.elapsed().as_millis() as i64,
            request_failed: 1,
            ..Default::default()
        };
        crate::op::stats::channel_stats_update(state, channel.id, &metrics);
        crate::op::stats::channel_model_stats_update(state, channel_model.id, &metrics);
        crate::op::stats::channel_key_stats_update(state, channel_key.id, &metrics);
        let count = failures_by_item.entry(item.id).or_insert(0);
        *count += 1;
        let cooled = record_route_failure(&group, item.id, *count, policy.clone());
        slot.release();
        if total_attempts >= policy.max_total_attempts {
            guard.finish("failed", &last_err.clone().unwrap_or_default());
            let msg = last_err.clone().unwrap_or_default();
            return RelayOutcome::Error {
                status: upstream_failure_status(&msg),
                message: msg,
                guard_done: true,
            };
        }
        if cooled {
            continue;
        }
        if !sleep_with_cancel(
            Duration::from_secs(policy.member_retry_interval_seconds.max(1) as u64),
            &request_ctx_token,
        )
        .await
        {
            guard.finish(STATUS_CANCELED, "context canceled");
            return RelayOutcome::Error { status: 499, message: "client canceled".into(), guard_done: true };
        }
    }
}

async fn sleep_with_cancel(dur: Duration, token: &tokio_util::sync::CancellationToken) -> bool {
    tokio::select! {
        _ = token.cancelled() => false,
        _ = tokio::time::sleep(dur) => true,
    }
}

#[allow(clippy::too_many_arguments)]
fn record_round_success(
    state: &Arc<AppState>,
    req_arc: &Arc<std::sync::Mutex<RequestState>>,
    _group: &Group,
    _item_id: i32,
    channel: &Channel,
    channel_model: &ChannelModel,
    channel_key: &ChannelKey,
    _policy: &GroupRelayConfig,
    usage: crate::relay::state::LlmUsage,
    round_wait_ms: i64,
    non_stream: bool,
) {
    if let Ok(mut r) = req_arc.lock() {
        r.usage = usage;
        if non_stream {
            r.mark_committed(false);
        }
    }
    let metrics = crate::op::stats::_usage_metrics_for(state, &channel_model.name, &usage);
    let mut stats = metrics;
    stats.wait_time = round_wait_ms;
    stats.request_success = 1;
    // Round success only updates channel/model/key rows; request-level stats are
    // recorded once in finalize_request_log (mirrors Go relay handler).
    if channel.id > 0 {
        crate::op::stats::channel_stats_update(state, channel.id, &stats);
    }
    if channel_model.id > 0 {
        crate::op::stats::channel_model_stats_update(state, channel_model.id, &stats);
    }
    if channel_key.id > 0 {
        crate::op::stats::channel_key_stats_update(state, channel_key.id, &stats);
    }
}

#[derive(Debug, Clone)]
struct StreamFinishInfo {
    round_wait_ms: i64,
    group: Group,
    item_id: i32,
    policy: GroupRelayConfig,
    channel: Channel,
    channel_model: ChannelModel,
    channel_key: ChannelKey,
    success: bool,
}

struct StreamWrap {
    state: Arc<AppState>,
    req: Arc<std::sync::Mutex<RequestState>>,
    guard: RequestGuard,
    info: Arc<std::sync::Mutex<StreamFinishInfo>>,
}

#[allow(clippy::too_many_arguments)]
fn build_stream(
    state: Arc<AppState>,
    req: Arc<std::sync::Mutex<RequestState>>,
    resp: reqwest::Response,
    candidate: &OutboundCandidate,
    client: Protocol,
    client_model: &str,
    channel: &Channel,
    channel_model: &ChannelModel,
    channel_key: &ChannelKey,
) -> Pin<Box<dyn Stream<Item = Result<Bytes, std::convert::Infallible>> + Send>> {
    let passthrough = candidate.passthrough;
    let upstream_proto = candidate.protocol;
    let byte_stream = resp.bytes_stream();
    let mut parser = SseParser::default();
    let mut converter = StreamConverter::new(client, upstream_proto, client_model);
    let mut client_usage_events: Vec<(Option<String>, String)> = Vec::new();
    let _ = (channel, channel_model, channel_key);
    let mut output_events_count: i32 = 0;
    let stream = async_stream::stream! {
        use futures_util::StreamExt;
        tokio::pin!(byte_stream);
        let mut terminal = false;
        loop {
            match byte_stream.next().await {
                Some(Ok(chunk)) => {
                    let frames = parser.feed(&chunk);
                    for frame in frames {
                        if frame.data.is_empty() {
                            continue;
                        }
                        let mut emit_bytes: Vec<u8> = Vec::new();
                        if passthrough {
                            // Check terminal/error frames on client protocol.
                            match inspect_stream_frame(client, &frame) {
                                Err(_) => {
                                    // Forward the error frame itself, then stop.
                                    emit_bytes.extend_from_slice(frame.encode().as_bytes());
                                    terminal = true;
                                }
                                Ok(last) => {
                                    emit_bytes.extend_from_slice(frame.encode().as_bytes());
                                    client_usage_events.push((frame.event.clone(), frame.data.clone()));
                                    output_events_count += 1;
                                    if last {
                                        terminal = true;
                                    }
                                }
                            }
                        } else {
                            let converted = converter.convert(&frame);
                            for cf in converted {
                                if cf.data.is_empty() {
                                    continue;
                                }
                                match inspect_stream_frame(client, &cf) {
                                    Err(_) => {
                                        emit_bytes.extend_from_slice(cf.encode().as_bytes());
                                        terminal = true;
                                        break;
                                    }
                                    Ok(last) => {
                                        emit_bytes.extend_from_slice(cf.encode().as_bytes());
                                        client_usage_events.push((cf.event.clone(), cf.data.clone()));
                                        output_events_count += 1;
                                        if last {
                                            terminal = true;
                                            break;
                                        }
                                    }
                                }
                            }
                        }
                        if !emit_bytes.is_empty() {
                            yield Ok(Bytes::from(emit_bytes));
                        }
                        if terminal {
                            break;
                        }
                    }
                    if terminal {
                        break;
                    }
                }
                Some(Err(e)) => {
                    // Upstream mid-stream error: synthesize error frame and stop.
                    let err_frame = SseFrame {
                        event: None,
                        id: None,
                        data: serde_json::to_string(&json!({"error": {"message": format!("upstream stream error: {e}"), "type": "upstream_error"}})).unwrap_or_default(),
                    };
                    yield Ok(Bytes::from(err_frame.encode()));
                    break;
                }
                None => {
                    if let Some(last_frame) = parser.finish() {
                        if !last_frame.data.is_empty() {
                            let converted = if passthrough {
                                vec![last_frame.clone()]
                            } else {
                                converter.convert(&last_frame)
                            };
                            let mut emit_bytes = Vec::new();
                            for cf in converted {
                                if cf.data.is_empty() {
                                    continue;
                                }
                                emit_bytes.extend_from_slice(cf.encode().as_bytes());
                                client_usage_events.push((cf.event.clone(), cf.data.clone()));
                            }
                            if !emit_bytes.is_empty() {
                                yield Ok(Bytes::from(emit_bytes));
                            }
                        }
                    }
                    if !passthrough {
                        let converted = converter.finish();
                        let mut emit_bytes = Vec::new();
                        for cf in converted {
                            if cf.data.is_empty() {
                                continue;
                            }
                            emit_bytes.extend_from_slice(cf.encode().as_bytes());
                            client_usage_events.push((cf.event.clone(), cf.data.clone()));
                        }
                        if !emit_bytes.is_empty() {
                            yield Ok(Bytes::from(emit_bytes));
                        }
                    }
                    break;
                }
            }
        }
        // Stream finished: attach aggregated usage and finish info into req state via
        // a sentinel; actual finalize happens in wrap_stream_with_finalize using `info`.
        let usage = transformer::aggregate_stream_usage(client, &client_usage_events);
        // Write usage into the request state; wrapper reads it on stream drop/end.
        if let Ok(mut r) = req.lock() {
            r.usage = usage;
            r.output_chars = output_events_count;
            r.finish_stream();
        }
        let _ = &state;
    };
    Box::pin(stream)
}

/// Wraps the SSE byte stream so that completion marks success and drop marks canceled.
fn wrap_stream_with_finalize(
    inner: Pin<Box<dyn Stream<Item = Result<Bytes, std::convert::Infallible>> + Send>>,
    wrap: StreamWrap,
) -> Pin<Box<dyn Stream<Item = Result<Bytes, std::convert::Infallible>> + Send>> {
    let s = GuardedCompletionStream {
        inner,
        wrap,
        done: false,
    };
    Box::pin(s)
}

struct GuardedCompletionStream {
    inner: Pin<Box<dyn Stream<Item = Result<Bytes, std::convert::Infallible>> + Send>>,
    wrap: StreamWrap,
    done: bool,
}

impl Stream for GuardedCompletionStream {
    type Item = Result<Bytes, std::convert::Infallible>;

    fn poll_next(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<Option<Self::Item>> {
        match self.inner.as_mut().poll_next(cx) {
            Poll::Ready(Some(item)) => Poll::Ready(Some(item)),
            Poll::Ready(None) => {
                if !self.done {
                    self.done = true;
                    finish_stream_success(&mut self.wrap);
                }
                Poll::Ready(None)
            }
            Poll::Pending => Poll::Pending,
        }
    }
}

impl Drop for GuardedCompletionStream {
    fn drop(&mut self) {
        if !self.done {
            self.done = true;
            // Client disconnected mid-stream: cancel the request and the active
            // round token immediately so the upstream reqwest stream is dropped
            // and the TCP connection is closed promptly (zero-buffer cancel).
            if let Ok(mut r) = self.wrap.req.lock() {
                r.request_ctx.cancel();
                if let Some(tok) = r.round_cancel.take() {
                    tok.cancel();
                }
                finalize_request_log(&self.wrap.state, &mut r, STATUS_CANCELED, "client disconnected");
                state_publish(&self.wrap.state, &r);
            }
            self.wrap.guard.finished = true;
        }
    }
}

fn finish_stream_success(wrap: &mut StreamWrap) {
    let info = match wrap.wrap_info() {
        Some(i) => i,
        None => return,
    };
    let usage = wrap
        .req
        .lock()
        .map(|r| r.usage)
        .unwrap_or_default();
    // Record channel/model/key stats.
    let metrics = crate::op::stats::_usage_metrics_for(&wrap.state, &info.channel_model.name, &usage);
    let mut stats = metrics;
    stats.wait_time = info.round_wait_ms;
    stats.request_success = 1;
    let _ = &info.group;
    if info.channel.id > 0 {
        crate::op::stats::channel_stats_update(&wrap.state, info.channel.id, &stats);
    }
    if info.channel_model.id > 0 {
        crate::op::stats::channel_model_stats_update(&wrap.state, info.channel_model.id, &stats);
    }
    if info.channel_key.id > 0 {
        crate::op::stats::channel_key_stats_update(&wrap.state, info.channel_key.id, &stats);
    }
    record_route_success(&info.group, info.item_id, info.policy.clone());
    if let Ok(mut r) = wrap.req.lock() {
        finalize_request_log(&wrap.state, &mut r, STATUS_SUCCESS, "");
        state_publish(&wrap.state, &r);
    }
    wrap.guard.finished = true;
    let _ = &info.success;
}

impl StreamWrap {
    fn wrap_info(&self) -> Option<StreamFinishInfo> {
        self.info.lock().ok().map(|g| g.clone())
    }
}

pub fn sanitize_url_for_log_pub(raw: &str) -> String {
    sanitize_url_for_log(raw)
}

pub fn serialize_headers_for_log_pub(headers: &HeaderMap) -> String {
    serialize_headers_for_log(headers)
}

pub fn client_error_response_pub(client: Protocol, status: u16, message: &str) -> Response {
    client_error_response(client, status, message)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::db::models::{ChannelConfig, ChannelKey, ChannelKeyConfig, StatsMetrics};

    fn test_key() -> ChannelKey {
        ChannelKey {
            id: 1,
            channel_id: 1,
            config: ChannelKeyConfig {
                name: "j8".into(),
                key: "sk-test".into(),
                ..Default::default()
            },
            stats: StatsMetrics::default(),
        }
    }

    #[test]
    fn anthropic_headers_forward_client_version_and_beta() {
        let mut client_headers = HeaderMap::new();
        client_headers.insert("anthropic-version", HeaderValue::from_static("2024-10-22"));
        client_headers.insert("anthropic-beta", HeaderValue::from_static("prompt-caching-2024-07-31"));
        let out = protocol_header_map(
            &client_headers,
            &ChannelConfig::default(),
            &test_key(),
            Protocol::Anthropic,
            false,
        );
        assert_eq!(
            out.get("anthropic-version").and_then(|v| v.to_str().ok()),
            Some("2024-10-22")
        );
        assert_eq!(
            out.get("anthropic-beta").and_then(|v| v.to_str().ok()),
            Some("prompt-caching-2024-07-31")
        );
        assert_eq!(
            out.get("x-api-key").and_then(|v| v.to_str().ok()),
            Some("sk-test")
        );
    }

    #[test]
    fn anthropic_headers_default_version_when_client_omits_it() {
        let out = protocol_header_map(
            &HeaderMap::new(),
            &ChannelConfig::default(),
            &test_key(),
            Protocol::Anthropic,
            false,
        );
        assert_eq!(
            out.get("anthropic-version").and_then(|v| v.to_str().ok()),
            Some("2023-06-01")
        );
    }
}
