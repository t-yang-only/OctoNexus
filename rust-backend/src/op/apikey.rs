use crate::db::models::{APIKey, StatsAPIKey};
use crate::state::AppState;

pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let keys: Vec<APIKey> = sqlx::query_as("SELECT * FROM api_keys")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to load api keys: {e}"))?;
    if let Ok(mut cache) = state.cache.write() {
        cache.api_keys.clear();
        cache.api_key_map.clear();
        for k in keys {
            cache.api_key_map.insert(k.api_key.clone(), k.id);
            cache.api_keys.insert(k.id, k);
        }
    }
    Ok(())
}

pub async fn create(state: &AppState, key: APIKey) -> Result<APIKey, String> {
    let supported = key
        .supported_models
        .as_ref()
        .map(|v| serde_json::to_string(v).unwrap_or_else(|_| "[]".into()));
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO api_keys(name, api_key, enabled, expire_at, max_cost, supported_models) VALUES (?, ?, ?, ?, ?, ?) RETURNING id",
    )
    .bind(&key.name)
    .bind(&key.api_key)
    .bind(key.enabled)
    .bind(key.expire_at)
    .bind(key.max_cost)
    .bind(&supported)
    .fetch_one(&state.db)
    .await
    .map_err(|e| format!("failed to create API key: {e}"))?;
    let mut saved = key;
    saved.id = id as i32;
    if let Ok(mut cache) = state.cache.write() {
        cache.api_key_map.insert(saved.api_key.clone(), saved.id);
        cache.api_keys.insert(saved.id, saved.clone());
    }
    Ok(saved)
}

pub async fn update(state: &AppState, mut key: APIKey) -> Result<APIKey, String> {
    let existing = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        cache.api_keys.get(&key.id).cloned()
    };
    let Some(existing) = existing else {
        return Err("API key not found".into());
    };
    if key.api_key.is_empty() {
        key.api_key = existing.api_key.clone();
    }
    let supported = key
        .supported_models
        .as_ref()
        .map(|v| serde_json::to_string(v).unwrap_or_else(|_| "[]".into()));
    sqlx::query("UPDATE api_keys SET name = ?, api_key = ?, enabled = ?, expire_at = ?, max_cost = ?, supported_models = ? WHERE id = ?")
        .bind(&key.name)
        .bind(&key.api_key)
        .bind(key.enabled)
        .bind(key.expire_at)
        .bind(key.max_cost)
        .bind(&supported)
        .bind(key.id)
        .execute(&state.db)
        .await
        .map_err(|e| format!("failed to update API key: {e}"))?;
    if let Ok(mut cache) = state.cache.write() {
        if key.api_key != existing.api_key {
            cache.api_key_map.remove(&existing.api_key);
            cache.api_key_map.insert(key.api_key.clone(), key.id);
        }
        cache.api_keys.insert(key.id, key.clone());
    }
    Ok(key)
}

pub fn list(state: &AppState) -> Vec<APIKey> {
    let mut keys: Vec<APIKey> = match state.cache.read() {
        Ok(cache) => cache.api_keys.values().cloned().collect(),
        Err(_) => Vec::new(),
    };
    keys.sort_by_key(|k| k.id);
    keys
}

pub fn get(state: &AppState, id: i32) -> Result<APIKey, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    cache.api_keys.get(&id).cloned().ok_or_else(|| "API key not found".to_string())
}

pub fn get_by_key(state: &AppState, api_key: &str) -> Result<APIKey, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    let id = cache
        .api_key_map
        .get(api_key)
        .ok_or_else(|| "API key not found".to_string())?;
    cache.api_keys.get(id).cloned().ok_or_else(|| "API key not found".to_string())
}

pub async fn delete(state: &AppState, id: i32) -> Result<(), String> {
    let existing = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        cache.api_keys.get(&id).cloned()
    };
    let Some(existing) = existing else {
        return Err("API key not found".into());
    };
    sqlx::query("DELETE FROM stats_api_keys WHERE api_key_id = ?")
        .bind(id)
        .execute(&state.db)
        .await
        .map_err(|e| format!("failed to delete stats API key: {e}"))?;
    let res = sqlx::query("DELETE FROM api_keys WHERE id = ?")
        .bind(id)
        .execute(&state.db)
        .await
        .map_err(|e| format!("failed to delete API key: {e}"))?;
    if res.rows_affected() == 0 {
        return Err("API key not found".into());
    }
    if let Ok(mut cache) = state.cache.write() {
        cache.api_keys.remove(&id);
        cache.api_key_map.remove(&existing.api_key);
    }
    if let Ok(mut stats) = state.stats.lock() {
        stats.api_keys.remove(&id);
        stats.dirty_api_keys.remove(&id);
    }
    Ok(())
}

pub fn stats_get(state: &AppState, id: i32) -> StatsAPIKey {
    state
        .stats
        .lock()
        .ok()
        .and_then(|s| s.api_keys.get(&id).cloned())
        .unwrap_or(StatsAPIKey {
            api_key_id: id,
            metrics: Default::default(),
        })
}
