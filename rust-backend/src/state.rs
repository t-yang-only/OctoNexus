//! Shared application state: database handle and in-memory caches mirroring the
//! Go `internal/op` package-level caches.

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex, RwLock};

use chrono::{DateTime, FixedOffset, Utc};
use tokio::sync::Notify;

use crate::config::Config;
use crate::db::models::*;
use sqlx::SqlitePool;
use crate::settings;

#[derive(Debug, Default)]
pub struct ConfigCache {
    pub settings: HashMap<String, String>,
    pub channels: HashMap<i32, Channel>,
    pub channel_keys: HashMap<i32, ChannelKey>,
    pub channel_models: HashMap<i32, ChannelModel>,
    pub channel_grants: HashMap<i32, ChannelGrant>,
    pub groups: HashMap<i32, Group>,
    pub group_names: HashMap<String, i32>,
    pub api_keys: HashMap<i32, APIKey>,
    pub api_key_map: HashMap<String, i32>,
    pub llms: HashMap<String, LLMPrice>,
    pub site_bindings: HashMap<i32, SiteChannelBinding>,
    pub site_hourly: HashMap<(i32, i32, String, String), StatsSiteModelHourly>,
    pub site_hourly_dirty: HashSet<(i32, i32, String, String)>,
}

#[derive(Debug, Default)]
pub struct StatsCache {
    pub total: StatsTotal,
    pub daily: StatsDaily,
    pub hourly: Vec<StatsHourly>,
    pub api_keys: HashMap<i32, StatsAPIKey>,
    pub dirty_channels: HashSet<i32>,
    pub dirty_models: HashSet<i32>,
    pub dirty_keys: HashSet<i32>,
    pub dirty_api_keys: HashSet<i32>,
    pub monitor_groups: HashMap<(String, String), StatsGroupDaily>,
    pub monitor_keys: HashMap<(String, String), StatsKeyDaily>,
    pub monitor_groups_dirty: HashSet<(String, String)>,
    pub monitor_keys_dirty: HashSet<(String, String)>,
}

/// Request log async writer handle.
#[derive(Debug, Default)]
pub struct LogWriterState {
    pub queue_len: usize,
    pub dropped: u64,
}

pub struct AppState {
    pub db: SqlitePool,
    pub config: Config,
    pub account_test: Arc<crate::accounttest::FingerprintManager>,
    pub cache: RwLock<ConfigCache>,
    pub stats: Mutex<StatsCache>,
    pub jwt_secret: Vec<u8>,
    /// In-memory user cache (single-user system like Go `op.userCache`).
    pub user: RwLock<Option<User>>,
    /// Proxy pool manager status hook (set by proxy_pool module).
    pub proxy_engine: Mutex<Option<Arc<crate::proxyengine::Manager>>>,
    /// Task registry for dynamic interval updates.
    pub task_registry: Mutex<HashMap<String, tokio::sync::watch::Sender<Option<std::time::Duration>>>>,
    /// Broadcast notify for key-concurrency slot releases.
    pub key_concurrency_notify: Arc<Notify>,
    /// Broadcast notify for group route changes.
    pub route_notify: Arc<Notify>,
    /// Request state registry for relay (live log stream & cancellation).
    pub relay: Arc<crate::relay::state::RelayRegistry>,
    /// Last batch sync/checkin times (in-memory like Go sitesync).
    pub site_batch_times: Mutex<SiteBatchTimes>,
    /// Request log async writer sender.
    pub log_tx: tokio::sync::mpsc::Sender<RequestLog>,
    pub log_dropped: Arc<std::sync::atomic::AtomicU64>,
    /// Price updater state (models.dev prices in memory + last update time).
    pub price: crate::price::PriceBook,
    /// HTTP client pool (direct / system / LRU proxy clients).
    pub rhttp: crate::rhttp::ClientPool,
    /// Proxy node cache for resolver lookups.
    pub proxy_node_cache: RwLock<HashMap<String, ProxyNode>>,
    /// Protocol compat cache for relay (channel+model -> incompat expiry).
    pub protocol_compat: Mutex<ProtocolCompatMap>,
    /// Group route states for relay.
    pub route_states: Mutex<HashMap<i32, crate::relay::route::RouteState>>,
    /// Round-robin cursor for unified search API keys.
    pub search_key_cursor: std::sync::atomic::AtomicUsize,
    /// Application-layer anti-bruteforce guard for login/auth endpoints.
    pub login_guard: crate::login_guard::LoginGuard,
}

#[derive(Debug, Default, Clone)]
pub struct SiteBatchTimes {
    pub last_sync_all: Option<DateTime<FixedOffset>>,
    pub last_checkin_all: Option<DateTime<FixedOffset>>,
}

impl AppState {
    pub async fn init(db: SqlitePool, config: Config) -> Result<Arc<AppState>, String> {
        Self::init_with_login_guard(db, config, crate::login_guard::LoginGuard::from_env()).await
    }

    pub async fn init_with_login_guard(
        db: SqlitePool,
        config: Config,
        login_guard: crate::login_guard::LoginGuard,
    ) -> Result<Arc<AppState>, String> {
        let (log_tx, log_rx) = tokio::sync::mpsc::channel::<RequestLog>(4096);
        let log_dropped = Arc::new(std::sync::atomic::AtomicU64::new(0));
        let mut state = AppState {
            db,
            account_test: Arc::new(crate::accounttest::FingerprintManager::new(
                crate::accounttest::paths::fingerprint_cache_path(&config),
            )),
            config,
            cache: RwLock::new(ConfigCache::default()),
            stats: Mutex::new(StatsCache::default()),
            jwt_secret: Vec::new(),
            user: RwLock::new(None),
            proxy_engine: Mutex::new(None),
            task_registry: Mutex::new(HashMap::new()),
            key_concurrency_notify: Arc::new(Notify::new()),
            route_notify: Arc::new(Notify::new()),
            relay: Arc::new(crate::relay::state::RelayRegistry::new()),
            site_batch_times: Mutex::new(SiteBatchTimes::default()),
            log_tx,
            log_dropped,
            price: crate::price::PriceBook::new(),
            rhttp: crate::rhttp::ClientPool::new(),
            proxy_node_cache: RwLock::new(HashMap::new()),
            protocol_compat: Mutex::new(HashMap::new()),
            route_states: Mutex::new(HashMap::new()),
            search_key_cursor: std::sync::atomic::AtomicUsize::new(0),
            login_guard,
        };
        // Refresh caches (inserts missing default settings).
        state.init_cache().await?;
        // Initialize user (admin/admin if absent).
        crate::op::user::user_init(&state).await?;
        // Resolve JWT secret (env > settings.jwt_secret > generate & persist).
        state.jwt_secret = crate::op::user::resolve_jwt_secret(&state).await?;
        let state = Arc::new(state);
        // Start the async request-log writer.
        crate::op::requestlog::spawn_writer(state.clone(), log_rx);
        Ok(state)
    }

    pub async fn init_cache(&self) -> Result<(), String> {
        crate::op::setting::refresh_cache(self).await?;
        crate::op::channel::refresh_cache(self).await?;
        crate::op::group::refresh_cache(self).await?;
        crate::op::apikey::refresh_cache(self).await?;
        crate::op::llm::refresh_cache(self).await?;
        crate::op::stats::refresh_cache(self).await?;
        crate::op::stats_monitor::refresh_cache(self).await?;
        Ok(())
    }

    /// Update a dynamic task interval through the watch channel (no-op if task absent).
    pub fn update_task_interval(&self, name: &str, interval: Option<std::time::Duration>) -> Result<(), String> {
        if let Ok(reg) = self.task_registry.lock() {
            if let Some(tx) = reg.get(name) {
                tx.send(interval).map_err(|e| e.to_string())?;
            }
        }
        Ok(())
    }

    // ---- Settings helpers ----
    pub fn setting_get(&self, key: &str) -> Option<String> {
        self.cache.read().ok()?.settings.get(key).cloned()
    }

    pub fn setting_get_string(&self, key: &str) -> Result<String, String> {
        self.setting_get(key).ok_or_else(|| "setting not found".to_string())
    }

    pub fn setting_get_int(&self, key: &str) -> Result<i64, String> {
        let v = self.setting_get_string(key)?;
        v.trim().parse::<i64>().map_err(|e| e.to_string())
    }

    pub fn setting_get_bool(&self, key: &str) -> Result<bool, String> {
        let v = self.setting_get_string(key)?;
        match v.trim().to_ascii_lowercase().as_str() {
            "true" | "1" | "t" | "yes" => Ok(true),
            _ => Ok(false),
        }
    }

    pub async fn setting_set(&self, key: &str, value: &str) -> Result<(), String> {
        let stored = if key == settings::KEY_ROUTE_POLICY_DEFAULTS {
            settings::normalize_route_policy_defaults_value(value)
                .map_err(|e| format!("invalid setting {key}: {e}"))?
        } else {
            value.to_string()
        };
        let old = self.setting_get(key);
        let Some(old_value) = old else {
            return Err("setting not found".into());
        };
        if old_value == stored {
            return Ok(());
        }
        let result = sqlx::query("UPDATE settings SET value = ? WHERE key = ?")
            .bind(&stored)
            .bind(key)
            .execute(&self.db)
            .await
            .map(|r| r.rows_affected());
        match result {
            Ok(0) => return Err("failed to set setting, key not found".into()),
            Ok(_) => {}
            Err(e) => return Err(format!("failed to set setting: {e}")),
        }
        if let Ok(mut cache) = self.cache.write() {
            cache.settings.insert(key.to_string(), stored);
        }
        Ok(())
    }

    pub async fn setting_set_int(&self, key: &str, value: i64) -> Result<(), String> {
        if let Some(current) = self.setting_get(key) {
            if current.trim().parse::<i64>().ok() == Some(value) {
                return Ok(());
            }
        }
        self.setting_set(key, &value.to_string()).await
    }
}

pub type SharedState = Arc<AppState>;

/// Per (channel_id, model_name) learned protocol compatibility state.
#[derive(Debug, Clone, Default)]
pub struct ProtocolCompatEntry {
    /// Recently verified working protocol bit (0 = none).
    pub preferred: i32,
    pub preferred_until: Option<DateTime<Utc>>,
    /// Protocol bit -> TTL expiry for known incompatible endpoints.
    pub failed_until: HashMap<i32, DateTime<Utc>>,
}

/// Protocol compatibility cache: (channel_id, model_name) -> learned state.
pub type ProtocolCompatMap = HashMap<(i32, String), ProtocolCompatEntry>;

/// Helper to build a JSON error response and log it.
pub fn mask_secret(value: &str) -> String {
    if value.is_empty() {
        return String::new();
    }
    "***".to_string()
}
