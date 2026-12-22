//! HTTP client pool mirroring Go `internal/rhttp`:
//! - direct client (no env proxy, no total timeout so SSE is never cut)
//! - system proxy client (settings `proxy_url`)
//! - LRU pooled custom proxy clients keyed by full proxy URL (capacity 128)
//! - `reset_local_proxy_port` drops loopback clients after sing-box restarts.

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::Duration;

use reqwest::Client;

const POOL_CAPACITY: usize = 128;

struct PooledEntry {
    client: Client,
    host: String,
    port: u16,
    last_used: u64,
}

#[derive(Default)]
struct PoolInner {
    map: HashMap<String, PooledEntry>,
    tick: u64,
}

pub struct ClientPool {
    direct: Mutex<Option<Client>>,
    system: Mutex<Option<(String, Client)>>,
    pooled: Mutex<PoolInner>,
}

fn base_builder() -> reqwest::ClientBuilder {
    // Timeout::ZERO (no total timeout): SSE & slow-first-token models rely on
    // per-round cancellation tokens instead of client-level timeouts.
    Client::builder()
        .connect_timeout(Duration::from_secs(30))
        .pool_idle_timeout(Duration::from_secs(90))
        .pool_max_idle_per_host(16)
        .no_proxy()
}

impl Default for ClientPool {
    fn default() -> Self {
        Self::new()
    }
}

impl ClientPool {
    pub fn new() -> Self {
        Self {
            direct: Mutex::new(None),
            system: Mutex::new(None),
            pooled: Mutex::new(PoolInner::default()),
        }
    }

    /// Shared direct client (never uses environment proxies).
    pub fn direct(&self) -> Result<Client, String> {
        if let Ok(guard) = self.direct.lock() {
            if let Some(c) = guard.as_ref() {
                return Ok(c.clone());
            }
        }
        let client = base_builder()
            .build()
            .map_err(|e| format!("build direct http client: {e}"))?;
        if let Ok(mut guard) = self.direct.lock() {
            *guard = Some(client.clone());
        }
        Ok(client)
    }

    /// Build a client routed through the given proxy URL.
    fn build_proxied(proxy_url: &str) -> Result<(Client, String, u16), String> {
        let parsed = url::Url::parse(proxy_url).map_err(|e| format!("invalid proxy url: {e}"))?;
        let host = parsed.host_str().unwrap_or_default().to_string();
        let port = parsed.port().unwrap_or(0);
        let mut builder = Client::builder()
            .connect_timeout(Duration::from_secs(30))
            .pool_idle_timeout(Duration::from_secs(90))
            .pool_max_idle_per_host(16);
        let scheme = parsed.scheme();
        match scheme {
            "http" | "https" => {
                builder = builder.proxy(reqwest::Proxy::all(proxy_url).map_err(|e| {
                    format!("invalid proxy url: {e}")
                })?);
            }
            "socks5" | "socks5h" => {
                // reqwest's socks5h resolves DNS remotely, matching Go's x/net/proxy behavior.
                let normalized = proxy_url.replacen("socks5://", "socks5h://", 1);
                builder = builder.proxy(reqwest::Proxy::all(&normalized).map_err(|e| {
                    format!("invalid socks proxy: {e}")
                })?);
            }
            _ => return Err(format!("unsupported proxy scheme: {scheme}")),
        }
        let client = builder.build().map_err(|e| format!("build proxy client: {e}"))?;
        Ok((client, host, port))
    }

    /// Shared client for settings `proxy_url` (system proxy).
    pub fn system(&self, proxy_url: &str) -> Result<Client, String> {
        let target = proxy_url.trim();
        if target.is_empty() {
            return Err("proxy url is empty".into());
        }
        if let Ok(guard) = self.system.lock() {
            if let Some((current, client)) = guard.as_ref() {
                if current == target {
                    return Ok(client.clone());
                }
            }
        }
        let (client, _, _) = Self::build_proxied(target)?;
        if let Ok(mut guard) = self.system.lock() {
            *guard = Some((target.to_string(), client.clone()));
        }
        Ok(client)
    }

    /// LRU-pooled client keyed by full proxy URL (never evicts the system/direct clients).
    pub fn get_pooled(&self, proxy_url: &str) -> Result<Client, String> {
        let key = proxy_url.trim().to_string();
        if key.is_empty() {
            return Err("proxy url is empty".into());
        }
        {
            let mut guard = self.pooled.lock().map_err(|e| e.to_string())?;
            guard.tick = guard.tick.wrapping_add(1);
            let tick = guard.tick;
            if let Some(entry) = guard.map.get_mut(&key) {
                entry.last_used = tick;
                return Ok(entry.client.clone());
            }
            let (client, host, port) = Self::build_proxied(&key)?;
            if guard.map.len() >= POOL_CAPACITY {
                if let Some(oldest_key) = guard
                    .map
                    .iter()
                    .min_by_key(|(_, e)| e.last_used)
                    .map(|(k, _)| k.clone())
                {
                    guard.map.remove(&oldest_key);
                }
            }
            guard.map.insert(
                key.clone(),
                PooledEntry {
                    client: client.clone(),
                    host,
                    port,
                    last_used: tick,
                },
            );
            Ok(client)
        }
    }

    /// One-off exclusive client (used for draft channel probing with manual proxy).
    pub fn exclusive(&self, proxy_url: &str) -> Result<Client, String> {
        let (client, _, _) = Self::build_proxied(proxy_url.trim())?;
        Ok(client)
    }

    /// Drop pooled clients pointing at localhost with the given port (or all
    /// loopback when `port == 0`). Called after sing-box restarts/reloads.
    pub fn reset_local_proxy_port(&self, port: u16) {
        if let Ok(mut guard) = self.pooled.lock() {
            guard.map.retain(|_, entry| {
                let loopback = matches!(
                    entry.host.to_ascii_lowercase().as_str(),
                    "127.0.0.1" | "localhost" | "::1"
                );
                if !loopback {
                    return true;
                }
                if port > 0 && entry.port != port {
                    return true;
                }
                false
            });
        }
    }

    /// Ensure the system-proxy cache is rebuilt when settings change.
    pub fn invalidate_system(&self) {
        if let Ok(mut guard) = self.system.lock() {
            *guard = None;
        }
    }
}

/// Resolve an HTTP client for a channel/key combination. Returns (client, is_exclusive)
/// where exclusive clients should be dropped after use (not pooled).
pub fn resolve_client(
    pool: &ClientPool,
    channel: &crate::db::models::Channel,
    key: Option<&crate::db::models::ChannelKey>,
    global_proxy: &str,
    runtime: &crate::proxyengine::RuntimeSnapshot,
    node_lookup: &(dyn Fn(&str) -> Option<crate::db::models::ProxyNode> + Sync),
) -> Result<(Client, bool), String> {
    let resolved = crate::proxyengine::resolve_effective_proxy(
        &channel.config,
        key.map(|k| &k.config),
        global_proxy,
        runtime,
        Some(node_lookup),
    )?;
    match resolved.mode.as_str() {
        "direct" => Ok((pool.direct()?, false)),
        "system" => {
            if global_proxy.trim().is_empty() {
                return Err("system proxy_url is empty".into());
            }
            Ok((pool.system(global_proxy)?, false))
        }
        "manual" => {
            // Manual proxy URLs are stable addresses: pooled by full URL like Go GetPooled.
            Ok((pool.get_pooled(&resolved.proxy_url)?, false))
        }
        "node" => Ok((pool.get_pooled(&resolved.proxy_url)?, false)),
        other => Err(format!("unsupported resolved proxy mode: \"{other}\"")),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn direct_and_pooled_clients_build() {
        let pool = ClientPool::new();
        assert!(pool.direct().is_ok());
        assert!(pool.get_pooled("http://127.0.0.1:10808").is_ok());
        assert!(pool.get_pooled("socks5://127.0.0.1:1080").is_ok());
        assert!(pool.get_pooled("ftp://127.0.0.1:21").is_err());
        let _a = pool.get_pooled("http://user:pass@127.0.0.1:10808").unwrap();
        let _b = pool.get_pooled("http://user:pass@127.0.0.1:10808").unwrap();
        // Same URL hits the cache entry (1 pooled client + 1 distinct port + 1 socks client).
        let guard = pool.pooled.lock().unwrap();
        assert_eq!(guard.map.len(), 3);
    }

    #[test]
    fn reset_local_proxy_port_drops_matching() {
        let pool = ClientPool::new();
        pool.get_pooled("http://127.0.0.1:10808").unwrap();
        pool.get_pooled("http://127.0.0.1:9999").unwrap();
        pool.get_pooled("http://example.com:10808").unwrap();
        pool.reset_local_proxy_port(10808);
        let guard = pool.pooled.lock().unwrap();
        assert!(!guard.map.contains_key("http://127.0.0.1:10808"));
        assert!(guard.map.contains_key("http://127.0.0.1:9999"));
        assert!(guard.map.contains_key("http://example.com:10808"));
    }
}
