//! Model pricing: multi-source remote catalogs (models.dev, LiteLLM, OpenRouter),
//! normalized model-name lookup and per-source priority. Mirrors `internal/price/price.go`.

use std::collections::{BTreeMap, HashMap};
use std::sync::RwLock;
use std::time::Duration;

use chrono::{DateTime, FixedOffset, Utc};
use serde::Deserialize;
use serde_json::Value;

use crate::db::models::LLMPrice;

const MODELS_DEV_URL: &str = "https://models.dev/api.json";
const LITELLM_URL: &str =
    "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json";
const OPENROUTER_URL: &str = "https://openrouter.ai/api/v1/models";
const PRICE_REQUEST_TIMEOUT: Duration = Duration::from_secs(60);
const PRICE_USER_AGENT: &str = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36";

const PRICE_SUFFIXES: &[&str] = &[
    "-non-reasoning",
    "-preview",
    "-latest",
    "-thinking",
    "-reasoning",
    "-high",
    "-medium",
    "-low",
    "-minimal",
    "-xhigh",
    "-tiered",
    "-fast",
    "-ultrafast",
    "-highspeed",
    "-eco",
    "-im",
    "-abliterated",
    "-uncensored",
    "-free",
    "-beta",
    "-experimental",
    "-exp",
    "-dev",
    "-alpha",
];

#[derive(Debug, Default, Clone)]
struct PriceTiers {
    official: HashMap<String, LLMPrice>,
    litellm: HashMap<String, LLMPrice>,
    openrouter: HashMap<String, LLMPrice>,
}

pub struct PriceBook {
    tiers: RwLock<PriceTiers>,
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
            tiers: RwLock::new(PriceTiers::default()),
            last_update: RwLock::new(None),
        }
    }

    pub fn last_update_time(&self) -> Option<DateTime<FixedOffset>> {
        self.last_update.read().ok().and_then(|g| *g)
    }

    /// Look up a calibrated price by source priority (official > LiteLLM > OpenRouter),
    /// normalizing provider prefixes, date/quality suffixes, display-name aliases and
    /// contiguous model-id segments. Higher-priority normalized matches win over
    /// lower-priority exact matches.
    pub fn get_price(&self, model_name: &str) -> Option<LLMPrice> {
        let name = model_name.trim();
        if name.is_empty() {
            return None;
        }
        let tiers = self.tiers.read().ok()?;
        for prices in [&tiers.official, &tiers.litellm, &tiers.openrouter] {
            if let Some(price) = lookup_price_tier(prices, name) {
                return Some(price);
            }
        }
        None
    }

    /// Fetch models.dev, LiteLLM and OpenRouter concurrently and refresh the in-memory
    /// price tiers. A failed source keeps its previous tier; all sources failing is an error.
    pub async fn update_from_remote(
        &self,
        rhttp: &crate::rhttp::ClientPool,
        system_proxy_url: &str,
    ) -> Result<(), String> {
        let (models_dev, litellm, openrouter) = tokio::join!(
            fetch_source(rhttp, system_proxy_url, MODELS_DEV_URL),
            fetch_source(rhttp, system_proxy_url, LITELLM_URL),
            fetch_source(rhttp, system_proxy_url, OPENROUTER_URL),
        );
        let mut errors: Vec<String> = Vec::new();
        let mut new_official = None;
        let mut new_litellm = None;
        let mut new_openrouter = None;

        match models_dev {
            Ok(body) => match parse_models_dev(&body) {
                Ok(prices) if !prices.is_empty() => new_official = Some(prices),
                Ok(_) => errors.push("models.dev: no models parsed".into()),
                Err(e) => errors.push(format!("models.dev: {e}")),
            },
            Err(e) => errors.push(format!("models.dev: {e}")),
        }
        match litellm {
            Ok(body) => match parse_litellm(&body) {
                Ok(prices) if !prices.is_empty() => new_litellm = Some(prices),
                Ok(_) => errors.push("litellm: no models parsed".into()),
                Err(e) => errors.push(format!("litellm: {e}")),
            },
            Err(e) => errors.push(format!("litellm: {e}")),
        }
        match openrouter {
            Ok(body) => match parse_openrouter(&body) {
                Ok(prices) if !prices.is_empty() => new_openrouter = Some(prices),
                Ok(_) => errors.push("openrouter: no models parsed".into()),
                Err(e) => errors.push(format!("openrouter: {e}")),
            },
            Err(e) => errors.push(format!("openrouter: {e}")),
        }

        if new_official.is_none() && new_litellm.is_none() && new_openrouter.is_none() {
            return Err(format!("failed to update LLM price: {}", errors.join("; ")));
        }
        for error in &errors {
            tracing::warn!("failed to fetch price source {error}");
        }

        {
            let mut tiers = self.tiers.write().map_err(|e| e.to_string())?;
            if let Some(prices) = new_official {
                tiers.official = prices;
            }
            if let Some(prices) = new_litellm {
                tiers.litellm = prices;
            }
            if let Some(prices) = new_openrouter {
                tiers.openrouter = prices;
            }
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
    const GOOGLE: &[&str] = &["gemini", "gemma", "lyria", "veo", "imagen", "nano-banana"];
    const DEEPSEEK: &[&str] = &["deepseek"];
    const XAI: &[&str] = &["grok"];
    const ALIBABA: &[&str] = &["qwen", "qvq", "wan"];
    const ZHIPUAI: &[&str] = &["glm", "cogview", "cogvideo"];
    const MINIMAX: &[&str] = &["minimax", "hailuo"];
    const MOONSHOTAI: &[&str] = &["kimi", "moonshot"];
    const XIAOMI: &[&str] = &["mimo"];
    const STEPFUN: &[&str] = &["step"];
    const COHERE: &[&str] = &["command", "aya", "north"];
    const PERPLEXITY: &[&str] = &["sonar"];
    const MISTRAL: &[&str] = &[
        "mistral", "ministral", "voxtral", "magistral", "devstral", "codestral", "pixtral",
    ];
    const META: &[&str] = &["llama", "muse"];
    const NVIDIA: &[&str] = &["nemotron"];
    const SENSENOVA: &[&str] = &["sensenova", "sensechat", "sensevideo"];
    const LONGCAT: &[&str] = &["longcat"];
    const INCEPTION: &[&str] = &["mercury"];
    const VOLCENGINE: &[&str] = &["seed", "doubao", "skylark"];
    const TENCENT: &[&str] = &["hy", "hunyuan"];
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
        "xiaomi" => Some(XIAOMI),
        "stepfun" => Some(STEPFUN),
        "cohere" => Some(COHERE),
        "perplexity" => Some(PERPLEXITY),
        "mistral" => Some(MISTRAL),
        "meta" => Some(META),
        "nvidia" => Some(NVIDIA),
        "sensenova" => Some(SENSENOVA),
        "longcat" => Some(LONGCAT),
        "inception" => Some(INCEPTION),
        "volcengine" => Some(VOLCENGINE),
        "tencent-tokenhub" => Some(TENCENT),
        _ => None,
    }
}

#[derive(Debug, Deserialize)]
struct ProviderEntry {
    #[serde(default)]
    models: BTreeMap<String, PriceModel>,
}

#[derive(Debug, Deserialize)]
struct PriceModel {
    #[serde(default)]
    id: String,
    #[serde(default)]
    name: String,
    #[serde(default)]
    family: String,
    #[serde(default)]
    modalities: Modalities,
    #[serde(default)]
    cost: Cost,
}

#[derive(Debug, Default, Deserialize)]
struct Modalities {
    #[serde(default)]
    output: Vec<String>,
}

#[derive(Debug, Default, Deserialize)]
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

fn parse_models_dev(body: &[u8]) -> Result<HashMap<String, LLMPrice>, String> {
    let raw: BTreeMap<String, ProviderEntry> =
        serde_json::from_slice(body).map_err(|e| format!("parse models.dev: {e}"))?;
    let mut canonical: HashMap<String, LLMPrice> = HashMap::new();
    let mut aliases: Vec<(String, LLMPrice)> = Vec::new();
    for (provider, entry) in &raw {
        let Some(families) = developer_families(provider) else {
            continue;
        };
        for model in entry.models.values() {
            let model_id = model.id.trim().to_ascii_lowercase();
            let family = model.family.trim().to_ascii_lowercase();
            if model_id.is_empty() || !families.iter().any(|prefix| family.starts_with(prefix)) {
                continue;
            }
            if model_id.contains("embed") || family.contains("embed") {
                continue;
            }
            if !model
                .modalities
                .output
                .iter()
                .any(|output| output.eq_ignore_ascii_case("text"))
            {
                continue;
            }
            let price = LLMPrice {
                input: model.cost.input,
                output: model.cost.output,
                cache_read: model.cost.cache_read,
                cache_write: model.cost.cache_write,
            };
            if !valid_price(&price) {
                continue;
            }
            let Some(key) = normalize_price_key(&model_id) else {
                continue;
            };
            canonical.entry(key).or_insert_with(|| price.clone());
            if !model.name.trim().is_empty() {
                aliases.push((model.name.clone(), price));
            }
        }
    }
    let mut result = canonical.clone();
    for (key, price) in &canonical {
        insert_alias_candidates(&mut result, key, price);
    }
    for (name, price) in &aliases {
        insert_display_aliases(&mut result, name, price);
    }
    Ok(result)
}

#[derive(Debug, Deserialize)]
struct OpenRouterResponse {
    #[serde(default)]
    data: Vec<OpenRouterModel>,
}

#[derive(Debug, Default, Deserialize)]
struct OpenRouterModel {
    #[serde(default)]
    id: String,
    #[serde(default)]
    name: String,
    #[serde(default)]
    pricing: HashMap<String, Value>,
    #[serde(default)]
    architecture: OpenRouterArchitecture,
}

#[derive(Debug, Default, Deserialize)]
struct OpenRouterArchitecture {
    #[serde(default)]
    output_modalities: Vec<String>,
    #[serde(default)]
    modality: String,
}

fn parse_openrouter(body: &[u8]) -> Result<HashMap<String, LLMPrice>, String> {
    let raw: OpenRouterResponse =
        serde_json::from_slice(body).map_err(|e| format!("parse openrouter: {e}"))?;
    let mut entries: Vec<(String, String, LLMPrice)> = Vec::new();
    for item in raw.data {
        let id = item.id.trim();
        if id.is_empty() || id.starts_with('~') || id.contains(':') {
            continue;
        }
        if !item.architecture.output_modalities.is_empty()
            && !item
                .architecture
                .output_modalities
                .iter()
                .any(|output| output.eq_ignore_ascii_case("text"))
        {
            continue;
        }
        if item.architecture.output_modalities.is_empty()
            && !item.architecture.modality.is_empty()
            && !item
                .architecture
                .modality
                .to_ascii_lowercase()
                .contains("text")
        {
            continue;
        }
        if !item.pricing.contains_key("prompt") && !item.pricing.contains_key("completion") {
            continue;
        }
        let parse_field = |key: &str| -> Result<f64, ()> {
            match item.pricing.get(key) {
                None | Some(Value::Null) => Ok(0.0),
                Some(value) => json_price(value).ok_or(()),
            }
        };
        let Ok(prompt) = parse_field("prompt") else {
            continue;
        };
        let Ok(completion) = parse_field("completion") else {
            continue;
        };
        let Ok(cache_read) = parse_field("input_cache_read") else {
            continue;
        };
        let Ok(cache_write) = parse_field("input_cache_write") else {
            continue;
        };
        let price = LLMPrice {
            input: prompt * 1_000_000.0,
            output: completion * 1_000_000.0,
            cache_read: cache_read * 1_000_000.0,
            cache_write: cache_write * 1_000_000.0,
        };
        if !valid_price(&price) {
            continue;
        }
        let Some(key) = normalize_price_key(id) else {
            continue;
        };
        entries.push((key, item.name, price));
    }
    let mut result = HashMap::new();
    for (key, _, price) in &entries {
        result.entry(key.clone()).or_insert_with(|| price.clone());
    }
    for (key, _, price) in &entries {
        insert_alias_candidates(&mut result, key, price);
    }
    for (_, name, price) in &entries {
        insert_display_aliases(&mut result, name, price);
    }
    Ok(result)
}

fn parse_litellm(body: &[u8]) -> Result<HashMap<String, LLMPrice>, String> {
    let raw: BTreeMap<String, Value> =
        serde_json::from_slice(body).map_err(|e| format!("parse litellm: {e}"))?;
    let mut keys: Vec<&String> = raw.keys().filter(|key| key.as_str() != "sample_spec").collect();
    keys.sort_by(|left, right| {
        let left_prefixed = left.contains('/');
        let right_prefixed = right.contains('/');
        left_prefixed.cmp(&right_prefixed).then_with(|| left.cmp(right))
    });
    let mut entries: Vec<(String, LLMPrice)> = Vec::new();
    for raw_key in keys {
        let Some(object) = raw[raw_key.as_str()].as_object() else {
            continue;
        };
        let mode = object
            .get("mode")
            .and_then(|value| value.as_str())
            .unwrap_or("")
            .trim()
            .to_ascii_lowercase();
        if !mode.is_empty()
            && !matches!(mode.as_str(), "chat" | "responses" | "completion" | "text")
        {
            continue;
        }
        let field = |key: &str| -> Result<Option<f64>, ()> {
            match object.get(key) {
                None | Some(Value::Null) => Ok(None),
                Some(value) => json_price(value).map(Some).ok_or(()),
            }
        };
        let Ok(input) = field("input_cost_per_token") else {
            continue;
        };
        let Ok(output) = field("output_cost_per_token") else {
            continue;
        };
        let Ok(cache_read) = field("cache_read_input_token_cost") else {
            continue;
        };
        let Ok(cache_write) = field("cache_creation_input_token_cost") else {
            continue;
        };
        if input.is_none() && output.is_none() {
            continue;
        }
        let price = LLMPrice {
            input: input.unwrap_or(0.0) * 1_000_000.0,
            output: output.unwrap_or(0.0) * 1_000_000.0,
            cache_read: cache_read.unwrap_or(0.0) * 1_000_000.0,
            cache_write: cache_write.unwrap_or(0.0) * 1_000_000.0,
        };
        if !valid_price(&price) {
            continue;
        }
        let Some(key) = normalize_price_key(raw_key) else {
            continue;
        };
        entries.push((key, price));
    }
    let mut result = HashMap::new();
    for (key, price) in &entries {
        result.entry(key.clone()).or_insert_with(|| price.clone());
    }
    for (key, price) in &entries {
        insert_alias_candidates(&mut result, key, price);
    }
    Ok(result)
}

fn json_price(value: &Value) -> Option<f64> {
    let number = if let Some(number) = value.as_f64() {
        number
    } else if let Some(text) = value.as_str() {
        text.trim().parse::<f64>().ok()?
    } else {
        return None;
    };
    if number.is_finite() && number >= 0.0 {
        Some(number)
    } else {
        None
    }
}

fn normalize_price_key(raw: &str) -> Option<String> {
    let mut value = raw.trim().to_ascii_lowercase();
    value = value.trim_start_matches('~').to_string();
    if let Some(index) = value.rfind('/') {
        value = value[index + 1..].to_string();
    }
    if let Some(index) = value.find(':') {
        value.truncate(index);
    }
    let normalized = normalize_separators(&value);
    if normalized.is_empty() {
        None
    } else {
        Some(normalized)
    }
}

fn normalize_display_name(raw: &str) -> Option<String> {
    let mut value = raw.trim().to_ascii_lowercase();
    value = value.trim_start_matches('~').to_string();
    if let Some(index) = value.find(':') {
        let rest = value[index + 1..].trim();
        if !rest.is_empty() {
            value = rest.to_string();
        }
    }
    let normalized = normalize_separators(&value);
    if normalized.is_empty() {
        None
    } else {
        Some(normalized)
    }
}

fn normalize_separators(value: &str) -> String {
    let mut result = String::with_capacity(value.len());
    let mut last_dash = false;
    for ch in value.chars() {
        if matches!(ch, '_' | ' ' | '\t' | '\n' | '\r' | '/' | ':' | '-') {
            if !result.is_empty() && !last_dash {
                result.push('-');
                last_dash = true;
            }
        } else {
            result.push(ch);
            last_dash = false;
        }
    }
    result.trim_matches('-').to_string()
}

fn price_key_candidates(key: &str) -> Vec<String> {
    let mut candidates = Vec::new();
    let mut push = |value: String| {
        if value.is_empty() || candidates.contains(&value) {
            return;
        }
        let dash = value.replace('.', "-");
        candidates.push(value);
        if dash != candidates.last().cloned().unwrap_or_default() && !candidates.contains(&dash) {
            candidates.push(dash);
        }
    };
    push(key.to_string());
    let mut current = key.to_string();
    loop {
        let next = strip_one_price_suffix(&current);
        if next.is_empty() || next == current {
            break;
        }
        push(next.clone());
        current = next;
    }
    candidates
}

fn strip_one_price_suffix(key: &str) -> String {
    let value = key.trim_end_matches('-');
    if value.is_empty() {
        return String::new();
    }
    let lower = value.to_ascii_lowercase();
    for suffix in PRICE_SUFFIXES {
        if lower.ends_with(suffix) && value.len() > suffix.len() {
            return value[..value.len() - suffix.len()].trim_end_matches('-').to_string();
        }
    }
    let parts: Vec<&str> = value.split('-').collect();
    if parts.len() < 2 {
        return value.to_string();
    }
    if parts.len() >= 4 {
        let year = parts[parts.len() - 3];
        let month = parts[parts.len() - 2];
        let day = parts[parts.len() - 1];
        if year.len() == 4
            && (year.starts_with("19") || year.starts_with("20"))
            && is_digits(year)
            && is_digits(month)
            && is_digits(day)
            && month.len() <= 2
            && day.len() <= 2
        {
            return parts[..parts.len() - 3].join("-");
        }
    }
    let last = parts[parts.len() - 1];
    if is_digits(last) && (4..=8).contains(&last.len()) {
        return parts[..parts.len() - 1].join("-");
    }
    value.to_string()
}

fn is_digits(value: &str) -> bool {
    !value.is_empty() && value.chars().all(|ch| ch.is_ascii_digit())
}

fn valid_price(price: &LLMPrice) -> bool {
    [price.input, price.output, price.cache_read, price.cache_write]
        .iter()
        .all(|value| value.is_finite() && *value >= 0.0)
}

fn insert_alias_candidates(prices: &mut HashMap<String, LLMPrice>, key: &str, price: &LLMPrice) {
    for candidate in price_key_candidates(key) {
        prices.entry(candidate).or_insert_with(|| price.clone());
    }
}

fn insert_display_aliases(prices: &mut HashMap<String, LLMPrice>, display_name: &str, price: &LLMPrice) {
    let Some(normalized) = normalize_display_name(display_name) else {
        return;
    };
    insert_alias_candidates(prices, &normalized, price);
}

fn lookup_price_tier(prices: &HashMap<String, LLMPrice>, raw_name: &str) -> Option<LLMPrice> {
    if prices.is_empty() {
        return None;
    }
    let key = normalize_price_key(raw_name)?;
    let candidates = price_key_candidates(&key);
    for candidate in &candidates {
        if let Some(price) = prices.get(candidate) {
            return Some(price.clone());
        }
    }
    for candidate in &candidates {
        if let Some(price) = segment_price_match(prices, candidate) {
            return Some(price);
        }
    }
    None
}

fn segment_price_match(prices: &HashMap<String, LLMPrice>, name: &str) -> Option<LLMPrice> {
    let segments: Vec<&str> = name
        .split(|ch: char| !(ch.is_ascii_lowercase() || ch.is_ascii_digit() || ch == '.'))
        .filter(|segment| !segment.is_empty())
        .collect();
    if segments.is_empty() {
        return None;
    }
    let mut matched_id = String::new();
    let mut matched_count = 0usize;
    let mut ambiguous = false;
    for (model_id, price) in prices {
        let id_segments: Vec<&str> = model_id.split('-').collect();
        if id_segments.is_empty() || id_segments.len() > segments.len() {
            continue;
        }
        let mut found = false;
        for start in 0..=(segments.len() - id_segments.len()) {
            if id_segments
                .iter()
                .enumerate()
                .all(|(index, segment)| segments[start + index] == *segment)
            {
                found = true;
                if id_segments.len() > matched_count {
                    matched_id = model_id.clone();
                    matched_count = id_segments.len();
                    ambiguous = false;
                } else if id_segments.len() == matched_count {
                    if let Some(previous) = prices.get(&matched_id) {
                        if previous != price {
                            ambiguous = true;
                        }
                    }
                }
                break;
            }
        }
        if !found {
            continue;
        }
    }
    if matched_count == 0 || ambiguous {
        return None;
    }
    prices.get(&matched_id).cloned()
}

async fn fetch_source(
    rhttp: &crate::rhttp::ClientPool,
    system_proxy_url: &str,
    url: &str,
) -> Result<Vec<u8>, String> {
    let direct = rhttp.direct().ok();
    match fetch_url_body(direct.as_ref(), url).await {
        Ok(body) => Ok(body),
        Err(error) => {
            tracing::warn!("direct price request failed for {url}, trying proxy: {error}");
            let proxy = rhttp
                .system(system_proxy_url)
                .map_err(|e| e.to_string())?;
            fetch_url_body(Some(&proxy), url).await
        }
    }
}

async fn fetch_url_body(client: Option<&reqwest::Client>, url: &str) -> Result<Vec<u8>, String> {
    let Some(client) = client else {
        return Err("direct http client unavailable".into());
    };
    let request = async {
        let response = client
            .get(url)
            .header(reqwest::header::USER_AGENT, PRICE_USER_AGENT)
            .send()
            .await
            .map_err(|e| e.to_string())?;
        if !response.status().is_success() {
            return Err(format!("failed to fetch {url}: {}", response.status()));
        }
        let bytes = response.bytes().await.map_err(|e| e.to_string())?;
        Ok::<Vec<u8>, String>(bytes.to_vec())
    };
    match tokio::time::timeout(PRICE_REQUEST_TIMEOUT, request).await {
        Ok(result) => result,
        Err(_) => Err(format!("price request timed out: {url}")),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn book_with_tiers(tiers: PriceTiers) -> PriceBook {
        let book = PriceBook::new();
        *book.tiers.write().unwrap() = tiers;
        book
    }

    #[test]
    fn official_price_normalizes_deepseek_suffixes() {
        let body = br#"{
            "deepseek": {"models": {
                "deepseek-flash": {
                    "id": "deepseek-flash",
                    "name": "DeepSeek V4.1 Flash 1214",
                    "family": "deepseek-flash",
                    "modalities": {"output": ["text"]},
                    "cost": {"input": 0.15, "output": 0.6, "cache_read": 0.003}
                }
            }}
        }"#;
        let official = parse_models_dev(body).unwrap();
        let mut tiers = PriceTiers::default();
        tiers.official = official;
        let book = book_with_tiers(tiers);
        for name in [
            "deepseek-flash",
            "deepseek-flash-1017",
            "deepseek-flash-1214",
            "deepseek-v4.1-flash-1214",
            "deepseek-v4.1-flash-1017",
            "deepseek-flash-1214-uncensored",
        ] {
            let price = book.get_price(name).unwrap_or_else(|| panic!("missing price for {name}"));
            assert_eq!(price.input, 0.15, "{name}");
            assert_eq!(price.output, 0.6, "{name}");
            assert_eq!(price.cache_read, 0.003, "{name}");
        }
    }

    #[test]
    fn source_priority_and_fallbacks() {
        let mut tiers = PriceTiers::default();
        tiers.official.insert(
            "deepseek-flash".into(),
            LLMPrice { input: 0.15, output: 0.6, cache_read: 0.003, cache_write: 0.0 },
        );
        tiers.official.insert(
            "deepseek-v4.1-flash".into(),
            LLMPrice { input: 0.15, output: 0.6, cache_read: 0.003, cache_write: 0.0 },
        );
        tiers.openrouter.insert(
            "deepseek-v4.1-flash-1017".into(),
            LLMPrice { input: 0.098, output: 0.294, cache_read: 0.00294, cache_write: 0.0 },
        );
        tiers.openrouter.insert(
            "some-openrouter-only-model".into(),
            LLMPrice { input: 1.0, output: 2.0, cache_read: 0.1, cache_write: 0.0 },
        );
        let book = book_with_tiers(tiers);
        // Official normalized/alias match wins over a lower-priority exact match.
        assert_eq!(book.get_price("deepseek-v4.1-flash-1017").unwrap().input, 0.15);
        assert_eq!(book.get_price("deepseek-flash-1214").unwrap().input, 0.15);
        // Missing official models fall back to lower-priority catalogs.
        assert_eq!(book.get_price("some-openrouter-only-model").unwrap().input, 1.0);
        assert!(book.get_price("nonexistent-model-xyz").is_none());
    }

    #[test]
    fn parses_litellm_and_openrouter() {
        let litellm = br#"{
            "sample_spec": {"mode": "chat"},
            "deepseek-flash": {
                "mode": "chat",
                "input_cost_per_token": 0.0000003,
                "output_cost_per_token": 0.0000012,
                "cache_read_input_token_cost": 0.000000006
            },
            "deepseek/deepseek-flash": {
                "mode": "chat",
                "input_cost_per_token": 0.0000009,
                "output_cost_per_token": 0.000009
            },
            "embed-model": {"mode": "embedding", "input_cost_per_token": 0.0000001}
        }"#;
        let prices = parse_litellm(litellm).unwrap();
        let price = prices.get("deepseek-flash").unwrap();
        assert!((price.input - 0.3).abs() < 1e-9);
        assert!((price.output - 1.2).abs() < 1e-9);
        assert!((price.cache_read - 0.006).abs() < 1e-9);
        assert!(!prices.contains_key("embed-model"));

        let openrouter = br#"{"data": [
            {"id": "deepseek/deepseek-v4.1-flash-1017", "name": "DeepSeek: DeepSeek V4.1 Flash 1017",
             "pricing": {"prompt": "0.000000098", "completion": "0.000000294", "input_cache_read": "0.00000000294"},
             "architecture": {"output_modalities": ["text"]}},
            {"id": "deepseek/deepseek-v4.1-flash-1017:batch", "name": "batch",
             "pricing": {"prompt": "0.000000035", "completion": "0.000000149"}},
            {"id": "black-forest-labs/flux", "name": "Flux",
             "pricing": {"prompt": "0.000001", "completion": "0.000001"},
             "architecture": {"output_modalities": ["image"]}}
        ]}"#;
        let prices = parse_openrouter(openrouter).unwrap();
        let price = prices.get("deepseek-v4.1-flash-1017").unwrap();
        assert!((price.input - 0.098).abs() < 1e-9);
        assert!((price.output - 0.294).abs() < 1e-9);
        assert!((price.cache_read - 0.00294).abs() < 1e-9);
        assert!(!prices.contains_key("deepseek-v4.1-flash-1017-batch"));
        assert!(!prices.contains_key("flux"));
    }

    #[test]
    fn segment_price_matching() {
        let mut prices = HashMap::new();
        prices.insert("gpt-4o".to_string(), LLMPrice { input: 2.5, output: 10.0, cache_read: 1.25, cache_write: 0.0 });
        prices.insert("gpt-4o-mini".to_string(), LLMPrice { input: 0.15, output: 0.6, cache_read: 0.075, cache_write: 0.0 });
        let book = book_with_tiers(PriceTiers { official: prices, ..Default::default() });
        assert_eq!(book.get_price("gpt-4o").unwrap().input, 2.5);
        let p = book.get_price("openai/gpt-4o-mini-2024").unwrap();
        assert_eq!(p.input, 0.15);
        let p = book.get_price("gpt-4o-2024-08-06").unwrap();
        assert_eq!(p.input, 2.5);
        assert!(book.get_price("claude-3").is_none());
    }
}
