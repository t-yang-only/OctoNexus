use std::collections::BTreeSet;
use std::sync::Arc;

use axum::extract::{Path, State};
use axum::response::Response;
use axum::Json;

use crate::accounttest::history::{
    append_history, clear_history, delete_batch, list_history,
};
use crate::accounttest::capability_history::{
    append_history as append_capability_history, clear_history as clear_capability_history,
    delete_batch as delete_capability_batch, list_history as list_capability_history,
};
use crate::accounttest::runner::run_fingerprint;
use crate::accounttest::types::{
    AccountTarget, FingerprintRunRequest, TargetList,
};
use crate::accounttest::capability_types::CapabilityRunRequest;
use crate::state::AppState;

pub async fn targets(State(state): State<Arc<AppState>>) -> Response {
    let candidates = crate::op::channel::grant_candidates(&state);
    let mut accounts = Vec::with_capacity(candidates.len());
    let mut models = BTreeSet::new();
    for candidate in candidates {
        models.insert(candidate.model_name.clone());
        accounts.push(AccountTarget {
            channel_id: candidate.channel_id,
            channel_name: candidate.channel_name,
            key_name: candidate.key_name,
            model: candidate.model_name,
            protocols: candidate.protocols as u8,
            available: candidate.available,
        });
    }
    crate::resp::success(TargetList {
        accounts,
        models: models.into_iter().collect(),
    })
}

pub async fn fingerprint_status(State(state): State<Arc<AppState>>) -> Response {
    crate::resp::success(state.account_test.status().await)
}

pub async fn fingerprint_refresh(State(state): State<Arc<AppState>>) -> Response {
    crate::resp::success(state.account_test.refresh().await)
}

pub async fn fingerprint_run(
    State(state): State<Arc<AppState>>,
    body: Result<Json<FingerprintRunRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(request)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    match run_fingerprint(&state, request).await {
        Ok(result) => {
            if result.status != "cancelled" {
                if let Err(error) = append_history(&state, result.clone()).await {
                    tracing::warn!("failed to save account test history: {error}");
                }
            }
            crate::resp::success(result)
        }
        Err(error) => crate::resp::error(error.status_code, error.message),
    }
}

pub async fn history_list(State(state): State<Arc<AppState>>) -> Response {
    crate::resp::success(list_history(&state).await)
}

pub async fn history_clear(State(state): State<Arc<AppState>>) -> Response {
    match clear_history(&state).await {
        Ok(()) => crate::resp::success_none(),
        Err(error) => crate::resp::error(500, error),
    }
}

pub async fn history_delete(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    match delete_batch(&state, &id).await {
        Ok(()) => crate::resp::success_none(),
        Err(error) => crate::resp::error(500, error),
    }
}

pub async fn capability_catalog(State(_state): State<Arc<AppState>>) -> Response {
    match crate::accounttest::capability_catalog::catalog() {
        Ok(catalog) => crate::resp::success(catalog.clone()),
        Err(error) => crate::resp::error(500, error),
    }
}

pub async fn capability_run(
    State(state): State<Arc<AppState>>,
    body: Result<Json<CapabilityRunRequest>, axum::extract::rejection::JsonRejection>,
) -> Response {
    let Ok(Json(request)) = body else {
        return crate::resp::error(400, crate::error::ERR_INVALID_JSON);
    };
    match crate::accounttest::capability::run_capability_benchmark(&state, request).await {
        Ok(result) => {
            if result.status != "cancelled" {
                if let Err(error) = append_capability_history(&state, result.clone()).await {
                    tracing::warn!("failed to save capability test history: {error}");
                }
            }
            crate::resp::success(result)
        }
        Err(error) => crate::resp::error(error.status_code, error.message),
    }
}

pub async fn capability_history_list(State(state): State<Arc<AppState>>) -> Response {
    crate::resp::success(list_capability_history(&state).await)
}

pub async fn capability_history_clear(State(state): State<Arc<AppState>>) -> Response {
    match clear_capability_history(&state).await {
        Ok(()) => crate::resp::success_none(),
        Err(error) => crate::resp::error(500, error),
    }
}

pub async fn capability_history_delete(
    State(state): State<Arc<AppState>>,
    Path(id): Path<String>,
) -> Response {
    match delete_capability_batch(&state, &id).await {
        Ok(()) => crate::resp::success_none(),
        Err(error) => crate::resp::error(500, error),
    }
}
