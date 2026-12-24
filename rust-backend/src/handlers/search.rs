//! Unified web search API handler (`POST/GET /v1/search`).

use std::collections::HashMap;
use std::sync::Arc;

use axum::extract::rejection::JsonRejection;
use axum::extract::{Query, State};
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde_json::{json, Map, Value};

use crate::search::{self, SearchError};
use crate::state::AppState;

fn error_response(err: SearchError) -> Response {
    let status = StatusCode::from_u16(err.status).unwrap_or(StatusCode::BAD_GATEWAY);
    (
        status,
        Json(json!({
            "error": {
                "message": err.message,
                "type": "search_error",
                "code": err.status,
            }
        })),
    )
        .into_response()
}

pub async fn search_post(
    State(state): State<Arc<AppState>>,
    body: Result<Json<Value>, JsonRejection>,
) -> Response {
    let Ok(Json(value)) = body else {
        return error_response(SearchError {
            status: 400,
            message: "invalid JSON request body".into(),
        });
    };
    match search::parse_request_value(&value) {
        Ok(request) => match search::search(&state, &request).await {
            Ok(result) => (StatusCode::OK, Json(result)).into_response(),
            Err(err) => error_response(err),
        },
        Err(err) => error_response(err),
    }
}

pub async fn search_get(
    State(state): State<Arc<AppState>>,
    Query(params): Query<HashMap<String, String>>,
) -> Response {
    let mut map = Map::new();
    for (key, value) in params {
        map.insert(key, Value::String(value));
    }
    let value = Value::Object(map);
    match search::parse_request_value(&value) {
        Ok(request) => match search::search(&state, &request).await {
            Ok(result) => (StatusCode::OK, Json(result)).into_response(),
            Err(err) => error_response(err),
        },
        Err(err) => error_response(err),
    }
}
