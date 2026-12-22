use axum::extract::{Path, State};
use axum::response::Response;
use axum::Json;
use serde::Deserialize;
use serde_json::json;

use crate::auth;
use crate::db::models::APIKey;
use crate::error::ERR_INVALID_PARAM;
use crate::middleware::ApiKeyAuthInfo;
use crate::state::AppState;

#[derive(Debug, Deserialize)]
pub struct APIKeyInput {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub api_key: String,
    #[serde(default = "default_true")]
    pub enabled: bool,
    #[serde(default)]
    pub expire_at: i64,
    #[serde(default)]
    pub max_cost: f64,
    #[serde(default)]
    pub supported_models: Option<Vec<String>>,
}

fn default_true() -> bool {
    true
}

pub async fn create(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<APIKeyInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::invalid_json();
    };
    let api_key = if req.api_key.trim().is_empty() {
        auth::generate_api_key()
    } else {
        req.api_key
    };
    let key = APIKey {
        id: 0,
        name: req.name,
        api_key,
        enabled: req.enabled,
        expire_at: req.expire_at,
        max_cost: req.max_cost,
        supported_models: req.supported_models,
    };
    match crate::op::apikey::create(&state, key).await {
        Ok(saved) => crate::resp::success(saved),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn list(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::apikey::list(&state))
}

pub async fn update(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<APIKeyInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::invalid_json();
    };
    let key = APIKey {
        id: req.id,
        name: req.name,
        api_key: req.api_key,
        enabled: req.enabled,
        expire_at: req.expire_at,
        max_cost: req.max_cost,
        supported_models: req.supported_models,
    };
    match crate::op::apikey::update(&state, key).await {
        Ok(saved) => crate::resp::success(saved),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn delete(
    State(state): State<std::sync::Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<i32>() else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match crate::op::apikey::delete(&state, id_num).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn stats(
    State(state): State<std::sync::Arc<AppState>>,
    axum::Extension(auth_info): axum::Extension<ApiKeyAuthInfo>,
) -> Response {
    let id = auth_info.api_key_id;
    let stats = crate::op::apikey::stats_get(&state, id);
    let Ok(mut info) = crate::op::apikey::get(&state, id) else {
        return crate::resp::error(500, "API key not found");
    };
    let mut models = crate::op::group::list_model(&state);
    if let Some(supported) = &info.supported_models {
        if !supported.is_empty() {
            models.retain(|m| supported.contains(m));
        }
    }
    info.supported_models = Some(models);
    crate::resp::success(json!({"stats": stats, "info": info}))
}

pub async fn login_api_key() -> Response {
    crate::resp::success_none()
}
