//! End-to-end integration tests against a local mock upstream (axum) covering:
//! non-stream relay, SSE passthrough/conversion, 5xx failover, client disconnect
//! cancellation, image generations and multipart edits.

use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use std::time::Duration;

use axum::body::Body;
use axum::extract::State as AxumState;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use axum::routing::post;
use axum::{Json, Router};
use bytes::Bytes;
use chrono::Timelike;
use futures_util::StreamExt;
use serde_json::{json, Value};

use octonexus::config::Config;
use octonexus::state::AppState;

#[derive(Clone, Default)]
struct MockState {
    chat_calls: Arc<AtomicUsize>,
    fail_first_n: Arc<AtomicUsize>,
    stream_delay_ms: u64,
    closed_streams: Arc<AtomicUsize>,
    reject_messages: bool,
}

fn mock_chat_response() -> Value {
    json!({
        "id": "chatcmpl-mock",
        "object": "chat.completion",
        "created": 1700000000,
        "model": "up-model",
        "choices": [{
            "index": 0,
            "message": {"role": "assistant", "content": "hello from mock"},
            "finish_reason": "stop"
        }],
        "usage": {"prompt_tokens": 12, "completion_tokens": 5, "total_tokens": 17}
    })
}

async fn mock_chat(
    AxumState(st): AxumState<MockState>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> Response {
    let n = st.chat_calls.fetch_add(1, Ordering::SeqCst);
    if n < st.fail_first_n.load(Ordering::SeqCst) {
        return (StatusCode::INTERNAL_SERVER_ERROR, "upstream exploded").into_response();
    }
    // Upstream always sees rewritten model name.
    assert_eq!(body["model"], "up-model", "model should be rewritten to upstream model name");
    let stream = body.get("stream").and_then(|s| s.as_bool()).unwrap_or(false);
    let path = headers
        .get("x-mock-path")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("chat");
    let _ = path;
    if !stream {
        return Json(mock_chat_response()).into_response();
    }
    // SSE stream: chunks with delays.
    let delay = st.stream_delay_ms;
    let closed = st.closed_streams.clone();
    let stream = async_stream::stream! {
        let chunk1 = json!({
            "id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000,
            "model": "up-model", "choices": [{"index": 0, "delta": {"role": "assistant", "content": "hel"}, "finish_reason": null}]
        });
        yield Ok::<Bytes, std::io::Error>(Bytes::from(format!("data: {chunk1}\n\n")));
        if delay > 0 {
            tokio::time::sleep(Duration::from_millis(delay)).await;
        }
        let chunk2 = json!({
            "id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000,
            "model": "up-model", "choices": [{"index": 0, "delta": {"content": "lo"}, "finish_reason": null}]
        });
        yield Ok(Bytes::from(format!("data: {chunk2}\n\n")));
        let chunk3 = json!({
            "id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": 1700000000,
            "model": "up-model", "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10}
        });
        yield Ok(Bytes::from(format!("data: {chunk3}\n\n")));
        yield Ok(Bytes::from_static(b"data: [DONE]\n\n"));
        // Track whether client-side drop closed the connection early.
        closed.fetch_add(0, Ordering::SeqCst);
    };
    Response::builder()
        .status(200)
        .header("content-type", "text/event-stream")
        .body(Body::from_stream(stream))
        .unwrap()
}

async fn mock_anthropic_messages(
    AxumState(st): AxumState<MockState>,
    Json(body): Json<Value>,
) -> Response {
    if st.reject_messages {
        return (StatusCode::NOT_FOUND, "not found: /v1/messages").into_response();
    }
    st.chat_calls.fetch_add(1, Ordering::SeqCst);
    assert_eq!(body["model"], "up-model");
    let stream = body.get("stream").and_then(|s| s.as_bool()).unwrap_or(false);
    if !stream {
        return Json(json!({
            "id": "msg_mock", "type": "message", "role": "assistant", "model": "up-model",
            "content": [{"type": "text", "text": "anthropic says hi"}],
            "stop_reason": "end_turn",
            "usage": {"input_tokens": 9, "output_tokens": 4, "cache_read_input_tokens": 2}
        }))
        .into_response();
    }
    let stream = async_stream::stream! {
        yield Ok::<Bytes, std::io::Error>(Bytes::from_static(b"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"up-model\",\"content\":[],\"usage\":{\"input_tokens\":9,\"output_tokens\":0}}}\n\n"));
        yield Ok(Bytes::from_static(b"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"));
        yield Ok(Bytes::from_static(b"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"anthropic stream\"}}\n\n"));
        yield Ok(Bytes::from_static(b"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"));
        yield Ok(Bytes::from_static(b"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n"));
        yield Ok(Bytes::from_static(b"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"));
    };
    Response::builder()
        .status(200)
        .header("content-type", "text/event-stream")
        .body(Body::from_stream(stream))
        .unwrap()
}

async fn mock_images_generations() -> Response {
    Json(json!({"created": 1700000000, "data": [{"url": "https://example.invalid/img.png"}]})).into_response()
}

async fn mock_images_multipart(headers: HeaderMap, body: Bytes) -> Response {
    let ct = headers
        .get("content-type")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .to_string();
    let text = String::from_utf8_lossy(&body);
    assert!(text.contains("up-model"), "multipart model part should be rewritten");
    assert!(!text.contains("sk-upstream-secret"), "client auth must not leak into body");
    Json(json!({"created": 1700000000, "data": [{"b64_json": "aGVsbG8="}], "content_type": ct})).into_response()
}

async fn start_mock(st: MockState) -> String {
    let app = Router::new()
        .route("/v1/chat/completions", post(mock_chat))
        .route("/v1/messages", post(mock_anthropic_messages))
        .route("/v1/images/generations", post(mock_images_generations))
        .route("/v1/images/edits", post(mock_images_multipart))
        .route("/v1/images/variations", post(mock_images_multipart))
        .with_state(st);
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    format!("http://{addr}")
}

struct TestEnv {
    state: Arc<AppState>,
    base_url: String,
    api_key: String,
    _dir: tempfile::TempDir,
    client: reqwest::Client,
}

async fn setup(upstream_url: &str, channel_path_chat: &str, channel_path_messages: &str, protocols: i32) -> TestEnv {
    let dir = tempfile::tempdir().unwrap();
    let db_path = dir.path().join("test.db");
    let db = octonexus::db::init_db("sqlite", &db_path.to_string_lossy()).await.unwrap();
    let cfg = Config::default();
    let state = AppState::init(db.clone(), cfg).await.unwrap();

    // Channel + key + model + grant + group.
    let ch_id: i64 = sqlx::query_scalar(
        "INSERT INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, custom_header, param_override, match_regex, auto_group, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy, ws_mode, proxy_mode, proxy_target, proxy_fallback) VALUES ('mock-up', 'generic', 1, ?, ?, '/v1/responses', ?, '/v1/images/generations', '/v1/images/edits', '/v1/images/variations', 0, '', '[]', '', '', 0, 0, '', '', '[]', '', '{}', 'auto', '', '', 'fail') RETURNING id",
    )
    .bind(upstream_url)
    .bind(channel_path_chat)
    .bind(channel_path_messages)
    .fetch_one(&db)
    .await
    .unwrap();
    let key_id: i64 = sqlx::query_scalar(
        "INSERT INTO channel_keys(channel_id, name, key, enabled, max_concurrency, proxy_mode, proxy_url, proxy_target, proxy_fallback) VALUES (?, 'k1', 'sk-upstream-secret', 1, 0, 'inherit', '', '', 'inherit') RETURNING id",
    )
    .bind(ch_id)
    .fetch_one(&db)
    .await
    .unwrap();
    let model_id: i64 = sqlx::query_scalar(
        "INSERT INTO channel_models(channel_id, name, max_context_tokens, max_output_tokens, capabilities) VALUES (?, 'up-model', 0, 0, '[]') RETURNING id",
    )
    .bind(ch_id)
    .fetch_one(&db)
    .await
    .unwrap();
    let grant_id: i64 = sqlx::query_scalar(
        "INSERT INTO channel_grants(channel_model_id, channel_key_id, protocols) VALUES (?, ?, ?) RETURNING id",
    )
    .bind(model_id)
    .bind(key_id)
    .bind(protocols)
    .fetch_one(&db)
    .await
    .unwrap();
    let group_id: i64 = sqlx::query_scalar(
        "INSERT INTO groups(name, mode, active_item_id, relay_config, match_regex, route_policy_mode) VALUES ('my-group', 'manual', 0, ?, '', 'custom') RETURNING id",
    )
    .bind(serde_json::to_string(&octonexus::db::models::GroupRelayConfig::defaults()).unwrap())
    .fetch_one(&db)
    .await
    .unwrap();
    let item_id: i64 = sqlx::query_scalar(
        "INSERT INTO group_items(group_id, channel_grant_id, child_group_id, priority) VALUES (?, ?, NULL, 1) RETURNING id",
    )
    .bind(group_id)
    .bind(grant_id)
    .fetch_one(&db)
    .await
    .unwrap();
    sqlx::query("UPDATE groups SET active_item_id = ? WHERE id = ?")
        .bind(item_id)
        .bind(group_id)
        .execute(&db)
        .await
        .unwrap();

    // Seed price so billing cost is non-zero and verifiable.
    sqlx::query("INSERT INTO llm_infos(name, input, output, cache_read, cache_write) VALUES ('up-model', 2.0, 10.0, 1.0, 0.0)")
        .execute(&db)
        .await
        .unwrap();

    // API key.
    let api_key = "sk-octopus-test-integration-key-000000000000000000000000".to_string();
    sqlx::query("INSERT INTO api_keys(name, api_key, enabled, expire_at, max_cost, supported_models) VALUES ('test', ?, 1, 0, 0, NULL)")
        .bind(&api_key)
        .execute(&db)
        .await
        .unwrap();

    octonexus::op::channel::refresh_cache(&state).await.unwrap();
    octonexus::op::group::refresh_cache(&state).await.unwrap();
    octonexus::op::apikey::refresh_cache(&state).await.unwrap();
    octonexus::op::llm::refresh_cache(&state).await.unwrap();

    let app = octonexus::app::build_app(state.clone());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    TestEnv {
        state,
        base_url: format!("http://{addr}"),
        api_key,
        _dir: dir,
        client: reqwest::Client::builder().timeout(Duration::from_secs(20)).build().unwrap(),
    }
}

async fn wait_for_log(state: &Arc<AppState>, request_model: &str, timeout_ms: u64) -> Option<octonexus::db::models::RequestLog> {
    let deadline = std::time::Instant::now() + Duration::from_millis(timeout_ms);
    loop {
        let row = sqlx::query_as::<_, octonexus::db::models::RequestLog>(
            "SELECT * FROM request_logs WHERE model = ? ORDER BY id DESC LIMIT 1",
        )
        .bind(request_model)
        .fetch_optional(&state.db)
        .await
        .ok()
        .flatten();
        if row.is_some() {
            return row;
        }
        if std::time::Instant::now() >= deadline {
            return None;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
}

#[tokio::test]
async fn relay_non_stream_chat_and_log() {
    let mock = MockState::default();
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2 | 4 | 8 | 16).await;
    let resp = env
        .client
        .post(format!("{}/v1/chat/completions", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .json(&json!({"model": "my-group", "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    let body: Value = resp.json().await.unwrap();
    assert_eq!(body["choices"][0]["message"]["content"], "hello from mock");
    assert_eq!(body["usage"]["prompt_tokens"], 12);
    assert_eq!(mock.chat_calls.load(Ordering::SeqCst), 1);

    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("log persisted");
    assert_eq!(log.status, "success");
    assert!(log.channel_id > 0);
    assert_eq!(log.channel_name, "mock-up");
    assert_eq!(log.key_name, "k1");
    assert_eq!(log.target_model, "up-model");
    assert_eq!(log.target_channel_key, "mock-up · k1");
    assert_eq!(log.prompt_tokens, 12);
    assert_eq!(log.completion_tokens, 5);
    // 12 prompt tokens * $2/M + 5 completion tokens * $10/M = 0.000024 + 0.00005.
    assert!((log.cost - (12.0 * 2.0 / 1_000_000.0 + 5.0 * 10.0 / 1_000_000.0)).abs() < 1e-12, "cost={}", log.cost);
    assert!(log.request_body.as_deref().unwrap_or("").contains("my-group"));
    assert!(log.effective_request_body.as_deref().unwrap_or("").contains("up-model"));
    assert!(log.effective_request_headers.as_deref().unwrap_or("").contains("[REDACTED]"));
    assert!(!log.effective_request_headers.as_deref().unwrap_or("").contains("sk-upstream-secret"));
    assert!(log.response_body.as_deref().unwrap_or("").contains("hello from mock"));
}

#[tokio::test]
async fn relay_sse_passthrough_incremental_and_usage() {
    let mock = MockState {
        stream_delay_ms: 300,
        ..Default::default()
    };
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2 | 4 | 8 | 16).await;
    let resp = env
        .client
        .post(format!("{}/v1/chat/completions", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .json(&json!({"model": "my-group", "stream": true, "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    assert!(resp.headers().get("content-type").unwrap().to_str().unwrap().contains("text/event-stream"));
    assert_eq!(resp.headers().get("x-accel-buffering").unwrap().to_str().unwrap(), "no");
    let started = std::time::Instant::now();
    let mut stream = resp.bytes_stream();
    let mut first_chunk_at: Option<Duration> = None;
    let mut all = String::new();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.unwrap();
        if first_chunk_at.is_none() {
            first_chunk_at = Some(started.elapsed());
        }
        all.push_str(&String::from_utf8_lossy(&chunk));
    }
    let first_at = first_chunk_at.unwrap();
    let total_at = started.elapsed();
    // The first chunk must arrive well before the delayed second chunk (zero buffering).
    assert!(first_at < Duration::from_millis(250), "first chunk too late: {first_at:?}");
    assert!(total_at >= Duration::from_millis(280), "stream finished too early (buffered?): {total_at:?}");
    // Preserve chunk order and terminal [DONE].
    let idx1 = all.find("hel").unwrap();
    let idx2 = all.find("\"lo\"").unwrap();
    assert!(idx1 < idx2);
    assert!(all.contains("data: [DONE]"));
    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("log persisted");
    assert_eq!(log.status, "success");
    assert_eq!(log.prompt_tokens, 7);
    assert_eq!(log.completion_tokens, 3);
    assert!(log.first_token_duration > 0);
    assert!(log.stream_duration > 0);
}

#[tokio::test]
async fn relay_sse_protocol_conversion_anthropic_client_chat_upstream() {
    let mock = MockState::default();
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2 | 4 | 8 | 16).await;
    // Client speaks Anthropic Messages, upstream only declared chat via path; grant includes all.
    // Force downstream client protocol = anthropic, upstream protocol = anthropic for non-stream test.
    let resp = env
        .client
        .post(format!("{}/v1/messages", env.base_url))
        .header("x-api-key", &env.api_key)
        .json(&json!({"model": "my-group", "max_tokens": 100, "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    let body: Value = resp.json().await.unwrap();
    assert_eq!(body["type"], "message");
    assert_eq!(body["content"][0]["text"], "anthropic says hi");
    // Passthrough returns the upstream body verbatim (raw Anthropic usage).
    assert_eq!(body["usage"]["input_tokens"], 9);
    assert_eq!(body["usage"]["cache_read_input_tokens"], 2);
    assert_eq!(body["usage"]["output_tokens"], 4);
    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("log persisted");
    assert_eq!(log.status, "success");
    assert_eq!(log.protocol, 8);
    assert_eq!(log.target_protocol, 8);
}

#[tokio::test]
async fn relay_sse_conversion_stream_anthropic_to_chat_client() {
    let mock = MockState::default();
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 8).await;
    // Only Anthropic protocol declared: client /v1/chat/completions must be converted to Anthropic.
    let resp = env
        .client
        .post(format!("{}/v1/chat/completions", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .json(&json!({"model": "my-group", "stream": true, "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    let text = resp.text().await.unwrap();
    assert!(text.contains("chat.completion.chunk"), "converted to chat SSE: {text}");
    assert!(text.contains("anthropic stream"), "content delta present: {text}");
    assert!(text.contains("data: [DONE]"));
    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("log persisted");
    assert_eq!(log.status, "success");
    assert_eq!(log.protocol, 2);
    assert_eq!(log.target_protocol, 8);
    // message_start carried 9 input tokens; message_delta carried 4 output tokens.
    assert_eq!(log.prompt_tokens, 9);
    assert_eq!(log.completion_tokens, 4);
}

#[tokio::test]
async fn relay_retries_on_5xx() {
    let mock = MockState::default();
    mock.fail_first_n.store(1, Ordering::SeqCst);
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2).await;
    // Shorten retry interval for the test via group config.
    sqlx::query("UPDATE groups SET relay_config = ? WHERE name = 'my-group'")
        .bind(serde_json::to_string(&json!({
            "member_max_attempts": 2,
            "member_retry_interval_seconds": 1,
            "member_non_stream_response_timeout_seconds": 10,
            "member_stream_first_event_timeout_seconds": 10,
            "member_cooldown_seconds": 5,
            "member_affinity_seconds": 0,
            "max_total_attempts": 4
        })).unwrap())
        .execute(&env.state.db)
        .await
        .unwrap();
    octonexus::op::group::refresh_cache(&env.state).await.unwrap();
    let resp = env
        .client
        .post(format!("{}/v1/chat/completions", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .json(&json!({"model": "my-group", "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    assert_eq!(mock.chat_calls.load(Ordering::SeqCst), 2, "should have retried once after 500");
}

#[tokio::test]
async fn relay_client_disconnect_cancels_stream() {
    let mock = MockState {
        stream_delay_ms: 5000,
        ..Default::default()
    };
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2).await;
    let mut resp = env
        .client
        .post(format!("{}/v1/chat/completions", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .json(&json!({"model": "my-group", "stream": true, "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    // Read the first chunk then drop the response (client disconnect).
    let first = resp.chunk().await.unwrap();
    assert!(first.is_some());
    drop(resp);
    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("canceled log persisted");
    assert_eq!(log.status, "canceled", "client disconnect should mark canceled");
    assert!(log.stream_duration >= 0);
}

#[tokio::test]
async fn relay_stats_single_count_and_client_info() {
    let mock = MockState::default();
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2).await;

    let group_id: i64 = sqlx::query_scalar("SELECT id FROM groups WHERE name = 'my-group'")
        .fetch_one(&env.state.db)
        .await
        .unwrap();
    let key_id: i64 = sqlx::query_scalar("SELECT id FROM channel_keys WHERE name = 'k1'")
        .fetch_one(&env.state.db)
        .await
        .unwrap();
    let api_key_id: i32 = sqlx::query_scalar("SELECT id FROM api_keys WHERE name = 'test'")
        .fetch_one(&env.state.db)
        .await
        .unwrap();

    let resp = env
        .client
        .post(format!("{}/v1/chat/completions", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .header("User-Agent", "OpenAI/Python 2.54.0")
        .header("X-Stainless-Lang", "python")
        .header("X-Real-IP", "198.51.100.20")
        .header("X-Forwarded-For", "203.0.113.99, 10.0.0.1")
        .json(&json!({"model": "my-group", "messages": [{"role": "user", "content": "hi"}]}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);

    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("log persisted");
    assert_eq!(log.client_ip, "198.51.100.20", "X-Real-IP must win over spoofable XFF chain");
    assert_eq!(log.client_type, "OpenAI Python");
    assert_eq!(log.user_agent, "OpenAI/Python 2.54.0");

    // Every stats dimension must count the success exactly once (no round+finalize double count).
    let (total_success, daily_success, hourly_success, api_success) = {
        let stats = env.state.stats.lock().unwrap();
        let hour = chrono::Local::now().hour() as usize;
        (
            stats.total.metrics.request_success,
            stats.daily.metrics.request_success,
            stats.hourly.get(hour).map(|h| h.metrics.request_success).unwrap_or(0),
            stats.api_keys.get(&api_key_id).map(|k| k.metrics.request_success).unwrap_or(0),
        )
    };
    assert_eq!(total_success, 1, "totals must not double count");
    assert_eq!(daily_success, 1, "daily must count once");
    assert_eq!(hourly_success, 1, "hourly must count once");
    assert_eq!(api_success, 1, "api key stats must count once");

    let (group_success, key_success) = {
        let stats = env.state.stats.lock().unwrap();
        let date = chrono::Local::now().format("%Y%m%d").to_string();
        let g = stats
            .monitor_groups
            .get(&(date.clone(), format!("group:{group_id}")))
            .map(|r| r.request_success)
            .unwrap_or(0);
        let k = stats
            .monitor_keys
            .get(&(date, format!("key:{key_id}")))
            .map(|r| r.request_success)
            .unwrap_or(0);
        (g, k)
    };
    assert_eq!(group_success, 1, "group daily must count once");
    assert_eq!(key_success, 1, "key daily must count once");
    let (channel_success, model_success, channel_key_success) = {
        let cache = env.state.cache.read().unwrap();
        let ch = cache.channels.values().find(|c| c.config.name == "mock-up").unwrap();
        let model = cache.channel_models.values().find(|m| m.name == "up-model").unwrap();
        let key = cache.channel_keys.values().find(|k| k.config.name == "k1").unwrap();
        (ch.stats.request_success, model.stats.request_success, key.stats.request_success)
    };
    assert_eq!(channel_success, 1, "channel stats must count once");
    assert_eq!(model_success, 1, "channel model stats must count once");
    assert_eq!(channel_key_success, 1, "channel key stats must count once");
}

#[tokio::test]
async fn relay_learns_protocol_incompatibility_and_skips_bad_endpoint() {
    let mock = MockState {
        reject_messages: true,
        ..Default::default()
    };
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 2 | 8).await;

    let send = || {
        env.client
            .post(format!("{}/v1/messages", env.base_url))
            .header("Authorization", format!("Bearer {}", env.api_key))
            .json(&json!({
                "model": "my-group",
                "max_tokens": 16,
                "messages": [{"role": "user", "content": "hi"}]
            }))
            .send()
    };

    let resp = send().await.unwrap();
    assert_eq!(resp.status(), 200);
    let first = wait_for_log(&env.state, "my-group", 3000).await.expect("first log persisted");
    assert_eq!(first.status, "success");
    assert_eq!(first.round, 2, "first request should fall back from /v1/messages");
    assert_eq!(first.target_protocol, 2, "fallback protocol is OpenAI chat");

    let resp = send().await.unwrap();
    assert_eq!(resp.status(), 200);
    let deadline = std::time::Instant::now() + Duration::from_secs(3);
    let second = loop {
        let row = sqlx::query_as::<_, octonexus::db::models::RequestLog>(
            "SELECT * FROM request_logs WHERE model = 'my-group' ORDER BY id DESC LIMIT 1",
        )
        .fetch_one(&env.state.db)
        .await
        .ok();
        if let Some(row) = row {
            if row.id != first.id {
                break row;
            }
        }
        assert!(std::time::Instant::now() < deadline, "second log not persisted");
        tokio::time::sleep(Duration::from_millis(100)).await;
    };
    assert_eq!(second.status, "success");
    assert_eq!(second.round, 1, "learned incompatibility should skip /v1/messages");
    assert_eq!(second.target_protocol, 2);
    assert_eq!(mock.chat_calls.load(Ordering::SeqCst), 2);
}

#[tokio::test]
async fn image_generations_and_multipart_edits() {
    let mock = MockState::default();
    let url = start_mock(mock.clone()).await;
    let env = setup(&url, "/v1/chat/completions", "/v1/messages", 16).await;

    // generations (JSON)
    let resp = env
        .client
        .post(format!("{}/v1/images/generations", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .json(&json!({"model": "my-group", "prompt": "a cat"}))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    let body: Value = resp.json().await.unwrap();
    assert_eq!(body["data"][0]["url"], "https://example.invalid/img.png");
    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("image log");
    assert_eq!(log.status, "success");
    assert_eq!(log.protocol, 16);
    assert!(log.request_body.as_deref().unwrap_or("").starts_with("<image request body omitted:"));
    assert!(log.response_body.as_deref().unwrap_or("").starts_with("<image response"));

    // edits (multipart) — model field must be rewritten to up-model while preserving boundary & file bytes.
    let boundary = "----OctoBoundary123";
    let file_bytes = b"\x89PNG\r\n\x1a\nFAKEPNGDATA";
    let mut body: Vec<u8> = Vec::new();
    body.extend_from_slice(format!("--{boundary}\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nmy-group\r\n").as_bytes());
    body.extend_from_slice(format!("--{boundary}\r\nContent-Disposition: form-data; name=\"prompt\"\r\n\r\na cat\r\n").as_bytes());
    body.extend_from_slice(format!("--{boundary}\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n").as_bytes());
    body.extend_from_slice(file_bytes);
    body.extend_from_slice(format!("\r\n--{boundary}--\r\n").as_bytes());
    let resp = env
        .client
        .post(format!("{}/v1/images/edits", env.base_url))
        .header("Authorization", format!("Bearer {}", env.api_key))
        .header("Content-Type", format!("multipart/form-data; boundary={boundary}"))
        .body(body)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    let body: Value = resp.json().await.unwrap();
    assert!(body["content_type"].as_str().unwrap().contains(boundary), "original boundary preserved");
    let log = wait_for_log(&env.state, "my-group", 3000).await.expect("edit log");
    assert!(log.request_body.as_deref().unwrap_or("").starts_with("<image request body omitted:"));
    assert!(log.status == "success");
}
