use std::sync::atomic::{AtomicU64, Ordering};

use super::capability_types::{CapabilityHistoryBatch, CapabilityHistoryResponse, CapabilityResult};
use super::paths::capability_history_path;
use crate::state::AppState;

const MAX_BATCHES: usize = 30;
const MAX_ITEMS: usize = 50;
const REPLY_LIMIT: usize = 4 * 1024;
const MAX_HISTORY_BYTES: usize = 16 * 1024 * 1024;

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
    result = sanitize_result_for_history(result);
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
    trim_history_size(&mut history, MAX_HISTORY_BYTES);
    write_history(&path, &history)
}

pub async fn list_history(state: &AppState) -> CapabilityHistoryResponse {
    let _guard = CAPABILITY_HISTORY_LOCK.lock().await;
    let mut history = read_history(&capability_history_path(&state.config));
    history.batches.sort_by(|a, b| b.created_at.cmp(&a.created_at));
    trim_history_size(&mut history, MAX_HISTORY_BYTES);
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

fn truncate_reply(text: String, limit: usize) -> String {
    if text.len() <= limit {
        return text;
    }
    let mut cut = limit;
    while cut > 0 && !text.is_char_boundary(cut) {
        cut -= 1;
    }
    format!("{}…", &text[..cut])
}

fn sanitize_result_for_history(mut result: CapabilityResult) -> CapabilityResult {
    for case in &mut result.cases {
        if case.reply.len() > REPLY_LIMIT {
            case.reply = truncate_reply(std::mem::take(&mut case.reply), REPLY_LIMIT);
        }
    }
    result
}

fn trim_history_size(history: &mut CapabilityHistoryResponse, max_bytes: usize) {
    loop {
        let Ok(data) = serde_json::to_vec_pretty(history) else {
            return;
        };
        if data.len() <= max_bytes {
            return;
        }
        if history.batches.len() > 1 {
            history.batches.pop();
            continue;
        }
        let Some(batch) = history.batches.first_mut() else {
            return;
        };
        if batch.items.len() > 1 {
            // Keep the newest items in a single oversized batch.
            batch.items.remove(0);
            continue;
        }
        return;
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::accounttest::capability_types::{
        CapabilityAggregate, CapabilityCaseResult, CapabilityHistoryBatch, CapabilityResult,
    };

    fn result_with_reply(batch: &str, reply: String) -> CapabilityResult {
        CapabilityResult {
            id: batch.into(),
            batch_id: batch.into(),
            case_ids: vec!["ifeval1075".into()],
            status: "completed".into(),
            started_at: format!("2026-12-23T00:00:0{}.000000000Z", batch.len() % 10),
            aggregate: CapabilityAggregate::default(),
            cases: vec![CapabilityCaseResult {
                case_id: "ifeval1075".into(),
                suite: "IFEval".into(),
                graded: true,
                status: "completed".into(),
                reply,
                ..Default::default()
            }],
            ..Default::default()
        }
    }

    #[test]
    fn history_truncates_replies_and_drops_oldest_batches_when_large() {
        let long = "测".repeat(2000);
        let sanitized = sanitize_result_for_history(result_with_reply("one", long));
        assert!(sanitized.cases[0].reply.len() <= REPLY_LIMIT + 3);
        assert!(sanitized.cases[0].reply.ends_with('…'));

        let mut history = CapabilityHistoryResponse {
            batches: (0..3)
                .map(|index| CapabilityHistoryBatch {
                    id: format!("b{index}"),
                    created_at: format!("2026-12-23T00:00:0{index}Z"),
                    items: vec![result_with_reply(&format!("b{index}"), "x".repeat(600))],
                    ..Default::default()
                })
                .collect(),
        };
        trim_history_size(&mut history, 1200);
        assert_eq!(history.batches.len(), 1);
        assert_eq!(history.batches[0].id, "b0");

        let mut single = CapabilityHistoryResponse {
            batches: vec![CapabilityHistoryBatch {
                id: "only".into(),
                created_at: "2026-12-23T00:00:00Z".into(),
                items: vec![
                    result_with_reply("old", "x".repeat(600)),
                    result_with_reply("mid", "x".repeat(600)),
                    result_with_reply("new", "x".repeat(600)),
                ],
                ..Default::default()
            }],
        };
        let single_cap = serde_json::to_vec_pretty(&CapabilityHistoryResponse {
            batches: vec![CapabilityHistoryBatch {
                id: "only".into(),
                created_at: "2026-12-23T00:00:00Z".into(),
                items: vec![single.batches[0].items[2].clone()],
                ..Default::default()
            }],
        })
        .expect("single json")
        .len();
        trim_history_size(&mut single, single_cap + 32);
        assert_eq!(single.batches[0].items.len(), 1);
        assert_eq!(single.batches[0].items[0].id, "new");
    }
}
