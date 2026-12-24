//! Proxy routing resolution (mirrors `internal/proxyengine/resolver.go`).

use crate::db::models::{ChannelConfig, ChannelKeyConfig, ProxyNode};
use crate::proxy_mode::*;

/// Node lookup callback type used to resolve fallback group targets.
pub type NodeLookup<'a> = dyn Fn(&str) -> Option<ProxyNode> + Sync + 'a;

#[derive(Clone)]
pub struct ResolveInput<'a> {
    pub channel: &'a ChannelConfig,
    pub channel_key: Option<&'a ChannelKeyConfig>,
    pub global_proxy_url: &'a str,
    pub runtime: &'a crate::proxyengine::RuntimeSnapshot,
    pub node_lookup: Option<&'a NodeLookup<'a>>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ResolveOutput {
    pub mode: String,
    pub proxy_url: String,
    pub auth_user: String,
    pub fallback_used: String,
}

pub fn build_single_port_proxy_url(listen_port: i32, auth_user: &str, auth_password: &str) -> String {
    format!("http://{auth_user}:{auth_password}@127.0.0.1:{listen_port}")
}

fn parse_group_auth_user(auth_user: &str) -> Option<(u32, String)> {
    let rest = auth_user.strip_prefix("g_sub")?;
    let (id_part, region) = rest.split_once('_')?;
    let sub_id: u32 = id_part.parse().ok()?;
    if sub_id == 0 {
        return None;
    }
    Some((sub_id, region.to_string()))
}

/// Select effective rule: key-level (mode != "" && != inherit) > channel-level
/// (legacy fields derived when mode empty) -> (mode, manual_url, target, fallback).
pub fn select_effective_rule(
    channel: &ChannelConfig,
    key: Option<&ChannelKeyConfig>,
) -> (String, String, String, String) {
    let ch_mode_raw = channel.proxy_mode.trim().to_ascii_lowercase();
    let ch_mode = if ch_mode_raw.is_empty() {
        if !channel.proxy {
            PROXY_MODE_DIRECT.to_string()
        } else if channel.channel_proxy.trim().is_empty() {
            PROXY_MODE_SYSTEM.to_string()
        } else {
            PROXY_MODE_MANUAL.to_string()
        }
    } else {
        ch_mode_raw
    };
    let ch_fallback_raw = channel.proxy_fallback.trim().to_ascii_lowercase();
    let ch_fallback = if ch_fallback_raw.is_empty() || ch_fallback_raw == PROXY_FALLBACK_INHERIT {
        PROXY_FALLBACK_FAIL.to_string()
    } else {
        ch_fallback_raw
    };

    let mut mode = ch_mode;
    let mut manual_url = channel.channel_proxy.trim().to_string();
    let mut target = channel.proxy_target.trim().to_string();
    let mut fallback = ch_fallback;

    let Some(key) = key else {
        return (mode, manual_url, target, fallback);
    };
    let key_mode = key.proxy_mode.trim().to_ascii_lowercase();
    if key_mode.is_empty() || key_mode == PROXY_MODE_INHERIT {
        return (mode, manual_url, target, fallback);
    }
    mode = key_mode;
    manual_url = key.proxy_url.trim().to_string();
    target = key.proxy_target.trim().to_string();
    let key_fallback = key.proxy_fallback.trim().to_ascii_lowercase();
    if !key_fallback.is_empty() && key_fallback != PROXY_FALLBACK_INHERIT {
        fallback = key_fallback;
    }
    (mode, manual_url, target, fallback)
}

pub fn resolve_effective_proxy(
    channel: &ChannelConfig,
    channel_key: Option<&ChannelKeyConfig>,
    global_proxy_url: &str,
    runtime: &crate::proxyengine::RuntimeSnapshot,
    node_lookup: Option<&NodeLookup<'_>>,
) -> Result<ResolveOutput, String> {
    let (mode, manual_url, target, fallback) = select_effective_rule(channel, channel_key);
    match mode.as_str() {
        PROXY_MODE_DIRECT => Ok(ResolveOutput {
            mode: PROXY_MODE_DIRECT.into(),
            ..Default::default()
        }),
        PROXY_MODE_SYSTEM => {
            let sys = global_proxy_url.trim();
            if sys.is_empty() {
                return Err("system proxy_url is empty".into());
            }
            Ok(ResolveOutput {
                mode: PROXY_MODE_SYSTEM.into(),
                proxy_url: sys.to_string(),
                ..Default::default()
            })
        }
        PROXY_MODE_MANUAL => {
            if manual_url.is_empty() {
                return Err("manual proxy url is empty".into());
            }
            Ok(ResolveOutput {
                mode: PROXY_MODE_MANUAL.into(),
                proxy_url: manual_url,
                ..Default::default()
            })
        }
        PROXY_MODE_NODE => resolve_node_proxy(&target, &fallback, runtime, node_lookup),
        other => Err(format!("unsupported proxy mode: \"{other}\"")),
    }
}

fn resolve_node_proxy(
    raw_target: &str,
    fallback: &str,
    runtime: &crate::proxyengine::RuntimeSnapshot,
    node_lookup: Option<&NodeLookup<'_>>,
) -> Result<ResolveOutput, String> {
    let parsed = parse_proxy_target(raw_target);
    let (kind, auth_user) = match parsed {
        Ok(v) => v,
        Err(e) => return handle_node_fallback(fallback, "", "", runtime, &e),
    };

    if runtime.enabled
        && runtime.running
        && runtime.listen_port > 0
        && !runtime.auth_password.is_empty()
        && runtime.active_users.contains(&auth_user)
    {
        return Ok(ResolveOutput {
            mode: PROXY_MODE_NODE.into(),
            proxy_url: build_single_port_proxy_url(runtime.listen_port, &auth_user, &runtime.auth_password),
            auth_user,
            fallback_used: String::new(),
        });
    }

    let reason = if !runtime.enabled || !runtime.running {
        format!("sing-box proxy engine is not running for target \"{raw_target}\"")
    } else {
        format!("proxy target \"{raw_target}\" is missing or inactive")
    };

    let mut sub_id: u32 = 0;
    let mut region = String::new();
    if kind == "node" {
        if let Some(lookup) = node_lookup {
            if let Some(node) = lookup(&auth_user) {
                sub_id = node.subscription_id;
                region = node.region;
            }
        }
    } else if kind == "group" {
        if let Some((sid, reg)) = parse_group_auth_user(&auth_user) {
            sub_id = sid;
            region = reg;
        }
    }
    handle_node_fallback(fallback, &sub_id.to_string(), &region, runtime, &reason)
}

fn handle_node_fallback(
    fallback: &str,
    sub_id_str: &str,
    region: &str,
    runtime: &crate::proxyengine::RuntimeSnapshot,
    cause: &str,
) -> Result<ResolveOutput, String> {
    match fallback {
        PROXY_FALLBACK_DIRECT => Ok(ResolveOutput {
            mode: PROXY_MODE_DIRECT.into(),
            fallback_used: PROXY_FALLBACK_DIRECT.into(),
            ..Default::default()
        }),
        PROXY_FALLBACK_GROUP => {
            if runtime.enabled
                && runtime.running
                && runtime.listen_port > 0
                && !runtime.auth_password.is_empty()
                && !sub_id_str.is_empty()
            {
                if let Ok(sub_id) = sub_id_str.parse::<u32>() {
                    if sub_id > 0 {
                        let mut candidates: Vec<String> = Vec::new();
                        let clean_region = region.trim();
                        if !clean_region.is_empty()
                            && !clean_region.eq_ignore_ascii_case("Other")
                            && !clean_region.eq_ignore_ascii_case("ALL")
                        {
                            candidates.push(crate::proxyengine::group_auth_user_region(sub_id, clean_region));
                        }
                        candidates.push(crate::proxyengine::group_auth_user_all(sub_id));
                        for candidate in candidates {
                            if runtime.active_users.contains(&candidate) {
                                return Ok(ResolveOutput {
                                    mode: PROXY_MODE_NODE.into(),
                                    proxy_url: build_single_port_proxy_url(
                                        runtime.listen_port,
                                        &candidate,
                                        &runtime.auth_password,
                                    ),
                                    auth_user: candidate.clone(),
                                    fallback_used: format!("{PROXY_TARGET_PREFIX_GROUP}{candidate}"),
                                });
                            }
                        }
                    }
                }
            }
            Err(format!("{cause} (group fallback unavailable)"))
        }
        _ => Err(cause.to_string()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::db::models::ChannelConfig;
    use crate::proxyengine::RuntimeSnapshot;
    use std::collections::HashSet;

    fn channel_with(proxy: bool, channel_proxy: &str, mode: &str, target: &str, fallback: &str) -> ChannelConfig {
        ChannelConfig {
            proxy,
            channel_proxy: channel_proxy.into(),
            proxy_mode: mode.into(),
            proxy_target: target.into(),
            proxy_fallback: fallback.into(),
            ..Default::default()
        }
    }

    fn runtime() -> RuntimeSnapshot {
        let mut users = HashSet::new();
        users.insert("n_a".to_string());
        users.insert("g_sub1_hk".to_string());
        users.insert("g_sub1_all".to_string());
        RuntimeSnapshot {
            enabled: true,
            running: true,
            listen_port: 10808,
            auth_password: "pw".into(),
            active_users: users,
            groups: Vec::new(),
        }
    }

    #[test]
    fn priority_and_legacy_derivation() {
        let rt = RuntimeSnapshot::default();
        // legacy fields: proxy=false -> direct
        let ch = channel_with(false, "", "", "", "");
        let out = resolve_effective_proxy(&ch, None, "http://sys:8080", &rt, None).unwrap();
        assert_eq!(out.mode, "direct");
        // proxy=true & channel_proxy empty -> system
        let ch = channel_with(true, "", "", "", "");
        let out = resolve_effective_proxy(&ch, None, "http://sys:8080", &rt, None).unwrap();
        assert_eq!(out.mode, "system");
        assert_eq!(out.proxy_url, "http://sys:8080");
        // proxy=true & channel_proxy set -> manual
        let ch = channel_with(true, "http://manual:1", "", "", "");
        let out = resolve_effective_proxy(&ch, None, "http://sys:8080", &rt, None).unwrap();
        assert_eq!(out.mode, "manual");
        assert_eq!(out.proxy_url, "http://manual:1");
        // key overrides channel
        let ch = channel_with(true, "http://manual:1", "manual", "", "");
        let key = ChannelKeyConfig {
            proxy_mode: "direct".into(),
            ..Default::default()
        };
        let out = resolve_effective_proxy(&ch, Some(&key), "", &rt, None).unwrap();
        assert_eq!(out.mode, "direct");
        // inherit key uses channel
        let key = ChannelKeyConfig {
            proxy_mode: "inherit".into(),
            ..Default::default()
        };
        let out = resolve_effective_proxy(&ch, Some(&key), "", &rt, None).unwrap();
        assert_eq!(out.mode, "manual");
    }

    #[test]
    fn node_mode_hits_active_user() {
        let rt = runtime();
        let ch = channel_with(false, "", "node", "node:n_a", "fail");
        let out = resolve_effective_proxy(&ch, None, "", &rt, None).unwrap();
        assert_eq!(out.mode, "node");
        assert_eq!(out.auth_user, "n_a");
        assert_eq!(out.proxy_url, "http://n_a:pw@127.0.0.1:10808");
    }

    #[test]
    fn node_fallback_chain() {
        let rt = runtime();
        // missing node + fail -> error mentioning target
        let ch = channel_with(false, "", "node", "node:n_missing", "fail");
        let err = resolve_effective_proxy(&ch, None, "", &rt, None).unwrap_err();
        assert!(err.contains("missing or inactive"));
        // missing node + direct -> direct with fallback_used
        let ch = channel_with(false, "", "node", "node:n_missing", "direct");
        let out = resolve_effective_proxy(&ch, None, "", &rt, None).unwrap();
        assert_eq!(out.mode, "direct");
        assert_eq!(out.fallback_used, "direct");
        // node lookup gives sub 1 / region HK -> group fallback g_sub1_hk
        let lookup = |key: &str| -> Option<ProxyNode> {
            if key == "n_missing" {
                Some(ProxyNode {
                    id: 1,
                    subscription_id: 1,
                    node_key: "n_missing".into(),
                    name: String::new(),
                    protocol: String::new(),
                    server: String::new(),
                    port: 0,
                    region: "HK".into(),
                    outbound_json: String::new(),
                    status: "missing".into(),
                    last_latency_ms: 0,
                    last_exit_ip: String::new(),
                    last_checked_at: None,
                    created_at: None,
                    updated_at: None,
                })
            } else {
                None
            }
        };
        let ch = channel_with(false, "", "node", "node:n_missing", "group");
        let out = resolve_effective_proxy(&ch, None, "", &rt, Some(&lookup)).unwrap();
        assert_eq!(out.mode, "node");
        assert_eq!(out.auth_user, "g_sub1_hk");
        assert_eq!(out.fallback_used, "group:g_sub1_hk");
        // group target missing region falls back to all group
        let ch = channel_with(false, "", "node", "group:g_sub1_jp", "group");
        let out = resolve_effective_proxy(&ch, None, "", &rt, None).unwrap();
        assert_eq!(out.auth_user, "g_sub1_all");
        // engine not running
        let rt_off = RuntimeSnapshot::default();
        let ch = channel_with(false, "", "node", "node:n_a", "fail");
        let err = resolve_effective_proxy(&ch, None, "", &rt_off, None).unwrap_err();
        assert!(err.contains("not running"));
    }
}
