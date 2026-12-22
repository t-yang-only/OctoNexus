//! Cockpit Tools capability benchmark runner with local strict grading and aggregation.

use std::time::{Duration, Instant};

use chrono::{SecondsFormat, Utc};
use futures_util::stream::{self, StreamExt};
use serde_json::{json, Value};
use tokio::time::timeout;

use super::capability_catalog::{catalog, case_by_id, is_manual_case};
use super::capability_grader::grade_capability_reply;
use super::capability_types::*;
use super::history::random_id;
use super::runner::{fingerprint_endpoint, normalize_effort, resolve_target, truncate_utf8};
use crate::db::models::*;
use crate::relay::probe::{
    apply_param_overrides, build_probe_protocol_candidates, is_protocol_incompatibility_status,
    message_indicates_protocol_incompatibility, protocol_bit_to_proto, sanitize_probe_message,
    ProbeError, PROBE_BIT_ANTHROPIC,
};
use crate::relay::transformer::Protocol;
use crate::state::AppState;

const CASE_TIMEOUT: Duration = Duration::from_secs(180);
const CASE_CONCURRENCY: usize = 3;
const RESPONSE_LIMIT: usize = 4 * 1024 * 1024;
const STORED_REPLY_CAP: usize = 64 * 1024;
const MAX_PROMPT_CHARS: usize = 100_000;

#[derive(Clone)]
struct CaseSpec {
    entry: CapabilityCatalogCase,
    prompt: String,
    custom: bool,
    graded: bool,
}

struct CapabilityHttpError {
    status: u16,
    message: String,
}

struct CapabilityReply {
    reply: String,
    model: String,
    id: String,
    usage: Option<CapabilityUsage>,
}

pub async fn run_capability_benchmark(
    state: &AppState,
    request: CapabilityRunRequest,
) -> Result<CapabilityResult, ProbeError> {
    let started_at = Utc::now();
    let model = request.model.trim().to_string();
    let key_name = request.key_name.trim().to_string();
    let effort = normalize_effort(&request.effort);
    let custom_prompt = request.custom_prompt.trim().to_string();
    let mut result = CapabilityResult {
        id: random_id(),
        batch_id: if request.batch_id.trim().is_empty() {
            random_id()
        } else {
            request.batch_id.trim().to_string()
        },
        channel_id: request.channel_id,
        channel_name: String::new(),
        key_name,
        model,
        protocol: request.protocol,
        effort: effort.clone().unwrap_or_default(),
        case_ids: Vec::new(),
        custom_prompt: custom_prompt.clone(),
        status: "failed".into(),
        started_at: started_at.to_rfc3339_opts(SecondsFormat::Nanos, true),
        finished_at: String::new(),
        duration_ms: 0,
        aggregate: CapabilityAggregate::default(),
        cases: Vec::new(),
        error: String::new(),
    };
    if result.channel_id <= 0 {
        return Err(ProbeError::new(400, "channel id is required"));
    }
    if result.model.is_empty() {
        return Err(ProbeError::new(400, "model is required"));
    }
    let catalog_data = catalog().map_err(|error| ProbeError::new(500, error))?;
    let selected_ids: Vec<String> = if request.case_ids.is_empty() {
        catalog_data.default_case_ids.clone()
    } else {
        request.case_ids.clone()
    };
    let mut seen = Vec::new();
    let mut specs: Vec<CaseSpec> = Vec::new();
    for raw_id in selected_ids {
        let id = raw_id.trim().to_string();
        if id.is_empty() || seen.contains(&id) {
            continue;
        }
        let Some(entry) = case_by_id(&id) else {
            return Err(ProbeError::new(400, format!("unknown capability case {id:?}")));
        };
        seen.push(id.clone());
        let custom = entry.custom;
        let prompt = if custom {
            if custom_prompt.is_empty() {
                return Err(ProbeError::new(
                    400,
                    "custom prompt is required for the custom case",
                ));
            }
            if custom_prompt.chars().count() > MAX_PROMPT_CHARS {
                return Err(ProbeError::new(400, "custom prompt is too long"));
            }
            custom_prompt.clone()
        } else {
            if entry.prompt.chars().count() > MAX_PROMPT_CHARS {
                return Err(ProbeError::new(400, "capability case prompt is too long"));
            }
            entry.prompt.clone()
        };
        let graded = !is_manual_case(&entry);
        specs.push(CaseSpec {
            entry,
            prompt,
            custom,
            graded,
        });
        result.case_ids.push(id);
    }
    if specs.is_empty() {
        return Err(ProbeError::new(
            400,
            "at least one capability case is required",
        ));
    }

    let target = resolve_target(
        state,
        result.channel_id,
        &result.model,
        &result.key_name,
        request.protocol as i32,
    )?;
    result.channel_name = target.channel.config.name.clone();
    result.key_name = target.key.name.clone();
    let channel_key = ChannelKey {
        id: 0,
        channel_id: result.channel_id,
        config: target.key.clone(),
        stats: Default::default(),
    };
    let (client, _exclusive) = crate::op::channel::resolve_http_client_async(
        state,
        &target.channel,
        Some(&channel_key),
    )
    .await
    .map_err(|error| {
        ProbeError::new(
            400,
            format!(
                "failed to resolve upstream client: {}",
                sanitize_probe_message(&error, &[&target.key.key])
            ),
        )
    })?;
    let delivery = catalog_data.delivery_instructions.clone();
    // Validate channel param overrides once before spending upstream requests.
    {
        let Some(protocol) = protocol_bit_to_proto(target.first) else {
            return Err(ProbeError::new(400, "unsupported protocol"));
        };
        let mut probe_body = capability_body(protocol, &result.model, "", effort.as_deref(), &delivery);
        apply_param_overrides(&target.channel.config, &mut probe_body).map_err(|error| {
            ProbeError::new(
                400,
                format!(
                    "failed to apply channel config: {}",
                    sanitize_probe_message(&error, &[&target.key.key])
                ),
            )
        })?;
    }
    let protocols: Vec<i32> = build_probe_protocol_candidates(target.first, target.grant.protocols)
        .into_iter()
        .filter(|bit| protocol_bit_to_proto(*bit).is_some())
        .collect();

    let channel_config = target.channel.config.clone();
    let key_config = target.key.clone();
    let grant_config = target.grant.clone();
    let delivered = delivery.clone();
    let model_name = result.model.clone();
    let effort_value = effort.clone();
    let results: Vec<(usize, CapabilityCaseResult, Option<i32>)> = stream::iter(
        specs.into_iter().enumerate(),
    )
    .map(|(index, spec)| {
        let client = client.clone();
        let channel = channel_config.clone();
        let key = key_config.clone();
        let grant = grant_config.clone();
        let protocols = protocols.clone();
        let delivery = delivered.clone();
        let model_name = model_name.clone();
        let effort = effort_value.clone();
        async move {
            let (case_result, used) = run_capability_case(
                &client,
                &channel,
                &key,
                &model_name,
                effort.as_deref(),
                &delivery,
                &protocols,
                &grant,
                spec,
            )
            .await;
            (index, case_result, used)
        }
    })
    .buffer_unordered(CASE_CONCURRENCY)
    .collect()
    .await;
    let mut sorted = results;
    sorted.sort_by_key(|(index, _, _)| *index);
    let mut used_protocol = 0i32;
    result.cases = Vec::with_capacity(sorted.len());
    for (_, case_result, used) in sorted {
        if used_protocol == 0 {
            if let Some(bit) = used {
                used_protocol = bit;
            }
        }
        result.cases.push(case_result);
    }
    let finished_at = Utc::now();
    result.finished_at = finished_at.to_rfc3339_opts(SecondsFormat::Nanos, true);
    result.duration_ms = (finished_at - started_at).num_milliseconds();
    result.protocol = used_protocol
        .max(0)
        .try_into()
        .unwrap_or(0);
    if result.protocol == 0 {
        result.protocol = protocols.first().copied().unwrap_or(0) as u8;
    }
    result.aggregate = aggregate_capability_results(&result.cases);
    if result.aggregate.completed_cases == 0 {
        result.status = "failed".into();
        result.error = "所有题目均未完成".into();
        if let Some(first_error) = result
            .cases
            .iter()
            .find(|item| !item.error.is_empty())
            .map(|item| item.error.clone())
        {
            result.error = first_error;
        }
    } else {
        result.status = "completed".into();
    }
    Ok(result)
}

#[allow(clippy::too_many_arguments)]
async fn run_capability_case(
    client: &reqwest::Client,
    channel: &ChannelConfig,
    key: &ChannelKeyConfig,
    model: &str,
    effort: Option<&str>,
    delivery: &str,
    protocols: &[i32],
    grant: &ChannelGrantConfig,
    spec: CaseSpec,
) -> (CapabilityCaseResult, Option<i32>) {
    let started = Instant::now();
    let mut result = CapabilityCaseResult {
        case_id: spec.entry.id.clone(),
        suite: spec.entry.suite.clone(),
        label_key: spec.entry.label_key.clone(),
        prompt: if spec.custom { spec.prompt.clone() } else { String::new() },
        graded: spec.graded,
        status: "failed".into(),
        ..Default::default()
    };
    if protocols.is_empty() {
        result.error = "no supported chat protocol".into();
        result.duration_ms = started.elapsed().as_millis() as i64;
        return (result, None);
    }
    let mut last_error: Option<CapabilityHttpError> = None;
    for (index, bit) in protocols.iter().copied().enumerate() {
        let Some(protocol) = protocol_bit_to_proto(bit) else {
            continue;
        };
        match request_capability_reply(
            client,
            channel,
            key,
            protocol,
            model,
            effort,
            delivery,
            &spec.prompt,
        )
        .await
        {
            Ok(reply) => {
                result.status = "completed".into();
                result.reply = truncate_utf8(&reply.reply, STORED_REPLY_CAP);
                result.response_model = reply.model;
                result.response_id = reply.id;
                result.usage = reply.usage;
                if spec.graded {
                    result.score = grade_capability_reply(&spec.entry, &reply.reply);
                }
                result.duration_ms = started.elapsed().as_millis() as i64;
                return (result, Some(bit));
            }
            Err(error) => {
                let next = protocols.get(index + 1).copied().unwrap_or(0);
                let fallback = next != 0
                    && should_fallback(error.status, &error.message, bit, next, grant.protocols);
                last_error = Some(error);
                if !fallback {
                    break;
                }
            }
        }
    }
    result.duration_ms = started.elapsed().as_millis() as i64;
    result.error = last_error
        .map(|error| sanitize_probe_message(&error.message, &[&key.key]))
        .unwrap_or_else(|| "no supported chat protocol".into());
    (result, None)
}

fn should_fallback(
    status: u16,
    message: &str,
    current: i32,
    next: i32,
    declared: i32,
) -> bool {
    if status != 0 {
        let body = message
            .trim()
            .strip_prefix(&format!("HTTP {status}"))
            .unwrap_or("")
            .trim_start_matches(':')
            .trim();
        if is_protocol_incompatibility_status(status, body) {
            return true;
        }
        if status == 401 || status == 403 {
            let current_anthropic = current == PROBE_BIT_ANTHROPIC;
            let next_anthropic = next == PROBE_BIT_ANTHROPIC;
            if current_anthropic && !next_anthropic {
                return true;
            }
            if !current_anthropic && next_anthropic && declared & PROBE_BIT_ANTHROPIC != 0 {
                return true;
            }
        }
        return false;
    }
    message_indicates_protocol_incompatibility(message)
}

fn capability_body(
    protocol: Protocol,
    model: &str,
    prompt: &str,
    effort: Option<&str>,
    delivery: &str,
) -> Value {
    match protocol {
        Protocol::OpenAIChat => {
            let mut messages = Vec::new();
            if !delivery.trim().is_empty() {
                messages.push(json!({"role": "system", "content": delivery}));
            }
            messages.push(json!({"role": "user", "content": prompt}));
            let mut body = json!({"model": model, "messages": messages, "stream": false});
            if let Some(effort) = effort {
                body["reasoning_effort"] = json!(effort);
            }
            body
        }
        Protocol::OpenAIResponse => {
            let mut body = json!({
                "model": model,
                "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": prompt}]}],
                "instructions": delivery,
                "store": false,
                "stream": false
            });
            if let Some(effort) = effort {
                body["reasoning"] = json!({"effort": effort});
            }
            body
        }
        Protocol::Anthropic => {
            let mut body = json!({
                "model": model,
                "system": delivery,
                "messages": [{"role": "user", "content": prompt}],
                "max_tokens": 8192,
                "stream": false
            });
            if let Some(effort) = effort {
                if effort == "none" {
                    body["thinking"] = json!({"type": "disabled"});
                } else {
                    body["thinking"] = json!({"type": "adaptive"});
                    body["output_config"] = json!({"effort": effort});
                }
            }
            body
        }
    }
}

fn strip_client_header_placeholders(value: &str) -> String {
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

fn capability_headers(channel: &ChannelConfig, key: &str, protocol: Protocol) -> reqwest::header::HeaderMap {
    let mut headers = reqwest::header::HeaderMap::new();
    headers.insert(
        reqwest::header::CONTENT_TYPE,
        reqwest::header::HeaderValue::from_static("application/json"),
    );
    headers.insert(
        reqwest::header::ACCEPT,
        reqwest::header::HeaderValue::from_static("application/json"),
    );
    if protocol == Protocol::Anthropic {
        if let Ok(value) = reqwest::header::HeaderValue::from_str(key) {
            headers.insert("x-api-key", value);
        }
        headers.insert(
            "anthropic-version",
            reqwest::header::HeaderValue::from_static("2023-06-01"),
        );
    } else if let Ok(value) = reqwest::header::HeaderValue::from_str(&format!("Bearer {key}")) {
        headers.insert(reqwest::header::AUTHORIZATION, value);
    }
    for custom in &channel.custom_header {
        let name = custom.header_key.trim();
        if name.is_empty() {
            continue;
        }
        let lower = name.to_ascii_lowercase();
        if lower == "content-type" || lower == "accept" {
            continue;
        }
        let sensitive = matches!(
            lower.as_str(),
            "authorization" | "x-api-key" | "api-key" | "x-goog-api-key" | "cookie" | "proxy-authorization"
        );
        if sensitive && headers.get(name).is_some() {
            continue;
        }
        let value = strip_client_header_placeholders(&custom.header_value);
        if let (Ok(header_name), Ok(header_value)) = (
            reqwest::header::HeaderName::from_bytes(name.as_bytes()),
            reqwest::header::HeaderValue::from_str(&value),
        ) {
            headers.insert(header_name, header_value);
        }
    }
    headers
}

async fn read_limited_response(mut response: reqwest::Response) -> Result<Vec<u8>, String> {
    let mut bytes = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(|e| e.without_url().to_string())? {
        if bytes.len() + chunk.len() > RESPONSE_LIMIT {
            return Err("upstream response is too large".into());
        }
        bytes.extend_from_slice(&chunk);
    }
    Ok(bytes)
}

#[allow(clippy::too_many_arguments)]
async fn request_capability_reply(
    client: &reqwest::Client,
    channel: &ChannelConfig,
    key: &ChannelKeyConfig,
    protocol: Protocol,
    model: &str,
    effort: Option<&str>,
    delivery: &str,
    prompt: &str,
) -> Result<CapabilityReply, CapabilityHttpError> {
    let mut body = capability_body(protocol, model, prompt, effort, delivery);
    apply_param_overrides(channel, &mut body).map_err(|error| CapabilityHttpError {
        status: 0,
        message: sanitize_probe_message(&error, &[&key.key]),
    })?;
    let payload = serde_json::to_vec(&body).map_err(|error| CapabilityHttpError {
        status: 0,
        message: format!("encode request: {error}"),
    })?;
    let url = fingerprint_endpoint(channel, protocol);
    let headers = capability_headers(channel, &key.key, protocol);
    let response_result = timeout(CASE_TIMEOUT, async {
        let response = client
            .post(&url)
            .headers(headers)
            .header(reqwest::header::CONTENT_TYPE, "application/json")
            .body(payload)
            .send()
            .await
            .map_err(|error| {
                if error.is_timeout() {
                    "upstream request timed out".to_string()
                } else {
                    sanitize_probe_message(
                        &format!("request failed: {}", error.without_url()),
                        &[&key.key],
                    )
                }
            })?;
        let status = response.status();
        let content_type = response
            .headers()
            .get(reqwest::header::CONTENT_TYPE)
            .and_then(|value| value.to_str().ok())
            .unwrap_or("")
            .to_ascii_lowercase();
        let raw = read_limited_response(response).await.map_err(|error| {
            sanitize_probe_message(&error, &[&key.key])
        })?;
        Ok::<(reqwest::StatusCode, String, Vec<u8>), String>((status, content_type, raw))
    })
    .await
    .map_err(|_| CapabilityHttpError {
        status: 0,
        message: "upstream request timed out".into(),
    })?
    .map_err(|message| CapabilityHttpError { status: 0, message })?;
    let (status, content_type, raw) = response_result;
    if !status.is_success() {
        let mut message = extract_capability_error_message(&raw);
        if message.is_empty() {
            message = status
                .canonical_reason()
                .unwrap_or("upstream error")
                .to_string();
        }
        let message = sanitize_probe_message(&message, &[&key.key]);
        return Err(CapabilityHttpError {
            status: status.as_u16(),
            message: format!("HTTP {}: {}", status.as_u16(), message),
        });
    }
    if content_type.contains("text/event-stream") {
        return Err(CapabilityHttpError {
            status: 0,
            message: "upstream returned SSE for a non-streaming request".into(),
        });
    }
    let value: Value = serde_json::from_slice(&raw).map_err(|_| CapabilityHttpError {
        status: 0,
        message: "upstream returned invalid JSON".into(),
    })?;
    let error_message = extract_capability_success_error(&value);
    if !error_message.is_empty() {
        return Err(CapabilityHttpError {
            status: 0,
            message: sanitize_probe_message(&error_message, &[&key.key]),
        });
    }
    let mut reply = extract_capability_reply(&value, protocol);
    if reply.reply.is_empty() && reply.model.is_empty() && reply.id.is_empty() && reply.usage.is_none() {
        if let Some(data) = value.get("data").filter(|data| data.is_object()) {
            reply = extract_capability_reply(data, protocol);
        }
    }
    Ok(reply)
}

fn extract_capability_error_message(raw: &[u8]) -> String {
    let Ok(value) = serde_json::from_slice::<Value>(raw) else {
        return String::new();
    };
    let message = extract_capability_error_message_value(&value);
    if message.is_empty() {
        String::from_utf8_lossy(raw).trim().chars().take(512).collect()
    } else {
        message
    }
}

fn extract_capability_error_message_value(value: &Value) -> String {
    let error = value.get("error").filter(|error| !error.is_null());
    if let Some(error) = error {
        if let Some(message) = error.as_str() {
            if !message.trim().is_empty() {
                return message.to_string();
            }
        }
        if let Some(message) = error.get("message").and_then(Value::as_str) {
            if !message.trim().is_empty() {
                return message.to_string();
            }
        }
    }
    for key in ["message", "detail"] {
        if let Some(message) = value.get(key).and_then(Value::as_str) {
            if !message.trim().is_empty() {
                return message.to_string();
            }
        }
    }
    String::new()
}

fn extract_capability_success_error(value: &Value) -> String {
    let Some(error) = value.get("error").filter(|error| !error.is_null()) else {
        return String::new();
    };
    if let Some(message) = error.as_str() {
        return message.trim().to_string();
    }
    error
        .get("message")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim()
        .to_string()
}

fn extract_capability_reply(value: &Value, protocol: Protocol) -> CapabilityReply {
    let mut reply = CapabilityReply {
        reply: String::new(),
        model: value
            .get("model")
            .or_else(|| value.get("response_model"))
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string(),
        id: value
            .get("id")
            .or_else(|| value.get("response_id"))
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string(),
        usage: None,
    };
    match protocol {
        Protocol::OpenAIChat => {
            let content = value
                .get("choices")
                .and_then(|choices| choices.get(0))
                .and_then(|choice| choice.get("message"))
                .and_then(|message| message.get("content"));
            match content {
                Some(Value::String(text)) => reply.reply = text.clone(),
                Some(Value::Array(parts)) => {
                    reply.reply = parts
                        .iter()
                        .filter_map(|part| part.get("text").and_then(Value::as_str))
                        .collect::<String>();
                }
                _ => {}
            }
            if reply.reply.is_empty() {
                if let Some(refusal) = value
                    .get("choices")
                    .and_then(|choices| choices.get(0))
                    .and_then(|choice| choice.get("message"))
                    .and_then(|message| message.get("refusal"))
                    .and_then(Value::as_str)
                {
                    reply.reply = refusal.to_string();
                }
            }
        }
        Protocol::OpenAIResponse => {
            let mut text = String::new();
            if let Some(items) = value.get("output").and_then(Value::as_array) {
                for item in items {
                    if item.get("type").and_then(Value::as_str) != Some("message") {
                        continue;
                    }
                    if let Some(parts) = item.get("content").and_then(Value::as_array) {
                        for part in parts {
                            if part.get("type").and_then(Value::as_str) == Some("output_text") {
                                if let Some(segment) = part.get("text").and_then(Value::as_str) {
                                    text.push_str(segment);
                                }
                            }
                        }
                    }
                }
            }
            if text.is_empty() {
                if let Some(segment) = value.get("output_text").and_then(Value::as_str) {
                    text.push_str(segment);
                }
            }
            reply.reply = text;
        }
        Protocol::Anthropic => {
            let mut text = String::new();
            if let Some(blocks) = value.get("content").and_then(Value::as_array) {
                for block in blocks {
                    if block.get("type").and_then(Value::as_str) == Some("text") {
                        if let Some(segment) = block.get("text").and_then(Value::as_str) {
                            text.push_str(segment);
                        }
                    }
                }
            }
            reply.reply = text;
        }
    }
    if let Some(usage) = value.get("usage").filter(|usage| usage.is_object()) {
        let input = usage
            .get("prompt_tokens")
            .and_then(Value::as_i64)
            .filter(|value| *value != 0)
            .or_else(|| usage.get("input_tokens").and_then(Value::as_i64))
            .unwrap_or(0);
        let output = usage
            .get("completion_tokens")
            .and_then(Value::as_i64)
            .filter(|value| *value != 0)
            .or_else(|| usage.get("output_tokens").and_then(Value::as_i64))
            .unwrap_or(0);
        let total = usage
            .get("total_tokens")
            .and_then(Value::as_i64)
            .filter(|value| *value != 0)
            .unwrap_or(input + output);
        if input != 0 || output != 0 || total != 0 {
            reply.usage = Some(CapabilityUsage {
                input_tokens: input,
                output_tokens: output,
                total_tokens: total,
            });
        }
    }
    reply
}

fn capability_verdict(score: f64) -> &'static str {
    if score >= 0.85 {
        "excellent"
    } else if score >= 0.65 {
        "good"
    } else if score >= 0.40 {
        "average"
    } else if score >= 0.20 {
        "weak"
    } else {
        "poor"
    }
}

fn aggregate_capability_results(cases: &[CapabilityCaseResult]) -> CapabilityAggregate {
    let mut aggregate = CapabilityAggregate {
        total_cases: cases.len() as i64,
        ..Default::default()
    };
    let mut order: Vec<String> = ["IFEval", "SimpleBench", "LiveBench", "Cockpit", "Manual"]
        .iter()
        .map(|suite| suite.to_string())
        .collect();
    let mut categories: std::collections::HashMap<String, CapabilityCategory> = order
        .iter()
        .map(|suite| {
            (
                suite.clone(),
                CapabilityCategory {
                    suite: suite.clone(),
                    ..Default::default()
                },
            )
        })
        .collect();
    for item in cases {
        let entry = case_by_id(&item.case_id);
        let suite = entry
            .as_ref()
            .map(|entry| entry.suite.clone())
            .unwrap_or_else(|| item.suite.clone());
        let suite = if suite.is_empty() { "Unknown".into() } else { suite };
        let manual = entry
            .as_ref()
            .map(is_manual_case)
            .unwrap_or(!item.graded);
        if !categories.contains_key(&suite) {
            order.push(suite.clone());
            categories.insert(
                suite.clone(),
                CapabilityCategory {
                    suite: suite.clone(),
                    ..Default::default()
                },
            );
        }
        let category = categories.entry(suite).or_default();
        category.total_cases += 1;
        if manual {
            category.manual_cases += 1;
            aggregate.manual_cases += 1;
        }
        if item.status == "completed" {
            aggregate.completed_cases += 1;
            category.completed_cases += 1;
        } else {
            aggregate.failed_cases += 1;
            category.failed_cases += 1;
        }
        if !manual && item.status == "completed" {
            if let Some(score) = &item.score {
                aggregate.graded_cases += 1;
                category.graded_cases += 1;
                category.passed_checks += score.passed;
                category.total_checks += score.total;
                aggregate.passed_checks += score.passed;
                aggregate.total_checks += score.total;
                for check in &score.checks {
                    if check.dimension == "format" {
                        category.format_total += 1;
                        aggregate.format_total += 1;
                        if check.passed {
                            category.format_passed += 1;
                            aggregate.format_passed += 1;
                        }
                    } else {
                        category.answer_total += 1;
                        aggregate.answer_total += 1;
                        if check.passed {
                            category.answer_passed += 1;
                            aggregate.answer_passed += 1;
                        }
                    }
                }
                match score.status.as_str() {
                    "passed" => {
                        aggregate.passed_cases += 1;
                        category.passed_cases += 1;
                    }
                    "partial" => {
                        aggregate.partial_cases += 1;
                        category.partial_cases += 1;
                    }
                    "invalid" => {
                        aggregate.invalid_cases += 1;
                        category.invalid_cases += 1;
                    }
                    "tooLong" => {
                        aggregate.too_long_cases += 1;
                        category.too_long_cases += 1;
                    }
                    _ => {
                        aggregate.failed_score_cases += 1;
                        category.failed_score_cases += 1;
                    }
                }
            }
        }
    }
    for suite in order {
        let Some(mut category) = categories.remove(&suite) else {
            continue;
        };
        if category.total_cases == 0 {
            continue;
        }
        if category.total_checks > 0 {
            let score = category.passed_checks as f64 / category.total_checks as f64;
            category.score = Some(score);
            category.verdict = capability_verdict(score).into();
        } else if category.manual_cases > 0 && category.completed_cases > 0 {
            category.verdict = "manual_only".into();
        } else {
            category.verdict = "unavailable".into();
        }
        aggregate.categories.push(category);
    }
    if aggregate.total_checks > 0 {
        let score = aggregate.passed_checks as f64 / aggregate.total_checks as f64;
        aggregate.score = Some(score);
        aggregate.verdict = capability_verdict(score).into();
    } else if aggregate.manual_cases > 0 && aggregate.completed_cases > 0 {
        aggregate.verdict = "manual_only".into();
    } else {
        aggregate.verdict = "unavailable".into();
    }
    aggregate
}
