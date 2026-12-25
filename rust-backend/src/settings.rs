//! Setting keys, defaults and validation (mirrors `internal/model/setting*.go`).

use crate::db::models::GroupRelayConfig;

pub const KEY_PROXY_URL: &str = "proxy_url";
pub const KEY_STATS_SAVE_INTERVAL: &str = "stats_save_interval";
pub const KEY_MODEL_INFO_UPDATE_INTERVAL: &str = "model_info_update_interval";
pub const KEY_LOG_RETENTION_DAYS: &str = "log_retention_days";
pub const KEY_JWT_SECRET: &str = "jwt_secret";
pub const KEY_CORS_ALLOW_ORIGINS: &str = "cors_allow_origins";
pub const KEY_MODEL_FILTER: &str = "model_filter";
pub const KEY_ROUTE_POLICY_DEFAULTS: &str = "route_policy_defaults";
pub const KEY_SITE_SYNC_INTERVAL: &str = "site_sync_interval";
pub const KEY_SITE_CHECKIN_INTERVAL: &str = "site_checkin_interval";
pub const KEY_PROJECTED_CHANNEL_AUTO_GROUP_ENABLED: &str = "projected_channel_auto_group_enabled";
pub const KEY_STATS_SITE_MODEL_BACKFILLED: &str = "stats_site_model_backfilled";
pub const KEY_SINGBOX_ENABLED: &str = "singbox_enabled";
pub const KEY_SINGBOX_BINARY_PATH: &str = "singbox_binary_path";
pub const KEY_SINGBOX_LISTEN_PORT: &str = "singbox_listen_port";
pub const KEY_SINGBOX_AUTH_PASSWORD: &str = "singbox_auth_password";
pub const KEY_SINGBOX_URLTEST_INTERVAL: &str = "singbox_urltest_interval";
pub const KEY_STATS_MONITOR_BACKFILLED: &str = "stats_monitor_backfilled";
pub const KEY_MONITOR_CHANNEL_STATUS_TARGETS: &str = "monitor_channel_status_targets";
pub const KEY_MONITOR_CHANNEL_STATUS_MODE: &str = "monitor_channel_status_mode";
pub const KEY_MONITOR_CHANNEL_STATUS_DISMISSED: &str = "monitor_channel_status_dismissed";
pub const KEY_SEARCH_API_ENABLED: &str = "search_api_enabled";
pub const KEY_SEARCH_API_FORCE_REPLACE: &str = "search_api_force_replace";
pub const KEY_SEARCH_API_KEYS: &str = "search_api_keys";
pub const KEY_SEARCH_API_BASE_URL: &str = "search_api_base_url";
pub const KEY_SEARCH_API_MAX_RESULTS: &str = "search_api_max_results";
pub const KEY_SEARCH_API_MAX_ROUNDS: &str = "search_api_max_rounds";
pub const KEY_SEARCH_API_TOOL_ALIASES: &str = "search_api_tool_aliases";

pub const DEFAULT_SINGBOX_LISTEN_PORT: i32 = 10808;
pub const DEFAULT_SINGBOX_URLTEST_INTERVAL: &str = "5m";
pub const DEFAULT_SEARCH_API_BASE_URL: &str = "https://api.tavily.com/search";
pub const DEFAULT_SEARCH_API_TOOL_ALIASES: &str =
    "web_search,web-search,websearch,web_search_preview,web_search_preview_2025_03_11,web_search_20250305,web_search_20260209,web_search_2025_08_26,web_search_tool,search_web,web_search_api,google_search,google_search_retrieval,googleSearch,internet_search,online_search,browse_web,web_browse,browser_search";

pub fn default_group_relay_config_json() -> String {
    serde_json::to_string(&GroupRelayConfig::defaults()).unwrap_or_else(|_| "{}".to_string())
}

/// All default settings, in the same order as Go `DefaultSettings()`.
pub fn default_settings() -> Vec<(String, String)> {
    let mut out = vec![
        (KEY_PROXY_URL.to_string(), String::new()),
        (KEY_STATS_SAVE_INTERVAL.to_string(), "10".to_string()),
        (KEY_CORS_ALLOW_ORIGINS.to_string(), String::new()),
        (KEY_MODEL_INFO_UPDATE_INTERVAL.to_string(), "24".to_string()),
        (KEY_LOG_RETENTION_DAYS.to_string(), "7".to_string()),
        (KEY_JWT_SECRET.to_string(), String::new()),
        (KEY_MODEL_FILTER.to_string(), String::new()),
        (
            KEY_ROUTE_POLICY_DEFAULTS.to_string(),
            default_group_relay_config_json(),
        ),
        (KEY_SITE_SYNC_INTERVAL.to_string(), "12".to_string()),
        (KEY_SITE_CHECKIN_INTERVAL.to_string(), "24".to_string()),
        (KEY_PROJECTED_CHANNEL_AUTO_GROUP_ENABLED.to_string(), "0".to_string()),
        (KEY_STATS_SITE_MODEL_BACKFILLED.to_string(), "false".to_string()),
        (KEY_SINGBOX_ENABLED.to_string(), "false".to_string()),
        (KEY_SINGBOX_BINARY_PATH.to_string(), String::new()),
        (
            KEY_SINGBOX_LISTEN_PORT.to_string(),
            DEFAULT_SINGBOX_LISTEN_PORT.to_string(),
        ),
        (KEY_SINGBOX_AUTH_PASSWORD.to_string(), String::new()),
        (
            KEY_SINGBOX_URLTEST_INTERVAL.to_string(),
            DEFAULT_SINGBOX_URLTEST_INTERVAL.to_string(),
        ),
        (KEY_STATS_MONITOR_BACKFILLED.to_string(), "false".to_string()),
        (KEY_MONITOR_CHANNEL_STATUS_TARGETS.to_string(), "[]".to_string()),
        (KEY_MONITOR_CHANNEL_STATUS_MODE.to_string(), "auto".to_string()),
        (KEY_MONITOR_CHANNEL_STATUS_DISMISSED.to_string(), "{}".to_string()),
        (KEY_SEARCH_API_ENABLED.to_string(), "true".to_string()),
        (KEY_SEARCH_API_FORCE_REPLACE.to_string(), "true".to_string()),
        (KEY_SEARCH_API_KEYS.to_string(), String::new()),
        (
            KEY_SEARCH_API_BASE_URL.to_string(),
            DEFAULT_SEARCH_API_BASE_URL.to_string(),
        ),
        (KEY_SEARCH_API_MAX_RESULTS.to_string(), "5".to_string()),
        (KEY_SEARCH_API_MAX_ROUNDS.to_string(), "6".to_string()),
        (
            KEY_SEARCH_API_TOOL_ALIASES.to_string(),
            DEFAULT_SEARCH_API_TOOL_ALIASES.to_string(),
        ),
    ];
    out.shrink_to_fit();
    out
}

fn compile_ecmascript_regex(pattern: &str) -> Result<(), String> {
    fancy_regex::Regex::new(pattern)
        .map(|_| ())
        .map_err(|e| format!("invalid regex: {e}"))
}

fn valid_proxy_url(value: &str) -> Result<(), String> {
    if value.is_empty() {
        return Ok(());
    }
    let parsed = url::Url::parse(value).map_err(|e| format!("proxy URL is invalid: {e}"))?;
    match parsed.scheme() {
        "http" | "https" | "socks5" | "socks5h" => {}
        _ => return Err("proxy URL scheme must be http, https, socks5, or socks5h".into()),
    }
    if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
        return Err("proxy URL must have a host".into());
    }
    Ok(())
}

/// Validate and optionally normalize a setting value.
pub fn validate_setting(key: &str, value: &str) -> Result<String, String> {
    match key {
        KEY_MODEL_INFO_UPDATE_INTERVAL => {
            value
                .parse::<i64>()
                .map_err(|_| "model info update interval must be an integer".to_string())?;
            Ok(value.to_string())
        }
        KEY_LOG_RETENTION_DAYS => {
            let days: i64 = value
                .parse()
                .map_err(|_| "log retention days must be an integer".to_string())?;
            if !(0..=3650).contains(&days) {
                return Err("log retention days must be between 0 and 3650".into());
            }
            Ok(value.to_string())
        }
        KEY_JWT_SECRET => Ok(value.to_string()),
        KEY_MODEL_FILTER => {
            if value.is_empty() {
                return Ok(String::new());
            }
            compile_ecmascript_regex(value)
                .map_err(|e| format!("model filter regex is invalid: {e}"))?;
            Ok(value.to_string())
        }
        KEY_ROUTE_POLICY_DEFAULTS => normalize_route_policy_defaults_value(value),
        KEY_PROXY_URL => {
            valid_proxy_url(value)?;
            Ok(value.to_string())
        }
        KEY_SITE_SYNC_INTERVAL | KEY_SITE_CHECKIN_INTERVAL => {
            let v: i64 = value
                .trim()
                .parse()
                .map_err(|_| "setting value must be an integer".to_string())?;
            if v <= 0 {
                return Err("setting value must be greater than 0".into());
            }
            Ok(value.to_string())
        }
        KEY_STATS_SITE_MODEL_BACKFILLED | KEY_STATS_MONITOR_BACKFILLED => {
            if value != "true" && value != "false" {
                return Err("setting value must be true or false".into());
            }
            Ok(value.to_string())
        }
        KEY_PROJECTED_CHANNEL_AUTO_GROUP_ENABLED => {
            if parse_auto_group_setting_value(value).is_none() {
                return Err("setting value must be one of 0, 1, 2, 3, true, false".into());
            }
            Ok(value.to_string())
        }
        KEY_SINGBOX_ENABLED => {
            if value != "true" && value != "false" {
                return Err("singbox_enabled must be true or false".into());
            }
            Ok(value.to_string())
        }
        KEY_SINGBOX_BINARY_PATH => {
            if value.chars().any(|c| matches!(c, '\r' | '\n' | '\0')) {
                return Err("singbox_binary_path contains invalid characters".into());
            }
            Ok(value.to_string())
        }
        KEY_SINGBOX_LISTEN_PORT => {
            let port: i64 = value
                .trim()
                .parse()
                .map_err(|_| "singbox_listen_port must be an integer between 1024 and 65535".to_string())?;
            if !(1024..=65535).contains(&port) {
                return Err("singbox_listen_port must be an integer between 1024 and 65535".into());
            }
            Ok(value.to_string())
        }
        KEY_SINGBOX_AUTH_PASSWORD => {
            if value.is_empty() {
                return Ok(String::new());
            }
            if value.chars().any(|c| matches!(c, ':' | '@' | ' ' | '\t' | '\r' | '\n')) {
                return Err("singbox_auth_password must not contain ':', '@' or whitespace".into());
            }
            Ok(value.to_string())
        }
        KEY_SINGBOX_URLTEST_INTERVAL => {
            let d = parse_go_duration(value.trim())
                .ok_or_else(|| "singbox_urltest_interval must be a valid duration (e.g. 5m, 10m)".to_string())?;
            if !(300..=3600).contains(&d) {
                return Err("singbox_urltest_interval must be between 5m and 60m".into());
            }
            Ok(value.to_string())
        }
        KEY_MONITOR_CHANNEL_STATUS_TARGETS => {
            let items = parse_monitor_targets(value)?;
            serde_json::to_string(&items).map_err(|e| e.to_string())
        }
        KEY_MONITOR_CHANNEL_STATUS_MODE => normalize_monitor_mode(value),
        KEY_MONITOR_CHANNEL_STATUS_DISMISSED => {
            let map = parse_monitor_dismissed(value)?;
            serde_json::to_string(&map).map_err(|e| e.to_string())
        }
        KEY_SEARCH_API_ENABLED | KEY_SEARCH_API_FORCE_REPLACE => {
            if value != "true" && value != "false" {
                return Err(format!("{key} must be true or false"));
            }
            Ok(value.to_string())
        }
        KEY_SEARCH_API_KEYS => Ok(value.trim().to_string()),
        KEY_SEARCH_API_BASE_URL => {
            let parsed = url::Url::parse(value.trim())
                .map_err(|e| format!("search API base URL is invalid: {e}"))?;
            if parsed.scheme() != "http" && parsed.scheme() != "https" {
                return Err("search API base URL must be http or https".into());
            }
            if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
                return Err("search API base URL must have a host".into());
            }
            Ok(value.trim().to_string())
        }
        KEY_SEARCH_API_MAX_RESULTS => {
            let v: i64 = value
                .trim()
                .parse()
                .map_err(|_| "search_api_max_results must be an integer".to_string())?;
            if !(1..=20).contains(&v) {
                return Err("search_api_max_results must be between 1 and 20".into());
            }
            Ok(v.to_string())
        }
        KEY_SEARCH_API_MAX_ROUNDS => {
            let v: i64 = value
                .trim()
                .parse()
                .map_err(|_| "search_api_max_rounds must be an integer".to_string())?;
            if !(1..=12).contains(&v) {
                return Err("search_api_max_rounds must be between 1 and 12".into());
            }
            Ok(v.to_string())
        }
        KEY_SEARCH_API_TOOL_ALIASES => {
            let aliases = value
                .split(|c: char| c == ',' || c == ';' || c.is_whitespace())
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_string)
                .collect::<Vec<_>>();
            Ok(aliases.join(","))
        }
        _ => Ok(value.to_string()),
    }
}

/// Parse Go-style durations like `5m`, `1h30m`, `3600s`.
pub fn parse_go_duration(raw: &str) -> Option<i64> {
    let s = raw.trim();
    if s.is_empty() {
        return None;
    }
    let mut total: i64 = 0;
    let mut num = String::new();
    let mut chars = s.chars().peekable();
    let mut any = false;
    while let Some(c) = chars.next() {
        if c.is_ascii_digit() || c == '.' {
            num.push(c);
            continue;
        }
        if num.is_empty() {
            return None;
        }
        // Collect unit letters
        let mut unit = String::new();
        unit.push(c);
        while let Some(&next) = chars.peek() {
            if next.is_ascii_alphabetic() {
                unit.push(next);
                chars.next();
            } else {
                break;
            }
        }
        let value: f64 = num.parse().ok()?;
        num.clear();
        let mult: f64 = match unit.as_str() {
            "ns" => 1e-9,
            "us" | "µs" => 1e-6,
            "ms" => 1e-3,
            "s" => 1.0,
            "m" => 60.0,
            "h" => 3600.0,
            _ => return None,
        };
        total += (value * mult) as i64;
        any = true;
    }
    if !num.is_empty() || !any {
        return None;
    }
    Some(total)
}

pub fn parse_auto_group_setting_value(value: &str) -> Option<i32> {
    match value.trim().to_ascii_lowercase().as_str() {
        "" | "false" => Some(0),
        "true" => Some(1),
        other => {
            let parsed: i32 = other.parse().ok()?;
            if (0..=3).contains(&parsed) {
                Some(parsed)
            } else {
                None
            }
        }
    }
}

pub fn normalize_route_policy_defaults_value(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("route policy defaults is required".into());
    }
    if !trimmed.starts_with('{') {
        return Err("route policy defaults must be a JSON object".into());
    }
    let override_policy: crate::db::models::RoutePolicy =
        serde_json::from_str(trimmed).map_err(|e| format!("route policy defaults is invalid: {e}"))?;
    override_policy
        .validate()
        .map_err(|e| format!("route policy defaults is invalid: {e}"))?;
    let mut config = override_policy.apply(GroupRelayConfig::default());
    config.normalize();
    serde_json::to_string(&config)
        .map_err(|e| format!("encode route policy defaults: {e}"))
}

pub fn parse_route_policy_defaults(raw: &str) -> Option<GroupRelayConfig> {
    let trimmed = raw.trim();
    if trimmed.is_empty() || !trimmed.starts_with('{') {
        return None;
    }
    let policy: crate::db::models::RoutePolicy = serde_json::from_str(trimmed).ok()?;
    if policy.validate().is_err() {
        return None;
    }
    let mut config = policy.apply(GroupRelayConfig::default());
    config.normalize();
    Some(config)
}

#[derive(Debug, Clone, serde::Serialize, serde::Deserialize, PartialEq, Eq)]
pub struct ChannelStatusTarget {
    pub channel_id: i32,
    pub model_name: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub label: String,
}

pub fn parse_monitor_targets(raw: &str) -> Result<Vec<ChannelStatusTarget>, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(Vec::new());
    }
    let items: Vec<ChannelStatusTarget> = serde_json::from_str(trimmed)
        .map_err(|e| format!("monitor_channel_status_targets must be a valid JSON array: {e}"))?;
    normalize_monitor_targets(&items)
}

pub fn normalize_monitor_targets(items: &[ChannelStatusTarget]) -> Result<Vec<ChannelStatusTarget>, String> {
    if items.len() > 100 {
        return Err("at most 100 channel status targets are allowed".into());
    }
    let mut seen = std::collections::HashSet::new();
    let mut out = Vec::new();
    for item in items {
        let model_name = item.model_name.trim().to_string();
        if item.channel_id <= 0 {
            return Err("channel_id must be a positive integer".into());
        }
        if model_name.is_empty() {
            return Err("model_name must not be empty".into());
        }
        if !seen.insert((item.channel_id, model_name.clone())) {
            continue;
        }
        let mut label = item.label.trim().to_string();
        let runes: Vec<char> = label.chars().collect();
        if runes.len() > 48 {
            label = runes[..48].iter().collect();
        }
        out.push(ChannelStatusTarget {
            channel_id: item.channel_id,
            model_name,
            label,
        });
    }
    Ok(out)
}

pub fn normalize_monitor_mode(raw: &str) -> Result<String, String> {
    match raw.trim().to_ascii_lowercase().as_str() {
        "" | "auto" => Ok("auto".into()),
        "manual" => Ok("manual".into()),
        _ => Err("monitor_channel_status_mode must be auto or manual".into()),
    }
}

pub fn parse_monitor_dismissed(raw: &str) -> Result<std::collections::BTreeMap<String, i64>, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Ok(std::collections::BTreeMap::new());
    }
    let parsed: std::collections::BTreeMap<String, i64> = serde_json::from_str(trimmed)
        .map_err(|e| format!("monitor_channel_status_dismissed must be a valid JSON object: {e}"))?;
    Ok(parsed
        .into_iter()
        .filter(|(k, v)| !k.trim().is_empty() && *v > 0)
        .map(|(k, v)| (k.trim().to_string(), v))
        .collect())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn defaults_match_go() {
        let map: std::collections::HashMap<_, _> = default_settings().into_iter().collect();
        assert_eq!(map.get(KEY_LOG_RETENTION_DAYS).map(String::as_str), Some("7"));
        assert_eq!(map.get(KEY_JWT_SECRET).map(String::as_str), Some(""));
        assert_eq!(map.get(KEY_STATS_SAVE_INTERVAL).map(String::as_str), Some("10"));
        assert_eq!(map.get(KEY_PROXY_URL).map(String::as_str), Some(""));
        assert_eq!(map.get(KEY_SINGBOX_LISTEN_PORT).map(String::as_str), Some("10808"));
        assert_eq!(map.get(KEY_SINGBOX_URLTEST_INTERVAL).map(String::as_str), Some("5m"));
        assert_eq!(map.get(KEY_ROUTE_POLICY_DEFAULTS).unwrap(), &default_group_relay_config_json());
    }

    #[test]
    fn validates_log_retention_and_jwt() {
        for v in ["0", "1", "7", "3650"] {
            assert!(validate_setting(KEY_LOG_RETENTION_DAYS, v).is_ok());
        }
        for v in ["-1", "3651", "abc", ""] {
            assert!(validate_setting(KEY_LOG_RETENTION_DAYS, v).is_err());
        }
        assert!(validate_setting(KEY_JWT_SECRET, "").is_ok());
        assert!(validate_setting(KEY_JWT_SECRET, "generated-secret-value").is_ok());
    }

    #[test]
    fn validates_proxy_and_filter() {
        assert!(validate_setting(KEY_PROXY_URL, "socks5h://127.0.0.1:1080").is_ok());
        assert!(validate_setting(KEY_PROXY_URL, "socks4://127.0.0.1:1080").is_err());
        assert!(validate_setting(KEY_MODEL_FILTER, "^gpt-5\\.4$").is_ok());
        assert!(validate_setting(KEY_MODEL_FILTER, "(").is_err());
    }

    #[test]
    fn route_policy_defaults_normalization() {
        let raw = r#"{"member_max_attempts":4}"#;
        let normalized = normalize_route_policy_defaults_value(raw).unwrap();
        let v: serde_json::Value = serde_json::from_str(&normalized).unwrap();
        assert_eq!(v["member_max_attempts"], 4);
        assert_eq!(v["member_retry_interval_seconds"], 3);
        assert_eq!(v["max_total_attempts"], 8);
        assert!(normalize_route_policy_defaults_value("{}").is_ok());
        assert!(normalize_route_policy_defaults_value("").is_err());
        assert!(normalize_route_policy_defaults_value(r#"{"member_max_attempts":0}"#).is_err());
    }

    #[test]
    fn singbox_settings_validation() {
        assert!(validate_setting(KEY_SINGBOX_LISTEN_PORT, "10808").is_ok());
        assert!(validate_setting(KEY_SINGBOX_LISTEN_PORT, "80").is_err());
        assert!(validate_setting(KEY_SINGBOX_URLTEST_INTERVAL, "5m").is_ok());
        assert!(validate_setting(KEY_SINGBOX_URLTEST_INTERVAL, "2m").is_err());
        assert!(validate_setting(KEY_SINGBOX_URLTEST_INTERVAL, "90m").is_err());
        assert!(validate_setting(KEY_SINGBOX_AUTH_PASSWORD, "a:b").is_err());
        assert!(validate_setting(KEY_SINGBOX_ENABLED, "true").is_ok());
    }

    #[test]
    fn monitor_settings_validation() {
        let raw = r#"[{"channel_id":1,"model_name":"m","label":"L"}]"#;
        let parsed = parse_monitor_targets(raw).unwrap();
        assert_eq!(parsed.len(), 1);
        assert!(parse_monitor_targets(r#"[{"channel_id":0,"model_name":"m"}]"#).is_err());
        assert_eq!(normalize_monitor_mode("AUTO").unwrap(), "auto");
        assert!(normalize_monitor_mode("x").is_err());
        assert_eq!(parse_monitor_dismissed(r#"{"1:m":123,"":5}"#).unwrap().len(), 1);
    }

    #[test]
    fn duration_parsing() {
        assert_eq!(parse_go_duration("5m"), Some(300));
        assert_eq!(parse_go_duration("1h30m"), Some(5400));
        assert_eq!(parse_go_duration("60m"), Some(3600));
        assert_eq!(parse_go_duration("abc"), None);
    }
}
