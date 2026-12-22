//! Site management operations (mirrors `internal/op/site.go` and site model
//! normalization/validation helpers from `internal/model/site.go`).

use std::collections::{HashMap, HashSet};

use chrono::Utc;
use serde::{Deserialize, Serialize};

use crate::db::models::*;
use crate::state::AppState;

pub const SITE_TAG_MAX_LENGTH: usize = 32;
pub const SITE_TAGS_MAX_COUNT: usize = 20;

// ---------------------------------------------------------------------------
// Model helpers (site.rs model file equivalents)
// ---------------------------------------------------------------------------

pub fn normalize_group_key(value: &str) -> String {
    let trimmed = value.trim();
    if trimmed.is_empty() {
        "default".to_string()
    } else {
        trimmed.to_string()
    }
}

pub fn normalize_group_name(group_key: &str, name: &str) -> String {
    let trimmed = name.trim();
    if !trimmed.is_empty() {
        return trimmed.to_string();
    }
    let key = group_key.trim();
    if !key.is_empty() {
        return key.to_string();
    }
    "default".to_string()
}

pub fn normalize_tags(tags: &[String]) -> Vec<String> {
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    for tag in tags {
        let trimmed = tag.trim();
        if trimmed.is_empty() || !seen.insert(trimmed.to_string()) {
            continue;
        }
        out.push(trimmed.to_string());
    }
    out
}

pub fn validate_tags(tags: &[String]) -> Result<(), String> {
    if tags.len() > SITE_TAGS_MAX_COUNT {
        return Err(format!("site tags must not exceed {SITE_TAGS_MAX_COUNT}"));
    }
    for tag in tags {
        if tag.chars().count() > SITE_TAG_MAX_LENGTH {
            return Err(format!(
                "site tag \"{tag}\" must not exceed {SITE_TAG_MAX_LENGTH} characters"
            ));
        }
    }
    Ok(())
}

pub fn is_masked_site_token_value(value: &str) -> bool {
    let trimmed = value.trim();
    if trimmed.is_empty() {
        return false;
    }
    trimmed.contains('*') || trimmed.contains('•')
}

pub fn normalize_comparable_site_token_value(value: &str) -> String {
    let trimmed = value.trim();
    if trimmed.len() >= 3 && trimmed[..3].eq_ignore_ascii_case("sk-") {
        return trimmed[3..].trim().to_string();
    }
    trimmed.to_string()
}

/// Reports whether `full_token` can plausibly produce `masked_token`.
pub fn site_masked_token_matches(full_token: &str, masked_token: &str) -> bool {
    let normalized_full = normalize_comparable_site_token_value(full_token);
    let normalized_masked = normalize_comparable_site_token_value(masked_token);
    if normalized_full.is_empty() || normalized_masked.is_empty() {
        return false;
    }
    if !is_masked_site_token_value(&normalized_masked) {
        return normalized_full == normalized_masked;
    }
    let chars: Vec<char> = normalized_masked.chars().collect();
    let first_mask = chars.iter().position(|c| *c == '*' || *c == '•');
    let last_mask = chars.iter().rposition(|c| *c == '*' || *c == '•');
    let (Some(first), Some(last)) = (first_mask, last_mask) else {
        return normalized_full == normalized_masked;
    };
    if last < first {
        return normalized_full == normalized_masked;
    }
    let prefix: String = chars[..first].iter().collect();
    let suffix: String = chars[last + 1..].iter().collect();
    if prefix.is_empty() && suffix.is_empty() {
        return false;
    }
    let full_chars: Vec<char> = normalized_full.chars().collect();
    if full_chars.len() < prefix.chars().count() + suffix.chars().count() + 1 {
        return false;
    }
    if !prefix.is_empty() && !normalized_full.starts_with(&prefix) {
        return false;
    }
    if !suffix.is_empty() && !normalized_full.ends_with(&suffix) {
        return false;
    }
    true
}

pub fn normalize_token_value_status(value_status: &str, token: &str) -> String {
    let _ = value_status;
    if is_masked_site_token_value(token) {
        "masked_pending".to_string()
    } else {
        "ready".to_string()
    }
}

pub fn is_ready_site_token(token: &SiteToken) -> bool {
    normalize_token_value_status(&token.value_status, &token.token) == "ready"
}

pub fn normalize_sync_token_value(value: &str) -> String {
    let trimmed = value.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if trimmed.starts_with("sk-") {
        trimmed.to_string()
    } else {
        format!("sk-{trimmed}")
    }
}

pub fn normalize_sync_token_value_for_platform(platform: &str, value: &str) -> String {
    if platform == "api" {
        value.trim().to_string()
    } else {
        normalize_sync_token_value(value)
    }
}

pub fn normalize_model_route_type(route_type: &str) -> String {
    match route_type {
        "openai_chat" | "openai_response" | "anthropic" | "gemini" | "volcengine"
        | "openai_embedding" | "unknown" => route_type.to_string(),
        _ => "openai_chat".to_string(),
    }
}

pub fn is_projected_model_route_type(route_type: &str) -> bool {
    matches!(
        route_type,
        "openai_chat" | "openai_response" | "anthropic" | "gemini" | "volcengine" | "openai_embedding"
    )
}

pub fn route_type_to_protocol(route_type: &str) -> Option<i32> {
    match normalize_model_route_type(route_type).as_str() {
        "openai_chat" => Some(PROTOCOL_OPENAI_CHAT_COMPLETION as i32),
        "openai_response" => Some(PROTOCOL_OPENAI_RESPONSE as i32),
        "anthropic" => Some(PROTOCOL_ANTHROPIC_MESSAGE as i32),
        _ => None,
    }
}

pub fn infer_model_route_type(model_name: &str) -> String {
    let lower = model_name.trim().to_ascii_lowercase();
    if lower.starts_with("claude") {
        "anthropic".into()
    } else if lower.starts_with("gemini") {
        "gemini".into()
    } else if lower.contains("embedding") {
        "openai_embedding".into()
    } else {
        "openai_chat".into()
    }
}

pub fn route_type_suffix(route_type: &str) -> String {
    match normalize_model_route_type(route_type).as_str() {
        "openai_response" => "openai-response".into(),
        "anthropic" => "anthropic".into(),
        "gemini" => "gemini".into(),
        "volcengine" => "volcengine".into(),
        "openai_embedding" => "openai-embedding".into(),
        _ => String::new(),
    }
}

pub fn compact_route_type_name(route_type: &str) -> String {
    match normalize_model_route_type(route_type).as_str() {
        "openai_chat" => "Chat".into(),
        "openai_response" => "Response".into(),
        "anthropic" => "Anthropic".into(),
        "gemini" => "Gemini".into(),
        "volcengine" => "Volcengine".into(),
        "openai_embedding" => "Embedding".into(),
        "unknown" => "Unsupported".into(),
        _ => "Chat".into(),
    }
}

pub fn compose_binding_key(group_key: &str, route_type: &str, split: bool) -> String {
    let key = normalize_group_key(group_key);
    if !split {
        return key;
    }
    let suffix = route_type_suffix(route_type);
    if suffix.is_empty() {
        key
    } else {
        format!("{key}::{suffix}")
    }
}

pub fn parse_binding_key(group_key: &str) -> (String, String) {
    let key = normalize_group_key(group_key);
    match key.split_once("::") {
        None => (key, "openai_chat".into()),
        Some((base, suffix)) => {
            let rt = match suffix {
                "openai-response" => "openai_response",
                "anthropic" => "anthropic",
                "gemini" => "gemini",
                "volcengine" => "volcengine",
                "openai-embedding" => "openai_embedding",
                _ => "openai_chat",
            };
            (base.to_string(), rt.to_string())
        }
    }
}

pub fn should_split_routes(platform: &str) -> bool {
    platform != "api"
}

pub fn platform_default_route_type(site: &Site) -> String {
    if site.platform == "api" {
        match site.default_route_type.as_str() {
            "anthropic" => return "anthropic".into(),
            "gemini" => return "gemini".into(),
            _ => {}
        }
    }
    "openai_chat".into()
}

pub fn should_split_site_channels(site: &Site, account: &SiteAccount) -> bool {
    if !site.route_base_urls.is_empty() {
        return true;
    }
    if should_split_routes(&site.platform) {
        return true;
    }
    let site_default = platform_default_route_type(site);
    let mut route_types: HashSet<String> = HashSet::new();
    for m in &account.models {
        if m.disabled || !m.manual_override {
            continue;
        }
        let rt = normalize_model_route_type(&m.route_type);
        if !is_projected_model_route_type(&rt) {
            continue;
        }
        if rt != site_default {
            return true;
        }
        route_types.insert(rt);
        if route_types.len() > 1 {
            return true;
        }
    }
    false
}

pub fn validate_platform(platform: &str) -> Result<(), String> {
    match platform {
        "new-api" | "anyrouter" | "agentrouter" | "one-api" | "one-hub" | "done-hub" | "sub2api"
        | "api" => Ok(()),
        other => Err(format!("unsupported site platform: {other}")),
    }
}

pub fn validate_credential_type(credential_type: &str) -> Result<(), String> {
    match credential_type {
        "username_password" | "access_token" | "api_key" => Ok(()),
        other => Err(format!("unsupported site credential type: {other}")),
    }
}

pub fn validate_route_base_urls(items: &[SiteRouteBaseURL]) -> Result<(), String> {
    for item in items {
        if !is_projected_model_route_type(&item.route_type) {
            return Err(format!(
                "route base url has unsupported route type: {}",
                item.route_type
            ));
        }
        let parsed = url::Url::parse(&item.base_url)
            .map_err(|e| format!("route base url for {} is invalid: {e}", item.route_type))?;
        if parsed.scheme() != "http" && parsed.scheme() != "https" {
            return Err(format!(
                "route base url for {} must use http or https",
                item.route_type
            ));
        }
        if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
            return Err(format!("route base url for {} must have a host", item.route_type));
        }
    }
    Ok(())
}

pub fn normalize_route_base_urls(items: &[SiteRouteBaseURL]) -> Vec<SiteRouteBaseURL> {
    let mut seen = HashSet::new();
    let mut out = Vec::new();
    for item in items {
        let rt = item.route_type.trim().to_string();
        let base = item.base_url.trim().trim_end_matches('/').to_string();
        if rt.is_empty() || base.is_empty() || !seen.insert(rt.clone()) {
            continue;
        }
        out.push(SiteRouteBaseURL {
            route_type: rt,
            base_url: base,
        });
    }
    out
}

pub fn normalize_site(site: &mut Site) {
    site.name = site.name.trim().to_string();
    site.base_url = site.base_url.trim().trim_end_matches('/').to_string();
    if let Some(p) = &site.site_proxy {
        let trimmed = p.trim().to_string();
        site.site_proxy = if trimmed.is_empty() { None } else { Some(trimmed) };
    }
    if let Some(u) = &site.external_checkin_url {
        let trimmed = u.trim().trim_end_matches('/').to_string();
        site.external_checkin_url = if trimmed.is_empty() { None } else { Some(trimmed) };
    }
    if site.global_weight <= 0.0 {
        site.global_weight = 1.0;
    }
    if site.sort_order < 0 {
        site.sort_order = 0;
    }
    site.default_route_type = site.default_route_type.trim().to_string();
    site.tags = normalize_tags(&site.tags);
    site.route_base_urls = normalize_route_base_urls(&site.route_base_urls);
    // Legacy API platform normalization.
    match site.platform.as_str() {
        "openai" => {
            site.platform = "api".into();
            if site.default_route_type.is_empty() {
                site.default_route_type = "openai_chat".into();
            }
        }
        "claude" => {
            site.platform = "api".into();
            if site.default_route_type.is_empty() {
                site.default_route_type = "anthropic".into();
            }
        }
        "gemini" => {
            site.platform = "api".into();
            if site.default_route_type.is_empty() {
                site.default_route_type = "gemini".into();
            }
        }
        _ => {}
    }
}

pub fn validate_site(site: &mut Site) -> Result<(), String> {
    normalize_site(site);
    if site.name.is_empty() {
        return Err("site name is required".into());
    }
    validate_platform(&site.platform)?;
    if !site.default_route_type.is_empty()
        && !matches!(
            site.default_route_type.as_str(),
            "openai_chat" | "openai_response" | "anthropic" | "gemini" | "volcengine" | "openai_embedding"
        )
    {
        return Err(format!(
            "unsupported default route type: {}",
            site.default_route_type
        ));
    }
    validate_tags(&site.tags)?;
    let parsed = url::Url::parse(&site.base_url).map_err(|e| format!("site base url is invalid: {e}"))?;
    if parsed.scheme() != "http" && parsed.scheme() != "https" {
        return Err("site base url must use http or https".into());
    }
    if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
        return Err("site base url must have a host".into());
    }
    validate_route_base_urls(&site.route_base_urls)?;
    if let Some(proxy) = &site.site_proxy {
        if !proxy.is_empty() {
            let p = url::Url::parse(proxy).map_err(|e| format!("site proxy url is invalid: {e}"))?;
            if !matches!(p.scheme(), "http" | "https" | "socks5" | "socks5h") {
                return Err("site proxy url scheme must be http, https, socks5, or socks5h".into());
            }
            if p.host_str().map(|h| h.is_empty()).unwrap_or(true) {
                return Err("site proxy url must have a host".into());
            }
        }
    }
    if let Some(checkin) = &site.external_checkin_url {
        let c = url::Url::parse(checkin).map_err(|e| format!("external checkin url is invalid: {e}"))?;
        if c.scheme() != "http" && c.scheme() != "https" {
            return Err("external checkin url must use http or https".into());
        }
        if c.host_str().map(|h| h.is_empty()).unwrap_or(true) {
            return Err("external checkin url must have a host".into());
        }
    }
    Ok(())
}

pub fn normalize_site_account(account: &mut SiteAccount) {
    account.name = account.name.trim().to_string();
    account.username = account.username.trim().to_string();
    account.password = account.password.trim().to_string();
    account.access_token = account.access_token.trim().to_string();
    account.api_key = account.api_key.trim().to_string();
    account.refresh_token = account.refresh_token.trim().to_string();
    if account.token_expires_at < 0 {
        account.token_expires_at = 0;
    }
    if account.token_expires_at > 0 && account.token_expires_at < 1_000_000_000_000 {
        account.token_expires_at *= 1000;
    }
    if account.platform_user_id.map(|id| id <= 0).unwrap_or(false) {
        account.platform_user_id = None;
    }
    if let Some(p) = &account.account_proxy {
        let trimmed = p.trim().to_string();
        account.account_proxy = if trimmed.is_empty() { None } else { Some(trimmed) };
    }
    if account.checkin_interval_hours <= 0 {
        account.checkin_interval_hours = 24;
    }
    if account.checkin_random_window_minutes < 0 {
        account.checkin_random_window_minutes = 0;
    }
}

pub fn validate_site_account(account: &mut SiteAccount) -> Result<(), String> {
    normalize_site_account(account);
    if account.site_id == 0 {
        return Err("site id is required".into());
    }
    if account.name.is_empty() {
        return Err("site account name is required".into());
    }
    validate_credential_type(&account.credential_type)?;
    if let Some(proxy) = &account.account_proxy {
        if !proxy.is_empty() {
            let p = url::Url::parse(proxy).map_err(|e| format!("account proxy url is invalid: {e}"))?;
            if !matches!(p.scheme(), "http" | "https" | "socks5" | "socks5h") {
                return Err("account proxy url scheme must be http, https, socks5, or socks5h".into());
            }
            if p.host_str().map(|h| h.is_empty()).unwrap_or(true) {
                return Err("account proxy url must have a host".into());
            }
        }
    }
    if account.checkin_interval_hours <= 0 {
        return Err("checkin interval hours must be greater than 0".into());
    }
    if account.checkin_interval_hours > 720 {
        return Err("checkin interval hours must be less than or equal to 720".into());
    }
    if account.checkin_random_window_minutes < 0 {
        return Err("checkin random window minutes must be greater than or equal to 0".into());
    }
    Ok(())
}

// ---------------------------------------------------------------------------
// DB helpers
// ---------------------------------------------------------------------------

async fn attach_site_children(state: &AppState, site: &mut Site) -> Result<(), String> {
    let accounts: Vec<SiteAccount> =
        sqlx::query_as("SELECT * FROM site_accounts WHERE site_id = ? ORDER BY id ASC")
            .bind(site.id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    let mut out_accounts = Vec::with_capacity(accounts.len());
    for mut account in accounts {
        account.tokens = sqlx::query_as("SELECT * FROM site_tokens WHERE site_account_id = ? ORDER BY id ASC")
            .bind(account.id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        account.user_groups =
            sqlx::query_as("SELECT * FROM site_user_groups WHERE site_account_id = ? ORDER BY id ASC")
                .bind(account.id)
                .fetch_all(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        account.models = sqlx::query_as("SELECT * FROM site_models WHERE site_account_id = ? ORDER BY id ASC")
            .bind(account.id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
        account.channel_bindings = sqlx::query_as(
            "SELECT * FROM site_channel_bindings WHERE site_account_id = ? ORDER BY id ASC",
        )
        .bind(account.id)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())?;
        normalize_site_account(&mut account);
        out_accounts.push(account);
    }
    site.accounts = out_accounts;
    Ok(())
}

fn normalize_site_proxy_fields(site: &mut Site) {
    if let Some(p) = &site.site_proxy {
        let trimmed = p.trim().to_string();
        site.site_proxy = if trimmed.is_empty() { None } else { Some(trimmed) };
    }
}

pub async fn site_list(state: &AppState) -> Result<Vec<Site>, String> {
    let mut sites: Vec<Site> =
        sqlx::query_as("SELECT * FROM sites WHERE archived = 0 ORDER BY is_pinned DESC, sort_order ASC, id ASC")
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    for site in sites.iter_mut() {
        attach_site_children(state, site).await?;
        normalize_site_proxy_fields(site);
    }
    Ok(sites)
}

pub async fn site_list_archived(state: &AppState) -> Result<Vec<Site>, String> {
    let mut sites: Vec<Site> =
        sqlx::query_as("SELECT * FROM sites WHERE archived = 1 ORDER BY archived_at DESC, id ASC")
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    for site in sites.iter_mut() {
        attach_site_children(state, site).await?;
        normalize_site_proxy_fields(site);
    }
    Ok(sites)
}

pub async fn site_get(state: &AppState, id: i32) -> Result<Site, String> {
    let mut site: Site = sqlx::query_as("SELECT * FROM sites WHERE id = ?")
        .bind(id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "site not found".to_string())?;
    attach_site_children(state, &mut site).await?;
    normalize_site_proxy_fields(&mut site);
    Ok(site)
}

async fn site_insert(state: &AppState, site: &Site) -> Result<i32, String> {
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO sites(name, platform, base_url, enabled, proxy, site_proxy, use_system_proxy, external_checkin_url, is_pinned, sort_order, global_weight, custom_header, route_base_urls, default_route_type, tags, archived, archived_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id",
    )
    .bind(&site.name)
    .bind(&site.platform)
    .bind(&site.base_url)
    .bind(site.enabled)
    .bind(site.proxy)
    .bind(&site.site_proxy)
    .bind(site.use_system_proxy)
    .bind(&site.external_checkin_url)
    .bind(site.is_pinned)
    .bind(site.sort_order)
    .bind(site.global_weight)
    .bind(serde_json::to_string(&site.custom_header).unwrap_or_else(|_| "[]".into()))
    .bind(serde_json::to_string(&site.route_base_urls).unwrap_or_else(|_| "[]".into()))
    .bind(&site.default_route_type)
    .bind(serde_json::to_string(&site.tags).unwrap_or_else(|_| "[]".into()))
    .bind(site.archived)
    .bind(site.archived_at.map(format_db_time))
    .fetch_one(&state.db)
    .await
    .map_err(|e| format!("create site: {e}"))?;
    Ok(id as i32)
}

pub async fn site_create(state: &AppState, site: &mut Site) -> Result<(), String> {
    validate_site(site)?;
    let id = site_insert(state, site).await?;
    site.id = id;
    Ok(())
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteUpdateRequest {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub platform: Option<String>,
    #[serde(default)]
    pub base_url: Option<String>,
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub external_checkin_url: Option<String>,
    #[serde(skip)]
    pub external_checkin_set: bool,
    #[serde(default)]
    pub is_pinned: Option<bool>,
    #[serde(default)]
    pub sort_order: Option<i32>,
    #[serde(default)]
    pub global_weight: Option<f64>,
    #[serde(default)]
    pub custom_header: Option<Vec<CustomHeader>>,
    #[serde(default)]
    pub route_base_urls: Option<Vec<SiteRouteBaseURL>>,
    #[serde(default)]
    pub default_route_type: Option<String>,
    #[serde(default)]
    pub tags: Option<Vec<String>>,
    #[serde(default)]
    pub proxy: Option<bool>,
    #[serde(default)]
    pub site_proxy: Option<String>,
    #[serde(skip)]
    pub site_proxy_set: bool,
    #[serde(default)]
    pub use_system_proxy: Option<bool>,
}

impl SiteUpdateRequest {
    pub fn from_value(v: &serde_json::Value) -> Result<Self, String> {
        let mut req: SiteUpdateRequest =
            serde_json::from_value(v.clone()).map_err(|e| format!("invalid site update request: {e}"))?;
        if let Some(obj) = v.as_object() {
            req.external_checkin_set = obj.contains_key("external_checkin_url");
            req.site_proxy_set = obj.contains_key("site_proxy");
        }
        Ok(req)
    }
}

pub async fn site_update(state: &AppState, req: &SiteUpdateRequest) -> Result<Site, String> {
    let mut site: Site = sqlx::query_as("SELECT * FROM sites WHERE id = ?")
        .bind(req.id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "site not found".to_string())?;
    let mut changed = false;
    if let Some(v) = &req.name {
        site.name = v.clone();
        changed = true;
    }
    if let Some(v) = &req.platform {
        site.platform = v.clone();
        changed = true;
    }
    if let Some(v) = &req.base_url {
        site.base_url = v.clone();
        changed = true;
    }
    if let Some(v) = req.enabled {
        site.enabled = v;
        changed = true;
    }
    if req.external_checkin_set {
        site.external_checkin_url = req.external_checkin_url.clone();
        changed = true;
    }
    if let Some(v) = req.is_pinned {
        site.is_pinned = v;
        changed = true;
    }
    if let Some(v) = req.sort_order {
        site.sort_order = v;
        changed = true;
    }
    if let Some(v) = req.global_weight {
        site.global_weight = v;
        changed = true;
    }
    if let Some(v) = &req.custom_header {
        site.custom_header = v.clone();
        changed = true;
    }
    if let Some(v) = &req.route_base_urls {
        site.route_base_urls = v.clone();
        changed = true;
    }
    if let Some(v) = &req.default_route_type {
        site.default_route_type = v.clone();
        changed = true;
    }
    if let Some(v) = &req.tags {
        site.tags = v.clone();
        changed = true;
    }
    if let Some(v) = req.proxy {
        site.proxy = v;
        changed = true;
    }
    if req.site_proxy_set {
        site.site_proxy = req.site_proxy.clone();
        changed = true;
    }
    if let Some(v) = req.use_system_proxy {
        site.use_system_proxy = v;
        changed = true;
    }
    if changed {
        validate_site(&mut site)?;
    } else {
        normalize_site(&mut site);
    }
    sqlx::query("UPDATE sites SET name = ?, platform = ?, base_url = ?, enabled = ?, proxy = ?, site_proxy = ?, use_system_proxy = ?, external_checkin_url = ?, is_pinned = ?, sort_order = ?, global_weight = ?, custom_header = ?, route_base_urls = ?, default_route_type = ?, tags = ?, archived = ?, archived_at = ? WHERE id = ?")
        .bind(&site.name)
        .bind(&site.platform)
        .bind(&site.base_url)
        .bind(site.enabled)
        .bind(site.proxy)
        .bind(&site.site_proxy)
        .bind(site.use_system_proxy)
        .bind(&site.external_checkin_url)
        .bind(site.is_pinned)
        .bind(site.sort_order)
        .bind(site.global_weight)
        .bind(serde_json::to_string(&site.custom_header).unwrap_or_else(|_| "[]".into()))
        .bind(serde_json::to_string(&site.route_base_urls).unwrap_or_else(|_| "[]".into()))
        .bind(&site.default_route_type)
        .bind(serde_json::to_string(&site.tags).unwrap_or_else(|_| "[]".into()))
        .bind(site.archived)
        .bind(site.archived_at.map(format_db_time))
        .bind(site.id)
        .execute(&state.db)
        .await
        .map_err(|e| format!("failed to update site: {e}"))?;
    site_get(state, req.id).await
}

pub async fn site_enabled(state: &AppState, id: i32, enabled: bool) -> Result<(), String> {
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    sqlx::query("UPDATE sites SET enabled = ? WHERE id = ?")
        .bind(enabled)
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("UPDATE site_accounts SET enabled = ? WHERE site_id = ?")
        .bind(enabled)
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    tx.commit().await.map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_del(state: &AppState, id: i32) -> Result<(), String> {
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    let account_ids: Vec<i32> = sqlx::query_scalar("SELECT id FROM site_accounts WHERE site_id = ?")
        .bind(id)
        .fetch_all(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    for aid in &account_ids {
        sqlx::query("DELETE FROM site_channel_bindings WHERE site_account_id = ?")
            .bind(aid)
            .execute(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
        sqlx::query("DELETE FROM site_tokens WHERE site_account_id = ?")
            .bind(aid)
            .execute(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
        sqlx::query("DELETE FROM site_user_groups WHERE site_account_id = ?")
            .bind(aid)
            .execute(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
        sqlx::query("DELETE FROM site_models WHERE site_account_id = ?")
            .bind(aid)
            .execute(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
        sqlx::query("DELETE FROM stats_site_model_hourlies WHERE site_account_id = ?")
            .bind(aid)
            .execute(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
        sqlx::query("DELETE FROM site_accounts WHERE id = ?")
            .bind(aid)
            .execute(&mut *tx)
            .await
            .map_err(|e| e.to_string())?;
    }
    sqlx::query("DELETE FROM sites WHERE id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    tx.commit().await.map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_archive(state: &AppState, id: i32) -> Result<(), String> {
    let now = Utc::now().fixed_offset();
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    sqlx::query("UPDATE sites SET archived = 1, archived_at = ?, enabled = 0 WHERE id = ?")
        .bind(format_db_time(now))
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("UPDATE site_accounts SET enabled = 0 WHERE site_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    tx.commit().await.map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_restore(state: &AppState, id: i32) -> Result<(), String> {
    sqlx::query("UPDATE sites SET archived = 0, archived_at = NULL WHERE id = ?")
        .bind(id)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_account_get(state: &AppState, id: i32) -> Result<SiteAccount, String> {
    let mut account: SiteAccount = sqlx::query_as("SELECT * FROM site_accounts WHERE id = ?")
        .bind(id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "site account not found".to_string())?;
    account.tokens = sqlx::query_as("SELECT * FROM site_tokens WHERE site_account_id = ? ORDER BY id ASC")
        .bind(id)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    account.user_groups = sqlx::query_as("SELECT * FROM site_user_groups WHERE site_account_id = ? ORDER BY id ASC")
        .bind(id)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    account.models = sqlx::query_as("SELECT * FROM site_models WHERE site_account_id = ? ORDER BY id ASC")
        .bind(id)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    account.channel_bindings = sqlx::query_as("SELECT * FROM site_channel_bindings WHERE site_account_id = ? ORDER BY id ASC")
        .bind(id)
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    normalize_site_account(&mut account);
    Ok(account)
}

pub async fn site_account_create(state: &AppState, account: &mut SiteAccount) -> Result<(), String> {
    validate_site_account(account)?;
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO site_accounts(site_id, name, credential_type, username, password, access_token, api_key, refresh_token, token_expires_at, platform_user_id, account_proxy, enabled, auto_sync, auto_checkin, random_checkin, checkin_interval_hours, checkin_random_window_minutes, balance, balance_used, today_income, last_sync_status, last_checkin_status, last_sync_message, last_checkin_message) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, 'idle', 'idle', '', '') RETURNING id",
    )
    .bind(account.site_id)
    .bind(&account.name)
    .bind(&account.credential_type)
    .bind(&account.username)
    .bind(&account.password)
    .bind(&account.access_token)
    .bind(&account.api_key)
    .bind(&account.refresh_token)
    .bind(account.token_expires_at)
    .bind(account.platform_user_id)
    .bind(&account.account_proxy)
    .bind(account.enabled)
    .bind(account.auto_sync)
    .bind(account.auto_checkin)
    .bind(account.random_checkin)
    .bind(account.checkin_interval_hours)
    .bind(account.checkin_random_window_minutes)
    .fetch_one(&state.db)
    .await
    .map_err(|e| format!("create site account: {e}"))?;
    account.id = id as i32;
    Ok(())
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteAccountUpdateRequest {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub credential_type: Option<String>,
    #[serde(default)]
    pub username: Option<String>,
    #[serde(default)]
    pub password: Option<String>,
    #[serde(default)]
    pub access_token: Option<String>,
    #[serde(default)]
    pub api_key: Option<String>,
    #[serde(default)]
    pub refresh_token: Option<String>,
    #[serde(default)]
    pub token_expires_at: Option<i64>,
    #[serde(default)]
    pub platform_user_id: Option<i32>,
    #[serde(skip)]
    pub platform_user_id_set: bool,
    #[serde(default)]
    pub account_proxy: Option<String>,
    #[serde(skip)]
    pub account_proxy_set: bool,
    #[serde(default)]
    pub enabled: Option<bool>,
    #[serde(default)]
    pub auto_sync: Option<bool>,
    #[serde(default)]
    pub auto_checkin: Option<bool>,
    #[serde(default)]
    pub random_checkin: Option<bool>,
    #[serde(default)]
    pub checkin_interval_hours: Option<i32>,
    #[serde(default)]
    pub checkin_random_window_minutes: Option<i32>,
}

impl SiteAccountUpdateRequest {
    pub fn from_value(v: &serde_json::Value) -> Result<Self, String> {
        let mut req: SiteAccountUpdateRequest =
            serde_json::from_value(v.clone()).map_err(|e| format!("invalid site account update: {e}"))?;
        if let Some(obj) = v.as_object() {
            req.platform_user_id_set = obj.contains_key("platform_user_id");
            req.account_proxy_set = obj.contains_key("account_proxy");
        }
        Ok(req)
    }
}

pub async fn site_account_update(
    state: &AppState,
    req: &SiteAccountUpdateRequest,
) -> Result<SiteAccount, String> {
    let mut account: SiteAccount = sqlx::query_as("SELECT * FROM site_accounts WHERE id = ?")
        .bind(req.id)
        .fetch_optional(&state.db)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "site account not found".to_string())?;
    let mut changed = false;
    macro_rules! set_field {
        ($field:ident) => {
            if let Some(v) = &req.$field {
                account.$field = v.clone();
                changed = true;
            }
        };
    }
    set_field!(name);
    set_field!(credential_type);
    set_field!(username);
    set_field!(password);
    set_field!(access_token);
    set_field!(api_key);
    set_field!(refresh_token);
    if let Some(v) = req.token_expires_at {
        account.token_expires_at = v;
        changed = true;
    }
    if req.platform_user_id_set {
        account.platform_user_id = req.platform_user_id;
        changed = true;
    }
    if req.account_proxy_set {
        account.account_proxy = req.account_proxy.clone();
        changed = true;
    }
    if let Some(v) = req.enabled {
        account.enabled = v;
        changed = true;
    }
    if let Some(v) = req.auto_sync {
        account.auto_sync = v;
        changed = true;
    }
    if let Some(v) = req.auto_checkin {
        account.auto_checkin = v;
        changed = true;
    }
    if let Some(v) = req.random_checkin {
        account.random_checkin = v;
        changed = true;
    }
    if let Some(v) = req.checkin_interval_hours {
        account.checkin_interval_hours = v;
        changed = true;
    }
    if let Some(v) = req.checkin_random_window_minutes {
        account.checkin_random_window_minutes = v;
        changed = true;
    }
    if changed {
        validate_site_account(&mut account)?;
    } else {
        normalize_site_account(&mut account);
    }
    sqlx::query("UPDATE site_accounts SET name = ?, credential_type = ?, username = ?, password = ?, access_token = ?, api_key = ?, refresh_token = ?, token_expires_at = ?, platform_user_id = ?, account_proxy = ?, enabled = ?, auto_sync = ?, auto_checkin = ?, random_checkin = ?, checkin_interval_hours = ?, checkin_random_window_minutes = ? WHERE id = ?")
        .bind(&account.name)
        .bind(&account.credential_type)
        .bind(&account.username)
        .bind(&account.password)
        .bind(&account.access_token)
        .bind(&account.api_key)
        .bind(&account.refresh_token)
        .bind(account.token_expires_at)
        .bind(account.platform_user_id)
        .bind(&account.account_proxy)
        .bind(account.enabled)
        .bind(account.auto_sync)
        .bind(account.auto_checkin)
        .bind(account.random_checkin)
        .bind(account.checkin_interval_hours)
        .bind(account.checkin_random_window_minutes)
        .bind(account.id)
        .execute(&state.db)
        .await
        .map_err(|e| format!("failed to update site account: {e}"))?;
    site_account_get(state, req.id).await
}

pub async fn site_account_enabled(state: &AppState, id: i32, enabled: bool) -> Result<(), String> {
    sqlx::query("UPDATE site_accounts SET enabled = ? WHERE id = ?")
        .bind(enabled)
        .bind(id)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_account_del(state: &AppState, id: i32) -> Result<(), String> {
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM site_channel_bindings WHERE site_account_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM site_tokens WHERE site_account_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM site_user_groups WHERE site_account_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM site_models WHERE site_account_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM stats_site_model_hourlies WHERE site_account_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    sqlx::query("DELETE FROM site_accounts WHERE id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| e.to_string())?;
    tx.commit().await.map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_available_models(state: &AppState, site_id: i32) -> Result<Vec<String>, String> {
    let rows: Vec<(String,)> = sqlx::query_as(
        "SELECT sm.model_name FROM site_models sm JOIN site_accounts sa ON sa.id = sm.site_account_id WHERE sa.site_id = ? AND sm.disabled = 0",
    )
    .bind(site_id)
    .fetch_all(&state.db)
    .await
    .map_err(|e| e.to_string())?;
    let mut seen = HashSet::new();
    let mut models = Vec::new();
    for (name,) in rows {
        let trimmed = name.trim().to_string();
        if trimmed.is_empty() || !seen.insert(trimmed.clone()) {
            continue;
        }
        models.push(trimmed);
    }
    models.sort();
    Ok(models)
}

#[allow(clippy::too_many_arguments)]
pub async fn site_model_route_update(
    state: &AppState,
    account_id: i32,
    group_key: &str,
    model_name: &str,
    route_type: &str,
    source: &str,
    manual_override: bool,
    route_raw_payload: &str,
) -> Result<(), String> {
    let now = Utc::now().fixed_offset();
    sqlx::query("UPDATE site_models SET route_type = ?, route_source = ?, manual_override = ?, route_raw_payload = ?, route_updated_at = ? WHERE site_account_id = ? AND group_key = ? AND model_name = ?")
        .bind(normalize_model_route_type(route_type))
        .bind(source)
        .bind(manual_override)
        .bind(route_raw_payload.trim())
        .bind(format_db_time(now))
        .bind(account_id)
        .bind(normalize_group_key(group_key))
        .bind(model_name.trim())
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

pub async fn site_model_disabled_update(
    state: &AppState,
    account_id: i32,
    group_key: &str,
    model_name: &str,
    disabled: bool,
) -> Result<(), String> {
    sqlx::query("UPDATE site_models SET disabled = ? WHERE site_account_id = ? AND group_key = ? AND model_name = ?")
        .bind(disabled)
        .bind(account_id)
        .bind(normalize_group_key(group_key))
        .bind(model_name.trim())
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

// ---------------------------------------------------------------------------
// Batch operations
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Deserialize)]
pub struct SiteBatchRequest {
    #[serde(default)]
    pub ids: Vec<i32>,
    #[serde(default)]
    pub action: String,
}

#[derive(Debug, Clone, Serialize)]
pub struct SiteBatchFailure {
    pub id: i32,
    pub message: String,
}

#[derive(Debug, Clone, Default, Serialize)]
pub struct SiteBatchResult {
    pub success_ids: Vec<i32>,
    pub failed_items: Vec<SiteBatchFailure>,
}

pub async fn site_batch_apply(
    state: &AppState,
    req: &SiteBatchRequest,
) -> Result<(SiteBatchResult, Vec<i32>), String> {
    let mut result = SiteBatchResult::default();
    for id in &req.ids {
        let res: Result<(), String> = match req.action.as_str() {
            "enable" => site_enabled(state, *id, true).await,
            "disable" => site_enabled(state, *id, false).await,
            "delete" => crate::sitesync::delete_site(state, *id).await,
            other => Err(format!("invalid action: {other}")),
        };
        match res {
            Ok(()) => result.success_ids.push(*id),
            Err(e) => result.failed_items.push(SiteBatchFailure { id: *id, message: e }),
        }
    }
    let affected = if req.action == "enable" || req.action == "disable" {
        result.success_ids.clone()
    } else {
        Vec::new()
    };
    Ok((result, affected))
}

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SiteBatchEditRequest {
    #[serde(default)]
    pub ids: Vec<i32>,
    #[serde(default)]
    pub add_tags: Vec<String>,
    #[serde(default)]
    pub remove_tags: Vec<String>,
    #[serde(default)]
    pub upserts: Vec<CustomHeader>,
    #[serde(default)]
    pub delete_keys: Vec<String>,
}

pub fn merge_headers(
    existing: &[CustomHeader],
    upserts: &[CustomHeader],
    delete_keys: &[String],
) -> Vec<CustomHeader> {
    let mut order: Vec<String> = Vec::new();
    let mut by_lower: HashMap<String, CustomHeader> = HashMap::new();
    let mut put = |key: &str, value: &str| {
        let k = key.trim();
        if k.is_empty() {
            return;
        }
        let lk = k.to_ascii_lowercase();
        if let Some(cur) = by_lower.get_mut(&lk) {
            cur.header_value = value.to_string();
            return;
        }
        order.push(lk.clone());
        by_lower.insert(
            lk,
            CustomHeader {
                header_key: k.to_string(),
                header_value: value.to_string(),
            },
        );
    };
    for h in existing {
        put(&h.header_key, &h.header_value);
    }
    for u in upserts {
        put(&u.header_key, u.header_value.trim());
    }
    for dk in delete_keys {
        let lk = dk.trim().to_ascii_lowercase();
        if !lk.is_empty() {
            by_lower.remove(&lk);
        }
    }
    order
        .into_iter()
        .filter_map(|lk| by_lower.remove(&lk))
        .collect()
}

pub async fn site_batch_edit(
    state: &AppState,
    req: &SiteBatchEditRequest,
) -> Result<(SiteBatchResult, Vec<i32>), String> {
    let add_tags = normalize_tags(&req.add_tags);
    let remove_tags = normalize_tags(&req.remove_tags);
    validate_tags(&add_tags)?;
    let edit_tags = !add_tags.is_empty() || !remove_tags.is_empty();
    let edit_header = !req.upserts.is_empty() || !req.delete_keys.is_empty();
    if !edit_tags && !edit_header {
        return Err("nothing to edit".into());
    }
    let removed: HashSet<String> = remove_tags.into_iter().collect();
    let mut result = SiteBatchResult::default();
    let mut affected = Vec::new();
    for id in &req.ids {
        let site_res: Result<Site, String> = sqlx::query_as("SELECT * FROM sites WHERE id = ?")
            .bind(id)
            .fetch_optional(&state.db)
            .await
            .map_err(|e| e.to_string())
            .and_then(|o| o.ok_or_else(|| "site not found".to_string()));
        let mut site = match site_res {
            Ok(s) => s,
            Err(e) => {
                result.failed_items.push(SiteBatchFailure { id: *id, message: e });
                continue;
            }
        };
        if edit_tags {
            let mut tags: Vec<String> = site
                .tags
                .iter()
                .filter(|t| !removed.contains(t.as_str()))
                .cloned()
                .collect();
            for t in &add_tags {
                if !removed.contains(t) && !tags.contains(t) {
                    tags.push(t.clone());
                }
            }
            site.tags = normalize_tags(&tags);
        }
        if edit_header {
            site.custom_header = merge_headers(&site.custom_header, &req.upserts, &req.delete_keys);
        }
        let res = async {
            validate_site(&mut site)?;
            sqlx::query("UPDATE sites SET tags = ?, custom_header = ? WHERE id = ?")
                .bind(serde_json::to_string(&site.tags).unwrap_or_else(|_| "[]".into()))
                .bind(serde_json::to_string(&site.custom_header).unwrap_or_else(|_| "[]".into()))
                .bind(site.id)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
            Ok::<(), String>(())
        }
        .await;
        match res {
            Ok(()) => {
                result.success_ids.push(*id);
                if edit_header {
                    affected.push(*id);
                }
            }
            Err(e) => result.failed_items.push(SiteBatchFailure { id: *id, message: e }),
        }
    }
    Ok((result, affected))
}

// ---------------------------------------------------------------------------
// Detection (mirrors internal/sitesync/detect.go)
// ---------------------------------------------------------------------------

pub async fn detect_platform(state: &AppState, raw_url: &str) -> Result<(String, String), String> {
    let normalized = raw_url.trim().trim_end_matches('/').to_string();
    if normalized.is_empty() {
        return Err("url is empty".into());
    }
    let lowered = normalized.to_ascii_lowercase();
    let url_hints: &[(&str, &str)] = &[
        ("api.openai.com", "openai_chat"),
        ("api.anthropic.com", "anthropic"),
        ("anthropic.com/v1", "anthropic"),
        ("generativelanguage.googleapis.com", "gemini"),
        ("googleapis.com/v1beta/openai", "gemini"),
    ];
    for (pattern, route) in url_hints {
        if lowered.contains(pattern) {
            return Ok(("api".into(), (*route).into()));
        }
    }
    let client = state.rhttp.direct().map_err(|e| e.to_string())?;
    // Page title detection.
    if let Ok(Some(platform)) = detect_by_page_title(&client, &normalized).await {
        return Ok((platform, String::new()));
    }
    if let Ok(Some(platform)) = detect_by_status_endpoint(&client, &normalized).await {
        return Ok((platform, String::new()));
    }
    Err(format!("could not detect platform for {normalized}"))
}

const TITLE_PLATFORM_HINTS: &[(&str, &str)] = &[
    ("anyrouter", "anyrouter"),
    ("agent router", "agentrouter"),
    ("done hub", "done-hub"),
    ("donehub", "done-hub"),
    ("one hub", "one-hub"),
    ("onehub", "one-hub"),
    ("sub2api", "sub2api"),
    ("new api", "new-api"),
    ("newapi", "new-api"),
    ("one api", "one-api"),
    ("oneapi", "one-api"),
];

async fn detect_by_page_title(client: &reqwest::Client, base_url: &str) -> Result<Option<String>, String> {
    let resp = tokio::time::timeout(
        std::time::Duration::from_secs(10),
        client
            .get(base_url)
            .header(reqwest::header::USER_AGENT, "Mozilla/5.0 (compatible; Octopus/1.0)")
            .header(reqwest::header::ACCEPT, "text/html, */*")
            .send(),
    )
    .await
    .map_err(|_| "timeout".to_string())?
    .map_err(|e| e.to_string())?;
    let body = resp.text().await.map_err(|e| e.to_string())?;
    let body: String = body.chars().take(64 * 1024).collect();
    Ok(match_title_platform(&body))
}

fn match_title_platform(html: &str) -> Option<String> {
    let lowered = html.to_ascii_lowercase();
    let title_start = lowered.find("<title")?;
    let title_content_start = lowered[title_start..].find('>')?;
    let title_end = lowered[title_start + title_content_start..].find("</title>")?;
    let title = &lowered[title_start + title_content_start + 1..title_start + title_content_start + title_end];
    for (keyword, platform) in TITLE_PLATFORM_HINTS {
        if title.contains(keyword) {
            return Some((*platform).to_string());
        }
    }
    for (keyword, platform) in TITLE_PLATFORM_HINTS {
        if lowered.contains(keyword) {
            return Some((*platform).to_string());
        }
    }
    None
}

async fn detect_by_status_endpoint(
    client: &reqwest::Client,
    base_url: &str,
) -> Result<Option<String>, String> {
    let status_url = format!("{}/api/status", base_url.trim_end_matches('/'));
    let resp = tokio::time::timeout(
        std::time::Duration::from_secs(10),
        client
            .get(&status_url)
            .header(reqwest::header::ACCEPT, "application/json")
            .send(),
    )
    .await
    .map_err(|_| "timeout".to_string())?
    .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Ok(None);
    }
    let body = resp.text().await.unwrap_or_default();
    let body: String = body.chars().take(16 * 1024).collect();
    let lowered = body.to_ascii_lowercase();
    for (keyword, platform) in TITLE_PLATFORM_HINTS {
        if lowered.contains(keyword) {
            return Ok(Some((*platform).to_string()));
        }
    }
    if lowered.contains("\"success\"") || lowered.contains("\"data\"") {
        return Ok(Some("new-api".into()));
    }
    Ok(None)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn normalizes_site_and_validates() {
        let mut site = Site {
            id: 0,
            name: "  My Site  ".into(),
            platform: "claude".into(),
            base_url: "https://Example.com/".into(),
            enabled: true,
            proxy: false,
            site_proxy: Some("  ".into()),
            use_system_proxy: false,
            external_checkin_url: None,
            is_pinned: false,
            sort_order: -1,
            global_weight: 0.0,
            custom_header: vec![],
            route_base_urls: vec![],
            default_route_type: String::new(),
            tags: vec![" a ".into(), "a".into(), "".into()],
            archived: false,
            archived_at: None,
            accounts: vec![],
        };
        normalize_site(&mut site);
        assert_eq!(site.name, "My Site");
        assert_eq!(site.platform, "api");
        assert_eq!(site.default_route_type, "anthropic");
        assert_eq!(site.base_url, "https://Example.com");
        assert!(site.site_proxy.is_none());
        assert_eq!(site.global_weight, 1.0);
        assert_eq!(site.sort_order, 0);
        assert_eq!(site.tags, vec!["a"]);
        assert!(validate_site(&mut site).is_ok());
        site.base_url = "ftp://x".into();
        assert!(validate_site(&mut site).is_err());
    }

    #[test]
    fn token_masking_rules() {
        assert!(!is_masked_site_token_value("sk-abc"));
        assert!(is_masked_site_token_value("sk-abc***xyz"));
        assert!(is_masked_site_token_value("sk-••••"));
        assert_eq!(normalize_token_value_status("ready", "sk-***"), "masked_pending");
        assert_eq!(normalize_token_value_status("masked_pending", "sk-abc"), "ready");
        assert!(site_masked_token_matches("sk-abcdefghijkl", "sk-ab****kl"));
        assert!(site_masked_token_matches("abcdef123456", "abc****456"));
        assert!(!site_masked_token_matches("sk-abcdef", "sk-zzz****456"));
        assert!(site_masked_token_matches("plain", "plain"));
    }

    #[test]
    fn route_types_and_binding_keys() {
        assert_eq!(route_type_to_protocol("openai_chat"), Some(2));
        assert_eq!(route_type_to_protocol("openai_response"), Some(4));
        assert_eq!(route_type_to_protocol("anthropic"), Some(8));
        assert_eq!(route_type_to_protocol("gemini"), None);
        assert_eq!(route_type_to_protocol("openai_embedding"), None);
        assert_eq!(infer_model_route_type("claude-opus-4"), "anthropic");
        assert_eq!(infer_model_route_type("gemini-3-pro"), "gemini");
        assert_eq!(infer_model_route_type("text-embedding-3"), "openai_embedding");
        assert_eq!(infer_model_route_type("gpt-5"), "openai_chat");
        assert_eq!(compose_binding_key("g1", "anthropic", true), "g1::anthropic");
        assert_eq!(compose_binding_key("g1", "openai_chat", false), "g1");
        assert_eq!(parse_binding_key("g1::openai-response"), ("g1".into(), "openai_response".into()));
        assert_eq!(parse_binding_key("g1"), ("g1".into(), "openai_chat".into()));
        assert_eq!(compact_route_type_name("openai_response"), "Response");
        assert_eq!(route_type_suffix("openai_embedding"), "openai-embedding");
        assert!(should_split_routes("new-api"));
        assert!(!should_split_routes("api"));
    }

    #[test]
    fn merges_headers_case_insensitively() {
        let existing = vec![CustomHeader { header_key: "X-Foo".into(), header_value: "1".into() }];
        let upserts = vec![
            CustomHeader { header_key: "x-foo".into(), header_value: " 2 ".into() },
            CustomHeader { header_key: "New".into(), header_value: "v".into() },
            CustomHeader { header_key: "Del".into(), header_value: "d".into() },
        ];
        let merged = merge_headers(&existing, &upserts, &["del".to_string()]);
        assert_eq!(merged.len(), 2);
        assert_eq!(merged[0].header_key, "X-Foo");
        assert_eq!(merged[0].header_value, "2");
        assert_eq!(merged[1].header_key, "New");
    }

    #[test]
    fn title_platform_detection() {
        assert_eq!(match_title_platform("<html><head><title>New API</title></head></html>"), Some("new-api".into()));
        assert_eq!(match_title_platform("<html><title>Sub2API</title></html>"), Some("sub2api".into()));
        assert_eq!(match_title_platform("<html><title>hello</title></html>"), None);
        assert_eq!(match_title_platform("no title tag"), None);
    }
}
