//! Dubias scoring engine. See UPSTREAM.md and LICENSE.
mod analysis;
mod challenge;
mod codec;
mod data;
mod error;
mod features;
mod numeric;
mod ranker;
mod rerank;

pub use challenge::generate_challenges;
pub use error::Error as DubiasError;
use error::Error;
pub use features::parse_numbers;
pub(crate) use features::{minimum_numbers, NumberCounter};
use serde::{Deserialize, Serialize};
/// One model reply and the number count its challenge asked for.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Output {
    pub text: String,
    pub expected_count: u64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Challenge {
    pub lang: String,
    pub id: String,
    pub expected_count: u64,
    pub prompt: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Decision {
    Scored,
    Partial,
    Unscorable,
    NotModel,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ProbabilityStatus {
    Unavailable,
    ReferenceCalibrated,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct AnalysisResult {
    pub model: String,
    pub display_name: String,
    pub family: String,
    pub family_name: String,
    pub score: f64,
    pub probability: Option<f64>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Calibration {
    pub method: String,
    pub run: String,
    pub tau: f64,
    pub sha256: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Diagnostic {
    pub index: usize,
    pub parsed_numbers: usize,
    pub minimum_numbers: u64,
    pub accepted: bool,
    pub raw_out_of_range_count: usize,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Sequence {
    pub autocorrelation: f64,
    pub small_step_share: f64,
    pub model_like: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ModelVersion {
    pub base_sha256: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Evidence {
    pub insufficient: bool,
    pub label: String,
    pub reason: String,
    /// Always `None`; kept for the shared analysis shape.
    pub threshold: Option<f64>,
    pub method: String,
}

/// The scoring result. Every field is always present, so the shape matches the TS, Go, and Python SDKs.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Analysis {
    pub decision: Decision,
    pub prediction: String,
    pub prediction_name: String,
    pub family_prediction: String,
    pub family_prediction_name: String,
    /// Candidates by ranking score, best first. Empty unless the decision is `Scored` or `Partial`.
    pub results: Vec<AnalysisResult>,
    pub ranking_score: Option<f64>,
    /// Closed-set probability of the top candidate within the reference bank.
    pub probability: Option<f64>,
    pub probability_status: ProbabilityStatus,
    pub probability_scope: Option<String>,
    pub calibration: Option<Calibration>,
    pub used_outputs: usize,
    pub diagnostics: Vec<Diagnostic>,
    pub sequence: Option<Sequence>,
    pub method: String,
    pub model_version: ModelVersion,
    pub evidence: Evidence,
}

pub const REVISION: &str = "9db0f219503bbad738f98d26624992486e47108a";
/// shared/tokenizer-posterior.ts normalizeModel
pub fn normalize_model(model: &str) -> String {
    model
        .trim()
        .rsplit('/')
        .next()
        .unwrap_or_default()
        .split(':')
        .next()
        .unwrap_or_default()
        .to_lowercase()
}

/// Common channel-side model suffixes that do not change the reference model
/// identity (effort tiers, thinking modes, provider build flags, ...).
const VARIANT_TOKENS: &[&str] = &[
    "thinking",
    "reasoning",
    "non",
    "high",
    "low",
    "medium",
    "xhigh",
    "minimal",
    "tiered",
    "fast",
    "ultrafast",
    "highspeed",
    "extra",
    "eco",
    "hc",
    "im",
    "special",
    "token",
    "vision",
    "exp",
    "abliterated",
    "uncensored",
    "expires",
    "on",
    "latest",
    "agent",
    "contributor",
    "disabled",
    "free",
    "beta",
    "alpha",
    "dev",
    "preview",
];

fn model_tokens(model: &str) -> Vec<String> {
    normalize_model(model)
        .split(|c: char| !c.is_ascii_alphanumeric())
        .filter(|token| !token.is_empty())
        .map(str::to_string)
        .collect()
}

fn core_tokens(tokens: &[String]) -> Vec<&str> {
    tokens
        .iter()
        .map(String::as_str)
        .filter(|token| !VARIANT_TOKENS.contains(token))
        .collect()
}

fn is_version_token(token: &str) -> bool {
    let Some(rest) = token.strip_prefix('v') else {
        return false;
    };
    !rest.is_empty() && rest.bytes().all(|b| b.is_ascii_digit())
}

fn is_numeric_token(token: &str) -> bool {
    !token.is_empty() && token.bytes().all(|b| b.is_ascii_digit())
}

fn same_tokens(a: &[&str], b: &[&str]) -> bool {
    a.len() == b.len() && a.iter().zip(b).all(|(left, right)| left == right)
}

/// Query core tokens appear in order inside reference tokens, and every extra
/// reference token is a harmless version/date qualifier (e.g. `v4`, `0902`).
fn candidate_in_reference(query: &[&str], reference: &[&str]) -> Option<usize> {
    let mut query_index = 0usize;
    let mut extras = 0usize;
    let mut in_version = false;
    for token in reference {
        if query_index < query.len() && *token == query[query_index] {
            query_index += 1;
            in_version = false;
            continue;
        }
        if is_version_token(token) {
            extras += 1;
            in_version = true;
            continue;
        }
        if is_numeric_token(token) && (in_version || token.len() >= 3) {
            extras += 1;
            continue;
        }
        return None;
    }
    (query_index == query.len()).then_some(extras)
}

/// Reference core tokens appear in order inside query tokens, and every extra
/// query token is a date/build suffix or a trailing numeric version suffix
/// (e.g. `muse-wonder-1.0` -> `muse-wonder`, `...-expires-on-0910` -> `...`).
fn reference_in_candidate(query: &[&str], reference: &[&str]) -> Option<usize> {
    let mut reference_index = 0usize;
    let mut extras = 0usize;
    for (index, token) in query.iter().enumerate() {
        if reference_index < reference.len() && *token == reference[reference_index] {
            reference_index += 1;
            continue;
        }
        let numeric = is_numeric_token(token);
        let date_like = numeric && token.len() >= 3;
        let trailing_numeric = numeric
            && query[index..]
                .iter()
                .all(|rest| is_numeric_token(rest));
        if date_like || trailing_numeric || is_version_token(token) {
            extras += 1;
            continue;
        }
        return None;
    }
    (reference_index == reference.len()).then_some(extras)
}

/// Approximate model-name matching used both to filter the fingerprint model
/// list and to resolve the claimed model in results. Exact token matches win,
/// then separator/variant-insensitive matches, then bounded prefix/suffix
/// qualifiers such as `v4` or build dates.
type ModelMatch<'a> = (&'a str, &'a str);
type ScoredMatch<'a> = ((u8, usize), ModelMatch<'a>);

pub(crate) fn match_model_approx<'a>(
    models: impl Iterator<Item = (&'a str, &'a str, &'a str)>,
    name: &str,
) -> Option<(&'a str, &'a str)> {
    let query_tokens = model_tokens(name);
    if query_tokens.is_empty() {
        return None;
    }
    let query_core = core_tokens(&query_tokens);
    let mut best: Option<ScoredMatch<'a>> = None;
    for (id, display_name, family) in models {
        for candidate in [id, display_name] {
            let tokens = model_tokens(candidate);
            if tokens.is_empty() {
                continue;
            }
            let score = if tokens == query_tokens {
                Some((0u8, 0usize))
            } else if !query_core.is_empty() {
                let core = core_tokens(&tokens);
                if same_tokens(&core, &query_core) {
                    Some((1u8, 0usize))
                } else if let Some(extras) = candidate_in_reference(&query_core, &core) {
                    Some((2u8, extras))
                } else {
                    reference_in_candidate(&query_core, &core).map(|extras| (3u8, extras))
                }
            } else {
                None
            };
            if let Some(score) = score {
                if best.as_ref().is_none_or(|(current, _)| score < *current) {
                    best = Some((score, (id, family)));
                }
            }
        }
    }
    best.map(|(_, matched)| matched)
}

pub struct Detector {
    data: data::ReferenceData,
}
impl Detector {
    pub fn from_bytes(bundle_json: &[u8], detector_bin: &[u8]) -> Result<Self, DubiasError> {
        Ok(Self {
            data: data::decode_data(
                bundle_json,
                detector_bin,
                "bundle.json",
                "shared_detector.bin",
            )?,
        })
    }
    pub fn built_at(&self) -> &str {
        &self.data.built_at
    }
    pub fn model_count(&self) -> usize {
        self.data.models.len()
    }
    pub fn sample_count(&self) -> usize {
        self.data.sample_count
    }
    pub fn model_ids(&self) -> Vec<String> {
        self.data.models.iter().map(|model| model.id.clone()).collect()
    }
    pub fn match_model(&self, name: &str) -> Option<(&str, &str)> {
        match_model_approx(
            self.data
                .models
                .iter()
                .map(|m| (m.id.as_str(), m.display_name.as_str(), m.family.as_str())),
            name,
        )
    }
    pub fn analyze(&self, outputs: &[Output], strict: bool) -> Analysis {
        analysis::analyze_outputs(outputs, &self.data, strict).unwrap_or_else(|err| {
            let mut missing = analysis::score(&[], &self.data, true).unwrap_or_else(|_| Analysis {
                decision: Decision::Unscorable,
                prediction: String::new(),
                prediction_name: String::new(),
                family_prediction: String::new(),
                family_prediction_name: String::new(),
                results: Vec::new(),
                ranking_score: None,
                probability: None,
                probability_status: ProbabilityStatus::Unavailable,
                probability_scope: None,
                calibration: None,
                used_outputs: 0,
                diagnostics: Vec::new(),
                sequence: None,
                method: "shared-detector-v2".into(),
                model_version: ModelVersion {
                    base_sha256: self.data.base_sha256.clone(),
                },
                evidence: Evidence {
                    insufficient: true,
                    label: String::new(),
                    reason: String::new(),
                    threshold: None,
                    method: String::new(),
                },
            });
            missing.evidence.reason = err.to_string();
            missing
        })
    }
}

#[cfg(test)]
mod conformance;

#[cfg(test)]
mod tests {
    use super::*;

    const REFERENCE: &[&str] = &[
        "claude-haiku-4.5",
        "claude-sonnet-4.6",
        "claude-opus-5",
        "claude-opus-5.5",
        "claude-sonnet-5.5",
        "claude-fable-5",
        "claude-fable-5.1",
        "claude-fable-5.2",
        "gemini-3.1-pro-preview",
        "gemini-3.5-flash",
        "gemini-3.5-flash-lite",
        "gemini-4-argon",
        "grok-4.5",
        "gpt-5.6-sol",
        "gpt-6-astra",
        "gpt-6-sol",
        "gpt-6.2-sol",
        "glm-5.3-flashx",
        "qwen3.8-max-0902",
        "qwen3.8-flash",
        "kimi-k3",
        "kimi-k2.8-preview",
        "hy4",
        "hy4-preview",
        "muse-spark-1.3",
        "muse-wonder",
        "muse-ember-1.1",
        "mimo-v2.5",
        "mimo-v2.6-flash",
        "step-5",
        "step-5-preview",
        "deepseek-v4.1-flash",
        "deepseek-v4-flash",
        "deepseek-v4-pro",
        "deepseek-v4-pro-0813",
        "deepseek-v4-flash-0731",
        "deepseek-v4.1-flash-1017",
        "deepseek-v4.1-flash-1214",
        "minimax-m3.1-flash",
        "minimax-m4",
        "swe-2.1",
    ];

    fn matched(name: &str) -> Option<&'static str> {
        match_model_approx(REFERENCE.iter().map(|id| (*id, *id, "")), name).map(|(id, _)| id)
    }

    #[test]
    fn approximate_model_matching_normalizes_channel_variants() {
        assert_eq!(matched("claude-haiku-4.5"), Some("claude-haiku-4.5"));
        assert_eq!(matched("claude-haiku-4-5"), Some("claude-haiku-4.5"));
        assert_eq!(matched("claude-sonnet-4-6-thinking"), Some("claude-sonnet-4.6"));
        assert_eq!(matched("claude-opus-5-5-high"), Some("claude-opus-5.5"));
        assert_eq!(matched("claude-fable-5-1"), Some("claude-fable-5.1"));
        assert_eq!(matched("gemini-3.1-pro-high"), Some("gemini-3.1-pro-preview"));
        assert_eq!(matched("gemini-3.5-flash-extra-low"), Some("gemini-3.5-flash"));
        assert_eq!(matched("gemini-3.5-flash-lite"), Some("gemini-3.5-flash-lite"));
        assert_eq!(matched("gemini-4-argon-disabled"), Some("gemini-4-argon"));
        assert_eq!(matched("grok-4.5-latest"), Some("grok-4.5"));
        assert_eq!(matched("gpt-6-astra"), Some("gpt-6-astra"));
        assert_eq!(matched("glm-5.3-flashx"), Some("glm-5.3-flashx"));
        assert_eq!(matched("qwen3.8-max"), Some("qwen3.8-max-0902"));
        assert_eq!(matched("muse-spark-1.3-contributor"), Some("muse-spark-1.3"));
        assert_eq!(matched("muse-wonder-1.0"), Some("muse-wonder"));
        assert_eq!(matched("step-5"), Some("step-5"));
        assert_eq!(matched("step-5-preview"), Some("step-5-preview"));
        assert_eq!(matched("deepseek-v4.1-flash-1017-uncensored"), Some("deepseek-v4.1-flash-1017"));
        assert_eq!(matched("deepseek-v4.1-flash-abliterated"), Some("deepseek-v4.1-flash"));
        assert_eq!(matched("deepseek-v4-flash-vision-exp"), Some("deepseek-v4-flash"));
        assert_eq!(matched("deepseek-v4-pro-token"), Some("deepseek-v4-pro"));
        assert_eq!(matched("deepseek-flash"), Some("deepseek-v4-flash"));
        assert_eq!(matched("deepseek-flash-1214"), Some("deepseek-v4.1-flash-1214"));
        assert_eq!(matched("MiniMax-M3.1-Flash"), Some("minimax-m3.1-flash"));
        assert_eq!(matched("minimax-m4"), Some("minimax-m4"));
        assert_eq!(matched("swe-2.1"), Some("swe-2.1"));
    }

    #[test]
    fn approximate_model_matching_rejects_unlisted_models() {
        assert_eq!(matched("gpt-image-2"), None);
        assert_eq!(matched("kling-v4"), None);
        assert_eq!(matched("Auto"), None);
        assert_eq!(matched("gemini-3-flash-preview"), None);
        assert_eq!(matched("MiniMax-M3"), None);
        assert_eq!(matched("gpt-5.6"), None);
        assert_eq!(matched("gpt-6.1-sol"), None);
    }
}
