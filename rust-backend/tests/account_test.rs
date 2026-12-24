use std::sync::Arc;

use axum::extract::State;
use axum::http::HeaderMap;
use axum::response::IntoResponse;
use axum::routing::post;
use axum::{Json, Router};
use octonexus::accounttest::runner::run_fingerprint;
use octonexus::accounttest::types::FingerprintRunRequest;
use octonexus::config::Config;
use octonexus::state::AppState;

type SeenRequests = Arc<tokio::sync::Mutex<Vec<(String, serde_json::Value)>>>;

#[tokio::test]
async fn fingerprint_refresh_downloads_reference_data() {
    if std::env::var("OCTONEXUS_TEST_DUBIAS_NETWORK").is_err() {
        eprintln!("skipping: OCTONEXUS_TEST_DUBIAS_NETWORK not set");
        return;
    }
    let dir = std::path::PathBuf::from("test-run").join(format!(
        "account-refresh-{}-{}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or_default()
    ));
    std::fs::create_dir_all(&dir).unwrap();
    let db_path = dir.join("test.db");
    let db = octonexus::db::init_db("sqlite", &db_path.to_string_lossy()).await.unwrap();
    let cfg = Config {
        database: octonexus::config::DatabaseConfig {
            db_type: "sqlite".into(),
            path: db_path.to_string_lossy().to_string(),
        },
        ..Config::default()
    };
    let state = AppState::init(db.clone(), cfg).await.unwrap();
    let status = state.account_test.refresh().await;
    assert!(status.ready, "refresh failed: {status:?}");
    assert!(status.error.is_none(), "refresh error: {status:?}");
    assert!(status.model_count.unwrap_or_default() >= 2);
    assert!(status.sample_count.unwrap_or_default() > 0);
    assert!(status.detector_sha256.is_some());
    assert!(status.built_at.is_some());
    assert!(dir.join("cache").join("dubias").join("data.bin").exists());
    let again = state.account_test.refresh().await;
    assert!(again.ready && again.error.is_none(), "second refresh failed: {again:?}");
    assert_eq!(again.detector_sha256, status.detector_sha256);
}

async fn mock_fingerprint(State(seen): State<SeenRequests>, headers: HeaderMap, Json(body): Json<serde_json::Value>) -> impl IntoResponse {
    seen.lock().await.push((headers.get("authorization").and_then(|v| v.to_str().ok()).unwrap_or("").to_string(), body));
    let numbers = (0..355)
        .map(|i| (((i * 97 + 13) % 355) + 1).to_string())
        .collect::<Vec<_>>()
        .join(", ");
    let frame = serde_json::json!({
        "id": "chatcmpl-fp",
        "model": "upstream-real-model",
        "choices": [{"index": 0, "delta": {"content": numbers}, "finish_reason": null}]
    });
    (
        [("content-type", "text/event-stream")],
        format!("data: {frame}\n\ndata: [DONE]\n\n"),
    )
}

#[tokio::test]
async fn fingerprint_end_to_end_with_reference_data() {
    let Ok(source_dir) = std::env::var("OCTONEXUS_DUBIAS_DIR") else {
        eprintln!("skipping: OCTONEXUS_DUBIAS_DIR not set");
        return;
    };
    let source = std::path::Path::new(&source_dir).join("data.bin");
    if !source.exists() {
        eprintln!("skipping: {} missing", source.display());
        return;
    }
    let dir = std::path::PathBuf::from("test-run").join(format!(
        "account-test-{}-{}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or_default()
    ));
    std::fs::create_dir_all(&dir).unwrap();
    let db_path = dir.join("test.db");
    let cache_path = dir.join("cache").join("dubias").join("data.bin");
    std::fs::create_dir_all(cache_path.parent().unwrap()).unwrap();
    std::fs::copy(&source, &cache_path).unwrap();

    let seen: SeenRequests = Arc::default();
    let app = Router::new()
        .route("/v1/chat/completions", post(mock_fingerprint))
        .with_state(seen.clone());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    let upstream = format!("http://{addr}");

    let db = octonexus::db::init_db("sqlite", &db_path.to_string_lossy()).await.unwrap();
    let cfg = Config {
        database: octonexus::config::DatabaseConfig {
            db_type: "sqlite".into(),
            path: db_path.to_string_lossy().to_string(),
        },
        ..Config::default()
    };
    let state = AppState::init(db.clone(), cfg).await.unwrap();
    let channel_id: i64 = sqlx::query_scalar(
        "INSERT INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, custom_header, param_override, match_regex, auto_group, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy, ws_mode, proxy_mode, proxy_target, proxy_fallback) VALUES ('mock-fp', 'generic', 1, ?, '/v1/chat/completions', '/v1/responses', '/v1/messages', '/v1/images/generations', '/v1/images/edits', '/v1/images/variations', 0, '', ?, ?, '', 0, 0, '', '', '[]', '', '{}', 'auto', '', '', 'fail') RETURNING id",
    )
    .bind(&upstream)
    .bind(r#"[{"header_key":"X-Test-Header","header_value":"fp-value"}]"#)
    .bind(r#"{"temperature":0.1,"model":"ignored","stream":false}"#)
    .fetch_one(&db)
    .await
    .unwrap();
    let key_id: i64 = sqlx::query_scalar(
        "INSERT INTO channel_keys(channel_id, name, key, enabled, max_concurrency, proxy_mode, proxy_url, proxy_target, proxy_fallback) VALUES (?, 'default', 'upstream-secret', 1, 0, 'inherit', '', '', 'inherit') RETURNING id",
    )
    .bind(channel_id)
    .fetch_one(&db)
    .await
    .unwrap();
    let model_id: i64 = sqlx::query_scalar(
        "INSERT INTO channel_models(channel_id, name, max_context_tokens, max_output_tokens, capabilities) VALUES (?, 'gpt-6.3-astra', 0, 0, '[]') RETURNING id",
    )
    .bind(channel_id)
    .fetch_one(&db)
    .await
    .unwrap();
    let protocol_chat = octonexus::db::models::PROTOCOL_OPENAI_CHAT_COMPLETION as i32;
    sqlx::query("INSERT INTO channel_grants(channel_model_id, channel_key_id, protocols) VALUES (?, ?, ?)")
        .bind(model_id)
        .bind(key_id)
        .bind(protocol_chat)
        .execute(&db)
        .await
        .unwrap();
    octonexus::op::channel::refresh_cache(&state).await.unwrap();

    let result = run_fingerprint(
        &state,
        FingerprintRunRequest {
            batch_id: "test-batch".into(),
            channel_id: channel_id as i32,
            key_name: "default".into(),
            model: "gpt-6.3-astra".into(),
            protocol: 0,
            effort: "high".into(),
        },
    )
    .await
    .expect("fingerprint run");
    assert_eq!(result.status, "completed", "error={:?} samples={:?}", result.error, result.samples);
    assert!(result.decision.is_some());
    assert!(result.match_verdict.is_some());
    assert!(!result.candidates.is_empty());
    assert_eq!(result.samples.len(), 3);
    for sample in &result.samples {
        assert_eq!(sample.status, "completed", "sample error: {:?}", sample.error);
        assert!(sample.accepted_count >= 200);
        assert_eq!(sample.response_model.as_deref(), Some("upstream-real-model"));
    }
    assert_eq!(result.response_models, vec!["upstream-real-model".to_string()]);
    assert_eq!(result.protocol, protocol_chat as u8);
    assert!(result.detector_model_count.unwrap_or_default() >= 2);
    let requests = seen.lock().await;
    assert_eq!(requests.len(), 3);
    for (auth, body) in requests.iter() {
        assert_eq!(auth, "Bearer upstream-secret");
        assert_eq!(body["model"], "gpt-6.3-astra");
        assert_eq!(body["temperature"], 0.1);
        assert_eq!(body["stream"], true);
        assert!(body["messages"][0]["content"].as_str().is_some_and(|s| !s.is_empty()));
    }

    // History helpers share the same JSON format as Go.
    octonexus::accounttest::history::append_history(&state, result.clone()).await.unwrap();
    let history = octonexus::accounttest::history::list_history(&state).await;
    assert_eq!(history.batches.len(), 1);
    assert_eq!(history.batches[0].items.len(), 1);
    octonexus::accounttest::history::delete_batch(&state, "test-batch").await.unwrap();
    assert!(octonexus::accounttest::history::list_history(&state).await.batches.is_empty());
}
