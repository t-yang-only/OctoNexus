//! Image API passthrough: `/v1/images/generations`, `/v1/images/edits`,
//! `/v1/images/variations` (mirrors `internal/relay/image.go` and `bodycache`).

use std::collections::HashMap;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use axum::body::Body;
use axum::http::{header, HeaderMap, HeaderValue, Request, StatusCode};
use axum::response::{IntoResponse, Response};
use bytes::Bytes;
use futures_util::Stream;
use serde_json::{json, Value};

use crate::db::models::*;
use crate::middleware::ApiKeyAuthInfo;
use crate::relay::client_info::{classify_client_info, extract_client_ip};
use crate::relay::forward::{
    client_error_response_pub, sanitize_url_for_log_pub, serialize_headers_for_log_pub,
};
use crate::relay::route::{
    global_limiter, pick_group_item_with_capacity, release_route_probe, record_route_failure,
    record_route_success, KeyCapacityTarget, PickResult,
};
use crate::relay::state::{
    finalize_request_log, RequestState, STATUS_CANCELED, STATUS_SUCCESS,
};
use crate::relay::transformer::Protocol;
use crate::state::AppState;

const IMAGE_GENERATION_MAX_BYTES: usize = 32 * 1024 * 1024;
const IMAGE_UPSTREAM_ERROR_BODY_LIMIT: usize = 16 * 1024;
const DEFAULT_BODY_MAX_MB: usize = 256;
const DEFAULT_MEMORY_THRESHOLD_MB: usize = 16;

fn env_usize(name: &str, default: usize) -> usize {
    std::env::var(name)
        .ok()
        .and_then(|v| v.trim().parse::<usize>().ok())
        .filter(|v| *v > 0)
        .unwrap_or(default)
}

fn body_max_bytes() -> usize {
    env_usize("OCTOPUS_IMAGES_BODY_MAX_MB", DEFAULT_BODY_MAX_MB) * 1024 * 1024
}

fn memory_threshold_bytes() -> usize {
    env_usize("OCTOPUS_IMAGES_BODY_MEMORY_THRESHOLD_MB", DEFAULT_MEMORY_THRESHOLD_MB) * 1024 * 1024
}

/// Replayable request body cache: small bodies in RAM, large bodies spilled to a temp file.
pub struct BodyCache {
    data: BodyCacheData,
    size: usize,
}

impl std::fmt::Debug for BodyCache {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("BodyCache").field("size", &self.size).finish()
    }
}

enum BodyCacheData {
    Mem(Vec<u8>),
    File(std::path::PathBuf),
}

impl BodyCache {
    fn from_mem(data: Vec<u8>) -> Self {
        Self {
            size: data.len(),
            data: BodyCacheData::Mem(data),
        }
    }

    fn from_file(path: std::path::PathBuf, size: usize) -> Self {
        Self {
            data: BodyCacheData::File(path),
            size,
        }
    }

    pub fn size(&self) -> usize {
        self.size
    }

    pub fn read_all(&self) -> Result<Vec<u8>, String> {
        match &self.data {
            BodyCacheData::Mem(v) => Ok(v.clone()),
            BodyCacheData::File(p) => std::fs::read(p).map_err(|e| format!("read body cache: {e}")),
        }
    }
}

impl Drop for BodyCache {
    fn drop(&mut self) {
        if let BodyCacheData::File(p) = &self.data {
            let _ = std::fs::remove_file(p);
        }
    }
}

/// Collect the request body into a replayable cache with RAM threshold + disk spill.
async fn cache_request_body(body: Body) -> Result<BodyCache, (u16, String)> {
    let max_bytes = body_max_bytes();
    let threshold = memory_threshold_bytes();
    match axum::body::to_bytes(body, max_bytes).await {
        Ok(bytes) => {
            if bytes.len() <= threshold {
                Ok(BodyCache::from_mem(bytes.to_vec()))
            } else {
                let tmp_dir = std::env::var("OCTOPUS_IMAGES_BODY_TMP_DIR").unwrap_or_else(|_| "./cache".to_string());
                let _ = std::fs::create_dir_all(&tmp_dir);
                let filename = format!("octopus-images-{}-{}.tmp", std::process::id(), rand_suffix());
                let path = std::path::Path::new(&tmp_dir).join(filename);
                std::fs::write(&path, &bytes).map_err(|e| (500, format!("write body cache: {e}")))?;
                Ok(BodyCache::from_file(path, bytes.len()))
            }
        }
        Err(e) => {
            let msg = e.to_string();
            if msg.to_ascii_lowercase().contains("length") || msg.to_ascii_lowercase().contains("limit") || msg.to_ascii_lowercase().contains("too large") {
                Err((413, format!("image request body too large: max={max_bytes} bytes")))
            } else {
                Err((400, format!("failed to read request body: {msg}")))
            }
        }
    }
}

fn rand_suffix() -> String {
    use rand::Rng;
    let mut rng = rand::thread_rng();
    let bytes: [u8; 8] = rng.gen();
    hex::encode(bytes)
}

#[derive(Debug, Clone)]
struct ImageClientRequest {
    kind: String,
    group_name: String,
    is_multipart: bool,
    content_type: String,
    boundary: String,
    cache: Option<Arc<BodyCache>>,
    json_body: Option<Value>,
    size: usize,
}

fn image_error_response(status: u16, code: &str, message: &str) -> Response {
    let error_type = match status {
        400 | 404 | 413 => "invalid_request_error",
        503 => "service_unavailable_error",
        _ => "upstream_error",
    };
    let body = json!({"error": {"message": message, "type": error_type, "code": code}});
    let code_status = StatusCode::from_u16(status).unwrap_or(StatusCode::BAD_REQUEST);
    (code_status, axum::Json(body)).into_response()
}

fn parse_media_type_header(content_type: &str) -> (String, HashMap<String, String>) {
    let mut parts = content_type.split(';');
    let media = parts.next().unwrap_or("").trim().to_ascii_lowercase();
    let mut params = HashMap::new();
    for p in parts {
        if let Some((k, v)) = p.split_once('=') {
            params.insert(k.trim().to_ascii_lowercase(), v.trim().trim_matches('"').to_string());
        }
    }
    (media, params)
}

fn probe_multipart_model(data: &[u8], boundary: &str) -> Result<String, String> {
    let delim = format!("--{boundary}");
    let mut pos = 0usize;
    while let Some(idx) = find_sub(data[pos..].as_ref(), delim.as_bytes()) {
        let part_start = pos + idx + delim.len();
        // End marker "--"
        if data[part_start..].starts_with(b"--") {
            break;
        }
        let Some(hdr_end_rel) = find_sub(&data[part_start..], b"\r\n\r\n") else {
            break;
        };
        let headers = String::from_utf8_lossy(&data[part_start..part_start + hdr_end_rel]).to_string();
        let body_start = part_start + hdr_end_rel + 4;
        let next_delim = format!("\r\n--{boundary}");
        let Some(next_idx) = find_sub(&data[body_start..], next_delim.as_bytes()) else {
            break;
        };
        let body = &data[body_start..body_start + next_idx];
        let is_file = headers.to_ascii_lowercase().contains("filename=");
        if !is_file && headers.contains("name=\"model\"") {
            let value = String::from_utf8_lossy(body).trim().to_string();
            if !value.is_empty() {
                return Ok(value);
            }
        }
        pos = body_start + next_idx + 2;
    }
    Err("model is required".into())
}

/// Rewrite the non-file `model` form field in a multipart body, preserving the original
/// boundary and all other parts byte-for-byte.
fn rewrite_multipart_model(data: &[u8], boundary: &str, new_model: &str) -> Result<Vec<u8>, String> {
    let delim = format!("--{boundary}");
    let mut out: Vec<u8> = Vec::with_capacity(data.len() + new_model.len());
    let mut pos = 0usize;
    let mut replaced = false;
    loop {
        let Some(rel) = find_sub(&data[pos..], delim.as_bytes()) else {
            out.extend_from_slice(&data[pos..]);
            break;
        };
        let delim_start = pos + rel;
        out.extend_from_slice(&data[pos..delim_start]);
        let after_delim = delim_start + delim.len();
        // Check terminal "--"
        if data[after_delim..].starts_with(b"--") {
            out.extend_from_slice(&data[delim_start..]);
            break;
        }
        let Some(hdr_end_rel) = find_sub(&data[after_delim..], b"\r\n\r\n") else {
            out.extend_from_slice(&data[delim_start..]);
            break;
        };
        let headers_end = after_delim + hdr_end_rel;
        let headers = String::from_utf8_lossy(&data[after_delim..headers_end]).to_string();
        let body_start = headers_end + 4;
        let next_delim = format!("\r\n--{boundary}");
        let Some(next_idx) = find_sub(&data[body_start..], next_delim.as_bytes()) else {
            out.extend_from_slice(&data[delim_start..]);
            break;
        };
        let body_end = body_start + next_idx;
        let is_file = headers.to_ascii_lowercase().contains("filename=");
        if !replaced && !is_file && headers.contains("name=\"model\"") {
            out.extend_from_slice(&data[delim_start..body_start]);
            out.extend_from_slice(new_model.as_bytes());
            replaced = true;
        } else {
            out.extend_from_slice(&data[delim_start..body_end]);
        }
        pos = body_end;
    }
    if !replaced {
        return Err("model is required".into());
    }
    Ok(out)
}

fn find_sub(haystack: &[u8], needle: &[u8]) -> Option<usize> {
    if needle.is_empty() || haystack.len() < needle.len() {
        return None;
    }
    haystack.windows(needle.len()).position(|w| w == needle)
}

async fn parse_image_request(state: &AppState, req: &mut Request<Body>, kind: &str) -> Result<ImageClientRequest, (u16, String)> {
    let _ = state;
    let headers = req.headers().clone();
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_string();
    if kind == "generations" {
        let body = std::mem::replace(req.body_mut(), Body::empty());
        // Take content-length check first.
        let declared_len = headers
            .get(header::CONTENT_LENGTH)
            .and_then(|v| v.to_str().ok())
            .and_then(|v| v.parse::<usize>().ok())
            .unwrap_or(0);
        if declared_len > IMAGE_GENERATION_MAX_BYTES {
            return Err((
                413,
                format!("image request body too large: max={IMAGE_GENERATION_MAX_BYTES} bytes"),
            ));
        }
        let bytes: bytes::Bytes = match axum::body::to_bytes(body, IMAGE_GENERATION_MAX_BYTES).await {
            Ok(b) => b,
            Err(_) => {
                return Err((
                    413,
                    format!("image request body too large: max={IMAGE_GENERATION_MAX_BYTES} bytes"),
                ))
            }
        };
        if bytes.iter().all(|b| b.is_ascii_whitespace()) {
            return Err((400, "empty request body".into()));
        }
        let value: Value = serde_json::from_slice(&bytes).map_err(|_| (400, "invalid json".to_string()))?;
        if !value.is_object() {
            return Err((400, "request body must be a JSON object".into()));
        }
        let model = match value.get("model") {
            None => return Err((400, "model is required".into())),
            Some(Value::String(s)) => s.trim().to_string(),
            Some(_) => return Err((400, "model must be a string".into())),
        };
        if model.is_empty() {
            return Err((400, "model is required".into()));
        }
        return Ok(ImageClientRequest {
            kind: kind.to_string(),
            group_name: model,
            is_multipart: false,
            content_type: "application/json".into(),
            boundary: String::new(),
            cache: None,
            json_body: Some(value),
            size: bytes.len(),
        });
    }

    // edits / variations: multipart/form-data
    let (media_type, params) = parse_media_type_header(&content_type);
    if media_type != "multipart/form-data" {
        return Err((400, "Content-Type must be multipart/form-data".into()));
    }
    let boundary = params.get("boundary").cloned().unwrap_or_default();
    if boundary.trim().is_empty() {
        return Err((400, "invalid multipart boundary".into()));
    }
    let body = std::mem::replace(req.body_mut(), Body::empty());
    let cache = cache_request_body(body).await?;
    let data = cache.read_all().map_err(|e| (500, e))?;
    let model_name = probe_multipart_model(&data, &boundary).map_err(|e| (400, e))?;
    let size = cache.size();
    Ok(ImageClientRequest {
        kind: kind.to_string(),
        group_name: model_name,
        is_multipart: true,
        content_type,
        boundary,
        cache: Some(Arc::new(cache)),
        json_body: None,
        size,
    })
}

fn image_upstream_path(channel: &ChannelConfig, kind: &str) -> String {
    match kind {
        "generations" => channel.openai_image_generation_path.clone(),
        "edits" => channel.openai_image_edit_path.clone(),
        _ => channel.openai_image_variation_path.clone(),
    }
}

fn build_image_url(channel: &ChannelConfig, kind: &str, raw_query: &str) -> String {
    let base = channel.base_url.trim_end_matches('/');
    let path = image_upstream_path(channel, kind);
    let path = path.trim();
    let mut url = if path.starts_with('/') {
        format!("{base}{path}")
    } else {
        format!("{base}/{path}")
    };
    if !raw_query.is_empty() {
        url.push(if url.contains('?') { '&' } else { '?' });
        url.push_str(raw_query);
    }
    url
}

fn is_retryable_image_status(status: u16) -> bool {
    status == 408 || status == 429 || status >= 500
}

fn image_response_headers(upstream: &HeaderMap, streaming: bool) -> HeaderMap {
    let mut out = HeaderMap::new();
    for (name, value) in upstream.iter() {
        let lower = name.as_str().to_ascii_lowercase();
        if matches!(
            lower.as_str(),
            "connection"
                | "keep-alive"
                | "proxy-authenticate"
                | "proxy-authorization"
                | "te"
                | "trailer"
                | "transfer-encoding"
                | "upgrade"
                | "content-length"
        ) {
            continue;
        }
        out.append(name.clone(), value.clone());
    }
    out.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-cache"));
    out.insert("x-accel-buffering", HeaderValue::from_static("no"));
    if streaming {
        out.insert("x-accel-buffering", HeaderValue::from_static("no"));
    }
    out
}

fn is_event_stream_content_type(ct: &str) -> bool {
    ct.to_ascii_lowercase().contains("text/event-stream")
}

fn should_scan_image_usage(ct: &str) -> bool {
    let lower = ct.to_ascii_lowercase();
    lower.contains("application/json") || lower.contains("text/event-stream")
}

fn parse_image_usage_from_json(body: &Value) -> crate::relay::state::LlmUsage {
    let Some(usage) = body.get("usage") else {
        return crate::relay::state::LlmUsage::default();
    };
    let prompt = usage.get("prompt_tokens").or_else(|| usage.get("input_tokens")).and_then(|v| v.as_i64()).unwrap_or(0);
    let completion = usage.get("completion_tokens").or_else(|| usage.get("output_tokens")).and_then(|v| v.as_i64()).unwrap_or(0);
    let total = usage.get("total_tokens").and_then(|v| v.as_i64()).unwrap_or(prompt + completion);
    let cached = usage
        .pointer("/prompt_tokens_details/cached_tokens")
        .or_else(|| usage.pointer("/input_tokens_details/cached_tokens"))
        .and_then(|v| v.as_i64())
        .unwrap_or(0);
    crate::relay::state::LlmUsage {
        prompt_tokens: prompt,
        completion_tokens: completion,
        total_tokens: total,
        cached_tokens: cached,
        write_cached_tokens: 0,
    }
}

/// Scan a simple JSON or SSE body for a usage object (bounded to the full buffered body).
fn scan_usage_from_bytes(content_type: &str, data: &[u8]) -> crate::relay::state::LlmUsage {
    if !should_scan_image_usage(content_type) {
        return Default::default();
    }
    if content_type.to_ascii_lowercase().contains("text/event-stream") {
        let text = String::from_utf8_lossy(data);
        let mut events: Vec<String> = Vec::new();
        for line in text.lines() {
            if let Some(rest) = line.strip_prefix("data:") {
                events.push(rest.trim().to_string());
            }
        }
        for d in events.iter().rev() {
            if let Ok(v) = serde_json::from_str::<Value>(d) {
                let usage = parse_image_usage_from_json(&v);
                if usage.prompt_tokens > 0 || usage.completion_tokens > 0 {
                    return usage;
                }
                if let Some(resp) = v.get("response") {
                    let u = parse_image_usage_from_json(resp);
                    if u.prompt_tokens > 0 || u.completion_tokens > 0 {
                        return u;
                    }
                }
            }
        }
        return Default::default();
    }
    let parsed: Result<Value, _> = serde_json::from_slice(data);
    match parsed {
        Ok(v) => parse_image_usage_from_json(&v),
        Err(_) => crate::relay::state::LlmUsage::default(),
    }
}

pub async fn forward_image(state: Arc<AppState>, mut req: Request<Body>, kind: &str) -> Response {
    let peer_ip = req
        .extensions()
        .get::<axum::extract::ConnectInfo<std::net::SocketAddr>>()
        .map(|ci| ci.0);
    let auth_info: ApiKeyAuthInfo = match req.extensions().get::<ApiKeyAuthInfo>() {
        Some(info) => info.clone(),
        None => return image_error_response(401, "unauthorized", "Authentication failed"),
    };
    let client_headers = req.headers().clone();
    let raw_query = req.uri().query().unwrap_or("").to_string();

    let client_req = match parse_image_request(&state, &mut req, kind).await {
        Ok(r) => r,
        Err((status, message)) => {
            let code = if status == 413 { "request_too_large" } else { "invalid_request_error" };
            return image_error_response(status, code, &message);
        }
    };
    if !auth_info.supported_models.is_empty()
        && !auth_info.supported_models.iter().any(|m| m == &client_req.group_name)
    {
        return image_error_response(400, "invalid_request_error", "model not supported by this api key");
    }
    let group = match crate::op::group::get_by_name_for_relay(&state, &client_req.group_name) {
        Ok(g) => g,
        Err(_) => {
            return image_error_response(404, "model_not_found", "model not found");
        }
    };
    let api_key_name = crate::op::apikey::get(&state, auth_info.api_key_id)
        .map(|k| k.name)
        .unwrap_or_default();
    let (client_type, user_agent) = classify_client_info(&client_headers);
    let client_ip = extract_client_ip(&client_headers, peer_ip);

    let request_body_log = format!("<image request body omitted: {} bytes>", client_req.size);
    let request_id = state.relay.allocate_id();
    let request_state = RequestState::new(
        request_id,
        client_req.group_name.clone(),
        String::new(),
        group.id,
        PROTOCOL_OPENAI_IMAGE as i32,
        request_body_log,
        auth_info.api_key_id,
        api_key_name,
        client_ip,
        client_type,
        user_agent,
    );
    let _ = state.relay.register(request_state);
    let req_arc = match state.relay.get(request_id) {
        Some(a) => a,
        None => return image_error_response(500, "internal_error", "request registry error"),
    };
    let request_ctx_token = req_arc
        .lock()
        .map(|r| r.request_ctx.clone())
        .unwrap_or_default();

    let limiter = global_limiter();
    let mut failures_by_item: HashMap<i32, i32> = HashMap::new();
    let mut total_attempts = 0i32;
    let mut upstream_attempts = 0i32;
    let mut last_err: Option<String> = None;

    loop {
        if request_ctx_token.is_cancelled() {
            finalize_canceled(&state, &req_arc);
            return image_error_response(499, "canceled", "client canceled");
        }
        let group = match crate::op::group::get_by_name_for_relay(&state, &client_req.group_name) {
            Ok(g) => g,
            Err(_) => {
                finalize_failed(&state, &req_arc, "model not found");
                return image_error_response(404, "model_not_found", "model not found");
            }
        };
        let loop_policy = crate::op::group::resolve_route_policy(&state, Some(&group), None);
        let targets: HashMap<i32, KeyCapacityTarget> =
            crate::relay::route::resolve_key_capacity_targets(&state, &group.items);
        let pick = pick_group_item_with_capacity(&limiter, &group, &targets);
        let (item, mut slot) = match pick {
            PickResult::Picked { item, slot } => (item, slot),
            PickResult::CapacityBlocked => {
                let _ = tokio::time::timeout(Duration::from_secs(30), limiter.wait()).await;
                continue;
            }
            PickResult::None => {
                if last_err.is_none() {
                    last_err = Some("no available channel for image request".into());
                }
                break;
            }
        };

        let grant = match crate::op::channel::grant_get(&state, item.channel_grant_id) {
            Ok(g) => g,
            Err(e) => {
                release_route_probe(&group, item.id);
                total_attempts += 1;
                record_route_failure(&group, item.id, loop_policy.member_max_attempts, loop_policy.clone());
                slot.release();
                last_err = Some(format!("member of group \"{}\" is not usable: {e}", group.name));
                if total_attempts >= loop_policy.max_total_attempts {
                    break;
                }
                continue;
            }
        };
        let (Some(channel_model_box), Some(channel_key_box)) = (grant.channel_model.clone(), grant.channel_key.clone()) else {
            release_route_probe(&group, item.id);
            total_attempts += 1;
            record_route_failure(&group, item.id, loop_policy.member_max_attempts, loop_policy.clone());
            slot.release();
            last_err = Some(format!("member of group \"{}\" is missing its model or key", group.name));
            if total_attempts >= loop_policy.max_total_attempts {
                break;
            }
            continue;
        };
        let channel_model: ChannelModel = *channel_model_box;
        let channel_key: ChannelKey = *channel_key_box;
        let channel = match crate::op::channel::get(&state, channel_model.channel_id) {
            Ok(c) => c,
            Err(e) => {
                release_route_probe(&group, item.id);
                total_attempts += 1;
                record_route_failure(&group, item.id, loop_policy.member_max_attempts, loop_policy.clone());
                slot.release();
                last_err = Some(format!("channel of a member in group \"{}\" is unavailable: {e}", group.name));
                if total_attempts >= loop_policy.max_total_attempts {
                    break;
                }
                continue;
            }
        };
        let policy = crate::op::group::resolve_route_policy(&state, Some(&group), Some(&channel));
        if !crate::op::channel::channel_is_available(&channel) {
            release_route_probe(&group, item.id);
            record_route_failure(&group, item.id, policy.member_max_attempts, policy.clone());
            slot.release();
            last_err = Some(format!("channel \"{}\" is not available at this time", channel.config.name));
            continue;
        }
        if grant.protocols & (PROTOCOL_OPENAI_IMAGE as i32) == 0 {
            total_attempts += 1;
            record_route_failure(&group, item.id, policy.member_max_attempts, policy.clone());
            slot.release();
            last_err = Some(format!(
                "channel \"{}\" model \"{}\" does not support image requests",
                channel.config.name, channel_model.name
            ));
            if total_attempts >= policy.max_total_attempts {
                break;
            }
            continue;
        }

        let round_token = request_ctx_token.child_token();
        {
            if let Ok(mut r) = req_arc.lock() {
                r.channel_model_id = channel_model.id;
                r.start_round(
                    round_token.clone(),
                    channel.id,
                    &channel.config.name,
                    &channel_key.config.name,
                    &channel_model.name,
                    PROTOCOL_OPENAI_IMAGE as i32,
                    channel_key.id,
                );
            }
        }
        let round_started = std::time::Instant::now();
        total_attempts += 1;
        upstream_attempts += 1;

        let http_client = match crate::op::channel::resolve_http_client_async(&state, &channel, Some(&channel_key)).await {
            Ok((c, _)) => c,
            Err(e) => {
                release_route_probe(&group, item.id);
                if let Ok(mut r) = req_arc.lock() {
                    r.finish_round(&e);
                }
                let count = failures_by_item.entry(item.id).or_insert(0);
                *count += 1;
                let cooled = record_route_failure(&group, item.id, *count, policy.clone());
                slot.release();
                last_err = Some(e);
                if total_attempts >= policy.max_total_attempts {
                    break;
                }
                if !cooled {
                    sleep_policy(&request_ctx_token, policy.member_retry_interval_seconds).await;
                }
                continue;
            }
        };

        let url = build_image_url(&channel.config, &client_req.kind, &raw_query);
        let headers = build_image_headers(&client_headers, &channel.config, &channel_key.config);
        let body_bytes: Vec<u8> = if client_req.is_multipart {
            let Some(cache) = &client_req.cache else {
                slot.release();
                break;
            };
            match cache.read_all() {
                Ok(data) => match rewrite_multipart_model(&data, &client_req.boundary, &channel_model.name) {
                    Ok(b) => b,
                    Err(e) => {
                        release_route_probe(&group, item.id);
                        slot.release();
                        finalize_failed(&state, &req_arc, &e);
                        return image_error_response(400, "invalid_request_error", &e);
                    }
                },
                Err(e) => {
                    release_route_probe(&group, item.id);
                    slot.release();
                    finalize_failed(&state, &req_arc, &e);
                    return image_error_response(500, "internal_error", &e);
                }
            }
        } else {
            // generations: rewrite model in JSON body.
            let mut body = client_req.json_body.clone().unwrap_or_else(|| json!({}));
            if let Some(obj) = body.as_object_mut() {
                obj.insert("model".into(), json!(channel_model.name));
            }
            let mut text = serde_json::to_string(&body).unwrap_or_default();
            // Channel param override (text-level for JSON).
            if !channel.config.param_override.trim().is_empty() {
                if let Ok(Value::Object(overrides)) = serde_json::from_str::<Value>(&channel.config.param_override) {
                    if let Some(obj) = body.as_object_mut() {
                        for (k, v) in overrides {
                            if k == "model" || k == "stream" {
                                continue;
                            }
                            obj.insert(k, v);
                        }
                    }
                    text = serde_json::to_string(&body).unwrap_or(text);
                }
            }
            text.into_bytes()
        };
        // Effective request snapshot for logs (compact: JSON body or multipart placeholder).
        let eff_body_text = if client_req.is_multipart {
            format!("<image multipart request {} bytes>", body_bytes.len())
        } else {
            String::from_utf8_lossy(&body_bytes).to_string()
        };
        let headers_text = serialize_headers_for_log_pub(&headers);
        let url_text = sanitize_url_for_log_pub(&url);
        if let Ok(mut r) = req_arc.lock() {
            r.set_effective_request(&eff_body_text, &headers_text, &url_text);
        }

        let content_type = if client_req.is_multipart {
            client_req.content_type.clone()
        } else {
            "application/json".to_string()
        };
        let send_future = http_client
            .post(&url)
            .headers(headers)
            .header(header::CONTENT_TYPE, &content_type)
            .body(body_bytes)
            .send();
        let send_result = tokio::select! {
            _ = request_ctx_token.cancelled() => {
                release_route_probe(&group, item.id);
                slot.release();
                finalize_canceled(&state, &req_arc);
                return image_error_response(499, "canceled", "client canceled");
            }
            res = tokio::time::timeout(Duration::from_secs(180), send_future) => {
                match res {
                    Ok(Ok(resp)) => Ok(resp),
                    Ok(Err(e)) => Err(e.to_string()),
                    Err(_) => Err("upstream image request timeout".to_string()),
                }
            }
        };

        let resp = match send_result {
            Ok(r) => r,
            Err(e) => {
                if request_ctx_token.is_cancelled() {
                    release_route_probe(&group, item.id);
                    slot.release();
                    finalize_canceled(&state, &req_arc);
                    return image_error_response(499, "canceled", "client canceled");
                }
                if let Ok(mut r) = req_arc.lock() {
                    r.finish_round(&e);
                }
                let metrics = StatsMetrics {
                    wait_time: round_started.elapsed().as_millis() as i64,
                    request_failed: 1,
                    ..Default::default()
                };
                update_image_stats(&state, &channel, &channel_model, &channel_key, &metrics);
                let count = failures_by_item.entry(item.id).or_insert(0);
                *count += 1;
                let cooled = record_route_failure(&group, item.id, *count, policy.clone());
                slot.release();
                last_err = Some(e);
                if total_attempts >= policy.max_total_attempts {
                    break;
                }
                if !cooled {
                    sleep_policy(&request_ctx_token, policy.member_retry_interval_seconds).await;
                }
                continue;
            }
        };

        let status = resp.status().as_u16();
        if status >= 400 && !is_retryable_image_status(status) {
            // Deterministic client error: pass through upstream status + body.
            let err_body = resp.bytes().await.map(|b| b.to_vec()).unwrap_or_default();
            let upstream_err = format!("upstream responded {status}");
            if let Ok(mut r) = req_arc.lock() {
                r.finish_round(&upstream_err);
            }
            release_route_probe(&group, item.id);
            let placeholder = format!("<image response {} bytes>", err_body.len());
            let metrics = StatsMetrics {
                wait_time: round_started.elapsed().as_millis() as i64,
                request_failed: 1,
                ..Default::default()
            };
            update_image_stats(&state, &channel, &channel_model, &channel_key, &metrics);
            slot.release();
            finalize_with_body(&state, &req_arc, "failed", &upstream_err, &placeholder, Default::default(), true);
            let mut res = (StatusCode::from_u16(status).unwrap_or(StatusCode::BAD_REQUEST), err_body).into_response();
            res.headers_mut().insert(
                header::CONTENT_TYPE,
                HeaderValue::from_static("application/json"),
            );
            return res;
        }
        if status >= 400 {
            let snippet = resp.bytes().await.map(|b| b.to_vec()).unwrap_or_default();
            let snippet_str: String = String::from_utf8_lossy(&snippet[..snippet.len().min(IMAGE_UPSTREAM_ERROR_BODY_LIMIT)]).trim().to_string();
            let upstream_err = if snippet_str.is_empty() {
                format!("upstream responded {status}")
            } else {
                format!("upstream responded {status}: {snippet_str}")
            };
            if let Ok(mut r) = req_arc.lock() {
                r.finish_round(&upstream_err);
            }
            let metrics = StatsMetrics {
                wait_time: round_started.elapsed().as_millis() as i64,
                request_failed: 1,
                ..Default::default()
            };
            update_image_stats(&state, &channel, &channel_model, &channel_key, &metrics);
            let count = failures_by_item.entry(item.id).or_insert(0);
            *count += 1;
            let cooled = record_route_failure(&group, item.id, *count, policy.clone());
            slot.release();
            last_err = Some(upstream_err);
            if total_attempts >= policy.max_total_attempts {
                break;
            }
            if !cooled {
                sleep_policy(&request_ctx_token, policy.member_retry_interval_seconds).await;
            }
            continue;
        }

        // Success path.
        if let Ok(mut r) = req_arc.lock() {
            r.finish_round("");
        }
        record_route_success(&group, item.id, policy.clone());
        let upstream_ct = resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .to_string();
        let streaming = is_event_stream_content_type(&upstream_ct) || client_req.kind != "generations";
        let out_headers = image_response_headers(resp.headers(), streaming);
        let round_wait_ms = round_started.elapsed().as_millis() as i64;

        if streaming && is_event_stream_content_type(&upstream_ct) {
            // True streaming passthrough with zero buffering.
            if let Ok(mut r) = req_arc.lock() {
                r.mark_committed(true);
            }
            slot.release();
            let stream_state = ImageStreamState {
                state: state.clone(),
                req: req_arc.clone(),
                group: group.clone(),
                item_id: item.id,
                policy: policy.clone(),
                channel: channel.clone(),
                channel_model: channel_model.clone(),
                channel_key: channel_key.clone(),
                round_wait_ms,
                bytes_written: 0,
                usage_events: Vec::new(),
                done: false,
            };
            let body_stream = resp.bytes_stream();
            let wrapped = wrap_image_stream(body_stream, stream_state, upstream_ct.clone());
            let mut res = Response::builder()
                .status(StatusCode::from_u16(status).unwrap_or(StatusCode::OK))
                .body(Body::from_stream(wrapped))
                .unwrap_or_else(|_| Response::new(Body::empty()));
            *res.headers_mut() = out_headers;
            res.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_str(&upstream_ct).unwrap_or(HeaderValue::from_static("text/event-stream")));
            res.headers_mut().insert("x-accel-buffering", HeaderValue::from_static("no"));
            return res;
        }

        // Non-SSE: read body (bounded), scan usage if JSON, return.
        let data = match resp.bytes().await {
            Ok(b) => b.to_vec(),
            Err(e) => {
                slot.release();
                finalize_failed(&state, &req_arc, &e.to_string());
                return image_error_response(502, "upstream_failed", &format!("read upstream image response: {e}"));
            }
        };
        let scanned_usage = scan_usage_from_bytes(&upstream_ct, &data);
        let usage = if scanned_usage.prompt_tokens > 0 || scanned_usage.completion_tokens > 0 {
            scanned_usage
        } else {
            Default::default()
        };
        let metrics = crate::op::stats::_usage_metrics_for(&state, &channel_model.name, &usage);
        let mut success_metrics = metrics;
        success_metrics.wait_time = round_wait_ms;
        success_metrics.request_success = 1;
        update_image_stats(&state, &channel, &channel_model, &channel_key, &success_metrics);
        slot.release();
        let placeholder = format!("<image response {} bytes>", data.len());
        finalize_with_body(&state, &req_arc, STATUS_SUCCESS, "", &placeholder, usage, false);
        let mut res = (StatusCode::from_u16(status).unwrap_or(StatusCode::OK), data).into_response();
        *res.headers_mut() = out_headers;
        if res.headers().get(header::CONTENT_TYPE).is_none() {
            res.headers_mut().insert(header::CONTENT_TYPE, HeaderValue::from_static("application/json"));
        }
        res.headers_mut().insert("x-accel-buffering", HeaderValue::from_static("no"));
        return res;
    }

    // Exhausted attempts.
    if request_ctx_token.is_cancelled() {
        finalize_canceled(&state, &req_arc);
        return image_error_response(499, "canceled", "client canceled");
    }
    if upstream_attempts == 0 {
        let msg = match last_err {
            Some(e) => format!("no available channel for image request: {e}"),
            None => "no available channel for image request".to_string(),
        };
        finalize_failed(&state, &req_arc, &msg);
        return image_error_response(503, "no_available_channel", &msg);
    }
    let msg = match last_err {
        Some(e) => format!("all upstream attempts failed: {e}"),
        None => "all upstream attempts failed".to_string(),
    };
    finalize_failed(&state, &req_arc, &msg);
    image_error_response(502, "upstream_failed", &msg)
}

fn build_image_headers(client_headers: &HeaderMap, channel: &ChannelConfig, key: &ChannelKeyConfig) -> HeaderMap {
    let mut out = HeaderMap::new();
    if let Some(ua) = client_headers.get(header::USER_AGENT) {
        out.insert(header::USER_AGENT, ua.clone());
    }
    if let Ok(v) = HeaderValue::from_str(&format!("Bearer {}", key.key)) {
        out.insert(header::AUTHORIZATION, v);
    }
    for custom in &channel.custom_header {
        if custom.header_key.trim().is_empty() {
            continue;
        }
        // Placeholder substitution.
        let mut value = custom.header_value.clone();
        while let Some(start) = value.find("{client_header:") {
            let Some(end) = value[start..].find('}') else {
                break;
            };
            let name = value[start + "{client_header:".len()..start + end].trim().to_string();
            let replacement = client_headers
                .get(name.as_str())
                .and_then(|v| v.to_str().ok())
                .unwrap_or("")
                .to_string();
            value.replace_range(start..start + end + 1, &replacement);
        }
        let lower = custom.header_key.to_ascii_lowercase();
        let sensitive = matches!(lower.as_str(), "authorization" | "x-api-key" | "api-key" | "cookie" | "proxy-authorization");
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

async fn sleep_policy(token: &tokio_util::sync::CancellationToken, seconds: i32) {
    let _ = tokio::time::timeout(
        Duration::from_secs(seconds.max(1) as u64),
        token.cancelled(),
    )
    .await;
}

fn update_image_stats(
    state: &AppState,
    channel: &Channel,
    channel_model: &ChannelModel,
    channel_key: &ChannelKey,
    metrics: &StatsMetrics,
) {
    crate::op::stats::channel_stats_update(state, channel.id, metrics);
    crate::op::stats::channel_model_stats_update(state, channel_model.id, metrics);
    crate::op::stats::channel_key_stats_update(state, channel_key.id, metrics);
}

fn finalize_canceled(state: &AppState, req_arc: &Arc<std::sync::Mutex<RequestState>>) {
    if let Ok(mut r) = req_arc.lock() {
        r.request_ctx.cancel();
        finalize_request_log(state, &mut r, STATUS_CANCELED, "context canceled");
        state.relay.publish_snapshot(r.stream_snapshot());
    }
}

fn finalize_failed(state: &AppState, req_arc: &Arc<std::sync::Mutex<RequestState>>, message: &str) {
    if let Ok(mut r) = req_arc.lock() {
        finalize_request_log(state, &mut r, "failed", message);
        state.relay.publish_snapshot(r.stream_snapshot());
    }
}

fn finalize_with_body(
    state: &AppState,
    req_arc: &Arc<std::sync::Mutex<RequestState>>,
    status: &str,
    error: &str,
    placeholder: &str,
    usage: crate::relay::state::LlmUsage,
    _is_failed_client_error: bool,
) {
    if let Ok(mut r) = req_arc.lock() {
        r.response_body = placeholder.to_string();
        r.usage = usage;
        if status == STATUS_SUCCESS {
            r.finish_stream();
        }
        finalize_request_log(state, &mut r, status, error);
        state.relay.publish_snapshot(r.stream_snapshot());
    }
}

struct ImageStreamState {
    state: Arc<AppState>,
    req: Arc<std::sync::Mutex<RequestState>>,
    group: Group,
    item_id: i32,
    policy: GroupRelayConfig,
    channel: Channel,
    channel_model: ChannelModel,
    channel_key: ChannelKey,
    round_wait_ms: i64,
    bytes_written: usize,
    usage_events: Vec<u8>,
    done: bool,
}

struct ImageGuardedStream<S> {
    inner: S,
    st: ImageStreamState,
}

impl<S: Stream<Item = Result<Bytes, reqwest::Error>> + Unpin> Stream for ImageGuardedStream<S> {
    type Item = Result<Bytes, std::convert::Infallible>;

    fn poll_next(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<Option<Self::Item>> {
        match Pin::new(&mut self.inner).poll_next(cx) {
            Poll::Ready(Some(Ok(chunk))) => {
                self.st.bytes_written += chunk.len();
                if self.st.usage_events.len() < 64 * 1024 {
                    self.st.usage_events.extend_from_slice(&chunk);
                }
                Poll::Ready(Some(Ok(chunk)))
            }
            Poll::Ready(Some(Err(e))) => {
                if !self.st.done {
                    self.st.done = true;
                    let placeholder = format!("<image response {} bytes>", self.st.bytes_written);
                    let msg = format!("upstream stream error: {e}");
                    let metrics = StatsMetrics {
                        wait_time: self.st.round_wait_ms,
                        request_failed: 1,
                        ..Default::default()
                    };
                    update_image_stats(&self.st.state, &self.st.channel, &self.st.channel_model, &self.st.channel_key, &metrics);
                    if let Ok(mut r) = self.st.req.lock() {
                        r.response_body = placeholder;
                        r.finish_stream();
                        finalize_request_log(&self.st.state, &mut r, "failed", &msg);
                        self.st.state.relay.publish_snapshot(r.stream_snapshot());
                    }
                }
                Poll::Ready(None)
            }
            Poll::Ready(None) => {
                if !self.st.done {
                    self.st.done = true;
                    let usage = scan_usage_from_bytes("application/json", &self.st.usage_events);
                    let metrics = {
                        let mut m = crate::op::stats::_usage_metrics_for(&self.st.state, &self.st.channel_model.name, &usage);
                        m.wait_time = self.st.round_wait_ms;
                        m.request_success = 1;
                        m
                    };
                    update_image_stats(&self.st.state, &self.st.channel, &self.st.channel_model, &self.st.channel_key, &metrics);
                    record_route_success(&self.st.group, self.st.item_id, self.st.policy.clone());
                    let placeholder = format!("<image response {} bytes>", self.st.bytes_written);
                    if let Ok(mut r) = self.st.req.lock() {
                        r.response_body = placeholder;
                        r.usage = usage;
                        r.finish_stream();
                        finalize_request_log(&self.st.state, &mut r, STATUS_SUCCESS, "");
                        self.st.state.relay.publish_snapshot(r.stream_snapshot());
                    }
                }
                Poll::Ready(None)
            }
            Poll::Pending => Poll::Pending,
        }
    }
}

impl<S> Drop for ImageGuardedStream<S> {
    fn drop(&mut self) {
        if !self.st.done {
            self.st.done = true;
            // Client disconnected: cancel and mark canceled.
            let placeholder = format!("<image response {} bytes>", self.st.bytes_written);
            let metrics = StatsMetrics {
                wait_time: self.st.round_wait_ms,
                request_failed: 1,
                ..Default::default()
            };
            update_image_stats(&self.st.state, &self.st.channel, &self.st.channel_model, &self.st.channel_key, &metrics);
            if let Ok(mut r) = self.st.req.lock() {
                r.request_ctx.cancel();
                if let Some(tok) = &r.round_cancel {
                    tok.cancel();
                }
                r.response_body = placeholder;
                r.finish_stream();
                finalize_request_log(&self.st.state, &mut r, STATUS_CANCELED, "client disconnected");
                self.st.state.relay.publish_snapshot(r.stream_snapshot());
            }
        }
    }
}

fn wrap_image_stream(
    resp_stream: impl Stream<Item = Result<Bytes, reqwest::Error>> + Send + 'static,
    state: ImageStreamState,
    _ct: String,
) -> Pin<Box<dyn Stream<Item = Result<Bytes, std::convert::Infallible>> + Send>> {
    Box::pin(ImageGuardedStream {
        inner: Box::pin(resp_stream),
        st: state,
    })
}

#[allow(dead_code)]
fn _ensure_protocol_used(_: Protocol, _: fn(u16, &str, &str) -> Response, _: fn(Protocol, u16, &str) -> Response) {
    let _ = client_error_response_pub;
}
