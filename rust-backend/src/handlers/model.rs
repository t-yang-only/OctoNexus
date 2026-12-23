use axum::extract::State;
use axum::http::HeaderMap;
use axum::response::Response;
use axum::Json;
use serde::Deserialize;
use serde_json::{json, Value};

use crate::db::models::LLMInfo;
use crate::error::ERR_INVALID_PARAM;
use crate::middleware::ApiKeyAuthInfo;
use crate::state::AppState;

pub async fn list_llm(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::llm::list(&state))
}

#[derive(Debug, Deserialize)]
pub struct LLMInput {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub input: f64,
    #[serde(default)]
    pub output: f64,
    #[serde(default)]
    pub cache_read: f64,
    #[serde(default)]
    pub cache_write: f64,
}

impl LLMInput {
    fn into_info(self) -> LLMInfo {
        LLMInfo {
            name: self.name.trim().to_ascii_lowercase(),
            price: crate::db::models::LLMPrice {
                input: self.input,
                output: self.output,
                cache_read: self.cache_read,
                cache_write: self.cache_write,
            },
        }
    }
}

pub async fn create_llm(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<LLMInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, "invalid request body");
    };
    let info = req.into_info();
    if info.name.is_empty() {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    }
    match crate::op::llm::create(&state, info.clone()).await {
        Ok(()) => crate::resp::success(info),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update_llm(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<LLMInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, "invalid request body");
    };
    let info = req.into_info();
    if info.name.is_empty() {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    }
    match crate::op::llm::update(&state, info.clone()).await {
        Ok(()) => crate::resp::success(info),
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(Debug, Deserialize)]
pub struct DeleteLLMInput {
    #[serde(default)]
    pub name: String,
}

pub async fn delete_llm(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<DeleteLLMInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, "invalid request body");
    };
    let name = req.name.trim().to_ascii_lowercase();
    if name.is_empty() {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    }
    match crate::op::llm::delete(&state, &name).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update_llm_price(State(state): State<std::sync::Arc<AppState>>) -> Response {
    let proxy_url = state
        .setting_get_string(crate::settings::KEY_PROXY_URL)
        .unwrap_or_default();
    match state.price.update_from_remote(&state.rhttp, &proxy_url).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

/// Rebuild: cleanup ghost prices, recalibrate remaining from presets, batch save.
pub async fn rebuild_llm_price(State(state): State<std::sync::Arc<AppState>>) -> Response {
    if let Err(e) = crate::op::llm::cleanup_ghosts(&state).await {
        return crate::resp::error(500, e);
    }
    let mut names: Vec<String> = match state.cache.read() {
        Ok(cache) => cache
            .channel_models
            .values()
            .map(|model| model.name.trim().to_ascii_lowercase())
            .filter(|name| !name.is_empty())
            .collect(),
        Err(e) => return crate::resp::error(500, e.to_string()),
    };
    names.sort();
    names.dedup();
    let infos: Vec<LLMInfo> = names
        .into_iter()
        .map(|name| {
            let price = state.price.get_price(&name).unwrap_or_default();
            LLMInfo { name, price }
        })
        .collect();
    let count = infos.len();
    if let Err(e) = crate::op::llm::batch_save(&state, infos).await {
        return crate::resp::error(500, e);
    }
    crate::resp::success(json!({"count": count}))
}

pub async fn clear_llm_price(State(state): State<std::sync::Arc<AppState>>) -> Response {
    match crate::op::llm::clear(&state).await {
        Ok(count) => crate::resp::success(json!({"count": count})),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn last_update_time(State(state): State<std::sync::Arc<AppState>>) -> Response {
    let t = state.price.last_update_time();
    crate::resp::success(t)
}

/// `GET /v1/models` (API-key auth). Anthropic shape when `x-api-key` header is present,
/// OpenAI shape otherwise.
pub async fn get_model_list(
    State(state): State<std::sync::Arc<AppState>>,
    axum::Extension(auth_info): axum::Extension<ApiKeyAuthInfo>,
    headers: HeaderMap,
) -> Response {
    let mut models = crate::op::group::list_model(&state);
    if !auth_info.supported_models.is_empty() {
        models.retain(|m| auth_info.supported_models.contains(m));
    }
    let has_x_api_key = headers
        .get("x-api-key")
        .and_then(|v| v.to_str().ok())
        .map(|s| !s.is_empty())
        .unwrap_or(false);
    if has_x_api_key {
        let mut data: Vec<Value> = Vec::with_capacity(models.len());
        for m in &models {
            data.push(json!({
                "id": m,
                "created_at": "2024-01-01T00:00:00Z",
                "display_name": m,
                "type": "model",
            }));
        }
        let mut response = serde_json::Map::new();
        if let (Some(first), Some(last)) = (data.first(), data.last()) {
            response.insert("first_id".into(), json!(first["id"]));
            response.insert("last_id".into(), json!(last["id"]));
        }
        response.insert("data".into(), Value::Array(data));
        response.insert("has_more".into(), json!(false));
        return (axum::http::StatusCode::OK, Json(Value::Object(response))).into_response();
    }
    let data: Vec<Value> = models
        .iter()
        .map(|m| {
            json!({
                "id": m,
                "object": "model",
                "created": 1763395200,
                "owned_by": "octopus",
            })
        })
        .collect();
    (
        axum::http::StatusCode::OK,
        Json(json!({"success": true, "data": data, "object": "list"})),
    )
        .into_response()
}

use axum::response::IntoResponse;
