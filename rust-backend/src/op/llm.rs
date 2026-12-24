use crate::db::models::{LLMInfo, LLMPrice};
use crate::state::AppState;

pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let infos: Vec<LLMInfo> = sqlx::query_as("SELECT * FROM llm_infos")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to load llm infos: {e}"))?;
    if let Ok(mut cache) = state.cache.write() {
        cache.llms.clear();
        for i in infos {
            cache.llms.insert(i.name, i.price);
        }
    }
    Ok(())
}

pub fn list(state: &AppState) -> Vec<LLMInfo> {
    let mut out: Vec<LLMInfo> = match state.cache.read() {
        Ok(cache) => cache
            .llms
            .iter()
            .map(|(name, price)| LLMInfo {
                name: name.clone(),
                price: price.clone(),
            })
            .collect(),
        Err(_) => Vec::new(),
    };
    out.sort_by(|a, b| a.name.cmp(&b.name));
    out
}

pub fn get(state: &AppState, name: &str) -> Result<LLMPrice, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    cache
        .llms
        .get(&name.to_ascii_lowercase())
        .cloned()
        .ok_or_else(|| "model not found".to_string())
}

pub async fn create(state: &AppState, info: LLMInfo) -> Result<(), String> {
    {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        if cache.llms.contains_key(&info.name) {
            return Err("model already exists".into());
        }
    }
    sqlx::query("INSERT INTO llm_infos(name, input, output, cache_read, cache_write) VALUES (?, ?, ?, ?, ?)")
        .bind(&info.name)
        .bind(info.price.input)
        .bind(info.price.output)
        .bind(info.price.cache_read)
        .bind(info.price.cache_write)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut cache) = state.cache.write() {
        cache.llms.insert(info.name, info.price);
    }
    Ok(())
}

pub async fn update(state: &AppState, info: LLMInfo) -> Result<(), String> {
    {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        if !cache.llms.contains_key(&info.name) {
            return Err("model not found".into());
        }
    }
    sqlx::query("UPDATE llm_infos SET input = ?, output = ?, cache_read = ?, cache_write = ? WHERE name = ?")
        .bind(info.price.input)
        .bind(info.price.output)
        .bind(info.price.cache_read)
        .bind(info.price.cache_write)
        .bind(&info.name)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut cache) = state.cache.write() {
        cache.llms.insert(info.name, info.price);
    }
    Ok(())
}

pub async fn delete(state: &AppState, name: &str) -> Result<(), String> {
    let exists = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        if !cache.llms.contains_key(name) {
            return Err("model not found".into());
        }
        cache
            .channel_models
            .values()
            .any(|m| m.name.to_ascii_lowercase() == name)
    };
    if exists {
        return Err("model is referenced by channel".into());
    }
    sqlx::query("DELETE FROM llm_infos WHERE name = ?")
        .bind(name)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut cache) = state.cache.write() {
        cache.llms.remove(name);
    }
    Ok(())
}

pub async fn cleanup_ghosts(state: &AppState) -> Result<(), String> {
    let ghosts: Vec<String> = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        let referenced: std::collections::HashSet<String> = cache
            .channel_models
            .values()
            .map(|m| m.name.to_ascii_lowercase())
            .collect();
        cache
            .llms
            .keys()
            .filter(|name| !referenced.contains(*name))
            .cloned()
            .collect()
    };
    if ghosts.is_empty() {
        return Ok(());
    }
    for name in &ghosts {
        sqlx::query("DELETE FROM llm_infos WHERE name = ?")
            .bind(name)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    }
    if let Ok(mut cache) = state.cache.write() {
        for name in &ghosts {
            cache.llms.remove(name);
        }
    }
    Ok(())
}

/// Batch insert skipping existing models.
pub async fn batch_create(state: &AppState, infos: Vec<LLMInfo>) -> Result<(), String> {
    if infos.is_empty() {
        return Ok(());
    }
    let new_infos: Vec<LLMInfo> = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        infos
            .into_iter()
            .filter(|i| !cache.llms.contains_key(&i.name))
            .collect()
    };
    if new_infos.is_empty() {
        return Ok(());
    }
    for info in &new_infos {
        sqlx::query("INSERT OR IGNORE INTO llm_infos(name, input, output, cache_read, cache_write) VALUES (?, ?, ?, ?, ?)")
            .bind(&info.name)
            .bind(info.price.input)
            .bind(info.price.output)
            .bind(info.price.cache_read)
            .bind(info.price.cache_write)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    }
    if let Ok(mut cache) = state.cache.write() {
        for info in new_infos {
            cache.llms.entry(info.name).or_insert(info.price);
        }
    }
    Ok(())
}

/// Batch upsert (insert or update).
pub async fn batch_save(state: &AppState, infos: Vec<LLMInfo>) -> Result<(), String> {
    if infos.is_empty() {
        return Ok(());
    }
    for info in &infos {
        sqlx::query("INSERT INTO llm_infos(name, input, output, cache_read, cache_write) VALUES (?, ?, ?, ?, ?) ON CONFLICT(name) DO UPDATE SET input = excluded.input, output = excluded.output, cache_read = excluded.cache_read, cache_write = excluded.cache_write")
            .bind(&info.name)
            .bind(info.price.input)
            .bind(info.price.output)
            .bind(info.price.cache_read)
            .bind(info.price.cache_write)
            .execute(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    }
    if let Ok(mut cache) = state.cache.write() {
        for info in infos {
            cache.llms.insert(info.name, info.price);
        }
    }
    Ok(())
}

/// Clear all stored model prices from the database and cache.
pub async fn clear(state: &AppState) -> Result<usize, String> {
    let count = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        cache.llms.len()
    };
    sqlx::query("DELETE FROM llm_infos")
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut cache) = state.cache.write() {
        cache.llms.clear();
    }
    Ok(count)
}
