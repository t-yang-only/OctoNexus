use std::sync::Arc;

use axum::extract::{Path, State};
use axum::response::Response;
use axum::Json;
use serde::Deserialize;

use crate::op::proxy_pool;
use crate::state::AppState;

pub async fn engine_status(State(state): State<Arc<AppState>>) -> Response {
    crate::resp::success(proxy_pool::proxy_engine_status_payload(&state).await)
}

pub async fn update_engine_config(
    State(state): State<Arc<AppState>>,
    Json(input): Json<proxy_pool::ProxyEngineConfigInput>,
) -> Response {
    match proxy_pool::proxy_engine_update_config(&state, &input).await {
        Ok(result) => {
            let mut payload = proxy_pool::proxy_engine_status_payload(&state).await;
            if let Some(r) = result {
                if let Some(obj) = payload.as_object_mut() {
                    obj.insert("reload_action".into(), serde_json::json!(r.action));
                }
            }
            crate::resp::success(payload)
        }
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn restart_engine(State(state): State<Arc<AppState>>) -> Response {
    match proxy_pool::proxy_engine_restart(&state).await {
        Ok(()) => crate::resp::success(proxy_pool::proxy_engine_status_payload(&state).await),
        Err(e) => crate::resp::error(502, e),
    }
}

pub async fn list_subscriptions(State(state): State<Arc<AppState>>) -> Response {
    match proxy_pool::subscription_list(&state).await {
        Ok(v) => crate::resp::success(v),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn create_subscription(
    State(state): State<Arc<AppState>>,
    Json(input): Json<proxy_pool::ProxySubscriptionInput>,
) -> Response {
    match proxy_pool::subscription_create(&state, &input).await {
        Ok(res) => crate::resp::success(res),
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn update_subscription(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
    Json(input): Json<proxy_pool::ProxySubscriptionInput>,
) -> Response {
    let Ok(id_num) = id.parse::<u32>() else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    if id_num == 0 {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    }
    match proxy_pool::subscription_update(&state, id_num, &input).await {
        Ok(view) => crate::resp::success(view),
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn delete_subscription(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<u32>() else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    if id_num == 0 {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    }
    match proxy_pool::subscription_delete(&state, id_num).await {
        Ok((ch, keys)) => crate::resp::success(serde_json::json!({
            "affected_channels": ch,
            "affected_keys": keys,
        })),
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn refresh_subscription(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = id.parse::<u32>() else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    if id_num == 0 {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    }
    match proxy_pool::subscription_refresh(&state, id_num).await {
        Ok(res) => crate::resp::success(res),
        Err(e) => crate::resp::error(502, e),
    }
}

pub async fn list_nodes(State(state): State<Arc<AppState>>) -> Response {
    match proxy_pool::nodes_and_groups_list(&state).await {
        Ok(payload) => crate::resp::success(payload),
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(Debug, Deserialize, Default)]
pub struct TestNodesInput {
    #[serde(default)]
    pub target: String,
    #[serde(default)]
    pub targets: Vec<String>,
}

pub async fn test_nodes(
    State(state): State<Arc<AppState>>,
    Json(input): Json<TestNodesInput>,
) -> Response {
    let mut targets = input.targets;
    if targets.is_empty() && !input.target.is_empty() {
        targets.push(input.target);
    }
    match proxy_pool::targets_test(&state, &targets).await {
        Ok(results) => crate::resp::success(serde_json::json!({"results": results})),
        Err(e) => crate::resp::error(400, e),
    }
}
