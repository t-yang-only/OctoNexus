//! Dubias model fingerprint runner backed by saved channel credentials.

use std::collections::HashMap;
use std::time::{Duration, Instant};

use chrono::{SecondsFormat, Utc};
use serde_json::{json, Value};

use super::dubias_core::{self as core, Detector};
use super::history::random_id;
use super::stream::{self, Api, Reply};
use super::types::{
    FingerprintCandidate, FingerprintResult, FingerprintRunRequest, FingerprintSample,
};
use crate::db::models::*;
use crate::relay::probe::{
    apply_param_overrides, build_probe_headers, build_probe_protocol_candidates,
    is_probe_protocol, is_protocol_incompatibility_status, message_indicates_protocol_incompatibility,
    sanitize_probe_message, select_probe_protocol, ProbeError, PROBE_BIT_ANTHROPIC, PROBE_BIT_CHAT,
    PROBE_BIT_IMAGE, PROBE_BIT_RESPONSE,
};
use crate::relay::transformer::Protocol;
use crate::state::AppState;

const SAMPLE_RAW_LIMIT: usize = 8 * 1024;

pub(crate) fn normalize_effort(raw: &str) -> Option<String> {
    let value = raw.trim();
    if value.is_empty() || value.eq_ignore_ascii_case("default") {
        return None;
    }
    Some(value.chars().take(32).collect())
}

pub(crate) fn fingerprint_endpoint(channel: &ChannelConfig, protocol: Protocol) -> String {
    let base = channel.base_url.trim_end_matches('/');
    let raw = match protocol {
        Protocol::OpenAIChat => channel.openai_chat_completion_path.trim(),
        Protocol::OpenAIResponse => channel.openai_response_path.trim(),
        Protocol::Anthropic => channel.anthropic_message_path.trim(),
    };
    let path = if raw.is_empty() {
        match protocol {
            Protocol::OpenAIChat => "/v1/chat/completions",
            Protocol::OpenAIResponse => "/v1/responses",
            Protocol::Anthropic => "/v1/messages",
        }
    } else {
        raw
    };
    if path.starts_with("http://") || path.starts_with("https://") {
        path.to_string()
    } else if path.starts_with('/') {
        format!("{base}{path}")
    } else {
        format!("{base}/{path}")
    }
}

fn body(api: Api, model: &str, prompt: &str, effort: Option<&str>) -> Value {
    match api {
        Api::Responses => {
            let mut b = json!({
                "model": model,
                "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": prompt}]}],
                "stream": true,
                "store": false
            });
            if let Some(effort) = effort {
                b["reasoning"] = json!({"effort": effort});
            }
            b
        }
        Api::Chat => {
            let mut b = json!({
                "model": model,
                "messages": [{"role": "user", "content": prompt}],
                "stream": true,
                "stream_options": {"include_usage": true}
            });
            if let Some(effort) = effort {
                b["reasoning_effort"] = json!(effort);
            }
            b
        }
        Api::Anthropic => {
            let mut b = json!({
                "model": model,
                "messages": [{"role": "user", "content": prompt}],
                "stream": true,
                "max_tokens": 8192
            });
            if let Some(effort) = effort {
                if effort == "none" {
                    b["thinking"] = json!({"type": "disabled"});
                } else {
                    b["thinking"] = json!({"type": "adaptive"});
                    b["output_config"] = json!({"effort": effort});
                }
            }
            b
        }
    }
}

fn api_for_bit(bit: i32) -> Option<(Api, Protocol)> {
    match bit {
        PROBE_BIT_CHAT => Some((Api::Chat, Protocol::OpenAIChat)),
        PROBE_BIT_RESPONSE => Some((Api::Responses, Protocol::OpenAIResponse)),
        PROBE_BIT_ANTHROPIC => Some((Api::Anthropic, Protocol::Anthropic)),
        _ => None,
    }
}

pub(crate) fn truncate_utf8(text: &str, limit: usize) -> String {
    if text.len() <= limit {
        return text.to_string();
    }
    let mut cut = limit;
    while cut > 0 && !text.is_char_boundary(cut) {
        cut -= 1;
    }
    format!("{}…", &text[..cut])
}

fn median(mut values: Vec<f64>) -> Option<f64> {
    if values.is_empty() {
        return None;
    }
    values.sort_by(f64::total_cmp);
    let n = values.len();
    Some((values[(n - 1) / 2] + values[n / 2]) / 2.0)
}

fn http_status(message: &str) -> u16 {
    let trimmed = message.trim();
    let Some(rest) = trimmed.strip_prefix("HTTP ") else {
        return 0;
    };
    let digits: String = rest.chars().take_while(|c| c.is_ascii_digit()).collect();
    digits.parse::<u16>().unwrap_or(0)
}

fn should_fallback(
    replies: &[Reply],
    current: i32,
    next: i32,
    declared: i32,
) -> bool {
    if replies.iter().any(|r| r.error.is_none()) {
        return false;
    }
    for reply in replies {
        let Some(error) = reply.error.as_deref() else {
            continue;
        };
        let status = http_status(error);
        if status != 0 {
            let body = error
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
            continue;
        }
        if message_indicates_protocol_incompatibility(error) {
            return true;
        }
    }
    false
}

pub(crate) struct ResolvedTarget {
    pub(crate) channel: Channel,
    pub(crate) key: ChannelKeyConfig,
    pub(crate) grant: ChannelGrantConfig,
    pub(crate) first: i32,
}

pub(crate) fn resolve_target(
    state: &AppState,
    channel_id: i32,
    model: &str,
    key_name: &str,
    requested: i32,
) -> Result<ResolvedTarget, ProbeError> {
    let channel = crate::op::channel::get(state, channel_id)
        .map_err(|_| ProbeError::new(404, "channel not found"))?;
    let detail = crate::op::channel::detail_get(state, channel_id)
        .map_err(|_| ProbeError::new(404, "channel not found"))?;
    if !detail.models.iter().any(|m| m == model) {
        return Err(ProbeError::new(
            404,
            format!("channel model {:?} not found", model),
        ));
    }
    let keys_by_name: HashMap<String, ChannelKeyConfig> = detail
        .keys
        .iter()
        .cloned()
        .map(|k| (k.name.clone(), k))
        .collect();
    if !key_name.is_empty() {
        let Some(key) = keys_by_name.get(key_name) else {
            return Err(ProbeError::new(
                404,
                format!("channel key {:?} not found", key_name),
            ));
        };
        if !key.enabled {
            return Err(ProbeError::new(
                400,
                format!("channel key {:?} is disabled", key_name),
            ));
        }
    }
    let mut selected_grant = None;
    let mut selected_key = None;
    let mut model_has_grant = false;
    for grant in &detail.grants {
        if grant.model_name != model {
            continue;
        }
        model_has_grant = true;
        if !key_name.is_empty() && grant.key_name != key_name {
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
    let (Some(grant), Some(key)) = (selected_grant, selected_key) else {
        if !model_has_grant {
            return Err(ProbeError::new(
                400,
                format!("channel model {:?} has no grant", model),
            ));
        }
        if !key_name.is_empty() {
            return Err(ProbeError::new(
                400,
                format!("channel model {:?} has no grant for key {:?}", model, key_name),
            ));
        }
        return Err(ProbeError::new(
            400,
            format!("channel model {:?} has no enabled grant", model),
        ));
    };
    let first = if requested != 0 {
        if requested & (requested - 1) != 0 || !is_probe_protocol(requested) {
            return Err(ProbeError::new(400, format!("invalid protocol {requested}")));
        }
        if grant.protocols & requested == 0 {
            return Err(ProbeError::new(
                400,
                format!("channel grant does not support protocol {requested}"),
            ));
        }
        if requested == PROBE_BIT_IMAGE {
            return Err(ProbeError::new(
                400,
                "image protocol fingerprint is not supported",
            ));
        }
        requested
    } else {
        let selected = select_probe_protocol(grant.protocols);
        if selected == 0 {
            return Err(ProbeError::new(400, "channel grant supports no protocol"));
        }
        if selected == PROBE_BIT_IMAGE {
            return Err(ProbeError::new(
                400,
                "image protocol fingerprint is not supported",
            ));
        }
        selected
    };
    Ok(ResolvedTarget {
        channel,
        key,
        grant,
        first,
    })
}

async fn run_attempt(
    client: &reqwest::Client,
    channel: &ChannelConfig,
    key: &ChannelKeyConfig,
    model: &str,
    effort: Option<&str>,
    protocol_bit: i32,
    challenge: &core::Challenge,
) -> Reply {
    let failed = |message: String| Reply {
        error: Some(message),
        ..Default::default()
    };
    let Some((api, protocol)) = api_for_bit(protocol_bit) else {
        return failed("unsupported protocol".into());
    };
    let url = fingerprint_endpoint(channel, protocol);
    let mut request_body = body(api, model, &challenge.prompt, effort);
    if let Err(error) = apply_param_overrides(channel, &mut request_body) {
        return failed(sanitize_probe_message(&error, &[&key.key]));
    }
    let mut headers = build_probe_headers(channel, &key.key, protocol_bit);
    headers.insert(
        reqwest::header::ACCEPT,
        reqwest::header::HeaderValue::from_static("text/event-stream"),
    );
    let started = Instant::now();
    let response = match tokio::time::timeout(
        Duration::from_secs(120),
        client.post(&url).headers(headers).json(&request_body).send(),
    )
    .await
    {
        Ok(Ok(response)) => response,
        Ok(Err(error)) => {
            return failed(sanitize_probe_message(
                &format!("request failed: {}", error.without_url()),
                &[&key.key],
            ));
        }
        Err(_) => {
            return failed("fingerprint request timed out".into());
        }
    };
    stream::consume(
        response,
        api,
        Some(challenge.expected_count as usize),
        started,
        &key.key,
        |_| {},
    )
    .await
}

fn fill_result(
    result: &mut FingerprintResult,
    replies: &[Reply],
    challenges: &[core::Challenge],
    analysis: Option<&core::Analysis>,
    detector: &Detector,
) {
    let mut seen_models = Vec::new();
    let mut ttfts = Vec::new();
    let mut speeds = Vec::new();
    let mut speed_estimated = false;
    for (index, (challenge, reply)) in challenges.iter().zip(replies.iter()).enumerate() {
        let status = if reply.error.is_none() { "completed" } else { "failed" };
        if let Some(model) = reply.model.as_ref().filter(|m| !m.is_empty()) {
            if !seen_models.contains(model) {
                seen_models.push(model.clone());
            }
        }
        if let Some(ttft) = reply.ttft {
            ttfts.push(ttft as f64);
        }
        if let Some(speed) = reply.speed {
            speeds.push(speed);
            speed_estimated |= reply.estimated;
        }
        result.samples.push(FingerprintSample {
            index,
            status: status.to_string(),
            expected_count: challenge.expected_count as usize,
            accepted_count: reply.count,
            lang: Some(challenge.lang.clone()),
            prompt: Some(challenge.prompt.clone()),
            raw_reply: Some(truncate_utf8(&reply.raw, SAMPLE_RAW_LIMIT)),
            text: Some(reply.accepted_text.clone()),
            response_model: reply.model.clone().filter(|m| !m.is_empty()),
            response_id: reply.id.clone().filter(|id| !id.is_empty()),
            ttft_ms: reply.ttft,
            tokens_per_second: reply.speed,
            speed_estimated: reply.estimated,
            error: reply.error.clone(),
        });
    }
    result.response_models = seen_models;
    result.median_ttft_ms = median(ttfts).map(|v| v.round() as u64);
    result.median_tokens_per_second = median(speeds);
    result.speed_estimated = speed_estimated;

    let Some(analysis) = analysis else {
        result.status = "failed".into();
        result.error = replies
            .iter()
            .find_map(|r| r.error.clone())
            .or_else(|| Some("测试未能完成".into()));
        return;
    };
    result.status = "completed".into();
    result.decision = Some(match analysis.decision {
        core::Decision::Scored => "scored",
        core::Decision::Partial => "partial",
        core::Decision::Unscorable => "unscorable",
        core::Decision::NotModel => "not_model",
    }
    .to_string());
    result.probability_status = Some(match analysis.probability_status {
        core::ProbabilityStatus::Unavailable => "unavailable",
        core::ProbabilityStatus::ReferenceCalibrated => "reference_calibrated",
    }
    .to_string());
    if !analysis.results.is_empty() {
        result.prediction_id = Some(analysis.prediction.clone());
        result.prediction_name = Some(analysis.prediction_name.clone());
        result.family_prediction = Some(analysis.family_prediction.clone());
        result.family_prediction_name = Some(analysis.family_prediction_name.clone());
    }
    result.probability = analysis.probability;
    result.used_outputs = analysis.used_outputs;
    result.candidates = analysis
        .results
        .iter()
        .map(|candidate| FingerprintCandidate {
            model_id: candidate.model.clone(),
            name: candidate.display_name.clone(),
            family: candidate.family.clone(),
            score: candidate.score,
            probability: candidate.probability,
        })
        .collect();
    if let Some(sequence) = &analysis.sequence {
        result.sequence_autocorrelation = Some(sequence.autocorrelation);
        result.sequence_small_step_share = Some(sequence.small_step_share);
    }

    let claimed = detector.match_model(&result.model);
    if result.response_models.len() > 1 {
        result.warnings.push("response_model_changed".into());
    }
    if claimed.is_none() {
        result.warnings.push("claimed_model_unlisted".into());
    }
    if analysis.used_outputs < 3 {
        result.warnings.push("partial_samples".into());
    }
    if analysis.decision == core::Decision::Scored && analysis.probability.is_none() {
        result.warnings.push("calibration_unavailable".into());
    }
    if analysis.decision == core::Decision::NotModel {
        result.warnings.push("sequence_rejected".into());
    }
    let low_confidence = analysis.probability.is_none_or(|p| p < 0.75);
    if analysis.decision != core::Decision::NotModel
        && analysis.decision != core::Decision::Unscorable
        && claimed.is_some()
        && low_confidence
    {
        result.warnings.push("low_confidence".into());
    }
    let verdict = match (analysis.decision, claimed) {
        (core::Decision::NotModel, _) => "not_model",
        (core::Decision::Unscorable, _) => "unscorable",
        (_, None) => "unlisted",
        _ if low_confidence => "low_confidence",
        (_, Some((id, _))) if analysis.prediction == id => "match",
        (_, Some((_, family))) if analysis.family_prediction == family => "same_family",
        _ => "mismatch",
    };
    result.match_verdict = Some(verdict.to_string());
}

pub async fn run_fingerprint(
    state: &AppState,
    request: FingerprintRunRequest,
) -> Result<FingerprintResult, ProbeError> {
    let started_at = Utc::now();
    let model = request.model.trim().to_string();
    let key_name = request.key_name.trim().to_string();
    let effort = normalize_effort(&request.effort);
    let mut result = FingerprintResult {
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
        effort: effort.clone(),
        status: "failed".into(),
        started_at: started_at.to_rfc3339_opts(SecondsFormat::Nanos, true),
        finished_at: String::new(),
        duration_ms: 0,
        candidates: Vec::new(),
        response_models: Vec::new(),
        used_outputs: 0,
        samples: Vec::new(),
        warnings: Vec::new(),
        ..Default::default()
    };
    if result.channel_id <= 0 {
        return Err(ProbeError::new(400, "channel id is required"));
    }
    if result.model.is_empty() {
        return Err(ProbeError::new(400, "model is required"));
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

    let (detector, _status) = state
        .account_test
        .ensure()
        .await
        .map_err(|error| {
            ProbeError::new(
                503,
                format!(
                    "Dubias reference data unavailable: {}",
                    sanitize_probe_message(&error, &[&target.key.key])
                ),
            )
        })?;
    result.detector_built_at = Some(detector.built_at().to_string());
    result.detector_model_count = Some(detector.model_count());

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
    let protocols = build_probe_protocol_candidates(target.first, target.grant.protocols);
    let mut last_replies: Option<(i32, Vec<Reply>, Vec<core::Challenge>)> = None;
    for (index, protocol_bit) in protocols.iter().copied().enumerate() {
        let Some((_api, _protocol)) = api_for_bit(protocol_bit) else {
            continue;
        };
        let challenges = core::generate_challenges(3);
        let replies = futures_util::future::join_all(challenges.iter().map(|challenge| {
            run_attempt(
                &client,
                &target.channel.config,
                &target.key,
                &result.model,
                effort.as_deref(),
                protocol_bit,
                challenge,
            )
        }))
        .await;
        let has_success = replies.iter().any(|r| r.error.is_none());
        let all_failed = !has_success;
        last_replies = Some((protocol_bit, replies, challenges));
        if has_success {
            break;
        }
        let next = protocols.get(index + 1).copied().unwrap_or(0);
        if next == 0 {
            break;
        }
        let fallback = if all_failed {
            match last_replies.as_ref() {
                Some((_, replies, _)) => {
                    should_fallback(replies, protocol_bit, next, target.grant.protocols)
                }
                None => false,
            }
        } else {
            false
        };
        if !fallback {
            break;
        }
    }

    let finished_at = Utc::now();
    result.finished_at = finished_at.to_rfc3339_opts(SecondsFormat::Nanos, true);
    result.duration_ms = (finished_at - started_at).num_milliseconds();

    let Some((protocol_bit, replies, challenges)) = last_replies else {
        result.error = Some("no supported chat protocol".into());
        return Ok(result);
    };
    result.protocol = protocol_bit as u8;

    let accepted = replies.iter().filter(|r| r.error.is_none()).count();
    let analysis = if accepted == 0 {
        None
    } else {
        let outputs: Vec<core::Output> = challenges
            .iter()
            .zip(replies.iter())
            .map(|(challenge, reply)| core::Output {
                text: if reply.error.is_none() {
                    reply.accepted_text.clone()
                } else {
                    String::new()
                },
                expected_count: challenge.expected_count,
            })
            .collect();
        let scoring_detector = detector.clone();
        let analysis = tokio::task::spawn_blocking(move || scoring_detector.analyze(&outputs, false))
            .await
            .map_err(|error| ProbeError::new(500, format!("fingerprint scoring failed: {error}")))?;
        Some(analysis)
    };
    fill_result(
        &mut result,
        &replies,
        &challenges,
        analysis.as_ref(),
        detector.as_ref(),
    );
    Ok(result)
}
