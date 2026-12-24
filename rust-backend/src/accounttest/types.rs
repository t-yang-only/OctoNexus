use serde::{Deserialize, Serialize};

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct FingerprintStatus {
    pub ready: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detector_sha256: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub built_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model_count: Option<usize>,
    /// Reference bank model ids, used by the setup form to hide channel models
    /// that cannot be fingerprinted (approximate matching is applied client-side
    /// with the same rules as the detector).
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub reference_models: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sample_count: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_checked_at: Option<i64>,
    pub stale: bool,
    pub source_url: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct AccountTarget {
    pub channel_id: i32,
    pub channel_name: String,
    pub key_name: String,
    pub model: String,
    pub protocols: u8,
    pub available: bool,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct TargetList {
    pub accounts: Vec<AccountTarget>,
    pub models: Vec<String>,
}

#[derive(Clone, Debug, Default, Deserialize)]
pub struct FingerprintRunRequest {
    #[serde(default)]
    pub batch_id: String,
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub key_name: String,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub protocol: u8,
    #[serde(default)]
    pub effort: String,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct FingerprintCandidate {
    pub model_id: String,
    pub name: String,
    pub family: String,
    pub score: f64,
    pub probability: Option<f64>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct FingerprintSample {
    pub index: usize,
    pub status: String,
    pub expected_count: usize,
    pub accepted_count: usize,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lang: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prompt: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub raw_reply: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response_model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub response_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ttft_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tokens_per_second: Option<f64>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub speed_estimated: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct FingerprintResult {
    pub id: String,
    pub batch_id: String,
    pub channel_id: i32,
    #[serde(default)]
    pub channel_name: String,
    pub key_name: String,
    pub model: String,
    pub protocol: u8,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub effort: Option<String>,
    pub status: String,
    pub started_at: String,
    pub finished_at: String,
    pub duration_ms: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub decision: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub match_verdict: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prediction_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prediction_name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub family_prediction: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub family_prediction_name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub probability: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub probability_status: Option<String>,
    #[serde(default)]
    pub candidates: Vec<FingerprintCandidate>,
    #[serde(default)]
    pub response_models: Vec<String>,
    #[serde(default)]
    pub used_outputs: usize,
    #[serde(default)]
    pub samples: Vec<FingerprintSample>,
    #[serde(default)]
    pub warnings: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub median_ttft_ms: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub median_tokens_per_second: Option<f64>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub speed_estimated: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detector_built_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub detector_model_count: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sequence_autocorrelation: Option<f64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sequence_small_step_share: Option<f64>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct HistoryBatch {
    pub id: String,
    #[serde(default)]
    pub created_at: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub effort: Option<String>,
    #[serde(default)]
    pub items: Vec<FingerprintResult>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct HistoryResponse {
    #[serde(default)]
    pub batches: Vec<HistoryBatch>,
}
