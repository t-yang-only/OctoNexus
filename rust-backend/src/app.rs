//! Router assembly mirroring `internal/server/server.go` + route registrations.

use std::sync::Arc;

use axum::extract::State;
use axum::http::{HeaderMap, Method, StatusCode, Uri};
use axum::middleware::{from_fn, from_fn_with_state};
use axum::response::{IntoResponse, Response};
use axum::routing::{delete, get, post, put};
use axum::Router;

use crate::handlers;
use crate::middleware;
use crate::state::AppState;

async fn static_handler(State(_state): State<Arc<AppState>>, method: Method, uri: Uri, headers: HeaderMap) -> Response {
    if method != Method::GET && method != Method::HEAD {
        return (StatusCode::NOT_FOUND, "404 page not found").into_response();
    }
    let path = uri.path();
    if path.starts_with("/api") {
        return (StatusCode::NOT_FOUND, "404 page not found").into_response();
    }
    let clean = path.trim_start_matches('/');
    let normalized = if clean.is_empty() { "/" } else { &format!("/{clean}") };
    // Check whether the exact file exists; otherwise Go falls through to gin 404.
    let exists = crate::static_files::exists(normalized);
    if exists {
        crate::static_files::serve(normalized, &headers)
    } else {
        (StatusCode::NOT_FOUND, "404 page not found").into_response()
    }
}

/// Build the full application router (middleware order mirrors Gin:
/// recovery → logger (debug) → CORS → static → routes).
pub fn build_app(state: Arc<AppState>) -> Router {
    let auth = from_fn_with_state(state.clone(), middleware::require_auth);
    let api_key_auth = from_fn_with_state(state.clone(), middleware::require_api_key);

    // --- /api/v1/user ---
    let user_public = Router::new()
        .route("/login", post(handlers::user::login))
        .layer(from_fn(middleware::require_json));
    let user_auth = Router::new()
        .route("/change-password", post(handlers::user::change_password))
        .route("/change-username", post(handlers::user::change_username))
        .route("/status", get(handlers::user::status))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());

    // --- /api/v1/apikey ---
    let apikey_admin = Router::new()
        .route("/create", post(handlers::apikey::create))
        .route("/list", get(handlers::apikey::list))
        .route("/update", post(handlers::apikey::update))
        .route("/delete/{id}", delete(handlers::apikey::delete))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());
    let apikey_user = Router::new()
        .route("/stats", get(handlers::apikey::stats))
        .route("/login", get(handlers::apikey::login_api_key))
        .layer(api_key_auth.clone());

    // --- /api/v1/channel ---
    let channel_json = Router::new()
        .route("/detail/{id}", get(handlers::channel::detail))
        .route("/stats", get(handlers::channel::stats_list))
        .route("/grants", get(handlers::channel::grants))
        .route("/create", post(handlers::channel::create))
        .route("/update", post(handlers::channel::update))
        .route("/enable", post(handlers::channel::enable))
        .route("/delete/{id}", delete(handlers::channel::delete))
        .route("/fetch-model", post(handlers::channel::fetch_model))
        .route("/test", post(handlers::channel::test_channel))
        .route("/probe-concurrency", post(handlers::channel::probe_concurrency))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());
    let channel_balance = Router::new()
        .route("/balance", get(handlers::channel::balance))
        .layer(auth.clone());

    // --- /api/v1/group ---
    let group_routes = Router::new()
        .route("/list", get(handlers::group::list))
        .route("/get/{id}", get(handlers::group::get))
        .route("/events", get(handlers::group::events))
        .route("/create", post(handlers::group::create))
        .route("/update/{id}", post(handlers::group::update))
        .route("/delete/{id}", delete(handlers::group::delete))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());
    let group_auto = Router::new()
        .route("/config", get(handlers::group::auto_group_config_get))
        .route("/config", put(handlers::group::auto_group_config_update))
        .route("/run", post(handlers::group::auto_group_run))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());

    // --- /api/v1/model ---
    let model_admin = Router::new()
        .route("/list", get(handlers::model::list_llm))
        .route("/create", post(handlers::model::create_llm))
        .route("/update", post(handlers::model::update_llm))
        .route("/delete", post(handlers::model::delete_llm))
        .route("/update-price", post(handlers::model::update_llm_price))
        .route("/rebuild-price", post(handlers::model::rebuild_llm_price))
        .route("/clear-price", post(handlers::model::clear_llm_price))
        .route("/last-update-time", get(handlers::model::last_update_time))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());
    let model_v1 = Router::new()
        .route("/models", get(handlers::model::get_model_list))
        .layer(api_key_auth.clone());

    // --- /api/v1/setting ---
    let setting_routes = Router::new()
        .route("/list", get(handlers::setting::list))
        .route("/set", post(handlers::setting::set).layer(from_fn(middleware::require_json)))
        .route(
            "/search-test",
            post(handlers::setting::search_test).layer(from_fn(middleware::require_json)),
        )
        .route("/export", get(handlers::setting::export_db))
        .route("/import", post(handlers::setting::import_db))
        .layer(auth.clone());

    // --- /api/v1/stats ---
    let stats_routes = Router::new()
        .route("/daily", get(handlers::stats::daily))
        .route("/hourly", get(handlers::stats::hourly))
        .route("/total", get(handlers::stats::total))
        .route("/apikey", get(handlers::stats::apikey))
        .layer(auth.clone());

    // --- /api/v1/log ---
    let log_routes = Router::new()
        .route("/overview/stream", get(handlers::log::stream_overview))
        .route("/list", get(handlers::log::list))
        .route("/summary", get(handlers::log::summary))
        .route("/stats", get(handlers::log::stats))
        .route("/site-action-targets", get(handlers::log::site_action_targets))
        .route("/detail/{id}", get(handlers::log::detail))
        .route("/request-body/{id}", get(handlers::log::request_body))
        .route("/response-body/{id}", get(handlers::log::response_body))
        .route("/log-response-body/{id}", get(handlers::log::log_response_body))
        .route("/stop/{id}", post(handlers::log::stop))
        .route("/stop/{id}/{round}", post(handlers::log::stop_round))
        .route("/cleanup", post(handlers::log::cleanup))
        .route("/clear", delete(handlers::log::clear))
        .layer(auth.clone());

    // --- /api/v1/monitor ---
    let monitor_routes = Router::new()
        .route("/tokens", get(handlers::monitor::tokens))
        .route("/channel-status", get(handlers::monitor::channel_status))
        .route("/channel-status/targets", put(handlers::monitor::put_targets))
        .route("/channel-status/mode", put(handlers::monitor::put_mode))
        .route("/channel-status/delete", post(handlers::monitor::delete_item))
        .route("/clients", get(handlers::monitor::clients))
        .layer(auth.clone());

    // --- /api/v1/proxy ---
    let proxy_routes = Router::new()
        .route("/engine/status", get(handlers::proxy::engine_status))
        .route("/engine/config", put(handlers::proxy::update_engine_config).layer(from_fn(middleware::require_json)))
        .route("/engine/restart", post(handlers::proxy::restart_engine))
        .route("/subscriptions", get(handlers::proxy::list_subscriptions))
        .route("/subscriptions", post(handlers::proxy::create_subscription).layer(from_fn(middleware::require_json)))
        .route("/subscriptions/{id}", put(handlers::proxy::update_subscription).layer(from_fn(middleware::require_json)))
        .route("/subscriptions/{id}", delete(handlers::proxy::delete_subscription))
        .route("/subscriptions/{id}/refresh", post(handlers::proxy::refresh_subscription))
        .route("/nodes", get(handlers::proxy::list_nodes))
        .route("/nodes/test", post(handlers::proxy::test_nodes).layer(from_fn(middleware::require_json)))
        .layer(auth.clone());

    // --- /api/v1/account-test ---
    let account_test_routes = Router::new()
        .route("/targets", get(handlers::account_test::targets))
        .route("/fingerprint/status", get(handlers::account_test::fingerprint_status))
        .route(
            "/fingerprint/refresh",
            post(handlers::account_test::fingerprint_refresh).layer(from_fn(middleware::require_json)),
        )
        .route(
            "/fingerprint/run",
            post(handlers::account_test::fingerprint_run).layer(from_fn(middleware::require_json)),
        )
        .route(
            "/history",
            get(handlers::account_test::history_list).delete(handlers::account_test::history_clear),
        )
        .route("/history/{id}", delete(handlers::account_test::history_delete))
        .route("/capability/catalog", get(handlers::account_test::capability_catalog))
        .route(
            "/capability/run",
            post(handlers::account_test::capability_run).layer(from_fn(middleware::require_json)),
        )
        .route(
            "/capability/history",
            get(handlers::account_test::capability_history_list).delete(handlers::account_test::capability_history_clear),
        )
        .route("/capability/history/{id}", delete(handlers::account_test::capability_history_delete))
        .layer(auth.clone());

    // --- /api/v1/site ---
    let site_json = Router::new()
        .route("/import/all-api-hub", post(handlers::site::import_all_api_hub))
        .route("/import/metapi", post(handlers::site::import_metapi))
        .route("/account/sync/{id}", post(handlers::site::sync_account))
        .route("/account/checkin/{id}", post(handlers::site::checkin_account))
        .route("/sync-all", post(handlers::site::sync_all))
        .route("/checkin-all", post(handlers::site::checkin_all))
        .route("/create", post(handlers::site::create))
        .route("/update", post(handlers::site::update))
        .route("/enable", post(handlers::site::enable))
        .route("/detect", post(handlers::site::detect))
        .route("/batch", post(handlers::site::batch))
        .route("/batch/edit", post(handlers::site::batch_edit))
        .route("/account/create", post(handlers::site::create_account))
        .route("/account/update", post(handlers::site::update_account))
        .route("/account/enable", post(handlers::site::enable_account))
        .route("/archive/{id}", post(handlers::site::archive_site))
        .route("/restore/{id}", post(handlers::site::restore_site))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());
    let site_plain = Router::new()
        .route("/list", get(handlers::site::list))
        .route("/archived", get(handlers::site::list_archived))
        .route("/last-sync-time", get(handlers::site::last_sync_time))
        .route("/last-checkin-time", get(handlers::site::last_checkin_time))
        .route("/{id}/available-models", get(handlers::site::available_models))
        .route("/delete/{id}", delete(handlers::site::delete_site))
        .route("/account/delete/{id}", delete(handlers::site::delete_account))
        .layer(auth.clone());

    // --- /api/v1/site-channel ---
    let site_channel_read = Router::new()
        .route("/list", get(handlers::site_channel::list))
        .route("/{site_id}", get(handlers::site_channel::get_site))
        .route("/{site_id}/account/{account_id}", get(handlers::site_channel::get_account))
        .route("/{site_id}/account/{account_id}/model-history", get(handlers::site_channel::model_history))
        .layer(auth.clone());
    let site_channel_write = Router::new()
        .route("/{site_id}/account/{account_id}/keys", post(handlers::site_channel::create_key))
        .route("/{site_id}/account/{account_id}/source-keys", put(handlers::site_channel::update_source_keys))
        .route("/{site_id}/account/{account_id}/group-projection", put(handlers::site_channel::update_group_projection))
        .route("/{site_id}/account/{account_id}/model-routes", put(handlers::site_channel::update_model_routes))
        .route("/{site_id}/account/{account_id}/model-disabled", put(handlers::site_channel::update_model_disabled))
        .route("/{site_id}/account/{account_id}/projected-channel-settings", put(handlers::site_channel::update_projected_channel_settings))
        .route("/{site_id}/account/{account_id}/manual-models", post(handlers::site_channel::add_manual_models))
        .route("/{site_id}/account/{account_id}/manual-models/delete", post(handlers::site_channel::delete_manual_model))
        .route("/{site_id}/account/{account_id}/model-routes/reset", post(handlers::site_channel::reset_model_routes))
        .layer(from_fn(middleware::require_json))
        .layer(auth.clone());

    // --- /api/v1/update ---
    let update_routes = Router::new()
        .route("/", get(handlers::update::latest).post(handlers::update::update_func))
        .route("/now-version", get(handlers::update::now_version))
        .layer(auth.clone());

    // --- /v1 relay ---
    let relay_routes = Router::new()
        .route("/chat/completions", post(handlers::relay::forward_chat))
        .route("/responses", post(handlers::relay::forward_responses))
        .route("/responses", get(handlers::relay::ws_responses))
        .route("/messages", post(handlers::relay::forward_messages))
        .route(
            "/search",
            post(handlers::search::search_post).get(handlers::search::search_get),
        )
        .route("/images/generations", post(handlers::relay::forward_image_generations))
        .route("/images/edits", post(handlers::relay::forward_image_edits))
        .route("/images/variations", post(handlers::relay::forward_image_variations))
        .layer(api_key_auth.clone());

    let api = Router::new()
        .nest("/api/v1/user", user_public.merge(user_auth))
        .nest("/api/v1/apikey", apikey_admin.merge(apikey_user))
        .nest("/api/v1/channel", channel_json.merge(channel_balance))
        .nest("/api/v1/group/auto-group", group_auto)
        .nest("/api/v1/group", group_routes)
        .nest("/api/v1/model", model_admin)
        .nest("/api/v1/setting", setting_routes)
        .nest("/api/v1/stats", stats_routes)
        .nest("/api/v1/log", log_routes)
        .nest("/api/v1/monitor", monitor_routes)
        .nest("/api/v1/proxy", proxy_routes)
        .nest("/api/v1/account-test", account_test_routes)
        .nest("/api/v1/site-channel", site_channel_read.merge(site_channel_write))
        .nest("/api/v1/site", site_json.merge(site_plain))
        .nest("/api/v1/update", update_routes)
        .nest("/v1", relay_routes.merge(model_v1));

    Router::new()
        .merge(api)
        .fallback(static_handler)
        .layer(from_fn_with_state(state.clone(), middleware::cors_middleware))
        .with_state(state)
}
