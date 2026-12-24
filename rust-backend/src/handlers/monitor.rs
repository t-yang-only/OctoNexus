use std::sync::Arc;

use axum::extract::State;
use axum::http::Uri;
use axum::response::Response;
use axum::Json;
use serde::Deserialize;

use crate::handlers::setting::query_param;
use crate::op::monitor;
use crate::settings::ChannelStatusTarget;
use crate::state::AppState;

fn query_param_adapter(query: &str) -> impl Fn(&str, &str) -> Option<String> + '_ {
    move |q: &str, key: &str| {
        if q.is_empty() {
            query_param(query, key)
        } else {
            query_param(q, key)
        }
    }
}

pub async fn tokens(State(state): State<Arc<AppState>>, uri: Uri) -> Response {
    let query = uri.query().unwrap_or("");
    let adapter = query_param_adapter(query);
    let parsed = match monitor::parse_monitor_token_query(query, &adapter) {
        Ok(q) => q,
        Err(e) => return crate::resp::error(400, e),
    };
    match monitor::build_monitor_token_response(&state, &parsed).await {
        Ok(res) => crate::resp::success(res),
        Err(e) => crate::resp::error(500, e),
    }
}

fn parse_window_days(raw: Option<String>, default_days: i64, max_days: i64) -> Result<i64, String> {
    match raw {
        None => Ok(default_days),
        Some(v) if v.trim().is_empty() => Ok(default_days),
        Some(v) => match v.trim().parse::<i64>() {
            Ok(d) if (1..=max_days).contains(&d) => Ok(d),
            _ => Err(format!(
                "invalid days \"{}\": must be an integer between 1 and {max_days}",
                v.trim()
            )),
        },
    }
}

pub async fn channel_status(State(state): State<Arc<AppState>>, uri: Uri) -> Response {
    let query = uri.query().unwrap_or("");
    let days = match parse_window_days(query_param(query, "days"), 7, 90) {
        Ok(d) => d,
        Err(e) => return crate::resp::error(400, e),
    };
    let limit = match query_param(query, "limit") {
        None => 60usize,
        Some(raw) if raw.trim().is_empty() => 60,
        Some(raw) => match raw.trim().parse::<i64>() {
            Ok(v) if (1..=120).contains(&v) => v as usize,
            _ => {
                return crate::resp::error(
                    400,
                    format!("invalid limit \"{}\": must be between 1 and 120", raw.trim()),
                )
            }
        },
    };
    match monitor::request_log_channel_model_status(&state, days, limit).await {
        Ok(res) => crate::resp::success(res),
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(Debug, Deserialize)]
pub struct PutTargetsReq {
    #[serde(default)]
    pub targets: Vec<ChannelStatusTarget>,
}

pub async fn put_targets(
    State(state): State<Arc<AppState>>,
    body: Result<Json<PutTargetsReq>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, "invalid request body");
    };
    match monitor::channel_status_targets_save(&state, &req.targets).await {
        Ok(saved) => crate::resp::success(serde_json::json!({"targets": saved})),
        Err(e) => crate::resp::error(400, e),
    }
}

#[derive(Debug, Deserialize)]
pub struct PutModeReq {
    #[serde(default)]
    pub mode: String,
}

pub async fn put_mode(
    State(state): State<Arc<AppState>>,
    body: Result<Json<PutModeReq>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, "invalid request body");
    };
    match monitor::channel_status_mode_save(&state, &req.mode).await {
        Ok(saved) => crate::resp::success(serde_json::json!({"discovery_mode": saved})),
        Err(e) => crate::resp::error(400, e),
    }
}

#[derive(Debug, Deserialize)]
pub struct DeleteItemReq {
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub model_name: String,
}

pub async fn delete_item(
    State(state): State<Arc<AppState>>,
    body: Result<Json<DeleteItemReq>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, "invalid request body");
    };
    match monitor::channel_status_item_delete(&state, req.channel_id, &req.model_name).await {
        Ok(targets) => crate::resp::success(serde_json::json!({"targets": targets})),
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn clients(State(state): State<Arc<AppState>>, uri: Uri) -> Response {
    let query = uri.query().unwrap_or("");
    let days = match parse_window_days(query_param(query, "days"), 7, 90) {
        Ok(d) => d,
        Err(e) => return crate::resp::error(400, e),
    };
    match monitor::request_log_client_analytics(&state, days).await {
        Ok(res) => crate::resp::success(res),
        Err(e) => crate::resp::error(500, e),
    }
}
