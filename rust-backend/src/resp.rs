use axum::http::{header, HeaderValue, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde::Serialize;
use serde_json::Value;

use crate::error::AppError;

/// Standard response envelope: `{"code":200,"message":"success","data":...}`.
#[derive(Debug, Serialize)]
pub struct ApiResponse<T: Serialize> {
    pub code: i32,
    pub message: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub data: Option<T>,
}

pub fn success<T: Serialize>(data: T) -> Response {
    let body = ApiResponse {
        code: 200,
        message: "success".to_string(),
        data: Some(data),
    };
    (StatusCode::OK, Json(body)).into_response()
}

/// Success response without data (Go `resp.Success(c, nil)` -> `data` omitted).
pub fn success_none() -> Response {
    let body = ApiResponse::<Value> {
        code: 200,
        message: "success".to_string(),
        data: None,
    };
    (StatusCode::OK, Json(body)).into_response()
}

/// Error response matching Go `resp.Error`.
pub fn error(status: u16, message: impl Into<String>) -> Response {
    let err = AppError::new(status, message);
    (err.status_code(), Json(err.simple_body())).into_response()
}

pub fn error_from(err: &AppError) -> Response {
    (err.status_code(), Json(err.simple_body())).into_response()
}

/// Error response matching Go `resp.ErrorWithAppError`.
pub fn app_error(err: &AppError) -> Response {
    (err.status_code(), Json(err.app_error_body())).into_response()
}

/// 204 No Content (used by log stop endpoints).
pub fn no_content() -> Response {
    StatusCode::NO_CONTENT.into_response()
}

pub fn bad_request(message: impl Into<String>) -> Response {
    error(400, message)
}

pub fn invalid_json() -> Response {
    error(400, crate::error::ERR_INVALID_JSON)
}

pub fn invalid_param() -> Response {
    error(400, crate::error::ERR_INVALID_PARAM)
}

pub fn unauthorized(message: impl Into<String>) -> Response {
    error(401, message)
}

pub fn too_many_requests(message: impl Into<String>, retry_after_secs: u64) -> Response {
    let mut res = error(429, message);
    let secs = retry_after_secs.max(1);
    if let Ok(v) = HeaderValue::from_str(&secs.to_string()) {
        res.headers_mut().insert(header::RETRY_AFTER, v);
    }
    res
}

pub fn internal(message: impl Into<String>) -> Response {
    error(500, message)
}
