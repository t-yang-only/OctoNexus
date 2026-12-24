use axum::extract::State;
use axum::http::{header, HeaderValue, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde::Deserialize;
use serde_json::Value;

use crate::auth;
use crate::error::{AppError, ERR_DATABASE, ERR_INTERNAL_SERVER};
use crate::state::AppState;

#[derive(Debug, Deserialize)]
pub struct LoginRequest {
    #[serde(default)]
    pub username: String,
    #[serde(default)]
    pub password: String,
    #[serde(default)]
    pub expire: i64,
}

pub async fn login(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<LoginRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::invalid_json();
    };
    if !crate::op::user::verify(&state, &req.username, &req.password) {
        return crate::resp::unauthorized(crate::error::ERR_UNAUTHORIZED);
    }
    match auth::generate_jwt(req.expire, &state.jwt_secret) {
        Ok((token, max_age)) => {
            let cookie = format!("auth={token}; Path=/; Max-Age={max_age}");
            let mut res = crate::resp::success("login successfully");
            if let Ok(v) = HeaderValue::from_str(&cookie) {
                res.headers_mut().insert(header::SET_COOKIE, v);
            }
            res
        }
        Err(_) => crate::resp::error(500, ERR_INTERNAL_SERVER),
    }
}

#[derive(Debug, Deserialize)]
pub struct ChangePasswordRequest {
    #[serde(default)]
    pub old_password: String,
    #[serde(default)]
    pub new_password: String,
}

pub async fn change_password(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<ChangePasswordRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::invalid_json();
    };
    match crate::op::user::change_password(&state, &req.old_password, &req.new_password).await {
        Ok(()) => crate::resp::success("password changed successfully"),
        Err(_) => crate::resp::error(500, ERR_DATABASE),
    }
}

#[derive(Debug, Deserialize)]
pub struct ChangeUsernameRequest {
    #[serde(default)]
    pub new_username: String,
}

pub async fn change_username(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<ChangeUsernameRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::invalid_json();
    };
    match crate::op::user::change_username(&state, &req.new_username).await {
        Ok(()) => crate::resp::success("username changed successfully"),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn status() -> Response {
    crate::resp::success("ok")
}

#[allow(dead_code)]
pub fn not_found() -> Response {
    let err = AppError::new(404, "not found");
    (StatusCode::NOT_FOUND, Json(Value::Object(err.app_error_body().as_object().cloned().unwrap_or_default()))).into_response()
}
