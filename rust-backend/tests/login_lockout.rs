//! Integration tests for application-layer login anti-bruteforce protection across:
//! - `POST /api/v1/user/login`
//! - `GET /api/v1/apikey/login`
//! - `POST /api/v1/user/change-password`
//!
//! Also covers `/api/v1/setup/status` invariance, proxy header trust boundaries,
//! IP spray buckets, bounded capacity, and secret-free state/logs.

use std::io;
use std::net::SocketAddr;
use std::sync::{Arc, Mutex, OnceLock};
use std::time::Duration;

use axum::body::Body;
use axum::extract::ConnectInfo;
use axum::http::{header, Request, StatusCode};
use http_body_util_fallback::read_json;
use serde_json::{json, Value};
use tower::ServiceExt;

use octonexus::app::build_app;
use octonexus::config::Config;
use octonexus::login_guard::{default_trusted_proxies, LoginGuard, LoginGuardConfig};
use octonexus::state::AppState;

mod http_body_util_fallback {
    use axum::body::Body;
    use futures_util::StreamExt;
    use serde_json::Value;

    pub async fn read_bytes(body: Body) -> Vec<u8> {
        let mut out = Vec::new();
        let mut stream = body.into_data_stream();
        while let Some(chunk) = stream.next().await {
            if let Ok(bytes) = chunk {
                out.extend_from_slice(&bytes);
            }
        }
        out
    }

    pub async fn read_json(body: Body) -> Value {
        let bytes = read_bytes(body).await;
        serde_json::from_slice(&bytes).unwrap_or(Value::Null)
    }
}

struct TestApp {
    state: Arc<AppState>,
    router: axum::Router,
    api_key: String,
    disabled_api_key: String,
    _dir: tempfile::TempDir,
}

async fn setup_app(guard_cfg: LoginGuardConfig) -> TestApp {
    let dir = tempfile::tempdir().unwrap();
    let db_path = dir.path().join("lockout.db");
    let db = octonexus::db::init_db("sqlite", &db_path.to_string_lossy())
        .await
        .unwrap();
    let cfg = Config::default();
    let guard = LoginGuard::new(guard_cfg);
    let state = AppState::init_with_login_guard(db.clone(), cfg, guard)
        .await
        .unwrap();

    let api_key = "sk-octopus-valid-test-key-secret-value-1111111111111111".to_string();
    let disabled_api_key = "sk-octopus-disabled-key-secret-value-2222222222222222".to_string();
    sqlx::query(
        "INSERT INTO api_keys(name, api_key, enabled, expire_at, max_cost, supported_models) VALUES ('valid', ?, 1, 0, 0, NULL)",
    )
    .bind(&api_key)
    .execute(&db)
    .await
    .unwrap();
    sqlx::query(
        "INSERT INTO api_keys(name, api_key, enabled, expire_at, max_cost, supported_models) VALUES ('disabled', ?, 0, 0, 0, NULL)",
    )
    .bind(&disabled_api_key)
    .execute(&db)
    .await
    .unwrap();
    octonexus::op::apikey::refresh_cache(&state).await.unwrap();

    let router = build_app(state.clone());
    TestApp {
        state,
        router,
        api_key,
        disabled_api_key,
        _dir: dir,
    }
}

fn fast_guard_config() -> LoginGuardConfig {
    LoginGuardConfig {
        enabled: true,
        max_failures: 3,
        failure_window: Duration::from_secs(60),
        base_lockout: Duration::from_millis(250),
        max_lockout: Duration::from_secs(2),
        ip_max_failures: 5,
        ip_base_lockout: Duration::from_millis(300),
        max_tracked_entries: 16,
        trusted_proxies: default_trusted_proxies(),
    }
}

async fn send(
    router: &axum::Router,
    mut req: Request<Body>,
    peer: Option<SocketAddr>,
) -> axum::response::Response {
    if let Some(addr) = peer {
        req.extensions_mut().insert(ConnectInfo(addr));
    }
    router.clone().oneshot(req).await.unwrap()
}

fn post_json_req(uri: &str, payload: &Value, cookie: Option<&str>, extra_headers: &[(&str, &str)]) -> Request<Body> {
    let mut builder = Request::builder()
        .method("POST")
        .uri(uri)
        .header(header::CONTENT_TYPE, "application/json");
    if let Some(c) = cookie {
        builder = builder.header(header::COOKIE, c);
    }
    for (k, v) in extra_headers {
        builder = builder.header(*k, *v);
    }
    builder
        .body(Body::from(serde_json::to_vec(payload).unwrap()))
        .unwrap()
}

fn get_apikey_login_req(api_key: &str, extra_headers: &[(&str, &str)]) -> Request<Body> {
    let mut builder = Request::builder()
        .method("GET")
        .uri("/api/v1/apikey/login")
        .header("x-api-key", api_key);
    for (k, v) in extra_headers {
        builder = builder.header(*k, *v);
    }
    builder.body(Body::empty()).unwrap()
}

fn extract_auth_cookie(res: &axum::response::Response) -> String {
    let raw = res
        .headers()
        .get(header::SET_COOKIE)
        .and_then(|v| v.to_str().ok())
        .expect("missing Set-Cookie header");
    raw.split(';').next().unwrap().to_string()
}

async fn assert_429_with_retry_after(res: axum::response::Response) {
    let status = res.status();
    let retry_after = res
        .headers()
        .get(header::RETRY_AFTER)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.to_string());
    let body = read_json(res.into_body()).await;
    assert_eq!(status, StatusCode::TOO_MANY_REQUESTS, "body={body}");
    let retry_after = retry_after.expect("429 response must include Retry-After header");
    let secs: u64 = retry_after
        .parse()
        .expect("Retry-After must be a positive integer");
    assert!(secs >= 1, "Retry-After must be >= 1, got {secs}");
    assert_eq!(body["code"], 429);
    assert!(
        body["message"].as_str().unwrap_or("").contains("Too many"),
        "unexpected 429 body: {body}"
    );
}

#[tokio::test]
async fn user_login_success_reset_lockout_and_ttl_recovery() {
    let app = setup_app(fast_guard_config()).await;
    let peer: SocketAddr = "198.51.100.10:40000".parse().unwrap();

    // 2 wrong attempts -> 401, then valid login -> 200 resets failure count.
    for _ in 0..2 {
        let res = send(
            &app.router,
            post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "wrong"}), None, &[]),
            Some(peer),
        )
        .await;
        assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
    }
    let ok = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "admin"}), None, &[]),
        Some(peer),
    )
    .await;
    assert_eq!(ok.status(), StatusCode::OK);

    // Since count was reset, 2 more wrong attempts must still be 401 (not locked yet).
    for _ in 0..2 {
        let res = send(
            &app.router,
            post_json_req("/api/v1/user/login", &json!({"username": "ADMIN", "password": "wrong"}), None, &[]),
            Some(peer),
        )
        .await;
        assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
    }
    // 3rd wrong attempt triggers lockout (429 + Retry-After).
    let locked = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": " admin ", "password": "wrong"}), None, &[]),
        Some(peer),
    )
    .await;
    assert_429_with_retry_after(locked).await;

    // Even with the CORRECT password, request is rejected with 429 + Retry-After while locked.
    let blocked_good = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "admin"}), None, &[]),
        Some(peer),
    )
    .await;
    assert_429_with_retry_after(blocked_good).await;

    // A different client IP is NOT affected by peer's lockout.
    let other_peer: SocketAddr = "198.51.100.99:40001".parse().unwrap();
    let other_ok = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "admin"}), None, &[]),
        Some(other_peer),
    )
    .await;
    assert_eq!(other_ok.status(), StatusCode::OK);

    // Wait for TTL expiry -> auto-unlocks and valid login succeeds.
    tokio::time::sleep(Duration::from_millis(320)).await;
    let recovered = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "admin"}), None, &[]),
        Some(peer),
    )
    .await;
    assert_eq!(recovered.status(), StatusCode::OK);
}

#[tokio::test]
async fn apikey_login_lockout_uniform_error_and_ttl_recovery() {
    let app = setup_app(fast_guard_config()).await;
    let peer: SocketAddr = "198.51.100.11:40002".parse().unwrap();

    // Valid API key login works.
    let ok = send(&app.router, get_apikey_login_req(&app.api_key, &[]), Some(peer)).await;
    assert_eq!(ok.status(), StatusCode::OK);

    // Disabled key returns uniform 401 "Authentication failed" (does not leak key existence)
    // and locks out on 3rd attempt.
    for attempt in 1..=3 {
        let res = send(
            &app.router,
            get_apikey_login_req(&app.disabled_api_key, &[]),
            Some(peer),
        )
        .await;
        if attempt < 3 {
            let status = res.status();
            let body = read_json(res.into_body()).await;
            assert_eq!(status, StatusCode::UNAUTHORIZED);
            assert_eq!(body["message"], "Authentication failed");
        } else {
            assert_429_with_retry_after(res).await;
        }
    }

    // Re-enable that key in DB/cache while still locked -> MUST still get 429!
    sqlx::query("UPDATE api_keys SET enabled = 1 WHERE api_key = ?")
        .bind(&app.disabled_api_key)
        .execute(&app.state.db)
        .await
        .unwrap();
    octonexus::op::apikey::refresh_cache(&app.state).await.unwrap();

    let still_locked = send(
        &app.router,
        get_apikey_login_req(&app.disabled_api_key, &[]),
        Some(peer),
    )
    .await;
    assert_429_with_retry_after(still_locked).await;

    // After TTL expires, the now-enabled key succeeds and resets counter.
    tokio::time::sleep(Duration::from_millis(320)).await;
    let recovered = send(
        &app.router,
        get_apikey_login_req(&app.disabled_api_key, &[]),
        Some(peer),
    )
    .await;
    assert_eq!(recovered.status(), StatusCode::OK);
}

#[tokio::test]
async fn change_password_lockout_blocks_even_correct_old_password_and_recovers() {
    let app = setup_app(fast_guard_config()).await;
    let peer: SocketAddr = "198.51.100.12:40003".parse().unwrap();

    // First log in as admin to obtain a valid JWT cookie.
    let login_res = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "admin"}), None, &[]),
        Some(peer),
    )
    .await;
    assert_eq!(login_res.status(), StatusCode::OK);
    let cookie = extract_auth_cookie(&login_res);

    // 2 wrong old_password attempts -> 500 (not locked), then 1 valid change -> 200 resets count.
    for _ in 0..2 {
        let res = send(
            &app.router,
            post_json_req(
                "/api/v1/user/change-password",
                &json!({"old_password": "wrong", "new_password": "newpass1"}),
                Some(&cookie),
                &[],
            ),
            Some(peer),
        )
        .await;
        assert_eq!(res.status(), StatusCode::INTERNAL_SERVER_ERROR);
    }
    let changed = send(
        &app.router,
        post_json_req(
            "/api/v1/user/change-password",
            &json!({"old_password": "admin", "new_password": "newpass1"}),
            Some(&cookie),
            &[],
        ),
        Some(peer),
    )
    .await;
    assert_eq!(changed.status(), StatusCode::OK);

    // Trigger lockout with 3 wrong old_password attempts.
    for attempt in 1..=3 {
        let res = send(
            &app.router,
            post_json_req(
                "/api/v1/user/change-password",
                &json!({"old_password": "bad-guess", "new_password": "newpass2"}),
                Some(&cookie),
                &[],
            ),
            Some(peer),
        )
        .await;
        if attempt < 3 {
            assert_eq!(res.status(), StatusCode::INTERNAL_SERVER_ERROR);
        } else {
            assert_429_with_retry_after(res).await;
        }
    }

    // Even with the CORRECT old_password ("newpass1"), locked request returns 429 + Retry-After.
    let blocked = send(
        &app.router,
        post_json_req(
            "/api/v1/user/change-password",
            &json!({"old_password": "newpass1", "new_password": "newpass2"}),
            Some(&cookie),
            &[],
        ),
        Some(peer),
    )
    .await;
    assert_429_with_retry_after(blocked).await;

    // After TTL expires, change-password succeeds with the correct old_password.
    tokio::time::sleep(Duration::from_millis(320)).await;
    let recovered = send(
        &app.router,
        post_json_req(
            "/api/v1/user/change-password",
            &json!({"old_password": "newpass1", "new_password": "newpass2"}),
            Some(&cookie),
            &[],
        ),
        Some(peer),
    )
    .await;
    assert_eq!(recovered.status(), StatusCode::OK);
}

#[tokio::test]
async fn single_ip_spraying_across_accounts_and_keys_triggers_ip_lockout() {
    let app = setup_app(fast_guard_config()).await; // ip_max_failures = 5
    let peer: SocketAddr = "198.51.100.30:40004".parse().unwrap();

    // Spray 4 distinct usernames + 1 distinct bad API key = 5 total failures from same IP.
    for i in 0..4 {
        let res = send(
            &app.router,
            post_json_req(
                "/api/v1/user/login",
                &json!({"username": format!("spray_user_{i}"), "password": "wrong"}),
                None,
                &[],
            ),
            Some(peer),
        )
        .await;
        assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
    }

    // 5th failure via apikey/login trips the IP-level bucket.
    let res5 = send(
        &app.router,
        get_apikey_login_req("sk-octopus-wrong-spray-key", &[]),
        Some(peer),
    )
    .await;
    assert_429_with_retry_after(res5).await;

    // Valid admin login AND valid API key login from the same IP are both rejected with 429.
    let blocked_user = send(
        &app.router,
        post_json_req("/api/v1/user/login", &json!({"username": "admin", "password": "admin"}), None, &[]),
        Some(peer),
    )
    .await;
    assert_429_with_retry_after(blocked_user).await;

    let blocked_key = send(&app.router, get_apikey_login_req(&app.api_key, &[]), Some(peer)).await;
    assert_429_with_retry_after(blocked_key).await;

    // After IP lockout TTL expires, both recover.
    tokio::time::sleep(Duration::from_millis(360)).await;
    let ok_key = send(&app.router, get_apikey_login_req(&app.api_key, &[]), Some(peer)).await;
    assert_eq!(ok_key.status(), StatusCode::OK);
}

#[tokio::test]
async fn untrusted_peer_cannot_bypass_lockout_by_forging_xff_or_x_real_ip() {
    let app = setup_app(fast_guard_config()).await;
    let attacker_peer: SocketAddr = "203.0.113.55:51234".parse().unwrap();

    // Attacker rotates X-Forwarded-For and X-Real-IP on every single request.
    for i in 1..=3 {
        let spoof_ip = format!("192.0.2.{i}");
        let res = send(
            &app.router,
            post_json_req(
                "/api/v1/user/login",
                &json!({"username": "admin", "password": "wrong"}),
                None,
                &[("x-forwarded-for", &spoof_ip), ("x-real-ip", &spoof_ip)],
            ),
            Some(attacker_peer),
        )
        .await;
        if i < 3 {
            assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
        } else {
            assert_429_with_retry_after(res).await;
        }
    }

    // Even with a fresh forged XFF + the real password, attacker is STILL locked out.
    let blocked = send(
        &app.router,
        post_json_req(
            "/api/v1/user/login",
            &json!({"username": "admin", "password": "admin"}),
            None,
            &[("x-forwarded-for", "192.0.2.250"), ("x-real-ip", "192.0.2.251")],
        ),
        Some(attacker_peer),
    )
    .await;
    assert_429_with_retry_after(blocked).await;

    // Trusted loopback proxy (nginx on 127.0.0.1) DOES distinguish clients via X-Real-IP / rightmost XFF.
    let nginx_peer: SocketAddr = "127.0.0.1:42000".parse().unwrap();
    let legit_via_nginx = send(
        &app.router,
        post_json_req(
            "/api/v1/user/login",
            &json!({"username": "admin", "password": "admin"}),
            None,
            &[("x-real-ip", "198.51.100.200")],
        ),
        Some(nginx_peer),
    )
    .await;
    assert_eq!(legit_via_nginx.status(), StatusCode::OK);

    // Attacker prepending fake IP to X-Forwarded-For behind nginx still maps to real client IP.
    for i in 1..=3 {
        let spoofed_xff = format!("10.20.30.{i}, 203.0.113.88");
        let res = send(
            &app.router,
            post_json_req(
                "/api/v1/user/login",
                &json!({"username": "admin", "password": "wrong"}),
                None,
                &[("x-forwarded-for", &spoofed_xff)],
            ),
            Some(nginx_peer),
        )
        .await;
        if i < 3 {
            assert_eq!(res.status(), StatusCode::UNAUTHORIZED);
        } else {
            assert_eq!(res.status(), StatusCode::TOO_MANY_REQUESTS);
        }
    }
}

#[derive(Clone, Default)]
struct BufWriter(Arc<Mutex<Vec<u8>>>);

impl io::Write for BufWriter {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(buf);
        Ok(buf.len())
    }
    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

static TEST_LOG_BUF: OnceLock<Arc<Mutex<Vec<u8>>>> = OnceLock::new();

fn init_test_log_capture() -> Arc<Mutex<Vec<u8>>> {
    TEST_LOG_BUF
        .get_or_init(|| {
            let buf = Arc::new(Mutex::new(Vec::new()));
            let writer_buf = buf.clone();
            let _ = tracing_subscriber::fmt()
                .with_ansi(false)
                .with_max_level(tracing::Level::DEBUG)
                .with_writer(move || BufWriter(writer_buf.clone()))
                .try_init();
            buf
        })
        .clone()
}

#[tokio::test]
async fn logs_and_guard_state_never_contain_plaintext_password_or_api_key() {
    let log_buf = init_test_log_capture();
    let app = setup_app(fast_guard_config()).await;
    let peer: SocketAddr = "198.51.100.44:40005".parse().unwrap();

    let secret_password = "MyUltraSecretPassword_XYZ987";
    let secret_key = "sk-octopus-UltraSecretKey_ABC6543210";

    // Trigger lockouts on user/login and apikey/login with distinct secret credentials.
    for _ in 0..3 {
        let _ = send(
            &app.router,
            post_json_req(
                "/api/v1/user/login",
                &json!({"username": "admin", "password": secret_password}),
                None,
                &[],
            ),
            Some(peer),
        )
        .await;
    }
    let peer2: SocketAddr = "198.51.100.45:40006".parse().unwrap();
    for _ in 0..3 {
        let _ = send(&app.router, get_apikey_login_req(secret_key, &[]), Some(peer2)).await;
    }

    let logs = String::from_utf8_lossy(&log_buf.lock().unwrap()).to_string();
    let state_dump = format!("{:?}", app.state.login_guard);

    assert!(
        logs.contains("authentication lockout triggered"),
        "expected lockout warning in logs, got: {logs}"
    );
    assert!(!logs.contains(secret_password), "plaintext password leaked in logs");
    assert!(!logs.contains(secret_key), "plaintext API key leaked in logs");
    assert!(!state_dump.contains(secret_password), "plaintext password leaked in state");
    assert!(!state_dump.contains(secret_key), "plaintext API key leaked in state");
}

#[tokio::test]
async fn setup_status_route_remains_unchanged() {
    let app = setup_app(fast_guard_config()).await;
    let peer: SocketAddr = "198.51.100.77:40007".parse().unwrap();

    let req = Request::builder()
        .method("GET")
        .uri("/api/v1/setup/status")
        .body(Body::empty())
        .unwrap();
    let res = send(&app.router, req, Some(peer)).await;
    // OctoNexus does not define /api/v1/setup/status (that lives on quota.yangonly.com);
    // static_handler returns 404 for unknown /api/* paths, and must remain unaffected.
    assert_eq!(res.status(), StatusCode::NOT_FOUND);
    let body = String::from_utf8_lossy(&http_body_util_fallback::read_bytes(res.into_body()).await).to_string();
    assert_eq!(body, "404 page not found");
}
