//! Application-layer login/auth brute-force protection.
//!
//! Uses bounded in-memory state (paired with nginx rate limiting) instead of
//! modifying the SQLite schema so failed-login floods cannot cause SQLite
//! write-amplification or schema divergence from the Go baseline.
//!
//! Tracks two layers of failure buckets:
//! 1. `(scope_and_account_digest, client_ip)` — progressive exponential lockout
//!    per account/key-digest and client IP; cleared on successful auth.
//! 2. `client_ip` — aggregate failure bucket across all accounts/keys/endpoints
//!    from the same IP to stop credential stuffing / username & key spraying.
//!
//! Plaintext credentials (usernames, passwords, API keys) are never stored or
//! logged: account identifiers are hashed with SHA-256 before entering memory.

use std::collections::HashMap;
use std::convert::Infallible;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::sync::Mutex;
use std::time::{Duration, Instant};

use axum::extract::{ConnectInfo, FromRequestParts};
use axum::http::request::Parts;
use axum::http::HeaderMap;
use sha2::{Digest, Sha256};

// ---- Environment variable names ----

pub const ENV_LOCKOUT_ENABLED: &str = "OCTOPUS_AUTH_LOCKOUT_ENABLED";
pub const ENV_MAX_FAILURES: &str = "OCTOPUS_AUTH_MAX_FAILURES";
pub const ENV_FAILURE_WINDOW_SECS: &str = "OCTOPUS_AUTH_FAILURE_WINDOW_SECS";
pub const ENV_BASE_LOCKOUT_SECS: &str = "OCTOPUS_AUTH_BASE_LOCKOUT_SECS";
pub const ENV_MAX_LOCKOUT_SECS: &str = "OCTOPUS_AUTH_MAX_LOCKOUT_SECS";
pub const ENV_IP_MAX_FAILURES: &str = "OCTOPUS_AUTH_IP_MAX_FAILURES";
pub const ENV_IP_BASE_LOCKOUT_SECS: &str = "OCTOPUS_AUTH_IP_BASE_LOCKOUT_SECS";
pub const ENV_MAX_TRACKED_ENTRIES: &str = "OCTOPUS_AUTH_MAX_TRACKED_ENTRIES";
pub const ENV_TRUSTED_PROXIES: &str = "OCTOPUS_AUTH_TRUSTED_PROXIES";

// ---- Defaults ----

pub const DEFAULT_LOCKOUT_ENABLED: bool = true;
pub const DEFAULT_MAX_FAILURES: u32 = 5;
pub const DEFAULT_FAILURE_WINDOW_SECS: u64 = 600;
pub const DEFAULT_BASE_LOCKOUT_SECS: u64 = 30;
pub const DEFAULT_MAX_LOCKOUT_SECS: u64 = 900;
pub const DEFAULT_IP_MAX_FAILURES: u32 = 20;
pub const DEFAULT_IP_BASE_LOCKOUT_SECS: u64 = 60;
pub const DEFAULT_MAX_TRACKED_ENTRIES: usize = 10_000;

const MIN_TRACKED_ENTRIES: usize = 16;
const PRUNE_EVERY_OPS: u64 = 256;
const PRUNE_INTERVAL: Duration = Duration::from_secs(60);

/// Optional peer socket address extractor that never rejects requests
/// (works with both `into_make_service_with_connect_info` and `oneshot` tests).
#[derive(Debug, Clone, Copy)]
pub struct PeerAddr(pub Option<SocketAddr>);

impl<S> FromRequestParts<S> for PeerAddr
where
    S: Send + Sync,
{
    type Rejection = Infallible;

    async fn from_request_parts(parts: &mut Parts, _state: &S) -> Result<Self, Self::Rejection> {
        let addr = parts
            .extensions
            .get::<ConnectInfo<SocketAddr>>()
            .map(|ci| ci.0);
        Ok(PeerAddr(addr))
    }
}

/// Auth endpoint scope used to namespace per-(account, IP) failure buckets.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum AuthScope {
    UserLogin,
    ApiKeyLogin,
    ChangePassword,
}

impl AuthScope {
    pub fn as_str(self) -> &'static str {
        match self {
            AuthScope::UserLogin => "user_login",
            AuthScope::ApiKeyLogin => "apikey_login",
            AuthScope::ChangePassword => "change_password",
        }
    }
}

/// IPv4/IPv6 CIDR network used for trusted proxy matching.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IpNet {
    V4 { network: u32, mask: u32 },
    V6 { network: u128, mask: u128 },
}

impl IpNet {
    pub fn from_ip(ip: IpAddr) -> Self {
        match canonical_ip_addr(ip) {
            IpAddr::V4(v4) => IpNet::V4 {
                network: u32::from(v4),
                mask: u32::MAX,
            },
            IpAddr::V6(v6) => IpNet::V6 {
                network: u128::from(v6),
                mask: u128::MAX,
            },
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            return None;
        }
        if let Some((ip_str, prefix_str)) = trimmed.split_once('/') {
            let ip: IpAddr = ip_str.trim().parse().ok()?;
            let prefix: u32 = prefix_str.trim().parse().ok()?;
            match canonical_ip_addr(ip) {
                IpAddr::V4(v4) => {
                    if prefix > 32 {
                        return None;
                    }
                    let mask = if prefix == 0 { 0 } else { u32::MAX << (32 - prefix) };
                    Some(IpNet::V4 {
                        network: u32::from(v4) & mask,
                        mask,
                    })
                }
                IpAddr::V6(v6) => {
                    if prefix > 128 {
                        return None;
                    }
                    let mask = if prefix == 0 { 0 } else { u128::MAX << (128 - prefix) };
                    Some(IpNet::V6 {
                        network: u128::from(v6) & mask,
                        mask,
                    })
                }
            }
        } else {
            let ip: IpAddr = trimmed.parse().ok()?;
            Some(Self::from_ip(ip))
        }
    }

    pub fn contains(&self, ip: IpAddr) -> bool {
        match (*self, canonical_ip_addr(ip)) {
            (IpNet::V4 { network, mask }, IpAddr::V4(v4)) => (u32::from(v4) & mask) == network,
            (IpNet::V6 { network, mask }, IpAddr::V6(v6)) => (u128::from(v6) & mask) == network,
            _ => false,
        }
    }
}

pub fn default_trusted_proxies() -> Vec<IpNet> {
    vec![
        IpNet::from_ip(IpAddr::V4(Ipv4Addr::LOCALHOST)),
        IpNet::from_ip(IpAddr::V6(Ipv6Addr::LOCALHOST)),
    ]
}

pub fn parse_trusted_proxies(raw: &str) -> Vec<IpNet> {
    let trimmed = raw.trim();
    if trimmed.is_empty()
        || trimmed.eq_ignore_ascii_case("none")
        || trimmed.eq_ignore_ascii_case("off")
    {
        return Vec::new();
    }
    let mut nets = Vec::new();
    for part in trimmed.split(',') {
        let item = part.trim();
        if item.is_empty() {
            continue;
        }
        match IpNet::parse(item) {
            Some(net) => nets.push(net),
            None => tracing::warn!(
                entry = item,
                env = ENV_TRUSTED_PROXIES,
                "ignoring invalid trusted proxy IP/CIDR"
            ),
        }
    }
    nets
}

#[derive(Debug, Clone)]
pub struct LoginGuardConfig {
    pub enabled: bool,
    pub max_failures: u32,
    pub failure_window: Duration,
    pub base_lockout: Duration,
    pub max_lockout: Duration,
    pub ip_max_failures: u32,
    pub ip_base_lockout: Duration,
    pub max_tracked_entries: usize,
    pub trusted_proxies: Vec<IpNet>,
}

impl Default for LoginGuardConfig {
    fn default() -> Self {
        Self {
            enabled: DEFAULT_LOCKOUT_ENABLED,
            max_failures: DEFAULT_MAX_FAILURES,
            failure_window: Duration::from_secs(DEFAULT_FAILURE_WINDOW_SECS),
            base_lockout: Duration::from_secs(DEFAULT_BASE_LOCKOUT_SECS),
            max_lockout: Duration::from_secs(DEFAULT_MAX_LOCKOUT_SECS),
            ip_max_failures: DEFAULT_IP_MAX_FAILURES,
            ip_base_lockout: Duration::from_secs(DEFAULT_IP_BASE_LOCKOUT_SECS),
            max_tracked_entries: DEFAULT_MAX_TRACKED_ENTRIES,
            trusted_proxies: default_trusted_proxies(),
        }
    }
}

impl LoginGuardConfig {
    /// Load configuration with defaults and `OCTOPUS_AUTH_*` environment overrides.
    pub fn from_env() -> Self {
        let mut cfg = Self::default();
        if let Ok(v) = std::env::var(ENV_LOCKOUT_ENABLED) {
            if let Some(b) = parse_bool(&v) {
                cfg.enabled = b;
            }
        }
        if let Ok(v) = std::env::var(ENV_MAX_FAILURES) {
            if let Ok(n) = v.trim().parse::<u32>() {
                if n >= 1 {
                    cfg.max_failures = n;
                }
            }
        }
        if let Ok(v) = std::env::var(ENV_FAILURE_WINDOW_SECS) {
            if let Ok(s) = v.trim().parse::<u64>() {
                if s >= 1 {
                    cfg.failure_window = Duration::from_secs(s);
                }
            }
        }
        if let Ok(v) = std::env::var(ENV_BASE_LOCKOUT_SECS) {
            if let Ok(s) = v.trim().parse::<u64>() {
                if s >= 1 {
                    cfg.base_lockout = Duration::from_secs(s);
                }
            }
        }
        if let Ok(v) = std::env::var(ENV_MAX_LOCKOUT_SECS) {
            if let Ok(s) = v.trim().parse::<u64>() {
                if s >= 1 {
                    cfg.max_lockout = Duration::from_secs(s);
                }
            }
        }
        if let Ok(v) = std::env::var(ENV_IP_MAX_FAILURES) {
            if let Ok(n) = v.trim().parse::<u32>() {
                if n >= 1 {
                    cfg.ip_max_failures = n;
                }
            }
        }
        if let Ok(v) = std::env::var(ENV_IP_BASE_LOCKOUT_SECS) {
            if let Ok(s) = v.trim().parse::<u64>() {
                if s >= 1 {
                    cfg.ip_base_lockout = Duration::from_secs(s);
                }
            }
        }
        if let Ok(v) = std::env::var(ENV_MAX_TRACKED_ENTRIES) {
            if let Ok(n) = v.trim().parse::<usize>() {
                cfg.max_tracked_entries = n.max(MIN_TRACKED_ENTRIES);
            }
        }
        if let Ok(v) = std::env::var(ENV_TRUSTED_PROXIES) {
            cfg.trusted_proxies = parse_trusted_proxies(&v);
        }
        cfg.normalize()
    }

    pub fn normalize(mut self) -> Self {
        self.max_failures = self.max_failures.max(1);
        self.ip_max_failures = self.ip_max_failures.max(1);
        self.max_tracked_entries = self.max_tracked_entries.max(MIN_TRACKED_ENTRIES);
        if self.failure_window.is_zero() {
            self.failure_window = Duration::from_secs(1);
        }
        if self.base_lockout.is_zero() {
            self.base_lockout = Duration::from_millis(1);
        }
        if self.ip_base_lockout.is_zero() {
            self.ip_base_lockout = Duration::from_millis(1);
        }
        if self.max_lockout < self.base_lockout {
            self.max_lockout = self.base_lockout;
        }
        if self.max_lockout < self.ip_base_lockout {
            self.max_lockout = self.ip_base_lockout;
        }
        self
    }
}

fn parse_bool(raw: &str) -> Option<bool> {
    match raw.trim().to_ascii_lowercase().as_str() {
        "true" | "1" | "yes" | "on" => Some(true),
        "false" | "0" | "no" | "off" => Some(false),
        _ => None,
    }
}

/// Active lockout decision returned when a request must be rejected with 429.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct LockoutDecision {
    /// Delta seconds for the `Retry-After` HTTP header (always >= 1).
    pub retry_after_secs: u64,
    /// Which limit is binding (`"account_ip"` or `"ip"`).
    pub reason: &'static str,
}

#[derive(Debug, Clone)]
struct AttemptBucket {
    failures: u32,
    strikes: u32,
    locked_until: Option<Instant>,
    last_seen: Instant,
}

impl AttemptBucket {
    fn new(now: Instant) -> Self {
        Self {
            failures: 0,
            strikes: 0,
            locked_until: None,
            last_seen: now,
        }
    }

    fn is_locked(&self, now: Instant) -> bool {
        self.locked_until.is_some_and(|until| now < until)
    }

    fn remaining_lock(&self, now: Instant) -> Option<Duration> {
        let until = self.locked_until?;
        if now < until {
            Some(until.saturating_duration_since(now))
        } else {
            None
        }
    }

    fn is_expired(&self, now: Instant, window: Duration) -> bool {
        if self.is_locked(now) {
            return false;
        }
        let ref_time = match self.locked_until {
            Some(until) if until > self.last_seen => until,
            _ => self.last_seen,
        };
        now.saturating_duration_since(ref_time) >= window
    }

    fn record_failure(
        &mut self,
        now: Instant,
        threshold: u32,
        window: Duration,
        base_lockout: Duration,
        max_lockout: Duration,
    ) -> Option<Duration> {
        if self.is_expired(now, window) {
            self.failures = 0;
            self.strikes = 0;
            self.locked_until = None;
        }
        self.failures = self.failures.saturating_add(1);
        self.last_seen = now;
        if self.failures >= threshold {
            self.strikes = self.strikes.saturating_add(1);
            let exp = self.strikes.saturating_sub(1).min(20);
            let mult = 1u32.checked_shl(exp).unwrap_or(u32::MAX);
            let lock_dur = base_lockout.saturating_mul(mult).min(max_lockout);
            self.locked_until = Some(now + lock_dur);
            Some(lock_dur)
        } else {
            None
        }
    }
}

#[derive(Debug)]
struct GuardMaps {
    account_ip: HashMap<String, AttemptBucket>,
    ip: HashMap<String, AttemptBucket>,
    ops_since_prune: u64,
    last_prune: Instant,
}

impl GuardMaps {
    fn new(now: Instant) -> Self {
        Self {
            account_ip: HashMap::new(),
            ip: HashMap::new(),
            ops_since_prune: 0,
            last_prune: now,
        }
    }

    fn maybe_prune(&mut self, now: Instant, window: Duration) {
        self.ops_since_prune = self.ops_since_prune.saturating_add(1);
        if self.ops_since_prune >= PRUNE_EVERY_OPS
            || now.saturating_duration_since(self.last_prune) >= PRUNE_INTERVAL
        {
            self.account_ip.retain(|_, b| !b.is_expired(now, window));
            self.ip.retain(|_, b| !b.is_expired(now, window));
            self.ops_since_prune = 0;
            self.last_prune = now;
        }
    }
}

fn ensure_capacity(
    map: &mut HashMap<String, AttemptBucket>,
    key: &str,
    max_entries: usize,
    now: Instant,
    window: Duration,
) {
    if map.contains_key(key) || map.len() < max_entries {
        return;
    }
    // 1. Reclaim expired entries first.
    map.retain(|_, b| !b.is_expired(now, window));
    if map.len() < max_entries {
        return;
    }
    // 2. Evict a small batch to keep amortized cost O(1) under floods,
    //    preferring unlocked entries (oldest last_seen) over actively locked ones.
    let target_evict = (map.len() - max_entries + 1).max((max_entries / 16).max(1));
    let mut candidates: Vec<(String, bool, u32, Instant)> = map
        .iter()
        .map(|(k, b)| (k.clone(), b.is_locked(now), b.failures, b.last_seen))
        .collect();
    candidates.sort_by(|a, b| {
        // false (unlocked) sorts before true (locked), then lower failures, then older last_seen.
        a.1.cmp(&b.1).then_with(|| a.2.cmp(&b.2)).then_with(|| a.3.cmp(&b.3))
    });
    for (evict_key, _, _, _) in candidates.into_iter().take(target_evict) {
        map.remove(&evict_key);
    }
}

fn ceil_retry_after_secs(d: Duration) -> u64 {
    let secs = d.as_secs();
    if d.subsec_nanos() > 0 {
        secs.saturating_add(1).max(1)
    } else {
        secs.max(1)
    }
}

/// Bounded, thread-safe in-memory login anti-bruteforce guard.
#[derive(Debug)]
pub struct LoginGuard {
    config: LoginGuardConfig,
    maps: Mutex<GuardMaps>,
}

impl LoginGuard {
    pub fn new(config: LoginGuardConfig) -> Self {
        Self {
            config: config.normalize(),
            maps: Mutex::new(GuardMaps::new(Instant::now())),
        }
    }

    pub fn from_env() -> Self {
        Self::new(LoginGuardConfig::from_env())
    }

    pub fn config(&self) -> &LoginGuardConfig {
        &self.config
    }

    /// Safely extract the client IP for authentication rate limiting.
    ///
    /// Proxy headers (`X-Real-IP`, `X-Forwarded-For`) are honored ONLY when the
    /// direct TCP peer address matches `trusted_proxies` (loopback by default).
    /// Direct untrusted peers cannot spoof headers to bypass lockout.
    pub fn extract_client_ip(&self, headers: &HeaderMap, peer: Option<SocketAddr>) -> String {
        extract_client_ip_with_trusted(headers, peer, &self.config.trusted_proxies)
    }

    /// Check whether `(scope, account_digest, client_ip)` or `client_ip` is currently locked.
    pub fn check(&self, scope: AuthScope, account_digest: &str, client_ip: &str) -> Option<LockoutDecision> {
        self.check_at(scope, account_digest, client_ip, Instant::now())
    }

    pub fn check_at(
        &self,
        scope: AuthScope,
        account_digest: &str,
        client_ip: &str,
        now: Instant,
    ) -> Option<LockoutDecision> {
        if !self.config.enabled {
            return None;
        }
        let acc_key = account_ip_key(scope, account_digest, client_ip);
        let Ok(mut maps) = self.maps.lock() else {
            return None;
        };
        maps.maybe_prune(now, self.config.failure_window);
        let acc_rem = maps
            .account_ip
            .get(&acc_key)
            .and_then(|b| b.remaining_lock(now));
        let ip_rem = maps.ip.get(client_ip).and_then(|b| b.remaining_lock(now));
        pick_lockout_decision(acc_rem, ip_rem)
    }

    /// Record a failed authentication attempt. Returns `Some(LockoutDecision)` if
    /// this failure triggered (or remains under) a lockout.
    pub fn record_failure(
        &self,
        scope: AuthScope,
        account_digest: &str,
        client_ip: &str,
    ) -> Option<LockoutDecision> {
        self.record_failure_at(scope, account_digest, client_ip, Instant::now())
    }

    pub fn record_failure_at(
        &self,
        scope: AuthScope,
        account_digest: &str,
        client_ip: &str,
        now: Instant,
    ) -> Option<LockoutDecision> {
        if !self.config.enabled {
            return None;
        }
        let acc_key = account_ip_key(scope, account_digest, client_ip);
        let Ok(mut maps) = self.maps.lock() else {
            return None;
        };
        maps.maybe_prune(now, self.config.failure_window);

        ensure_capacity(
            &mut maps.account_ip,
            &acc_key,
            self.config.max_tracked_entries,
            now,
            self.config.failure_window,
        );
        let acc_lock = maps
            .account_ip
            .entry(acc_key)
            .or_insert_with(|| AttemptBucket::new(now))
            .record_failure(
                now,
                self.config.max_failures,
                self.config.failure_window,
                self.config.base_lockout,
                self.config.max_lockout,
            );

        ensure_capacity(
            &mut maps.ip,
            client_ip,
            self.config.max_tracked_entries,
            now,
            self.config.failure_window,
        );
        let ip_lock = maps
            .ip
            .entry(client_ip.to_string())
            .or_insert_with(|| AttemptBucket::new(now))
            .record_failure(
                now,
                self.config.ip_max_failures,
                self.config.failure_window,
                self.config.ip_base_lockout,
                self.config.max_lockout,
            );

        let decision = pick_lockout_decision(acc_lock, ip_lock);
        if let Some(lock) = decision {
            let hash_prefix: String = account_digest.chars().take(12).collect();
            tracing::warn!(
                endpoint = scope.as_str(),
                client_ip = client_ip,
                account_hash = %hash_prefix,
                reason = lock.reason,
                retry_after_secs = lock.retry_after_secs,
                "authentication lockout triggered"
            );
        }
        decision
    }

    /// Clear per-(account, IP) failure state after a successful authentication.
    ///
    /// Intentionally leaves the aggregate per-IP spray bucket intact (it decays
    /// via `failure_window`) so an attacker holding one valid credential cannot
    /// repeatedly reset the IP-wide spray counter.
    pub fn record_success(&self, scope: AuthScope, account_digest: &str, client_ip: &str) {
        self.record_success_at(scope, account_digest, client_ip, Instant::now());
    }

    pub fn record_success_at(
        &self,
        scope: AuthScope,
        account_digest: &str,
        client_ip: &str,
        now: Instant,
    ) {
        if !self.config.enabled {
            return;
        }
        let acc_key = account_ip_key(scope, account_digest, client_ip);
        if let Ok(mut maps) = self.maps.lock() {
            maps.account_ip.remove(&acc_key);
            maps.maybe_prune(now, self.config.failure_window);
        }
    }

    /// Current entry counts `(account_ip_entries, ip_entries)` for diagnostics/tests.
    pub fn tracked_counts(&self) -> (usize, usize) {
        self.maps
            .lock()
            .map(|m| (m.account_ip.len(), m.ip.len()))
            .unwrap_or((0, 0))
    }
}

fn pick_lockout_decision(
    acc_rem: Option<Duration>,
    ip_rem: Option<Duration>,
) -> Option<LockoutDecision> {
    match (acc_rem, ip_rem) {
        (Some(a), Some(i)) => {
            if i >= a {
                Some(LockoutDecision {
                    retry_after_secs: ceil_retry_after_secs(i),
                    reason: "ip",
                })
            } else {
                Some(LockoutDecision {
                    retry_after_secs: ceil_retry_after_secs(a),
                    reason: "account_ip",
                })
            }
        }
        (Some(a), None) => Some(LockoutDecision {
            retry_after_secs: ceil_retry_after_secs(a),
            reason: "account_ip",
        }),
        (None, Some(i)) => Some(LockoutDecision {
            retry_after_secs: ceil_retry_after_secs(i),
            reason: "ip",
        }),
        (None, None) => None,
    }
}

fn account_ip_key(scope: AuthScope, account_digest: &str, client_ip: &str) -> String {
    format!("{}:{}:{}", scope.as_str(), account_digest, client_ip)
}

/// Normalize a username (`trim` + ASCII lowercase) and return its full SHA-256 hex digest.
/// Plaintext usernames are hashed so keys stay fixed-size and never retain accidental secrets.
pub fn digest_username(username: &str) -> String {
    let normalized = username.trim().to_ascii_lowercase();
    sha256_hex(&normalized)
}

/// Hash an API key (trimmed) with SHA-256 hex so plaintext API keys never enter memory or logs.
pub fn digest_api_key(api_key: &str) -> String {
    sha256_hex(api_key.trim())
}

fn sha256_hex(input: &str) -> String {
    let mut hasher = Sha256::new();
    hasher.update(input.as_bytes());
    hex::encode(hasher.finalize())
}

fn canonical_ip_addr(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => match v6.to_ipv4_mapped() {
            Some(v4) => IpAddr::V4(v4),
            None => IpAddr::V6(v6),
        },
        IpAddr::V4(v4) => IpAddr::V4(v4),
    }
}

fn parse_ip_candidate(raw: &str) -> Option<IpAddr> {
    let trimmed = raw.trim().trim_matches(|c| c == '"' || c == '\'');
    if trimmed.is_empty() {
        return None;
    }
    if let Ok(ip) = trimmed.parse::<IpAddr>() {
        return Some(canonical_ip_addr(ip));
    }
    if let Ok(sa) = trimmed.parse::<SocketAddr>() {
        return Some(canonical_ip_addr(sa.ip()));
    }
    let unbracketed = trimmed.trim_start_matches('[').trim_end_matches(']');
    if let Ok(ip) = unbracketed.parse::<IpAddr>() {
        return Some(canonical_ip_addr(ip));
    }
    None
}

fn is_trusted_proxy(ip: IpAddr, trusted_proxies: &[IpNet]) -> bool {
    trusted_proxies.iter().any(|net| net.contains(ip))
}

/// Safely extract the client IP using `trusted_proxies`.
///
/// - If `peer` is `None`: fails closed to `"unknown"` (never trusts proxy headers).
/// - If `peer` is not in `trusted_proxies`: ignores proxy headers and returns `peer.ip()`.
/// - If `peer` is in `trusted_proxies`:
///   1. Honors a valid IP in `X-Real-IP` (which nginx overwrites from `$remote_addr`).
///   2. Otherwise traverses `X-Forwarded-For` from right to left and picks the
///      rightmost valid IP not in `trusted_proxies` (preventing client-prepended
///      XFF spoofing), falling back to the leftmost valid XFF IP, then `peer.ip()`.
pub fn extract_client_ip_with_trusted(
    headers: &HeaderMap,
    peer: Option<SocketAddr>,
    trusted_proxies: &[IpNet],
) -> String {
    let Some(peer_sa) = peer else {
        return "unknown".to_string();
    };
    let peer_ip = canonical_ip_addr(peer_sa.ip());
    if !is_trusted_proxy(peer_ip, trusted_proxies) {
        return peer_ip.to_string();
    }

    if let Some(raw) = headers.get("x-real-ip").and_then(|v| v.to_str().ok()) {
        if let Some(ip) = parse_ip_candidate(raw) {
            return ip.to_string();
        }
    }

    if let Some(xff) = headers.get("x-forwarded-for").and_then(|v| v.to_str().ok()) {
        let mut parsed: Vec<IpAddr> = Vec::new();
        for part in xff.split(',') {
            if let Some(ip) = parse_ip_candidate(part) {
                parsed.push(ip);
            }
        }
        if let Some(ip) = parsed.iter().rev().find(|ip| !is_trusted_proxy(**ip, trusted_proxies)) {
            return ip.to_string();
        }
        if let Some(ip) = parsed.first() {
            return ip.to_string();
        }
    }

    peer_ip.to_string()
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::{HeaderName, HeaderValue};

    fn headers(pairs: &[(&str, &str)]) -> HeaderMap {
        let mut h = HeaderMap::new();
        for (k, v) in pairs {
            h.insert(
                HeaderName::from_bytes(k.as_bytes()).unwrap(),
                HeaderValue::from_str(v).unwrap(),
            );
        }
        h
    }

    fn test_config() -> LoginGuardConfig {
        LoginGuardConfig {
            enabled: true,
            max_failures: 3,
            failure_window: Duration::from_secs(60),
            base_lockout: Duration::from_secs(10),
            max_lockout: Duration::from_secs(40),
            ip_max_failures: 5,
            ip_base_lockout: Duration::from_secs(20),
            max_tracked_entries: 16,
            trusted_proxies: default_trusted_proxies(),
        }
    }

    #[test]
    fn progressive_lockout_ttl_unlock_and_reset_on_success() {
        let mut cfg = test_config();
        cfg.ip_max_failures = 10; // isolate per-account progressive backoff from IP spray bucket
        let guard = LoginGuard::new(cfg);
        let t0 = Instant::now();
        let acc = digest_username("Admin");
        let acc_lower = digest_username(" admin ");
        assert_eq!(acc, acc_lower, "username normalization must match case/whitespace");

        // Failures 1 & 2 do not lock yet.
        assert_eq!(guard.record_failure_at(AuthScope::UserLogin, &acc, "203.0.113.1", t0), None);
        assert_eq!(guard.check_at(AuthScope::UserLogin, &acc, "203.0.113.1", t0), None);
        assert_eq!(guard.record_failure_at(AuthScope::UserLogin, &acc, "203.0.113.1", t0), None);

        // Failure 3 hits threshold -> locked for base_lockout (10s).
        let lock1 = guard
            .record_failure_at(AuthScope::UserLogin, &acc, "203.0.113.1", t0)
            .expect("3rd failure must trigger lockout");
        assert_eq!(lock1.retry_after_secs, 10);
        assert_eq!(lock1.reason, "account_ip");

        // Still locked during TTL.
        let mid = guard
            .check_at(AuthScope::UserLogin, &acc, "203.0.113.1", t0 + Duration::from_secs(4))
            .expect("must stay locked inside TTL");
        assert_eq!(mid.retry_after_secs, 6);

        // Automatically unlocked after TTL expires.
        let t1 = t0 + Duration::from_secs(10);
        assert_eq!(guard.check_at(AuthScope::UserLogin, &acc, "203.0.113.1", t1), None);

        // Another failure right after TTL escalates lockout progressively (2x = 20s).
        let lock2 = guard
            .record_failure_at(AuthScope::UserLogin, &acc, "203.0.113.1", t1)
            .expect("failure after unlock should escalate lockout");
        assert_eq!(lock2.retry_after_secs, 20);

        // After 2nd TTL expires, success clears the account+IP failure history.
        let t2 = t1 + Duration::from_secs(20);
        assert_eq!(guard.check_at(AuthScope::UserLogin, &acc, "203.0.113.1", t2), None);
        guard.record_success_at(AuthScope::UserLogin, &acc, "203.0.113.1", t2);
        // Needs full threshold again (3 failures) before locking.
        assert_eq!(guard.record_failure_at(AuthScope::UserLogin, &acc, "203.0.113.1", t2), None);
    }

    #[test]
    fn ip_spray_bucket_and_isolation() {
        let guard = LoginGuard::new(test_config());
        let t0 = Instant::now();
        let ip1 = "198.51.100.10";
        let ip2 = "198.51.100.20";

        // Spray 5 distinct usernames from ip1 (each has only 1 failure < max_failures=3).
        for i in 0..4 {
            let d = digest_username(&format!("user{i}"));
            assert_eq!(guard.record_failure_at(AuthScope::UserLogin, &d, ip1, t0), None);
        }
        let d5 = digest_username("user4");
        let ip_lock = guard
            .record_failure_at(AuthScope::UserLogin, &d5, ip1, t0)
            .expect("5th distinct-account failure must trigger IP-level lockout");
        assert_eq!(ip_lock.reason, "ip");
        assert_eq!(ip_lock.retry_after_secs, 20);

        // Even a brand-new account from ip1 is blocked.
        let fresh = digest_username("admin");
        assert!(guard.check_at(AuthScope::UserLogin, &fresh, ip1, t0).is_some());
        // Other IP is completely unaffected.
        assert_eq!(guard.check_at(AuthScope::UserLogin, &fresh, ip2, t0), None);
    }

    #[test]
    fn bounded_capacity_evicts_unlocked_before_locked() {
        let guard = LoginGuard::new(test_config()); // max_tracked_entries = 16
        let t0 = Instant::now();

        // Lock one real target.
        let victim = digest_username("admin");
        for _ in 0..3 {
            guard.record_failure_at(AuthScope::UserLogin, &victim, "203.0.113.9", t0);
        }
        assert!(guard.check_at(AuthScope::UserLogin, &victim, "203.0.113.9", t0).is_some());

        // Flood 200 distinct random (account, ip) single failures.
        for i in 0..200u32 {
            let acc = digest_username(&format!("rand-{i}"));
            let ip = format!("192.0.2.{}", (i % 250) + 1);
            guard.record_failure_at(AuthScope::UserLogin, &acc, &ip, t0 + Duration::from_millis(i as u64));
        }

        let (acc_len, ip_len) = guard.tracked_counts();
        assert!(acc_len <= 16, "account_ip map exceeded bound: {acc_len}");
        assert!(ip_len <= 16, "ip map exceeded bound: {ip_len}");
        // Actively locked victim entry must survive unlocked spam eviction.
        assert!(
            guard
                .check_at(AuthScope::UserLogin, &victim, "203.0.113.9", t0 + Duration::from_secs(1))
                .is_some(),
            "active lockout should not be evicted by single-attempt spam"
        );
    }

    #[test]
    fn client_ip_trusts_headers_only_from_trusted_proxy() {
        let trusted = default_trusted_proxies();
        let spoofed = headers(&[
            ("x-real-ip", "1.2.3.4"),
            ("x-forwarded-for", "5.6.7.8, 9.10.11.12"),
        ]);

        // Untrusted public peer: MUST ignore spoofed headers.
        assert_eq!(
            extract_client_ip_with_trusted(&spoofed, Some("203.0.113.77:54321".parse().unwrap()), &trusted),
            "203.0.113.77"
        );

        // Missing peer: MUST fail closed to "unknown", ignoring headers.
        assert_eq!(
            extract_client_ip_with_trusted(&spoofed, None, &trusted),
            "unknown"
        );

        // Loopback proxy (e.g. nginx): honors X-Real-IP.
        assert_eq!(
            extract_client_ip_with_trusted(&spoofed, Some("127.0.0.1:41234".parse().unwrap()), &trusted),
            "1.2.3.4"
        );

        // Loopback proxy with only X-Forwarded-For: picks rightmost non-trusted IP
        // so attacker-prepended left IP cannot spoof.
        let xff_only = headers(&[("x-forwarded-for", "6.6.6.6, 198.51.100.42, 127.0.0.1")]);
        assert_eq!(
            extract_client_ip_with_trusted(&xff_only, Some("127.0.0.1:41234".parse().unwrap()), &trusted),
            "198.51.100.42"
        );

        // IPv4-mapped IPv6 loopback peer also matches 127.0.0.1.
        assert_eq!(
            extract_client_ip_with_trusted(&xff_only, Some("[::ffff:127.0.0.1]:41234".parse().unwrap()), &trusted),
            "198.51.100.42"
        );

        // Invalid header value falls back to peer IP.
        let garbage = headers(&[("x-real-ip", "not-an-ip"), ("x-forwarded-for", "also-junk")]);
        assert_eq!(
            extract_client_ip_with_trusted(&garbage, Some("127.0.0.1:41234".parse().unwrap()), &trusted),
            "127.0.0.1"
        );
    }

    #[test]
    fn guard_state_never_retains_plaintext_secrets() {
        let guard = LoginGuard::new(test_config());
        let secret_key = "sk-octopus-super-secret-plaintext-key-9999";
        let secret_user = "super-secret-admin-name-9999";
        let key_digest = digest_api_key(secret_key);
        let user_digest = digest_username(secret_user);
        guard.record_failure(AuthScope::ApiKeyLogin, &key_digest, "198.51.100.5");
        guard.record_failure(AuthScope::UserLogin, &user_digest, "198.51.100.5");

        let debug_dump = format!("{guard:?}");
        assert!(!debug_dump.contains(secret_key), "plaintext API key leaked into guard state");
        assert!(!debug_dump.contains(secret_user), "plaintext username leaked into guard state");
        assert!(debug_dump.contains(&key_digest), "expected SHA-256 key digest in guard state");
    }

    #[test]
    fn parse_trusted_proxies_supports_cidrs_and_none() {
        let nets = parse_trusted_proxies("127.0.0.1, 10.0.0.0/8, ::1/128, invalid-entry");
        assert_eq!(nets.len(), 3);
        assert!(is_trusted_proxy("10.23.45.67".parse().unwrap(), &nets));
        assert!(!is_trusted_proxy("11.0.0.1".parse().unwrap(), &nets));
        assert!(parse_trusted_proxies("none").is_empty());
        assert!(parse_trusted_proxies("").is_empty());
    }

    #[test]
    fn disabled_guard_never_locks() {
        let mut cfg = test_config();
        cfg.enabled = false;
        let guard = LoginGuard::new(cfg);
        let acc = digest_username("admin");
        for _ in 0..20 {
            assert_eq!(guard.record_failure(AuthScope::UserLogin, &acc, "203.0.113.1"), None);
        }
        assert_eq!(guard.check(AuthScope::UserLogin, &acc, "203.0.113.1"), None);
        assert_eq!(guard.tracked_counts(), (0, 0));
    }
}
