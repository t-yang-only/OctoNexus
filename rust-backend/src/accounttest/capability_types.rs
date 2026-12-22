use serde::{Deserialize, Serialize};
use serde_json::Value;

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityJSONField {
    pub name: String,
    pub value: Value,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityRule {
    pub kind: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub count: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub answer: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub answers: Vec<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub fields: Vec<CapabilityJSONField>,
}

fn is_zero(value: &i64) -> bool {
    *value == 0
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityCatalogCase {
    pub id: String,
    pub suite: String,
    #[serde(default)]
    pub label_key: String,
    #[serde(default)]
    pub label_number: Option<i64>,
    #[serde(default)]
    pub source_id: String,
    #[serde(default)]
    pub source_url: String,
    #[serde(default)]
    pub source_revision: String,
    #[serde(default)]
    pub release: String,
    #[serde(default)]
    pub grader_version: String,
    #[serde(default)]
    pub prompt: String,
    #[serde(default)]
    pub rules: Vec<CapabilityRule>,
    #[serde(default)]
    pub reference: Option<String>,
    #[serde(default)]
    pub selectable: bool,
    #[serde(default)]
    pub legacy: bool,
    #[serde(default)]
    pub grader: String,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub custom: bool,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityCatalog {
    pub schema: String,
    #[serde(default)]
    pub upstream: Value,
    pub delivery_instructions: String,
    pub cases: Vec<CapabilityCatalogCase>,
    #[serde(default)]
    pub default_case_ids: Vec<String>,
    #[serde(default)]
    pub full_case_ids: Vec<String>,
    #[serde(default)]
    pub manual_case_ids: Vec<String>,
    #[serde(default)]
    pub notices: Value,
}

#[derive(Clone, Debug, Default, Deserialize)]
pub struct CapabilityRunRequest {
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
    #[serde(default)]
    pub case_ids: Vec<String>,
    #[serde(default)]
    pub custom_prompt: String,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityScoreCheck {
    pub kind: String,
    pub passed: bool,
    pub dimension: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub field: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub count: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub expected: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub actual: Option<String>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityScore {
    pub version: String,
    pub format: Option<String>,
    pub answer: Option<String>,
    pub status: String,
    pub passed: i64,
    pub total: i64,
    pub checks: Vec<CapabilityScoreCheck>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CapabilityUsage {
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub total_tokens: i64,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct CapabilityCaseResult {
    pub case_id: String,
    pub suite: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub label_key: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub prompt: String,
    pub graded: bool,
    pub status: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub score: Option<CapabilityScore>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub reply: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub response_model: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub response_id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub usage: Option<CapabilityUsage>,
    #[serde(default)]
    pub duration_ms: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct CapabilityCategory {
    pub suite: String,
    pub total_cases: i64,
    pub completed_cases: i64,
    pub failed_cases: i64,
    pub manual_cases: i64,
    pub graded_cases: i64,
    pub passed_cases: i64,
    pub partial_cases: i64,
    pub failed_score_cases: i64,
    pub invalid_cases: i64,
    pub too_long_cases: i64,
    pub passed_checks: i64,
    pub total_checks: i64,
    pub format_passed: i64,
    pub format_total: i64,
    pub answer_passed: i64,
    pub answer_total: i64,
    pub score: Option<f64>,
    pub verdict: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct CapabilityAggregate {
    pub total_cases: i64,
    pub completed_cases: i64,
    pub failed_cases: i64,
    pub graded_cases: i64,
    pub manual_cases: i64,
    pub passed_cases: i64,
    pub partial_cases: i64,
    pub failed_score_cases: i64,
    pub invalid_cases: i64,
    pub too_long_cases: i64,
    pub passed_checks: i64,
    pub total_checks: i64,
    pub format_passed: i64,
    pub format_total: i64,
    pub answer_passed: i64,
    pub answer_total: i64,
    pub score: Option<f64>,
    pub verdict: String,
    #[serde(default)]
    pub categories: Vec<CapabilityCategory>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct CapabilityResult {
    pub id: String,
    pub batch_id: String,
    pub channel_id: i32,
    pub channel_name: String,
    pub key_name: String,
    pub model: String,
    pub protocol: u8,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub effort: String,
    #[serde(default)]
    pub case_ids: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub custom_prompt: String,
    pub status: String,
    pub started_at: String,
    pub finished_at: String,
    pub duration_ms: i64,
    pub aggregate: CapabilityAggregate,
    #[serde(default)]
    pub cases: Vec<CapabilityCaseResult>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct CapabilityHistoryBatch {
    pub id: String,
    pub created_at: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub effort: String,
    #[serde(default)]
    pub case_ids: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub custom_prompt: String,
    #[serde(default)]
    pub items: Vec<CapabilityResult>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct CapabilityHistoryResponse {
    #[serde(default)]
    pub batches: Vec<CapabilityHistoryBatch>,
}
