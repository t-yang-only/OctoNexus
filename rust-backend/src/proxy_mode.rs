//! Proxy mode / target helpers mirroring `internal/model/proxy_pool.go`.

pub const PROXY_MODE_INHERIT: &str = "inherit";
pub const PROXY_MODE_DIRECT: &str = "direct";
pub const PROXY_MODE_SYSTEM: &str = "system";
pub const PROXY_MODE_MANUAL: &str = "manual";
pub const PROXY_MODE_NODE: &str = "node";

pub const PROXY_FALLBACK_INHERIT: &str = "inherit";
pub const PROXY_FALLBACK_FAIL: &str = "fail";
pub const PROXY_FALLBACK_GROUP: &str = "group";
pub const PROXY_FALLBACK_DIRECT: &str = "direct";

pub const PROXY_NODE_STATUS_ACTIVE: &str = "active";
pub const PROXY_NODE_STATUS_MISSING: &str = "missing";

pub const PROXY_TARGET_PREFIX_NODE: &str = "node:";
pub const PROXY_TARGET_PREFIX_GROUP: &str = "group:";

pub fn normalize_channel_proxy_mode(mode: &str) -> Result<String, String> {
    let trimmed = mode.trim().to_ascii_lowercase();
    match trimmed.as_str() {
        "" | PROXY_MODE_DIRECT | PROXY_MODE_SYSTEM | PROXY_MODE_MANUAL | PROXY_MODE_NODE => {
            Ok(trimmed)
        }
        _ => Err(format!("invalid channel proxy_mode: \"{mode}\"")),
    }
}

pub fn normalize_key_proxy_mode(mode: &str) -> Result<String, String> {
    let trimmed = mode.trim().to_ascii_lowercase();
    match trimmed.as_str() {
        "" | PROXY_MODE_INHERIT => Ok(PROXY_MODE_INHERIT.to_string()),
        PROXY_MODE_DIRECT | PROXY_MODE_SYSTEM | PROXY_MODE_MANUAL | PROXY_MODE_NODE => {
            Ok(trimmed)
        }
        _ => Err(format!("invalid key proxy_mode: \"{mode}\"")),
    }
}

pub fn normalize_proxy_fallback(fallback: &str, allow_inherit: bool) -> Result<String, String> {
    let trimmed = fallback.trim().to_ascii_lowercase();
    if trimmed.is_empty() {
        return Ok(if allow_inherit {
            PROXY_FALLBACK_INHERIT.to_string()
        } else {
            PROXY_FALLBACK_FAIL.to_string()
        });
    }
    match trimmed.as_str() {
        PROXY_FALLBACK_FAIL | PROXY_FALLBACK_GROUP | PROXY_FALLBACK_DIRECT => Ok(trimmed),
        PROXY_FALLBACK_INHERIT if allow_inherit => Ok(trimmed),
        _ => Err(format!("invalid proxy_fallback: \"{fallback}\"")),
    }
}

/// Parse `node:<key>` / `group:<key>` -> (kind, auth_user). `auth_user` never contains a colon.
pub fn parse_proxy_target(raw: &str) -> Result<(String, String), String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("proxy target is empty".into());
    }
    let (kind, id) = if let Some(rest) = trimmed.strip_prefix(PROXY_TARGET_PREFIX_NODE) {
        ("node", rest.trim())
    } else if let Some(rest) = trimmed.strip_prefix(PROXY_TARGET_PREFIX_GROUP) {
        ("group", rest.trim())
    } else {
        return Err(format!(
            "proxy target must start with \"{PROXY_TARGET_PREFIX_NODE}\" or \"{PROXY_TARGET_PREFIX_GROUP}\""
        ));
    };
    if id.is_empty()
        || id
            .chars()
            .any(|c| matches!(c, ':' | '@' | '/' | '\\' | ' ' | '\t' | '\r' | '\n'))
    {
        return Err(format!("invalid proxy target identifier: \"{raw}\""));
    }
    Ok((kind.to_string(), id.to_string()))
}

/// Normalize WebSocket transport mode (`auto` default / `off`).
pub fn normalize_channel_ws_mode(mode: &str) -> Result<String, String> {
    let trimmed = mode.trim().to_ascii_lowercase();
    match trimmed.as_str() {
        "" | "auto" => Ok("auto".to_string()),
        "off" => Ok("off".to_string()),
        _ => Err(format!("invalid ws mode: {}", mode.trim())),
    }
}

/// Mask a subscription URL for display: hide userinfo, mask long path segments, redact query.
pub fn mask_subscription_url(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    let Ok(parsed) = url::Url::parse(trimmed) else {
        return "[REDACTED_URL]".into();
    };
    if parsed.host_str().map(|h| h.is_empty()).unwrap_or(true) {
        return "[REDACTED_URL]".into();
    }
    let mut out = String::new();
    if !parsed.scheme().is_empty() {
        out.push_str(parsed.scheme());
        out.push_str("://");
    }
    if !parsed.username().is_empty() || parsed.password().is_some() {
        out.push_str("***@");
    }
    if let Some(host) = parsed.host_str() {
        out.push_str(host);
    }
    if let Some(port) = parsed.port() {
        out.push(':');
        out.push_str(&port.to_string());
    }
    let path = parsed.path();
    if !path.is_empty() && path != "/" {
        let mut segments: Vec<String> = path
            .split('/')
            .map(|seg| {
                if seg.is_empty() {
                    return String::new();
                }
                let chars: Vec<char> = seg.chars().collect();
                if chars.len() > 12 {
                    let prefix: String = chars[..4].iter().collect();
                    let suffix: String = chars[chars.len() - 3..].iter().collect();
                    format!("{prefix}****{suffix}")
                } else {
                    seg.to_string()
                }
            })
            .collect();
        // Preserve leading empty segment for the root slash.
        if path.starts_with('/') && segments.first().map(|s| !s.is_empty()).unwrap_or(false) {
            segments.insert(0, String::new());
        }
        out.push_str(&segments.join("/"));
    }
    if parsed.query().is_some() {
        out.push_str("?[REDACTED]");
    }
    out
}

/// Sanitize text for errors/logs: redact URL credentials, singbox password, and extra secrets.
pub fn sanitize_proxy_text(text: &str, password: Option<&str>, extra_secrets: &[&str]) -> String {
    if text.is_empty() {
        return String::new();
    }
    let mut out = redact_url_credentials(text);
    if let Some(pw) = password {
        if !pw.is_empty() {
            out = out.replace(pw, "[REDACTED]");
        }
    }
    for secret in extra_secrets {
        if !secret.is_empty() {
            out = out.replace(secret, "[REDACTED]");
        }
    }
    out
}

/// Replace `scheme://user:pass@` credentials with `scheme://user:[REDACTED]@`.
pub fn redact_url_credentials(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let bytes = text.as_bytes();
    let mut i = 0;
    while i < bytes.len() {
        // Look for "://"
        if bytes[i..].starts_with(b"://") {
            out.push_str("://");
            i += 3;
            // Find authority end (whitespace, '/', '"', '\'', or end)
            let auth_start = i;
            let mut auth_end = i;
            while auth_end < bytes.len() {
                let c = bytes[auth_end] as char;
                if c.is_whitespace() || matches!(c, '/' | '"' | '\'' | ')' | ',' | ']' | '}') {
                    break;
                }
                auth_end += 1;
            }
            let authority = &text[auth_start..auth_end];
            if let Some(at) = authority.rfind('@') {
                let userinfo = &authority[..at];
                if let Some(colon) = userinfo.find(':') {
                    out.push_str(&userinfo[..colon]);
                    out.push_str(":[REDACTED]@");
                    out.push_str(&authority[at + 1..]);
                } else {
                    out.push_str(authority);
                }
            } else {
                out.push_str(authority);
            }
            i = auth_end;
            continue;
        }
        let ch = text[i..].chars().next().unwrap_or(' ');
        out.push(ch);
        i += ch.len_utf8();
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn normalizes_proxy_modes() {
        assert_eq!(normalize_channel_proxy_mode("").unwrap(), "");
        assert_eq!(normalize_channel_proxy_mode(" NODE ").unwrap(), "node");
        assert!(normalize_channel_proxy_mode("bad").is_err());
        assert_eq!(normalize_key_proxy_mode("").unwrap(), "inherit");
        assert_eq!(normalize_key_proxy_mode("direct").unwrap(), "direct");
        assert!(normalize_key_proxy_mode("inherit-x").is_err());
        assert_eq!(normalize_proxy_fallback("", true).unwrap(), "inherit");
        assert_eq!(normalize_proxy_fallback("", false).unwrap(), "fail");
        assert_eq!(normalize_proxy_fallback("group", false).unwrap(), "group");
        assert!(normalize_proxy_fallback("inherit", false).is_err());
    }

    #[test]
    fn parse_targets() {
        assert_eq!(parse_proxy_target("node:n_abc").unwrap(), ("node".into(), "n_abc".into()));
        assert_eq!(parse_proxy_target("group:g_sub1_hk").unwrap(), ("group".into(), "g_sub1_hk".into()));
        assert!(parse_proxy_target("").is_err());
        assert!(parse_proxy_target("n_abc").is_err());
        assert!(parse_proxy_target("node:a:b").is_err());
        assert!(parse_proxy_target("node:").is_err());
    }

    #[test]
    fn masks_urls() {
        assert_eq!(
            mask_subscription_url("https://example.com/sub/abcdefghijklmnop?token=secret"),
            "https://example.com/sub/abcd****nop?[REDACTED]"
        );
        assert_eq!(mask_subscription_url("https://u:p@example.com/api"), "https://***@example.com/api");
        assert_eq!(mask_subscription_url("not a url"), "[REDACTED_URL]");
    }

    #[test]
    fn redacts_credentials() {
        assert_eq!(
            redact_url_credentials("failed using http://user:pass@127.0.0.1:10808/path"),
            "failed using http://user:[REDACTED]@127.0.0.1:10808/path"
        );
        let s = sanitize_proxy_text("error pw123 http://a:b@host", Some("pw123"), &["https://sub.example/x"]);
        assert!(!s.contains("pw123"));
        assert!(!s.contains(":b@"));
        assert_eq!(normalize_channel_ws_mode(" OFF ").unwrap(), "off");
        assert!(normalize_channel_ws_mode("bad").is_err());
    }
}
