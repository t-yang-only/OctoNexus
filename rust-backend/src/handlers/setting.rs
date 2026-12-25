use axum::extract::State;
use axum::http::{header, HeaderMap, HeaderValue, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde::Deserialize;

use crate::error::ERR_INVALID_JSON;
use crate::settings;
use crate::state::AppState;

pub async fn list(State(state): State<std::sync::Arc<AppState>>) -> Response {
    let mut items = crate::op::setting::list(&state);
    for s in items.iter_mut() {
        if s.key == settings::KEY_SINGBOX_AUTH_PASSWORD {
            s.value.clear();
        }
    }
    crate::resp::success(items)
}

#[derive(Debug, Deserialize)]
pub struct SettingInput {
    #[serde(default)]
    pub key: String,
    #[serde(default)]
    pub value: String,
}

pub async fn set(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<SettingInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, ERR_INVALID_JSON);
    };
    if req.key == settings::KEY_SINGBOX_AUTH_PASSWORD {
        return crate::resp::error(400, "singbox_auth_password is managed automatically");
    }
    let normalized = match settings::validate_setting(&req.key, &req.value) {
        Ok(v) => v,
        Err(e) => return crate::resp::error(400, e),
    };
    if let Err(e) = state.setting_set(&req.key, &normalized).await {
        return crate::resp::error(500, e);
    }
    match req.key.as_str() {
        settings::KEY_MODEL_INFO_UPDATE_INTERVAL | settings::KEY_SITE_SYNC_INTERVAL | settings::KEY_SITE_CHECKIN_INTERVAL => {
            if let Ok(v) = normalized.trim().parse::<i64>() {
                let _ = state.update_task_interval(
                    &req.key,
                    Some(std::time::Duration::from_secs((v * 3600).max(0) as u64)),
                );
            }
        }
        settings::KEY_LOG_RETENTION_DAYS => {
            let st = state.clone();
            tokio::spawn(async move {
                let _ = crate::op::requestlog::cleanup_task(&st).await;
            });
        }
        _ => {}
    }
    crate::resp::success(serde_json::json!({"key": req.key, "value": normalized}))
}

#[derive(Debug, Deserialize)]
pub struct SearchTestInput {
    #[serde(default)]
    pub query: String,
}

/// Test the configured unified search provider with a one-off query.
pub async fn search_test(
    State(state): State<std::sync::Arc<AppState>>,
    body: Result<Json<SearchTestInput>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, ERR_INVALID_JSON);
    };
    let query = req.query.trim();
    let query = if query.is_empty() { "OctoNexus" } else { query };
    match crate::search::test_connection(&state, query).await {
        Ok(result) => crate::resp::success(result),
        Err(err) => crate::resp::error(err.status, err.message),
    }
}

pub async fn export_db(
    State(state): State<std::sync::Arc<AppState>>,
    uri: axum::http::Uri,
) -> Response {
    let query = uri.query().unwrap_or("");
    let include_logs = query_param_bool(query, "include_logs", false);
    let include_stats = query_param_bool(query, "include_stats", false);
    let format = query_param(query, "format")
        .unwrap_or_else(|| "json".into())
        .trim()
        .to_ascii_lowercase();
    if format != "json" && format != "zip" {
        return crate::resp::error(400, "invalid format");
    }
    let timestamp = chrono::Local::now().format("%Y%m%d%H%M%S").to_string();
    if format == "zip" {
        match crate::op::backup::export_zip(&state, include_logs, include_stats).await {
            Ok(bytes) => {
                let mut res = (StatusCode::OK, bytes).into_response();
                let h = res.headers_mut();
                h.insert(header::CONTENT_TYPE, HeaderValue::from_static("application/zip"));
                if let Ok(v) = HeaderValue::from_str(&format!(
                    "attachment; filename=\"octonexus-export-{timestamp}.zip\""
                )) {
                    h.insert(header::CONTENT_DISPOSITION, v);
                }
                h.insert("x-content-type-options", HeaderValue::from_static("nosniff"));
                res
            }
            Err(e) => crate::resp::error(500, e),
        }
    } else {
        match crate::op::backup::export_dump(&state, include_logs, include_stats).await {
            Ok(dump) => {
                let body = serde_json::to_vec(&dump).unwrap_or_default();
                let mut res = (StatusCode::OK, body).into_response();
                let h = res.headers_mut();
                h.insert(header::CONTENT_TYPE, HeaderValue::from_static("application/json"));
                if let Ok(v) = HeaderValue::from_str(&format!(
                    "attachment; filename=\"octonexus-export-{timestamp}.json\""
                )) {
                    h.insert(header::CONTENT_DISPOSITION, v);
                }
                h.insert("x-content-type-options", HeaderValue::from_static("nosniff"));
                res
            }
            Err(e) => crate::resp::error(500, e),
        }
    }
}

pub fn query_param(query: &str, key: &str) -> Option<String> {
    for pair in query.split('&') {
        let (k, v) = pair.split_once('=').unwrap_or((pair, ""));
        if k == key {
            return Some(percent_decode(v));
        }
    }
    None
}

fn query_param_bool(query: &str, key: &str, fallback: bool) -> bool {
    match query_param(query, key) {
        Some(v) => match v.trim().to_ascii_lowercase().as_str() {
            "true" | "1" | "t" | "yes" => true,
            "false" | "0" | "f" | "no" | "" => false,
            _ => fallback,
        },
        None => fallback,
    }
}

fn percent_decode(s: &str) -> String {
    let bytes = s.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' && i + 2 < bytes.len() {
            if let Ok(hex_str) = std::str::from_utf8(&bytes[i + 1..i + 3]) {
                if let Ok(b) = u8::from_str_radix(hex_str, 16) {
                    out.push(b);
                    i += 3;
                    continue;
                }
            }
        }
        if bytes[i] == b'+' {
            out.push(b' ');
        } else {
            out.push(bytes[i]);
        }
        i += 1;
    }
    String::from_utf8_lossy(&out).to_string()
}

pub async fn import_db(
    State(state): State<std::sync::Arc<AppState>>,
    headers: HeaderMap,
    body: bytes::Bytes,
) -> Response {
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    let payload_bytes: Vec<u8> = if content_type.contains("multipart/form-data") {
        match extract_multipart_file(content_type, &body) {
            Ok(b) => b,
            Err(e) => return crate::resp::error(400, e),
        }
    } else {
        body.to_vec()
    };
    match crate::op::backup::import_dump(&state, &payload_bytes).await {
        Ok(result) => {
            if let Err(e) = state.init_cache().await {
                return crate::resp::error(500, e);
            }
            crate::resp::success(result)
        }
        Err(e) => crate::resp::error(400, e),
    }
}

pub fn extract_multipart_file_pub(content_type: &str, body: &[u8]) -> Result<Vec<u8>, String> {
    extract_multipart_file(content_type, body)
}

fn extract_multipart_file(content_type: &str, body: &[u8]) -> Result<Vec<u8>, String> {
    let boundary = content_type
        .split(';')
        .filter_map(|p| p.trim().strip_prefix("boundary="))
        .map(|b| b.trim_matches('"'))
        .next()
        .ok_or_else(|| "invalid multipart boundary".to_string())?;
    let delim = format!("--{boundary}");
    let text = body;
    let mut pos = 0usize;
    while let Some(idx) = find_subslice(&text[pos..], delim.as_bytes()) {
        let part_start = pos + idx + delim.len();
        let Some(hdr_end) = find_subslice(&text[part_start..], b"\r\n\r\n") else {
            break;
        };
        let headers_blob = &text[part_start..part_start + hdr_end];
        let headers_str = String::from_utf8_lossy(headers_blob);
        let body_start = part_start + hdr_end + 4;
        let next_delim = format!("\r\n--{boundary}");
        let Some(next_idx) = find_subslice(&text[body_start..], next_delim.as_bytes()) else {
            break;
        };
        let body_end = body_start + next_idx;
        if headers_str.contains("name=\"file\"") {
            return Ok(text[body_start..body_end].to_vec());
        }
        pos = body_end + 2;
    }
    Err("missing upload file field 'file'".into())
}

fn find_subslice(haystack: &[u8], needle: &[u8]) -> Option<usize> {
    if needle.is_empty() || haystack.len() < needle.len() {
        return None;
    }
    haystack.windows(needle.len()).position(|w| w == needle)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn query_params_decode() {
        assert_eq!(query_param("a=1&b=hello%20world", "b").as_deref(), Some("hello world"));
        assert!(query_param_bool("include_logs=true&x=1", "include_logs", false));
        assert!(!query_param_bool("include_logs=false", "include_logs", true));
        assert!(query_param_bool("x=1", "include_logs", true));
    }

    #[test]
    fn extracts_multipart_file() {
        let body = b"--bound\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.json\"\r\nContent-Type: application/json\r\n\r\n{\"version\":6}\r\n--bound--\r\n";
        let out = extract_multipart_file("multipart/form-data; boundary=bound", body).unwrap();
        assert_eq!(out, b"{\"version\":6}");
        assert!(extract_multipart_file("multipart/form-data; boundary=bound", b"junk").is_err());
    }
}
