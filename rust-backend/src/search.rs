//! Unified web search API backed by Tavily.
//!
//! The search route is intentionally provider-neutral for callers: OctoNexus
//! owns the upstream keys, rotates them round-robin and fails over to the next
//! key when one account is rejected, rate-limited or out of quota.

use std::sync::atomic::Ordering;
use std::time::Duration;

use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::settings;
use crate::state::AppState;

pub const PROVIDER: &str = "tavily";
const MAX_RESULTS_LIMIT: usize = 20;
const DEFAULT_TIMEOUT_SECS: u64 = 20;

#[derive(Debug, Clone, Default, Deserialize)]
pub struct SearchRequest {
    pub query: String,
    pub max_results: Option<usize>,
    pub search_depth: Option<String>,
    pub topic: Option<String>,
    pub include_domains: Vec<String>,
    pub exclude_domains: Vec<String>,
    pub days: Option<i64>,
    pub include_answer: Option<bool>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct SearchResult {
    pub title: String,
    pub url: String,
    pub content: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub score: Option<f64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub published_date: Option<String>,
}

#[derive(Debug, Clone)]
pub struct SearchError {
    pub status: u16,
    pub message: String,
}

impl SearchError {
    fn bad_request(message: impl Into<String>) -> Self {
        Self {
            status: 400,
            message: message.into(),
        }
    }

    fn unavailable(message: impl Into<String>) -> Self {
        Self {
            status: 503,
            message: message.into(),
        }
    }

    fn upstream(message: impl Into<String>) -> Self {
        Self {
            status: 502,
            message: message.into(),
        }
    }
}

pub fn enabled(state: &AppState) -> bool {
    state
        .setting_get_bool(settings::KEY_SEARCH_API_ENABLED)
        .unwrap_or(true)
}

pub fn force_replace(state: &AppState) -> bool {
    state
        .setting_get_bool(settings::KEY_SEARCH_API_FORCE_REPLACE)
        .unwrap_or(true)
}

pub fn max_rounds(state: &AppState) -> usize {
    state
        .setting_get_int(settings::KEY_SEARCH_API_MAX_ROUNDS)
        .ok()
        .and_then(|v| usize::try_from(v).ok())
        .filter(|v| (1..=12).contains(v))
        .unwrap_or(6)
}

pub fn configured_keys(state: &AppState) -> Vec<String> {
    let raw = state
        .setting_get_string(settings::KEY_SEARCH_API_KEYS)
        .unwrap_or_default();
    let raw = if raw.trim().is_empty() {
        std::env::var("TAVILY_API_KEYS")
            .or_else(|_| std::env::var("TAVILY_API_KEY"))
            .unwrap_or_default()
    } else {
        raw
    };
    split_keys(&raw)
}

pub fn tool_aliases(state: &AppState) -> Vec<String> {
    let raw = state
        .setting_get_string(settings::KEY_SEARCH_API_TOOL_ALIASES)
        .unwrap_or_default();
    let raw = if raw.trim().is_empty() {
        settings::DEFAULT_SEARCH_API_TOOL_ALIASES.to_string()
    } else {
        raw
    };
    split_keys(&raw)
}

pub fn split_keys(raw: &str) -> Vec<String> {
    raw.split(|c: char| c == ',' || c == ';' || c.is_whitespace())
        .map(str::trim)
        .filter(|key| !key.is_empty())
        .map(str::to_string)
        .collect()
}

fn default_max_results(state: &AppState) -> usize {
    state
        .setting_get_int(settings::KEY_SEARCH_API_MAX_RESULTS)
        .ok()
        .and_then(|v| usize::try_from(v).ok())
        .unwrap_or(5)
        .clamp(1, MAX_RESULTS_LIMIT)
}

fn base_url(state: &AppState) -> String {
    state
        .setting_get_string(settings::KEY_SEARCH_API_BASE_URL)
        .ok()
        .map(|v| v.trim().to_string())
        .filter(|v| !v.is_empty())
        .unwrap_or_else(|| settings::DEFAULT_SEARCH_API_BASE_URL.to_string())
}

/// Parse a JSON request body for `/v1/search` (accepts common aliases).
pub fn parse_request_value(body: &Value) -> Result<SearchRequest, SearchError> {
    if let Some(text) = body.as_str() {
        let query = text.trim().to_string();
        if query.is_empty() {
            return Err(SearchError::bad_request("query is required"));
        }
        return Ok(SearchRequest {
            query,
            ..Default::default()
        });
    }
    let Some(obj) = body.as_object() else {
        return Err(SearchError::bad_request("request body must be a JSON object"));
    };
    let mut query = obj
        .get("query")
        .or_else(|| obj.get("q"))
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim()
        .to_string();
    if query.is_empty() {
        if let Some(input) = obj.get("input") {
            query = query_from_input(input);
        }
    }
    if query.is_empty() {
        if let Some(messages) = obj.get("messages") {
            query = query_from_messages(messages);
        }
    }
    if query.is_empty() {
        for key in ["prompt", "text", "search_query", "query_text", "queryText"] {
            if let Some(text) = obj.get(key).and_then(Value::as_str) {
                let trimmed = text.trim();
                if !trimmed.is_empty() {
                    query = trimmed.to_string();
                    break;
                }
            }
        }
    }
    if query.is_empty() {
        return Err(SearchError::bad_request("query is required"));
    }
    // Tool-call shaped bodies (`{"name": "web_search", "input": {...}}`) keep
    // their search options inside `input`; fall back to that object when the
    // top level does not carry a given field.
    let nested_input = obj.get("input").and_then(Value::as_object);
    let pick = |keys: &[&str]| -> Option<&Value> {
        keys.iter().find_map(|key| {
            obj.get(*key)
                .or_else(|| nested_input.and_then(|inner| inner.get(*key)))
        })
    };
    let max_results = pick(&[
        "max_results",
        "maxResults",
        "count",
        "limit",
        "num_results",
        "top_k",
        "k",
    ])
    .and_then(value_as_usize);
    let search_depth = pick(&["search_depth", "searchDepth"])
        .and_then(Value::as_str)
        .map(str::to_string);
    let topic = pick(&["topic"]).and_then(Value::as_str).map(str::to_string);
    let include_domains = pick(&[
        "include_domains",
        "includeDomains",
        "allowed_domains",
        "allowedDomains",
        "include_sites",
    ])
    .map(parse_string_list)
    .unwrap_or_default();
    let exclude_domains = pick(&[
        "exclude_domains",
        "excludeDomains",
        "blocked_domains",
        "blockedDomains",
        "exclude_sites",
    ])
    .map(parse_string_list)
    .unwrap_or_default();
    let days = pick(&[
        "days",
        "recency_days",
        "recencyDays",
        "recent_days",
        "time_range",
    ])
    .and_then(parse_days_value);
    let include_answer = pick(&["include_answer"]).and_then(Value::as_bool);
    Ok(SearchRequest {
        query,
        max_results,
        search_depth,
        topic,
        include_domains,
        exclude_domains,
        days,
        include_answer,
    })
}

fn query_from_input(value: &Value) -> String {
    match value {
        Value::String(text) => text.trim().to_string(),
        Value::Array(items) => items
            .iter()
            .rev()
            .find_map(|item| {
                let role = item.get("role").and_then(Value::as_str).unwrap_or("");
                let is_message = item.get("type").and_then(Value::as_str) == Some("message");
                if role != "user" && !is_message {
                    return None;
                }
                let content = item.get("content").unwrap_or(item);
                let text = value_text(content);
                let trimmed = text.trim();
                if trimmed.is_empty() {
                    None
                } else {
                    Some(trimmed.to_string())
                }
            })
            .unwrap_or_default(),
        Value::Object(map) => {
            if let Some(text) = map
                .get("query")
                .or_else(|| map.get("q"))
                .or_else(|| map.get("text"))
                .or_else(|| map.get("content"))
                .and_then(Value::as_str)
            {
                let trimmed = text.trim();
                if !trimmed.is_empty() {
                    return trimmed.to_string();
                }
            }
            if let Some(inner) = map.get("input") {
                let text = query_from_input(inner);
                if !text.is_empty() {
                    return text;
                }
            }
            value_text(value).trim().to_string()
        }
        _ => String::new(),
    }
}

fn query_from_messages(messages: &Value) -> String {
    messages
        .as_array()
        .and_then(|items| {
            items.iter().rev().find_map(|item| {
                let role = item.get("role").and_then(Value::as_str).unwrap_or("");
                if role != "user" {
                    return None;
                }
                let text = value_text(item.get("content").unwrap_or(&Value::Null));
                let trimmed = text.trim();
                if trimmed.is_empty() {
                    None
                } else {
                    Some(trimmed.to_string())
                }
            })
        })
        .unwrap_or_default()
}

fn value_text(value: &Value) -> String {
    match value {
        Value::String(text) => text.clone(),
        Value::Array(parts) => parts
            .iter()
            .filter_map(|part| {
                part.get("text")
                    .or_else(|| part.get("content"))
                    .and_then(Value::as_str)
                    .map(str::to_string)
            })
            .collect::<Vec<_>>()
            .join("\n"),
        Value::Object(map) => map
            .get("text")
            .or_else(|| map.get("content"))
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_string(),
        _ => String::new(),
    }
}

fn value_as_usize(value: &Value) -> Option<usize> {
    value
        .as_u64()
        .and_then(|v| usize::try_from(v).ok())
        .or_else(|| value.as_str().and_then(|s| s.trim().parse::<usize>().ok()))
}

/// Parse a recency window: positive integers (days) or common aliases such as
/// `week` / `month` / `year` (also `7d`, `24h`, `today`).
pub fn parse_days_value(value: &Value) -> Option<i64> {
    if let Some(n) = value.as_i64() {
        return (n > 0).then_some(n.min(365));
    }
    if let Some(n) = value.as_u64() {
        return (n > 0).then_some((n as i64).min(365));
    }
    let text = value.as_str()?.trim().to_ascii_lowercase();
    if let Ok(n) = text.parse::<i64>() {
        return (n > 0).then_some(n.min(365));
    }
    match text.as_str() {
        "day" | "today" | "24h" | "1d" => Some(1),
        "week" | "7d" => Some(7),
        "month" | "30d" => Some(30),
        "year" | "365d" => Some(365),
        _ => None,
    }
}

fn parse_string_list(value: &Value) -> Vec<String> {
    match value {
        Value::Array(items) => items
            .iter()
            .filter_map(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
            .collect(),
        Value::String(text) => text
            .split(',')
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
            .collect(),
        _ => Vec::new(),
    }
}

/// Execute a search through the unified provider, rotating across configured keys.
pub async fn search(state: &AppState, request: &SearchRequest) -> Result<Value, SearchError> {
    if !enabled(state) {
        return Err(SearchError::unavailable("search API is disabled"));
    }
    execute_search(state, request).await
}

/// Run a one-off search for the settings page connection test. Unlike `search`
/// it does not require `search_api_enabled`, so keys and endpoint can be
/// verified before turning unified search on.
pub async fn test_connection(state: &AppState, query: &str) -> Result<Value, SearchError> {
    let request = SearchRequest {
        query: query.to_string(),
        ..Default::default()
    };
    execute_search(state, &request).await
}

async fn execute_search(state: &AppState, request: &SearchRequest) -> Result<Value, SearchError> {
    let query = request.query.trim();
    if query.is_empty() {
        return Err(SearchError::bad_request("query is required"));
    }
    let keys = configured_keys(state);
    if keys.is_empty() {
        return Err(SearchError::unavailable(
            "search API is not configured: set search_api_keys or TAVILY_API_KEYS",
        ));
    }
    let max_results = request
        .max_results
        .unwrap_or_else(|| default_max_results(state))
        .clamp(1, MAX_RESULTS_LIMIT);
    let search_depth = match request.search_depth.as_deref().map(str::trim) {
        Some("advanced") => "advanced",
        Some("") | None | Some("basic") => "basic",
        Some(other) => {
            return Err(SearchError::bad_request(format!(
                "unsupported search_depth: {other}"
            )))
        }
    };
    let topic = match request.topic.as_deref().map(str::trim) {
        Some("news") => "news",
        Some("finance") => "finance",
        Some("") | None | Some("general") => "general",
        Some(other) => return Err(SearchError::bad_request(format!("unsupported topic: {other}"))),
    };
    let include_domains: Vec<String> = request
        .include_domains
        .iter()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .collect();
    let exclude_domains: Vec<String> = request
        .exclude_domains
        .iter()
        .map(|s| s.trim().to_string())
        .filter(|s| !s.is_empty())
        .collect();
    let mut payload = json!({
        "query": query,
        "search_depth": search_depth,
        "max_results": max_results,
        "topic": topic,
        "include_answer": request.include_answer.unwrap_or(false),
        "include_raw_content": false,
        "include_published_date": true,
    });
    if let Some(obj) = payload.as_object_mut() {
        if !include_domains.is_empty() {
            obj.insert("include_domains".into(), json!(include_domains));
        }
        if !exclude_domains.is_empty() {
            obj.insert("exclude_domains".into(), json!(exclude_domains));
        }
        if let Some(days) = request.days.filter(|d| *d > 0) {
            obj.insert("days".into(), json!(days.min(365)));
        }
    }

    let url = base_url(state);
    let proxy_url = state
        .setting_get_string(settings::KEY_PROXY_URL)
        .unwrap_or_default();
    let timeout = Duration::from_secs(DEFAULT_TIMEOUT_SECS);
    let start = state.search_key_cursor.fetch_add(1, Ordering::Relaxed) % keys.len();
    let mut last_error = String::from("search request failed");
    for offset in 0..keys.len() {
        let key = &keys[(start + offset) % keys.len()];
        match tavily_request(state, &url, &proxy_url, key, &payload, timeout).await {
            Ok(body) => return Ok(normalize_response(query, &body, request.include_answer.unwrap_or(false))),
            Err(TavilyFailure::Key(message)) => {
                last_error = message;
                continue;
            }
            Err(TavilyFailure::Fatal(message)) => {
                return Err(SearchError::upstream(message));
            }
        }
    }
    Err(SearchError::upstream(last_error))
}

/// Convenience wrapper for relay tool calls: returns normalized search results.
pub async fn search_results(
    state: &AppState,
    request: &SearchRequest,
) -> Result<(String, Vec<SearchResult>), SearchError> {
    let value = search(state, request).await?;
    let results = value
        .get("results")
        .cloned()
        .and_then(|v| serde_json::from_value::<Vec<SearchResult>>(v).ok())
        .unwrap_or_default();
    Ok((request.query.clone(), results))
}

fn normalize_response(query: &str, body: &Value, include_answer: bool) -> Value {
    let mut results = Vec::new();
    if let Some(items) = body.get("results").and_then(Value::as_array) {
        for item in items {
            let Some(obj) = item.as_object() else {
                continue;
            };
            let url = obj
                .get("url")
                .and_then(Value::as_str)
                .unwrap_or("")
                .trim()
                .to_string();
            if url.is_empty() {
                continue;
            }
            let title = obj
                .get("title")
                .and_then(Value::as_str)
                .unwrap_or("")
                .trim()
                .to_string();
            let content = obj
                .get("content")
                .and_then(Value::as_str)
                .unwrap_or("")
                .trim()
                .to_string();
            let score = obj.get("score").and_then(Value::as_f64);
            let published_date = obj
                .get("published_date")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_string);
            results.push(SearchResult {
                title,
                url,
                content,
                score,
                published_date,
            });
        }
    }
    let results_alias = Value::Array(
        results
            .iter()
            .filter_map(|result| serde_json::to_value(result).ok())
            .collect(),
    );
    let mut out = json!({
        "object": "search",
        "provider": PROVIDER,
        "query": query,
        "results": results_alias,
        "sources": results,
    });
    if include_answer {
        if let Some(answer) = body.get("answer").filter(|v| !v.is_null()) {
            if let Some(obj) = out.as_object_mut() {
                obj.insert("answer".into(), answer.clone());
            }
        }
    }
    out
}

enum TavilyFailure {
    /// Account-specific failure: try the next key.
    Key(String),
    /// Request/response problem that another key will not fix.
    Fatal(String),
}

async fn tavily_request(
    state: &AppState,
    url: &str,
    proxy_url: &str,
    key: &str,
    payload: &Value,
    timeout: Duration,
) -> Result<Value, TavilyFailure> {
    let direct = state
        .rhttp
        .direct()
        .map_err(|e| TavilyFailure::Fatal(format!("build HTTP client: {e}")))?;
    match send_tavily(&direct, url, key, payload, timeout).await {
        Ok(value) => Ok(value),
        Err(TavilyFailure::Fatal(message)) if message.starts_with("network:") => {
            if proxy_url.trim().is_empty() {
                return Err(TavilyFailure::Fatal(message));
            }
            let proxy = state
                .rhttp
                .system(proxy_url)
                .map_err(|e| TavilyFailure::Fatal(format!("build proxy client: {e}")))?;
            send_tavily(&proxy, url, key, payload, timeout).await
        }
        Err(other) => Err(other),
    }
}

async fn send_tavily(
    client: &reqwest::Client,
    url: &str,
    key: &str,
    payload: &Value,
    timeout: Duration,
) -> Result<Value, TavilyFailure> {
    let request = client
        .post(url)
        .header(reqwest::header::AUTHORIZATION, format!("Bearer {key}"))
        .header(reqwest::header::CONTENT_TYPE, "application/json")
        .header(
            reqwest::header::USER_AGENT,
            format!("OctoNexus/{}", crate::config::APP_VERSION),
        )
        .json(payload)
        .send();
    let response = match tokio::time::timeout(timeout, request).await {
        Ok(Ok(resp)) => resp,
        Ok(Err(e)) => return Err(TavilyFailure::Fatal(format!("network: {e}"))),
        Err(_) => return Err(TavilyFailure::Key("Tavily request timed out".into())),
    };
    let status = response.status();
    let text = response.text().await.unwrap_or_default();
    if status.is_success() {
        return serde_json::from_str::<Value>(&text)
            .map_err(|e| TavilyFailure::Fatal(format!("Tavily returned invalid JSON: {e}")));
    }
    let detail = tavily_error_detail(&text);
    let message = if detail.is_empty() {
        format!("Tavily responded {status}")
    } else {
        format!("Tavily responded {status}: {detail}")
    };
    let code = status.as_u16();
    if code == 401 || code == 403 || code == 429 || code == 432 || code == 433 || status.is_server_error() {
        Err(TavilyFailure::Key(message))
    } else {
        Err(TavilyFailure::Fatal(message))
    }
}

fn tavily_error_detail(body: &str) -> String {
    let Ok(value) = serde_json::from_str::<Value>(body) else {
        return body.chars().take(300).collect::<String>().trim().to_string();
    };
    value
        .pointer("/detail/error")
        .and_then(Value::as_str)
        .or_else(|| value.get("error").and_then(Value::as_str))
        .or_else(|| value.get("message").and_then(Value::as_str))
        .or_else(|| value.pointer("/detail").and_then(Value::as_str))
        .unwrap_or("")
        .chars()
        .take(300)
        .collect::<String>()
        .trim()
        .to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn split_keys_accepts_commas_newlines_and_semicolons() {
        assert_eq!(
            split_keys(" key1, key2\nkey3;key4  key5 "),
            vec!["key1", "key2", "key3", "key4", "key5"]
        );
        assert!(split_keys("  ,, \n").is_empty());
    }

    #[test]
    fn parse_request_accepts_aliases() {
        let req = parse_request_value(&json!({
            "q": "deepseek news",
            "maxResults": "8",
            "includeDomains": "a.com,b.com",
            "exclude_domains": ["c.com"],
            "include_answer": true
        }))
        .unwrap_or_else(|e| panic!("parse failed: {}", e.message));
        assert_eq!(req.query, "deepseek news");
        assert_eq!(req.max_results, Some(8));
        assert_eq!(req.include_domains, vec!["a.com", "b.com"]);
        assert_eq!(req.exclude_domains, vec!["c.com"]);
        assert_eq!(req.include_answer, Some(true));
        assert!(parse_request_value(&json!({})).is_err());
    }

    #[test]
    fn parse_request_accepts_weird_shapes() {
        let cases = [
            (json!("plain query"), "plain query"),
            (json!({"input": "responses input"}), "responses input"),
            (
                json!({"input": [
                    {"role": "user", "content": "first"},
                    {"role": "assistant", "content": "reply"},
                    {"role": "user", "content": [{"type": "input_text", "text": "latest"}]}
                ]}),
                "latest",
            ),
            (
                json!({"messages": [
                    {"role": "system", "content": "sys"},
                    {"role": "user", "content": [{"type": "text", "text": "chat query"}]}
                ]}),
                "chat query",
            ),
            (
                json!({"name": "web_search", "input": {"query": "tool call query", "top_k": 3, "recencyDays": "week"}}),
                "tool call query",
            ),
            (
                json!({"type": "web_search_20250305", "query": "typed query", "limit": "7", "allowedDomains": ["x.com"]}),
                "typed query",
            ),
        ];
        for (value, expected) in cases {
            let req = parse_request_value(&value).unwrap_or_else(|e| panic!("parse failed: {}", e.message));
            assert_eq!(req.query, expected);
        }
        let req = parse_request_value(&json!({
            "name": "web_search",
            "input": {"query": "tool call query", "top_k": 3, "recencyDays": "week", "allowedDomains": ["x.com"]}
        }))
        .unwrap_or_else(|e| panic!("parse failed: {}", e.message));
        assert_eq!(req.max_results, Some(3));
        assert_eq!(req.days, Some(7));
        assert_eq!(req.include_domains, vec!["x.com"]);
    }

    #[test]
    fn normalize_response_maps_tavily_results() {
        let body = json!({
            "results": [
                {"title": "A", "url": "https://a.example", "content": "alpha", "score": 0.9, "published_date": "2026-12-01"},
                {"title": "bad", "url": ""}
            ],
            "answer": "short answer"
        });
        let out = normalize_response("q", &body, true);
        assert_eq!(out["object"], "search");
        assert_eq!(out["provider"], "tavily");
        assert_eq!(out["answer"], "short answer");
        assert_eq!(out["results"].as_array().map(Vec::len), Some(1));
        assert_eq!(out["sources"].as_array().map(Vec::len), Some(1));
        assert_eq!(out["results"][0]["title"], "A");
        assert_eq!(out["results"][0]["url"], "https://a.example");
        assert_eq!(out["results"][0]["content"], "alpha");
    }
}
