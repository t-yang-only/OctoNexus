//! Client IP + client type detection (mirrors `internal/relay/client_info.go`).

use std::net::{IpAddr, SocketAddr};

use axum::http::HeaderMap;

const MAX_CLIENT_IP_LEN: usize = 64;
const MAX_CLIENT_TYPE_LEN: usize = 64;
const MAX_USER_AGENT_LEN: usize = 512;
const UNKNOWN_CLIENT_TYPE: &str = "Unknown";

fn truncate_ascii(s: &str, max_len: usize) -> String {
    s.chars().take(max_len).collect()
}

fn header_trimmed(headers: &HeaderMap, name: &str) -> String {
    headers
        .get(name)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .trim()
        .to_string()
}

fn canonical_ip(ip: IpAddr) -> String {
    match ip {
        IpAddr::V6(v6) => match v6.to_ipv4_mapped() {
            Some(v4) => v4.to_string(),
            None => v6.to_string(),
        },
        IpAddr::V4(v4) => v4.to_string(),
    }
}

/// Normalize a candidate IP: trim quotes/spaces, strip ports and IPv6 brackets,
/// then canonicalize when it parses as an IP.
pub fn normalize_ip_candidate(raw: &str) -> String {
    let mut trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    trimmed = trimmed.trim_matches(|c| c == '"' || c == '\'');
    if let Ok(ip) = trimmed.parse::<IpAddr>() {
        return truncate_ascii(&canonical_ip(ip), MAX_CLIENT_IP_LEN);
    }
    if let Ok(sa) = trimmed.parse::<SocketAddr>() {
        return truncate_ascii(&canonical_ip(sa.ip()), MAX_CLIENT_IP_LEN);
    }
    let unbracketed = trimmed.trim_start_matches('[').trim_end_matches(']');
    if let Ok(ip) = unbracketed.parse::<IpAddr>() {
        return truncate_ascii(&canonical_ip(ip), MAX_CLIENT_IP_LEN);
    }
    truncate_ascii(trimmed, MAX_CLIENT_IP_LEN)
}

/// Extract the real client IP from trusted proxy headers, falling back to the
/// TCP peer address. Priority mirrors the Go implementation:
/// CF-Connecting-IP -> True-Client-IP -> X-Real-IP -> X-Forwarded-For -> peer.
pub fn extract_client_ip(headers: &HeaderMap, peer: Option<SocketAddr>) -> String {
    for key in ["cf-connecting-ip", "true-client-ip", "x-real-ip"] {
        if let Some(raw) = headers.get(key).and_then(|v| v.to_str().ok()) {
            let ip = normalize_ip_candidate(raw);
            if !ip.is_empty() {
                return ip;
            }
        }
    }
    if let Some(xff) = headers.get("x-forwarded-for").and_then(|v| v.to_str().ok()) {
        for part in xff.split(',') {
            let ip = normalize_ip_candidate(part);
            if !ip.is_empty() {
                return ip;
            }
        }
    }
    peer.map(|sa| normalize_ip_candidate(&sa.ip().to_string()))
        .unwrap_or_default()
}

fn contains_any(haystack: &str, patterns: &[&str]) -> bool {
    patterns.iter().any(|p| haystack.contains(p))
}

/// Classify the client from User-Agent plus the same OpenAI/Anthropic/Stainless
/// metadata headers used by the Go server.
pub fn classify_client_type(user_agent: &str, headers: &HeaderMap) -> String {
    let ua = user_agent.trim().to_ascii_lowercase();
    let title = header_trimmed(headers, "x-title").to_ascii_lowercase();
    let mut referer = header_trimmed(headers, "http-referer").to_ascii_lowercase();
    if referer.is_empty() {
        referer = header_trimmed(headers, "referer").to_ascii_lowercase();
    }
    let stainless_lang = header_trimmed(headers, "x-stainless-lang").to_ascii_lowercase();
    let stainless_package = header_trimmed(headers, "x-stainless-package-version").to_ascii_lowercase();
    let combined = format!("{ua} {title} {referer}").trim().to_string();

    // 1. Common AI coding assistants / desktop apps / proxy clients.
    let app = if contains_any(&combined, &["claude-cli", "claude-code", "claude code"]) {
        Some("Claude Code")
    } else if contains_any(&combined, &["codex_cli", "codex-cli", "codex/", "openai-codex", "codex "]) {
        Some("Codex CLI")
    } else if contains_any(&combined, &["cursor/", "cursor ", "cursor.sh", "cursor.com"]) {
        Some("Cursor")
    } else if contains_any(&combined, &["windsurf", "codeium"]) {
        Some("Windsurf")
    } else if contains_any(&combined, &["roo-code", "roo code", "roocode"]) {
        Some("Roo Code")
    } else if combined.contains("cline") {
        Some("Cline")
    } else if contains_any(&combined, &["cherry-studio", "cherrystudio", "cherry studio"]) {
        Some("Cherry Studio")
    } else if combined.contains("opencode") {
        Some("OpenCode")
    } else if combined.contains("aider") {
        Some("Aider")
    } else if contains_any(&combined, &["continue.dev", "continue/", "continue "]) {
        Some("Continue")
    } else if combined.contains("chatbox") {
        Some("ChatBox")
    } else if contains_any(&combined, &["lobechat", "lobe-chat", "lobehub"]) {
        Some("LobeChat")
    } else if contains_any(&combined, &["nextchat", "chatgpt-next-web"]) {
        Some("NextChat")
    } else if contains_any(&combined, &["open-webui", "openwebui"]) {
        Some("Open WebUI")
    } else if combined.contains("dify") {
        Some("Dify")
    } else if contains_any(&combined, &["silicone", "sillytavern", "silly-tavern"]) {
        Some("SillyTavern")
    } else if combined.contains("trae") {
        Some("Trae")
    } else if contains_any(&combined, &["zed/", "zed "]) {
        Some("Zed")
    } else if contains_any(&combined, &["jetbrains", "intellij"]) {
        Some("JetBrains AI")
    } else if contains_any(&combined, &["antigravity", "orca"]) {
        Some("Antigravity")
    } else {
        None
    };
    if let Some(label) = app {
        return label.to_string();
    }

    // 2. Official SDKs (OpenAI / Anthropic / Stainless).
    let sdk = if contains_any(&ua, &["anthropic-python", "anthropic/python"]) {
        Some("Anthropic Python")
    } else if contains_any(&ua, &["anthropic-typescript", "anthropic-js", "anthropic/js", "anthropic/node"]) {
        Some("Anthropic Node")
    } else if contains_any(&ua, &["anthropic-go", "anthropic-sdk"]) {
        Some("Anthropic SDK")
    } else if contains_any(&ua, &["openai/python", "asyncopenai/python", "openai-python"]) {
        Some("OpenAI Python")
    } else if contains_any(&ua, &["openai/js", "openai/node", "openai/typescript", "openai-node"]) {
        Some("OpenAI Node")
    } else if contains_any(&ua, &["openai-go", "openai/go"]) {
        Some("OpenAI Go")
    } else if contains_any(&ua, &["openai-java", "openai-dotnet", "openai-rust"]) {
        Some("OpenAI SDK")
    } else {
        None
    };
    if let Some(label) = sdk {
        return label.to_string();
    }

    let has_anthropic = !header_trimmed(headers, "anthropic-version").is_empty()
        || !header_trimmed(headers, "x-api-key").is_empty();
    if !stainless_lang.is_empty() || !stainless_package.is_empty() {
        let label = if stainless_lang.contains("python") {
            if has_anthropic { "Anthropic Python" } else { "OpenAI Python" }
        } else if contains_any(&stainless_lang, &["js", "ts", "node", "javascript", "typescript"]) {
            if has_anthropic { "Anthropic Node" } else { "OpenAI Node" }
        } else if stainless_lang.contains("go") {
            if has_anthropic { "Anthropic SDK" } else { "OpenAI Go" }
        } else if has_anthropic {
            "Anthropic SDK"
        } else {
            "OpenAI SDK"
        };
        return label.to_string();
    }

    // 3. Generic CLI / debugging tools / language HTTP libraries / browsers.
    let generic = if contains_any(&ua, &["curl/"]) {
        Some("cURL")
    } else if contains_any(&ua, &["postman", "insomnia", "apifox", "hoppscotch", "httpie"]) {
        Some("API Tool")
    } else if ua.contains("go-http-client") {
        Some("Go HTTP")
    } else if contains_any(
        &ua,
        &["python-httpx", "python-requests", "aiohttp", "python-urllib", "python/"],
    ) {
        Some("Python")
    } else if contains_any(
        &ua,
        &["undici", "node-fetch", "axios/", "got/", "node/", "bun/", "deno/"],
    ) {
        Some("Node.js")
    } else if contains_any(&ua, &["okhttp", "java/", "apache-httpclient"]) {
        Some("Java")
    } else if contains_any(&ua, &["reqwest", "hyper/"]) {
        Some("Rust")
    } else if ua.contains("mozilla/")
        && contains_any(&ua, &["chrome/", "safari/", "firefox/", "edg/", "webkit"])
    {
        Some("Browser")
    } else {
        None
    };
    if let Some(label) = generic {
        return label.to_string();
    }
    if ua.is_empty() {
        return UNKNOWN_CLIENT_TYPE.to_string();
    }

    // Readable fallback: first product token (without version), max 32 chars.
    let token = user_agent
        .split(' ')
        .next()
        .unwrap_or("")
        .split('/')
        .next()
        .unwrap_or("")
        .trim();
    if !token.is_empty() && token.len() <= 32 {
        truncate_ascii(token, MAX_CLIENT_TYPE_LEN)
    } else {
        "Other".to_string()
    }
}

/// Convenience wrapper: returns `(client_type, clipped_user_agent)`.
pub fn classify_client_info(headers: &HeaderMap) -> (String, String) {
    let ua = headers
        .get(axum::http::header::USER_AGENT)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.trim())
        .unwrap_or("");
    let user_agent = truncate_ascii(ua, MAX_USER_AGENT_LEN);
    let client_type = classify_client_type(&user_agent, headers);
    (client_type, user_agent)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn headers(pairs: &[(&str, &str)]) -> HeaderMap {
        let mut h = HeaderMap::new();
        for (k, v) in pairs {
            h.insert(
                axum::http::HeaderName::from_bytes(k.as_bytes()).unwrap(),
                axum::http::HeaderValue::from_str(v).unwrap(),
            );
        }
        h
    }

    #[test]
    fn client_ip_priority_and_fallback() {
        let h = headers(&[
            ("cf-connecting-ip", "203.0.113.10"),
            ("x-real-ip", "198.51.100.2"),
            ("x-forwarded-for", "192.0.2.1, 10.0.0.1"),
        ]);
        assert_eq!(
            extract_client_ip(&h, Some("127.0.0.1:45678".parse().unwrap())),
            "203.0.113.10"
        );

        let h = headers(&[
            ("x-real-ip", "198.51.100.20"),
            ("x-forwarded-for", "192.0.2.1, 10.0.0.1"),
        ]);
        assert_eq!(
            extract_client_ip(&h, Some("127.0.0.1:45678".parse().unwrap())),
            "198.51.100.20"
        );

        let h = headers(&[("x-forwarded-for", "192.0.2.55, 10.0.0.1")]);
        assert_eq!(
            extract_client_ip(&h, Some("127.0.0.1:45678".parse().unwrap())),
            "192.0.2.55"
        );

        let h = HeaderMap::new();
        assert_eq!(
            extract_client_ip(&h, Some("[2001:db8::1]:54321".parse().unwrap())),
            "2001:db8::1"
        );
        assert_eq!(
            extract_client_ip(&headers(&[("x-forwarded-for", "192.0.2.1:1234")]), None),
            "192.0.2.1"
        );
    }

    #[test]
    #[allow(clippy::type_complexity)]
    fn client_type_matches_go_rules() {
        let cases: Vec<(&str, Vec<(&str, &str)>, &str)> = vec![
            ("claude-cli/1.0.48 (external, cli)", vec![], "Claude Code"),
            ("codex_cli_rs/0.21.0 (Mac OS 15.0)", vec![], "Codex CLI"),
            ("Cursor/0.47.5", vec![], "Cursor"),
            (
                "Mozilla/5.0 Chrome/120.0",
                vec![("x-title", "Cherry Studio")],
                "Cherry Studio",
            ),
            (
                "OpenAI/Python 1.65.0",
                vec![("x-stainless-lang", "python")],
                "OpenAI Python",
            ),
            (
                "OpenAI/Python 2.54.0",
                vec![],
                "OpenAI Python",
            ),
            (
                "",
                vec![("x-stainless-lang", "js"), ("anthropic-version", "2023-06-01")],
                "Anthropic Node",
            ),
            ("curl/8.7.1", vec![], "cURL"),
            (
                "Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36",
                vec![],
                "Browser",
            ),
            ("", vec![], "Unknown"),
        ];
        for (ua, hdrs, want) in cases {
            let h = headers(&hdrs);
            assert_eq!(classify_client_type(ua, &h), want, "ua={ua}");
        }
    }
}
