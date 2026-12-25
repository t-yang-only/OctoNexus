//! Axum middleware mirroring `internal/server/middleware`:
//! - Auth (admin JWT cookie)
//! - APIKeyAuth (x-api-key / Bearer)
//! - RequireJSON (415 for non-JSON mutation bodies)
//! - CORS (dynamic allow-origin from settings.cors_allow_origins)

use axum::body::Body;
use axum::extract::State;
use axum::http::{header, HeaderMap, HeaderValue, Method, Request, StatusCode};
use axum::middleware::Next;
use axum::response::{IntoResponse, Response};

use crate::auth;
use crate::resp;
use crate::state::AppState;

#[derive(Debug, Clone)]
pub struct ApiKeyAuthInfo {
    pub api_key_id: i32,
    pub supported_models: Vec<String>,
}

#[derive(Debug, Clone)]
pub struct AuthInfo {
    pub valid: bool,
}

/// Admin JWT cookie authentication. Missing/invalid cookie -> 401 `Authentication failed`.
pub async fn require_auth(State(state): State<std::sync::Arc<AppState>>, req: Request<Body>, next: Next) -> Response {
    let token = req
        .headers()
        .get(header::COOKIE)
        .and_then(|v| v.to_str().ok())
        .and_then(auth::auth_cookie);
    let Some(token) = token else {
        return resp::unauthorized(crate::error::ERR_UNAUTHORIZED);
    };
    if !auth::verify_jwt(&token, &state.jwt_secret) {
        let mut res = resp::unauthorized(crate::error::ERR_UNAUTHORIZED);
        res.headers_mut().insert(
            header::SET_COOKIE,
            HeaderValue::from_static("auth=; Path=/; Max-Age=0"),
        );
        return res;
    }
    next.run(req).await
}

/// Resolve the API key from headers: `x-api-key` first, then `Authorization: Bearer `.
pub fn extract_api_key(headers: &HeaderMap) -> String {
    if let Some(v) = headers.get("x-api-key").and_then(|v| v.to_str().ok()) {
        if !v.is_empty() {
            return v.to_string();
        }
    }
    if let Some(v) = headers.get(header::AUTHORIZATION).and_then(|v| v.to_str().ok()) {
        if !v.is_empty() {
            return v.strip_prefix("Bearer ").unwrap_or(v).to_string();
        }
    }
    String::new()
}

/// Shared API key verification helper used by `require_api_key` and
/// `/api/v1/apikey/login`.
pub fn authenticate_api_key(state: &AppState, key: &str) -> Result<ApiKeyAuthInfo, &'static str> {
    if key.is_empty() {
        return Err(crate::error::ERR_UNAUTHORIZED);
    }
    let Ok(api_key) = crate::op::apikey::get_by_key(state, key) else {
        return Err(crate::error::ERR_UNAUTHORIZED);
    };
    if !api_key.enabled {
        return Err("API key is disabled");
    }
    let now = chrono::Utc::now().timestamp();
    if api_key.expire_at > 0 && api_key.expire_at < now {
        return Err("API key has expired");
    }
    let stats = crate::op::apikey::stats_get(state, api_key.id);
    if api_key.max_cost > 0.0 && api_key.max_cost < stats.metrics.output_cost + stats.metrics.input_cost {
        return Err("API key has reached the max cost");
    }
    Ok(ApiKeyAuthInfo {
        api_key_id: api_key.id,
        supported_models: api_key.supported_models.clone().unwrap_or_default(),
    })
}

/// API key authentication for `/v1/*` routes. Inserts `ApiKeyAuthInfo` extension.
pub async fn require_api_key(
    State(state): State<std::sync::Arc<AppState>>,
    mut req: Request<Body>,
    next: Next,
) -> Response {
    let key = extract_api_key(req.headers());
    match authenticate_api_key(&state, &key) {
        Ok(info) => {
            req.extensions_mut().insert(info);
            next.run(req).await
        }
        Err(msg) => resp::unauthorized(msg),
    }
}

/// Require `Content-Type: application/json` for mutation methods (GET/DELETE/OPTIONS skip).
pub async fn require_json(req: Request<Body>, next: Next) -> Response {
    let method = req.method();
    if *method == Method::GET || *method == Method::DELETE || *method == Method::OPTIONS {
        return next.run(req).await;
    }
    let content_type = req
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    if !content_type.contains("application/json") {
        return resp::error(415, crate::error::ERR_INVALID_JSON);
    }
    next.run(req).await
}

/// Dynamic CORS handling based on `settings.cors_allow_origins`.
pub async fn cors_middleware(
    State(state): State<std::sync::Arc<AppState>>,
    req: Request<Body>,
    next: Next,
) -> Response {
    let origin = req
        .headers()
        .get(header::ORIGIN)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.to_string());
    let allowed = origin.as_deref().map(|o| origin_allowed(&state, o)).unwrap_or(false);

    if req.method() == Method::OPTIONS {
        let mut res = StatusCode::NO_CONTENT.into_response();
        apply_cors_headers(res.headers_mut(), origin.as_deref(), allowed);
        return res;
    }

    let mut res = next.run(req).await;
    apply_cors_headers(res.headers_mut(), origin.as_deref(), allowed);
    res
}

fn origin_allowed(state: &AppState, origin: &str) -> bool {
    let allowed = state
        .setting_get_string(crate::settings::KEY_CORS_ALLOW_ORIGINS)
        .unwrap_or_default();
    let allowed = allowed.trim();
    if allowed.is_empty() {
        return false;
    }
    if allowed == "*" {
        return true;
    }
    let origin = origin.trim();
    if origin.is_empty() {
        return false;
    }
    let origin_host = origin
        .split_once("://")
        .map(|(_, rest)| rest)
        .unwrap_or(origin)
        .trim_end_matches('/');
    for item in allowed.split(',') {
        let item = item.trim().trim_end_matches('/');
        if item.is_empty() {
            continue;
        }
        if item == origin || item == origin_host {
            return true;
        }
    }
    false
}

fn apply_cors_headers(headers: &mut HeaderMap, origin: Option<&str>, allowed: bool) {
    headers.insert(
        header::ACCESS_CONTROL_ALLOW_METHODS,
        HeaderValue::from_static("GET,POST,PUT,DELETE,OPTIONS"),
    );
    headers.insert(header::ACCESS_CONTROL_ALLOW_HEADERS, HeaderValue::from_static("*"));
    headers.insert(
        header::ACCESS_CONTROL_EXPOSE_HEADERS,
        HeaderValue::from_static("Content-Disposition, Retry-After"),
    );
    if allowed {
        headers.insert(header::ACCESS_CONTROL_ALLOW_CREDENTIALS, HeaderValue::from_static("true"));
        if let Some(origin) = origin {
            if let Ok(v) = HeaderValue::from_str(origin) {
                headers.insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, v);
                headers.append(header::VARY, HeaderValue::from_static("Origin"));
            }
        }
    }
}

/// Wrap an axum handler result.
pub fn plain_error(status: StatusCode, message: impl Into<String>) -> Response {
    resp::error(status.as_u16(), message)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn api_key_extraction_precedence() {
        let mut h = HeaderMap::new();
        h.insert("x-api-key", HeaderValue::from_static("k1"));
        h.insert(header::AUTHORIZATION, HeaderValue::from_static("Bearer k2"));
        assert_eq!(extract_api_key(&h), "k1");
        let mut h2 = HeaderMap::new();
        h2.insert(header::AUTHORIZATION, HeaderValue::from_static("Bearer k2"));
        assert_eq!(extract_api_key(&h2), "k2");
        assert_eq!(extract_api_key(&HeaderMap::new()), "");
    }
}
