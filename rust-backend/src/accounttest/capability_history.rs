use std::sync::atomic::{AtomicU64, Ordering};

use super::capability_types::{CapabilityHistoryBatch, CapabilityHistoryResponse, CapabilityResult};
use super::paths::capability_history_path;
use crate::state::AppState;

const MAX_BATCHES: usize = 30;
const MAX_ITEMS: usize = 50;

static CAPABILITY_HISTORY_LOCK: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());
static TMP_COUNTER: AtomicU64 = AtomicU64::new(0);

fn read_history(path: &std::path::Path) -> CapabilityHistoryResponse {
    let Ok(data) = std::fs::read(path) else {
        return CapabilityHistoryResponse::default();
    };
    serde_json::from_slice(&data).unwrap_or_default()
}

fn write_history(path: &std::path::Path, history: &CapabilityHistoryResponse) -> Result<(), String> {
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
    }
    let data = serde_json::to_vec_pretty(history).map_err(|e| e.to_string())?;
    let counter = TMP_COUNTER.fetch_add(1, Ordering::Relaxed);
    let tmp = path.with_extension(format!("json.tmp-{counter}"));
    std::fs::write(&tmp, data).map_err(|e| e.to_string())?;
    if let Err(error) = std::fs::rename(&tmp, path) {
        let _ = std::fs::remove_file(&tmp);
        return Err(error.to_string());
    }
    Ok(())
}

pub async fn append_history(state: &AppState, mut result: CapabilityResult) -> Result<(), String> {
    let _guard = CAPABILITY_HISTORY_LOCK.lock().await;
    let path = capability_history_path(&state.config);
    if result.batch_id.is_empty() {
        result.batch_id = result.id.clone();
    }
    let mut history = read_history(&path);
    if let Some(batch) = history.batches.iter_mut().find(|b| b.id == result.batch_id) {
        batch.items.push(result);
        if batch.items.len() > MAX_ITEMS {
            let excess = batch.items.len() - MAX_ITEMS;
            batch.items.drain(0..excess);
        }
    } else {
        history.batches.push(CapabilityHistoryBatch {
            id: result.batch_id.clone(),
            created_at: result.started_at.clone(),
            effort: result.effort.clone(),
            case_ids: result.case_ids.clone(),
            custom_prompt: result.custom_prompt.clone(),
            items: vec![result],
        });
    }
    history.batches.sort_by(|a, b| b.created_at.cmp(&a.created_at));
    if history.batches.len() > MAX_BATCHES {
        history.batches.truncate(MAX_BATCHES);
    }
    write_history(&path, &history)
}

pub async fn list_history(state: &AppState) -> CapabilityHistoryResponse {
    let _guard = CAPABILITY_HISTORY_LOCK.lock().await;
    let mut history = read_history(&capability_history_path(&state.config));
    history.batches.sort_by(|a, b| b.created_at.cmp(&a.created_at));
    history
}

pub async fn delete_batch(state: &AppState, batch_id: &str) -> Result<(), String> {
    let _guard = CAPABILITY_HISTORY_LOCK.lock().await;
    let path = capability_history_path(&state.config);
    let mut history = read_history(&path);
    history.batches.retain(|batch| batch.id != batch_id);
    write_history(&path, &history)
}

pub async fn clear_history(state: &AppState) -> Result<(), String> {
    let _guard = CAPABILITY_HISTORY_LOCK.lock().await;
    let path = capability_history_path(&state.config);
    if let Err(error) = std::fs::remove_file(&path) {
        if error.kind() != std::io::ErrorKind::NotFound {
            return Err(error.to_string());
        }
    }
    Ok(())
}
