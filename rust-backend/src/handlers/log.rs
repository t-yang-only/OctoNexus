use axum::extract::{Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::Json;
use serde_json::json;

use crate::op::requestlog::{LogQuery, RequestLogDetail};
use crate::state::AppState;

pub async fn list(
    State(state): State<std::sync::Arc<AppState>>,
    uri: axum::http::Uri,
) -> Response {
    match parse_log_query(uri.query().unwrap_or("")) {
        Ok(q) => match crate::op::requestlog::list(&state, &q).await {
            Ok(res) => crate::resp::success(res),
            Err(e) => crate::resp::error(500, e),
        },
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn summary(
    State(state): State<std::sync::Arc<AppState>>,
    uri: axum::http::Uri,
) -> Response {
    match parse_log_query(uri.query().unwrap_or("")) {
        Ok(q) => match crate::op::requestlog::summary(&state, &q).await {
            Ok(res) => crate::resp::success(res),
            Err(e) => crate::resp::error(500, e),
        },
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn stats(State(state): State<std::sync::Arc<AppState>>) -> Response {
    match crate::op::requestlog::stats(&state).await {
        Ok(s) => crate::resp::success(s),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn detail(
    State(state): State<std::sync::Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<u64>() else {
        return crate::resp::error(400, "invalid log id");
    };
    match crate::op::requestlog::detail(&state, id_num).await {
        Ok(Some(d)) => crate::resp::success(d),
        Ok(None) => crate::resp::error(404, "log not found"),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn response_body(
    State(state): State<std::sync::Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<u64>() else {
        return crate::resp::error(400, "invalid request id");
    };
    // In-memory first (relay registry), then DB fallback.
    if let Some(body) = crate::relay::state::get_response_body(&state, id_num) {
        return crate::resp::success(body);
    }
    let (_, resp_body) = crate::op::requestlog::bodies(&state, id_num).await;
    crate::resp::success(resp_body)
}

pub async fn request_body(
    State(state): State<std::sync::Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<u64>() else {
        return crate::resp::error(400, "invalid request id");
    };
    if let Some(body) = crate::relay::state::get_request_body(&state, id_num) {
        return crate::resp::success(body);
    }
    let (req_body, _) = crate::op::requestlog::bodies(&state, id_num).await;
    crate::resp::success(req_body)
}

pub async fn log_response_body(
    State(state): State<std::sync::Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<u64>() else {
        return crate::resp::error(400, "invalid log id");
    };
    match crate::op::requestlog::response_body(&state, id_num).await {
        Ok(Some(body)) => crate::resp::success(body),
        Ok(None) => crate::resp::error(404, "log not found"),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn stop(State(state): State<std::sync::Arc<AppState>>, Path(id): Path<String>) -> Response {
    let Ok(id_num) = id.parse::<u64>() else {
        return crate::resp::error(400, "invalid request id");
    };
    crate::relay::state::cancel_request(&state, id_num);
    StatusCode::NO_CONTENT.into_response()
}

pub async fn stop_round(
    State(state): State<std::sync::Arc<AppState>>,
    Path((id, round)): Path<(String, String)>,
) -> Response {
    let Ok(id_num) = id.parse::<u64>() else {
        return crate::resp::error(400, "invalid request id");
    };
    let Ok(round_num) = round.parse::<i32>() else {
        return crate::resp::error(400, "invalid round");
    };
    if round_num < 1 {
        return crate::resp::error(400, "invalid round");
    }
    crate::relay::state::interrupt(&state, id_num, round_num);
    StatusCode::NO_CONTENT.into_response()
}

pub async fn cleanup(State(state): State<std::sync::Arc<AppState>>) -> Response {
    match crate::op::requestlog::cleanup(&state).await {
        Ok((deleted, retention)) => crate::resp::success(json!({"deleted": deleted, "retention": retention})),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn clear(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::relay::state::clear_finished(&state);
    crate::relay::protocol_compat::reset_all(&state);
    match crate::op::requestlog::clear(&state).await {
        Ok(deleted) => crate::resp::success(json!({"deleted": deleted})),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn site_action_targets(
    State(state): State<std::sync::Arc<AppState>>,
    uri: axum::http::Uri,
) -> Response {
    let query = uri.query().unwrap_or("");
    let raw = crate::handlers::setting::query_param(query, "channel_ids")
        .filter(|s| !s.trim().is_empty())
        .or_else(|| crate::handlers::setting::query_param(query, "ids"))
        .unwrap_or_default();
    if raw.trim().is_empty() {
        return crate::resp::success(json!({}));
    }
    let parts: Vec<&str> = raw.split(',').collect();
    if parts.len() > 200 {
        return crate::resp::error(400, "too many channel ids");
    }
    let mut ids = Vec::new();
    for part in parts {
        let p = part.trim();
        if p.is_empty() {
            continue;
        }
        match p.parse::<i32>() {
            Ok(id) if id > 0 => ids.push(id),
            _ => return crate::resp::error(400, "invalid channel id"),
        }
    }
    match crate::op::site_channel::action_targets(&state, &ids).await {
        Ok(v) => crate::resp::success(v),
        Err(e) => crate::resp::error(500, e),
    }
}

/// SSE live log stream (`/api/v1/log/overview/stream`).
pub async fn stream_overview(State(state): State<std::sync::Arc<AppState>>) -> Response {
    let (snapshot, rx) = crate::relay::state::open_request_stream(&state);
    let stream = async_stream::stream! {
        let mut rx = rx;
        if snapshot.is_empty() {
            yield Ok::<axum::body::Bytes, std::convert::Infallible>(axum::body::Bytes::from_static(b": connected\n\n"));
        } else {
            for item in snapshot {
                let payload = serde_json::to_string(&item).unwrap_or_default();
                yield Ok(axum::body::Bytes::from(format!("event: log\ndata: {payload}\n\n")));
            }
        }
        let mut heartbeat = tokio::time::interval(std::time::Duration::from_secs(15));
        heartbeat.tick().await;
        loop {
            tokio::select! {
                _ = heartbeat.tick() => {
                    yield Ok(axum::body::Bytes::from_static(b": ping\n\n"));
                }
                maybe = rx.recv() => {
                    match maybe {
                        Some(item) => {
                            let payload = serde_json::to_string(item.as_ref()).unwrap_or_default();
                            yield Ok(axum::body::Bytes::from(format!("event: log\ndata: {payload}\n\n")));
                        }
                        None => break,
                    }
                }
            }
        }
    };
    let body = axum::body::Body::from_stream(stream);
    let mut res = Response::new(body);
    let h = res.headers_mut();
    h.insert(axum::http::header::CONTENT_TYPE, axum::http::HeaderValue::from_static("text/event-stream"));
    h.insert(axum::http::header::CACHE_CONTROL, axum::http::HeaderValue::from_static("no-cache"));
    h.insert(axum::http::header::CONNECTION, axum::http::HeaderValue::from_static("keep-alive"));
    h.insert("x-accel-buffering", axum::http::HeaderValue::from_static("no"));
    res
}

pub fn parse_log_query(query: &str) -> Result<LogQuery, String> {
    let mut q = LogQuery {
        status: crate::handlers::setting::query_param(query, "status").unwrap_or_default(),
        model: crate::handlers::setting::query_param(query, "model").unwrap_or_default(),
        channel: crate::handlers::setting::query_param(query, "channel").unwrap_or_default(),
        keyword: crate::handlers::setting::query_param(query, "keyword").unwrap_or_default(),
        ..Default::default()
    };
    if let Some(raw) = crate::handlers::setting::query_param(query, "channel_ids") {
        let raw = raw.trim();
        if !raw.is_empty() {
            for part in raw.split(',') {
                let p = part.trim();
                if p.is_empty() {
                    continue;
                }
                match p.parse::<i32>() {
                    Ok(id) if id > 0 => q.channel_ids.push(id),
                    _ => return Err(format!("invalid channel_ids: \"{p}\"")),
                }
            }
        }
    }
    if let Some(v) = crate::handlers::setting::query_param(query, "start_at") {
        if let Ok(n) = v.parse::<i64>() {
            q.start_at = n;
        }
    }
    if let Some(v) = crate::handlers::setting::query_param(query, "end_at") {
        if let Ok(n) = v.parse::<i64>() {
            q.end_at = n;
        }
    }
    if let Some(v) = crate::handlers::setting::query_param(query, "api_key_id") {
        if let Ok(n) = v.parse::<i32>() {
            q.api_key_id = n;
        }
    }
    if let Some(v) = crate::handlers::setting::query_param(query, "page") {
        if let Ok(n) = v.parse::<i64>() {
            q.page = n;
        }
    }
    if let Some(v) = crate::handlers::setting::query_param(query, "page_size") {
        if let Ok(n) = v.parse::<i64>() {
            q.page_size = n;
        }
    }
    Ok(q)
}

#[allow(dead_code)]
pub fn unused(_: HeaderMap, _: Json<serde_json::Value>, _: RequestLogDetail) {}
