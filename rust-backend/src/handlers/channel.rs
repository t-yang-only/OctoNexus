use axum::extract::{Path, State};
use axum::response::Response;
use axum::Json;
use crate::state::AppState;

pub async fn detail(State(state): State<std::sync::Arc<AppState>>, Path(id): Path<i32>) -> Response {
    match crate::op::channel::detail_get(&state, id) {
        Ok(d) => crate::resp::success(d),
        Err(_) => crate::resp::error(404, "channel not found"),
    }
}

pub async fn stats_list(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::channel::stats_list_with_proxy_state(&state))
}

pub async fn grants(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::channel::grant_candidates(&state))
}

pub async fn create(State(state): State<std::sync::Arc<AppState>>, Json(detail): Json<crate::db::models::ChannelDetail>) -> Response {
    match crate::op::channel::create(&state, detail).await {
        Ok(d) => {
            let _ = add_channel_model_prices(&state, &d.models).await;
            crate::resp::success(d)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update(State(state): State<std::sync::Arc<AppState>>, Json(detail): Json<crate::db::models::ChannelDetail>) -> Response {
    if detail.id == 0 {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    }
    let channel_id = detail.id;
    match crate::op::channel::update(&state, detail).await {
        Ok(d) => {
            crate::relay::protocol_compat::reset_channel(&state, channel_id);
            let _ = add_channel_model_prices(&state, &d.models).await;
            let _ = crate::op::llm::cleanup_ghosts(&state).await;
            crate::resp::success(d)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(serde::Deserialize)]
pub struct EnableInput { #[serde(default)] pub id: i32, #[serde(default)] pub enabled: bool }

pub async fn enable(State(state): State<std::sync::Arc<AppState>>, Json(req): Json<EnableInput>) -> Response {
    match crate::op::channel::set_enabled(&state, req.id, req.enabled).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn delete(State(state): State<std::sync::Arc<AppState>>, Path(id): Path<String>) -> Response {
    let Ok(id_num) = id.parse::<i32>() else { return crate::resp::error(400, crate::error::ERR_INVALID_PARAM); };
    match crate::op::channel::delete(&state, id_num).await {
        Ok(()) => {
            crate::relay::protocol_compat::reset_channel(&state, id_num);
            crate::resp::success_none()
        }
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(serde::Deserialize)]
pub struct FetchModelRequest {
    #[serde(default)]
    pub channel: crate::db::models::ChannelConfig,
    #[serde(default)]
    pub key: String,
}

#[derive(serde::Serialize, Default)]
pub struct FetchedModel {
    pub name: String,
    pub protocols: i32,
}

fn models_url(base_url: &str, protocol_path: &str) -> String {
    fn path_dir(p: &str) -> String {
        let trimmed = p.trim_end_matches('/');
        if trimmed.is_empty() {
            return ".".into();
        }
        match trimmed.rfind('/') {
            None => ".".into(),
            Some(0) => "/".into(),
            Some(i) => trimmed[..i].to_string(),
        }
    }
    let mut parent = path_dir(protocol_path);
    if parent.ends_with("/chat") {
        parent = path_dir(&parent);
    }
    if parent == "." || parent == "/" {
        parent.clear();
    }
    format!("{}{}/models", base_url.trim_end_matches('/'), parent)
}

async fn read_upstream_json(
    resp: reqwest::Response,
) -> Result<serde_json::Value, String> {
    let status = resp.status();
    if !status.is_success() {
        let body = resp.bytes().await.unwrap_or_default();
        let snippet: String = String::from_utf8_lossy(&body).chars().take(512).collect();
        let snippet = snippet.trim();
        if snippet.is_empty() {
            return Err(format!("upstream {}", status));
        }
        return Err(format!("upstream {}: {}", status, snippet));
    }
    resp.json::<serde_json::Value>()
        .await
        .map_err(|e| e.to_string())
}

fn apply_fetch_headers(
    mut builder: reqwest::RequestBuilder,
    channel: &crate::db::models::ChannelConfig,
) -> reqwest::RequestBuilder {
    for h in &channel.custom_header {
        if !h.header_key.is_empty() {
            builder = builder.header(h.header_key.trim(), h.header_value.clone());
        }
    }
    builder
}

async fn fetch_openai_models(
    client: &reqwest::Client,
    channel: &crate::db::models::ChannelConfig,
    key: &str,
    url: &str,
) -> Result<Vec<String>, String> {
    let builder = client
        .get(url)
        .header(reqwest::header::AUTHORIZATION, format!("Bearer {key}"));
    let builder = apply_fetch_headers(builder, channel);
    let resp = builder.send().await.map_err(|e| e.to_string())?;
    let payload = read_upstream_json(resp).await?;
    let mut out = Vec::new();
    if let Some(items) = payload.get("data").and_then(|v| v.as_array()) {
        for item in items {
            if let Some(id) = item.get("id").and_then(|v| v.as_str()) {
                out.push(id.to_string());
            }
        }
    }
    Ok(out)
}

async fn fetch_anthropic_models(
    client: &reqwest::Client,
    channel: &crate::db::models::ChannelConfig,
    key: &str,
    url: &str,
) -> Result<Vec<String>, String> {
    let mut all = Vec::new();
    let mut after_id = String::new();
    for _ in 0..100 {
        let mut target = url.to_string();
        if !after_id.is_empty() {
            let sep = if target.contains('?') { '&' } else { '?' };
            target = format!("{}{}after_id={}", target, sep, url::form_urlencoded::byte_serialize(after_id.as_bytes()).collect::<String>());
        }
        let builder = client
            .get(&target)
            .header("x-api-key", key)
            .header("anthropic-version", "2023-06-01");
        let builder = apply_fetch_headers(builder, channel);
        let resp = builder.send().await.map_err(|e| e.to_string())?;
        let payload = read_upstream_json(resp).await?;
        if let Some(items) = payload.get("data").and_then(|v| v.as_array()) {
            for item in items {
                if let Some(id) = item.get("id").and_then(|v| v.as_str()) {
                    all.push(id.to_string());
                }
            }
        }
        let has_more = payload.get("has_more").and_then(|v| v.as_bool()).unwrap_or(false);
        if !has_more {
            break;
        }
        after_id = payload
            .get("last_id")
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string();
        if after_id.is_empty() {
            break;
        }
    }
    Ok(all)
}

pub async fn fetch_model(
    State(state): State<std::sync::Arc<AppState>>,
    Json(request): Json<FetchModelRequest>,
) -> Response {
    if request.key.is_empty() {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    }
    let mut target = request.channel;
    target.base_url = target.base_url.trim().to_string();
    target.channel_proxy = target.channel_proxy.trim().to_string();
    target.match_regex = target.match_regex.trim().to_string();
    if target.base_url.is_empty() {
        return crate::resp::error(400, "channel base url is required");
    }
    let draft = crate::db::models::Channel::from_config(0, target.clone());
    let client = match crate::op::channel::resolve_http_client_async(&state, &draft, None).await {
        Ok((c, _)) => c,
        Err(e) => {
            return crate::resp::error(502, crate::proxy_mode::sanitize_proxy_text(&e, None, &[]));
        }
    };
    let openai_url = models_url(&target.base_url, &target.openai_response_path);
    let anthropic_url = models_url(&target.base_url, &target.anthropic_message_path);
    let (openai_res, anthropic_res) = tokio::join!(
        fetch_openai_models(&client, &target, &request.key, &openai_url),
        fetch_anthropic_models(&client, &target, &request.key, &anthropic_url),
    );
    let (openai_models, anthropic_models) = match (openai_res, anthropic_res) {
        (Err(oe), Err(ae)) => {
            return crate::resp::error(502, format!("openai: {oe}; anthropic: {ae}"));
        }
        (Ok(v), Err(_)) => (v, Vec::new()),
        (Err(_), Ok(v)) => (Vec::new(), v),
        (Ok(a), Ok(b)) => (a, b),
    };
    let channel_re = if target.match_regex.is_empty() {
        None
    } else {
        match fancy_regex::Regex::new(&target.match_regex) {
            Ok(re) => Some(re),
            Err(e) => return crate::resp::error(400, e.to_string()),
        }
    };
    let global_filter = state
        .setting_get_string(crate::settings::KEY_MODEL_FILTER)
        .unwrap_or_default();
    let global_re = if global_filter.is_empty() {
        None
    } else {
        match fancy_regex::Regex::new(&global_filter) {
            Ok(re) => Some(re),
            Err(e) => return crate::resp::error(400, e.to_string()),
        }
    };
    let matches = |name: &str| -> Result<bool, String> {
        if let Some(re) = &channel_re {
            if !re.is_match(name).map_err(|e| e.to_string())? {
                return Ok(false);
            }
        }
        if let Some(re) = &global_re {
            if !re.is_match(name).map_err(|e| e.to_string())? {
                return Ok(false);
            }
        }
        Ok(true)
    };
    let mut order: Vec<String> = Vec::new();
    let mut protocols: std::collections::HashMap<String, i32> = std::collections::HashMap::new();
    for name in openai_models {
        match matches(&name) {
            Ok(true) => {}
            Ok(false) => continue,
            Err(e) => return crate::resp::error(400, e),
        }
        if !protocols.contains_key(&name) {
            order.push(name.clone());
        }
        *protocols.entry(name).or_insert(0) |=
            crate::db::models::PROTOCOL_OPENAI_RESPONSE as i32;
    }
    for name in anthropic_models {
        match matches(&name) {
            Ok(true) => {}
            Ok(false) => continue,
            Err(e) => return crate::resp::error(400, e),
        }
        if !protocols.contains_key(&name) {
            order.push(name.clone());
        }
        *protocols.entry(name).or_insert(0) |=
            crate::db::models::PROTOCOL_ANTHROPIC_MESSAGE as i32;
    }
    let models: Vec<FetchedModel> = order
        .into_iter()
        .map(|name| FetchedModel {
            protocols: *protocols.get(&name).unwrap_or(&0),
            name,
        })
        .collect();
    crate::resp::success(models)
}

pub async fn balance(
    State(state): State<std::sync::Arc<AppState>>,
    uri: axum::http::Uri,
) -> Response {
    let Some(raw) = crate::handlers::setting::query_param(uri.query().unwrap_or(""), "channel_id") else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(channel_id) = raw.trim().parse::<i32>() else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    if channel_id <= 0 {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    }
    match crate::op::channel_balance::channel_balances(&state, channel_id).await {
        Ok(balances) => crate::resp::success(balances),
        Err(e) => {
            if e.contains("not found") {
                crate::resp::error(404, e)
            } else {
                crate::resp::error(502, e)
            }
        }
    }
}
#[derive(serde::Deserialize, Default)]
pub struct ChannelTestRequest {
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub key_name: String,
    #[serde(default)]
    pub protocol: u8,
}

pub async fn test_channel(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<ChannelTestRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if req.channel_id <= 0 || req.model.is_empty() {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    }
    match crate::relay::probe::probe_channel_model(
        &state,
        req.channel_id,
        &req.model,
        &req.key_name,
        req.protocol as i32,
    )
    .await
    {
        Ok(result) => crate::resp::success(result),
        Err(e) => crate::resp::error(e.status_code, e.message),
    }
}
#[derive(serde::Deserialize, Default)]
pub struct ChannelConcurrencyProbeRequest {
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub channel: Option<crate::db::models::ChannelConfig>,
    #[serde(default)]
    pub key: String,
    #[serde(default)]
    pub key_name: String,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub protocol: u8,
    #[serde(default)]
    pub max_probe: i32,
}

pub async fn probe_concurrency(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<ChannelConcurrencyProbeRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    let input = crate::relay::concurrency_probe::ConcurrencyProbeInput {
        channel_id: req.channel_id,
        channel: req.channel,
        key: req.key,
        key_name: req.key_name,
        model: req.model,
        protocol: req.protocol as i32,
        max_probe: req.max_probe,
    };
    match crate::relay::concurrency_probe::probe_channel_key_concurrency(&state, &input).await {
        Ok(result) => crate::resp::success(result),
        Err(e) => crate::resp::error(e.status_code, e.message),
    }
}

async fn add_channel_model_prices(state: &AppState, model_names: &[String]) -> Result<(), String> {
    let mut seen = std::collections::HashSet::new();
    let mut infos = Vec::new();
    for name in model_names {
        let lower = name.to_ascii_lowercase();
        if !seen.insert(lower.clone()) { continue; }
        let price = state.price.get_price(&lower).unwrap_or_default();
        infos.push(crate::db::models::LLMInfo { name: lower, price });
    }
    crate::op::llm::batch_create(state, infos).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn models_url_derivation() {
        assert_eq!(models_url("https://api.example.com", "/v1/chat/completions"), "https://api.example.com/v1/models");
        assert_eq!(models_url("https://api.example.com/", "/v1/messages"), "https://api.example.com/v1/models");
        assert_eq!(models_url("https://api.example.com", "/chat/completions"), "https://api.example.com/models");
        assert_eq!(models_url("https://api.example.com", ""), "https://api.example.com/models");
    }
}
