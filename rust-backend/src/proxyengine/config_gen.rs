//! Deterministic sing-box single-port config generation (mirrors `internal/proxyengine/config_gen.go`).

use std::collections::{BTreeMap, HashSet};

use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use sha2::{Digest, Sha256};

use crate::db::models::ProxyNode;
use crate::proxy_mode::{PROXY_NODE_STATUS_ACTIVE, PROXY_TARGET_PREFIX_GROUP};

pub const DEFAULT_URLTEST_URL: &str = "https://www.gstatic.com/generate_204";
pub const DEFAULT_URLTEST_TOLERANCE: i32 = 50;
pub const DEFAULT_URLTEST_INTERVAL: &str = "5m";
pub const MIN_URLTEST_SECONDS: i64 = 5 * 60;
pub const MAX_URLTEST_SECONDS: i64 = 60 * 60;

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ProxyGroup {
    pub target: String,
    pub auth_user: String,
    pub subscription_id: u32,
    pub name: String,
    pub region: String,
    pub node_keys: Vec<String>,
    pub node_count: usize,
}

#[derive(Debug, Clone)]
pub struct ConfigOptions {
    pub listen_port: i32,
    pub auth_password: String,
    pub url_test_interval: String,
    pub nodes: Vec<ProxyNode>,
    pub sub_names: BTreeMap<u32, String>,
    pub legacy_dns: bool,
}

#[derive(Debug, Clone)]
pub struct GeneratedConfig {
    pub json: Vec<u8>,
    pub hash: String,
    pub active_node_count: usize,
    pub groups: Vec<ProxyGroup>,
    pub active_users: HashSet<String>,
}

pub fn group_auth_user_all(sub_id: u32) -> String {
    format!("g_sub{sub_id}_all")
}

pub fn group_auth_user_region(sub_id: u32, region: &str) -> String {
    let clean = region.trim().to_ascii_lowercase();
    let clean = if clean.is_empty() { "other".to_string() } else { clean };
    format!("g_sub{sub_id}_{clean}")
}

/// Derive urltest groups by subscription and region (only groups with >= 2 nodes).
pub fn derive_url_test_groups(
    nodes: &[ProxyNode],
    sub_names: &BTreeMap<u32, String>,
) -> Vec<ProxyGroup> {
    let mut by_sub: BTreeMap<u32, Vec<String>> = BTreeMap::new();
    let mut by_sub_region: BTreeMap<u32, BTreeMap<String, Vec<String>>> = BTreeMap::new();

    for node in nodes {
        if node.status != PROXY_NODE_STATUS_ACTIVE || node.node_key.trim().is_empty() {
            continue;
        }
        by_sub
            .entry(node.subscription_id)
            .or_default()
            .push(node.node_key.clone());
        let region = node.region.trim().to_string();
        if region.is_empty() || region.eq_ignore_ascii_case("Other") {
            continue;
        }
        by_sub_region
            .entry(node.subscription_id)
            .or_default()
            .entry(region)
            .or_default()
            .push(node.node_key.clone());
    }

    let mut groups = Vec::new();
    for (sub_id, mut all_keys) in by_sub {
        let sub_label = sub_names
            .get(&sub_id)
            .map(|s| s.trim().to_string())
            .filter(|s| !s.is_empty())
            .unwrap_or_else(|| format!("Sub #{sub_id}"));
        all_keys.sort();
        if all_keys.len() >= 2 {
            let auth_user = group_auth_user_all(sub_id);
            groups.push(ProxyGroup {
                target: format!("{PROXY_TARGET_PREFIX_GROUP}{auth_user}"),
                auth_user,
                subscription_id: sub_id,
                name: format!("{sub_label} · ALL"),
                region: "ALL".into(),
                node_count: all_keys.len(),
                node_keys: all_keys,
            });
        }
        if let Some(region_map) = by_sub_region.get(&sub_id) {
            let mut regions: Vec<&String> = region_map.keys().collect();
            regions.sort();
            for region in regions {
                let mut keys = region_map.get(region).cloned().unwrap_or_default();
                keys.sort();
                if keys.len() < 2 {
                    continue;
                }
                let auth_user = group_auth_user_region(sub_id, region);
                groups.push(ProxyGroup {
                    target: format!("{PROXY_TARGET_PREFIX_GROUP}{auth_user}"),
                    auth_user,
                    subscription_id: sub_id,
                    name: format!("{sub_label} · {region}"),
                    region: region.clone(),
                    node_count: keys.len(),
                    node_keys: keys,
                });
            }
        }
    }
    groups
}

fn parse_duration_seconds(raw: &str) -> Option<i64> {
    crate::settings::parse_go_duration(raw)
}

/// Generate the complete sing-box single-port multi-exit config.
pub fn generate_singbox_config(opts: &ConfigOptions) -> Result<GeneratedConfig, String> {
    if !(1024..=65535).contains(&opts.listen_port) {
        return Err(format!("invalid listen port: {}", opts.listen_port));
    }
    if opts.auth_password.trim().is_empty() {
        return Err("auth password is required".into());
    }
    if opts
        .auth_password
        .chars()
        .any(|c| matches!(c, ':' | '@' | ' ' | '\t' | '\r' | '\n'))
    {
        return Err("auth password contains forbidden characters".into());
    }

    let interval = {
        let trimmed = opts.url_test_interval.trim();
        let candidate = if trimmed.is_empty() {
            DEFAULT_URLTEST_INTERVAL
        } else {
            trimmed
        };
        match parse_duration_seconds(candidate) {
            Some(d) if (MIN_URLTEST_SECONDS..=MAX_URLTEST_SECONDS).contains(&d) => candidate.to_string(),
            _ => DEFAULT_URLTEST_INTERVAL.to_string(),
        }
    };

    let mut active_nodes: Vec<&ProxyNode> = opts
        .nodes
        .iter()
        .filter(|n| {
            n.status == PROXY_NODE_STATUS_ACTIVE
                && !n.node_key.trim().is_empty()
                && !n.outbound_json.trim().is_empty()
                && !n
                    .node_key
                    .chars()
                    .any(|c| matches!(c, ':' | '@' | ' ' | '\t' | '\r' | '\n'))
        })
        .collect();
    active_nodes.sort_by(|a, b| a.node_key.cmp(&b.node_key));

    let active_owned: Vec<ProxyNode> = active_nodes.iter().map(|n| (*n).clone()).collect();
    let groups = derive_url_test_groups(&active_owned, &opts.sub_names);

    let mut users: Vec<Value> = Vec::new();
    let mut outbounds: Vec<Value> = Vec::new();
    let mut rules: Vec<Value> = Vec::new();
    let mut active_users: HashSet<String> = HashSet::new();

    for node in &active_nodes {
        let Ok(mut ob) = serde_json::from_str::<Map<String, Value>>(&node.outbound_json) else {
            continue;
        };
        ob.insert("tag".into(), Value::String(node.node_key.clone()));
        outbounds.push(Value::Object(ob));
        users.push(json!({"username": node.node_key, "password": opts.auth_password}));
        rules.push(json!({"auth_user": [node.node_key], "outbound": node.node_key}));
        active_users.insert(node.node_key.clone());
    }

    for grp in &groups {
        let members: Vec<&String> = grp
            .node_keys
            .iter()
            .filter(|k| active_users.contains(*k))
            .collect();
        if members.len() < 2 {
            continue;
        }
        outbounds.push(json!({
            "type": "urltest",
            "tag": grp.auth_user,
            "outbounds": members,
            "url": DEFAULT_URLTEST_URL,
            "interval": interval,
            "tolerance": DEFAULT_URLTEST_TOLERANCE,
            "interrupt_exist_connections": false,
        }));
        users.push(json!({"username": grp.auth_user, "password": opts.auth_password}));
        rules.push(json!({"auth_user": [grp.auth_user], "outbound": grp.auth_user}));
        active_users.insert(grp.auth_user.clone());
    }

    // Final unconditional reject: unmatched traffic must never fall back to direct.
    rules.push(json!({"action": "reject"}));

    if outbounds.is_empty() {
        outbounds.push(json!({"type": "direct", "tag": "unused-placeholder"}));
    }

    let mut inbound = Map::new();
    inbound.insert("type".into(), json!("mixed"));
    inbound.insert("tag".into(), json!("mixed-in"));
    inbound.insert("listen".into(), json!("127.0.0.1"));
    inbound.insert("listen_port".into(), json!(opts.listen_port));
    if !users.is_empty() {
        inbound.insert("users".into(), Value::Array(users));
    }

    let (dns_cfg, route_cfg) = if opts.legacy_dns {
        (
            json!({
                "servers": [{"tag": "dns-local", "address": "local"}],
                "strategy": "prefer_ipv4"
            }),
            json!({"rules": rules}),
        )
    } else {
        (
            json!({
                "servers": [{"tag": "dns-local", "type": "local"}],
                "strategy": "prefer_ipv4"
            }),
            json!({"rules": rules, "default_domain_resolver": "dns-local"}),
        )
    };

    let doc = json!({
        "log": {"level": "warn", "timestamp": true},
        "dns": dns_cfg,
        "inbounds": [Value::Object(inbound)],
        "outbounds": outbounds,
        "route": route_cfg,
    });

    let encoded = serde_json::to_vec_pretty(&doc).map_err(|e| format!("marshal sing-box config: {e}"))?;
    let mut hasher = Sha256::new();
    hasher.update(&encoded);
    let hash = hex::encode(hasher.finalize());

    Ok(GeneratedConfig {
        json: encoded,
        hash,
        active_node_count: active_nodes.len(),
        groups,
        active_users,
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::db::models::ProxyNode;

    fn node(sub: u32, key: &str, region: &str, status: &str) -> ProxyNode {
        ProxyNode {
            id: 1,
            subscription_id: sub,
            node_key: key.to_string(),
            name: format!("node {key}"),
            protocol: "socks".into(),
            server: "example.invalid".into(),
            port: 1080,
            region: region.into(),
            outbound_json: format!(r#"{{"type":"socks","server":"example.invalid","server_port":1080,"tag":"{key}"}}"#),
            status: status.into(),
            last_latency_ms: 0,
            last_exit_ip: String::new(),
            last_checked_at: None,
            created_at: None,
            updated_at: None,
        }
    }

    #[test]
    fn derives_groups_only_when_two_or_more() {
        let nodes = vec![
            node(1, "n_a", "HK", "active"),
            node(1, "n_b", "HK", "active"),
            node(1, "n_c", "JP", "active"),
            node(1, "n_d", "Other", "active"),
            node(1, "n_e", "Other", "active"),
            node(1, "n_f", "HK", "missing"),
            node(2, "n_g", "US", "active"),
            node(2, "n_h", "US", "active"),
        ];
        let mut names = BTreeMap::new();
        names.insert(1, "SubA".to_string());
        let groups = derive_url_test_groups(&nodes, &names);
        let by_user: std::collections::HashMap<_, _> =
            groups.iter().map(|g| (g.auth_user.clone(), g.clone())).collect();
        assert!(by_user.contains_key("g_sub1_all"));
        assert!(by_user.contains_key("g_sub1_hk"));
        assert!(!by_user.contains_key("g_sub1_jp"), "single node region excluded");
        assert!(!by_user.contains_key("g_sub1_other"), "Other excluded");
        assert!(by_user.contains_key("g_sub2_all"));
        assert!(by_user.contains_key("g_sub2_us"));
        let hk = &by_user["g_sub1_hk"];
        assert_eq!(hk.target, "group:g_sub1_hk");
        assert_eq!(hk.node_keys, vec!["n_a".to_string(), "n_b".to_string()]);
        assert_eq!(hk.name, "SubA · HK");
        assert_eq!(by_user["g_sub1_all"].name, "SubA · ALL");
    }

    #[test]
    fn generates_deterministic_config_with_reject_rule() {
        let opts = ConfigOptions {
            listen_port: 10808,
            auth_password: "secretpass".into(),
            url_test_interval: "5m".into(),
            nodes: vec![
                node(1, "n_a", "HK", "active"),
                node(1, "n_b", "HK", "active"),
                node(1, "n_x", "JP", "missing"),
            ],
            sub_names: BTreeMap::new(),
            legacy_dns: false,
        };
        let gen1 = generate_singbox_config(&opts).unwrap();
        let gen2 = generate_singbox_config(&opts).unwrap();
        assert_eq!(gen1.hash, gen2.hash);
        assert_eq!(gen1.active_node_count, 2);
        // 2 nodes + g_sub1_all + g_sub1_hk groups derived from the 2 HK nodes.
        assert_eq!(gen1.active_users.len(), 4);
        let doc: Value = serde_json::from_slice(&gen1.json).unwrap();
        assert_eq!(doc["inbounds"][0]["listen"], "127.0.0.1");
        assert_eq!(doc["inbounds"][0]["listen_port"], 10808);
        assert_eq!(doc["inbounds"][0]["users"].as_array().unwrap().len(), 4);
        let rules = doc["route"]["rules"].as_array().unwrap();
        let last = rules.last().unwrap();
        assert_eq!(last["action"], "reject");
        assert!(last.get("outbound").is_none());
        // urltest has interrupt_exist_connections false
        let urltest = doc["outbounds"]
            .as_array()
            .unwrap()
            .iter()
            .find(|o| o["type"] == "urltest")
            .unwrap();
        assert_eq!(urltest["interrupt_exist_connections"], false);
        assert_eq!(doc["route"]["default_domain_resolver"], "dns-local");
        // Display name does not affect hash.
        let mut opts2 = opts.clone();
        opts2.nodes[0].name = "renamed node".into();
        let gen3 = generate_singbox_config(&opts2).unwrap();
        assert_eq!(gen1.hash, gen3.hash);
    }

    #[test]
    fn legacy_dns_and_placeholder() {
        let opts = ConfigOptions {
            listen_port: 10808,
            auth_password: "pw".into(),
            url_test_interval: "5m".into(),
            nodes: vec![node(1, "n_a", "HK", "missing")],
            sub_names: BTreeMap::new(),
            legacy_dns: true,
        };
        let gen = generate_singbox_config(&opts).unwrap();
        assert_eq!(gen.active_node_count, 0);
        let doc: Value = serde_json::from_slice(&gen.json).unwrap();
        assert_eq!(doc["dns"]["servers"][0]["address"], "local");
        assert_eq!(doc["outbounds"][0]["tag"], "unused-placeholder");
        assert!(doc["inbounds"][0].get("users").is_none());
        let rules = doc["route"]["rules"].as_array().unwrap();
        assert_eq!(rules.len(), 1);
        assert_eq!(rules[0]["action"], "reject");
    }

    #[test]
    fn rejects_bad_inputs() {
        let base = ConfigOptions {
            listen_port: 10808,
            auth_password: "pw".into(),
            url_test_interval: "5m".into(),
            nodes: vec![],
            sub_names: BTreeMap::new(),
            legacy_dns: false,
        };
        assert!(generate_singbox_config(&ConfigOptions { listen_port: 80, ..base.clone() }).is_err());
        assert!(generate_singbox_config(&ConfigOptions { auth_password: String::new(), ..base.clone() }).is_err());
        assert!(generate_singbox_config(&ConfigOptions { auth_password: "a:b".into(), ..base }).is_err());
    }
}
