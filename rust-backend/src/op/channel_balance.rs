//! Channel key balance queries mirroring `internal/op/channel_balance.go`.

use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde::Serialize;
use serde_json::Value;

use crate::db::models::*;
use crate::state::AppState;

const PROVIDER_BALANCE_TIMEOUT: Duration = Duration::from_secs(10);
const PROVIDER_BALANCE_BODY_LIMIT: usize = 1 << 20;
const PROVIDER_BALANCE_MESSAGE_LIMIT: usize = 200;

#[derive(Debug, Clone, Serialize, Default, PartialEq)]
pub struct ChannelBalance {
    pub key_id: i32,
    pub key_name: String,
    pub enabled: bool,
    pub supported: bool,
    pub provider: String,
    pub currency: String,
    pub balance: f64,
    pub used: f64,
    pub total: f64,
    pub message: String,
    pub checked_at: i64,
}

fn now_unix() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs() as i64)
        .unwrap_or(0)
}

fn balance_hostname(base_url: &str) -> String {
    let mut raw = base_url.trim().to_string();
    if raw.is_empty() {
        return String::new();
    }
    if let Some(v) = raw.strip_suffix("##") {
        raw = v.to_string();
    }
    if let Some(v) = raw.strip_suffix('#') {
        raw = v.to_string();
    }
    if !raw.contains("://") {
        raw = format!("https://{raw}");
    }
    url::Url::parse(&raw)
        .ok()
        .and_then(|u| u.host_str().map(|h| h.to_ascii_lowercase()))
        .unwrap_or_default()
}

pub fn detect_provider(base_url: &str) -> String {
    let host = balance_hostname(base_url);
    let host = host.trim_end_matches('.');
    if host == "moonshot.cn" || host.ends_with(".moonshot.cn") {
        "moonshot".into()
    } else if host == "deepseek.com" || host.ends_with(".deepseek.com") {
        "deepseek".into()
    } else if host == "siliconflow.cn" || host.ends_with(".siliconflow.cn") {
        "siliconflow".into()
    } else if host == "openrouter.ai" || host.ends_with(".openrouter.ai") {
        "openrouter".into()
    } else {
        String::new()
    }
}

fn provider_default_base_url(provider: &str) -> &'static str {
    match provider {
        "moonshot" => "https://api.moonshot.cn",
        "deepseek" => "https://api.deepseek.com",
        "siliconflow" => "https://api.siliconflow.cn",
        "openrouter" => "https://openrouter.ai/api",
        _ => "",
    }
}

fn join_versioned_base(base: &str, endpoint: &str) -> String {
    if base.ends_with("/v1") && endpoint.starts_with("/v1/") {
        format!("{base}{}", &endpoint[3..])
    } else {
        format!("{base}{endpoint}")
    }
}

fn open_router_credits_url(base: &str) -> String {
    if base.ends_with("/api/v1") {
        format!("{base}/credits")
    } else if base.ends_with("/api") {
        format!("{base}/v1/credits")
    } else if base.ends_with("/v1") {
        format!("{base}/credits")
    } else {
        format!("{base}/api/v1/credits")
    }
}

fn provider_balance_url(provider: &str, base_url: &str) -> Result<String, String> {
    let mut base = base_url.trim().to_string();
    if base.is_empty() {
        base = provider_default_base_url(provider).to_string();
    }
    if base.is_empty() {
        return Err(format!("unsupported provider: {provider}"));
    }
    if !base.contains("://") {
        base = format!("https://{base}");
    }
    if let Some(v) = base.strip_suffix("##") {
        base = v.to_string();
    }
    if let Some(v) = base.strip_suffix('#') {
        base = v.to_string();
    }
    let base = base.trim_end_matches('/').to_string();
    match provider {
        "moonshot" => Ok(join_versioned_base(&base, "/v1/users/me/balance")),
        "deepseek" => Ok(format!("{base}/user/balance")),
        "siliconflow" => Ok(join_versioned_base(&base, "/v1/user/info")),
        "openrouter" => Ok(open_router_credits_url(&base)),
        _ => Err(format!("unsupported provider: {provider}")),
    }
}

fn sanitize_balance_message(message: &str, key: &str) -> String {
    let mut message = message.trim().to_string();
    if !key.is_empty() {
        message = message.replace(key, "***");
    }
    let collapsed = message.split_whitespace().collect::<Vec<_>>().join(" ");
    let chars: Vec<char> = collapsed.chars().collect();
    if chars.len() > PROVIDER_BALANCE_MESSAGE_LIMIT {
        format!("{}...", chars[..PROVIDER_BALANCE_MESSAGE_LIMIT].iter().collect::<String>())
    } else {
        collapsed
    }
}

fn balance_float(value: Option<&Value>) -> Option<f64> {
    let value = value?;
    let parsed = match value {
        Value::Number(n) => n.as_f64(),
        Value::String(s) => {
            let t = s.trim();
            if t.is_empty() {
                None
            } else {
                t.parse::<f64>().ok()
            }
        }
        _ => None,
    }?;
    if parsed.is_nan() || parsed.is_infinite() {
        None
    } else {
        Some(parsed)
    }
}

pub fn parse_provider_balance(
    provider: &str,
    body: &[u8],
) -> Result<(f64, f64, f64, String), String> {
    let root: Value = serde_json::from_slice(body)
        .map_err(|_| "invalid balance response json".to_string())?;
    match provider {
        "moonshot" => {
            let value = balance_float(root.pointer("/data/available_balance"))
                .ok_or_else(|| "balance response missing data.available_balance".to_string())?;
            Ok((value, 0.0, value, "CNY".into()))
        }
        "deepseek" => {
            let infos = root.get("balance_infos").and_then(|v| v.as_array());
            let Some(first) = infos.and_then(|arr| arr.first()) else {
                return Err("balance response missing balance_infos".into());
            };
            let value = balance_float(first.get("total_balance"))
                .ok_or_else(|| "balance response missing balance_infos[0].total_balance".to_string())?;
            let currency = first
                .get("currency")
                .and_then(|v| v.as_str())
                .unwrap_or("")
                .trim()
                .to_string();
            Ok((value, 0.0, value, currency))
        }
        "siliconflow" => {
            let Some(data) = root.get("data").filter(|v| v.is_object()) else {
                return Err("balance response missing data".into());
            };
            for field in ["totalBalance", "balance", "chargeBalance"] {
                if let Some(value) = balance_float(data.get(field)) {
                    return Ok((value, 0.0, value, "CNY".into()));
                }
            }
            Err("balance response missing data.totalBalance".into())
        }
        "openrouter" => {
            let total = balance_float(root.pointer("/data/total_credits"));
            let used = balance_float(root.pointer("/data/total_usage"));
            match (total, used) {
                (Some(total), Some(used)) => Ok((total - used, used, total, "USD".into())),
                _ => Err("balance response missing data.total_credits or data.total_usage".into()),
            }
        }
        _ => Err(format!("unsupported provider: {provider}")),
    }
}

async fn fetch_provider_balance(
    provider: &str,
    base_url: &str,
    key: &str,
    client: &reqwest::Client,
) -> Result<(f64, f64, f64, String), String> {
    let endpoint = provider_balance_url(provider, base_url)?;
    let resp = tokio::time::timeout(
        PROVIDER_BALANCE_TIMEOUT,
        client
            .get(&endpoint)
            .header(reqwest::header::AUTHORIZATION, format!("Bearer {key}"))
            .header(reqwest::header::ACCEPT, "application/json")
            .send(),
    )
    .await
    .map_err(|_| "request timed out".to_string())?
    .map_err(|e| sanitize_balance_message(&e.to_string(), key))?;
    let status = resp.status();
    let body = resp
        .bytes()
        .await
        .map_err(|e| format!("read balance response: {}", sanitize_balance_message(&e.to_string(), key)))?;
    if body.len() > PROVIDER_BALANCE_BODY_LIMIT {
        return Err("balance response too large".into());
    }
    if !status.is_success() {
        let snippet = sanitize_balance_message(&String::from_utf8_lossy(&body), key);
        let status_text = status.to_string();
        return if snippet.is_empty() {
            Err(format!("upstream {status_text}"))
        } else {
            Err(format!("upstream {status_text}: {snippet}"))
        };
    }
    parse_provider_balance(provider, &body)
}

pub async fn channel_balances(state: &AppState, channel_id: i32) -> Result<Vec<ChannelBalance>, String> {
    let channel = crate::op::channel::get(state, channel_id)?;
    let mut keys: Vec<ChannelKey> = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        cache
            .channel_keys
            .values()
            .filter(|k| k.channel_id == channel_id)
            .cloned()
            .collect()
    };
    keys.sort_by(|a, b| {
        a.config
            .name
            .cmp(&b.config.name)
            .then_with(|| a.id.cmp(&b.id))
    });
    let provider = detect_provider(&channel.config.base_url);
    let now = now_unix();
    if provider.is_empty() {
        return Ok(keys
            .into_iter()
            .map(|k| ChannelBalance {
                key_id: k.id,
                key_name: k.config.name,
                enabled: k.config.enabled,
                supported: false,
                message: "provider is not supported".into(),
                checked_at: now,
                ..Default::default()
            })
            .collect());
    }
    let mut results: Vec<ChannelBalance> = keys
        .iter()
        .map(|k| ChannelBalance {
            key_id: k.id,
            key_name: k.config.name.clone(),
            enabled: k.config.enabled,
            supported: true,
            provider: provider.clone(),
            checked_at: now,
            ..Default::default()
        })
        .collect();
    let mut futures = Vec::new();
    for (idx, key) in keys.iter().enumerate() {
        if !key.config.enabled {
            results[idx].message = "key is disabled".into();
            continue;
        }
        let provider = provider.clone();
        let channel = channel.clone();
        let key = key.clone();
        let base_item = results[idx].clone();
        futures.push(async move {
            let mut item = base_item;
            let client = match crate::op::channel::resolve_http_client_async(state, &channel, Some(&key)).await {
                Ok((c, _)) => c,
                Err(e) => {
                    item.checked_at = now_unix();
                    let masked = crate::proxy_mode::sanitize_proxy_text(
                        &e,
                        None,
                        &[key.config.key.as_str()],
                    );
                    item.message = masked;
                    return (idx, item);
                }
            };
            match fetch_provider_balance(&provider, &channel.config.base_url, &key.config.key, &client).await {
                Ok((balance, used, total, currency)) => {
                    item.balance = balance;
                    item.used = used;
                    item.total = total;
                    item.currency = currency;
                }
                Err(e) => {
                    item.message = sanitize_balance_message(&e, &key.config.key);
                }
            }
            item.checked_at = now_unix();
            (idx, item)
        });
    }
    for (idx, item) in futures_util::future::join_all(futures).await {
        results[idx] = item;
    }
    Ok(results)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn provider_detection_and_urls() {
        assert_eq!(detect_provider("https://api.deepseek.com/v1"), "deepseek");
        assert_eq!(detect_provider("API.MOONSHOT.CN."), "moonshot");
        assert_eq!(detect_provider("https://openrouter.ai/api"), "openrouter");
        assert_eq!(detect_provider("https://example.com"), "");
        assert_eq!(
            provider_balance_url("deepseek", "https://api.deepseek.com/").unwrap(),
            "https://api.deepseek.com/user/balance"
        );
        assert_eq!(
            provider_balance_url("openrouter", "https://openrouter.ai/api").unwrap(),
            "https://openrouter.ai/api/v1/credits"
        );
        assert_eq!(
            provider_balance_url("moonshot", "https://api.moonshot.cn/v1").unwrap(),
            "https://api.moonshot.cn/v1/users/me/balance"
        );
    }

    #[test]
    fn parses_provider_payloads() {
        let (b, u, t, c) = parse_provider_balance("moonshot", br#"{"data":{"available_balance":"12.5"}}"#).unwrap();
        assert_eq!((b, u, t, c.as_str()), (12.5, 0.0, 12.5, "CNY"));
        let (b, _, t, c) = parse_provider_balance(
            "deepseek",
            br#"{"balance_infos":[{"currency":"USD","total_balance":"3.75"}]}"#,
        )
        .unwrap();
        assert_eq!((b, t, c.as_str()), (3.75, 3.75, "USD"));
        let (b, _, _, _) =
            parse_provider_balance("siliconflow", br#"{"data":{"chargeBalance":1.5}}"#).unwrap();
        assert_eq!(b, 1.5);
        let (b, u, t, c) = parse_provider_balance(
            "openrouter",
            br#"{"data":{"total_credits":10,"total_usage":"4"}}"#,
        )
        .unwrap();
        assert_eq!((b, u, t, c.as_str()), (6.0, 4.0, 10.0, "USD"));
        assert!(parse_provider_balance("deepseek", b"not-json").is_err());
        assert!(parse_provider_balance("openrouter", br#"{"data":{"total_credits":10}}"#).is_err());
    }
}
