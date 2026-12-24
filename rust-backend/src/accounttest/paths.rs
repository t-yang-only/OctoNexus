use std::path::PathBuf;

use crate::config::Config;

pub fn data_dir(config: &Config) -> PathBuf {
    if let Ok(value) = std::env::var("OCTONEXUS_DATA_DIR") {
        if !value.trim().is_empty() {
            return PathBuf::from(value.trim());
        }
    }
    let db_path = config.database.path.trim();
    if db_path.is_empty() || db_path == ":memory:" {
        return PathBuf::from("data");
    }
    let parent = std::path::Path::new(db_path)
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .map(PathBuf::from);
    parent.unwrap_or_else(|| PathBuf::from("."))
}

pub fn fingerprint_cache_path(config: &Config) -> PathBuf {
    if let Ok(value) = std::env::var("OCTONEXUS_DUBIAS_DIR") {
        let trimmed = value.trim();
        if !trimmed.is_empty() {
            if trimmed.to_ascii_lowercase().ends_with(".bin") {
                return PathBuf::from(trimmed);
            }
            return PathBuf::from(trimmed).join("data.bin");
        }
    }
    data_dir(config).join("cache").join("dubias").join("data.bin")
}

pub fn history_path(config: &Config) -> PathBuf {
    if let Ok(value) = std::env::var("OCTONEXUS_ACCOUNT_TEST_HISTORY") {
        let trimmed = value.trim();
        if !trimmed.is_empty() {
            return PathBuf::from(trimmed);
        }
    }
    data_dir(config).join("account_test_history.json")
}

pub fn capability_history_path(config: &Config) -> PathBuf {
    if let Ok(value) = std::env::var("OCTONEXUS_CAPABILITY_HISTORY") {
        let trimmed = value.trim();
        if !trimmed.is_empty() {
            return PathBuf::from(trimmed);
        }
    }
    data_dir(config).join("account_test_capability_history.json")
}
