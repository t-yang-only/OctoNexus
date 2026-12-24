//! Relay HTTP handlers delegating to the relay forward engine.

use std::sync::Arc;

use axum::body::Body;
use axum::extract::State;
use axum::http::Request;
use axum::response::Response;

use crate::middleware::ApiKeyAuthInfo;
use crate::relay::transformer::Protocol;
use crate::state::AppState;

pub async fn forward_chat(
    State(state): State<Arc<AppState>>,
    req: Request<Body>,
) -> Response {
    crate::relay::forward::forward_text(state, req, Protocol::OpenAIChat).await
}

pub async fn forward_responses(
    State(state): State<Arc<AppState>>,
    req: Request<Body>,
) -> Response {
    crate::relay::forward::forward_text(state, req, Protocol::OpenAIResponse).await
}

pub async fn forward_messages(
    State(state): State<Arc<AppState>>,
    req: Request<Body>,
) -> Response {
    crate::relay::forward::forward_text(state, req, Protocol::Anthropic).await
}

pub async fn forward_image_generations(
    State(state): State<Arc<AppState>>,
    req: Request<Body>,
) -> Response {
    crate::relay::image::forward_image(state, req, "generations").await
}

pub async fn forward_image_edits(
    State(state): State<Arc<AppState>>,
    req: Request<Body>,
) -> Response {
    crate::relay::image::forward_image(state, req, "edits").await
}

pub async fn forward_image_variations(
    State(state): State<Arc<AppState>>,
    req: Request<Body>,
) -> Response {
    crate::relay::image::forward_image(state, req, "variations").await
}

pub async fn ws_responses(
    State(state): State<Arc<AppState>>,
    ws: axum::extract::WebSocketUpgrade,
    req: Request<Body>,
) -> Response {
    let headers = req.headers().clone();
    let auth_info = req.extensions().get::<ApiKeyAuthInfo>().cloned();
    let supported_models = auth_info
        .as_ref()
        .map(|a| a.supported_models.clone())
        .unwrap_or_default();
    ws.max_message_size(16 * 1024 * 1024)
        .on_upgrade(move |socket| handle_ws_responses(socket, state, headers, supported_models, auth_info))
}

fn ws_error_event(status: u16, code: &str, message: &str) -> serde_json::Value {
    let error_type = if status == 429 {
        "rate_limit_error"
    } else if status >= 500 {
        "server_error"
    } else {
        "invalid_request_error"
    };
    serde_json::json!({
        "type": "error",
        "status": status,
        "error": {"type": error_type, "code": code, "message": message}
    })
}

fn ws_error_event_from_http(status: u16, body: &[u8]) -> serde_json::Value {
    if let Ok(v) = serde_json::from_slice::<serde_json::Value>(body) {
        if let Some(err) = v.get("error").and_then(|e| e.as_object()) {
            let message = err
                .get("message")
                .and_then(|m| m.as_str())
                .filter(|m| !m.is_empty())
                .unwrap_or("upstream error");
            let mut error_type = err
                .get("type")
                .and_then(|t| t.as_str())
                .unwrap_or("")
                .to_string();
            if error_type.is_empty() {
                error_type = if status == 429 {
                    "rate_limit_error".into()
                } else if status >= 500 {
                    "server_error".into()
                } else {
                    "invalid_request_error".into()
                };
            }
            let code = err.get("code").and_then(|c| c.as_str()).unwrap_or("");
            return serde_json::json!({
                "type": "error",
                "status": status,
                "error": {"type": error_type, "code": code, "message": message}
            });
        }
        if let Some(message) = v.get("message").and_then(|m| m.as_str()).filter(|m| !m.is_empty()) {
            let code = v.get("code").and_then(|c| c.as_str()).unwrap_or("");
            return ws_error_event(status, code, message);
        }
    }
    let text = String::from_utf8_lossy(body).trim().to_string();
    let message = if !text.is_empty() {
        text
    } else {
        let canonical = axum::http::StatusCode::from_u16(status)
            .ok()
            .and_then(|s| s.canonical_reason())
            .unwrap_or("");
        if canonical.is_empty() {
            "request failed".into()
        } else {
            canonical.into()
        }
    };
    ws_error_event(status, "", &message)
}

async fn ws_send_json(socket: &mut axum::extract::ws::WebSocket, value: &serde_json::Value) -> bool {
    let text = serde_json::to_string(value).unwrap_or_default();
    socket
        .send(axum::extract::ws::Message::Text(text.into()))
        .await
        .is_ok()
}

async fn ws_run_turn(
    state: &Arc<AppState>,
    socket: &mut axum::extract::ws::WebSocket,
    headers: &axum::http::HeaderMap,
    auth_info: Option<&ApiKeyAuthInfo>,
    fields: &serde_json::Map<String, serde_json::Value>,
) -> bool {
    let mut body = fields.clone();
    body.remove("type");
    body.remove("generate");
    body.insert("stream".into(), serde_json::Value::Bool(true));
    let payload = match serde_json::to_vec(&serde_json::Value::Object(body)) {
        Ok(b) => b,
        Err(_) => {
            return ws_send_json(socket, &ws_error_event(500, "server_error", "Failed to build request")).await;
        }
    };
    let mut builder = Request::builder()
        .method("POST")
        .uri("/v1/responses")
        .header("content-type", "application/json")
        .header("accept", "text/event-stream");
    const SKIP: [&str; 8] = [
        "connection",
        "upgrade",
        "sec-websocket-key",
        "sec-websocket-version",
        "sec-websocket-extensions",
        "sec-websocket-protocol",
        "content-length",
        "host",
    ];
    for (name, value) in headers.iter() {
        let lower = name.as_str().to_ascii_lowercase();
        if SKIP.contains(&lower.as_str()) {
            continue;
        }
        builder = builder.header(name.clone(), value.clone());
    }
    let Ok(mut req) = builder.body(Body::from(payload)) else {
        return ws_send_json(socket, &ws_error_event(500, "server_error", "Failed to build request")).await;
    };
    if let Some(info) = auth_info {
        req.extensions_mut().insert(info.clone());
    }
    let resp = crate::relay::forward::forward_text(state.clone(), req, Protocol::OpenAIResponse).await;
    let status = resp.status().as_u16();
    let content_type = resp
        .headers()
        .get(axum::http::header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_ascii_lowercase();
    if content_type.contains("text/event-stream") {
        use futures_util::StreamExt;
        let mut stream = resp.into_body().into_data_stream();
        let mut pending = String::new();
        while let Some(chunk) = stream.next().await {
            let Ok(bytes) = chunk else { break };
            pending.push_str(&String::from_utf8_lossy(&bytes).replace("\r\n", "\n"));
            while let Some(pos) = pending.find("\n\n") {
                let event = pending[..pos].to_string();
                pending = pending[pos + 2..].to_string();
                let data = event
                    .lines()
                    .filter_map(|line| line.strip_prefix("data:"))
                    .map(|line| line.strip_prefix(' ').unwrap_or(line))
                    .collect::<Vec<_>>()
                    .join("\n");
                let data = data.trim();
                if data.is_empty() || data == "[DONE]" {
                    continue;
                }
                if String::from_utf8_lossy(&bytes).contains("[DONE]") && data == "[DONE]" {
                    continue;
                }
                if socket
                    .send(axum::extract::ws::Message::Text(data.to_string().into()))
                    .await
                    .is_err()
                {
                    return false;
                }
            }
        }
        return true;
    }
    let body_bytes = axum::body::to_bytes(resp.into_body(), 1024 * 1024)
        .await
        .unwrap_or_default();
    let event = ws_error_event_from_http(status, &body_bytes);
    ws_send_json(socket, &event).await
}

async fn handle_ws_responses(
    mut socket: axum::extract::ws::WebSocket,
    state: Arc<AppState>,
    headers: axum::http::HeaderMap,
    supported_models: Vec<String>,
    auth_info: Option<ApiKeyAuthInfo>,
) {
    use axum::extract::ws::Message;
    loop {
        let msg = match socket.recv().await {
            Some(Ok(m)) => m,
            _ => break,
        };
        let text = match msg {
            Message::Text(t) => t.to_string(),
            Message::Binary(_) | Message::Ping(_) | Message::Pong(_) => continue,
            Message::Close(_) => break,
        };
        let Ok(value) = serde_json::from_str::<serde_json::Value>(&text) else {
            if !ws_send_json(&mut socket, &ws_error_event(400, "invalid_request", "Failed to parse message")).await {
                break;
            }
            continue;
        };
        let Some(fields) = value.as_object() else {
            if !ws_send_json(&mut socket, &ws_error_event(400, "invalid_request", "Failed to parse message")).await {
                break;
            }
            continue;
        };
        let msg_type = fields
            .get("type")
            .and_then(|t| t.as_str())
            .unwrap_or("")
            .to_string();
        match msg_type.as_str() {
            "response.create" => {
                let generate_disabled = fields
                    .get("generate")
                    .and_then(|g| g.as_bool())
                    .map(|g| !g)
                    .unwrap_or(false);
                if generate_disabled {
                    let model = fields
                        .get("model")
                        .and_then(|m| m.as_str())
                        .unwrap_or("")
                        .trim()
                        .to_string();
                    if model.is_empty() {
                        if !ws_send_json(&mut socket, &ws_error_event(400, "invalid_request", "model is required")).await {
                            break;
                        }
                        continue;
                    }
                    if !supported_models.is_empty() && !supported_models.iter().any(|m| m == &model) {
                        if !ws_send_json(&mut socket, &ws_error_event(400, "invalid_request", "model not supported by this api key")).await {
                            break;
                        }
                        continue;
                    }
                    let now = chrono::Utc::now();
                    let id = format!("resp_prewarm_{}", now.timestamp_nanos_opt().unwrap_or(0));
                    let mut response = serde_json::json!({
                        "id": id,
                        "object": "response",
                        "created_at": now.timestamp(),
                        "status": "in_progress",
                        "model": model,
                        "output": [],
                    });
                    let created = serde_json::json!({"type": "response.created", "sequence_number": 0, "response": response});
                    if !ws_send_json(&mut socket, &created).await {
                        break;
                    }
                    if let Some(obj) = response.as_object_mut() {
                        obj.insert("status".into(), serde_json::json!("completed"));
                        obj.insert("usage".into(), serde_json::json!({
                            "input_tokens": 0,
                            "input_tokens_details": {"cached_tokens": 0},
                            "output_tokens": 0,
                            "output_tokens_details": {"reasoning_tokens": 0},
                            "total_tokens": 0,
                        }));
                    }
                    let completed = serde_json::json!({"type": "response.completed", "sequence_number": 1, "response": response});
                    if !ws_send_json(&mut socket, &completed).await {
                        break;
                    }
                    continue;
                }
                if !ws_run_turn(&state, &mut socket, &headers, auth_info.as_ref(), fields).await {
                    break;
                }
            }
            "response.interrupt" | "response.cancel" => {}
            other => {
                let message = if other.is_empty() {
                    "Missing message type".to_string()
                } else {
                    format!("Unknown message type: {other}")
                };
                if !ws_send_json(&mut socket, &ws_error_event(400, "invalid_request", &message)).await {
                    break;
                }
            }
        }
    }
}
