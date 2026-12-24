//! Concurrent-capacity probing mirroring `internal/relay/concurrency_probe.go`.

use std::time::{Duration, Instant};

use serde::Serialize;

use crate::db::models::*;
use crate::relay::probe::{
    apply_param_overrides, build_probe_body_with_prompt, build_probe_headers,
    build_probe_protocol_candidates, is_probe_protocol, is_protocol_incompatibility_status,
    now_rfc3339, protocol_bit_to_proto, sanitize_probe_message, select_probe_protocol,
    status_text, ProbeError, PROBE_BIT_ANTHROPIC, PROBE_BIT_CHAT, PROBE_BIT_IMAGE,
    PROBE_BIT_RESPONSE,
};
use crate::relay::transformer::build_upstream_url;
use crate::state::AppState;

const CONCURRENCY_PROBE_DEFAULT_MAX: i32 = 10;
const CONCURRENCY_PROBE_HARD_MAX: i32 = 64;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(25);
const BASELINE_PAUSE: Duration = Duration::from_millis(800);
const CONFIRM_COOLDOWN: Duration = Duration::from_secs(2);

#[derive(Debug, Clone, Default, Serialize)]
pub struct ChannelConcurrencyProbeWave {
    pub concurrency: i32,
    pub succeeded: i32,
    pub rate_limited: i32,
    pub failed: i32,
    pub avg_latency_ms: i64,
    pub max_latency_ms: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub sample_error: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct ChannelConcurrencyProbeResult {
    pub ok: bool,
    pub channel_id: i32,
    pub model: String,
    pub key_name: String,
    pub protocol: i32,
    pub max_probe: i32,
    pub recommended_concurrency: i32,
    pub reached_ceiling: bool,
    pub elapsed_ms: i64,
    pub message: String,
    pub waves: Vec<ChannelConcurrencyProbeWave>,
    pub checked_at: String,
}

#[derive(Debug, Clone, Default)]
pub struct ConcurrencyProbeInput {
    pub channel_id: i32,
    pub channel: Option<ChannelConfig>,
    pub key: String,
    pub key_name: String,
    pub model: String,
    pub protocol: i32,
    pub max_probe: i32,
}

fn is_non_chat_model_name(name: &str) -> bool {
    let lower = name.trim().to_ascii_lowercase();
    if lower.is_empty() {
        return true;
    }
    let kws = [
        "dall-e", "dalle", "gpt-image", "flux", "midjourney", "imagen", "ideogram",
        "stable-diffusion", "sdxl", "sd3", "cogview", "wanx", "kolors", "recraft",
        "seedream", "jimeng", "kandinsky", "playground-v", "-image", "_image", "/image", "image-",
        "sora", "veo", "kling", "runway", "luma", "vidu", "seedance", "cogvideo", "hailuo", "video",
        "whisper", "tts", "transcribe", "speech", "audio", "realtime", "sensevoice", "cosyvoice",
        "embedding", "embed", "bge-", "rerank", "moderation", "ocr",
    ];
    kws.iter().any(|kw| lower.contains(kw))
}

fn score_cheap_chat_model(name: &str) -> i32 {
    let lower = name.trim().to_ascii_lowercase();
    if is_non_chat_model_name(&lower) {
        return -1000;
    }
    let mut score = 100;
    if lower.contains("deepseek") {
        if lower.contains("chat") || lower.contains("v3") || lower.contains("v2") {
            score += 90;
        } else if !lower.contains("r1") && !lower.contains("reasoner") {
            score += 70;
        } else {
            score += 15;
        }
    }
    for cheap in [
        "flash-lite", "flash", "nano", "mini", "haiku", "turbo", "lite", "air", "fast",
        "qwen-turbo", "qwen-plus", "glm-4-flash", "glm-4.5-air", "doubao-lite", "kimi-k2", "minimax",
    ] {
        if lower.contains(cheap) {
            score += 55;
            break;
        }
    }
    for small in ["-3b", "-4b", "-7b", "-8b", "-9b", "-14b"] {
        if lower.contains(small) {
            score += 30;
            break;
        }
    }
    for pricey in [
        "opus", "o1", "o3", "ultra", "max", "thinking", "reasoner", "-r1", "pro-preview",
        "405b", "codex",
    ] {
        if lower.contains(pricey) {
            score -= 45;
        }
    }
    score
}

fn select_preferred_model(models: &[String]) -> String {
    let mut best_name = String::new();
    let mut best_score = -1;
    for name in models {
        let score = score_cheap_chat_model(name);
        if score > best_score {
            best_score = score;
            best_name = name.clone();
        }
    }
    best_name
}

fn non_image_protocols(protocols: i32) -> i32 {
    protocols & (PROBE_BIT_CHAT | PROBE_BIT_RESPONSE | PROBE_BIT_ANTHROPIC)
}

struct Target {
    channel: Channel,
    key: ChannelKeyConfig,
    model: String,
    declared: i32,
}

async fn resolve_target(state: &AppState, input: &ConcurrencyProbeInput) -> Result<Target, ProbeError> {
    let inline_key = input.key.trim();
    if let Some(cfg) = &input.channel {
        if !inline_key.is_empty() {
            let mut cfg = cfg.clone();
            cfg.base_url = cfg.base_url.trim().to_string();
            cfg.channel_proxy = cfg.channel_proxy.trim().to_string();
            cfg.param_override = cfg.param_override.trim().to_string();
            if cfg.base_url.is_empty() {
                return Err(ProbeError::new(400, "channel base url is required"));
            }
            let model_name = input.model.trim().to_string();
            if model_name.is_empty() {
                return Err(ProbeError::new(400, "model is required for concurrency probe"));
            }
            let key_name = if input.key_name.trim().is_empty() {
                "default".to_string()
            } else {
                input.key_name.trim().to_string()
            };
            let declared = if input.protocol == 0 {
                PROBE_BIT_CHAT | PROBE_BIT_RESPONSE | PROBE_BIT_ANTHROPIC
            } else {
                input.protocol
            };
            let channel = Channel::from_config(input.channel_id, cfg.clone());
            let key = ChannelKeyConfig {
                name: key_name,
                key: inline_key.to_string(),
                enabled: true,
                ..Default::default()
            };
            return Ok(Target {
                channel,
                key,
                model: model_name,
                declared,
            });
        }
    }
    if input.channel_id <= 0 {
        return Err(ProbeError::new(
            400,
            "channel id or inline channel config is required",
        ));
    }
    let channel = crate::op::channel::get(state, input.channel_id)
        .map_err(|_| ProbeError::new(404, "channel not found"))?;
    let detail = crate::op::channel::detail_get(state, input.channel_id)
        .map_err(|_| ProbeError::new(404, "channel not found"))?;
    let key_name = input.key_name.trim();
    let mut selected_key: Option<ChannelKeyConfig> = None;
    for k in &detail.keys {
        if !key_name.is_empty() {
            if k.name == key_name {
                selected_key = Some(k.clone());
                break;
            }
        } else if k.enabled {
            selected_key = Some(k.clone());
            break;
        }
    }
    let key = match selected_key {
        Some(k) => k,
        None => {
            if !key_name.is_empty() {
                return Err(ProbeError::new(
                    404,
                    format!("channel key {key_name:?} not found"),
                ));
            }
            return Err(ProbeError::new(400, "channel has no enabled key"));
        }
    };
    if key.key.trim().is_empty() {
        return Err(ProbeError::new(
            400,
            format!("channel key {:?} is empty", key.name),
        ));
    }
    let mut model_name = input.model.trim().to_string();
    let mut declared = 0i32;
    if !model_name.is_empty() {
        if !detail.models.iter().any(|m| m == &model_name) {
            return Err(ProbeError::new(
                404,
                format!("channel model {model_name:?} not found"),
            ));
        }
        for grant in &detail.grants {
            if grant.model_name == model_name && grant.key_name == key.name {
                declared = grant.protocols;
                break;
            }
        }
    } else {
        let mut granted_models = Vec::new();
        let mut protocols_by_model = std::collections::HashMap::new();
        for grant in &detail.grants {
            if grant.key_name != key.name {
                continue;
            }
            if non_image_protocols(grant.protocols) == 0 {
                continue;
            }
            protocols_by_model.insert(grant.model_name.clone(), grant.protocols);
            granted_models.push(grant.model_name.clone());
        }
        let mut picked = select_preferred_model(&granted_models);
        if !picked.is_empty() {
            declared = *protocols_by_model.get(&picked).unwrap_or(&0);
        } else {
            picked = select_preferred_model(&detail.models);
        }
        if picked.is_empty() {
            return Err(ProbeError::new(
                400,
                "channel has no chat model available for concurrency probe",
            ));
        }
        model_name = picked;
    }
    if declared == 0 {
        declared = PROBE_BIT_CHAT | PROBE_BIT_RESPONSE | PROBE_BIT_ANTHROPIC;
    }
    Ok(Target {
        channel,
        key,
        model: model_name,
        declared,
    })
}

fn resolve_first_protocol(explicit: i32, declared: i32) -> Result<i32, ProbeError> {
    if explicit != 0 {
        if explicit & (explicit - 1) != 0 || !is_probe_protocol(explicit) {
            return Err(ProbeError::new(400, format!("invalid protocol {explicit}")));
        }
        if explicit == PROBE_BIT_IMAGE {
            return Err(ProbeError::new(
                400,
                "image protocol concurrency probe is not supported",
            ));
        }
        return Ok(explicit);
    }
    let first = select_probe_protocol(non_image_protocols(declared));
    if first == 0 {
        if declared & PROBE_BIT_IMAGE != 0 {
            return Err(ProbeError::new(
                400,
                "image protocol concurrency probe is not supported",
            ));
        }
        return Ok(PROBE_BIT_CHAT);
    }
    Ok(first)
}

struct PreparedRequest {
    url: String,
    headers: axum::http::HeaderMap,
    body: Vec<u8>,
}

fn prepare_request(
    channel: &ChannelConfig,
    key: &str,
    model_name: &str,
    protocol: i32,
) -> Result<PreparedRequest, ProbeError> {
    let proto = protocol_bit_to_proto(protocol)
        .ok_or_else(|| ProbeError::new(400, format!("unsupported probe protocol {protocol}")))?;
    let mut body = build_probe_body_with_prompt(
        model_name,
        protocol,
        "Count from 1 to 25 separated by spaces.",
        64,
        true,
    )
    .map_err(|e| ProbeError::new(400, format!("failed to build probe request: {}", sanitize_probe_message(&e, &[key]))))?;
    apply_param_overrides(channel, &mut body).map_err(|e| {
        ProbeError::new(
            400,
            format!("failed to apply channel config: {}", sanitize_probe_message(&e, &[key])),
        )
    })?;
    let url = build_upstream_url(channel, proto);
    let mut headers = build_probe_headers(channel, key, protocol);
    headers.insert(
        axum::http::header::ACCEPT,
        axum::http::HeaderValue::from_static("text/event-stream, application/json"),
    );
    headers.insert(
        axum::http::header::CACHE_CONTROL,
        axum::http::HeaderValue::from_static("no-cache"),
    );
    let body = serde_json::to_vec(&body).unwrap_or_else(|_| b"{}".to_vec());
    Ok(PreparedRequest { url, headers, body })
}

fn is_rate_limit_status_or_body(status: u16, body: &str) -> bool {
    if matches!(status, 429 | 503 | 529) {
        return true;
    }
    let lower = body.to_ascii_lowercase();
    [
        "rate limit", "rate_limit", "ratelimit", "too many requests", "concurrency",
        "并发", "限流", "请求过于频繁", "overloaded",
    ]
    .iter()
    .any(|kw| lower.contains(kw))
}

#[derive(Default)]
struct WorkerOutcome {
    success: bool,
    rate_limited: bool,
    failed: bool,
    latency_ms: i64,
    message: String,
    incompatible: bool,
}

async fn run_worker(
    client: &reqwest::Client,
    req: &PreparedRequest,
    key: &str,
) -> WorkerOutcome {
    let started = Instant::now();
    let send = client
        .post(&req.url)
        .headers(req.headers.clone())
        .body(req.body.clone())
        .send();
    let resp = match tokio::time::timeout(REQUEST_TIMEOUT, send).await {
        Ok(Ok(r)) => r,
        Ok(Err(e)) => {
            return WorkerOutcome {
                failed: true,
                latency_ms: started.elapsed().as_millis() as i64,
                message: sanitize_probe_message(&format!("probe request failed: {e}"), &[key]),
                ..Default::default()
            };
        }
        Err(_) => {
            return WorkerOutcome {
                failed: true,
                latency_ms: started.elapsed().as_millis() as i64,
                message: "probe request timed out".into(),
                ..Default::default()
            };
        }
    };
    let status = resp.status();
    let status_code = status.as_u16();
    if status.is_success() {
        // Read up to a small first chunk to confirm streaming admission, then release.
        let mut stream = resp.bytes_stream();
        use futures_util::StreamExt;
        let _ = tokio::time::timeout(Duration::from_secs(10), stream.next()).await;
        return WorkerOutcome {
            success: true,
            latency_ms: started.elapsed().as_millis() as i64,
            ..Default::default()
        };
    }
    let body = resp.text().await.unwrap_or_default();
    let latency_ms = started.elapsed().as_millis() as i64;
    let snippet = sanitize_probe_message(&body.chars().take(4096).collect::<String>(), &[key]);
    let mut message = format!("upstream responded {}", status_text(status));
    if !snippet.is_empty() {
        message.push_str(": ");
        message.push_str(&snippet);
    }
    let rate_limited = is_rate_limit_status_or_body(status_code, &body);
    WorkerOutcome {
        rate_limited,
        failed: !rate_limited,
        latency_ms,
        message: sanitize_probe_message(&message, &[key]),
        incompatible: is_protocol_incompatibility_status(status_code, &body),
        ..Default::default()
    }
}

async fn run_wave(
    client: &reqwest::Client,
    req: &PreparedRequest,
    key: &str,
    concurrency: i32,
) -> (ChannelConcurrencyProbeWave, bool) {
    let n = concurrency.max(1) as usize;
    let futures = (0..n).map(|_| run_worker(client, req, key));
    let outcomes = futures_util::future::join_all(futures).await;
    let mut wave = ChannelConcurrencyProbeWave {
        concurrency,
        ..Default::default()
    };
    let mut single_incompatible = false;
    let mut total_latency = 0i64;
    for (i, item) in outcomes.iter().enumerate() {
        total_latency += item.latency_ms;
        if item.latency_ms > wave.max_latency_ms {
            wave.max_latency_ms = item.latency_ms;
        }
        if i == 0 && concurrency == 1 {
            single_incompatible = item.incompatible;
        }
        if item.success {
            wave.succeeded += 1;
        } else if item.rate_limited {
            wave.rate_limited += 1;
            if wave.sample_error.is_empty() && !item.message.is_empty() {
                wave.sample_error = item.message.clone();
            }
        } else if item.failed {
            wave.failed += 1;
            if wave.sample_error.is_empty() && !item.message.is_empty() {
                wave.sample_error = item.message.clone();
            }
        }
    }
    if concurrency > 0 {
        wave.avg_latency_ms = total_latency / concurrency as i64;
    }
    (wave, single_incompatible)
}

pub async fn probe_channel_key_concurrency(
    state: &AppState,
    input: &ConcurrencyProbeInput,
) -> Result<ChannelConcurrencyProbeResult, ProbeError> {
    let started = Instant::now();
    let max_probe = if input.max_probe <= 0 {
        CONCURRENCY_PROBE_DEFAULT_MAX
    } else if input.max_probe > CONCURRENCY_PROBE_HARD_MAX {
        CONCURRENCY_PROBE_HARD_MAX
    } else {
        input.max_probe
    };
    let mut result = ChannelConcurrencyProbeResult {
        ok: false,
        channel_id: input.channel_id,
        model: input.model.trim().to_string(),
        key_name: input.key_name.trim().to_string(),
        protocol: 0,
        max_probe,
        recommended_concurrency: 0,
        reached_ceiling: false,
        elapsed_ms: 0,
        message: String::new(),
        waves: Vec::new(),
        checked_at: now_rfc3339(),
    };
    let target = resolve_target(state, input).await?;
    result.model = target.model.clone();
    result.key_name = target.key.name.clone();
    let first_protocol = resolve_first_protocol(input.protocol, target.declared)?;
    result.protocol = first_protocol;
    let full_key = ChannelKey {
        id: 0,
        channel_id: input.channel_id,
        config: target.key.clone(),
        stats: StatsMetrics::default(),
    };
    let client = crate::op::channel::resolve_http_client_async(state, &target.channel, Some(&full_key))
        .await
        .map_err(|e| {
            ProbeError::new(
                400,
                format!(
                    "failed to resolve upstream client: {}",
                    sanitize_probe_message(&e, &[&target.key.key])
                ),
            )
        })?
        .0;
    let candidates = build_probe_protocol_candidates(first_protocol, target.declared);
    let mut winning_protocol = first_protocol;
    let mut winning_req: Option<PreparedRequest> = None;
    let mut baseline_wave = ChannelConcurrencyProbeWave::default();
    let mut baseline_ok = false;
    for candidate in &candidates {
        let req = prepare_request(&target.channel.config, &target.key.key, &target.model, *candidate)?;
        let (wave, single_incompatible) = run_wave(&client, &req, &target.key.key, 1).await;
        winning_protocol = *candidate;
        winning_req = Some(req);
        baseline_wave = wave;
        if baseline_wave.succeeded == 1 {
            baseline_ok = true;
            break;
        }
        if !single_incompatible {
            break;
        }
    }
    result.protocol = winning_protocol;
    result.waves.push(baseline_wave.clone());
    if !baseline_ok {
        result.ok = false;
        result.recommended_concurrency = 0;
        result.message = if baseline_wave.sample_error.is_empty() {
            "baseline probe failed".into()
        } else {
            baseline_wave.sample_error.clone()
        };
        result.elapsed_ms = started.elapsed().as_millis() as i64;
        result.checked_at = now_rfc3339();
        return Ok(result);
    }
    result.ok = true;
    if max_probe <= 1 {
        result.recommended_concurrency = 1;
        result.reached_ceiling = true;
        result.elapsed_ms = started.elapsed().as_millis() as i64;
        result.checked_at = now_rfc3339();
        return Ok(result);
    }
    tokio::time::sleep(BASELINE_PAUSE).await;
    let Some(req) = winning_req.as_ref() else {
        return Ok(result);
    };
    let (burst_wave, _) = run_wave(&client, req, &target.key.key, max_probe).await;
    result.waves.push(burst_wave.clone());
    if burst_wave.succeeded >= max_probe {
        result.recommended_concurrency = max_probe;
        result.reached_ceiling = true;
        result.elapsed_ms = started.elapsed().as_millis() as i64;
        result.checked_at = now_rfc3339();
        return Ok(result);
    }
    let observed = burst_wave.succeeded;
    if observed <= 1 {
        result.recommended_concurrency = 1;
        result.reached_ceiling = false;
        if observed == 0 && !burst_wave.sample_error.is_empty() {
            result.message = burst_wave.sample_error.clone();
        }
        result.elapsed_ms = started.elapsed().as_millis() as i64;
        result.checked_at = now_rfc3339();
        return Ok(result);
    }
    tokio::time::sleep(CONFIRM_COOLDOWN).await;
    let (confirm_wave, _) = run_wave(&client, req, &target.key.key, observed).await;
    result.waves.push(confirm_wave.clone());
    if confirm_wave.succeeded >= observed {
        result.recommended_concurrency = observed;
    } else if confirm_wave.succeeded >= 1 {
        result.recommended_concurrency = confirm_wave.succeeded;
    } else {
        result.recommended_concurrency = 1;
        if !confirm_wave.sample_error.is_empty() {
            result.message = confirm_wave.sample_error.clone();
        }
    }
    result.reached_ceiling = false;
    result.elapsed_ms = started.elapsed().as_millis() as i64;
    result.checked_at = now_rfc3339();
    Ok(result)
}


#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn model_scoring_prefers_cheap_chat_models() {
        assert!(is_non_chat_model_name("gpt-image-2"));
        assert!(is_non_chat_model_name("text-embedding-3-large"));
        assert!(!is_non_chat_model_name("deepseek-chat"));
        let models = vec![
            "gpt-4o".to_string(),
            "deepseek-chat".to_string(),
            "gpt-image-2".to_string(),
        ];
        assert_eq!(select_preferred_model(&models), "deepseek-chat");
    }

    #[test]
    fn first_protocol_validation() {
        assert!(resolve_first_protocol(PROBE_BIT_IMAGE, PROBE_BIT_CHAT).is_err());
        assert!(resolve_first_protocol(3, PROBE_BIT_CHAT).is_err());
        assert_eq!(resolve_first_protocol(0, PROBE_BIT_ANTHROPIC).unwrap(), PROBE_BIT_ANTHROPIC);
        assert_eq!(resolve_first_protocol(0, 0).unwrap(), PROBE_BIT_CHAT);
    }
}
