use std::sync::Arc;

use axum::extract::{Path, State};
use axum::response::Response;
use axum::Json;
use serde::Deserialize;

use crate::op::site_channel;
use crate::state::AppState;

fn parse_ids(site_id: &str, account_id: &str) -> Result<(i32, i32), Response> {
    let s = site_id
        .parse::<i32>()
        .map_err(|_| crate::resp::error(400, crate::error::ERR_INVALID_PARAM))?;
    let a = account_id
        .parse::<i32>()
        .map_err(|_| crate::resp::error(400, crate::error::ERR_INVALID_PARAM))?;
    Ok((s, a))
}

pub async fn list(State(state): State<Arc<AppState>>, uri: axum::http::Uri) -> Response {
    let include_history = match crate::handlers::setting::query_param(uri.query().unwrap_or(""), "include_history") {
        None => true,
        Some(v) => match v.trim().to_ascii_lowercase().as_str() {
            "true" | "1" => true,
            "false" | "0" => false,
            _ => return crate::resp::error(400, "invalid include_history"),
        },
    };
    match site_channel::site_channel_list(&state, include_history).await {
        Ok(cards) => crate::resp::success(cards),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn get_site(State(state): State<Arc<AppState>>, Path(site_id): Path<String>) -> Response {
    let Ok(id) = site_id.parse::<i32>() else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    match site_channel::site_channel_get(&state, id).await {
        Ok(card) => crate::resp::success(card),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn get_account(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn model_history(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    match site_channel::site_channel_model_history(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn create_key(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteChannelKeyCreateRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = crate::sitesync::create_account_token(&state, a, &req.group_key, &req.name).await {
        return crate::resp::error(500, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update_source_keys(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteSourceKeyUpdateRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    match site_channel::update_source_keys(&state, s, a, &req).await {
        Ok(()) => match site_channel::site_channel_account_get(&state, s, a).await {
            Ok(data) => crate::resp::success(data),
            Err(e) => crate::resp::error(500, e),
        },
        Err(e) => crate::resp::error(400, e),
    }
}

pub async fn update_group_projection(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteGroupProjectionUpdateRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site_channel::update_group_projection(&state, s, a, &req).await {
        return crate::resp::error(400, e);
    }
    if let Err(e) = crate::sitesync::project_account(&state, a).await {
        return crate::resp::error(500, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update_model_routes(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteModelRouteUpdateRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site_channel::update_model_routes(&state, s, a, &req).await {
        return crate::resp::error(400, e);
    }
    if let Err(e) = crate::sitesync::project_account(&state, a).await {
        return crate::resp::error(500, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update_model_disabled(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteModelDisableUpdateRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site_channel::update_model_disabled(&state, s, a, &req).await {
        return crate::resp::error(400, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn update_projected_channel_settings(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<Vec<site_channel::SiteProjectedChannelSettingsUpdateRequest>>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site_channel::update_projected_channel_settings(&state, s, a, &req).await {
        return crate::resp::error(400, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn add_manual_models(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteManualModelAddRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site_channel::add_manual_models(&state, s, a, &req).await {
        return crate::resp::error(400, e);
    }
    if let Err(e) = crate::sitesync::project_account(&state, a).await {
        return crate::resp::error(500, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn delete_manual_model(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
    body: Result<Json<site_channel::SiteManualModelDeleteRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    let Ok(Json(req)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    if let Err(e) = site_channel::delete_manual_model(&state, s, a, &req).await {
        return crate::resp::error(400, e);
    }
    if let Err(e) = crate::sitesync::project_account(&state, a).await {
        return crate::resp::error(500, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

pub async fn reset_model_routes(
    State(state): State<Arc<AppState>>,
    Path((site_id, account_id)): Path<(String, String)>,
) -> Response {
    let Ok((s, a)) = parse_ids(&site_id, &account_id) else {
        return crate::resp::error(400, crate::error::ERR_INVALID_PARAM);
    };
    if let Err(e) = site_channel::reset_model_routes(&state, s, a).await {
        return crate::resp::error(400, e);
    }
    match site_channel::site_channel_account_get(&state, s, a).await {
        Ok(data) => crate::resp::success(data),
        Err(e) => crate::resp::error(500, e),
    }
}

#[allow(dead_code)]
#[derive(Deserialize)]
struct _Unused;
