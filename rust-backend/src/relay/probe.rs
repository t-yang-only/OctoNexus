//! Channel model probing mirroring `internal/relay/probe.go`.

use std::fmt;
use std::time::{Duration, Instant};

use axum::http::{header, HeaderMap, HeaderName, HeaderValue};
use chrono::{SecondsFormat, Utc};
use reqwest::StatusCode;
use serde::Serialize;
use serde_json::{json, Value};

use crate::db::models::*;
use crate::relay::transformer::{build_upstream_url, convert_request, Protocol};
use crate::state::AppState;

const PROBE_TIMEOUT: Duration = Duration::from_secs(30);
const PROBE_MAX_MESSAGE_LENGTH: usize = 512;

pub const PROBE_BIT_CHAT: i32 = PROTOCOL_OPENAI_CHAT_COMPLETION as i32;
pub const PROBE_BIT_RESPONSE: i32 = PROTOCOL_OPENAI_RESPONSE as i32;
pub const PROBE_BIT_ANTHROPIC: i32 = PROTOCOL_ANTHROPIC_MESSAGE as i32;
pub const PROBE_BIT_IMAGE: i32 = PROTOCOL_OPENAI_IMAGE as i32;
pub const MAINSTREAM_PROBE_PROTOCOLS: [i32; 3] = [PROBE_BIT_CHAT, PROBE_BIT_RESPONSE, PROBE_BIT_ANTHROPIC];

#[derive(Debug, Clone)]
pub struct ProbeError {
    pub status_code: u16,
    pub message: String,
}

impl ProbeError {
    pub fn new(status_code: u16, message: impl Into<String>) -> Self {
        Self {
            status_code,
            message: message.into(),
        }
    }
}

impl fmt::Display for ProbeError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}", self.message)
    }
}

impl std::error::Error for ProbeError {}

#[derive(Debug, Clone, Serialize)]
pub struct ChannelProbeResult {
    pub ok: bool,
    pub channel_id: i32,
    pub model: String,
    pub key_name: String,
    pub protocol: i32,
    pub status_code: u16,
    pub latency_ms: i64,
    pub message: String,
    pub checked_at: String,
}

pub fn now_rfc3339() -> String {
    Utc::now().to_rfc3339_opts(SecondsFormat::Nanos, true)
}

pub fn protocol_bit_to_proto(bit: i32) -> Option<Protocol> {
    if bit == PROBE_BIT_CHAT {
        Some(Protocol::OpenAIChat)
    } else if bit == PROBE_BIT_RESPONSE {
        Some(Protocol::OpenAIResponse)
    } else if bit == PROBE_BIT_ANTHROPIC {
        Some(Protocol::Anthropic)
    } else {
        None
    }
}

pub fn is_probe_protocol(protocol: i32) -> bool {
    matches!(
        protocol,
        PROBE_BIT_CHAT | PROBE_BIT_RESPONSE | PROBE_BIT_ANTHROPIC | PROBE_BIT_IMAGE
    )
}

pub fn select_probe_protocol(protocols: i32) -> i32 {
    if protocols & PROBE_BIT_CHAT != 0 {
        PROBE_BIT_CHAT
    } else if protocols & PROBE_BIT_RESPONSE != 0 {
        PROBE_BIT_RESPONSE
    } else if protocols & PROBE_BIT_ANTHROPIC != 0 {
        PROBE_BIT_ANTHROPIC
    } else if protocols & PROBE_BIT_IMAGE != 0 {
        PROBE_BIT_IMAGE
    } else {
        0
    }
}

pub fn build_probe_protocol_candidates(first: i32, declared: i32) -> Vec<i32> {
    if first == 0 {
        return Vec::new();
    }
    let mut out = vec![first];
    for p in MAINSTREAM_PROBE_PROTOCOLS {
        if declared & p != 0 && !out.contains(&p) {
            out.push(p);
        }
    }
    for p in MAINSTREAM_PROBE_PROTOCOLS {
        if !out.contains(&p) {
            out.push(p);
        }
    }
    out
}

pub fn sanitize_probe_message(message: &str, secrets: &[&str]) -> String {
    let mut out = message.to_string();
    for secret in secrets {
        if !secret.is_empty() {
            out = out.replace(secret, "[redacted]");
        }
    }
    let collapsed = out.split_whitespace().collect::<Vec<_>>().join(" ");
    let chars: Vec<char> = collapsed.chars().collect();
    if chars.len() > PROBE_MAX_MESSAGE_LENGTH {
        format!(
            "{}...",
            chars[..PROBE_MAX_MESSAGE_LENGTH].iter().collect::<String>()
        )
    } else {
        collapsed
    }
}

pub fn message_indicates_protocol_incompatibility(text: &str) -> bool {
    let lower = text.trim().to_ascii_lowercase();
    if lower.is_empty() {
        return false;
    }
    let strong = [
        "unsupported endpoint", "unknown endpoint", "invalid endpoint", "endpoint not found",
        "no such endpoint", "endpoint not supported", "endpoint does not support",
        "unexpected endpoint", "wrong endpoint", "endpoint mismatch",
        "unsupported path", "unknown path", "invalid path", "path not found", "no such path",
        "unexpected path", "wrong path",
        "unsupported route", "unknown route", "invalid route", "no route",
        "unsupported protocol", "protocol not supported", "invalid protocol", "unknown protocol",
        "wrong protocol", "protocol mismatch",
        "unsupported api", "unsupported_api", "unknown api", "invalid api format", "unsupported api format",
        "unsupported format", "invalid format", "format not supported",
        "unsupported content type", "invalid content type", "content-type", "content type",
        "unsupported media type", "invalid media type",
        "unrecognized request url", "invalid url", "unknown url",
        "api format", "not implemented",
        "responses api is not supported", "does not support responses",
        "messages api is not supported", "does not support messages",
        "use /v1/chat/completions", "use /v1/responses", "use /v1/messages",
        "only supported at", "only supported on", "not available at this endpoint",
        "cannot post", "method not allowed",
        "不支持该接口", "不支持此接口", "不支持的协议", "协议不支持", "接口不存在", "路由不存在", "未实现",
    ];
    if strong.iter().any(|clue| lower.contains(clue)) {
        return true;
    }
    let subjects = ["endpoint", "path", "route", "protocol", "format", "content-type", "content type", "media type"];
    let cues = [
        "unsupported", "not supported", "does not support", "unknown", "invalid", "unrecognized",
        "not found", "not available", "only available", "mismatch", "wrong", "expected",
        "only supports", "only accepts",
    ];
    subjects.iter().any(|s| lower.contains(s)) && cues.iter().any(|c| lower.contains(c))
}

pub fn is_protocol_incompatibility_status(status: u16, body: &str) -> bool {
    match status {
        404 | 405 | 415 | 501 => true,
        400 | 422 => message_indicates_protocol_incompatibility(body),
        _ => false,
    }
}

pub fn status_text(status: StatusCode) -> String {
    match status.canonical_reason() {
        Some(reason) => format!("{} {reason}", status.as_u16()),
        None => status.as_u16().to_string(),
    }
}

pub fn build_probe_request_body(model_name: &str, target_protocol: i32, streaming: bool) -> Result<Value, String> {
    build_probe_body_with_prompt(model_name, target_protocol, "ping", 1, streaming)
}

pub fn build_probe_body_with_prompt(
    model_name: &str,
    target_protocol: i32,
    prompt: &str,
    max_tokens: i64,
    streaming: bool,
) -> Result<Value, String> {
    let proto = protocol_bit_to_proto(target_protocol)
        .ok_or_else(|| format!("unsupported probe protocol {target_protocol}"))?;
    let mut base = json!({
        "model": model_name,
        "messages": [{"role": "user", "content": prompt}],
        "stream": streaming,
    });
    if proto == Protocol::OpenAIResponse {
        // Responses uses max_output_tokens via conversion; keep prompt-level max_completion_tokens.
        if let Some(obj) = base.as_object_mut() {
            obj.insert("max_completion_tokens".into(), json!(max_tokens));
        }
    } else if let Some(obj) = base.as_object_mut() {
        obj.insert("max_tokens".into(), json!(max_tokens));
    }
    convert_request(Protocol::OpenAIChat, proto, &base, model_name, streaming)
}

pub fn apply_param_overrides(channel: &ChannelConfig, body: &mut Value) -> Result<(), String> {
    if channel.param_override.trim().is_empty() {
        return Ok(());
    }
    let overrides: Value = serde_json::from_str(&channel.param_override)
        .map_err(|e| format!("invalid channel parameter override: {e}"))?;
    let Value::Object(map) = overrides else {
        return Err("invalid channel parameter override: expected object".into());
    };
    let Some(obj) = body.as_object_mut() else {
        return Ok(());
    };
    for (k, v) in map {
        if k == "model" || k == "stream" {
            continue;
        }
        obj.insert(k, v);
    }
    Ok(())
}

pub fn build_probe_headers(channel: &ChannelConfig, key: &str, target_protocol: i32) -> HeaderMap {
    let mut out = HeaderMap::new();
    out.insert(header::CONTENT_TYPE, HeaderValue::from_static("application/json"));
    let proto = protocol_bit_to_proto(target_protocol);
    if proto == Some(Protocol::Anthropic) {
        if let Ok(v) = HeaderValue::from_str(key) {
            out.insert("x-api-key", v);
        }
        out.insert("anthropic-version", HeaderValue::from_static("2023-06-01"));
    } else if let Ok(v) = HeaderValue::from_str(&format!("Bearer {key}")) {
        out.insert(header::AUTHORIZATION, v);
    }
    for custom in &channel.custom_header {
        if custom.header_key.trim().is_empty() {
            continue;
        }
        let lower = custom.header_key.to_ascii_lowercase();
        if lower == "content-type" || lower == "accept" {
            continue;
        }
        let sensitive = matches!(
            lower.as_str(),
            "authorization"
                | "x-api-key"
                | "api-key"
                | "x-goog-api-key"
                | "cookie"
                | "proxy-authorization"
        );
        if sensitive && out.get(custom.header_key.trim()).is_some() {
            continue;
        }
        let value = strip_client_header_placeholders(&custom.header_value);
        if let (Ok(name), Ok(val)) = (
            HeaderName::from_bytes(custom.header_key.trim().as_bytes()),
            HeaderValue::from_str(&value),
        ) {
            out.insert(name, val);
        }
    }
    out
}

pub(crate) fn strip_client_header_placeholders(value: &str) -> String {
    let mut out = String::new();
    let mut rest = value;
    while let Some(index) = rest.find("{client_header:") {
        out.push_str(&rest[..index]);
        let after = &rest[index + "{client_header:".len()..];
        if let Some(end) = after.find('}') {
            rest = &after[end + 1..];
        } else {
            out.push_str(&rest[index..]);
            return out;
        }
    }
    out.push_str(rest);
    out
}

pub struct ProbeAttempt {
    pub result: ChannelProbeResult,
    pub incompatible: bool,
}

pub async fn run_probe_attempt(
    client: &reqwest::Client,
    channel: &ChannelConfig,
    key: &str,
    target_protocol: i32,
    base: &ChannelProbeResult,
) -> Result<ProbeAttempt, ProbeError> {
    let mut attempt = base.clone();
    attempt.protocol = target_protocol;
    attempt.status_code = 0;
    attempt.ok = false;
    attempt.message.clear();
    attempt.latency_ms = 0;
    let mut body = build_probe_request_body(&base.model, target_protocol, false)
        .map_err(|e| ProbeError::new(400, format!("failed to build probe request: {}", sanitize_probe_message(&e, &[key]))))?;
    apply_param_overrides(channel, &mut body).map_err(|e| {
        ProbeError::new(
            400,
            format!("failed to apply channel config: {}", sanitize_probe_message(&e, &[key])),
        )
    })?;
    let Some(proto) = protocol_bit_to_proto(target_protocol) else {
        return Err(ProbeError::new(400, format!("invalid protocol {target_protocol}")));
    };
    let url = build_upstream_url(channel, proto);
    let headers = build_probe_headers(channel, key, target_protocol);
    let payload = serde_json::to_vec(&body).unwrap_or_else(|_| b"{}".to_vec());
    let started = Instant::now();
    let response = client.post(&url).headers(headers).body(payload).send().await;
    attempt.latency_ms = started.elapsed().as_millis() as i64;
    attempt.checked_at = now_rfc3339();
    let response = match response {
        Ok(r) => r,
        Err(e) => {
            if e.is_timeout() {
                attempt.message = "probe request timed out".into();
            } else {
                attempt.message = sanitize_probe_message(
                    &format!("probe request failed: {e}"),
                    &[key],
                );
            }
            return Ok(ProbeAttempt {
                result: attempt,
                incompatible: false,
            });
        }
    };
    let status = response.status();
    let status_code = status.as_u16();
    let text = response.text().await.unwrap_or_default();
    attempt.status_code = status_code;
    if status.is_success() {
        attempt.ok = true;
        attempt.message.clear();
        return Ok(ProbeAttempt {
            result: attempt,
            incompatible: false,
        });
    }
    let snippet = sanitize_probe_message(&text, &[key]);
    let mut message = format!("upstream responded {}", status_text(status));
    if !snippet.is_empty() {
        message.push_str(": ");
        message.push_str(&snippet);
    }
    attempt.message = sanitize_probe_message(&message, &[key]);
    let incompatible = is_protocol_incompatibility_status(status_code, &text);
    Ok(ProbeAttempt {
        result: attempt,
        incompatible,
    })
}

pub async fn probe_channel_model(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
    key_name: &str,
    protocol: i32,
) -> Result<ChannelProbeResult, ProbeError> {
    let mut result = ChannelProbeResult {
        ok: false,
        channel_id,
        model: model_name.trim().to_string(),
        key_name: key_name.trim().to_string(),
        protocol: 0,
        status_code: 0,
        latency_ms: 0,
        message: String::new(),
        checked_at: now_rfc3339(),
    };
    if channel_id <= 0 {
        return Err(ProbeError::new(400, "channel id is required"));
    }
    if result.model.is_empty() {
        return Err(ProbeError::new(400, "model is required"));
    }
    let channel = crate::op::channel::get(state, channel_id)
        .map_err(|_| ProbeError::new(404, "channel not found"))?;
    let detail = crate::op::channel::detail_get(state, channel_id)
        .map_err(|_| ProbeError::new(404, "channel not found"))?;
    if !detail.models.iter().any(|m| m == &result.model) {
        return Err(ProbeError::new(
            404,
            format!("channel model {:?} not found", result.model),
        ));
    }
    let keys_by_name: std::collections::HashMap<String, ChannelKeyConfig> = detail
        .keys
        .iter()
        .cloned()
        .map(|k| (k.name.clone(), k))
        .collect();
    if !result.key_name.is_empty() {
        let Some(key) = keys_by_name.get(&result.key_name) else {
            return Err(ProbeError::new(
                404,
                format!("channel key {:?} not found", result.key_name),
            ));
        };
        if !key.enabled {
            return Err(ProbeError::new(
                400,
                format!("channel key {:?} is disabled", result.key_name),
            ));
        }
    }
    let mut selected_grant: Option<ChannelGrantConfig> = None;
    let mut selected_key: Option<ChannelKeyConfig> = None;
    let mut model_has_grant = false;
    for grant in &detail.grants {
        if grant.model_name != result.model {
            continue;
        }
        model_has_grant = true;
        if !result.key_name.is_empty() && grant.key_name != result.key_name {
            continue;
        }
        let Some(key) = keys_by_name.get(&grant.key_name) else {
            continue;
        };
        if !key.enabled {
            continue;
        }
        selected_grant = Some(grant.clone());
        selected_key = Some(key.clone());
        break;
    }
    let (Some(grant), Some(key_cfg)) = (selected_grant, selected_key) else {
        if !model_has_grant {
            return Err(ProbeError::new(
                400,
                format!("channel model {:?} has no grant", result.model),
            ));
        }
        if !result.key_name.is_empty() {
            return Err(ProbeError::new(
                400,
                format!(
                    "channel model {:?} has no grant for key {:?}",
                    result.model, result.key_name
                ),
            ));
        }
        return Err(ProbeError::new(
            400,
            format!("channel model {:?} has no enabled grant", result.model),
        ));
    };
    result.key_name = key_cfg.name.clone();
    let first_protocol = if protocol != 0 {
        if protocol & (protocol - 1) != 0 || !is_probe_protocol(protocol) {
            return Err(ProbeError::new(400, format!("invalid protocol {protocol}")));
        }
        if grant.protocols & protocol == 0 {
            return Err(ProbeError::new(
                400,
                format!("channel grant does not support protocol {protocol}"),
            ));
        }
        if protocol == PROBE_BIT_IMAGE {
            return Err(ProbeError::new(400, "image protocol probe is not supported"));
        }
        protocol
    } else {
        let selected = select_probe_protocol(grant.protocols);
        if selected == 0 {
            return Err(ProbeError::new(400, "channel grant supports no protocol"));
        }
        if selected == PROBE_BIT_IMAGE {
            result.protocol = selected;
            return Err(ProbeError::new(400, "image protocol probe is not supported"));
        }
        selected
    };
    result.protocol = first_protocol;
    let channel_key = ChannelKey {
        id: 0,
        channel_id,
        config: key_cfg.clone(),
        stats: StatsMetrics::default(),
    };
    let client = crate::op::channel::resolve_http_client_async(state, &channel, Some(&channel_key))
        .await
        .map_err(|e| {
            ProbeError::new(
                400,
                format!(
                    "failed to resolve upstream client: {}",
                    sanitize_probe_message(&e, &[&key_cfg.key])
                ),
            )
        })?
        .0;
    let candidates = build_probe_protocol_candidates(first_protocol, grant.protocols);
    let mut last = result.clone();
    let deadline = tokio::time::Instant::now() + PROBE_TIMEOUT;
    for (idx, candidate) in candidates.iter().enumerate() {
        let remaining = deadline.saturating_duration_since(tokio::time::Instant::now());
        if remaining.is_zero() {
            last = result.clone();
            last.protocol = *candidate;
            last.message = "probe request timed out".into();
            last.checked_at = now_rfc3339();
            break;
        }
        let attempt = match tokio::time::timeout(
            remaining,
            run_probe_attempt(&client, &channel.config, &key_cfg.key, *candidate, &result),
        )
        .await
        {
            Ok(Ok(a)) => a,
            Ok(Err(e)) => return Err(e),
            Err(_) => ProbeAttempt {
                result: ChannelProbeResult {
                    protocol: *candidate,
                    message: "probe request timed out".into(),
                    checked_at: now_rfc3339(),
                    ..result.clone()
                },
                incompatible: false,
            },
        };
        last = attempt.result.clone();
        if last.ok {
            return Ok(last);
        }
        let next = candidates.get(idx + 1).copied().unwrap_or(0);
        let cross_auth_fallback = next != 0
            && (last.status_code == 401 || last.status_code == 403)
            && ((*candidate == PROBE_BIT_ANTHROPIC && next != PROBE_BIT_ANTHROPIC)
                || (*candidate != PROBE_BIT_ANTHROPIC
                    && next == PROBE_BIT_ANTHROPIC
                    && grant.protocols & PROBE_BIT_ANTHROPIC != 0));
        if !attempt.incompatible && !cross_auth_fallback {
            return Ok(last);
        }
    }
    Ok(last)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn protocol_selection_and_candidates() {
        assert_eq!(select_probe_protocol(PROBE_BIT_CHAT | PROBE_BIT_ANTHROPIC), PROBE_BIT_CHAT);
        assert_eq!(select_probe_protocol(PROBE_BIT_RESPONSE), PROBE_BIT_RESPONSE);
        assert_eq!(select_probe_protocol(PROBE_BIT_IMAGE), PROBE_BIT_IMAGE);
        assert_eq!(select_probe_protocol(0), 0);
        let c = build_probe_protocol_candidates(PROBE_BIT_ANTHROPIC, PROBE_BIT_ANTHROPIC | PROBE_BIT_RESPONSE);
        assert_eq!(c[0], PROBE_BIT_ANTHROPIC);
        assert_eq!(c.len(), 3);
        assert!(c.contains(&PROBE_BIT_CHAT) && c.contains(&PROBE_BIT_RESPONSE));
        assert!(is_probe_protocol(PROBE_BIT_IMAGE));
        assert!(!is_probe_protocol(3));
    }

    #[test]
    fn probe_headers_strip_client_placeholders_and_keep_json_headers() {
        let channel = ChannelConfig {
            custom_header: vec![
                CustomHeader {
                    header_key: "X-Trace".into(),
                    header_value: "abc-{client_header:X-Client-Id}".into(),
                },
                CustomHeader {
                    header_key: "Content-Type".into(),
                    header_value: "text/plain".into(),
                },
                CustomHeader {
                    header_key: "Authorization".into(),
                    header_value: "Bearer evil".into(),
                },
            ],
            ..Default::default()
        };
        let headers = build_probe_headers(&channel, "secret", PROBE_BIT_CHAT);
        assert_eq!(headers.get("x-trace").and_then(|v| v.to_str().ok()), Some("abc-"));
        assert_eq!(
            headers.get("content-type").and_then(|v| v.to_str().ok()),
            Some("application/json")
        );
        assert_eq!(
            headers.get("authorization").and_then(|v| v.to_str().ok()),
            Some("Bearer secret")
        );
    }

    #[test]
    fn incompatibility_status_and_sanitizing() {
        assert!(is_protocol_incompatibility_status(404, ""));
        assert!(is_protocol_incompatibility_status(400, "unsupported endpoint /v1/messages"));
        assert!(!is_protocol_incompatibility_status(500, "unsupported endpoint"));
        assert_eq!(
            sanitize_probe_message("bad key sk-secret here", &["sk-secret"]),
            "bad key [redacted] here"
        );
    }
}
