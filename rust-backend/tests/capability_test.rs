use std::collections::HashMap;
use std::sync::Arc;

use axum::extract::State;
use axum::http::HeaderMap;
use axum::response::IntoResponse;
use axum::routing::post;
use axum::{Json, Router};
use octonexus::accounttest::capability::run_capability_benchmark;
use octonexus::accounttest::capability_catalog::{catalog, case_by_id};
use octonexus::accounttest::capability_types::{CapabilityCatalogCase, CapabilityRunRequest};
use octonexus::config::Config;
use octonexus::state::AppState;
use serde_json::{json, Value};

fn mock_reply(entry: &CapabilityCatalogCase, variant: &str) -> String {
    let Some(rule) = entry.rules.first() else {
        return format!("manual reply for {}", entry.id);
    };
    match rule.kind.as_str() {
        "json" => r#"{"ok": true}"#.into(),
        "noComma" => "A response without commas".into(),
        "bullets" => (0..rule.count).map(|_| "* point").collect::<Vec<_>>().join("\n"),
        "placeholders" => (0..rule.count).map(|_| "[field]").collect::<Vec<_>>().join(" "),
        "choice" => {
            if variant == "wrong" {
                "Answer: Z".into()
            } else {
                format!("Answer: {}", rule.answer)
            }
        }
        "boldInteger" => format!("The answer is **{}**.", rule.answer),
        "solution" => {
            let answers: Vec<String> = rule
                .answers
                .iter()
                .enumerate()
                .map(|(i, answer)| {
                    if variant == "partial" && i > 0 {
                        "wrong".to_string()
                    } else {
                        answer.clone()
                    }
                })
                .collect();
            format!("Reasoning.\n<solution>{}</solution>", answers.join(", "))
        }
        "jsonFields" => {
            let mut map = serde_json::Map::new();
            for (i, field) in rule.fields.iter().enumerate() {
                if variant == "partial" && i == 0 {
                    map.insert(field.name.clone(), json!("__wrong__"));
                } else {
                    map.insert(field.name.clone(), field.value.clone());
                }
            }
            Value::Object(map).to_string()
        }
        _ => String::new(),
    }
}

type Captured = Arc<tokio::sync::Mutex<Vec<Value>>>;

async fn mock_chat(
    State((replies, captured)): State<(Arc<HashMap<String, String>>, Captured)>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> impl IntoResponse {
    captured.lock().await.push(body.clone());
    let prompt = body["messages"]
        .as_array()
        .and_then(|messages| messages.last())
        .and_then(|message| message["content"].as_str())
        .unwrap_or("");
    let reply = replies
        .get(prompt)
        .cloned()
        .unwrap_or_else(|| "unexpected prompt".into());
    let auth = headers
        .get("authorization")
        .and_then(|value| value.to_str().ok())
        .unwrap_or("")
        .to_string();
    if auth != "Bearer upstream-secret" {
        return (
            axum::http::StatusCode::UNAUTHORIZED,
            Json(json!({"error": {"message": format!("bad auth {auth}")}})),
        )
            .into_response();
    }
    if headers.get("x-cap-test").and_then(|value| value.to_str().ok()) != Some("present") {
        return (
            axum::http::StatusCode::BAD_REQUEST,
            Json(json!({"error": {"message": "missing custom header"}})),
        )
            .into_response();
    }
    (
        axum::http::StatusCode::OK,
        Json(json!({
            "id": "chatcmpl-cap",
            "model": "mock-cap-model",
            "choices": [{
                "index": 0,
                "message": {"role": "assistant", "content": reply},
                "finish_reason": "stop"
            }],
            "usage": {"prompt_tokens": 12, "completion_tokens": 7, "total_tokens": 19}
        })),
    )
        .into_response()
}

#[tokio::test]
async fn capability_benchmark_full_mock_flow() {
    let dir = std::path::PathBuf::from("test-run").join(format!(
        "capability-test-{}-{}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or_default()
    ));
    std::fs::create_dir_all(&dir).unwrap();
    let db_path = dir.join("test.db");

    let case_ids = vec![
        "ifeval1075".to_string(),
        "simple1".to_string(),
        "livezebra5".to_string(),
        "animation".to_string(),
    ];
    let mut replies = HashMap::new();
    for id in &case_ids {
        let entry = case_by_id(id).expect("catalog case");
        let variant = if id == "livezebra5" { "partial" } else { "" };
        replies.insert(entry.prompt.clone(), mock_reply(&entry, variant));
    }
    let replies = Arc::new(replies);
    let captured: Captured = Arc::default();
    let app = Router::new()
        .route("/v1/chat/completions", post(mock_chat))
        .with_state((replies, captured.clone()));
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
        "INSERT INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, custom_header, param_override, match_regex, auto_group, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy, ws_mode, proxy_mode, proxy_target, proxy_fallback) VALUES ('mock-cap', 'generic', 1, ?, '/v1/chat/completions', '/v1/responses', '/v1/messages', '/v1/images/generations', '/v1/images/edits', '/v1/images/variations', 0, '', ?, ?, '', 0, 0, '', '', '[]', '', '{}', 'auto', '', '', 'fail') RETURNING id",
    )
    .bind(&upstream)
    .bind(r#"[{"header_key":"X-Cap-Test","header_value":"present"}]"#)
    .bind(r#"{"temperature":0.2,"model":"ignored","stream":true}"#)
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
        "INSERT INTO channel_models(channel_id, name, max_context_tokens, max_output_tokens, capabilities) VALUES (?, 'capability-model', 0, 0, '[]') RETURNING id",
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

    let result = run_capability_benchmark(
        &state,
        CapabilityRunRequest {
            batch_id: "cap-batch-1".into(),
            channel_id: channel_id as i32,
            key_name: "default".into(),
            model: "capability-model".into(),
            protocol: 0,
            effort: "high".into(),
            case_ids: case_ids.clone(),
            custom_prompt: String::new(),
        },
    )
    .await
    .expect("capability run");
    assert_eq!(result.status, "completed", "error={}", result.error);
    assert_eq!(result.cases.len(), 4);
    assert_eq!(captured.lock().await.len(), 4);
    let requests = captured.lock().await;
    for request in requests.iter() {
        assert_eq!(request["model"], "capability-model");
        assert_eq!(request["stream"], false);
        assert_eq!(request["reasoning_effort"], "high");
        assert_eq!(request["temperature"], 0.2);
        assert!(request["messages"][0]["content"]
            .as_str()
            .is_some_and(|content| content.contains("Do not use external tools")));
    }
    drop(requests);

    let by_id: HashMap<&str, &_> = result
        .cases
        .iter()
        .map(|item| (item.case_id.as_str(), item))
        .collect();
    let ifeval = by_id["ifeval1075"].score.as_ref().expect("score");
    assert_eq!(ifeval.status, "passed");
    assert_eq!(ifeval.total, 1);
    assert_eq!(ifeval.passed, 1);
    let simple = by_id["simple1"].score.as_ref().expect("score");
    assert_eq!(simple.status, "passed");
    assert_eq!(simple.answer.as_deref(), Some("passed"));
    let zebra = by_id["livezebra5"].score.as_ref().expect("score");
    assert_eq!(zebra.status, "partial");
    assert_eq!(zebra.passed, 1);
    assert_eq!(zebra.total, 4);
    assert_eq!(zebra.answer.as_deref(), Some("partial"));
    assert!(!by_id["animation"].graded);
    assert!(by_id["animation"].score.is_none());
    assert_eq!(by_id["animation"].status, "completed");
    for item in &result.cases {
        assert_eq!(item.response_model, "mock-cap-model");
        assert_eq!(item.usage.as_ref().map(|u| u.total_tokens), Some(19));
    }
    let agg = &result.aggregate;
    assert_eq!(agg.total_cases, 4);
    assert_eq!(agg.completed_cases, 4);
    assert_eq!(agg.graded_cases, 3);
    assert_eq!(agg.manual_cases, 1);
    assert_eq!(agg.passed_checks, 3);
    assert_eq!(agg.total_checks, 6);
    assert_eq!(agg.score, Some(0.5));
    assert_eq!(agg.verdict, "average");
    assert_eq!(agg.passed_cases, 2);
    assert_eq!(agg.partial_cases, 1);
    assert_eq!(agg.categories.len(), 4);
    assert_eq!(agg.categories[0].suite, "IFEval");
    assert_eq!(agg.categories[0].verdict, "excellent");
    assert_eq!(agg.categories[2].suite, "LiveBench");
    assert_eq!(agg.categories[2].verdict, "weak");
    assert_eq!(agg.categories[3].suite, "Manual");
    assert_eq!(agg.categories[3].verdict, "manual_only");

    octonexus::accounttest::capability_history::append_history(&state, result.clone())
        .await
        .unwrap();
    let history = octonexus::accounttest::capability_history::list_history(&state).await;
    assert_eq!(history.batches.len(), 1);
    assert_eq!(history.batches[0].id, "cap-batch-1");
    assert_eq!(history.batches[0].items.len(), 1);
    octonexus::accounttest::capability_history::delete_batch(&state, "cap-batch-1")
        .await
        .unwrap();
    assert!(octonexus::accounttest::capability_history::list_history(&state)
        .await
        .batches
        .is_empty());
}

#[tokio::test]
async fn capability_custom_case_and_validation() {
    let dir = std::path::PathBuf::from("test-run").join(format!(
        "capability-custom-{}-{}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or_default()
    ));
    std::fs::create_dir_all(&dir).unwrap();
    let db_path = dir.join("test.db");
    let mut replies = HashMap::new();
    replies.insert("Say hello".to_string(), "Custom reply".to_string());
    let captured: Captured = Arc::default();
    let app = Router::new()
        .route("/v1/chat/completions", post(mock_chat))
        .with_state((Arc::new(replies), captured));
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
        "INSERT INTO channels(name, dialect, enabled, base_url, openai_chat_completion_path, openai_response_path, anthropic_message_path, openai_image_generation_path, openai_image_edit_path, openai_image_variation_path, proxy, channel_proxy, custom_header, param_override, match_regex, auto_group, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone, route_policy, ws_mode, proxy_mode, proxy_target, proxy_fallback) VALUES ('mock-cap-custom', 'generic', 1, ?, '/v1/chat/completions', '/v1/responses', '/v1/messages', '/v1/images/generations', '/v1/images/edits', '/v1/images/variations', 0, '', ?, '', '', 0, 0, '', '', '[]', '', '{}', 'auto', '', '', 'fail') RETURNING id",
    )
    .bind(&upstream)
    .bind(r#"[{"header_key":"X-Cap-Test","header_value":"present"}]"#)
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
        "INSERT INTO channel_models(channel_id, name, max_context_tokens, max_output_tokens, capabilities) VALUES (?, 'capability-custom-model', 0, 0, '[]') RETURNING id",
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

    assert!(run_capability_benchmark(
        &state,
        CapabilityRunRequest {
            channel_id: channel_id as i32,
            model: "capability-custom-model".into(),
            case_ids: vec!["unknown-case".into()],
            ..Default::default()
        }
    )
    .await
    .is_err());
    assert!(run_capability_benchmark(
        &state,
        CapabilityRunRequest {
            channel_id: channel_id as i32,
            model: "capability-custom-model".into(),
            case_ids: vec!["custom".into()],
            ..Default::default()
        }
    )
    .await
    .is_err());
    let result = run_capability_benchmark(
        &state,
        CapabilityRunRequest {
            channel_id: channel_id as i32,
            model: "capability-custom-model".into(),
            case_ids: vec!["custom".into()],
            custom_prompt: "Say hello".into(),
            ..Default::default()
        },
    )
    .await
    .expect("custom run");
    assert_eq!(result.status, "completed");
    assert_eq!(result.cases.len(), 1);
    assert_eq!(result.cases[0].prompt, "Say hello");
    assert!(!result.cases[0].graded);
    assert_eq!(result.aggregate.verdict, "manual_only");
    assert_eq!(catalog().expect("catalog").cases.len(), 19);
}

#[test]
fn capability_catalog_counts() {
    let data = catalog().expect("catalog");
    assert_eq!(data.cases.len(), 19);
    assert_eq!(data.default_case_ids.len(), 8);
    assert_eq!(data.full_case_ids.len(), 16);
    assert_eq!(data.manual_case_ids.len(), 3);
    assert!(data.delivery_instructions.contains("Do not use external tools"));
}
