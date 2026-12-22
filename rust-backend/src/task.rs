//! Background task scheduler (mirrors `internal/task/task.go` + `init.go` + `site.go`).

use std::collections::HashMap;
use std::sync::Arc;
use std::time::Duration;

use tokio::sync::watch;
use tokio_util::sync::CancellationToken;

use crate::settings;
use crate::state::AppState;

pub const TASK_STATS_SAVE: &str = "stats_save";
pub const TASK_LOG_CLEANUP: &str = "log_cleanup";
pub const TASK_PROXY_SUB_REFRESH: &str = "proxy_subscription_refresh";

fn spawn_task<F, Fut>(
    state: &Arc<AppState>,
    name: &str,
    interval: Duration,
    run_on_start: bool,
    func: F,
) where
    F: Fn(Arc<AppState>) -> Fut + Send + Sync + 'static,
    Fut: std::future::Future<Output = ()> + Send + 'static,
{
    if interval.is_zero() {
        return;
    }
    let (tx, mut rx) = watch::channel(Some(interval));
    if let Ok(mut reg) = state.task_registry.lock() {
        if reg.contains_key(name) {
            return;
        }
        reg.insert(name.to_string(), tx);
    }
    let cancel = CancellationToken::new();
    let state = state.clone();
    let func = Arc::new(func);
    tokio::spawn(async move {
        if run_on_start {
            let st = state.clone();
            let f = func.clone();
            tokio::spawn(async move { f(st).await });
        }
        let mut current = interval;
        let mut sleep = Box::pin(tokio::time::sleep(current));
        loop {
            tokio::select! {
                _ = cancel.cancelled() => break,
                _ = &mut sleep => {
                    let st = state.clone();
                    let f = func.clone();
                    tokio::spawn(async move { f(st).await });
                    sleep = Box::pin(tokio::time::sleep(current));
                }
                changed = rx.changed() => {
                    if changed.is_err() {
                        break;
                    }
                    let next = *rx.borrow();
                    match next {
                        None => break,
                        Some(d) if d.is_zero() => break,
                        Some(d) => {
                            current = d;
                            sleep = Box::pin(tokio::time::sleep(current));
                        }
                    }
                }
            }
        }
    });
}

pub fn init_and_spawn(state: Arc<AppState>) {
    // price update: interval in hours, run on start.
    let hours = state
        .setting_get_int(settings::KEY_MODEL_INFO_UPDATE_INTERVAL)
        .unwrap_or(24);
    if hours > 0 {
        spawn_task(
            &state,
            settings::KEY_MODEL_INFO_UPDATE_INTERVAL,
            Duration::from_secs((hours * 3600) as u64),
            true,
            |st| async move {
                let proxy_url = st
                    .setting_get_string(settings::KEY_PROXY_URL)
                    .unwrap_or_default();
                if let Err(e) = st.price.update_from_remote(&st.rhttp, &proxy_url).await {
                    tracing::warn!("failed to update price info: {e}");
                }
            },
        );
    }

    // stats save: interval in minutes, not on start.
    let minutes = state
        .setting_get_int(settings::KEY_STATS_SAVE_INTERVAL)
        .unwrap_or(10);
    if minutes > 0 {
        spawn_task(
            &state,
            TASK_STATS_SAVE,
            Duration::from_secs((minutes * 60) as u64),
            false,
            |st| async move {
                if let Err(e) = crate::op::stats::save_db(&st).await {
                    tracing::error!("stats save db error: {e}");
                }
            },
        );
    }

    // log cleanup: hourly, run on start.
    spawn_task(&state, TASK_LOG_CLEANUP, Duration::from_secs(3600), true, |st| async move {
        if let Err(e) = crate::op::requestlog::cleanup_task(&st).await {
            tracing::error!("request log cleanup failed: {e}");
        }
    });

    // proxy subscription refresh check: every 5 minutes.
    spawn_task(
        &state,
        TASK_PROXY_SUB_REFRESH,
        Duration::from_secs(300),
        false,
        |st| async move {
            crate::op::proxy_pool::proxy_subscription_auto_refresh_task(&st).await;
        },
    );

    // site sync / checkin tasks (hours).
    let site_sync_hours = state
        .setting_get_string(settings::KEY_SITE_SYNC_INTERVAL)
        .ok()
        .and_then(|v| v.trim().parse::<i64>().ok())
        .filter(|v| *v > 0)
        .unwrap_or(12);
    spawn_task(
        &state,
        settings::KEY_SITE_SYNC_INTERVAL,
        Duration::from_secs((site_sync_hours * 3600) as u64),
        true,
        |st| async move {
            crate::sitesync::site_sync_task(&st).await;
        },
    );
    let site_checkin_hours = state
        .setting_get_string(settings::KEY_SITE_CHECKIN_INTERVAL)
        .ok()
        .and_then(|v| v.trim().parse::<i64>().ok())
        .filter(|v| *v > 0)
        .unwrap_or(24);
    spawn_task(
        &state,
        settings::KEY_SITE_CHECKIN_INTERVAL,
        Duration::from_secs((site_checkin_hours * 3600) as u64),
        true,
        |st| async move {
            crate::sitesync::site_checkin_task(&st).await;
        },
    );

    // Async backfills (do not block startup).
    let st = state.clone();
    tokio::spawn(async move {
        let _ = crate::op::stats_monitor::backfill_site_model(&st).await;
        let _ = crate::op::stats_monitor::backfill_monitor(&st).await;
    });

    // Register task metadata names for dynamic updates visibility.
    let _: HashMap<String, ()> = HashMap::new();
}
