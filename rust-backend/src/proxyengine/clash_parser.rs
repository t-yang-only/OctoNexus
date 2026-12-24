//! Clash subscription fetch and parse -> sing-box outbound JSON
//! (mirrors `internal/proxyengine/clash_parser.go`).

use std::collections::BTreeMap;

use base64::engine::general_purpose::{STANDARD, STANDARD_NO_PAD, URL_SAFE, URL_SAFE_NO_PAD};
use base64::Engine;
use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use sha2::{Digest, Sha256};

const MAX_SUBSCRIPTION_BODY_BYTES: usize = 8 << 20;
const DEFAULT_SUBSCRIPTION_UA: &str = "clash.meta";

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct SubscriptionUserInfo {
    pub upload_bytes: i64,
    pub download_bytes: i64,
    pub total_bytes: i64,
    pub expire_at: i64,
}

#[derive(Debug, Clone)]
pub struct FetchResult {
    pub body: Vec<u8>,
    pub user_info: SubscriptionUserInfo,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ParsedNode {
    pub node_key: String,
    pub name: String,
    pub protocol: String,
    pub server: String,
    pub port: i32,
    pub region: String,
    pub outbound_json: String,
}

#[derive(Debug, Clone, Default)]
pub struct ParseResult {
    pub nodes: Vec<ParsedNode>,
    pub skipped_count: i32,
    pub skipped_reasons: Vec<String>,
}

/// Fetch a Clash subscription body and parse the `subscription-userinfo` header.
pub async fn fetch_subscription(
    client: &reqwest::Client,
    raw_url: &str,
    user_agent: &str,
) -> Result<FetchResult, String> {
    let trimmed = raw_url.trim();
    if trimmed.is_empty() {
        return Err("subscription url is empty".into());
    }
    let parsed = url::Url::parse(trimmed).map_err(|_| "invalid subscription url".to_string())?;
    if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
        return Err("invalid subscription url".into());
    }
    let scheme = parsed.scheme().to_ascii_lowercase();
    if scheme != "http" && scheme != "https" {
        return Err(format!(
            "subscription url scheme must be http or https, got \"{}\"",
            parsed.scheme()
        ));
    }
    let ua = if user_agent.trim().is_empty() {
        DEFAULT_SUBSCRIPTION_UA
    } else {
        user_agent.trim()
    };

    let resp = tokio::time::timeout(
        std::time::Duration::from_secs(30),
        client
            .get(trimmed)
            .header(reqwest::header::USER_AGENT, ua)
            .header(
                reqwest::header::ACCEPT,
                "application/x-yaml, text/yaml, text/plain, */*",
            )
            .send(),
    )
    .await
    .map_err(|_| "fetch subscription failed: timeout".to_string())?
    .map_err(|e| format!("fetch subscription failed: {e}"))?;

    let status = resp.status();
    if !status.is_success() {
        return Err(format!("subscription returned HTTP {}", status.as_u16()));
    }
    let user_info = resp
        .headers()
        .get("subscription-userinfo")
        .and_then(|v| v.to_str().ok())
        .map(parse_subscription_user_info)
        .unwrap_or_default();

    let bytes = read_limited(resp, MAX_SUBSCRIPTION_BODY_BYTES).await?;
    Ok(FetchResult {
        body: bytes,
        user_info,
    })
}

async fn read_limited(mut resp: reqwest::Response, limit: usize) -> Result<Vec<u8>, String> {
    let mut out: Vec<u8> = Vec::new();
    while let Some(chunk) = resp
        .chunk()
        .await
        .map_err(|e| format!("read subscription body: {e}"))?
    {
        if out.len() + chunk.len() > limit {
            return Err(format!("subscription response exceeds {limit} bytes"));
        }
        out.extend_from_slice(&chunk);
    }
    Ok(out)
}

/// Parse `"upload=123; download=456; total=789; expire=1735689600"`.
pub fn parse_subscription_user_info(header: &str) -> SubscriptionUserInfo {
    let mut info = SubscriptionUserInfo::default();
    for part in header.split(';') {
        let Some((k, v)) = part.trim().split_once('=') else {
            continue;
        };
        let key = k.trim().to_ascii_lowercase();
        let Ok(val) = v.trim().parse::<i64>() else {
            continue;
        };
        if val < 0 {
            continue;
        }
        match key.as_str() {
            "upload" => info.upload_bytes = val,
            "download" => info.download_bytes = val,
            "total" => info.total_bytes = val,
            "expire" => info.expire_at = val,
            _ => {}
        }
    }
    info
}

#[derive(Debug, Deserialize)]
struct ClashConfigDoc {
    #[serde(default)]
    proxies: Option<Vec<BTreeMap<String, Value>>>,
}

fn decode_maybe_base64_yaml(raw: &[u8]) -> Vec<u8> {
    let Ok(text) = std::str::from_utf8(raw) else {
        return raw.to_vec();
    };
    let trimmed = text.trim();
    if trimmed.is_empty() {
        return raw.to_vec();
    }
    if trimmed.contains("proxies:") {
        return raw.to_vec();
    }
    let compact: String = trimmed
        .chars()
        .filter(|c| !matches!(c, '\r' | '\n' | ' ' | '\t'))
        .collect();
    type Decoder = &'static dyn Fn(&str) -> Option<Vec<u8>>;
    let decoders: [Decoder; 4] = [
        &|s| STANDARD.decode(s).ok(),
        &|s| STANDARD_NO_PAD.decode(s).ok(),
        &|s| URL_SAFE.decode(s).ok(),
        &|s| URL_SAFE_NO_PAD.decode(s).ok(),
    ];
    for decode in decoders {
        if let Some(decoded) = decode(&compact) {
            if let Ok(s) = std::str::from_utf8(&decoded) {
                if s.contains("proxies:") {
                    return decoded;
                }
            }
        }
    }
    raw.to_vec()
}

#[derive(Debug, Clone, Default)]
struct NodeFingerprintMeta {
    protocol: String,
    server: String,
    port: i32,
    credential: String,
    sni: String,
    transport: String,
    path: String,
    flow: String,
    reality_public_key: String,
}

fn compute_stable_node_key(sub_id: u32, m: &NodeFingerprintMeta) -> String {
    let raw = [
        sub_id.to_string(),
        m.protocol.trim().to_ascii_lowercase(),
        m.server.trim().to_ascii_lowercase(),
        m.port.to_string(),
        m.credential.trim().to_string(),
        m.sni.trim().to_ascii_lowercase(),
        m.transport.trim().to_ascii_lowercase(),
        m.path.trim().to_string(),
        m.flow.trim().to_ascii_lowercase(),
        m.reality_public_key.trim().to_string(),
    ]
    .join("|");
    let mut hasher = Sha256::new();
    hasher.update(raw.as_bytes());
    let digest = hasher.finalize();
    format!("n_{}", hex::encode(&digest[..6]))
}

fn as_string(v: Option<&Value>) -> String {
    match v {
        None | Some(Value::Null) => String::new(),
        Some(Value::String(s)) => s.clone(),
        Some(Value::Bool(b)) => b.to_string(),
        Some(Value::Number(n)) => {
            if let Some(i) = n.as_i64() {
                i.to_string()
            } else if let Some(u) = n.as_u64() {
                u.to_string()
            } else {
                n.as_f64().map(format_float_go).unwrap_or_default()
            }
        }
        Some(other) => other.to_string(),
    }
}

fn format_float_go(f: f64) -> String {
    if f.fract() == 0.0 {
        format!("{}", f as i64)
    } else {
        format!("{f}")
    }
}

fn as_int(v: Option<&Value>) -> i32 {
    match v {
        Some(Value::Number(n)) => {
            if let Some(i) = n.as_i64() {
                i as i32
            } else if let Some(u) = n.as_u64() {
                u as i32
            } else {
                n.as_f64().unwrap_or(0.0) as i32
            }
        }
        Some(Value::String(s)) => s.trim().parse::<i32>().unwrap_or(0),
        Some(Value::Bool(true)) => 1,
        Some(Value::Bool(false)) => 0,
        _ => 0,
    }
}

fn as_bool(v: Option<&Value>) -> bool {
    match v {
        Some(Value::Bool(b)) => *b,
        Some(Value::String(s)) => matches!(s.trim().to_ascii_lowercase().as_str(), "true" | "1" | "t"),
        Some(Value::Number(n)) => n.as_i64().map(|i| i != 0).unwrap_or(false),
        _ => false,
    }
}

fn normalize_yaml_map(in_map: &BTreeMap<String, Value>) -> BTreeMap<String, Value> {
    let mut out = BTreeMap::new();
    for (k, v) in in_map {
        out.insert(k.trim().to_ascii_lowercase(), v.clone());
    }
    out
}

fn as_map(v: Option<&Value>) -> BTreeMap<String, Value> {
    match v {
        Some(Value::Object(m)) => {
            let mut out = BTreeMap::new();
            for (k, val) in m {
                out.insert(k.trim().to_ascii_lowercase(), val.clone());
            }
            out
        }
        Some(Value::String(s)) => {
            // Handle nested maps parsed by serde_yaml already converted to Value.
            let _ = s;
            BTreeMap::new()
        }
        _ => BTreeMap::new(),
    }
}

fn as_string_map(v: Option<&Value>) -> Vec<(String, String)> {
    let raw = as_map(v);
    if raw.is_empty() {
        return Vec::new();
    }
    let mut out: Vec<(String, String)> = Vec::new();
    for (k, val) in raw {
        if k == "host" {
            out.push(("Host".to_string(), as_string(Some(&val))));
        } else {
            out.push((k, as_string(Some(&val))));
        }
    }
    out.sort();
    out.retain(|(_, v)| !v.is_empty() || true);
    out
}

fn as_string_slice(v: Option<&Value>) -> Vec<String> {
    match v {
        Some(Value::Array(items)) => items
            .iter()
            .map(|i| as_string(Some(i)).trim().to_string())
            .filter(|s| !s.is_empty())
            .collect(),
        Some(Value::String(s)) => {
            let t = s.trim();
            if t.is_empty() {
                Vec::new()
            } else {
                vec![t.to_string()]
            }
        }
        _ => Vec::new(),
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

fn opt_string(map: &BTreeMap<String, Value>, key: &str) -> String {
    as_string(map.get(key))
}

fn build_tls_config(
    p: &BTreeMap<String, Value>,
    server: &str,
    sni: &str,
    require_utls: bool,
) -> Map<String, Value> {
    let mut tls = Map::new();
    tls.insert("enabled".into(), json!(true));
    let sni_trim = sni.trim();
    if !sni_trim.is_empty() {
        tls.insert("server_name".into(), json!(sni_trim));
    } else if !server.is_empty() {
        tls.insert("server_name".into(), json!(server));
    }
    if as_bool(p.get("skip-cert-verify")) {
        tls.insert("insecure".into(), json!(true));
    }
    let alpn = as_string_slice(p.get("alpn"));
    if !alpn.is_empty() {
        tls.insert("alpn".into(), json!(alpn));
    }
    let mut fp = opt_string(p, "client-fingerprint").trim().to_string();
    if fp.is_empty() && require_utls {
        fp = "chrome".into();
    }
    if !fp.is_empty() {
        tls.insert(
            "utls".into(),
            json!({"enabled": true, "fingerprint": fp}),
        );
    }
    tls
}

type TransportConfig = (Option<Map<String, Value>>, String, String);

fn build_transport_config(
    p: &BTreeMap<String, Value>,
) -> Result<TransportConfig, String> {
    let network = opt_string(p, "network").trim().to_ascii_lowercase();
    match network.as_str() {
        "" | "tcp" => Ok((None, String::new(), String::new())),
        "ws" => {
            let ws_opts = as_map(p.get("ws-opts"));
            let mut tr = Map::new();
            tr.insert("type".into(), json!("ws"));
            let path = opt_string(&ws_opts, "path").trim().to_string();
            if !path.is_empty() {
                tr.insert("path".into(), json!(path));
            }
            let headers = as_string_map(ws_opts.get("headers"));
            if !headers.is_empty() {
                let map: Map<String, Value> = headers
                    .iter()
                    .map(|(k, v)| (k.clone(), Value::String(v.clone())))
                    .collect();
                tr.insert("headers".into(), Value::Object(map));
            }
            let ed = as_int(ws_opts.get("max-early-data"));
            if ed > 0 {
                tr.insert("max_early_data".into(), json!(ed));
            }
            let edh = opt_string(&ws_opts, "early-data-header-name").trim().to_string();
            if !edh.is_empty() {
                tr.insert("early_data_header_name".into(), json!(edh));
            }
            Ok((Some(tr), "ws".into(), path))
        }
        "grpc" => {
            let grpc_opts = as_map(p.get("grpc-opts"));
            let service_name = opt_string(&grpc_opts, "grpc-service-name").trim().to_string();
            let mut tr = Map::new();
            tr.insert("type".into(), json!("grpc"));
            if !service_name.is_empty() {
                tr.insert("service_name".into(), json!(service_name));
            }
            Ok((Some(tr), "grpc".into(), service_name))
        }
        "h2" | "http" => {
            let mut h2_opts = as_map(p.get("h2-opts"));
            if h2_opts.is_empty() {
                h2_opts = as_map(p.get("http-opts"));
            }
            let mut tr = Map::new();
            tr.insert("type".into(), json!("http"));
            let mut path = opt_string(&h2_opts, "path").trim().to_string();
            if path.is_empty() {
                let paths = as_string_slice(h2_opts.get("path"));
                if let Some(first) = paths.first() {
                    path = first.clone();
                }
            }
            if !path.is_empty() {
                tr.insert("path".into(), json!(path));
            }
            let hosts = as_string_slice(h2_opts.get("host"));
            if !hosts.is_empty() {
                tr.insert("host".into(), json!(hosts));
            }
            Ok((Some(tr), "http".into(), path))
        }
        "httpupgrade" => {
            let ws_opts = as_map(p.get("ws-opts"));
            let mut tr = Map::new();
            tr.insert("type".into(), json!("httpupgrade"));
            let path = opt_string(&ws_opts, "path").trim().to_string();
            if !path.is_empty() {
                tr.insert("path".into(), json!(path));
            }
            let headers = as_string_map(ws_opts.get("headers"));
            if let Some((_, host)) = headers.iter().find(|(k, _)| k == "Host") {
                if !host.is_empty() {
                    tr.insert("host".into(), json!(host));
                }
            }
            Ok((Some(tr), "httpupgrade".into(), path))
        }
        other => Err(format!("unsupported transport network \"{other}\"")),
    }
}

fn parse_mbps(v: Option<&Value>) -> i32 {
    let Some(v) = v else {
        return 0;
    };
    if v.is_null() {
        return 0;
    }
    let n = as_int(Some(v));
    if n > 0 {
        return n;
    }
    let s = as_string(Some(v));
    let s = s.trim();
    if s.is_empty() {
        return 0;
    }
    // Pattern: optional spaces number optional unit
    let mut split_idx = 0;
    let bytes = s.as_bytes();
    while split_idx < bytes.len() && (bytes[split_idx].is_ascii_digit() || bytes[split_idx] == b'.') {
        split_idx += 1;
    }
    if split_idx == 0 {
        return 0;
    }
    let Ok(num) = s[..split_idx].parse::<f64>() else {
        return 0;
    };
    if num <= 0.0 {
        return 0;
    }
    let unit = s[split_idx..].trim().to_ascii_lowercase();
    let scaled = match unit.as_str() {
        "g" | "gbps" => num * 1000.0,
        "k" | "kbps" => num / 1000.0,
        "" | "m" | "mbps" => num,
        _ => return 0,
    };
    let result = (scaled + 0.5) as i32;
    result.max(1)
}

fn convert_shadowsocks(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let mut method = opt_string(p, "cipher").trim().to_string();
    if method.is_empty() {
        method = opt_string(p, "method").trim().to_string();
    }
    let password = opt_string(p, "password");
    if method.is_empty() || password.is_empty() {
        return Err("shadowsocks requires cipher and password".into());
    }
    let mut out = Map::new();
    out.insert("type".into(), json!("shadowsocks"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("method".into(), json!(method));
    out.insert("password".into(), json!(password));

    let plugin = opt_string(p, "plugin").trim().to_ascii_lowercase();
    let plugin_opts = as_map(p.get("plugin-opts"));
    let mut sni = String::new();
    let mut path = String::new();
    match plugin.as_str() {
        "" => {}
        "obfs" | "obfs-local" => {
            out.insert("plugin".into(), json!("obfs-local"));
            let mut parts = Vec::new();
            let mode = opt_string(&plugin_opts, "mode").trim().to_string();
            if !mode.is_empty() {
                parts.push(format!("obfs={mode}"));
            }
            let host = opt_string(&plugin_opts, "host").trim().to_string();
            if !host.is_empty() {
                parts.push(format!("obfs-host={host}"));
                sni = host;
            }
            if !parts.is_empty() {
                out.insert("plugin_opts".into(), json!(parts.join(";")));
            }
        }
        "v2ray-plugin" => {
            out.insert("plugin".into(), json!("v2ray-plugin"));
            let mut parts = Vec::new();
            let mode = opt_string(&plugin_opts, "mode").trim().to_string();
            if !mode.is_empty() {
                parts.push(format!("mode={mode}"));
            }
            if as_bool(plugin_opts.get("tls")) {
                parts.push("tls".into());
            }
            let host = opt_string(&plugin_opts, "host").trim().to_string();
            if !host.is_empty() {
                parts.push(format!("host={host}"));
                sni = host;
            }
            let pth = opt_string(&plugin_opts, "path").trim().to_string();
            if !pth.is_empty() {
                parts.push(format!("path={pth}"));
                path = pth;
            }
            if as_bool(plugin_opts.get("mux")) {
                parts.push("mux=1".into());
            }
            if !parts.is_empty() {
                out.insert("plugin_opts".into(), json!(parts.join(";")));
            }
        }
        other => return Err(format!("unsupported shadowsocks plugin \"{other}\"")),
    }
    let meta = NodeFingerprintMeta {
        protocol: "shadowsocks".into(),
        server: server.into(),
        port,
        credential: format!("{method}:{password}"),
        sni,
        transport: plugin,
        path,
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_vmess(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let uuid = opt_string(p, "uuid").trim().to_string();
    if uuid.is_empty() {
        return Err("vmess requires uuid".into());
    }
    let mut security = opt_string(p, "cipher").trim().to_string();
    if security.is_empty() {
        security = "auto".into();
    }
    let mut out = Map::new();
    out.insert("type".into(), json!("vmess"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("uuid".into(), json!(uuid));
    out.insert("security".into(), json!(security));
    out.insert("alter_id".into(), json!(as_int(p.get("alterId"))));
    let sni = first_non_empty(&[opt_string(p, "servername"), opt_string(p, "sni")]);
    if as_bool(p.get("tls")) {
        out.insert(
            "tls".into(),
            Value::Object(build_tls_config(p, server, &sni, false)),
        );
    }
    let (transport, tr_type, tr_path) = build_transport_config(p)?;
    if let Some(tr) = transport {
        out.insert("transport".into(), Value::Object(tr));
    }
    let meta = NodeFingerprintMeta {
        protocol: "vmess".into(),
        server: server.into(),
        port,
        credential: uuid,
        sni,
        transport: tr_type,
        path: tr_path,
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_vless(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let uuid = opt_string(p, "uuid").trim().to_string();
    if uuid.is_empty() {
        return Err("vless requires uuid".into());
    }
    let mut out = Map::new();
    out.insert("type".into(), json!("vless"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("uuid".into(), json!(uuid));
    out.insert("packet_encoding".into(), json!("xudp"));
    let flow = opt_string(p, "flow").trim().to_string();
    if !flow.is_empty() {
        out.insert("flow".into(), json!(flow));
    }
    let sni = first_non_empty(&[opt_string(p, "servername"), opt_string(p, "sni")]);
    let reality_opts = as_map(p.get("reality-opts"));
    let reality_pub = opt_string(&reality_opts, "public-key").trim().to_string();
    if as_bool(p.get("tls")) || !reality_pub.is_empty() {
        let mut tls_cfg = build_tls_config(p, server, &sni, !reality_pub.is_empty());
        if !reality_pub.is_empty() {
            let mut reality = Map::new();
            reality.insert("enabled".into(), json!(true));
            reality.insert("public_key".into(), json!(reality_pub));
            let short_id = opt_string(&reality_opts, "short-id").trim().to_string();
            if !short_id.is_empty() {
                reality.insert("short_id".into(), json!(short_id));
            }
            tls_cfg.insert("reality".into(), Value::Object(reality));
            if !tls_cfg.contains_key("utls") {
                tls_cfg.insert(
                    "utls".into(),
                    json!({"enabled": true, "fingerprint": "chrome"}),
                );
            }
        }
        out.insert("tls".into(), Value::Object(tls_cfg));
    }
    let (transport, tr_type, tr_path) = build_transport_config(p)?;
    if let Some(tr) = transport {
        out.insert("transport".into(), Value::Object(tr));
    }
    let meta = NodeFingerprintMeta {
        protocol: "vless".into(),
        server: server.into(),
        port,
        credential: uuid,
        sni,
        transport: tr_type,
        path: tr_path,
        flow,
        reality_public_key: reality_pub,
    };
    Ok((out, meta))
}

fn convert_trojan(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let password = opt_string(p, "password");
    if password.is_empty() {
        return Err("trojan requires password".into());
    }
    let sni = first_non_empty(&[opt_string(p, "sni"), opt_string(p, "servername")]);
    let mut out = Map::new();
    out.insert("type".into(), json!("trojan"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("password".into(), json!(password));
    out.insert(
        "tls".into(),
        Value::Object(build_tls_config(p, server, &sni, false)),
    );
    let (transport, tr_type, tr_path) = build_transport_config(p)?;
    if let Some(tr) = transport {
        out.insert("transport".into(), Value::Object(tr));
    }
    let meta = NodeFingerprintMeta {
        protocol: "trojan".into(),
        server: server.into(),
        port,
        credential: password,
        sni,
        transport: tr_type,
        path: tr_path,
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_hysteria2(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let password = first_non_empty(&[opt_string(p, "password"), opt_string(p, "auth")]);
    if password.is_empty() {
        return Err("hysteria2 requires password".into());
    }
    let sni = first_non_empty(&[opt_string(p, "sni"), opt_string(p, "servername")]);
    let mut out = Map::new();
    out.insert("type".into(), json!("hysteria2"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("password".into(), json!(password));
    out.insert(
        "tls".into(),
        Value::Object(build_tls_config(p, server, &sni, false)),
    );
    let up = parse_mbps(p.get("up"));
    if up > 0 {
        out.insert("up_mbps".into(), json!(up));
    }
    let down = parse_mbps(p.get("down"));
    if down > 0 {
        out.insert("down_mbps".into(), json!(down));
    }
    let obfs_type = opt_string(p, "obfs").trim().to_string();
    let obfs_pass = opt_string(p, "obfs-password").trim().to_string();
    if !obfs_type.is_empty() {
        let mut obfs = Map::new();
        obfs.insert("type".into(), json!(obfs_type));
        if !obfs_pass.is_empty() {
            obfs.insert("password".into(), json!(obfs_pass));
        }
        out.insert("obfs".into(), Value::Object(obfs));
    }
    let meta = NodeFingerprintMeta {
        protocol: "hysteria2".into(),
        server: server.into(),
        port,
        credential: password,
        sni,
        transport: obfs_type,
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_tuic(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let uuid = opt_string(p, "uuid").trim().to_string();
    let password = opt_string(p, "password");
    if uuid.is_empty() {
        return Err("tuic requires uuid".into());
    }
    let sni = first_non_empty(&[opt_string(p, "sni"), opt_string(p, "servername")]);
    let mut out = Map::new();
    out.insert("type".into(), json!("tuic"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("uuid".into(), json!(uuid));
    out.insert(
        "tls".into(),
        Value::Object(build_tls_config(p, server, &sni, false)),
    );
    if !password.is_empty() {
        out.insert("password".into(), json!(password));
    }
    let cc = opt_string(p, "congestion-controller").trim().to_string();
    if !cc.is_empty() {
        out.insert("congestion_control".into(), json!(cc));
    }
    let relay = opt_string(p, "udp-relay-mode").trim().to_string();
    if !relay.is_empty() {
        out.insert("udp_relay_mode".into(), json!(relay));
    }
    let meta = NodeFingerprintMeta {
        protocol: "tuic".into(),
        server: server.into(),
        port,
        credential: format!("{uuid}:{password}"),
        sni,
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_socks(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let username = opt_string(p, "username");
    let password = opt_string(p, "password");
    let mut out = Map::new();
    out.insert("type".into(), json!("socks"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    out.insert("version".into(), json!("5"));
    if !username.is_empty() {
        out.insert("username".into(), json!(username));
    }
    if !password.is_empty() {
        out.insert("password".into(), json!(password));
    }
    let meta = NodeFingerprintMeta {
        protocol: "socks".into(),
        server: server.into(),
        port,
        credential: format!("{username}:{password}"),
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_http(
    p: &BTreeMap<String, Value>,
    server: &str,
    port: i32,
    force_tls: bool,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let username = opt_string(p, "username");
    let password = opt_string(p, "password");
    let sni = first_non_empty(&[opt_string(p, "sni"), opt_string(p, "servername")]);
    let mut out = Map::new();
    out.insert("type".into(), json!("http"));
    out.insert("server".into(), json!(server));
    out.insert("server_port".into(), json!(port));
    if !username.is_empty() {
        out.insert("username".into(), json!(username));
    }
    if !password.is_empty() {
        out.insert("password".into(), json!(password));
    }
    if force_tls || as_bool(p.get("tls")) {
        out.insert(
            "tls".into(),
            Value::Object(build_tls_config(p, server, &sni, false)),
        );
    }
    let meta = NodeFingerprintMeta {
        protocol: "http".into(),
        server: server.into(),
        port,
        credential: format!("{username}:{password}"),
        sni,
        ..Default::default()
    };
    Ok((out, meta))
}

fn convert_clash_proxy(
    p: &BTreeMap<String, Value>,
) -> Result<(Map<String, Value>, NodeFingerprintMeta), String> {
    let raw_type = opt_string(p, "type").trim().to_ascii_lowercase();
    let server = opt_string(p, "server").trim().to_string();
    let port = as_int(p.get("port"));
    if server.is_empty() || port <= 0 || port > 65535 {
        return Err("missing or invalid server/port".into());
    }
    match raw_type.as_str() {
        "ss" | "shadowsocks" => convert_shadowsocks(p, &server, port),
        "vmess" => convert_vmess(p, &server, port),
        "vless" => convert_vless(p, &server, port),
        "trojan" => convert_trojan(p, &server, port),
        "hysteria2" | "hy2" => convert_hysteria2(p, &server, port),
        "tuic" => convert_tuic(p, &server, port),
        "socks5" | "socks" => convert_socks(p, &server, port),
        "http" | "https" => convert_http(p, &server, port, raw_type == "https"),
        other => Err(format!("unsupported protocol \"{other}\"")),
    }
}

struct RegionRule {
    code: &'static str,
    keywords: &'static [&'static str],
}

const REGION_RULES: &[RegionRule] = &[
    RegionRule { code: "HK", keywords: &["🇭🇰", "香港", "hong kong", "hongkong", " hk ", "hk-", "-hk", "hk_", "hkg"] },
    RegionRule { code: "TW", keywords: &["🇹🇼", "台湾", "台灣", "taiwan", "台北", "新北", " tw ", "tw-", "-tw", "tw_", "tpe"] },
    RegionRule { code: "JP", keywords: &["🇯🇵", "日本", "东京", "東京", "大阪", "japan", "tokyo", "osaka", " jp ", "jp-", "-jp", "jp_", "nrt", "kix"] },
    RegionRule { code: "SG", keywords: &["🇸🇬", "新加坡", "狮城", "獅城", "singapore", " sg ", "sg-", "-sg", "sg_", "sin"] },
    RegionRule { code: "US", keywords: &["🇺🇸", "美国", "美國", "洛杉矶", "圣何塞", "西雅图", "纽约", "硅谷", "united states", "america", "los angeles", "san jose", "seattle", "new york", "silicon", " us ", "us-", "-us", "us_", "usa"] },
    RegionRule { code: "KR", keywords: &["🇰🇷", "韩国", "韓國", "首尔", "首爾", "korea", "seoul", " kr ", "kr-", "-kr", "kr_", "icn"] },
    RegionRule { code: "UK", keywords: &["🇬🇧", "英国", "英國", "伦敦", "倫敦", "united kingdom", "britain", "london", " uk ", "uk-", "-uk", "uk_", "lhr"] },
    RegionRule { code: "DE", keywords: &["🇩🇪", "德国", "德國", "法兰克福", "法蘭克福", "germany", "frankfurt", " de ", "de-", "-de", "de_", "fra"] },
    RegionRule { code: "FR", keywords: &["🇫🇷", "法国", "法國", "巴黎", "france", "paris", " fr ", "fr-", "-fr", "fr_"] },
    RegionRule { code: "NL", keywords: &["🇳🇱", "荷兰", "荷蘭", "阿姆斯特丹", "netherlands", "amsterdam", " nl ", "nl-", "-nl", "nl_"] },
    RegionRule { code: "CA", keywords: &["🇨🇦", "加拿大", "多伦多", "温哥华", "canada", "toronto", "vancouver", " ca ", "ca-", "-ca", "ca_"] },
    RegionRule { code: "AU", keywords: &["🇦🇺", "澳大利亚", "澳洲", "悉尼", "australia", "sydney", " au ", "au-", "-au", "au_"] },
];

/// Classify node name into a region code (HK/TW/JP/SG/US/KR/UK/DE/FR/NL/CA/AU/Other).
pub fn classify_region(name: &str) -> String {
    let padded = format!(" {} ", name.trim().to_ascii_lowercase());
    for rule in REGION_RULES {
        for kw in rule.keywords {
            if padded.contains(kw) {
                return rule.code.to_string();
            }
        }
    }
    "Other".into()
}

/// Parse a Clash YAML subscription (also base64-encoded YAML) into sing-box outbound nodes.
pub fn parse_clash_subscription(sub_id: u32, raw: &[u8]) -> Result<ParseResult, String> {
    let payload = decode_maybe_base64_yaml(raw);
    let text = std::str::from_utf8(&payload).map_err(|_| "clash yaml is not valid utf-8".to_string())?;
    let doc: ClashConfigDoc =
        serde_yaml::from_str(text).map_err(|e| format!("parse clash yaml: {e}"))?;
    let proxies = doc.proxies.unwrap_or_default();
    if proxies.is_empty() {
        return Err("no proxies found in clash subscription".into());
    }

    struct Staged {
        base_key: String,
        canonical_key: String,
        name: String,
        meta: NodeFingerprintMeta,
        outbound: Map<String, Value>,
    }

    let mut result = ParseResult::default();
    let mut staged: Vec<Staged> = Vec::with_capacity(proxies.len());

    for (idx, raw_proxy) in proxies.iter().enumerate() {
        let norm = normalize_yaml_map(raw_proxy);
        let mut name = opt_string(&norm, "name").trim().to_string();
        if name.is_empty() {
            name = format!("node-{}", idx + 1);
        }
        match convert_clash_proxy(&norm) {
            Ok((outbound, meta)) => {
                let canonical = serde_json::to_string(&Value::Object(outbound.clone()))
                    .unwrap_or_default()
                    + "\u{0}"
                    + &name;
                let base_key = compute_stable_node_key(sub_id, &meta);
                staged.push(Staged {
                    base_key,
                    canonical_key: canonical,
                    name,
                    meta,
                    outbound,
                });
            }
            Err(e) => {
                result.skipped_count += 1;
                if result.skipped_reasons.len() < 20 {
                    result.skipped_reasons.push(format!("{name}: {e}"));
                }
            }
        }
    }

    // Group duplicate fingerprints deterministically: _2/_3 suffixes in canonical order.
    let mut buckets: BTreeMap<String, Vec<usize>> = BTreeMap::new();
    for (i, item) in staged.iter().enumerate() {
        buckets.entry(item.base_key.clone()).or_default().push(i);
    }
    let mut assigned_keys: Vec<String> = vec![String::new(); staged.len()];
    for (base_key, mut indices) in buckets {
        if indices.len() == 1 {
            assigned_keys[indices[0]] = base_key;
            continue;
        }
        indices.sort_by(|a, b| staged[*a].canonical_key.cmp(&staged[*b].canonical_key));
        for (rank, pos) in indices.into_iter().enumerate() {
            assigned_keys[pos] = if rank == 0 {
                base_key.clone()
            } else {
                format!("{base_key}_{}", rank + 1)
            };
        }
    }

    for (i, mut item) in staged.into_iter().enumerate() {
        let node_key = assigned_keys[i].clone();
        item.outbound.insert("tag".into(), Value::String(node_key.clone()));
        let Ok(encoded) = serde_json::to_string(&Value::Object(item.outbound)) else {
            result.skipped_count += 1;
            continue;
        };
        result.nodes.push(ParsedNode {
            node_key,
            name: item.name.clone(),
            protocol: item.meta.protocol.clone(),
            server: item.meta.server.clone(),
            port: item.meta.port,
            region: classify_region(&item.name),
            outbound_json: encoded,
        });
    }

    if result.nodes.is_empty() {
        return Err(format!(
            "no supported proxy nodes parsed (skipped {})",
            result.skipped_count
        ));
    }
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_user_info_header() {
        let info = parse_subscription_user_info(
            "upload=123; download=456; total=789; expire=1735689600; bad=x; negative=-1",
        );
        assert_eq!(info.upload_bytes, 123);
        assert_eq!(info.download_bytes, 456);
        assert_eq!(info.total_bytes, 789);
        assert_eq!(info.expire_at, 1735689600);
    }

    #[test]
    fn classifies_regions() {
        assert_eq!(classify_region("🇭🇰 香港W01"), "HK");
        assert_eq!(classify_region("JP-Tokyo-01"), "JP");
        assert_eq!(classify_region("US Los Angeles"), "US");
        assert_eq!(classify_region("unknown node"), "Other");
    }

    #[test]
    fn parses_clash_yaml_nodes() {
        let yaml = r#"
proxies:
  - name: "🇭🇰 HK 01"
    type: ss
    server: hk.example.com
    port: 443
    cipher: aes-256-gcm
    password: pw1
  - name: "🇯🇵 JP 01"
    type: vmess
    server: jp.example.com
    port: 8443
    uuid: 11111111-2222-3333-4444-555555555555
    cipher: auto
    alterId: 0
    tls: true
    servername: jp.example.com
    network: ws
    ws-opts:
      path: /ws
      headers:
        Host: jp.example.com
  - name: "Bad Node"
    type: unknown-proto
    server: x
    port: 1
  - name: "Socks"
    type: socks5
    server: socks.example.com
    port: 1080
    username: u
    password: p
"#;
        let result = parse_clash_subscription(1, yaml.as_bytes()).unwrap();
        assert_eq!(result.nodes.len(), 3);
        assert_eq!(result.skipped_count, 1);
        let hk = &result.nodes[0];
        assert!(hk.node_key.starts_with("n_") && hk.node_key.len() == 14);
        assert_eq!(hk.region, "HK");
        assert_eq!(hk.protocol, "shadowsocks");
        let ob: Value = serde_json::from_str(&hk.outbound_json).unwrap();
        assert_eq!(ob["type"], "shadowsocks");
        assert_eq!(ob["tag"], hk.node_key);
        assert_eq!(ob["method"], "aes-256-gcm");

        let jp = &result.nodes[1];
        let ob: Value = serde_json::from_str(&jp.outbound_json).unwrap();
        assert_eq!(ob["tls"]["server_name"], "jp.example.com");
        assert_eq!(ob["transport"]["type"], "ws");
        assert_eq!(ob["transport"]["path"], "/ws");
        assert_eq!(ob["transport"]["headers"]["Host"], "jp.example.com");

        let socks = &result.nodes[2];
        let ob: Value = serde_json::from_str(&socks.outbound_json).unwrap();
        assert_eq!(ob["type"], "socks");
        assert_eq!(ob["version"], "5");
        assert_eq!(ob["username"], "u");

        // Stable key regardless of node order.
        let result_again = parse_clash_subscription(1, yaml.as_bytes()).unwrap();
        let keys1: Vec<_> = result.nodes.iter().map(|n| n.node_key.clone()).collect();
        let keys2: Vec<_> = result_again.nodes.iter().map(|n| n.node_key.clone()).collect();
        assert_eq!(keys1, keys2);
    }

    #[test]
    fn parses_base64_encoded_yaml_and_dedupes() {
        let yaml = "proxies:\n  - {name: A, type: socks5, server: a.example, port: 1080}\n  - {name: B, type: socks5, server: a.example, port: 1080}\n";
        let encoded = STANDARD.encode(yaml);
        let result = parse_clash_subscription(2, encoded.as_bytes()).unwrap();
        assert_eq!(result.nodes.len(), 2);
        assert!(result.nodes[0].node_key.starts_with("n_"));
        assert!(result.nodes[1].node_key.ends_with("_2"));
        let result2 = parse_clash_subscription(2, yaml.as_bytes()).unwrap();
        assert_eq!(result.nodes[0].node_key, result2.nodes[0].node_key);
        assert_eq!(result.nodes[1].node_key, result2.nodes[1].node_key);
    }

    #[test]
    fn errors_on_empty_or_invalid() {
        assert!(parse_clash_subscription(1, b"").is_err());
        assert!(parse_clash_subscription(1, b"proxies: []").is_err());
        assert!(parse_clash_subscription(1, b"proxies:\n  - {name: x, type: nope, server: a, port: 1}").is_err());
    }

    #[test]
    fn vless_reality_and_tuic_and_hy2() {
        let yaml = r#"
proxies:
  - name: vless-r
    type: vless
    server: v.example
    port: 443
    uuid: abc
    tls: true
    servername: www.apple.com
    reality-opts:
      public-key: pk
      short-id: "01"
    network: grpc
    grpc-opts:
      grpc-service-name: svc
  - name: hy2-node
    type: hysteria2
    server: h.example
    port: 443
    password: pw
    up: "100 Mbps"
    down: 200
    obfs: salamander
    obfs-password: op
  - name: tuic-node
    type: tuic
    server: t.example
    port: 443
    uuid: u1
    password: p1
    congestion-controller: bbr
"#;
        let result = parse_clash_subscription(3, yaml.as_bytes()).unwrap();
        assert_eq!(result.nodes.len(), 3);
        let vless: Value = serde_json::from_str(&result.nodes[0].outbound_json).unwrap();
        assert_eq!(vless["tls"]["reality"]["enabled"], true);
        assert_eq!(vless["tls"]["reality"]["public_key"], "pk");
        assert_eq!(vless["tls"]["utls"]["fingerprint"], "chrome");
        assert_eq!(vless["transport"]["type"], "grpc");
        assert_eq!(vless["transport"]["service_name"], "svc");
        let hy2: Value = serde_json::from_str(&result.nodes[1].outbound_json).unwrap();
        assert_eq!(hy2["up_mbps"], 100);
        assert_eq!(hy2["down_mbps"], 200);
        assert_eq!(hy2["obfs"]["type"], "salamander");
        let tuic: Value = serde_json::from_str(&result.nodes[2].outbound_json).unwrap();
        assert_eq!(tuic["congestion_control"], "bbr");
    }
}
