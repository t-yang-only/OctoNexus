//! Model pricing: remote update from models.dev, preset fallback and lookup
//! matching (mirrors `internal/price/price.go` and `presets.go`).

use std::collections::HashMap;
use std::sync::RwLock;

use chrono::{DateTime, FixedOffset, Utc};

use crate::db::models::LLMPrice;
use crate::price_presets::preset_price;

const LLM_PRICE_URL: &str = "https://models.dev/api.json";

pub struct PriceBook {
    prices: RwLock<HashMap<String, LLMPrice>>,
    last_update: RwLock<Option<DateTime<FixedOffset>>>,
}

impl Default for PriceBook {
    fn default() -> Self {
        Self::new()
    }
}

impl PriceBook {
    pub fn new() -> Self {
        Self {
            prices: RwLock::new(HashMap::new()),
            last_update: RwLock::new(None),
        }
    }

    pub fn last_update_time(&self) -> Option<DateTime<FixedOffset>> {
        self.last_update.read().ok().and_then(|g| *g)
    }

    /// Look up a calibrated price: exact match, then contiguous segment match
    /// (split by non `[a-z0-9.]`, model id split by `-`). Ambiguous → None.
    pub fn get_price(&self, model_name: &str) -> Option<LLMPrice> {
        let name = model_name.to_ascii_lowercase();
        let prices = self.prices.read().ok()?;
        if let Some(p) = prices.get(&name) {
            return Some(p.clone());
        }
        let segments: Vec<&str> = name
            .split(|c: char| !(c.is_ascii_lowercase() || c.is_ascii_digit() || c == '.'))
            .filter(|s| !s.is_empty())
            .collect();
        let mut matched_id = String::new();
        let mut matched_count = 0usize;
        let mut ambiguous = false;
        for (model_id, price) in prices.iter() {
            let id_segments: Vec<&str> = model_id.split('-').collect();
            if id_segments.len() > segments.len() {
                continue;
            }
            'outer: for start in 0..=(segments.len() - id_segments.len()) {
                for (i, seg) in id_segments.iter().enumerate() {
                    if segments[start + i] != *seg {
                        continue 'outer;
                    }
                }
                if id_segments.len() > matched_count {
                    matched_id = model_id.clone();
                    matched_count = id_segments.len();
                    ambiguous = false;
                } else if id_segments.len() == matched_count {
                    if let Some(prev) = prices.get(&matched_id) {
                        if prev != price {
                            ambiguous = true;
                        }
                    }
                }
                break;
            }
        }
        if matched_id.is_empty() || ambiguous {
            return None;
        }
        prices.get(&matched_id).cloned()
    }

    /// Fetch `https://models.dev/api.json` (direct first, then system proxy) and
    /// refresh the in-memory price map. Mirrors Go `UpdateLLMPrice`.
    pub async fn update_from_remote(
        &self,
        rhttp: &crate::rhttp::ClientPool,
        system_proxy_url: &str,
    ) -> Result<(), String> {
        let body = match fetch_price_body(rhttp.direct().ok().as_ref()).await {
            Ok(b) => b,
            Err(e) => {
                tracing::warn!("direct request failed, trying with proxy: {e}");
                let proxy = rhttp
                    .system(system_proxy_url)
                    .map_err(|e| e.to_string())?;
                fetch_price_body(Some(&proxy)).await?
            }
        };
        let parsed: HashMap<String, ProviderEntry> =
            serde_json::from_slice(&body).map_err(|e| format!("failed to parse LLM info: {e}"))?;
        let mut updated: HashMap<String, LLMPrice> = HashMap::new();
        for (provider, entry) in parsed {
            let Some(families) = developer_families(&provider) else {
                continue;
            };
            for model in entry.models.values() {
                let model_id = model.id.to_ascii_lowercase();
                let family = model.family.to_ascii_lowercase();
                if model_id.is_empty()
                    || !model.modalities.output.iter().any(|o| o == "text")
                    || model_id.contains("embed")
                    || family.contains("embed")
                {
                    continue;
                }
                if !families.iter().any(|prefix| family.starts_with(prefix)) {
                    continue;
                }
                updated.insert(
                    model_id,
                    LLMPrice {
                        input: model.cost.input,
                        output: model.cost.output,
                        cache_read: model.cost.cache_read,
                        cache_write: model.cost.cache_write,
                    },
                );
            }
        }
        if let Ok(mut prices) = self.prices.write() {
            *prices = updated;
        }
        if let Ok(mut last) = self.last_update.write() {
            *last = Some(Utc::now().fixed_offset());
        }
        Ok(())
    }
}

fn developer_families(provider: &str) -> Option<&'static [&'static str]> {
    const OPENAI: &[&str] = &["gpt", "o"];
    const ANTHROPIC: &[&str] = &["claude"];
    const GOOGLE: &[&str] = &["gemini", "gemma", "lyria", "veo"];
    const DEEPSEEK: &[&str] = &["deepseek"];
    const XAI: &[&str] = &["grok"];
    const ALIBABA: &[&str] = &["qwen", "qvq"];
    const ZHIPUAI: &[&str] = &["glm"];
    const MINIMAX: &[&str] = &["minimax"];
    const MOONSHOTAI: &[&str] = &["kimi"];
    const V0: &[&str] = &["v0"];
    const XIAOMI: &[&str] = &["mimo"];
    match provider {
        "openai" => Some(OPENAI),
        "anthropic" => Some(ANTHROPIC),
        "google" => Some(GOOGLE),
        "deepseek" => Some(DEEPSEEK),
        "xai" => Some(XAI),
        "alibaba" => Some(ALIBABA),
        "zhipuai" => Some(ZHIPUAI),
        "minimax" => Some(MINIMAX),
        "moonshotai" => Some(MOONSHOTAI),
        "v0" => Some(V0),
        "xiaomi" => Some(XIAOMI),
        _ => None,
    }
}

#[derive(Debug, serde::Deserialize)]
struct ProviderEntry {
    #[serde(default)]
    models: HashMap<String, PriceModel>,
}

#[derive(Debug, serde::Deserialize)]
struct PriceModel {
    #[serde(default)]
    id: String,
    #[serde(default)]
    family: String,
    #[serde(default)]
    modalities: Modalities,
    #[serde(default)]
    cost: Cost,
}

#[derive(Debug, Default, serde::Deserialize)]
struct Modalities {
    #[serde(default)]
    output: Vec<String>,
}

#[derive(Debug, Default, serde::Deserialize)]
struct Cost {
    #[serde(default)]
    input: f64,
    #[serde(default)]
    output: f64,
    #[serde(default)]
    cache_read: f64,
    #[serde(default)]
    cache_write: f64,
}

async fn fetch_price_body(client: Option<&reqwest::Client>) -> Result<Vec<u8>, String> {
    let Some(client) = client else {
        return Err("direct http client unavailable".into());
    };
    let resp = client
        .get(LLM_PRICE_URL)
        .header(
            reqwest::header::USER_AGENT,
            "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36",
        )
        .send()
        .await
        .map_err(|e| e.to_string())?;
    if !resp.status().is_success() {
        return Err(format!("failed to fetch LLM info: {}", resp.status()));
    }
    resp.bytes().await.map(|b| b.to_vec()).map_err(|e| e.to_string())
}

/// Preset price lookup from the generated Go preset table.
pub fn get_preset_price(model_name: &str) -> Option<LLMPrice> {
    preset_price(&model_name.to_ascii_lowercase())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn preset_lookup() {
        let p = get_preset_price("GPT-4o").unwrap();
        assert_eq!(p.input, 2.5);
        assert!(get_preset_price("nonexistent-model-xyz").is_none());
    }

    #[test]
    fn segment_price_matching() {
        let book = PriceBook::new();
        {
            let mut prices = book.prices.write().unwrap();
            prices.insert("gpt-4o".to_string(), LLMPrice { input: 2.5, output: 10.0, cache_read: 1.25, cache_write: 0.0 });
            prices.insert("gpt-4o-mini".to_string(), LLMPrice { input: 0.15, output: 0.6, cache_read: 0.075, cache_write: 0.0 });
        }
        // exact
        assert_eq!(book.get_price("gpt-4o").unwrap().input, 2.5);
        // prefixed/suffixed model names match contiguous segment (longest wins)
        let p = book.get_price("openai/gpt-4o-mini-2024").unwrap();
        assert_eq!(p.input, 0.15);
        let p = book.get_price("gpt-4o-2024-08-06").unwrap();
        assert_eq!(p.input, 2.5);
        assert!(book.get_price("claude-3").is_none());
    }
}
