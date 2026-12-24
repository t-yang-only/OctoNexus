use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use super::paths::history_path;
use super::types::{FingerprintResult, HistoryBatch, HistoryResponse};
use crate::state::AppState;

const MAX_BATCHES: usize = 30;
const MAX_ITEMS: usize = 50;

static HISTORY_LOCK: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());
static TMP_COUNTER: AtomicU64 = AtomicU64::new(0);

fn read_history(path: &std::path::Path) -> HistoryResponse {
    let Ok(data) = std::fs::read(path) else {
        return HistoryResponse::default();
    };
    serde_json::from_slice(&data).unwrap_or_default()
}

fn write_history(path: &std::path::Path, history: &HistoryResponse) -> Result<(), String> {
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

pub async fn append_history(state: &AppState, mut result: FingerprintResult) -> Result<(), String> {
    let _guard = HISTORY_LOCK.lock().await;
    let path = history_path(&state.config);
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
        let effort = result.effort.clone();
        history.batches.push(HistoryBatch {
            id: result.batch_id.clone(),
            created_at: result.started_at.clone(),
            effort,
            items: vec![result],
        });
    }
    history.batches.sort_by(|a, b| b.created_at.cmp(&a.created_at));
    if history.batches.len() > MAX_BATCHES {
        history.batches.truncate(MAX_BATCHES);
    }
    write_history(&path, &history)
}

pub async fn list_history(state: &AppState) -> HistoryResponse {
    let _guard = HISTORY_LOCK.lock().await;
    let mut history = read_history(&history_path(&state.config));
    history.batches.sort_by(|a, b| b.created_at.cmp(&a.created_at));
    history
}

pub async fn delete_batch(state: &AppState, batch_id: &str) -> Result<(), String> {
    let _guard = HISTORY_LOCK.lock().await;
    let path = history_path(&state.config);
    let mut history = read_history(&path);
    history.batches.retain(|b| b.id != batch_id);
    write_history(&path, &history)
}

pub async fn clear_history(state: &AppState) -> Result<(), String> {
    let _guard = HISTORY_LOCK.lock().await;
    let path = history_path(&state.config);
    if let Err(error) = std::fs::remove_file(&path) {
        if error.kind() != std::io::ErrorKind::NotFound {
            return Err(error.to_string());
        }
    }
    Ok(())
}

pub fn random_id() -> String {
    let mut bytes = [0u8; 8];
    rand::RngCore::fill_bytes(&mut rand::rngs::OsRng, &mut bytes);
    if bytes.iter().all(|b| *b == 0) {
        return format!(
            "{:x}",
            SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .map(|d| d.as_nanos())
                .unwrap_or_default()
        );
    }
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}
