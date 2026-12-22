//! Site synchronization subsystem (mirrors `internal/sitesync/`):
//! platform login/token/group/model fetch, account snapshot persistence,
//! channel projection (+ regex auto-grouping), check-in and batch sync.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::time::Duration;

use chrono::Utc;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::db::models::*;
use crate::op::site;
use crate::state::AppState;

const HTTP_TIMEOUT_SECS: u64 = 30;
const SITE_USER_AGENT: &str = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36";

#[derive(Debug, Clone, Default, Serialize)]
pub struct SiteSyncGroupResult {
    pub group_key: String,
    pub group_name: String,
    pub has_key: bool,
    pub status: String,
    pub authoritative: bool,
    pub model_count: i32,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub message: String,
    pub projection_suspended: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub projection_suspend_reason: String,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct SiteSyncResult {
    pub account_id: i32,
    pub site_id: i32,
    pub status: String,
    pub channel_count: i32,
    pub group_count: i32,
    pub token_count: i32,
    pub model_count: i32,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub managed_channels: Vec<i32>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub models: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub group_results: Vec<SiteSyncGroupResult>,
    pub message: String,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct SiteCheckinResult {
    pub account_id: i32,
    pub site_id: i32,
    pub status: String,
    pub message: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub reward: String,
}

#[derive(Debug, Clone)]
struct SiteTokenCandidate {
    name: String,
    token: String,
    group_key: String,
    group_name: String,
    enabled: bool,
    source: String,
    is_default: bool,
}

#[derive(Debug, Clone)]
struct SiteGroupCandidate {
    group_key: String,
    name: String,
    raw_payload: String,
}

struct SyncSnapshot {
    access_token: String,
    groups: Vec<SiteGroupCandidate>,
    tokens: Vec<SiteTokenCandidate>,
    models: Vec<SiteModel>,
    group_results: Vec<SiteSyncGroupResult>,
    status: String,
    balance: f64,
    balance_used: f64,
    today_income: f64,
    message: String,
}

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

fn site_proxy_url(site: &Site, account: Option<&SiteAccount>) -> Option<String> {
    if let Some(acc) = account {
        if let Some(p) = &acc.account_proxy {
            let t = p.trim();
            if !t.is_empty() {
                return Some(t.to_string());
            }
        }
    }
    if let Some(p) = &site.site_proxy {
        let t = p.trim();
        if !t.is_empty() {
            return Some(t.to_string());
        }
    }
    None
}

async fn site_http_client(state: &AppState, site: &Site, account: Option<&SiteAccount>) -> Result<reqwest::Client, String> {
    if let Some(proxy_url) = site_proxy_url(site, account) {
        return state.rhttp.exclusive(&proxy_url);
    }
    if site.proxy || site.use_system_proxy {
        let sys = state
            .setting_get_string(crate::settings::KEY_PROXY_URL)
            .unwrap_or_default();
        if !sys.trim().is_empty() {
            return state.rhttp.system(&sys);
        }
    }
    state.rhttp.direct()
}

fn build_site_url(base: &str, path: &str) -> String {
    if path.starts_with("http://") || path.starts_with("https://") {
        return path.to_string();
    }
    let base = base.trim_end_matches('/');
    if path.starts_with('/') {
        format!("{base}{path}")
    } else {
        format!("{base}/{path}")
    }
}

async fn request_json(
    state: &AppState,
    site: &Site,
    method: reqwest::Method,
    url: &str,
    body: Option<&Value>,
    headers: &HashMap<String, String>,
    account: Option<&SiteAccount>,
) -> Result<Value, String> {
    let client = site_http_client(state, site, account).await?;
    let mut req = client
        .request(method, url)
        .timeout(Duration::from_secs(HTTP_TIMEOUT_SECS))
        .header(reqwest::header::USER_AGENT, SITE_USER_AGENT)
        .header(reqwest::header::ACCEPT, "application/json, text/plain, */*")
        .header(reqwest::header::ACCEPT_LANGUAGE, "zh-CN,zh;q=0.9,en;q=0.8");
    for h in &site.custom_header {
        let key = h.header_key.trim();
        if key.is_empty() || h.header_value.contains("{client_header:") {
            continue;
        }
        req = req.header(key, h.header_value.trim());
    }
    for (k, v) in headers {
        if !k.trim().is_empty() && !v.trim().is_empty() {
            req = req.header(k.trim(), v.trim());
        }
    }
    if let Some(b) = body {
        req = req
            .header(reqwest::header::CONTENT_TYPE, "application/json")
            .body(serde_json::to_vec(b).map_err(|e| e.to_string())?);
    }
    let resp = req.send().await.map_err(|e| sanitize_site_error(&e.to_string(), &[]))?;
    let status = resp.status();
    let text = resp.text().await.unwrap_or_default();
    if !status.is_success() {
        let message = serde_json::from_str::<Value>(&text)
            .ok()
            .and_then(|v| {
                v.get("message")
                    .or_else(|| v.get("error"))
                    .and_then(|m| m.as_str())
                    .map(|s| s.to_string())
            })
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| {
                let snippet: String = text.chars().take(200).collect();
                if snippet.trim().is_empty() {
                    format!("HTTP {}", status.as_u16())
                } else {
                    format!("HTTP {}: {}", status.as_u16(), snippet.trim())
                }
            });
        return Err(format!("HTTP {}: {}", status.as_u16(), message));
    }
    if text.trim().is_empty() {
        return Ok(json!({}));
    }
    serde_json::from_str::<Value>(&text).map_err(|e| format!("decode site response: {e}"))
}

fn sanitize_site_error(message: &str, secrets: &[&str]) -> String {
    let mut out = message.to_string();
    for s in secrets {
        if !s.is_empty() {
            out = out.replace(s, "[REDACTED]");
        }
    }
    let cleaned: String = out
        .chars()
        .filter(|c| !c.is_control())
        .take(500)
        .collect();
    cleaned
}

fn json_string(v: Option<&Value>) -> String {
    match v {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Number(n)) => n.to_string(),
        Some(Value::Bool(b)) => b.to_string(),
        _ => String::new(),
    }
}

fn json_bool(v: Option<&Value>) -> bool {
    match v {
        Some(Value::Bool(b)) => *b,
        Some(Value::Number(n)) => n.as_i64().map(|x| x != 0).unwrap_or(false),
        Some(Value::String(s)) => matches!(s.trim().to_ascii_lowercase().as_str(), "true" | "1" | "enabled"),
        _ => false,
    }
}

fn first_non_empty(values: &[String]) -> String {
    for v in values {
        let t = v.trim();
        if !t.is_empty() {
            return t.to_string();
        }
    }
    String::new()
}

fn response_message(payload: &Value) -> String {
    for key in ["message", "msg", "error"] {
        if let Some(s) = payload.get(key).and_then(|v| v.as_str()) {
            if !s.trim().is_empty() {
                return s.trim().to_string();
            }
        }
    }
    String::new()
}

fn response_data_string(payload: &Value) -> String {
    match payload.get("data") {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Object(map)) => first_non_empty(&[
            json_string(map.get("token")),
            json_string(map.get("access_token")),
            json_string(map.get("accessToken")),
        ]),
        _ => String::new(),
    }
}

fn parse_token_items(payload: &Value) -> Vec<Value> {
    let candidates: Vec<Option<&Value>> = vec![
        payload.get("data"),
        payload.get("items"),
        payload.get("tokens"),
        payload.get("results"),
    ];
    for c in candidates.into_iter().flatten() {
        if let Some(arr) = c.as_array() {
            return arr.clone();
        }
        if let Some(obj) = c.as_object() {
            for key in ["items", "data", "tokens", "results", "records", "rows"] {
                if let Some(arr) = obj.get(key).and_then(|v| v.as_array()) {
                    return arr.clone();
                }
            }
        }
    }
    if let Some(arr) = payload.as_array() {
        return arr.clone();
    }
    Vec::new()
}

fn parse_enabled_flag(v: Option<&Value>) -> bool {
    match v {
        None => true,
        Some(Value::Number(n)) => n.as_i64().map(|x| x != 0 && x != 2).unwrap_or(true),
        Some(Value::String(s)) => {
            let t = s.trim().to_ascii_lowercase();
            !(t == "disabled" || t == "false" || t == "0" || t == "inactive")
        }
        Some(Value::Bool(b)) => *b,
        _ => true,
    }
}

fn normalize_model_names(names: Vec<String>) -> Vec<String> {
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    for n in names {
        let trimmed = n.trim().trim_start_matches("models/").trim().to_string();
        if trimmed.is_empty() || !seen.insert(trimmed.clone()) {
            continue;
        }
        out.push(trimmed);
    }
    out.sort();
    out
}

// ---------------------------------------------------------------------------
// Management platform (new-api family) flows
// ---------------------------------------------------------------------------

async fn managed_request(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    method: reqwest::Method,
    path: &str,
    body: Option<&Value>,
    access_token: &str,
) -> Result<Value, String> {
    let url = build_site_url(&site_rec.base_url, path);
    let token = access_token.trim();
    let mut headers: HashMap<String, String> = HashMap::new();
    if let Some(user_id) = account.platform_user_id.filter(|id| *id > 0) {
        headers.insert("New-Api-User".into(), user_id.to_string());
    }
    let looks_cookie = token.contains(';') || (token.contains('=') && !token.contains(' '));
    let attempts: Vec<HashMap<String, String>> = if token.is_empty() {
        vec![headers.clone()]
    } else if looks_cookie {
        let mut h = headers.clone();
        h.insert("Cookie".into(), token.to_string());
        let mut h2 = headers.clone();
        h2.insert("Authorization".into(), ensure_bearer(token));
        vec![h, h2]
    } else {
        let mut h = headers.clone();
        h.insert("Authorization".into(), ensure_bearer(token));
        vec![h]
    };
    let mut first_err: Option<String> = None;
    for hdrs in attempts {
        match request_json(state, site_rec, method.clone(), &url, body, &hdrs, Some(account)).await {
            Ok(v) => return Ok(v),
            Err(e) => {
                let lower = e.to_ascii_lowercase();
                let retryable_auth = lower.contains("http 400") || lower.contains("http 401") || lower.contains("http 403");
                let needs_user_id = lower.contains("new-api-user")
                    || lower.contains("missing user id")
                    || lower.contains("requires user id")
                    || lower.contains("invalid user id")
                    || lower.contains("wrong user id")
                    || lower.contains("未提供");
                if site_rec.platform == "new-api" && needs_user_id && account.platform_user_id.is_none() {
                    // Try discovering user id from /api/user/self.
                    if let Ok(self_payload) = request_json(state, site_rec, reqwest::Method::GET, &build_site_url(&site_rec.base_url, "/api/user/self"), None, &hdrs, Some(account)).await {
                        if let Some(uid) = extract_user_id(&self_payload) {
                            let mut h3 = headers.clone();
                            h3.insert("New-Api-User".into(), uid.to_string());
                            if token_looks_cookie(token) {
                                h3.insert("Cookie".into(), token.to_string());
                            } else {
                                h3.insert("Authorization".into(), ensure_bearer(token));
                            }
                            let _ = persist_platform_user_id(state, account.id, uid).await;
                            if let Ok(v) = request_json(state, site_rec, method.clone(), &url, body, &h3, Some(account)).await {
                                return Ok(v);
                            }
                        }
                    }
                }
                if first_err.is_none() {
                    first_err = Some(e);
                }
                if !retryable_auth {
                    return Err(first_err.unwrap_or_default());
                }
            }
        }
    }
    Err(first_err.unwrap_or_else(|| "site request failed".into()))
}

fn token_looks_cookie(token: &str) -> bool {
    let trimmed = token.trim();
    if trimmed.is_empty() || trimmed.to_ascii_lowercase().starts_with("bearer ") {
        return false;
    }
    trimmed.contains(';') || (trimmed.contains('=') && !trimmed.contains(' '))
}

fn ensure_bearer(token: &str) -> String {
    let trimmed = token.trim();
    if trimmed.to_ascii_lowercase().starts_with("bearer ") {
        trimmed.to_string()
    } else {
        format!("Bearer {trimmed}")
    }
}

fn extract_user_id(payload: &Value) -> Option<i64> {
    for path in [
        "/data/id",
        "/data/user_id",
        "/data/userId",
        "/id",
        "/user_id",
        "/data",
    ] {
        if let Some(v) = payload.pointer(path) {
            if let Some(n) = v.as_i64() {
                if n > 0 {
                    return Some(n);
                }
            }
            if let Some(s) = v.as_str() {
                if let Ok(n) = s.trim().parse::<i64>() {
                    if n > 0 {
                        return Some(n);
                    }
                }
            }
        }
    }
    if let Some(obj) = payload.get("data").and_then(|d| d.as_object()) {
        for key in ["id", "user_id", "userId", "uid"] {
            if let Some(n) = obj.get(key).and_then(|v| v.as_i64()) {
                if n > 0 {
                    return Some(n);
                }
            }
        }
    }
    None
}

async fn persist_platform_user_id(state: &AppState, account_id: i32, user_id: i64) -> Result<(), String> {
    sqlx::query("UPDATE site_accounts SET platform_user_id = ? WHERE id = ?")
        .bind(user_id as i32)
        .bind(account_id)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

/// Reload `platform_user_id` persisted by login/discovery so subsequent
/// management requests in the same sync carry the `New-Api-User` header
/// immediately (mirrors Go's `rememberManagedPlatformUserID`).
async fn refresh_managed_account_uid(
    pool: &sqlx::SqlitePool,
    account: &SiteAccount,
) -> SiteAccount {
    let mut refreshed = account.clone();
    if refreshed.platform_user_id.is_none() {
        if let Ok(uid) = sqlx::query_scalar::<_, Option<i32>>(
            "SELECT platform_user_id FROM site_accounts WHERE id = ?",
        )
        .bind(account.id)
        .fetch_one(pool)
        .await
        {
            refreshed.platform_user_id = uid.filter(|v| *v > 0);
        }
    }
    refreshed
}

async fn resolve_managed_access_token(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
) -> Result<String, String> {
    if account.credential_type == "access_token" {
        let token = account.access_token.trim().to_string();
        if token.is_empty() {
            return Err("access token is required".into());
        }
        return Ok(token);
    }
    if account.credential_type != "username_password" {
        return Err(format!(
            "managed access token is not available for credential type {}",
            account.credential_type
        ));
    }
    let url = build_site_url(&site_rec.base_url, "/api/user/login");
    let body = json!({"username": account.username, "password": account.password});
    let payload = request_json(state, site_rec, reqwest::Method::POST, &url, Some(&body), &HashMap::new(), Some(account)).await?;
    if !json_bool(payload.get("success")) {
        let msg = first_non_empty(&[response_message(&payload), "login failed".into()]);
        return Err(format!("site login failed: {msg}"));
    }
    if user_id_placeholder(&payload) {
        // no-op
    }
    let token = response_data_string(&payload);
    let token = if token.is_empty() {
        first_non_empty(&[
            response_data_string(&payload),
            json_string(payload.get("token")),
            json_string(payload.get("access_token")),
        ])
    } else {
        token
    };
    if token.is_empty() {
        return Err("site login response did not contain a token".into());
    }
    // Capture numeric user id from login response when present.
    if let Some(uid) = extract_user_id(&payload) {
        let _ = persist_platform_user_id(state, account.id, uid).await;
    }
    Ok(token)
}

fn user_id_placeholder(_payload: &Value) -> bool {
    false
}

async fn fetch_management_tokens(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    access_token: &str,
) -> Result<Vec<SiteTokenCandidate>, String> {
    let payload = managed_request(
        state,
        site_rec,
        account,
        reqwest::Method::GET,
        "/api/token/?p=0&size=100",
        None,
        access_token,
    )
    .await?;
    let items = parse_token_items(&payload);
    let mut tokens = Vec::new();
    for (index, item) in items.iter().enumerate() {
        let token_value = json_string(item.get("key")).trim().to_string();
        if token_value.is_empty() {
            continue;
        }
        let group_key = site::normalize_group_key(&first_non_empty(&[
            json_string(item.get("group")),
            json_string(item.get("token_group")),
            json_string(item.get("group_name")),
        ]));
        let group_name = site::normalize_group_name(
            &group_key,
            &first_non_empty(&[
                json_string(item.get("group_name")),
                json_string(item.get("group")),
                json_string(item.get("token_group")),
            ]),
        );
        let name = first_non_empty(&[
            json_string(item.get("name")),
            format!("token-{}", index + 1),
        ]);
        tokens.push(SiteTokenCandidate {
            name,
            token: token_value,
            group_key,
            group_name,
            enabled: parse_enabled_flag(item.get("status")),
            source: "sync".into(),
            is_default: index == 0,
        });
    }
    Ok(tokens)
}

async fn fetch_management_groups(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    access_token: &str,
) -> Vec<SiteGroupCandidate> {
    let mut seen: BTreeMap<String, SiteGroupCandidate> = BTreeMap::new();
    for endpoint in ["/api/user/self/groups", "/api/user_group_map"] {
        let Ok(payload) = managed_request(state, site_rec, account, reqwest::Method::GET, endpoint, None, access_token).await else {
            continue;
        };
        let groups = parse_group_items(&payload);
        for (key, name) in groups {
            let key = site::normalize_group_key(&key);
            let name = site::normalize_group_name(&key, &name);
            seen.entry(key.clone()).or_insert(SiteGroupCandidate {
                group_key: key,
                name,
                raw_payload: serde_json::to_string(&payload).unwrap_or_default(),
            });
        }
    }
    if seen.is_empty() {
        return vec![SiteGroupCandidate {
            group_key: "default".into(),
            name: "default".into(),
            raw_payload: String::new(),
        }];
    }
    seen.into_values().collect()
}

fn parse_group_items(payload: &Value) -> Vec<(String, String)> {
    fn visit(v: &Value, out: &mut Vec<(String, String)>) {
        match v {
            Value::Object(map) => {
                let has_group_fields = map.contains_key("group")
                    || map.contains_key("key")
                    || map.contains_key("group_key")
                    || map.contains_key("name");
                if has_group_fields {
                    let key = first_non_empty(&[
                        json_string(map.get("group_key")),
                        json_string(map.get("key")),
                        json_string(map.get("group")),
                        json_string(map.get("name")),
                    ]);
                    let name = first_non_empty(&[
                        json_string(map.get("name")),
                        json_string(map.get("group_name")),
                        key.clone(),
                    ]);
                    if !key.is_empty() {
                        out.push((key, name));
                        return;
                    }
                }
                for (k, val) in map {
                    if matches!(k.as_str(), "data" | "message" | "success" | "object") {
                        continue;
                    }
                    if let Some(inner) = val.as_object() {
                        let name = first_non_empty(&[
                            json_string(inner.get("name")),
                            json_string(inner.get("group_name")),
                            k.clone(),
                        ]);
                        out.push((k.clone(), name));
                    }
                }
            }
            Value::Array(arr) => {
                for item in arr {
                    visit(item, out);
                }
            }
            _ => {}
        }
    }
    let mut out = Vec::new();
    if let Some(data) = payload.get("data") {
        visit(data, &mut out);
    } else {
        visit(payload, &mut out);
    }
    out
}

async fn fetch_models_for_token(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    token: &SiteTokenCandidate,
    access_token: &str,
) -> Result<Vec<String>, String> {
    if site_rec.platform == "sub2api" {
        return fetch_sub2api_models(state, site_rec, account, &token.token).await;
    }
    let token_value = site::normalize_sync_token_value_for_platform(&site_rec.platform, &token.token);
    let base = site_rec.base_url.trim_end_matches('/');
    let lower = base.to_ascii_lowercase();
    let base_v1 = if lower.ends_with("/v1") {
        base.to_string()
    } else {
        format!("{base}/v1")
    };
    let mut endpoints: Vec<String> = Vec::new();
    if lower.ends_with("/models") {
        endpoints.push(base.to_string());
    } else {
        endpoints.push(format!("{base_v1}/models"));
        endpoints.push(format!("{base}/api/models"));
        endpoints.push(format!("{base}/v1/models"));
    }
    // Some management platforms expose session models via /api/user/models.
    let mut headers = HashMap::new();
    headers.insert("Authorization".into(), ensure_bearer(&token_value));
    let mut first_err: Option<String> = None;
    for ep in &endpoints {
        match request_json(state, site_rec, reqwest::Method::GET, ep, None, &headers, Some(account)).await {
            Ok(payload) => {
                let names = collect_model_names(&payload);
                if !names.is_empty() {
                    return Ok(normalize_model_names(names));
                }
            }
            Err(e) => {
                if first_err.is_none() {
                    first_err = Some(e);
                }
            }
        }
    }
    // Fallback: session model list from management API.
    if !access_token.is_empty() {
        if let Ok(payload) = managed_request(state, site_rec, account, reqwest::Method::GET, "/api/user/models", None, access_token).await {
            let names = collect_model_names(&payload);
            if !names.is_empty() {
                return Ok(normalize_model_names(names));
            }
        }
    }
    if let Some(e) = first_err {
        if e.contains("HTTP 4") {
            return Err(e);
        }
    }
    Ok(Vec::new())
}

fn collect_model_names(payload: &Value) -> Vec<String> {
    let mut names = Vec::new();
    fn walk(v: &Value, out: &mut Vec<String>) {
        match v {
            Value::Array(arr) => {
                for item in arr {
                    walk(item, out);
                }
            }
            Value::Object(map) => {
                for key in ["data", "models", "items", "list", "records", "rows"] {
                    if let Some(child) = map.get(key) {
                        if child.is_array() || child.is_object() {
                            walk(child, out);
                            if !out.is_empty() {
                                return;
                            }
                        }
                    }
                }
                let name = first_non_empty(&[
                    json_string(map.get("id")),
                    json_string(map.get("name")),
                    json_string(map.get("model")),
                    json_string(map.get("model_name")),
                    json_string(map.get("modelName")),
                ]);
                if !name.is_empty() {
                    out.push(name);
                }
            }
            Value::String(s) if !s.trim().is_empty() => {
                out.push(s.trim().to_string());
            }
            _ => {}
        }
    }
    match payload.get("data") {
        Some(data) if data.is_array() || data.is_object() => walk(data, &mut names),
        _ => walk(payload, &mut names),
    }
    if names.is_empty() {
        walk(payload, &mut names);
    }
    names
}

async fn fetch_sub2api_models(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    token_value: &str,
) -> Result<Vec<String>, String> {
    if token_value.trim().is_empty() {
        return Err("sub2api api key is required for model discovery".into());
    }
    let base = site_rec.base_url.trim_end_matches('/');
    let lower = base.to_ascii_lowercase();
    let endpoints = if lower.ends_with("/models") {
        vec![base.to_string()]
    } else {
        vec![
            format!("{base}/v1/models"),
            format!("{base}/api/v1/models"),
            format!("{base}/models"),
        ]
    };
    let mut headers = HashMap::new();
    headers.insert("Authorization".into(), ensure_bearer(token_value));
    let mut first_err: Option<String> = None;
    for ep in &endpoints {
        match request_json(state, site_rec, reqwest::Method::GET, ep, None, &headers, Some(account)).await {
            Ok(payload) => {
                let data = match payload.get("code").and_then(|c| c.as_i64()) {
                    Some(code) if code != 0 => continue,
                    Some(_) => payload.get("data").cloned().unwrap_or(Value::Null),
                    None => payload,
                };
                let names = collect_model_names(&data);
                if !names.is_empty() {
                    return Ok(normalize_model_names(names));
                }
            }
            Err(e) => {
                if first_err.is_none() {
                    first_err = Some(e);
                }
            }
        }
    }
    if let Some(e) = first_err {
        return Err(e);
    }
    Ok(Vec::new())
}

async fn fetch_sub2api_tokens(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    access_token: &str,
) -> Result<Vec<SiteTokenCandidate>, String> {
    let mut headers = HashMap::new();
    headers.insert("Authorization".into(), ensure_bearer(access_token));
    let mut first_err: Option<String> = None;
    for ep in ["/api/v1/keys?page=1&page_size=100", "/api/v1/api-keys?page=1&page_size=100", "/api/v1/keys", "/api/v1/api-keys"] {
        let url = build_site_url(&site_rec.base_url, ep);
        match request_json(state, site_rec, reqwest::Method::GET, &url, None, &headers, Some(account)).await {
            Ok(payload) => {
                let data = payload.get("data").cloned().unwrap_or(payload.clone());
                let items: Vec<Value> = if let Some(arr) = data.as_array() {
                    arr.clone()
                } else if let Some(obj) = data.as_object() {
                    obj.get("items")
                        .or_else(|| obj.get("records"))
                        .or_else(|| obj.get("list"))
                        .and_then(|v| v.as_array())
                        .cloned()
                        .unwrap_or_default()
                } else {
                    Vec::new()
                };
                let mut tokens = Vec::new();
                for (index, item) in items.iter().enumerate() {
                    let token_value = first_non_empty(&[
                        json_string(item.get("key")),
                        json_string(item.get("api_key")),
                        json_string(item.get("token")),
                    ]);
                    if token_value.is_empty() {
                        continue;
                    }
                    let group = first_non_empty(&[
                        json_string(item.get("group")),
                        json_string(item.get("group_name")),
                    ]);
                    let group_key = if group.is_empty() {
                        "default".to_string()
                    } else {
                        site::normalize_group_key(&group)
                    };
                    tokens.push(SiteTokenCandidate {
                        name: first_non_empty(&[
                            json_string(item.get("name")),
                            format!("token-{}", index + 1),
                        ]),
                        token: token_value,
                        group_name: site::normalize_group_name(&group_key, &group),
                        group_key,
                        enabled: parse_enabled_flag(item.get("status").or_else(|| item.get("enabled"))),
                        source: "sync".into(),
                        is_default: index == 0,
                    });
                }
                if !tokens.is_empty() {
                    return Ok(tokens);
                }
            }
            Err(e) => {
                if first_err.is_none() {
                    first_err = Some(e);
                }
            }
        }
    }
    if let Some(e) = first_err {
        return Err(e);
    }
    Ok(Vec::new())
}

async fn sync_sub2api_account(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
) -> Result<SyncSnapshot, String> {
    if account.credential_type == "username_password" {
        return Err("sub2api does not support username/password login".into());
    }
    if account.credential_type == "api_key" {
        return sync_with_direct_token(state, site_rec, account, account.api_key.trim(), "manual").await;
    }
    let access_token = account.access_token.trim().strip_prefix("Bearer ").unwrap_or(account.access_token.trim()).to_string();
    if access_token.is_empty() {
        return Err("access token is required".into());
    }
    let mut tokens = fetch_sub2api_tokens(state, site_rec, account, &access_token).await?;
    if tokens.is_empty() && !account.api_key.trim().is_empty() {
        tokens.push(SiteTokenCandidate {
            name: "default".into(),
            token: account.api_key.trim().to_string(),
            group_key: "default".into(),
            group_name: "default".into(),
            enabled: true,
            source: "fallback".into(),
            is_default: true,
        });
    }
    if tokens.is_empty() {
        return Err("sub2api sync requires an API key; create a key on the site and sync again".into());
    }
    let groups = merge_groups(Vec::new(), &tokens);
    let mut models: Vec<SiteModel> = Vec::new();
    let mut group_results: Vec<SiteSyncGroupResult> = Vec::new();
    for token in pick_model_tokens_by_group(&tokens) {
        let group_key = site::normalize_group_key(&token.group_key);
        let group_name = site::normalize_group_name(&group_key, &token.group_name);
        match fetch_models_for_token(state, site_rec, account, &token, &access_token).await {
            Ok(names) if !names.is_empty() => {
                let count = names.len() as i32;
                for n in names {
                    models.push(SiteModel {
                        id: 0,
                        site_account_id: account.id,
                        group_key: group_key.clone(),
                        model_name: n,
                        source: "sync".into(),
                        route_type: site::infer_model_route_type(&group_key),
                        route_source: "sync_inferred".into(),
                        manual_override: false,
                        route_raw_payload: String::new(),
                        route_updated_at: None,
                        disabled: false,
                    });
                }
                // Fix route type per model name below.
                for m in models.iter_mut().filter(|m| m.group_key == group_key) {
                    m.route_type = site::infer_model_route_type(&m.model_name);
                }
                group_results.push(SiteSyncGroupResult {
                    group_key,
                    group_name,
                    has_key: true,
                    status: "synced".into(),
                    authoritative: true,
                    model_count: count,
                    message: format!("同步到 {count} 个模型"),
                    ..Default::default()
                });
            }
            Ok(_) => {
                group_results.push(SiteSyncGroupResult {
                    group_key,
                    group_name,
                    has_key: true,
                    status: "empty".into(),
                    authoritative: true,
                    model_count: 0,
                    message: "上游当前没有可用模型".into(),
                    ..Default::default()
                });
            }
            Err(e) => {
                group_results.push(SiteSyncGroupResult {
                    group_key,
                    group_name,
                    has_key: true,
                    status: "failed".into(),
                    authoritative: false,
                    model_count: 0,
                    message: sanitize_site_error(&e, &[&access_token]),
                    ..Default::default()
                });
            }
        }
    }
    let status = snapshot_status(&group_results);
    let message = snapshot_message(&group_results);
    Ok(SyncSnapshot {
        access_token,
        groups,
        tokens,
        models,
        group_results,
        status,
        balance: account.balance,
        balance_used: account.balance_used,
        today_income: account.today_income,
        message,
    })
}

async fn sync_with_direct_token(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
    token: &str,
    source: &str,
) -> Result<SyncSnapshot, String> {
    let token = token.trim();
    if token.is_empty() {
        return Err("direct token is required".into());
    }
    let candidate = SiteTokenCandidate {
        name: "default".into(),
        token: token.to_string(),
        group_key: "default".into(),
        group_name: "default".into(),
        enabled: true,
        source: source.into(),
        is_default: true,
    };
    let (models, status, message) = match fetch_models_for_token(state, site_rec, account, &candidate, account.access_token.trim()).await {
        Ok(names) if !names.is_empty() => {
            let count = names.len();
            let models: Vec<SiteModel> = names
                .into_iter()
                .map(|name| {
                    let route_type = site::infer_model_route_type(&name);
                    SiteModel {
                        id: 0,
                        site_account_id: account.id,
                        group_key: "default".into(),
                        model_name: name,
                        source: source.into(),
                        route_type,
                        route_source: "sync_inferred".into(),
                        manual_override: false,
                        route_raw_payload: String::new(),
                        route_updated_at: None,
                        disabled: false,
                    }
                })
                .collect();
            (models, "synced".to_string(), format!("同步到 {count} 个模型"))
        }
        Ok(_) => (
            Vec::new(),
            "empty".to_string(),
            "上游当前没有可用模型".to_string(),
        ),
        Err(e) => {
            // Still return a snapshot with failed group result so the account state records it.
            let models = Vec::new();
            let message = sanitize_site_error(&e, &[token]);
            let group_results = vec![SiteSyncGroupResult {
                group_key: "default".into(),
                group_name: "default".into(),
                has_key: true,
                status: "failed".into(),
                authoritative: false,
                model_count: 0,
                message: message.clone(),
                ..Default::default()
            }];
            return Ok(SyncSnapshot {
                access_token: account.access_token.trim().to_string(),
                groups: vec![SiteGroupCandidate {
                    group_key: "default".into(),
                    name: "default".into(),
                    raw_payload: String::new(),
                }],
                tokens: vec![candidate],
                models,
                group_results,
                status: "failed".into(),
                balance: account.balance,
                balance_used: account.balance_used,
                today_income: account.today_income,
                message,
            });
        }
    };
    let group_results = vec![SiteSyncGroupResult {
        group_key: "default".into(),
        group_name: "default".into(),
        has_key: true,
        status: status.clone(),
        authoritative: status != "failed",
        model_count: models.len() as i32,
        message: message.clone(),
        ..Default::default()
    }];
    Ok(SyncSnapshot {
        access_token: account.access_token.trim().to_string(),
        groups: vec![SiteGroupCandidate {
            group_key: "default".into(),
            name: "default".into(),
            raw_payload: String::new(),
        }],
        tokens: vec![candidate],
        models,
        group_results,
        status: status.clone(),
        balance: account.balance,
        balance_used: account.balance_used,
        today_income: account.today_income,
        message,
    })
}

async fn sync_management_account(
    state: &AppState,
    site_rec: &Site,
    account: &SiteAccount,
) -> Result<SyncSnapshot, String> {
    if account.credential_type == "api_key" {
        return sync_with_direct_token(state, site_rec, account, account.api_key.trim(), "manual").await;
    }
    let access_token = resolve_managed_access_token(state, site_rec, account).await?;
    let refreshed_account = refresh_managed_account_uid(&state.db, account).await;
    let account = &refreshed_account;
    let mut tokens = fetch_management_tokens(state, site_rec, account, &access_token).await?;
    if tokens.is_empty() && !account.api_key.trim().is_empty() {
        tokens.push(SiteTokenCandidate {
            name: "default".into(),
            token: account.api_key.trim().to_string(),
            group_key: "default".into(),
            group_name: "default".into(),
            enabled: true,
            source: "fallback".into(),
            is_default: true,
        });
    }
    if tokens.is_empty() {
        return Err("missing group key: default".into());
    }
    let groups = merge_groups(
        fetch_management_groups(state, site_rec, account, &access_token).await,
        &tokens,
    );

    let mut models: Vec<SiteModel> = Vec::new();
    let mut group_results: Vec<SiteSyncGroupResult> = Vec::new();
    let mut seen: HashSet<String> = HashSet::new();
    let model_tokens = pick_model_tokens_by_group(&tokens);
    for token in &model_tokens {
        let group_key = site::normalize_group_key(&token.group_key);
        let group_name = site::normalize_group_name(&group_key, &token.group_name);
        match fetch_models_for_token(state, site_rec, account, token, &access_token).await {
            Ok(names) if !names.is_empty() => {
                let count = names.len() as i32;
                for name in names {
                    let key = format!("{group_key}\u{0}{name}");
                    if !seen.insert(key) {
                        continue;
                    }
                    let route_type = site::infer_model_route_type(&name);
                    models.push(SiteModel {
                        id: 0,
                        site_account_id: account.id,
                        group_key: group_key.clone(),
                        model_name: name,
                        source: "sync".into(),
                        route_type,
                        route_source: "sync_inferred".into(),
                        manual_override: false,
                        route_raw_payload: String::new(),
                        route_updated_at: None,
                        disabled: false,
                    });
                }
                group_results.push(SiteSyncGroupResult {
                    group_key,
                    group_name,
                    has_key: true,
                    status: "synced".into(),
                    authoritative: true,
                    model_count: count,
                    message: format!("同步到 {count} 个模型"),
                    ..Default::default()
                });
            }
            Ok(_) => {
                group_results.push(SiteSyncGroupResult {
                    group_key,
                    group_name,
                    has_key: true,
                    status: "empty".into(),
                    authoritative: true,
                    model_count: 0,
                    message: "上游当前没有可用模型".into(),
                    ..Default::default()
                });
            }
            Err(e) => {
                let message = sanitize_site_error(&e, &[&access_token, &token.token]);
                group_results.push(SiteSyncGroupResult {
                    group_key,
                    group_name,
                    has_key: true,
                    status: "failed".into(),
                    authoritative: false,
                    model_count: 0,
                    message,
                    ..Default::default()
                });
            }
        }
    }
    let status = snapshot_status(&group_results);
    let message = snapshot_message(&group_results);
    Ok(SyncSnapshot {
        access_token,
        groups,
        tokens,
        models,
        group_results,
        status,
        balance: account.balance,
        balance_used: account.balance_used,
        today_income: account.today_income,
        message,
    })
}

fn merge_groups(groups: Vec<SiteGroupCandidate>, tokens: &[SiteTokenCandidate]) -> Vec<SiteGroupCandidate> {
    let mut merged: BTreeMap<String, SiteGroupCandidate> = BTreeMap::new();
    for g in groups {
        let key = site::normalize_group_key(&g.group_key);
        merged.insert(
            key.clone(),
            SiteGroupCandidate {
                group_key: key.clone(),
                name: site::normalize_group_name(&key, &g.name),
                raw_payload: g.raw_payload,
            },
        );
    }
    for token in tokens {
        let key = site::normalize_group_key(&token.group_key);
        merged.entry(key.clone()).or_insert_with(|| SiteGroupCandidate {
            group_key: key.clone(),
            name: site::normalize_group_name(&key, &token.group_name),
            raw_payload: String::new(),
        });
    }
    if merged.is_empty() {
        merged.insert(
            "default".into(),
            SiteGroupCandidate {
                group_key: "default".into(),
                name: "default".into(),
                raw_payload: String::new(),
            },
        );
    }
    merged.into_values().collect()
}

fn pick_model_tokens_by_group(tokens: &[SiteTokenCandidate]) -> Vec<SiteTokenCandidate> {
    if tokens.is_empty() {
        return Vec::new();
    }
    let mut order: Vec<String> = Vec::new();
    let mut selected: HashMap<String, SiteTokenCandidate> = HashMap::new();
    for token in tokens {
        let group_key = site::normalize_group_key(&token.group_key);
        if !selected.contains_key(&group_key) {
            order.push(group_key.clone());
        }
        let entry = selected.entry(group_key.clone());
        let should_replace = match entry {
            std::collections::hash_map::Entry::Vacant(_) => true,
            std::collections::hash_map::Entry::Occupied(o) => {
                let current = o.get();
                // Like Go's shouldPreferGroupModelToken: prefer usable tokens, then
                // default, then enabled, then the first encountered token.
                let cand_score = (token.enabled && !site::is_masked_site_token_value(&token.token), token.is_default, token.enabled);
                let cur_score = (current.enabled && !site::is_masked_site_token_value(&current.token), current.is_default, current.enabled);
                cand_score > cur_score
            }
        };
        if should_replace {
            let mut t = token.clone();
            t.group_key = group_key;
            selected.insert(t.group_key.clone(), t);
        }
    }
    order
        .into_iter()
        .filter_map(|k| selected.remove(&k))
        .collect()
}

fn snapshot_status(results: &[SiteSyncGroupResult]) -> String {
    if results.is_empty() {
        return "partial".into();
    }
    let synced = results.iter().filter(|r| r.status == "synced").count();
    let failed = results.iter().filter(|r| r.status == "failed").count();
    if failed == results.len() {
        "failed".into()
    } else if synced == results.len() {
        "success".into()
    } else {
        "partial".into()
    }
}

fn snapshot_message(results: &[SiteSyncGroupResult]) -> String {
    let mut parts = Vec::new();
    for r in results {
        if r.message.is_empty() {
            continue;
        }
        parts.push(format!("{}: {}", r.group_name, r.message));
    }
    parts.join("; ")
}

// ---------------------------------------------------------------------------
// Persistence + projection
// ---------------------------------------------------------------------------

async fn load_site_account(state: &AppState, account_id: i32) -> Result<(Site, SiteAccount), String> {
    // site_account_get attaches tokens, user_groups, models and channel_bindings;
    // projection/sync rely on those children being present.
    let account = site::site_account_get(state, account_id).await?;
    let site_rec = site::site_get(state, account.site_id).await?;
    Ok((site_rec, account))
}

async fn persist_snapshot(
    state: &AppState,
    account: &SiteAccount,
    snapshot: &SyncSnapshot,
    now: chrono::DateTime<chrono::FixedOffset>,
) -> Result<(), String> {
    let now_str = format_db_time(now);
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;

    // Tokens: replace all for this account (preserve manual source tokens).
    let existing_tokens: Vec<SiteToken> =
        sqlx::query_as("SELECT * FROM site_tokens WHERE site_account_id = ?")
            .bind(account.id)
            .fetch_all(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
    let manual_tokens: Vec<&SiteToken> = existing_tokens.iter().filter(|t| t.source == "manual").collect();
    let existing_by_key: HashMap<(String, String), &SiteToken> = existing_tokens
        .iter()
        .filter(|t| t.source != "manual")
        .map(|t| ((t.group_key.clone(), t.token.clone()), t))
        .collect();
    let mut kept_keys: HashSet<(String, String)> = HashSet::new();
    for tok in &snapshot.tokens {
        let key = (tok.group_key.clone(), tok.token.clone());
        kept_keys.insert(key.clone());
        if existing_by_key.contains_key(&key) {
            sqlx::query("UPDATE site_tokens SET name = ?, group_key = ?, group_name = ?, enabled = ?, is_default = ?, last_sync_at = ?, value_status = ? WHERE site_account_id = ? AND group_key = ? AND token = ? AND source != 'manual'")
                .bind(&tok.name)
                .bind(&tok.group_key)
                .bind(&tok.group_name)
                .bind(tok.enabled)
                .bind(tok.is_default)
                .bind(&now_str)
                .bind(site::normalize_token_value_status("ready", &tok.token))
                .bind(account.id)
                .bind(&tok.group_key)
                .bind(&tok.token)
                .execute(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        } else {
            sqlx::query("INSERT INTO site_tokens(site_account_id, name, token, value_status, group_key, group_name, enabled, source, is_default, last_sync_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
                .bind(account.id)
                .bind(&tok.name)
                .bind(&tok.token)
                .bind(site::normalize_token_value_status("ready", &tok.token))
                .bind(&tok.group_key)
                .bind(&tok.group_name)
                .bind(tok.enabled)
                .bind(&tok.source)
                .bind(tok.is_default)
                .bind(&now_str)
                .execute(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        }
    }
    for t in existing_tokens.iter().filter(|t| t.source != "manual") {
        if !kept_keys.contains(&(t.group_key.clone(), t.token.clone())) {
            sqlx::query("DELETE FROM site_tokens WHERE id = ?")
                .bind(t.id)
                .execute(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        }
    }
    let _ = manual_tokens;

    // Groups upsert + model sync status.
    let result_by_group: HashMap<String, &SiteSyncGroupResult> = snapshot
        .group_results
        .iter()
        .map(|r| (r.group_key.clone(), r))
        .collect();
    for grp in &snapshot.groups {
        let gr = result_by_group.get(&grp.group_key);
        let (sync_status, message, authoritative, model_count, failure_inc) = match gr {
            Some(r) => (
                match r.status.as_str() {
                    "synced" => "synced",
                    "empty" => "empty",
                    "failed" => "failed",
                    _ => "unresolved",
                },
                r.message.clone(),
                r.authoritative,
                r.model_count,
                if r.status == "failed" { 1 } else { 0 },
            ),
            None => ("idle", String::new(), false, 0, 0),
        };
        let existing_group: Option<SiteUserGroup> =
            sqlx::query_as("SELECT * FROM site_user_groups WHERE site_account_id = ? AND group_key = ?")
                .bind(account.id)
                .bind(&grp.group_key)
                .fetch_optional(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        match existing_group {
            Some(g) => {
                sqlx::query("UPDATE site_user_groups SET name = ?, raw_payload = ?, model_sync_status = ?, model_sync_message = ?, model_sync_authoritative = ?, model_sync_model_count = ?, last_model_sync_at = ?, last_model_sync_success_at = CASE WHEN ? THEN ? ELSE last_model_sync_success_at END, model_sync_failure_count = model_sync_failure_count + ? WHERE id = ?")
                    .bind(&grp.name)
                    .bind(&grp.raw_payload)
                    .bind(sync_status)
                    .bind(&message)
                    .bind(authoritative)
                    .bind(model_count)
                    .bind(&now_str)
                    .bind(sync_status == "synced")
                    .bind(&now_str)
                    .bind(failure_inc)
                    .bind(g.id)
                    .execute(&mut *tx)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            None => {
                sqlx::query("INSERT INTO site_user_groups(site_account_id, group_key, name, raw_payload, model_sync_status, model_sync_message, model_sync_authoritative, model_sync_model_count, last_model_sync_at, model_sync_failure_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
                    .bind(account.id)
                    .bind(&grp.group_key)
                    .bind(&grp.name)
                    .bind(&grp.raw_payload)
                    .bind(sync_status)
                    .bind(&message)
                    .bind(authoritative)
                    .bind(model_count)
                    .bind(&now_str)
                    .bind(failure_inc)
                    .execute(&mut *tx)
                    .await
                    .map_err(|e| e.to_string())?;
            }
        }
    }

    // Models: upsert per group; preserve manual_override and disabled; remove stale
    // models only for groups with authoritative results.
    let mut by_group: HashMap<String, Vec<&SiteModel>> = HashMap::new();
    for m in &snapshot.models {
        by_group.entry(site::normalize_group_key(&m.group_key)).or_default().push(m);
    }
    let authoritative_groups: HashSet<String> = snapshot
        .group_results
        .iter()
        .filter(|r| r.authoritative && (r.status == "synced" || r.status == "empty"))
        .map(|r| r.group_key.clone())
        .collect();
    for (group_key, items) in &by_group {
        let existing: Vec<SiteModel> =
            sqlx::query_as("SELECT * FROM site_models WHERE site_account_id = ? AND group_key = ?")
                .bind(account.id)
                .bind(group_key)
                .fetch_all(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        let existing_by_name: HashMap<String, SiteModel> = existing
            .iter()
            .filter(|m| m.source != "manual")
            .map(|m| (m.model_name.clone(), m.clone()))
            .collect();
        let manual_names: HashSet<String> = existing
            .iter()
            .filter(|m| m.source == "manual")
            .map(|m| m.model_name.clone())
            .collect();
        for m in items {
            if manual_names.contains(&m.model_name) {
                continue;
            }
            if let Some(cur) = existing_by_name.get(&m.model_name) {
                let route_type = if cur.manual_override {
                    cur.route_type.clone()
                } else {
                    site::infer_model_route_type(&m.model_name)
                };
                sqlx::query("UPDATE site_models SET source = ?, route_type = ?, route_source = ?, route_updated_at = ? WHERE id = ?")
                    .bind(&m.source)
                    .bind(&route_type)
                    .bind(if cur.manual_override { cur.route_source.clone() } else { "sync_inferred".into() })
                    .bind(&now_str)
                    .bind(cur.id)
                    .execute(&mut *tx)
                    .await
                    .map_err(|e| e.to_string())?;
            } else {
                let route_type = site::infer_model_route_type(&m.model_name);
                sqlx::query("INSERT INTO site_models(site_account_id, group_key, model_name, source, route_type, route_source, manual_override, route_raw_payload, route_updated_at, disabled) VALUES (?, ?, ?, ?, ?, 'sync_inferred', 0, '', ?, 0)")
                    .bind(account.id)
                    .bind(group_key)
                    .bind(&m.model_name)
                    .bind(&m.source)
                    .bind(&route_type)
                    .bind(&now_str)
                    .execute(&mut *tx)
                    .await
                    .map_err(|e| e.to_string())?;
            }
        }
        if authoritative_groups.contains(group_key) {
            let desired: HashSet<String> = items.iter().map(|m| m.model_name.clone()).collect();
            for cur in existing.iter().filter(|m| m.source != "manual") {
                if !desired.contains(&cur.model_name) {
                    sqlx::query("DELETE FROM site_models WHERE id = ?")
                        .bind(cur.id)
                        .execute(&mut *tx)
                        .await
                        .map_err(|e| e.to_string())?;
                }
            }
        }
    }
    // Empty authoritative groups: remove stale synced models.
    for r in &snapshot.group_results {
        if r.authoritative && r.status == "empty" && !by_group.contains_key(&r.group_key) {
            sqlx::query("DELETE FROM site_models WHERE site_account_id = ? AND group_key = ? AND source != 'manual'")
                .bind(account.id)
                .bind(&r.group_key)
                .execute(&mut *tx)
                .await
                .map_err(|e| e.to_string())?;
        }
    }

    // Update account snapshot.
    sqlx::query("UPDATE site_accounts SET access_token = CASE WHEN ? THEN ? ELSE access_token END, balance = ?, balance_used = ?, today_income = ?, last_sync_at = ?, last_sync_status = ?, last_sync_message = ? WHERE id = ?")
        .bind(!snapshot.access_token.is_empty())
        .bind(&snapshot.access_token)
        .bind(snapshot.balance)
        .bind(snapshot.balance_used)
        .bind(snapshot.today_income)
        .bind(&now_str)
        .bind(&snapshot.status)
        .bind(sanitize_site_error(&snapshot.message, &[&snapshot.access_token]))
        .bind(account.id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;

    tx.commit().await.map_err(|e| e.to_string())?;
    // Reload proxy node cache unknowns not needed; bindings cache refreshed by group refresh.
    let _ = crate::op::group::refresh_cache(state).await;
    Ok(())
}

fn resolve_projected_channel_paths(site_rec: &Site, route_type: &str) -> (String, String, String, String) {
    let effective_base = {
        let override_url = site_rec
            .route_base_urls
            .iter()
            .find(|r| r.route_type == route_type)
            .map(|r| r.base_url.trim().trim_end_matches('/').to_string())
            .filter(|u| !u.is_empty());
        match override_url {
            Some(u) => u,
            None => {
                let base = site_rec.base_url.trim().trim_end_matches('/').to_string();
                if base.is_empty() || base.to_ascii_lowercase().ends_with("/v1") {
                    base
                } else {
                    format!("{base}/v1")
                }
            }
        }
    };
    let mut base_root = effective_base.clone();
    let mut prefix = String::new();
    if effective_base.to_ascii_lowercase().ends_with("/v1") && effective_base.len() > 3 {
        base_root = effective_base[..effective_base.len() - 3].to_string();
        prefix = "/v1".into();
    }
    (
        base_root,
        format!("{prefix}/chat/completions"),
        format!("{prefix}/responses"),
        format!("{prefix}/messages"),
    )
}

fn sanitize_site_channel_key_name(name: &str) -> String {
    let cleaned: String = name
        .trim()
        .chars()
        .filter(|c| !c.is_control())
        .map(|c| if c == '/' || c == '\\' { '-' } else { c })
        .collect();
    let out = cleaned.trim().to_string();
    let runes: Vec<char> = out.chars().collect();
    if runes.len() > 64 {
        runes[..64].iter().collect()
    } else {
        out
    }
}

fn build_channel_key_configs(tokens: &[SiteToken], platform: &str) -> Vec<ChannelKeyConfig> {
    struct Cand {
        token: SiteToken,
        value: String,
        hash: String,
    }
    let mut candidates = Vec::new();
    let mut seen_values = HashSet::new();
    for token in tokens {
        if site::normalize_token_value_status(&token.value_status, &token.token) != "ready"
            || site::is_masked_site_token_value(&token.token)
            || token.token.trim().is_empty()
        {
            continue;
        }
        let normalized = site::normalize_sync_token_value_for_platform(platform, &token.token);
        if normalized.is_empty() || !seen_values.insert(normalized.clone()) {
            continue;
        }
        let hash = crate::auth::sha256_hex_prefix(&normalized, 4);
        candidates.push(Cand {
            token: token.clone(),
            value: normalized,
            hash,
        });
    }
    candidates.sort_by(|a, b| {
        let left = a.token.name.trim().to_ascii_lowercase();
        let right = b.token.name.trim().to_ascii_lowercase();
        left.cmp(&right).then_with(|| a.hash.cmp(&b.hash))
    });
    let mut used_names = HashSet::new();
    let mut result = Vec::new();
    for c in candidates {
        let mut base = sanitize_site_channel_key_name(&c.token.name);
        if base.is_empty() {
            base = format!("key-{}", c.hash);
        }
        let mut name = base.clone();
        if used_names.contains(&name) {
            name = format!("{base}-{}", c.hash);
        }
        let mut suffix = 2;
        while used_names.contains(&name) {
            name = format!("{base}-{}-{suffix}", c.hash);
            suffix += 1;
        }
        used_names.insert(name.clone());
        result.push(ChannelKeyConfig {
            name,
            key: c.value,
            enabled: c.token.enabled,
            max_concurrency: 0,
            proxy_mode: "inherit".into(),
            proxy_url: String::new(),
            proxy_target: String::new(),
            proxy_fallback: "inherit".into(),
        });
    }
    result
}

fn should_split_site_channels(site_rec: &Site, account: &SiteAccount) -> bool {
    site::should_split_site_channels(site_rec, account)
}

fn resolve_projected_channel_proxy(site_rec: &Site, account: &SiteAccount) -> (bool, String) {
    if let Some(p) = site_proxy_url(site_rec, Some(account)) {
        return (true, p);
    }
    (site_rec.proxy || site_rec.use_system_proxy, String::new())
}

async fn ensure_managed_channel_name(
    state: &AppState,
    desired: &str,
    own_channel_id: i32,
) -> Result<String, String> {
    let desired = desired.trim();
    let desired = if desired.is_empty() { "site-channel" } else { desired };
    let mut candidate = desired.to_string();
    let mut index = 2;
    loop {
        let existing: Option<(i32,)> = sqlx::query_as("SELECT id FROM channels WHERE name = ?")
            .bind(&candidate)
            .fetch_optional(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        match existing {
            None => return Ok(candidate),
            Some((id,)) if own_channel_id > 0 && id == own_channel_id => return Ok(candidate),
            _ => {
                candidate = format!("{desired} ({index})");
                index += 1;
            }
        }
    }
}

async fn sync_projected_model_prices(state: &AppState, models: &[SiteModel]) -> Result<(), String> {
    let mut seen = HashSet::new();
    let mut infos = Vec::new();
    for m in models {
        let name = m.model_name.trim().to_ascii_lowercase();
        if name.is_empty() || !seen.insert(name.clone()) {
            continue;
        }
        let price = crate::price::get_preset_price(&name).unwrap_or_default();
        infos.push(LLMInfo { name, price });
    }
    crate::op::llm::batch_create(state, infos).await
}

/// Project an account's groups/models/tokens into Channel + ChannelKey + ChannelModel + ChannelGrant.
pub async fn project_account(state: &AppState, account_id: i32) -> Result<Vec<i32>, String> {
    let (site_rec, account) = load_site_account(state, account_id).await?;
    let bindings: Vec<SiteChannelBinding> =
        sqlx::query_as("SELECT * FROM site_channel_bindings WHERE site_account_id = ?")
            .bind(account_id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    if !site_rec.enabled || !account.enabled {
        let mut ids = Vec::with_capacity(bindings.len());
        for b in &bindings {
            ids.push(b.channel_id);
            let _ = crate::op::channel::set_enabled(state, b.channel_id, false).await;
        }
        return Ok(ids);
    }

    let mut group_map: BTreeMap<String, SiteUserGroup> = BTreeMap::new();
    for item in &account.user_groups {
        let key = site::normalize_group_key(&item.group_key);
        let mut item = item.clone();
        item.group_key = key.clone();
        item.name = site::normalize_group_name(&key, &item.name);
        group_map.insert(key, item);
    }
    if group_map.is_empty() {
        group_map.insert(
            "default".into(),
            SiteUserGroup {
                site_account_id: account.id,
                group_key: "default".into(),
                name: "default".into(),
                model_sync_status: "idle".into(),
                ..Default::default()
            },
        );
    }
    let mut token_groups: HashMap<String, Vec<SiteToken>> = HashMap::new();
    for token in &account.tokens {
        let key = site::normalize_group_key(&token.group_key);
        let mut token = token.clone();
        token.group_key = key.clone();
        token.group_name = site::normalize_group_name(&key, &token.group_name);
        token_groups.entry(key.clone()).or_default().push(token);
        group_map.entry(key.clone()).or_insert_with(|| SiteUserGroup {
            site_account_id: account.id,
            group_key: key.clone(),
            name: site::normalize_group_name(&key, ""),
            model_sync_status: "idle".into(),
            ..Default::default()
        });
    }

    let mut models_by_group: HashMap<String, Vec<SiteModel>> = HashMap::new();
    for item in &account.models {
        let name = item.model_name.trim().to_string();
        if name.is_empty() || item.disabled {
            continue;
        }
        let group_key = site::normalize_group_key(&item.group_key);
        let Some(group) = group_map.get(&group_key) else {
            continue;
        };
        if group.projection_disabled || group.projection_suspended {
            continue;
        }
        let tokens = token_groups.get(&group_key).cloned().unwrap_or_default();
        if !tokens
            .iter()
            .any(|t| site::normalize_token_value_status(&t.value_status, &t.token) == "ready" && !site::is_masked_site_token_value(&t.token) && !t.token.trim().is_empty())
        {
            continue;
        }
        match group.model_sync_status.as_str() {
            "" | "idle" | "synced" | "stale" | "failed" | "unresolved" => {}
            _ => continue,
        }
        let mut item = item.clone();
        item.group_key = group_key.clone();
        item.model_name = name;
        item.route_type = if item.route_type.trim().is_empty() {
            site::infer_model_route_type(&item.model_name)
        } else {
            site::normalize_model_route_type(&item.route_type)
        };
        models_by_group.entry(group_key).or_default().push(item);
    }
    for items in models_by_group.values_mut() {
        items.sort_by(|a, b| a.model_name.cmp(&b.model_name));
        items.dedup_by(|a, b| a.model_name == b.model_name);
    }
    let all_models: Vec<SiteModel> = models_by_group.values().flatten().cloned().collect();
    let _ = sync_projected_model_prices(state, &all_models).await;

    let mut binding_map: HashMap<String, SiteChannelBinding> = bindings
        .iter()
        .map(|b| (site::normalize_group_key(&b.group_key), b.clone()))
        .collect();
    let desired_keys: Vec<String> = group_map
        .iter()
        .filter(|(gk, g)| {
            if g.projection_disabled || g.projection_suspended {
                return false;
            }
            let tokens = token_groups.get(*gk).cloned().unwrap_or_default();
            tokens.iter().any(|t| {
                site::normalize_token_value_status(&t.value_status, &t.token) == "ready"
                    && !site::is_masked_site_token_value(&t.token)
                    && !t.token.trim().is_empty()
            })
        })
        .map(|(k, _)| k.clone())
        .collect();

    let split = should_split_site_channels(&site_rec, &account);
    let mut managed_channel_ids: Vec<i32> = Vec::new();
    let mut desired_binding_keys: HashSet<String> = HashSet::new();

    for group_key in &desired_keys {
        let group = group_map.get(group_key).cloned().unwrap_or_default();
        let group_tokens = token_groups.get(group_key).cloned().unwrap_or_default();
        let group_models = models_by_group.get(group_key).cloned().unwrap_or_default();
        if group_models.is_empty() {
            continue;
        }
        // Partition models by route type.
        let mut buckets: BTreeMap<String, Vec<SiteModel>> = BTreeMap::new();
        if split {
            for m in &group_models {
                let rt = site::normalize_model_route_type(&m.route_type);
                if !site::is_projected_model_route_type(&rt) {
                    continue;
                }
                buckets.entry(rt).or_default().push(m.clone());
            }
        } else {
            let default_rt = site::platform_default_route_type(&site_rec);
            buckets.insert(default_rt, group_models.clone());
        }
        for (route_type, bucket_models) in buckets {
            if bucket_models.is_empty() {
                continue;
            }
            let Some(protocol) = site::route_type_to_protocol(&route_type) else {
                continue;
            };
            let key_configs = build_channel_key_configs(&group_tokens, &site_rec.platform);
            if key_configs.is_empty() {
                continue;
            }
            let mut model_names: Vec<String> = bucket_models
                .iter()
                .map(|m| m.model_name.trim().to_string())
                .filter(|n| !n.is_empty())
                .collect();
            model_names.sort();
            model_names.dedup();
            if model_names.is_empty() {
                continue;
            }
            let mut grants = Vec::new();
            for m in &model_names {
                for k in &key_configs {
                    grants.push(ChannelGrantConfig {
                        model_name: m.clone(),
                        key_name: k.name.clone(),
                        protocols: protocol,
                    });
                }
            }
            let binding_key = site::compose_binding_key(group_key, &route_type, split);
            let (base_url, chat_path, response_path, anthropic_path) = resolve_projected_channel_paths(&site_rec, &route_type);
            let enabled = site_rec.enabled && account.enabled;
            let (proxy, channel_proxy) = resolve_projected_channel_proxy(&site_rec, &account);
            let group_name = site::normalize_group_name(group_key, &group.name);
            let desired_name = format!(
                "{}/{}/{}",
                site_rec.name,
                account.name,
                format_args!("{}-{}", group_name, site::compact_route_type_name(&route_type))
            );
            let existing_binding = binding_map.get(&binding_key).cloned();
            let mut own_channel_id = 0;
            if let Some(b) = &existing_binding {
                if crate::op::channel::get(state, b.channel_id).is_ok() {
                    own_channel_id = b.channel_id;
                } else {
                    let _ = sqlx::query("DELETE FROM site_channel_bindings WHERE id = ?")
                        .bind(b.id)
                        .execute(&state.db)
                        .await;
                    binding_map.remove(&binding_key);
                }
            }
            let channel_name = ensure_managed_channel_name(state, &desired_name, own_channel_id).await?;
            let existing_channel = if own_channel_id > 0 {
                crate::op::channel::get(state, own_channel_id).ok()
            } else {
                None
            };
            let mut config = ChannelConfig {
                name: channel_name.clone(),
                dialect: "generic".into(),
                enabled,
                base_url,
                openai_chat_completion_path: chat_path,
                openai_response_path: response_path,
                anthropic_message_path: anthropic_path,
                proxy,
                channel_proxy,
                custom_header: site_rec.custom_header.clone(),
                ..Default::default()
            };
            if let Some(existing) = &existing_channel {
                config.param_override = existing.config.param_override.clone();
                config.match_regex = existing.config.match_regex.clone();
                config.auto_group = existing.config.auto_group;
                config.ws_mode = existing.config.ws_mode.clone();
            }
            let detail = ChannelDetail {
                id: own_channel_id,
                config,
                keys: key_configs,
                models: model_names,
                grants,
                model_meta: None,
            };
            desired_binding_keys.insert(binding_key.clone());
            if existing_binding.is_none() {
                let created = crate::op::channel::create(state, detail).await.map_err(|e| format!("create managed channel: {e}"))?;
                sqlx::query("INSERT INTO site_channel_bindings(site_id, site_account_id, site_user_group_id, group_key, channel_id) VALUES (?, ?, ?, ?, ?)")
                    .bind(site_rec.id)
                    .bind(account.id)
                    .bind(if group.id != 0 { Some(group.id) } else { None })
                    .bind(&binding_key)
                    .bind(created.id)
                    .execute(&state.db)
                    .await
                    .map_err(|e| format!("create site channel binding: {e}"))?;
                managed_channel_ids.push(created.id);
                let _ = crate::op::group::channel_auto_group_with_mode(state, created.id, crate::op::group::effective_projected_channel_auto_group(state, &Channel::from_config(created.id, crate::op::channel::get(state, created.id).map(|c| c.config).unwrap_or_default()))).await;
            } else {
                let updated = crate::op::channel::update(state, detail).await.map_err(|e| format!("update managed channel: {e}"))?;
                if let Some(b) = existing_binding.as_ref() {
                    sqlx::query("UPDATE site_channel_bindings SET group_key = ?, site_user_group_id = ? WHERE id = ?")
                        .bind(&binding_key)
                        .bind(if group.id != 0 { Some(group.id) } else { None })
                        .bind(b.id)
                        .execute(&state.db)
                        .await
                        .map_err(|e| e.to_string())?;
                }
                managed_channel_ids.push(updated.id);
                if let Ok(ch) = crate::op::channel::get(state, updated.id) {
                    let eff = crate::op::group::effective_projected_channel_auto_group(state, &ch);
                    let _ = crate::op::group::channel_auto_group_with_mode(state, updated.id, eff).await;
                }
            }
        }
    }

    // Delete stale bindings.
    for b in &bindings {
        let key = site::normalize_group_key(&b.group_key);
        if desired_binding_keys.contains(&key) {
            continue;
        }
        let (base_key, _) = site::parse_binding_key(&key);
        let paused = group_map
            .get(&base_key)
            .map(|g| !g.projection_disabled && (g.projection_suspended || matches!(g.model_sync_status.as_str(), "empty" | "missing_key")))
            .unwrap_or(false);
        if paused {
            let _ = crate::op::channel::set_enabled(state, b.channel_id, false).await;
            continue;
        }
        let _ = crate::op::channel::delete(state, b.channel_id).await;
        let _ = sqlx::query("DELETE FROM site_channel_bindings WHERE id = ?")
            .bind(b.id)
            .execute(&state.db)
            .await;
    }
    let _ = crate::op::group::refresh_cache(state).await;
    Ok(managed_channel_ids)
}

// ---------------------------------------------------------------------------
// Public sync / checkin entry points
// ---------------------------------------------------------------------------

pub async fn sync_account(state: &AppState, account_id: i32) -> Result<SiteSyncResult, String> {
    let (site_rec, account) = load_site_account(state, account_id).await?;
    let now = Utc::now().fixed_offset();
    let snapshot_res: Result<SyncSnapshot, String> = match site_rec.platform.as_str() {
        "new-api" | "agentrouter" | "one-api" | "one-hub" | "done-hub" | "anyrouter" => {
            sync_management_account(state, &site_rec, &account).await
        }
        "sub2api" => sync_sub2api_account(state, &site_rec, &account).await,
        "api" => sync_with_direct_token(state, &site_rec, &account, &resolve_direct_token(&account), "manual").await,
        other => Err(format!("unsupported site platform: {other}")),
    };
    let snapshot = match snapshot_res {
        Ok(s) => s,
        Err(e) => {
            let safe = sanitize_site_error(&e, &[&account.password, &account.access_token, &account.api_key]);
            let _ = sqlx::query("UPDATE site_accounts SET last_sync_status = 'failed', last_sync_message = ?, last_sync_at = ? WHERE id = ?")
                .bind(&safe)
                .bind(format_db_time(now))
                .bind(account.id)
                .execute(&state.db)
                .await;
            return Err(safe);
        }
    };
    persist_snapshot(state, &account, &snapshot, now).await?;
    let channel_ids = project_account(state, account.id).await?;
    let mut model_names: Vec<String> = snapshot
        .models
        .iter()
        .map(|m| m.model_name.clone())
        .collect();
    model_names.sort();
    model_names.dedup();
    let status = snapshot.status.clone();
    let message = sanitize_site_error(&snapshot.message, &[&snapshot.access_token]);
    Ok(SiteSyncResult {
        account_id: account.id,
        site_id: site_rec.id,
        status: status.clone(),
        channel_count: channel_ids.len() as i32,
        group_count: snapshot.groups.len() as i32,
        token_count: snapshot.tokens.len() as i32,
        model_count: snapshot.models.len() as i32,
        managed_channels: channel_ids,
        models: model_names,
        group_results: snapshot.group_results,
        message,
    })
}

fn resolve_direct_token(account: &SiteAccount) -> String {
    match account.credential_type.as_str() {
        "api_key" => account.api_key.trim().to_string(),
        "access_token" => account.access_token.trim().to_string(),
        _ => {
            if !account.api_key.trim().is_empty() {
                account.api_key.trim().to_string()
            } else {
                account.access_token.trim().to_string()
            }
        }
    }
}

fn is_already_checked_in_message(message: &str) -> bool {
    let lowered = message.trim().to_ascii_lowercase();
    if lowered.is_empty() {
        return false;
    }
    lowered.contains("already")
        || lowered.contains("checked in today")
        || message.contains("已签到")
        || message.contains("已经签到")
        || message.contains("签到过")
}

pub async fn checkin_account(state: &AppState, account_id: i32) -> Result<SiteCheckinResult, String> {
    let (site_rec, account) = load_site_account(state, account_id).await?;
    let now = Utc::now().fixed_offset();
    let mut result = SiteCheckinResult {
        account_id: account.id,
        site_id: site_rec.id,
        status: "failed".into(),
        message: String::new(),
        reward: String::new(),
    };
    match site_rec.platform.as_str() {
        "done-hub" | "sub2api" | "api" => {
            result.status = "skipped".into();
            result.message = "checkin is not supported by this platform".into();
        }
        "new-api" | "one-api" | "one-hub" | "agentrouter" | "anyrouter" => {
            match resolve_managed_access_token(state, &site_rec, &account).await {
                Ok(access_token) => {
                    let refreshed_account = refresh_managed_account_uid(&state.db, &account).await;
                    let account = &refreshed_account;
                    let url = build_site_url(&site_rec.base_url, "/api/user/checkin");
                    let mut headers = HashMap::new();
                    headers.insert("Authorization".into(), ensure_bearer(&access_token));
                    if let Some(uid) = account.platform_user_id.filter(|id| *id > 0) {
                        headers.insert("New-Api-User".into(), uid.to_string());
                    }
                    match request_json(state, &site_rec, reqwest::Method::POST, &url, None, &headers, Some(account)).await {
                        Ok(payload) => {
                            let success = json_bool(payload.get("success"));
                            let message = first_non_empty(&[response_message(&payload), "checkin success".into()]);
                            if success || is_already_checked_in_message(&message) {
                                result.status = "success".into();
                                result.reward = payload
                                    .pointer("/data/reward")
                                    .map(|v| json_string(Some(v)))
                                    .unwrap_or_default();
                                result.message = message;
                            } else {
                                result.status = "failed".into();
                                result.message = message;
                            }
                        }
                        Err(e) => {
                            let lowered = e.to_ascii_lowercase();
                            if lowered.contains("http 404") || lowered.contains("not found") {
                                result.status = "skipped".into();
                                result.message = "checkin is not supported by this platform".into();
                            } else {
                                result.message = sanitize_site_error(&e, &[&access_token]);
                            }
                        }
                    }
                }
                Err(e) => {
                    result.message = sanitize_site_error(&e, &[&account.password]);
                }
            }
        }
        other => {
            result.message = format!("unsupported site platform: {other}");
        }
    }
    let _ = sqlx::query("UPDATE site_accounts SET last_checkin_status = ?, last_checkin_message = ?, last_checkin_at = ? WHERE id = ?")
        .bind(if result.status == "failed" { "failed" } else if result.status == "skipped" { "skipped" } else { "success" })
        .bind(&result.message)
        .bind(format_db_time(now))
        .bind(account.id)
        .execute(&state.db)
        .await;
    Ok(result)
}

pub async fn delete_site(state: &AppState, site_id: i32) -> Result<(), String> {
    let site_rec = site::site_get(state, site_id).await?;
    for account in &site_rec.accounts {
        delete_managed_channels(state, account.id).await?;
    }
    site::site_del(state, site_id).await
}

pub async fn archive_site(state: &AppState, site_id: i32) -> Result<(), String> {
    let site_rec = site::site_get(state, site_id).await?;
    for account in &site_rec.accounts {
        delete_managed_channels(state, account.id).await?;
    }
    site::site_archive(state, site_id).await
}

pub async fn delete_site_account(state: &AppState, account_id: i32) -> Result<(), String> {
    delete_managed_channels(state, account_id).await?;
    site::site_account_del(state, account_id).await
}

async fn delete_managed_channels(state: &AppState, account_id: i32) -> Result<(), String> {
    let bindings: Vec<SiteChannelBinding> =
        sqlx::query_as("SELECT * FROM site_channel_bindings WHERE site_account_id = ?")
            .bind(account_id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    for b in bindings {
        let _ = crate::op::channel::delete(state, b.channel_id).await;
    }
    Ok(())
}

pub async fn sync_all(state: &AppState) {
    let sites = match site::site_list(state).await {
        Ok(s) => s,
        Err(e) => {
            tracing::warn!("site sync list failed: {e}");
            return;
        }
    };
    let account_ids: Vec<i32> = sites
        .iter()
        .filter(|s| s.enabled)
        .flat_map(|s| s.accounts.iter())
        .filter(|a| a.enabled && a.auto_sync)
        .map(|a| a.id)
        .collect();
    for id in account_ids {
        if let Err(e) = sync_account(state, id).await {
            tracing::warn!("site sync account {id} failed: {e}");
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    let now = Utc::now().fixed_offset();
    if let Ok(mut times) = state.site_batch_times.lock() {
        times.last_sync_all = Some(now);
    }
}

pub async fn checkin_all(state: &AppState) {
    let sites = match site::site_list(state).await {
        Ok(s) => s,
        Err(e) => {
            tracing::warn!("site checkin list failed: {e}");
            return;
        }
    };
    let account_ids: Vec<i32> = sites
        .iter()
        .filter(|s| s.enabled)
        .flat_map(|s| s.accounts.iter())
        .filter(|a| a.enabled && a.auto_checkin)
        .map(|a| a.id)
        .collect();
    for id in account_ids {
        if let Err(e) = checkin_account(state, id).await {
            tracing::warn!("site checkin account {id} failed: {e}");
        }
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    let now = Utc::now().fixed_offset();
    if let Ok(mut times) = state.site_batch_times.lock() {
        times.last_checkin_all = Some(now);
    }
}

pub async fn site_sync_task(state: &AppState) {
    tracing::debug!("site sync task started");
    sync_all(state).await;
}

pub async fn site_checkin_task(state: &AppState) {
    tracing::debug!("site checkin task started");
    checkin_all(state).await;
}

/// Create a new site token on the platform for the given group (POST .../keys).
pub async fn create_account_token(
    state: &AppState,
    account_id: i32,
    group_key: &str,
    name: &str,
) -> Result<SiteSyncResult, String> {
    let (site_rec, account) = load_site_account(state, account_id).await?;
    let group_key = site::normalize_group_key(group_key);
    let token_name = if name.trim().is_empty() {
        format!("octonexus-{group_key}")
    } else {
        name.trim().to_string()
    };
    if site_rec.platform == "new-api" || site_rec.platform == "agent-router" || site_rec.platform == "agentrouter" || site_rec.platform == "one-api" || site_rec.platform == "one-hub" {
        let access_token = resolve_managed_access_token(state, &site_rec, &account).await?;
        let refreshed_account = refresh_managed_account_uid(&state.db, &account).await;
        let account = &refreshed_account;
        let mut body = serde_json::Map::new();
        body.insert("name".into(), json!(token_name));
        body.insert("remain_quota".into(), json!(500000));
        body.insert("expired_time".into(), json!(-1));
        body.insert("unlimited_quota".into(), json!(true));
        if group_key != "default" {
            body.insert("group".into(), json!(group_key));
        }
        let payload = managed_request(state, &site_rec, account, reqwest::Method::POST, "/api/token/", Some(&Value::Object(body)), &access_token).await?;
        if !json_bool(payload.get("success")) && !json_string(payload.get("message")).is_empty() {
            let msg = response_message(&payload);
            if !msg.is_empty() {
                return Err(msg);
            }
        }
    } else {
        return Err(format!("create key is not supported by platform {}", site_rec.platform));
    }
    let _ = token_name;
    sync_account(state, account_id).await
}

// ---------------------------------------------------------------------------
// Import (all-api-hub / metapi)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, Serialize)]
pub struct SiteImportResult {
    pub created_sites: i32,
    pub updated_sites: i32,
    pub created_accounts: i32,
    pub skipped: i32,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub warnings: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub site_ids: Vec<i32>,
}

#[derive(Debug, Clone, Deserialize)]
struct ImportAccountEntry {
    #[serde(default)]
    name: String,
    #[serde(default)]
    username: String,
    #[serde(default)]
    password: String,
    #[serde(default)]
    access_token: String,
    #[serde(default, rename = "apiKey", alias = "api_key")]
    api_key: String,
    #[serde(default, rename = "baseUrl", alias = "base_url", alias = "url")]
    #[allow(dead_code)]
    base_url: String,
}

#[derive(Debug, Clone, Deserialize, Default)]
struct ImportEntry {
    #[serde(default)]
    name: String,
    #[serde(default, rename = "baseUrl", alias = "base_url", alias = "url")]
    base_url: String,
    #[serde(default)]
    platform: String,
    #[serde(default)]
    username: String,
    #[serde(default)]
    password: String,
    #[serde(default, rename = "accessToken", alias = "access_token")]
    access_token: String,
    #[serde(default, rename = "apiKey", alias = "api_key")]
    api_key: String,
    #[serde(default)]
    accounts: Vec<ImportAccountEntry>,
    #[serde(default)]
    sites: Vec<ImportEntry>,
    #[serde(default)]
    data: Vec<ImportEntry>,
}

fn collect_import_entries(v: &Value) -> Vec<ImportEntry> {
    let mut out = Vec::new();
    let owned: Vec<Value> = match v {
        Value::Array(_) => vec![v.clone()],
        Value::Object(map) => vec![
            map.get("sites").cloned().unwrap_or(Value::Null),
            map.get("data").cloned().unwrap_or(Value::Null),
            map.get("accounts").cloned().unwrap_or(Value::Null),
            Value::Object(map.clone()),
        ],
        _ => return out,
    };
    let candidates: Vec<&Value> = owned.iter().collect();
    for c in candidates {
        if let Ok(entries) = serde_json::from_value::<Vec<ImportEntry>>(c.clone()) {
            if !entries.is_empty() {
                out.extend(entries);
                break;
            }
        }
        if let Ok(mut single) = serde_json::from_value::<ImportEntry>(c.clone()) {
            if !single.base_url.is_empty() {
                let nested = std::mem::take(&mut single.sites);
                let nested_data = std::mem::take(&mut single.data);
                out.push(single);
                out.extend(nested);
                out.extend(nested_data);
                break;
            }
        }
    }
    out
}

pub async fn import_sites(state: &AppState, body: &[u8]) -> Result<(SiteImportResult, Vec<i32>), String> {
    let v: Value = serde_json::from_slice(body).map_err(|e| format!("invalid import payload: {e}"))?;
    let entries = collect_import_entries(&v);
    if entries.is_empty() {
        return Err("site import payload is empty".into());
    }
    let mut result = SiteImportResult::default();
    let mut sync_accounts: Vec<i32> = Vec::new();
    for entry in entries {
        let base_url = entry.base_url.trim().trim_end_matches('/').to_string();
        if base_url.is_empty() {
            result.skipped += 1;
            continue;
        }
        let name = if entry.name.trim().is_empty() {
            url::Url::parse(&base_url)
                .ok()
                .and_then(|u| u.host_str().map(|h| h.to_string()))
                .unwrap_or_else(|| base_url.clone())
        } else {
            entry.name.trim().to_string()
        };
        let mut platform = entry.platform.trim().to_string();
        let mut default_route_type = String::new();
        if platform.is_empty() {
            match site::detect_platform(state, &base_url).await {
                Ok((p, rt)) => {
                    platform = p;
                    default_route_type = rt;
                }
                Err(_) => platform = "new-api".into(),
            }
        }
        let existing: Option<Site> = sqlx::query_as("SELECT * FROM sites WHERE name = ?")
            .bind(&name)
            .fetch_optional(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        let site_id = match existing {
            Some(s) => {
                result.updated_sites += 1;
                s.id
            }
            None => {
                let mut new_site = Site {
                    id: 0,
                    name: name.clone(),
                    platform: platform.clone(),
                    base_url: base_url.clone(),
                    enabled: true,
                    proxy: false,
                    site_proxy: None,
                    use_system_proxy: false,
                    external_checkin_url: None,
                    is_pinned: false,
                    sort_order: 0,
                    global_weight: 1.0,
                    custom_header: Vec::new(),
                    route_base_urls: Vec::new(),
                    default_route_type,
                    tags: Vec::new(),
                    archived: false,
                    archived_at: None,
                    accounts: Vec::new(),
                };
                site::validate_site(&mut new_site)?;
                site::site_create(state, &mut new_site).await?;
                result.created_sites += 1;
                new_site.id
            }
        };
        result.site_ids.push(site_id);

        let mut accounts: Vec<ImportAccountEntry> = entry.accounts.clone();
        if !entry.username.is_empty() || !entry.password.is_empty() || !entry.access_token.is_empty() || !entry.api_key.is_empty() {
            accounts.push(ImportAccountEntry {
                name: "default".into(),
                username: entry.username.clone(),
                password: entry.password.clone(),
                access_token: entry.access_token.clone(),
                api_key: entry.api_key.clone(),
                base_url: base_url.clone(),
            });
        }
        for acc in accounts {
            let acc_name = if acc.name.trim().is_empty() {
                "default".to_string()
            } else {
                acc.name.trim().to_string()
            };
            let existing_acc: Option<(i32,)> = sqlx::query_as("SELECT id FROM site_accounts WHERE site_id = ? AND name = ?")
                .bind(site_id)
                .bind(&acc_name)
                .fetch_optional(&state.db)
                .await
                .map_err(|e| e.to_string())?;
            if existing_acc.is_some() {
                result.skipped += 1;
                continue;
            }
            let (credential_type, username, password, access_token, api_key) =
                if !acc.username.is_empty() && !acc.password.is_empty() {
                    ("username_password", acc.username.clone(), acc.password.clone(), String::new(), String::new())
                } else if !acc.api_key.is_empty() && acc.access_token.is_empty() {
                    ("api_key", String::new(), String::new(), String::new(), acc.api_key.clone())
                } else if !acc.access_token.is_empty() {
                    ("access_token", String::new(), String::new(), acc.access_token.clone(), acc.api_key.clone())
                } else if !acc.api_key.is_empty() {
                    ("api_key", String::new(), String::new(), String::new(), acc.api_key.clone())
                } else {
                    result.skipped += 1;
                    continue;
                };
            let mut new_account = SiteAccount {
                id: 0,
                site_id,
                name: acc_name,
                credential_type: credential_type.into(),
                username,
                password,
                access_token,
                api_key,
                refresh_token: String::new(),
                token_expires_at: 0,
                platform_user_id: None,
                account_proxy: None,
                enabled: true,
                auto_sync: true,
                auto_checkin: true,
                random_checkin: false,
                checkin_interval_hours: 24,
                checkin_random_window_minutes: 120,
                balance: 0.0,
                balance_used: 0.0,
                today_income: 0.0,
                next_auto_checkin_at: None,
                last_sync_at: None,
                last_checkin_at: None,
                last_sync_status: "idle".into(),
                last_checkin_status: "idle".into(),
                last_sync_message: String::new(),
                last_checkin_message: String::new(),
                tokens: Vec::new(),
                user_groups: Vec::new(),
                models: Vec::new(),
                channel_bindings: Vec::new(),
            };
            match site::site_account_create(state, &mut new_account).await {
                Ok(()) => {
                    result.created_accounts += 1;
                    sync_accounts.push(new_account.id);
                }
                Err(e) => result.warnings.push(e),
            }
        }
    }
    Ok((result, sync_accounts))
}

/// Project every account of a site.
pub async fn project_site(state: &AppState, site_id: i32) -> Result<(), String> {
    let site_rec = site::site_get(state, site_id).await?;
    for account in &site_rec.accounts {
        project_account(state, account.id).await?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn merges_groups_and_picks_tokens() {
        let tokens = vec![
            SiteTokenCandidate {
                name: "t1".into(),
                token: "sk-a".into(),
                group_key: "g1".into(),
                group_name: "G1".into(),
                enabled: true,
                source: "sync".into(),
                is_default: true,
            },
            SiteTokenCandidate {
                name: "t2".into(),
                token: "sk-b".into(),
                group_key: "g1".into(),
                group_name: "G1".into(),
                enabled: true,
                source: "sync".into(),
                is_default: false,
            },
            SiteTokenCandidate {
                name: "t3".into(),
                token: "sk-c".into(),
                group_key: "g2".into(),
                group_name: "G2".into(),
                enabled: true,
                source: "sync".into(),
                is_default: false,
            },
        ];
        let picked = pick_model_tokens_by_group(&tokens);
        assert_eq!(picked.len(), 2);
        assert_eq!(picked[0].group_key, "g1");
        assert_eq!(picked[0].token, "sk-a");
        assert_eq!(picked[1].group_key, "g2");
        let groups = merge_groups(vec![], &tokens);
        assert_eq!(groups.len(), 2);
    }

    #[test]
    fn builds_key_configs_with_stable_names() {
        let tokens = vec![
            SiteToken {
                id: 1,
                site_account_id: 1,
                name: "key".into(),
                token: "abc".into(),
                value_status: "ready".into(),
                group_key: "default".into(),
                group_name: "default".into(),
                enabled: true,
                source: "sync".into(),
                is_default: true,
                last_sync_at: None,
            },
            SiteToken {
                id: 2,
                site_account_id: 1,
                name: "key".into(),
                token: "def".into(),
                value_status: "ready".into(),
                group_key: "default".into(),
                group_name: "default".into(),
                enabled: true,
                source: "sync".into(),
                is_default: false,
                last_sync_at: None,
            },
            SiteToken {
                id: 3,
                site_account_id: 1,
                name: "masked".into(),
                token: "sk-***abc".into(),
                value_status: "masked_pending".into(),
                group_key: "default".into(),
                group_name: "default".into(),
                enabled: true,
                source: "sync".into(),
                is_default: false,
                last_sync_at: None,
            },
        ];
        let configs = build_channel_key_configs(&tokens, "new-api");
        assert_eq!(configs.len(), 2);
        assert_eq!(configs[0].key, "sk-abc");
        assert!(configs[0].name.starts_with("key"));
        assert_ne!(configs[0].name, configs[1].name);
        // direct provider platform keeps token verbatim
        let configs_api = build_channel_key_configs(&tokens, "api");
        assert_eq!(configs_api[0].key, "abc");
    }

    #[test]
    fn snapshot_status_rules() {
        let g = |status: &str| SiteSyncGroupResult {
            status: status.into(),
            ..Default::default()
        };
        assert_eq!(snapshot_status(&[g("synced"), g("synced")]), "success");
        assert_eq!(snapshot_status(&[g("synced"), g("failed")]), "partial");
        assert_eq!(snapshot_status(&[g("failed")]), "failed");
        assert_eq!(snapshot_status(&[]), "partial");
    }

    #[test]
    fn resolves_projected_paths() {
        let mut site = Site {
            id: 1,
            name: "s".into(),
            platform: "new-api".into(),
            base_url: "https://api.example.com".into(),
            enabled: true,
            proxy: false,
            site_proxy: None,
            use_system_proxy: false,
            external_checkin_url: None,
            is_pinned: false,
            sort_order: 0,
            global_weight: 1.0,
            custom_header: vec![],
            route_base_urls: vec![],
            default_route_type: String::new(),
            tags: vec![],
            archived: false,
            archived_at: None,
            accounts: vec![],
        };
        let (base, chat, resp, anth) = resolve_projected_channel_paths(&site, "openai_chat");
        assert_eq!(base, "https://api.example.com");
        assert_eq!(chat, "/v1/chat/completions");
        assert_eq!(resp, "/v1/responses");
        assert_eq!(anth, "/v1/messages");
        site.base_url = "https://api.example.com/v1".into();
        let (base, chat, _, _) = resolve_projected_channel_paths(&site, "openai_chat");
        assert_eq!(base, "https://api.example.com");
        assert_eq!(chat, "/v1/chat/completions");
        site.route_base_urls = vec![SiteRouteBaseURL {
            route_type: "anthropic".into(),
            base_url: "https://api.example.com/anthropic".into(),
        }];
        let (base, chat, _, anth) = resolve_projected_channel_paths(&site, "anthropic");
        assert_eq!(base, "https://api.example.com/anthropic");
        assert_eq!(chat, "/chat/completions");
        assert_eq!(anth, "/messages");
    }
    #[tokio::test]
    async fn refresh_managed_account_uid_reloads_persisted_user_id() {
        let pool = crate::db::memory_db().await;
        sqlx::query("INSERT INTO sites(id, name, platform, base_url) VALUES (1, 's', 'new-api', 'http://127.0.0.1')")
            .execute(&pool)
            .await
            .unwrap();
        sqlx::query("INSERT INTO site_accounts(site_id, name, credential_type, platform_user_id) VALUES (1, 'a', 'username_password', NULL)")
            .execute(&pool)
            .await
            .unwrap();
        sqlx::query("UPDATE site_accounts SET platform_user_id = 7 WHERE id = 1")
            .execute(&pool)
            .await
            .unwrap();
        let mut account = SiteAccount {
            id: 1,
            site_id: 1,
            name: "a".into(),
            credential_type: "username_password".into(),
            platform_user_id: None,
            ..Default::default()
        };
        let refreshed = refresh_managed_account_uid(&pool, &account).await;
        assert_eq!(refreshed.platform_user_id, Some(7));
        account.platform_user_id = Some(9);
        let kept = refresh_managed_account_uid(&pool, &account).await;
        assert_eq!(kept.platform_user_id, Some(9));
    }

    #[tokio::test]
    async fn load_site_account_includes_children() {
        let db = crate::db::memory_db().await;
        let state = crate::state::AppState::init(db.clone(), crate::config::Config::default())
            .await
            .unwrap();
        sqlx::query("INSERT INTO sites(id, name, platform, base_url) VALUES (1, 's', 'new-api', 'http://127.0.0.1')")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO site_accounts(id, site_id, name, credential_type) VALUES (1, 1, 'a', 'username_password')")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO site_tokens(site_account_id, name, token, value_status, group_key, group_name, enabled, source, is_default) VALUES (1, 't', 'sk-x', 'ready', 'default', 'Default', 1, 'sync', 1)")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO site_user_groups(site_account_id, group_key, name, model_sync_status) VALUES (1, 'default', 'Default', 'synced')")
            .execute(&db)
            .await
            .unwrap();
        sqlx::query("INSERT INTO site_models(site_account_id, group_key, model_name, source, route_type, route_source, disabled) VALUES (1, 'default', 'gpt-5.4', 'sync', 'openai_chat', 'sync_inferred', 0)")
            .execute(&db)
            .await
            .unwrap();
        let (site_rec, account) = load_site_account(&state, 1).await.unwrap();
        assert_eq!(site_rec.id, 1);
        assert_eq!(account.tokens.len(), 1);
        assert_eq!(account.user_groups.len(), 1);
        assert_eq!(account.models.len(), 1);
    }

}

