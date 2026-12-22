use axum::extract::State;
use axum::response::Response;
use serde_json::json;
use crate::state::AppState;

pub async fn daily(State(state): State<std::sync::Arc<AppState>>) -> Response {
    let now = chrono::Local::now();
    let weekday = chrono::Datelike::weekday(&now).num_days_from_sunday() as i64;
    let since = (now.date_naive() - chrono::Duration::days(weekday + 53 * 7)).format("%Y%m%d").to_string();
    let items: Vec<crate::db::models::StatsDaily> = sqlx::query_as("SELECT * FROM stats_dailies WHERE date >= ? ORDER BY date")
        .bind(&since).fetch_all(&state.db).await.unwrap_or_default();
    let max_request_count = items.iter().map(|d| d.metrics.request_success + d.metrics.request_failed).max().unwrap_or(0);
    crate::resp::success(json!({"max_request_count": max_request_count, "items": items}))
}

pub async fn hourly(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::stats::get_hourly(&state))
}
pub async fn total(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::stats::get_total(&state))
}
pub async fn apikey(State(state): State<std::sync::Arc<AppState>>) -> Response {
    crate::resp::success(crate::op::stats::list_apikey(&state))
}
