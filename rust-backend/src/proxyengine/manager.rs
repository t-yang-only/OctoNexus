//! sing-box process supervisor (mirrors `internal/proxyengine/manager.go` + `proc_*.go`).

use std::collections::{BTreeMap, HashSet};
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, FixedOffset, Utc};
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncBufReadExt, BufReader};
use tokio::process::Command;

use super::clash_parser::ParsedNode;
use super::config_gen::{
    derive_url_test_groups, generate_singbox_config, ConfigOptions, GeneratedConfig, ProxyGroup,
};
use crate::db::models::ProxyNode;
use crate::proxy_mode::PROXY_NODE_STATUS_ACTIVE;

const MAX_RECENT_LOG_LINES: usize = 50;
const READY_WAIT_TIMEOUT: Duration = Duration::from_secs(5);
const RELOAD_SETTLE_DURATION: Duration = Duration::from_millis(350);
const STOP_GRACE_TIMEOUT: Duration = Duration::from_secs(3);
const CHECK_CONFIG_TIMEOUT: Duration = Duration::from_secs(10);
const SUPERVISOR_STABLE_RESET: Duration = Duration::from_secs(60);

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct EngineStatus {
    pub enabled: bool,
    pub running: bool,
    pub binary_path: String,
    pub binary_found: bool,
    pub version: String,
    pub pid: u32,
    pub listen_addr: String,
    pub listen_port: i32,
    pub config_hash: String,
    pub active_node_count: usize,
    pub group_count: usize,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub started_at: Option<DateTime<FixedOffset>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_reload_at: Option<DateTime<FixedOffset>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_reload_mode: Option<String>,
    pub restart_count: u32,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub last_error: Option<String>,
    pub recent_logs: Vec<String>,
}

#[derive(Debug, Clone, Default)]
pub struct ApplyResult {
    pub action: String,
    pub hash: String,
    pub groups: Vec<ProxyGroup>,
}

#[derive(Debug, Clone, Default)]
pub struct RuntimeSnapshot {
    pub enabled: bool,
    pub running: bool,
    pub listen_port: i32,
    pub auth_password: String,
    pub active_users: HashSet<String>,
    pub groups: Vec<ProxyGroup>,
}

struct Inner {
    data_dir: PathBuf,
    on_transport_reset: Option<Arc<dyn Fn(u16) + Send + Sync>>,

    enabled: bool,
    binary_path: String,
    version: String,
    legacy_dns: bool,
    listen_port: i32,
    auth_password: String,
    config_path: String,
    config_hash: String,
    active_node_count: usize,
    groups: Vec<ProxyGroup>,
    active_users: HashSet<String>,

    pid: Option<u32>,
    running: bool,
    stopping: bool,
    started_at: Option<DateTime<FixedOffset>>,
    last_reload: Option<DateTime<FixedOffset>>,
    reload_mode: String,
    restarts: u32,
    last_error: String,
    recent_logs: Vec<String>,
}

/// Shared cross-task state for the current child process.
struct ProcTrack {
    live_pid: AtomicU32,
    stopping: AtomicBool,
    exit_notify: tokio::sync::Notify,
    log_tx: tokio::sync::mpsc::UnboundedSender<String>,
    supervisor_tx: tokio::sync::mpsc::UnboundedSender<u32>,
}

pub struct Manager {
    inner: tokio::sync::Mutex<Inner>,
    track: Arc<ProcTrack>,
}

impl Manager {
    /// Create the manager and start background log/supervisor tasks.
    pub fn new(
        data_dir: &str,
        on_transport_reset: Option<Arc<dyn Fn(u16) + Send + Sync>>,
    ) -> Arc<Self> {
        let data_dir = if data_dir.trim().is_empty() {
            PathBuf::from("./data")
        } else {
            PathBuf::from(data_dir)
        };
        let (log_tx, mut log_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let (supervisor_tx, mut supervisor_rx) = tokio::sync::mpsc::unbounded_channel::<u32>();
        let track = Arc::new(ProcTrack {
            live_pid: AtomicU32::new(0),
            stopping: AtomicBool::new(false),
            exit_notify: tokio::sync::Notify::new(),
            log_tx,
            supervisor_tx,
        });
        let mgr = Arc::new(Self {
            inner: tokio::sync::Mutex::new(Inner {
                data_dir,
                on_transport_reset,
                enabled: false,
                binary_path: String::new(),
                version: String::new(),
                legacy_dns: false,
                listen_port: 0,
                auth_password: String::new(),
                config_path: String::new(),
                config_hash: String::new(),
                active_node_count: 0,
                groups: Vec::new(),
                active_users: HashSet::new(),
                pid: None,
                running: false,
                stopping: false,
                started_at: None,
                last_reload: None,
                reload_mode: String::new(),
                restarts: 0,
                last_error: String::new(),
                recent_logs: Vec::new(),
            }),
            track,
        });

        // Log collector task: redacts the current password and keeps last 50 lines.
        let weak_for_logs = Arc::downgrade(&mgr);
        tokio::spawn(async move {
            while let Some(line) = log_rx.recv().await {
                if let Some(m) = weak_for_logs.upgrade() {
                    let mut inner = m.inner.lock().await;
                    let redacted = if !inner.auth_password.is_empty() {
                        line.replace(&inner.auth_password, "[REDACTED]")
                    } else {
                        line
                    };
                    if inner.recent_logs.len() >= MAX_RECENT_LOG_LINES {
                        inner.recent_logs.remove(0);
                    }
                    inner.recent_logs.push(redacted);
                } else {
                    break;
                }
            }
        });

        // Supervisor task: handles unexpected process exits with backoff restarts.
        let weak_for_sup = Arc::downgrade(&mgr);
        tokio::spawn(async move {
            while let Some(exited_pid) = supervisor_rx.recv().await {
                let Some(m) = weak_for_sup.upgrade() else {
                    break;
                };
                let backoff = {
                    let mut inner = m.inner.lock().await;
                    if inner.pid != Some(exited_pid) || inner.stopping || !inner.enabled {
                        continue;
                    }
                    inner.running = false;
                    inner.pid = None;
                    inner.last_error = "sing-box exited unexpectedly".into();
                    if let Some(started) = inner.started_at {
                        if (Utc::now().fixed_offset() - started)
                            .to_std()
                            .map(|d| d >= SUPERVISOR_STABLE_RESET)
                            .unwrap_or(false)
                        {
                            inner.restarts = 0;
                        }
                    }
                    inner.restarts += 1;
                    supervisor_backoff(inner.restarts)
                };
                tokio::time::sleep(backoff).await;
                let m2 = m.clone();
                let mut inner = m2.inner.lock().await;
                if !inner.enabled || inner.stopping || inner.running || inner.binary_path.is_empty() || inner.config_path.is_empty() {
                    continue;
                }
                match m2.start_process_locked(&mut inner).await {
                    Ok(()) => {
                        let port = inner.listen_port as u16;
                        let hook = inner.on_transport_reset.clone();
                        drop(inner);
                        if wait_tcp_ready(&format!("127.0.0.1:{port}"), READY_WAIT_TIMEOUT).await.is_ok() {
                            if let Some(hook) = hook {
                                hook(port);
                            }
                        }
                    }
                    Err(e) => {
                        inner.last_error = format!("sing-box auto-restart failed: {e}");
                    }
                }
            }
        });

        mgr
    }

    /// Find the sing-box binary: configured path -> <dataDir>/bin/sing-box -> PATH.
    pub async fn resolve_binary(&self, configured: &str) -> (String, bool) {
        let trimmed = configured.trim();
        if !trimmed.is_empty() && Path::new(trimmed).is_file() {
            return (trimmed.to_string(), true);
        }
        let bin_name = if cfg!(windows) { "sing-box.exe" } else { "sing-box" };
        let data_dir = self.inner.lock().await.data_dir.clone();
        let local = data_dir.join("bin").join(bin_name);
        if local.is_file() {
            return (local.to_string_lossy().to_string(), true);
        }
        if let Ok(path_var) = std::env::var("PATH") {
            for dir in std::env::split_paths(&path_var) {
                let candidate = dir.join(bin_name);
                if candidate.is_file() {
                    return (candidate.to_string_lossy().to_string(), true);
                }
            }
        }
        (String::new(), false)
    }

    /// Probe `sing-box version` and detect whether legacy (< 1.12) DNS schema is required.
    pub async fn probe_binary_version(binary: &str) -> Result<(String, bool), String> {
        if binary.trim().is_empty() {
            return Err("binary path is empty".into());
        }
        let output = tokio::time::timeout(
            Duration::from_secs(5),
            Command::new(binary).arg("version").output(),
        )
        .await
        .map_err(|_| "probe sing-box version: timeout".to_string())?
        .map_err(|e| format!("probe sing-box version: {e}"))?;
        let text = format!(
            "{}{}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        if !output.status.success() && text.trim().is_empty() {
            return Err("probe sing-box version: non-zero exit".into());
        }
        let Some(caps) = regex::Regex::new(r"sing-box version\s+([0-9]+)\.([0-9]+)(?:\.([0-9A-Za-z._-]+))?")
            .ok()
            .and_then(|re| re.captures(&text))
        else {
            let first = text.lines().next().unwrap_or("").trim().to_string();
            return Ok((first, false));
        };
        let major: i32 = caps.get(1).and_then(|m| m.as_str().parse().ok()).unwrap_or(0);
        let minor: i32 = caps.get(2).and_then(|m| m.as_str().parse().ok()).unwrap_or(0);
        let mut ver = format!("{major}.{minor}");
        if let Some(patch) = caps.get(3) {
            ver.push('.');
            ver.push_str(patch.as_str());
        }
        Ok((ver, major == 1 && minor < 12))
    }

    /// Validate and apply the latest sing-box config.
    pub async fn apply_config(
        &self,
        enabled: bool,
        configured_binary: &str,
        opts: ConfigOptions,
    ) -> Result<ApplyResult, String> {
        let mut inner = self.inner.lock().await;
        inner.enabled = enabled;
        inner.listen_port = opts.listen_port;
        inner.auth_password = opts.auth_password.clone();

        if !enabled {
            self.stop_locked(&mut inner).await;
            inner.last_reload = Some(Utc::now().fixed_offset());
            inner.reload_mode = "stopped".into();
            inner.active_users.clear();
            inner.groups.clear();
            inner.active_node_count = 0;
            return Ok(ApplyResult {
                action: "stopped".into(),
                ..Default::default()
            });
        }

        let (binary, found) = {
            drop(inner);
            let (b, f) = self.resolve_binary(configured_binary).await;
            inner = self.inner.lock().await;
            (b, f)
        };
        if !found {
            let msg = "sing-box binary not found (checked configured path, data/bin/sing-box, and PATH)".to_string();
            inner.last_error = msg.clone();
            return Err(msg);
        }

        if let Ok((ver, legacy)) = Self::probe_binary_version(&binary).await {
            inner.version = ver;
            inner.legacy_dns = legacy;
        }
        let mut opts = opts;
        opts.legacy_dns = inner.legacy_dns;

        let gen: GeneratedConfig = match generate_singbox_config(&opts) {
            Ok(g) => g,
            Err(e) => {
                inner.last_error = self.redact_locked(&inner, &e);
                return Err(e);
            }
        };

        if gen.active_node_count == 0 {
            self.stop_locked(&mut inner).await;
            inner.binary_path = binary;
            inner.config_hash.clear();
            inner.active_node_count = 0;
            inner.groups.clear();
            inner.active_users.clear();
            inner.last_reload = Some(Utc::now().fixed_offset());
            inner.reload_mode = "standby".into();
            inner.last_error.clear();
            return Ok(ApplyResult {
                action: "standby".into(),
                ..Default::default()
            });
        }

        // Unchanged config/port/binary while running -> skip reload.
        if inner.running
            && inner.config_hash == gen.hash
            && inner.binary_path == binary
            && inner.listen_port == opts.listen_port
        {
            inner.groups = gen.groups.clone();
            inner.active_node_count = gen.active_node_count;
            inner.active_users = gen.active_users.clone();
            inner.reload_mode = "unchanged".into();
            return Ok(ApplyResult {
                action: "unchanged".into(),
                hash: gen.hash.clone(),
                groups: gen.groups.clone(),
            });
        }

        let cfg_dir = inner.data_dir.join("singbox");
        if let Err(e) = std::fs::create_dir_all(&cfg_dir) {
            inner.last_error = e.to_string();
            return Err(format!("create singbox dir: {e}"));
        }
        let tmp_path = cfg_dir.join("config.tmp.json");
        let final_path = cfg_dir.join("config.json");
        if let Err(e) = std::fs::write(&tmp_path, &gen.json) {
            inner.last_error = e.to_string();
            return Err(format!("write temp singbox config: {e}"));
        }
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let _ = std::fs::set_permissions(&cfg_dir, std::fs::Permissions::from_mode(0o700));
            let _ = std::fs::set_permissions(&tmp_path, std::fs::Permissions::from_mode(0o600));
        }

        if let Err(e) = run_check(&binary, &tmp_path).await {
            let redacted = self.redact_locked(&inner, &e);
            inner.last_error = redacted.clone();
            let _ = std::fs::remove_file(&tmp_path);
            return Err(redacted);
        }
        if let Err(e) = std::fs::rename(&tmp_path, &final_path) {
            let _ = std::fs::remove_file(&tmp_path);
            inner.last_error = e.to_string();
            return Err(format!("commit singbox config: {e}"));
        }

        let prev_port = inner.listen_port;
        let same_runtime = inner.running
            && inner.binary_path == binary
            && prev_port == opts.listen_port
            && inner.config_path == final_path.to_string_lossy();

        inner.binary_path = binary.clone();
        inner.config_path = final_path.to_string_lossy().to_string();
        inner.config_hash = gen.hash.clone();
        inner.active_node_count = gen.active_node_count;
        inner.groups = gen.groups.clone();
        inner.active_users = gen.active_users.clone();

        let mut action = "restart";
        if same_runtime {
            if let Some(pid) = inner.pid {
                if signal_reload(pid).is_ok() && self.verify_alive_after_reload(&mut inner, opts.listen_port).await {
                    action = "sighup";
                }
            }
        }

        let mut reset_ports: Vec<u16> = Vec::new();
        if action == "restart" {
            self.stop_locked(&mut inner).await;
            if let Err(e) = self.start_process_locked(&mut inner).await {
                let redacted = self.redact_locked(&inner, &e);
                inner.last_error = redacted.clone();
                return Err(redacted);
            }
            let addr = format!("127.0.0.1:{}", opts.listen_port);
            if let Err(e) = wait_tcp_ready(&addr, READY_WAIT_TIMEOUT).await {
                self.stop_locked(&mut inner).await;
                let msg = format!(
                    "sing-box did not become ready on 127.0.0.1:{}: {e}",
                    opts.listen_port
                );
                inner.last_error = msg.clone();
                return Err(msg);
            }
            if prev_port > 0 && prev_port != opts.listen_port {
                reset_ports.push(prev_port as u16);
            }
            reset_ports.push(opts.listen_port as u16);
        }

        inner.last_reload = Some(Utc::now().fixed_offset());
        inner.reload_mode = action.into();
        inner.last_error.clear();
        let hook = inner.on_transport_reset.clone();
        if let Some(hook) = hook {
            for p in reset_ports {
                hook(p);
            }
        }
        Ok(ApplyResult {
            action: action.into(),
            hash: gen.hash,
            groups: gen.groups,
        })
    }

    async fn verify_alive_after_reload(&self, inner: &mut Inner, port: i32) -> bool {
        // Wait briefly to see if the process exits after SIGHUP.
        let check = async {
            let deadline = tokio::time::Instant::now() + RELOAD_SETTLE_DURATION;
            while tokio::time::Instant::now() < deadline {
                if !inner.running || inner.pid.is_none() {
                    return false;
                }
                tokio::time::sleep(Duration::from_millis(25)).await;
            }
            wait_tcp_ready(&format!("127.0.0.1:{port}"), Duration::from_millis(1500))
                .await
                .is_ok()
        };
        check.await
    }

    /// Force a smooth restart of the current sing-box process with the existing config.
    pub async fn restart(&self) -> Result<(), String> {
        let mut inner = self.inner.lock().await;
        if !inner.enabled || inner.binary_path.is_empty() || inner.config_path.is_empty() {
            return Err("sing-box engine is not enabled or configured".into());
        }
        let binary = inner.binary_path.clone();
        let cfg = PathBuf::from(inner.config_path.clone());
        if let Err(e) = run_check(&binary, &cfg).await {
            let redacted = self.redact_locked(&inner, &e);
            inner.last_error = redacted.clone();
            return Err(redacted);
        }
        self.stop_locked(&mut inner).await;
        if let Err(e) = self.start_process_locked(&mut inner).await {
            let redacted = self.redact_locked(&inner, &e);
            inner.last_error = redacted.clone();
            return Err(redacted);
        }
        let port = inner.listen_port;
        if let Err(e) = wait_tcp_ready(&format!("127.0.0.1:{port}"), READY_WAIT_TIMEOUT).await {
            self.stop_locked(&mut inner).await;
            let msg = format!("sing-box restart ready timeout: {e}");
            inner.last_error = msg.clone();
            return Err(msg);
        }
        inner.last_reload = Some(Utc::now().fixed_offset());
        inner.reload_mode = "restart".into();
        inner.last_error.clear();
        let hook = inner.on_transport_reset.clone();
        drop(inner);
        if let Some(hook) = hook {
            if port > 0 {
                hook(port as u16);
            }
        }
        Ok(())
    }

    /// Gracefully stop the child process (shutdown callback).
    pub async fn stop(&self) -> Result<(), String> {
        let mut inner = self.inner.lock().await;
        inner.enabled = false;
        self.stop_locked(&mut inner).await;
        Ok(())
    }

    /// Current engine status snapshot (redacted, no password).
    pub async fn status(&self, configured_binary: &str) -> EngineStatus {
        let inner = self.inner.lock().await;
        let mut bin = inner.binary_path.clone();
        let mut found = !bin.is_empty();
        if !found {
            drop(inner);
            let (b, f) = self.resolve_binary(configured_binary).await;
            bin = b;
            found = f;
            let inner = self.inner.lock().await;
            return EngineStatus {
                enabled: inner.enabled,
                running: inner.running,
                binary_path: bin,
                binary_found: found,
                version: inner.version.clone(),
                pid: inner.pid.unwrap_or(0),
                listen_addr: if inner.listen_port > 0 {
                    format!("127.0.0.1:{}", inner.listen_port)
                } else {
                    String::new()
                },
                listen_port: inner.listen_port,
                config_hash: inner.config_hash.clone(),
                active_node_count: inner.active_node_count,
                group_count: inner.groups.len(),
                started_at: inner.started_at,
                last_reload_at: inner.last_reload,
                last_reload_mode: if inner.reload_mode.is_empty() {
                    None
                } else {
                    Some(inner.reload_mode.clone())
                },
                restart_count: inner.restarts,
                last_error: if inner.last_error.is_empty() {
                    None
                } else {
                    Some(inner.last_error.clone())
                },
                recent_logs: inner.recent_logs.clone(),
            };
        }
        EngineStatus {
            enabled: inner.enabled,
            running: inner.running,
            binary_path: bin,
            binary_found: found,
            version: inner.version.clone(),
            pid: inner.pid.unwrap_or(0),
            listen_addr: if inner.listen_port > 0 {
                format!("127.0.0.1:{}", inner.listen_port)
            } else {
                String::new()
            },
            listen_port: inner.listen_port,
            config_hash: inner.config_hash.clone(),
            active_node_count: inner.active_node_count,
            group_count: inner.groups.len(),
            started_at: inner.started_at,
            last_reload_at: inner.last_reload,
            last_reload_mode: if inner.reload_mode.is_empty() {
                None
            } else {
                Some(inner.reload_mode.clone())
            },
            restart_count: inner.restarts,
            last_error: if inner.last_error.is_empty() {
                None
            } else {
                Some(inner.last_error.clone())
            },
            recent_logs: inner.recent_logs.clone(),
        }
    }

    pub async fn snapshot_runtime(&self) -> RuntimeSnapshot {
        let inner = self.inner.lock().await;
        RuntimeSnapshot {
            enabled: inner.enabled,
            running: inner.running,
            listen_port: inner.listen_port,
            auth_password: inner.auth_password.clone(),
            active_users: inner.active_users.clone(),
            groups: inner.groups.clone(),
        }
    }

    fn redact_locked(&self, inner: &Inner, text: &str) -> String {
        if !inner.auth_password.is_empty() {
            text.replace(&inner.auth_password, "[REDACTED]")
        } else {
            text.to_string()
        }
    }

    async fn start_process_locked(&self, inner: &mut Inner) -> Result<(), String> {
        let binary = inner.binary_path.clone();
        let cfg_path = inner.config_path.clone();
        let started_at = Utc::now().fixed_offset();
        let mut cmd = Command::new(&binary);
        cmd.arg("run").arg("-c").arg(&cfg_path);
        cmd.stdin(Stdio::null());
        cmd.stdout(Stdio::piped());
        cmd.stderr(Stdio::piped());
        cmd.kill_on_drop(false);

        #[cfg(unix)]
        {
            let parent_pid = std::process::id() as i32;
            // SAFETY: only async-signal-safe syscalls are used in pre_exec.
            unsafe {
                cmd.pre_exec(move || {
                    libc::setsid();
                    libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGTERM);
                    // Guard against the parent dying between fork and prctl.
                    if libc::getppid() != parent_pid {
                        libc::_exit(0);
                    }
                    Ok(())
                });
            }
        }

        let mut child = cmd.spawn().map_err(|e| format!("start sing-box: {e}"))?;
        let pid = child.id().ok_or_else(|| "sing-box has no pid".to_string())?;
        let stdout = child.stdout.take();
        let stderr = child.stderr.take();
        let log_tx_out = self.track.log_tx.clone();
        if let Some(out) = stdout {
            tokio::spawn(async move {
                let mut reader = BufReader::new(out);
                let mut line = String::new();
                loop {
                    line.clear();
                    match reader.read_line(&mut line).await {
                        Ok(0) | Err(_) => break,
                        Ok(_) => {
                            let trimmed = line.trim().to_string();
                            if !trimmed.is_empty() {
                                let _ = log_tx_out.send(trimmed);
                            }
                        }
                    }
                }
            });
        }
        let log_tx_err = self.track.log_tx.clone();
        if let Some(err) = stderr {
            tokio::spawn(async move {
                let mut reader = BufReader::new(err);
                let mut line = String::new();
                loop {
                    line.clear();
                    match reader.read_line(&mut line).await {
                        Ok(0) | Err(_) => break,
                        Ok(_) => {
                            let trimmed = line.trim().to_string();
                            if !trimmed.is_empty() {
                                let _ = log_tx_err.send(trimmed);
                            }
                        }
                    }
                }
            });
        }

        self.track.live_pid.store(pid, Ordering::SeqCst);
        self.track.stopping.store(false, Ordering::SeqCst);
        let track = self.track.clone();
        tokio::spawn(async move {
            let status = child.wait().await;
            track.live_pid.store(0, Ordering::SeqCst);
            track.exit_notify.notify_waiters();
            let _ = status;
            let _ = track.supervisor_tx.send(pid);
        });

        inner.pid = Some(pid);
        inner.stopping = false;
        inner.running = true;
        inner.started_at = Some(started_at);
        Ok(())
    }

    async fn stop_locked(&self, inner: &mut Inner) {
        let Some(pid) = inner.pid else {
            inner.running = false;
            return;
        };
        inner.stopping = true;
        inner.pid = None;
        inner.running = false;
        self.track.stopping.store(true, Ordering::SeqCst);
        let track = self.track.clone();
        terminate_subprocess(pid, &track, STOP_GRACE_TIMEOUT).await;
        inner.stopping = false;
    }
}

fn supervisor_backoff(attempt: u32) -> Duration {
    match attempt {
        0 | 1 => Duration::from_secs(1),
        2 => Duration::from_secs(2),
        3 => Duration::from_secs(5),
        _ => Duration::from_secs(15),
    }
}

async fn run_check(binary: &str, cfg_path: &Path) -> Result<(), String> {
    let output = tokio::time::timeout(
        CHECK_CONFIG_TIMEOUT,
        Command::new(binary)
            .arg("check")
            .arg("-c")
            .arg(cfg_path)
            .output(),
    )
    .await
    .map_err(|_| "sing-box check failed: timeout".to_string())?
    .map_err(|e| format!("sing-box check failed: {e}"))?;
    if output.status.success() {
        return Ok(());
    }
    let snippet = format!(
        "{}{}",
        String::from_utf8_lossy(&output.stdout),
        String::from_utf8_lossy(&output.stderr)
    )
    .trim()
    .to_string();
    if !snippet.is_empty() {
        Err(format!("sing-box check failed: {snippet}"))
    } else {
        Err(format!("sing-box check failed: exit status {}", output.status))
    }
}

pub async fn wait_tcp_ready(addr: &str, timeout: Duration) -> Result<(), String> {
    let deadline = tokio::time::Instant::now() + timeout;
    let mut last_err = String::new();
    while tokio::time::Instant::now() < deadline {
        match tokio::time::timeout(
            Duration::from_millis(250),
            tokio::net::TcpStream::connect(addr),
        )
        .await
        {
            Ok(Ok(_stream)) => return Ok(()),
            Ok(Err(e)) => last_err = e.to_string(),
            Err(_) => last_err = "tcp connect timeout".into(),
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    if last_err.is_empty() {
        last_err = "tcp ready timeout".into();
    }
    Err(last_err)
}

#[cfg(unix)]
fn signal_reload(pid: u32) -> Result<(), String> {
    // SAFETY: kill with SIGHUP to a known child pid.
    let rc = unsafe { libc::kill(pid as i32, libc::SIGHUP) };
    if rc == 0 {
        Ok(())
    } else {
        Err("sighup failed".into())
    }
}

#[cfg(not(unix))]
fn signal_reload(_pid: u32) -> Result<(), String> {
    Err("sighup reload unsupported on this platform".into())
}

#[cfg(unix)]
async fn terminate_subprocess(pid: u32, track: &ProcTrack, timeout: Duration) {
    // Send SIGTERM to the whole process group (-pid) since the child called setsid().
    unsafe {
        libc::kill(-(pid as i32), libc::SIGTERM);
        libc::kill(pid as i32, libc::SIGTERM);
    }
    if wait_live_pid_cleared(pid, track, timeout).await {
        return;
    }
    unsafe {
        libc::kill(-(pid as i32), libc::SIGKILL);
        libc::kill(pid as i32, libc::SIGKILL);
    }
    let _ = wait_live_pid_cleared(pid, track, Duration::from_secs(2)).await;
}

#[cfg(not(unix))]
async fn terminate_subprocess(pid: u32, track: &ProcTrack, timeout: Duration) {
    // Windows fallback: process kill via taskkill on the pid.
    let _ = Command::new("taskkill")
        .args(["/PID", &pid.to_string(), "/T", "/F"])
        .output()
        .await;
    let _ = wait_live_pid_cleared(pid, track, timeout).await;
}

async fn wait_live_pid_cleared(pid: u32, track: &ProcTrack, timeout: Duration) -> bool {
    let deadline = tokio::time::Instant::now() + timeout;
    loop {
        if track.live_pid.load(Ordering::SeqCst) != pid {
            return true;
        }
        let now = tokio::time::Instant::now();
        if now >= deadline {
            return false;
        }
        let remaining = deadline - now;
        let wait = remaining.min(Duration::from_millis(50));
        let _ = tokio::time::timeout(wait, track.exit_notify.notified()).await;
    }
}

/// Convenience helper: convert parsed subscription nodes into ProxyNode rows (before DB insert).
#[allow(dead_code)]
pub fn parsed_nodes_to_models(sub_id: u32, nodes: &[ParsedNode]) -> Vec<ProxyNode> {
    nodes
        .iter()
        .map(|n| ProxyNode {
            id: 0,
            subscription_id: sub_id,
            node_key: n.node_key.clone(),
            name: n.name.clone(),
            protocol: n.protocol.clone(),
            server: n.server.clone(),
            port: n.port,
            region: n.region.clone(),
            outbound_json: n.outbound_json.clone(),
            status: PROXY_NODE_STATUS_ACTIVE.into(),
            last_latency_ms: 0,
            last_exit_ip: String::new(),
            last_checked_at: None,
            created_at: None,
            updated_at: None,
        })
        .collect()
}

/// Derive groups over active nodes excluding missing ones (helper for status).
#[allow(dead_code)]
pub fn active_groups(nodes: &[ProxyNode], sub_names: &BTreeMap<u32, String>) -> Vec<ProxyGroup> {
    let active: Vec<ProxyNode> = nodes
        .iter()
        .filter(|n| n.status == PROXY_NODE_STATUS_ACTIVE)
        .cloned()
        .collect();
    derive_url_test_groups(&active, sub_names)
}
