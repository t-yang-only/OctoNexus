//! Exit-IP probing through the sing-box single-port mixed inbound
//! (mirrors `internal/proxyengine/tester.go`).

use serde::{Deserialize, Serialize};
use std::time::{Duration, Instant};

use super::resolver::build_single_port_proxy_url;

const NODE_TEST_TIMEOUT: Duration = Duration::from_secs(10);
const NODE_TEST_MAX_CONCURRENCY: usize = 4;
const NODE_TEST_MAX_BODY_BYTES: usize = 8 * 1024;

static TEST_SEM: std::sync::OnceLock<tokio::sync::Semaphore> = std::sync::OnceLock::new();

fn sem() -> &'static tokio::sync::Semaphore {
    TEST_SEM.get_or_init(|| tokio::sync::Semaphore::new(NODE_TEST_MAX_CONCURRENCY))
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct NodeTestResult {
    pub ok: bool,
    pub auth_user: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub exit_ip: Option<String>,
    pub latency_ms: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub endpoint: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ExitProbeKind {
    Ipify,
    CloudflareTrace,
    Ifconfig,
}

#[derive(Debug, Clone)]
pub struct ExitProbeEndpoint {
    pub name: &'static str,
    pub url: &'static str,
    pub kind: ExitProbeKind,
}

pub const DEFAULT_ENDPOINTS: &[ExitProbeEndpoint] = &[
    ExitProbeEndpoint {
        name: "ipify",
        url: "https://api.ipify.org?format=json",
        kind: ExitProbeKind::Ipify,
    },
    ExitProbeEndpoint {
        name: "cloudflare-trace",
        url: "https://1.1.1.1/cdn-cgi/trace",
        kind: ExitProbeKind::CloudflareTrace,
    },
    ExitProbeEndpoint {
        name: "ifconfig",
        url: "https://ifconfig.me/ip",
        kind: ExitProbeKind::Ifconfig,
    },
];

fn validate_ip(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    match trimmed.parse::<std::net::IpAddr>() {
        Ok(ip) => Ok(ip.to_string()),
        Err(_) => Err(format!("invalid ip \"{trimmed}\"")),
    }
}

fn parse_ipify(body: &[u8]) -> Result<String, String> {
    let v: serde_json::Value = serde_json::from_slice(body).map_err(|e| e.to_string())?;
    let ip = v.get("ip").and_then(|x| x.as_str()).unwrap_or("");
    validate_ip(ip)
}

fn parse_cloudflare(body: &[u8]) -> Result<String, String> {
    let text = String::from_utf8_lossy(body);
    for line in text.lines() {
        if let Some(ip) = line.strip_prefix("ip=") {
            return validate_ip(ip);
        }
    }
    Err("ip field not found in cloudflare trace".into())
}

fn sanitize(msg: &str, secret: &str) -> String {
    if secret.is_empty() {
        msg.to_string()
    } else {
        msg.replace(secret, "[REDACTED]")
    }
}

/// Probe exit IP + latency through `http://<auth_user>:<password>@127.0.0.1:<port>`.
pub async fn test_exit_through_single_port(
    listen_port: i32,
    auth_user: &str,
    auth_password: &str,
    endpoints: &[ExitProbeEndpoint],
) -> NodeTestResult {
    let mut res = NodeTestResult {
        ok: false,
        auth_user: auth_user.to_string(),
        exit_ip: None,
        latency_ms: -1,
        endpoint: None,
        error: None,
    };
    if listen_port <= 0 || auth_user.trim().is_empty() || auth_password.trim().is_empty() {
        res.error = Some("invalid sing-box test parameters".into());
        return res;
    }
    let eps = if endpoints.is_empty() {
        DEFAULT_ENDPOINTS
    } else {
        endpoints
    };
    let _permit = match tokio::time::timeout(
        Duration::from_secs(10),
        sem().acquire(),
    )
    .await
    {
        Ok(Ok(p)) => p,
        _ => {
            res.error = Some("probe canceled while waiting for concurrency slot".into());
            return res;
        }
    };

    let proxy_url = build_single_port_proxy_url(listen_port, auth_user, auth_password);
    let Ok(proxy) = reqwest::Proxy::all(&proxy_url) else {
        res.error = Some("invalid proxy url".into());
        return res;
    };
    let Ok(client) = reqwest::Client::builder()
        .proxy(proxy)
        .connect_timeout(Duration::from_secs(6))
        .pool_max_idle_per_host(0)
        .build()
    else {
        res.error = Some("build probe client failed".into());
        return res;
    };

    let mut last_err = String::new();
    for ep in eps {
        let started = Instant::now();
        let result = tokio::time::timeout(
            NODE_TEST_TIMEOUT,
            client
                .get(ep.url)
                .header(reqwest::header::USER_AGENT, "OctoNexus-ProxyProbe/1.0")
                .send(),
        )
        .await;
        let resp = match result {
            Ok(Ok(r)) => r,
            Ok(Err(e)) => {
                last_err = sanitize(&e.to_string(), auth_password);
                continue;
            }
            Err(_) => {
                last_err = "probe timeout".into();
                continue;
            }
        };
        let status = resp.status();
        let bytes = match read_limited_body(resp, NODE_TEST_MAX_BODY_BYTES).await {
            Ok(b) => b,
            Err(e) => {
                last_err = sanitize(&e, auth_password);
                continue;
            }
        };
        if !status.is_success() {
            last_err = format!("{} returned HTTP {}", ep.name, status.as_u16());
            continue;
        }
        let parsed = match ep.kind {
            ExitProbeKind::Ipify => parse_ipify(&bytes),
            ExitProbeKind::CloudflareTrace => parse_cloudflare(&bytes),
            ExitProbeKind::Ifconfig => validate_ip(&String::from_utf8_lossy(&bytes)),
        };
        match parsed {
            Ok(ip) => {
                res.ok = true;
                res.exit_ip = Some(ip);
                res.latency_ms = started.elapsed().as_millis() as i64;
                res.endpoint = Some(ep.name.to_string());
                res.error = None;
                return res;
            }
            Err(e) => {
                last_err = format!("{} parse failed: {e}", ep.name);
            }
        }
    }
    if last_err.is_empty() {
        last_err = "all exit probe endpoints failed".into();
    }
    res.error = Some(sanitize(&last_err, auth_password));
    res
}

async fn read_limited_body(mut resp: reqwest::Response, limit: usize) -> Result<Vec<u8>, String> {
    let mut out = Vec::new();
    while let Some(chunk) = resp.chunk().await.map_err(|e| e.to_string())? {
        if out.len() + chunk.len() > limit {
            out.extend_from_slice(&chunk[..limit.saturating_sub(out.len())]);
            break;
        }
        out.extend_from_slice(&chunk);
    }
    Ok(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ip_validation() {
        assert_eq!(validate_ip(" 1.2.3.4 ").unwrap(), "1.2.3.4");
        assert!(validate_ip("not-an-ip").is_err());
        assert_eq!(
            parse_ipify(br#"{"ip":"8.8.8.8"}"#).unwrap(),
            "8.8.8.8"
        );
        assert_eq!(
            parse_cloudflare(b"fl=1\nip=9.9.9.9\nts=1\n").unwrap(),
            "9.9.9.9"
        );
    }

    #[tokio::test]
    async fn invalid_params_rejected() {
        let r = test_exit_through_single_port(0, "", "", &[]).await;
        assert!(!r.ok);
        assert_eq!(r.latency_ms, -1);
        assert_eq!(r.error.as_deref(), Some("invalid sing-box test parameters"));
    }
}
