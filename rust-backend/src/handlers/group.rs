use std::sync::OnceLock;
use std::time::Duration;

use axum::body::Body;
use axum::extract::{Path, State};
use axum::http::{header, HeaderValue};
use axum::response::Response;
use axum::Json;
use bytes::Bytes;
use serde::Serialize;
use serde_json::Value;
use tokio::sync::broadcast;

use crate::db::models::Group;
use crate::relay::route::RouteState;
use crate::state::AppState;

#[derive(Clone)]
pub(crate) struct GroupEventMessage {
    pub event: &'static str,
    pub data: Value,
}

static GROUP_EVENTS: OnceLock<broadcast::Sender<GroupEventMessage>> = OnceLock::new();

fn group_event_sender() -> &'static broadcast::Sender<GroupEventMessage> {
    GROUP_EVENTS.get_or_init(|| broadcast::channel(64).0)
}

fn publish_group_event(event: &'static str, data: Value) {
    let _ = group_event_sender().send(GroupEventMessage { event, data });
}

pub(crate) fn subscribe_group_events() -> broadcast::Receiver<GroupEventMessage> {
    group_event_sender().subscribe()
}

#[derive(Serialize)]
struct GroupView {
    #[serde(flatten)]
    group: Group,
    runtime: RouteState,
}

fn group_view(group: Group) -> GroupView {
    let runtime = crate::relay::route::route_state_of(&group);
    GroupView { group, runtime }
}

pub async fn list(State(state): State<std::sync::Arc<AppState>>) -> Response {
    let groups = crate::op::group::list(&state)
        .into_iter()
        .map(group_view)
        .collect::<Vec<_>>();
    crate::resp::success(groups)
}

pub async fn get(State(state): State<std::sync::Arc<AppState>>, Path(id): Path<i32>) -> Response {
    match crate::op::group::get(&state, id) {
        Ok(g) => crate::resp::success(group_view(g)),
        Err(_) => crate::resp::error(404, "group not found"),
    }
}

pub async fn events() -> Response {
    let mut route_updates = crate::relay::route::open_route_stream();
    let mut group_events = subscribe_group_events();
    let stream = async_stream::stream! {
        let mut heartbeat = tokio::time::interval(Duration::from_secs(15));
        heartbeat.tick().await;
        loop {
            tokio::select! {
                _ = heartbeat.tick() => {
                    yield Ok::<Bytes, std::io::Error>(Bytes::from_static(b": ping\n\n"));
                }
                update = route_updates.recv() => {
                    match update {
                        Some(state) => {
                            if let Ok(data) = serde_json::to_string(&state) {
                                yield Ok::<Bytes, std::io::Error>(Bytes::from(format!("event: runtime\ndata: {data}\n\n")));
                            }
                        }
                        None => break,
                    }
                }
                event = group_events.recv() => {
                    match event {
                        Ok(msg) => {
                            if let Ok(data) = serde_json::to_string(&msg.data) {
                                yield Ok::<Bytes, std::io::Error>(Bytes::from(format!("event: {}\ndata: {data}\n\n", msg.event)));
                            }
                        }
                        Err(broadcast::error::RecvError::Lagged(_)) => continue,
                        Err(broadcast::error::RecvError::Closed) => break,
                    }
                }
            }
        }
    };
    let mut res = Response::new(Body::from_stream(stream));
    let headers = res.headers_mut();
    headers.insert(header::CONTENT_TYPE, HeaderValue::from_static("text/event-stream"));
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-cache"));
    headers.insert(header::CONNECTION, HeaderValue::from_static("keep-alive"));
    headers.insert("x-accel-buffering", HeaderValue::from_static("no"));
    res
}

pub async fn create(State(state): State<std::sync::Arc<AppState>>, Json(req): Json<crate::op::group::GroupCreateRequest>) -> Response {
    match crate::op::group::create(&state, &req).await {
        Ok(g) => {
            let view = group_view(g);
            let data = serde_json::to_value(&view).unwrap_or(Value::Null);
            publish_group_event("changed", data);
            crate::resp::success(view)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update(State(state): State<std::sync::Arc<AppState>>, Path(id): Path<String>, Json(req): Json<crate::op::group::GroupUpdateRequest>) -> Response {
    let Ok(id_num) = id.parse::<i32>() else { return crate::resp::error(400, crate::error::ERR_INVALID_PARAM); };
    match crate::op::group::update(&state, id_num, &req).await {
        Ok(g) => {
            crate::relay::route::reset_route_state(id_num);
            let view = group_view(g);
            let data = serde_json::to_value(&view).unwrap_or(Value::Null);
            publish_group_event("changed", data);
            crate::resp::success(view)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn delete(State(state): State<std::sync::Arc<AppState>>, Path(id): Path<String>) -> Response {
    let Ok(id_num) = id.parse::<i32>() else { return crate::resp::error(400, crate::error::ERR_INVALID_PARAM); };
    match crate::op::group::delete(&state, id_num).await {
        Ok(()) => {
            crate::relay::route::reset_route_state(id_num);
            publish_group_event("deleted", Value::from(id_num));
            crate::resp::success("group deleted successfully")
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn auto_group_config_get(State(state): State<std::sync::Arc<AppState>>) -> Response {
    match crate::op::group::auto_group_config_get(&state).await {
        Ok(c) => crate::resp::success(c),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn auto_group_config_update(State(state): State<std::sync::Arc<AppState>>, Json(req): Json<crate::op::group::GroupAutoGroupConfigUpdateRequest>) -> Response {
    match crate::op::group::auto_group_config_update(&state, &req).await {
        Ok(c) => crate::resp::success(c),
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(serde::Deserialize, Default)]
pub struct AutoGroupRunRequest { #[serde(default)] pub channel_ids: Vec<i32> }

pub async fn auto_group_run(State(state): State<std::sync::Arc<AppState>>, Json(req): Json<AutoGroupRunRequest>) -> Response {
    let ids = if req.channel_ids.is_empty() { None } else { Some(req.channel_ids.as_slice()) };
    match crate::op::group::run_group_auto_group(&state, ids).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}
