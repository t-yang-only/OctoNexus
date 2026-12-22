use std::sync::Arc;

use axum::body::Body;
use axum::extract::{Path, State};
use axum::http::{header, HeaderMap};
use axum::response::Response;
use axum::Json;
use serde::Deserialize;
use serde_json::json;

use crate::db::models::*;
use crate::error::ERR_INVALID_PARAM;
use crate::op::site;
use crate::sitesync;
use crate::state::AppState;

fn parse_id(raw: &str) -> Result<i32, Response> {
    raw.parse::<i32>()
        .map_err(|_| crate::resp::error(400, ERR_INVALID_PARAM))
}

pub async fn list(State(state): State<Arc<AppState>>) -> Response {
    match site::site_list(&state).await {
        Ok(sites) => crate::resp::success(sites),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn list_archived(State(state): State<Arc<AppState>>) -> Response {
    match site::site_list_archived(&state).await {
        Ok(sites) => crate::resp::success(sites),
        Err(e) => crate::resp::error(500, e),
    }
}

async fn read_import_payload(headers: &HeaderMap, body: &[u8]) -> Result<Vec<u8>, String> {
    let ct = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    if ct.contains("multipart/form-data") {
        return crate::handlers::setting::extract_multipart_file_pub(ct, body);
    }
    Ok(body.to_vec())
}

pub async fn import_all_api_hub(
    State(state): State<Arc<AppState>>,
    headers: HeaderMap,
    body: axum::body::Bytes,
) -> Response {
    let payload = match read_import_payload(&headers, &body).await {
        Ok(p) => p,
        Err(e) => return crate::resp::error(400, e),
    };
    match sitesync::import_sites(&state, &payload).await {
        Ok((result, sync_ids)) => {
            if !sync_ids.is_empty() {
                let st = state.clone();
                tokio::spawn(async move {
                    for id in sync_ids {
                        let _ = sitesync::sync_account(&st, id).await;
                    }
                });
            }
            crate::resp::success(result)
        }
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn import_metapi(
    State(state): State<Arc<AppState>>,
    headers: HeaderMap,
    body: axum::body::Bytes,
) -> Response {
    let payload = match read_import_payload(&headers, &body).await {
        Ok(p) => p,
        Err(e) => return crate::resp::error(400, e),
    };
    match sitesync::import_sites(&state, &payload).await {
        Ok((result, _)) => crate::resp::success(result),
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn create(
    State(state): State<Arc<AppState>>,
    body: Result<Json<Site>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(mut site)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site::validate_site(&mut site) {
        return crate::resp::error(400, e);
    }
    if let Err(e) = site::site_create(&state, &mut site).await {
        return crate::resp::error(500, e);
    }
    crate::resp::success(site)
}

pub async fn update(
    State(state): State<Arc<AppState>>,
    body: Result<Json<serde_json::Value>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(v)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    let req = match site::SiteUpdateRequest::from_value(&v) {
        Ok(r) => r,
        Err(e) => return crate::resp::error(400, e),
    };
    match site::site_update(&state, &req).await {
        Ok(updated) => {
            let st = state.clone();
            let site_id = updated.id;
            tokio::spawn(async move {
                let _ = sitesync::project_site(&st, site_id).await;
            });
            crate::resp::success(updated)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

#[derive(Debug, Deserialize)]
pub struct EnableReq {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub enabled: bool,
}

pub async fn enable(
    State(state): State<Arc<AppState>>,
    body: Result<Json<EnableReq>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    match site::site_enabled(&state, req.id, req.enabled).await {
        Ok(()) => {
            let st = state.clone();
            let site_id = req.id;
            tokio::spawn(async move {
                let _ = sitesync::project_site(&st, site_id).await;
            });
            crate::resp::success_none()
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn delete_site(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match sitesync::delete_site(&state, id_num).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn archive_site(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match sitesync::archive_site(&state, id_num).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn restore_site(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match site::site_restore(&state, id_num).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn create_account(
    State(state): State<Arc<AppState>>,
    body: Result<Json<SiteAccount>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(mut account)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site::validate_site_account(&mut account) {
        return crate::resp::error(400, e);
    }
    if let Err(e) = site::site_account_create(&state, &mut account).await {
        return crate::resp::error(500, e);
    }
    let created = match site::site_account_get(&state, account.id).await {
        Ok(a) => a,
        Err(e) => return crate::resp::error(500, e),
    };
    if created.enabled && created.auto_sync {
        let st = state.clone();
        let account_id = created.id;
        tokio::spawn(async move {
            let _ = sitesync::sync_account(&st, account_id).await;
        });
    }
    crate::resp::success(created)
}

pub async fn update_account(
    State(state): State<Arc<AppState>>,
    body: Result<Json<serde_json::Value>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(v)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    let req = match site::SiteAccountUpdateRequest::from_value(&v) {
        Ok(r) => r,
        Err(e) => return crate::resp::error(400, e),
    };
    match site::site_account_update(&state, &req).await {
        Ok(account) => {
            let st = state.clone();
            let account_id = account.id;
            let auto_sync = account.auto_sync;
            tokio::spawn(async move {
                let _ = sitesync::project_account(&st, account_id).await;
                if auto_sync {
                    let _ = sitesync::sync_account(&st, account_id).await;
                }
            });
            crate::resp::success(account)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn enable_account(
    State(state): State<Arc<AppState>>,
    body: Result<Json<EnableReq>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    match site::site_account_enabled(&state, req.id, req.enabled).await {
        Ok(()) => {
            let st = state.clone();
            let account_id = req.id;
            tokio::spawn(async move {
                let _ = sitesync::project_account(&st, account_id).await;
            });
            crate::resp::success_none()
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn delete_account(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match sitesync::delete_site_account(&state, id_num).await {
        Ok(()) => crate::resp::success_none(),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn sync_account(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match sitesync::sync_account(&state, id_num).await {
        Ok(result) => crate::resp::success(result),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn checkin_account(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match sitesync::checkin_account(&state, id_num).await {
        Ok(result) => crate::resp::success(result),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn sync_all(State(state): State<Arc<AppState>>) -> Response {
    let st = state.clone();
    tokio::spawn(async move {
        sitesync::sync_all(&st).await;
    });
    crate::resp::success_none()
}

pub async fn checkin_all(State(state): State<Arc<AppState>>) -> Response {
    let st = state.clone();
    tokio::spawn(async move {
        sitesync::checkin_all(&st).await;
    });
    crate::resp::success_none()
}

pub async fn last_sync_time(State(state): State<Arc<AppState>>) -> Response {
    let t = state
        .site_batch_times
        .lock()
        .ok()
        .and_then(|g| g.last_sync_all);
    match t {
        Some(dt) => crate::resp::success(dt.to_rfc3339()),
        None => crate::resp::success("0001-01-01T00:00:00Z"),
    }
}

pub async fn last_checkin_time(State(state): State<Arc<AppState>>) -> Response {
    let t = state
        .site_batch_times
        .lock()
        .ok()
        .and_then(|g| g.last_checkin_all);
    match t {
        Some(dt) => crate::resp::success(dt.to_rfc3339()),
        None => crate::resp::success("0001-01-01T00:00:00Z"),
    }
}

#[derive(Debug, Deserialize)]
pub struct DetectReq {
    #[serde(default)]
    pub url: String,
}

pub async fn detect(
    State(state): State<Arc<AppState>>,
    body: Result<Json<DetectReq>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if req.url.trim().is_empty() {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    }
    match site::detect_platform(&state, &req.url).await {
        Ok((platform, default_route_type)) => {
            let mut obj = serde_json::Map::new();
            obj.insert("platform".into(), json!(platform));
            if !default_route_type.is_empty() {
                obj.insert("default_route_type".into(), json!(default_route_type));
            }
            crate::resp::success(serde_json::Value::Object(obj))
        }
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn batch(
    State(state): State<Arc<AppState>>,
    body: Result<Json<site::SiteBatchRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if !matches!(req.action.as_str(), "enable" | "disable" | "delete") {
        return crate::resp::error(400, "invalid action");
    }
    if req.ids.is_empty() {
        return crate::resp::error(400, "ids is required");
    }
    match site::site_batch_apply(&state, &req).await {
        Ok((result, affected)) => {
            for id in affected {
                let st = state.clone();
                tokio::spawn(async move {
                    let _ = sitesync::project_site(&st, id).await;
                });
            }
            crate::resp::success(result)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn batch_edit(
    State(state): State<Arc<AppState>>,
    body: Result<Json<site::SiteBatchEditRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if req.ids.is_empty() {
        return crate::resp::error(400, "ids is required");
    }
    let add_tags = site::normalize_tags(&req.add_tags);
    let remove_tags = site::normalize_tags(&req.remove_tags);
    if let Err(e) = site::validate_tags(&add_tags) {
        return crate::resp::error(400, e);
    }
    if req.upserts.is_empty() && req.delete_keys.is_empty() && add_tags.is_empty() && remove_tags.is_empty() {
        return crate::resp::error(400, "nothing to edit");
    }
    let normalized = site::SiteBatchEditRequest {
        ids: req.ids.clone(),
        add_tags,
        remove_tags,
        upserts: req.upserts.clone(),
        delete_keys: req.delete_keys.clone(),
    };
    match site::site_batch_edit(&state, &normalized).await {
        Ok((result, affected)) => {
            for id in affected {
                let st = state.clone();
                tokio::spawn(async move {
                    let _ = sitesync::project_site(&st, id).await;
                });
            }
            crate::resp::success(result)
        }
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn available_models(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    let Ok(id_num) = parse_id(&id) else {
        return crate::resp::error(400, ERR_INVALID_PARAM);
    };
    match site::site_available_models(&state, id_num).await {
        Ok(models) => crate::resp::success(json!({"site_id": id_num, "models": models})),
        Err(e) => crate::resp::error(500, e),
    }
}

#[allow(dead_code)]
pub fn _unused(_: Body) {}
