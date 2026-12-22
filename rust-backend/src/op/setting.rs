use crate::db::models::Setting;
use crate::settings;
use crate::state::AppState;

/// Refresh setting cache from DB, inserting missing default settings.
pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let mut settings_rows: Vec<Setting> = sqlx::query_as("SELECT key, value FROM settings ORDER BY key")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to get settings: {e}"))?;

    let existing: std::collections::HashSet<String> =
        settings_rows.iter().map(|s| s.key.clone()).collect();
    let mut added = Vec::new();
    for (key, value) in settings::default_settings() {
        if !existing.contains(&key) {
            added.push(Setting { key, value });
        }
    }
    for row in &added {
        sqlx::query("INSERT OR IGNORE INTO settings(key, value) VALUES (?, ?)")
            .bind(&row.key)
            .bind(&row.value)
            .execute(&state.db)
            .await
            .map_err(|e| format!("failed to create missing settings: {e}"))?;
    }
    settings_rows.extend(added);

    if let Ok(mut cache) = state.cache.write() {
        cache.settings.clear();
        for s in settings_rows {
            cache.settings.insert(s.key, s.value);
        }
    }
    Ok(())
}

/// Setting list from cache sorted by key.
pub fn list(state: &AppState) -> Vec<Setting> {
    let mut out: Vec<Setting> = match state.cache.read() {
        Ok(cache) => cache
            .settings
            .iter()
            .map(|(k, v)| Setting {
                key: k.clone(),
                value: v.clone(),
            })
            .collect(),
        Err(_) => Vec::new(),
    };
    out.sort_by(|a, b| a.key.cmp(&b.key));
    out
}
