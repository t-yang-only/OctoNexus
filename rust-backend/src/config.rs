use std::path::Path;

use serde::{Deserialize, Serialize};

pub const APP_NAME: &str = "octopus";
pub const APP_VERSION: &str = "v0.13.13";

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ServerConfig {
    pub host: String,
    pub port: u16,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct LogConfig {
    pub level: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct DatabaseConfig {
    #[serde(rename = "type")]
    pub db_type: String,
    pub path: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct Config {
    pub server: ServerConfig,
    pub log: LogConfig,
    pub database: DatabaseConfig,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            server: ServerConfig {
                host: "0.0.0.0".to_string(),
                port: 8080,
            },
            log: LogConfig {
                level: "info".to_string(),
            },
            database: DatabaseConfig {
                db_type: "sqlite".to_string(),
                path: "data/data.db".to_string(),
            },
        }
    }
}

impl Config {
    /// Load config from `path` (or `data/config.json` when empty), applying
    /// `OCTOPUS_*` environment overrides with `.` replaced by `_`.
    pub fn load(path: &str) -> Result<Config, String> {
        let file_path = if path.is_empty() {
            Path::new("data").join("config.json")
        } else {
            Path::new(path).to_path_buf()
        };

        let mut cfg = if file_path.exists() {
            let text = std::fs::read_to_string(&file_path)
                .map_err(|e| format!("read config file {}: {e}", file_path.display()))?;
            serde_json::from_str::<Config>(&text)
                .map_err(|e| format!("parse config file {}: {e}", file_path.display()))?
        } else {
            let defaults = Config::default();
            if let Some(parent) = file_path.parent() {
                if !parent.as_os_str().is_empty() {
                    let _ = std::fs::create_dir_all(parent);
                }
            }
            let text = serde_json::to_string_pretty(&defaults).map_err(|e| e.to_string())?;
            let _ = std::fs::write(&file_path, text);
            defaults
        };

        cfg.apply_env();
        Ok(cfg)
    }

    /// Apply environment overrides: OCTOPUS_SERVER_HOST, OCTOPUS_SERVER_PORT,
    /// OCTOPUS_LOG_LEVEL, OCTOPUS_DATABASE_TYPE, OCTOPUS_DATABASE_PATH.
    pub fn apply_env(&mut self) {
        if let Ok(v) = std::env::var("OCTOPUS_SERVER_HOST") {
            if !v.is_empty() {
                self.server.host = v;
            }
        }
        if let Ok(v) = std::env::var("OCTOPUS_SERVER_PORT") {
            if let Ok(p) = v.parse::<u16>() {
                self.server.port = p;
            }
        }
        if let Ok(v) = std::env::var("OCTOPUS_LOG_LEVEL") {
            if !v.is_empty() {
                self.log.level = v;
            }
        }
        if let Ok(v) = std::env::var("OCTOPUS_DATABASE_TYPE") {
            if !v.is_empty() {
                self.database.db_type = v;
            }
        }
        if let Ok(v) = std::env::var("OCTOPUS_DATABASE_PATH") {
            if !v.is_empty() {
                self.database.path = v;
            }
        }
    }

    pub fn listen_addr(&self) -> String {
        format!("{}:{}", self.server.host, self.server.port)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn defaults_match_go() {
        let cfg = Config::default();
        assert_eq!(cfg.server.host, "0.0.0.0");
        assert_eq!(cfg.server.port, 8080);
        assert_eq!(cfg.database.db_type, "sqlite");
        assert_eq!(cfg.database.path, "data/data.db");
        assert_eq!(cfg.log.level, "info");
    }

    #[test]
    fn loads_explicit_file() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("config.json");
        std::fs::write(
            &file,
            r#"{"server":{"host":"127.0.0.1","port":18088},"log":{"level":"debug"},"database":{"type":"sqlite","path":"/tmp/x.db"}}"#,
        )
        .unwrap();
        let cfg = Config::load(file.to_str().unwrap()).unwrap();
        assert_eq!(cfg.server.port, 18088);
        assert_eq!(cfg.log.level, "debug");
        assert_eq!(cfg.database.path, "/tmp/x.db");
    }
}
