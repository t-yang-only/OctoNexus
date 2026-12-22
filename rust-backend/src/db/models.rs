//! Row models with serde JSON shapes matching the Go `internal/model` structs.
//!
//! SQLite stores booleans as numeric 0/1, JSON columns as TEXT and timestamps as
//! Go-style strings (`2026-12-22 02:52:56.026756249+08:00`), so row decoding uses
//! manual `FromRow` implementations with defensive parsers.

use chrono::{DateTime, FixedOffset, Utc};
use serde::{Deserialize, Serialize};
use sqlx::sqlite::SqliteRow;
use sqlx::Row;

/// Parse a timestamp stored by Go's sqlite driver (or RFC3339, or plain).
pub fn parse_db_time(raw: &str) -> Option<DateTime<FixedOffset>> {
    let s = raw.trim();
    if s.is_empty() {
        return None;
    }
    if let Ok(dt) = DateTime::parse_from_rfc3339(s) {
        return Some(dt);
    }
    // Go glebarez/sqlite layout: "2006-01-02 15:04:05.999999999-07:00"
    if let Ok(dt) = DateTime::parse_from_str(s, "%Y-%m-%d %H:%M:%S%.f%:z") {
        return Some(dt);
    }
    if let Ok(dt) = DateTime::parse_from_str(s, "%Y-%m-%d %H:%M:%S%:z") {
        return Some(dt);
    }
    if let Ok(naive) = chrono::NaiveDateTime::parse_from_str(s, "%Y-%m-%d %H:%M:%S%.f") {
        return Some(naive.and_local_timezone(chrono::Local).single()?.fixed_offset());
    }
    if let Ok(naive) = chrono::NaiveDateTime::parse_from_str(s, "%Y-%m-%d %H:%M:%S") {
        return Some(naive.and_local_timezone(chrono::Local).single()?.fixed_offset());
    }
    if let Ok(date) = chrono::NaiveDate::parse_from_str(s, "%Y-%m-%d") {
        return date
            .and_hms_opt(0, 0, 0)?
            .and_local_timezone(chrono::Local)
            .single()
            .map(|d| d.fixed_offset());
    }
    None
}

/// Format a timestamp like Go's sqlite driver: local time with offset.
pub fn format_db_time(dt: DateTime<FixedOffset>) -> String {
    dt.with_timezone(&chrono::Local)
        .format("%Y-%m-%d %H:%M:%S%.9f%:z")
        .to_string()
}

pub fn format_db_time_now() -> String {
    format_db_time(Utc::now().fixed_offset())
}

fn get_bool(row: &SqliteRow, col: &str) -> bool {
    if let Ok(v) = row.try_get::<i64, _>(col) {
        return v != 0;
    }
    if let Ok(v) = row.try_get::<bool, _>(col) {
        return v;
    }
    false
}

fn get_i64(row: &SqliteRow, col: &str) -> i64 {
    row.try_get::<i64, _>(col).unwrap_or(0)
}

fn get_i32(row: &SqliteRow, col: &str) -> i32 {
    get_i64(row, col) as i32
}

fn get_f64(row: &SqliteRow, col: &str) -> f64 {
    row.try_get::<f64, _>(col)
        .or_else(|_| row.try_get::<i64, _>(col).map(|v| v as f64))
        .unwrap_or(0.0)
}

fn get_string(row: &SqliteRow, col: &str) -> String {
    row.try_get::<String, _>(col)
        .or_else(|_| row.try_get::<Option<String>, _>(col).map(|v| v.unwrap_or_default()))
        .unwrap_or_default()
}

fn get_opt_string(row: &SqliteRow, col: &str) -> Option<String> {
    row.try_get::<Option<String>, _>(col).ok().flatten()
}

fn get_time(row: &SqliteRow, col: &str) -> Option<DateTime<FixedOffset>> {
    get_opt_string(row, col).and_then(|s| parse_db_time(&s))
}

fn json_vec_strings(raw: &str) -> Option<Vec<String>> {
    if raw.trim().is_empty() {
        return None;
    }
    serde_json::from_str::<Vec<String>>(raw).ok()
}

// ---------------------------------------------------------------------------
// Users
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, sqlx::FromRow)]
pub struct User {
    pub id: i32,
    pub username: String,
    pub password: String,
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, sqlx::FromRow)]
pub struct Setting {
    pub key: String,
    pub value: String,
}

// ---------------------------------------------------------------------------
// Stats metrics (embedded in several models)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Copy, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsMetrics {
    pub input_token: i64,
    pub output_token: i64,
    pub input_cost: f64,
    pub output_cost: f64,
    pub wait_time: i64,
    pub request_success: i64,
    pub request_failed: i64,
}

impl StatsMetrics {
    pub fn add(&mut self, delta: &StatsMetrics) {
        self.input_token += delta.input_token;
        self.output_token += delta.output_token;
        self.input_cost += delta.input_cost;
        self.output_cost += delta.output_cost;
        self.wait_time += delta.wait_time;
        self.request_success += delta.request_success;
        self.request_failed += delta.request_failed;
    }

    fn from_row(row: &SqliteRow) -> Self {
        Self {
            input_token: get_i64(row, "input_token"),
            output_token: get_i64(row, "output_token"),
            input_cost: get_f64(row, "input_cost"),
            output_cost: get_f64(row, "output_cost"),
            wait_time: get_i64(row, "wait_time"),
            request_success: get_i64(row, "request_success"),
            request_failed: get_i64(row, "request_failed"),
        }
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsTotal {
    #[serde(rename = "ID")]
    pub id: i32,
    #[serde(flatten)]
    pub metrics: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsTotal {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            metrics: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsDaily {
    pub date: String,
    #[serde(flatten)]
    pub metrics: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsDaily {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            date: get_string(row, "date"),
            metrics: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsHourly {
    pub hour: i32,
    pub date: String,
    #[serde(flatten)]
    pub metrics: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsHourly {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            hour: get_i32(row, "hour"),
            date: get_string(row, "date"),
            metrics: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsAPIKey {
    pub api_key_id: i32,
    #[serde(flatten)]
    pub metrics: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsAPIKey {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            api_key_id: get_i32(row, "api_key_id"),
            metrics: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsGroupDaily {
    pub date: String,
    pub group_key: String,
    pub group_id: i32,
    pub group_name: String,
    pub input_token: i64,
    pub output_token: i64,
    pub cached_token: i64,
    pub write_cached_token: i64,
    pub input_cost: f64,
    pub output_cost: f64,
    pub wait_time: i64,
    pub request_success: i64,
    pub request_failed: i64,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsGroupDaily {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            date: get_string(row, "date"),
            group_key: get_string(row, "group_key"),
            group_id: get_i32(row, "group_id"),
            group_name: get_string(row, "group_name"),
            input_token: get_i64(row, "input_token"),
            output_token: get_i64(row, "output_token"),
            cached_token: get_i64(row, "cached_token"),
            write_cached_token: get_i64(row, "write_cached_token"),
            input_cost: get_f64(row, "input_cost"),
            output_cost: get_f64(row, "output_cost"),
            wait_time: get_i64(row, "wait_time"),
            request_success: get_i64(row, "request_success"),
            request_failed: get_i64(row, "request_failed"),
        })
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsKeyDaily {
    pub date: String,
    pub key_key: String,
    pub channel_id: i32,
    pub channel_name: String,
    pub key_id: i32,
    pub key_name: String,
    pub input_token: i64,
    pub output_token: i64,
    pub cached_token: i64,
    pub write_cached_token: i64,
    pub input_cost: f64,
    pub output_cost: f64,
    pub wait_time: i64,
    pub request_success: i64,
    pub request_failed: i64,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsKeyDaily {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            date: get_string(row, "date"),
            key_key: get_string(row, "key_key"),
            channel_id: get_i32(row, "channel_id"),
            channel_name: get_string(row, "channel_name"),
            key_id: get_i32(row, "key_id"),
            key_name: get_string(row, "key_name"),
            input_token: get_i64(row, "input_token"),
            output_token: get_i64(row, "output_token"),
            cached_token: get_i64(row, "cached_token"),
            write_cached_token: get_i64(row, "write_cached_token"),
            input_cost: get_f64(row, "input_cost"),
            output_cost: get_f64(row, "output_cost"),
            wait_time: get_i64(row, "wait_time"),
            request_success: get_i64(row, "request_success"),
            request_failed: get_i64(row, "request_failed"),
        })
    }
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct StatsSiteModelHourly {
    pub hour: i32,
    pub site_account_id: i32,
    pub group_key: String,
    pub model_name: String,
    pub date: String,
    pub last_request_at: i64,
    #[serde(flatten)]
    pub metrics: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for StatsSiteModelHourly {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            hour: get_i32(row, "hour"),
            site_account_id: get_i32(row, "site_account_id"),
            group_key: get_string(row, "group_key"),
            model_name: get_string(row, "model_name"),
            date: get_string(row, "date"),
            last_request_at: get_i64(row, "last_request_at"),
            metrics: StatsMetrics::from_row(row),
        })
    }
}

// ---------------------------------------------------------------------------
// Channels
// ---------------------------------------------------------------------------

/// Channel protocol bitmask.
pub const PROTOCOL_OPENAI_CHAT_COMPLETION: u8 = 1 << 1;
pub const PROTOCOL_OPENAI_RESPONSE: u8 = 1 << 2;
pub const PROTOCOL_ANTHROPIC_MESSAGE: u8 = 1 << 3;
pub const PROTOCOL_OPENAI_IMAGE: u8 = 1 << 4;

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct CustomHeader {
    #[serde(default)]
    pub header_key: String,
    #[serde(default)]
    pub header_value: String,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct GroupRelayConfig {
    pub member_max_attempts: i32,
    pub member_retry_interval_seconds: i32,
    pub member_non_stream_response_timeout_seconds: i32,
    pub member_stream_first_event_timeout_seconds: i32,
    pub member_cooldown_seconds: i32,
    pub member_affinity_seconds: i32,
    pub max_total_attempts: i32,
}

impl GroupRelayConfig {
    pub fn defaults() -> Self {
        Self {
            member_max_attempts: 2,
            member_retry_interval_seconds: 3,
            member_non_stream_response_timeout_seconds: 120,
            member_stream_first_event_timeout_seconds: 30,
            member_cooldown_seconds: 60,
            member_affinity_seconds: 300,
            max_total_attempts: 8,
        }
    }

    pub fn normalize(&mut self) {
        let d = Self::defaults();
        let is_zero = self.member_max_attempts == 0
            && self.member_retry_interval_seconds == 0
            && self.member_non_stream_response_timeout_seconds == 0
            && self.member_stream_first_event_timeout_seconds == 0
            && self.member_cooldown_seconds == 0
            && self.member_affinity_seconds == 0
            && self.max_total_attempts == 0;
        if is_zero {
            *self = d;
            return;
        }
        if self.member_max_attempts < 1 {
            self.member_max_attempts = d.member_max_attempts;
        }
        if self.member_retry_interval_seconds < 1 {
            self.member_retry_interval_seconds = d.member_retry_interval_seconds;
        }
        if self.member_non_stream_response_timeout_seconds < 1 {
            self.member_non_stream_response_timeout_seconds =
                d.member_non_stream_response_timeout_seconds;
        }
        if self.member_stream_first_event_timeout_seconds < 1 {
            self.member_stream_first_event_timeout_seconds =
                d.member_stream_first_event_timeout_seconds;
        }
        if self.member_cooldown_seconds < 1 {
            self.member_cooldown_seconds = d.member_cooldown_seconds;
        }
        if self.member_affinity_seconds < 0 {
            self.member_affinity_seconds = d.member_affinity_seconds;
        }
        if self.max_total_attempts < 1 {
            self.max_total_attempts = d.max_total_attempts;
        } else if self.max_total_attempts > 1000 {
            self.max_total_attempts = 1000;
        }
    }
}

/// Route policy override (all fields optional pointers in Go).
#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct RoutePolicy {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_max_attempts: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_retry_interval_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_non_stream_response_timeout_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_stream_first_event_timeout_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_cooldown_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub member_affinity_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_total_attempts: Option<i32>,
}

impl RoutePolicy {
    pub fn validate(&self) -> Result<(), String> {
        if let Some(v) = self.member_max_attempts {
            if v < 1 {
                return Err("member max attempts must be at least 1".into());
            }
        }
        if let Some(v) = self.member_retry_interval_seconds {
            if v < 1 {
                return Err("member retry interval seconds must be at least 1".into());
            }
        }
        if let Some(v) = self.member_non_stream_response_timeout_seconds {
            if v < 1 {
                return Err("member non-stream response timeout seconds must be at least 1".into());
            }
        }
        if let Some(v) = self.member_stream_first_event_timeout_seconds {
            if v < 1 {
                return Err("member stream first event timeout seconds must be at least 1".into());
            }
        }
        if let Some(v) = self.member_cooldown_seconds {
            if v < 1 {
                return Err("member cooldown seconds must be at least 1".into());
            }
        }
        if let Some(v) = self.member_affinity_seconds {
            if v < 0 {
                return Err("member affinity seconds must not be negative".into());
            }
        }
        if let Some(v) = self.max_total_attempts {
            if !(1..=1000).contains(&v) {
                return Err("max total attempts must be between 1 and 1000".into());
            }
        }
        Ok(())
    }

    pub fn apply(&self, mut base: GroupRelayConfig) -> GroupRelayConfig {
        if let Some(v) = self.member_max_attempts {
            base.member_max_attempts = v;
        }
        if let Some(v) = self.member_retry_interval_seconds {
            base.member_retry_interval_seconds = v;
        }
        if let Some(v) = self.member_non_stream_response_timeout_seconds {
            base.member_non_stream_response_timeout_seconds = v;
        }
        if let Some(v) = self.member_stream_first_event_timeout_seconds {
            base.member_stream_first_event_timeout_seconds = v;
        }
        if let Some(v) = self.member_cooldown_seconds {
            base.member_cooldown_seconds = v;
        }
        if let Some(v) = self.member_affinity_seconds {
            base.member_affinity_seconds = v;
        }
        if let Some(v) = self.max_total_attempts {
            base.max_total_attempts = v;
        }
        base
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelConfig {
    #[serde(default)]
    pub name: String,
    #[serde(default = "default_dialect")]
    pub dialect: String,
    #[serde(default = "default_true")]
    pub enabled: bool,
    #[serde(default)]
    pub base_url: String,
    #[serde(default)]
    pub openai_chat_completion_path: String,
    #[serde(default)]
    pub openai_response_path: String,
    #[serde(default)]
    pub anthropic_message_path: String,
    #[serde(default)]
    pub openai_image_generation_path: String,
    #[serde(default)]
    pub openai_image_edit_path: String,
    #[serde(default)]
    pub openai_image_variation_path: String,
    #[serde(default)]
    pub proxy: bool,
    #[serde(default)]
    pub channel_proxy: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_mode: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_target: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_fallback: String,
    #[serde(default)]
    pub custom_header: Vec<CustomHeader>,
    #[serde(default)]
    pub param_override: String,
    #[serde(default)]
    pub ws_mode: String,
    #[serde(default)]
    pub match_regex: String,
    #[serde(default)]
    pub auto_group: i32,
    #[serde(default)]
    pub schedule_enabled: bool,
    #[serde(default)]
    pub schedule_start: String,
    #[serde(default)]
    pub schedule_end: String,
    #[serde(default)]
    pub schedule_days: Vec<i32>,
    #[serde(default)]
    pub schedule_timezone: String,
    #[serde(default)]
    pub route_policy: RoutePolicy,
}

fn default_dialect() -> String {
    "generic".to_string()
}
fn default_true() -> bool {
    true
}
fn default_checkin_interval() -> i32 {
    24
}
fn default_checkin_window() -> i32 {
    120
}

impl Default for ChannelConfig {
    fn default() -> Self {
        Self {
            name: String::new(),
            dialect: default_dialect(),
            enabled: true,
            base_url: String::new(),
            openai_chat_completion_path: "/v1/chat/completions".into(),
            openai_response_path: "/v1/responses".into(),
            anthropic_message_path: "/v1/messages".into(),
            openai_image_generation_path: "/v1/images/generations".into(),
            openai_image_edit_path: "/v1/images/edits".into(),
            openai_image_variation_path: "/v1/images/variations".into(),
            proxy: false,
            channel_proxy: String::new(),
            proxy_mode: String::new(),
            proxy_target: String::new(),
            proxy_fallback: String::new(),
            custom_header: Vec::new(),
            param_override: String::new(),
            ws_mode: "auto".into(),
            match_regex: String::new(),
            auto_group: 0,
            schedule_enabled: false,
            schedule_start: String::new(),
            schedule_end: String::new(),
            schedule_days: Vec::new(),
            schedule_timezone: String::new(),
            route_policy: RoutePolicy::default(),
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Channel {
    pub id: i32,
    #[serde(flatten)]
    pub config: ChannelConfig,
    #[serde(flatten)]
    pub stats: StatsMetrics,
}

impl Channel {
    pub fn from_config(id: i32, config: ChannelConfig) -> Self {
        Self {
            id,
            config,
            stats: StatsMetrics::default(),
        }
    }
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for Channel {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        let custom_header: Vec<CustomHeader> =
            serde_json::from_str(&get_string(row, "custom_header")).unwrap_or_default();
        let schedule_days: Vec<i32> =
            serde_json::from_str(&get_string(row, "schedule_days")).unwrap_or_default();
        let route_policy: RoutePolicy =
            serde_json::from_str(&get_string(row, "route_policy")).unwrap_or_default();
        let config = ChannelConfig {
            name: get_string(row, "name"),
            dialect: {
                let v = get_string(row, "dialect");
                if v.is_empty() {
                    "generic".into()
                } else {
                    v
                }
            },
            enabled: get_bool(row, "enabled"),
            base_url: get_string(row, "base_url"),
            openai_chat_completion_path: get_string(row, "openai_chat_completion_path"),
            openai_response_path: get_string(row, "openai_response_path"),
            anthropic_message_path: get_string(row, "anthropic_message_path"),
            openai_image_generation_path: get_string(row, "openai_image_generation_path"),
            openai_image_edit_path: get_string(row, "openai_image_edit_path"),
            openai_image_variation_path: get_string(row, "openai_image_variation_path"),
            proxy: get_bool(row, "proxy"),
            channel_proxy: get_string(row, "channel_proxy"),
            proxy_mode: get_string(row, "proxy_mode"),
            proxy_target: get_string(row, "proxy_target"),
            proxy_fallback: get_string(row, "proxy_fallback"),
            custom_header,
            param_override: get_string(row, "param_override"),
            ws_mode: get_string(row, "ws_mode"),
            match_regex: get_string(row, "match_regex"),
            auto_group: get_i32(row, "auto_group"),
            schedule_enabled: get_bool(row, "schedule_enabled"),
            schedule_start: get_string(row, "schedule_start"),
            schedule_end: get_string(row, "schedule_end"),
            schedule_days,
            schedule_timezone: get_string(row, "schedule_timezone"),
            route_policy,
        };
        Ok(Self {
            id: get_i32(row, "id"),
            config,
            stats: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct ChannelKeyConfig {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub key: String,
    #[serde(default = "default_true")]
    pub enabled: bool,
    #[serde(default)]
    pub max_concurrency: i32,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_mode: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_target: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub proxy_fallback: String,
}

impl Default for ChannelKeyConfig {
    fn default() -> Self {
        Self {
            name: String::new(),
            key: String::new(),
            enabled: true,
            max_concurrency: 0,
            proxy_mode: "inherit".into(),
            proxy_url: String::new(),
            proxy_target: String::new(),
            proxy_fallback: "inherit".into(),
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelKey {
    pub id: i32,
    pub channel_id: i32,
    #[serde(flatten)]
    pub config: ChannelKeyConfig,
    #[serde(flatten)]
    pub stats: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for ChannelKey {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            channel_id: get_i32(row, "channel_id"),
            config: ChannelKeyConfig {
                name: get_string(row, "name"),
                key: get_string(row, "key"),
                enabled: get_bool(row, "enabled"),
                max_concurrency: get_i32(row, "max_concurrency"),
                proxy_mode: {
                    let v = get_string(row, "proxy_mode");
                    if v.is_empty() {
                        "inherit".into()
                    } else {
                        v
                    }
                },
                proxy_url: get_string(row, "proxy_url"),
                proxy_target: get_string(row, "proxy_target"),
                proxy_fallback: {
                    let v = get_string(row, "proxy_fallback");
                    if v.is_empty() {
                        "inherit".into()
                    } else {
                        v
                    }
                },
            },
            stats: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelModel {
    pub id: i32,
    pub channel_id: i32,
    pub name: String,
    pub max_context_tokens: i32,
    pub max_output_tokens: i32,
    pub capabilities: Option<Vec<String>>,
    #[serde(flatten)]
    pub stats: StatsMetrics,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for ChannelModel {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        let raw_caps = get_opt_string(row, "capabilities");
        Ok(Self {
            id: get_i32(row, "id"),
            channel_id: get_i32(row, "channel_id"),
            name: get_string(row, "name"),
            max_context_tokens: get_i32(row, "max_context_tokens"),
            max_output_tokens: get_i32(row, "max_output_tokens"),
            capabilities: raw_caps.as_deref().and_then(json_vec_strings),
            stats: StatsMetrics::from_row(row),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct ChannelModelMeta {
    #[serde(default)]
    pub max_context_tokens: i32,
    #[serde(default)]
    pub max_output_tokens: i32,
    #[serde(default)]
    pub capabilities: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelGrant {
    pub id: i32,
    pub channel_model_id: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub channel_model: Option<Box<ChannelModel>>,
    pub channel_key_id: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub channel_key: Option<Box<ChannelKey>>,
    pub protocols: i32,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for ChannelGrant {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            channel_model_id: get_i32(row, "channel_model_id"),
            channel_model: None,
            channel_key_id: get_i32(row, "channel_key_id"),
            channel_key: None,
            protocols: get_i32(row, "protocols"),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelModelStats {
    pub model_id: i32,
    pub model_name: String,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub max_context_tokens: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub max_output_tokens: i32,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub capabilities: Vec<String>,
    #[serde(flatten)]
    pub stats: StatsMetrics,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelStats {
    pub channel_id: i32,
    pub channel_name: String,
    pub enabled: bool,
    pub schedule_enabled: bool,
    pub schedule_start: String,
    pub schedule_end: String,
    pub schedule_days: Vec<i32>,
    pub schedule_timezone: String,
    pub in_schedule: bool,
    pub effective_enabled: bool,
    pub next_schedule_change_at: Option<i64>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub proxy_missing: bool,
    pub models: Vec<ChannelModelStats>,
    #[serde(flatten)]
    pub stats: StatsMetrics,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelGrantCandidate {
    pub id: i32,
    pub channel_id: i32,
    pub channel_name: String,
    pub model_name: String,
    pub key_name: String,
    pub protocols: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub max_context_tokens: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub max_output_tokens: i32,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub capabilities: Vec<String>,
    pub available: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelBalance {
    pub key_id: i32,
    pub key_name: String,
    pub enabled: bool,
    pub supported: bool,
    pub provider: String,
    pub currency: String,
    pub balance: f64,
    pub used: f64,
    pub total: f64,
    pub message: String,
    pub checked_at: i64,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelProbeResult {
    pub ok: bool,
    pub channel_id: i32,
    pub model: String,
    pub key_name: String,
    pub protocol: i32,
    pub status_code: i32,
    pub latency_ms: i64,
    pub message: String,
    pub checked_at: DateTime<FixedOffset>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelFetchModel {
    pub name: String,
    pub protocols: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelGrantConfig {
    #[serde(default)]
    pub model_name: String,
    #[serde(default)]
    pub key_name: String,
    #[serde(default)]
    pub protocols: i32,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChannelDetail {
    #[serde(default)]
    pub id: i32,
    #[serde(flatten)]
    pub config: ChannelConfig,
    #[serde(default)]
    pub keys: Vec<ChannelKeyConfig>,
    #[serde(default)]
    pub models: Vec<String>,
    #[serde(default)]
    pub grants: Vec<ChannelGrantConfig>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model_meta: Option<std::collections::BTreeMap<String, ChannelModelMeta>>,
}

// ---------------------------------------------------------------------------
// Groups
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct GroupItem {
    pub id: i32,
    pub group_id: i32,
    pub channel_grant_id: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub child_group_id: Option<i32>,
    pub priority: i32,
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub channel_name: String,
    #[serde(default)]
    pub model_name: String,
    #[serde(default)]
    pub key_name: String,
    #[serde(default)]
    pub protocols: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub max_context_tokens: i32,
    #[serde(default, skip_serializing_if = "is_zero_i32")]
    pub max_output_tokens: i32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub capabilities: Option<Vec<String>>,
    #[serde(default)]
    pub available: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub child_group_name: String,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for GroupItem {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            group_id: get_i32(row, "group_id"),
            channel_grant_id: get_i32(row, "channel_grant_id"),
            child_group_id: row
                .try_get::<Option<i64>, _>("child_group_id")
                .ok()
                .flatten()
                .map(|v| v as i32),
            priority: get_i32(row, "priority"),
            ..Default::default()
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Group {
    pub id: i32,
    pub name: String,
    #[serde(default)]
    pub match_regex: String,
    pub mode: String,
    pub active_item_id: i32,
    pub relay_config: GroupRelayConfig,
    pub route_policy_mode: String,
    pub items: Vec<GroupItem>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for Group {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        let mut relay_config: GroupRelayConfig =
            serde_json::from_str(&get_string(row, "relay_config")).unwrap_or_default();
        relay_config.normalize();
        Ok(Self {
            id: get_i32(row, "id"),
            name: get_string(row, "name"),
            match_regex: get_string(row, "match_regex"),
            mode: {
                let m = get_string(row, "mode");
                if m.is_empty() {
                    "manual".into()
                } else {
                    m
                }
            },
            active_item_id: get_i32(row, "active_item_id"),
            relay_config,
            route_policy_mode: {
                let m = get_string(row, "route_policy_mode");
                if m.is_empty() {
                    "custom".into()
                } else {
                    m
                }
            },
            items: Vec::new(),
        })
    }
}

// ---------------------------------------------------------------------------
// LLM info & API keys
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct LLMPrice {
    pub input: f64,
    pub output: f64,
    pub cache_read: f64,
    pub cache_write: f64,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct LLMInfo {
    pub name: String,
    #[serde(flatten)]
    pub price: LLMPrice,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for LLMInfo {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            name: get_string(row, "name"),
            price: LLMPrice {
                input: get_f64(row, "input"),
                output: get_f64(row, "output"),
                cache_read: get_f64(row, "cache_read"),
                cache_write: get_f64(row, "cache_write"),
            },
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct APIKey {
    pub id: i32,
    pub name: String,
    pub api_key: String,
    pub enabled: bool,
    #[serde(default, skip_serializing_if = "is_zero_i64")]
    pub expire_at: i64,
    #[serde(default, skip_serializing_if = "is_zero_f64")]
    pub max_cost: f64,
    pub supported_models: Option<Vec<String>>,
}

fn is_zero_i32(v: &i32) -> bool {
    *v == 0
}
fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}
fn is_zero_f64(v: &f64) -> bool {
    *v == 0.0
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for APIKey {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        let raw_models = get_opt_string(row, "supported_models");
        Ok(Self {
            id: get_i32(row, "id"),
            name: get_string(row, "name"),
            api_key: get_string(row, "api_key"),
            enabled: get_bool(row, "enabled"),
            expire_at: get_i64(row, "expire_at"),
            max_cost: get_f64(row, "max_cost"),
            supported_models: raw_models.as_deref().and_then(json_vec_strings),
        })
    }
}

// ---------------------------------------------------------------------------
// Request logs
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct RequestLog {
    pub id: u64,
    pub request_id: u64,
    pub status: String,
    pub started_at: Option<DateTime<FixedOffset>>,
    pub duration: i64,
    pub first_token_duration: i64,
    pub stream_duration: i64,
    pub response_duration: i64,
    pub model: String,
    pub client_reasoning_effort: String,
    pub reasoning_effort: String,
    pub protocol: i32,
    pub group_id: i32,
    pub api_key_id: i32,
    pub api_key_name: String,
    pub prompt_tokens: i64,
    pub completion_tokens: i64,
    pub cached_tokens: i64,
    pub write_cached_tokens: i64,
    pub cost: f64,
    pub output_chars: i32,
    pub round: i32,
    pub channel_id: i32,
    pub channel_name: String,
    pub key_name: String,
    pub target_channel_key: String,
    pub target_model: String,
    pub target_protocol: i32,
    pub client_ip: String,
    pub client_type: String,
    pub user_agent: String,
    #[serde(skip)]
    pub cleared: bool,
    pub error: String,
    #[serde(skip)]
    pub request_body: Option<String>,
    #[serde(skip)]
    pub response_body: Option<String>,
    #[serde(skip)]
    pub effective_request_body: Option<String>,
    #[serde(skip)]
    pub effective_request_headers: Option<String>,
    #[serde(skip)]
    pub effective_request_url: String,
    #[serde(skip)]
    pub upstream_response_body: Option<String>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for RequestLog {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: row.try_get::<i64, _>("id").unwrap_or(0) as u64,
            request_id: row.try_get::<i64, _>("request_id").unwrap_or(0) as u64,
            status: get_string(row, "status"),
            started_at: get_time(row, "started_at"),
            duration: get_i64(row, "duration"),
            first_token_duration: get_i64(row, "first_token_duration"),
            stream_duration: get_i64(row, "stream_duration"),
            response_duration: get_i64(row, "response_duration"),
            model: get_string(row, "model"),
            client_reasoning_effort: get_string(row, "client_reasoning_effort"),
            reasoning_effort: get_string(row, "reasoning_effort"),
            protocol: get_i32(row, "protocol"),
            group_id: get_i32(row, "group_id"),
            api_key_id: get_i32(row, "api_key_id"),
            api_key_name: get_string(row, "api_key_name"),
            prompt_tokens: get_i64(row, "prompt_tokens"),
            completion_tokens: get_i64(row, "completion_tokens"),
            cached_tokens: get_i64(row, "cached_tokens"),
            write_cached_tokens: get_i64(row, "write_cached_tokens"),
            cost: get_f64(row, "cost"),
            output_chars: get_i32(row, "output_chars"),
            round: get_i32(row, "round"),
            channel_id: get_i32(row, "channel_id"),
            channel_name: get_string(row, "channel_name"),
            key_name: get_string(row, "key_name"),
            target_channel_key: get_string(row, "target_channel_key"),
            target_model: get_string(row, "target_model"),
            target_protocol: get_i32(row, "target_protocol"),
            client_ip: get_string(row, "client_ip"),
            client_type: get_string(row, "client_type"),
            user_agent: get_string(row, "user_agent"),
            cleared: get_bool(row, "cleared"),
            error: get_string(row, "error"),
            request_body: get_opt_string(row, "request_body"),
            response_body: get_opt_string(row, "response_body"),
            effective_request_body: get_opt_string(row, "effective_request_body"),
            effective_request_headers: get_opt_string(row, "effective_request_headers"),
            effective_request_url: get_string(row, "effective_request_url"),
            upstream_response_body: get_opt_string(row, "upstream_response_body"),
        })
    }
}

// ---------------------------------------------------------------------------
// Sites
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct SiteRouteBaseURL {
    #[serde(default)]
    pub route_type: String,
    #[serde(default)]
    pub base_url: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Site {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub platform: String,
    #[serde(default)]
    pub base_url: String,
    #[serde(default = "default_true")]
    pub enabled: bool,
    #[serde(default)]
    pub proxy: bool,
    #[serde(default)]
    pub site_proxy: Option<String>,
    #[serde(default)]
    pub use_system_proxy: bool,
    #[serde(default)]
    pub external_checkin_url: Option<String>,
    #[serde(default)]
    pub is_pinned: bool,
    #[serde(default)]
    pub sort_order: i32,
    #[serde(default)]
    pub global_weight: f64,
    #[serde(default)]
    pub custom_header: Vec<CustomHeader>,
    #[serde(default)]
    pub route_base_urls: Vec<SiteRouteBaseURL>,
    #[serde(default)]
    pub default_route_type: String,
    #[serde(default)]
    pub tags: Vec<String>,
    #[serde(default)]
    pub archived: bool,
    #[serde(default)]
    pub archived_at: Option<DateTime<FixedOffset>>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub accounts: Vec<SiteAccount>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for Site {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            name: get_string(row, "name"),
            platform: get_string(row, "platform"),
            base_url: get_string(row, "base_url"),
            enabled: get_bool(row, "enabled"),
            proxy: get_bool(row, "proxy"),
            site_proxy: get_opt_string(row, "site_proxy"),
            use_system_proxy: get_bool(row, "use_system_proxy"),
            external_checkin_url: get_opt_string(row, "external_checkin_url"),
            is_pinned: get_bool(row, "is_pinned"),
            sort_order: get_i32(row, "sort_order"),
            global_weight: get_f64(row, "global_weight"),
            custom_header: serde_json::from_str(&get_string(row, "custom_header"))
                .unwrap_or_default(),
            route_base_urls: serde_json::from_str(&get_string(row, "route_base_urls"))
                .unwrap_or_default(),
            default_route_type: get_string(row, "default_route_type"),
            tags: serde_json::from_str(&get_string(row, "tags")).unwrap_or_default(),
            archived: get_bool(row, "archived"),
            archived_at: get_time(row, "archived_at"),
            accounts: Vec::new(),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct SiteAccount {
    #[serde(default)]
    pub id: i32,
    #[serde(default)]
    pub site_id: i32,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub credential_type: String,
    #[serde(default)]
    pub username: String,
    #[serde(default)]
    pub password: String,
    #[serde(default)]
    pub access_token: String,
    #[serde(default)]
    pub api_key: String,
    #[serde(default)]
    pub refresh_token: String,
    #[serde(default)]
    pub token_expires_at: i64,
    #[serde(default)]
    pub platform_user_id: Option<i32>,
    #[serde(default)]
    pub account_proxy: Option<String>,
    #[serde(default = "default_true")]
    pub enabled: bool,
    #[serde(default = "default_true")]
    pub auto_sync: bool,
    #[serde(default = "default_true")]
    pub auto_checkin: bool,
    #[serde(default)]
    pub random_checkin: bool,
    #[serde(default = "default_checkin_interval")]
    pub checkin_interval_hours: i32,
    #[serde(default = "default_checkin_window")]
    pub checkin_random_window_minutes: i32,
    #[serde(default)]
    pub balance: f64,
    #[serde(default)]
    pub balance_used: f64,
    #[serde(default)]
    pub today_income: f64,
    #[serde(default)]
    pub next_auto_checkin_at: Option<DateTime<FixedOffset>>,
    #[serde(default)]
    pub last_sync_at: Option<DateTime<FixedOffset>>,
    #[serde(default)]
    pub last_checkin_at: Option<DateTime<FixedOffset>>,
    #[serde(default)]
    pub last_sync_status: String,
    #[serde(default)]
    pub last_checkin_status: String,
    #[serde(default)]
    pub last_sync_message: String,
    #[serde(default)]
    pub last_checkin_message: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tokens: Vec<SiteToken>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub user_groups: Vec<SiteUserGroup>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub models: Vec<SiteModel>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub channel_bindings: Vec<SiteChannelBinding>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for SiteAccount {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            site_id: get_i32(row, "site_id"),
            name: get_string(row, "name"),
            credential_type: get_string(row, "credential_type"),
            username: get_string(row, "username"),
            password: get_string(row, "password"),
            access_token: get_string(row, "access_token"),
            api_key: get_string(row, "api_key"),
            refresh_token: get_string(row, "refresh_token"),
            token_expires_at: get_i64(row, "token_expires_at"),
            platform_user_id: row
                .try_get::<Option<i64>, _>("platform_user_id")
                .ok()
                .flatten()
                .map(|v| v as i32),
            account_proxy: get_opt_string(row, "account_proxy"),
            enabled: get_bool(row, "enabled"),
            auto_sync: get_bool(row, "auto_sync"),
            auto_checkin: get_bool(row, "auto_checkin"),
            random_checkin: get_bool(row, "random_checkin"),
            checkin_interval_hours: get_i32(row, "checkin_interval_hours"),
            checkin_random_window_minutes: get_i32(row, "checkin_random_window_minutes"),
            balance: get_f64(row, "balance"),
            balance_used: get_f64(row, "balance_used"),
            today_income: get_f64(row, "today_income"),
            next_auto_checkin_at: get_time(row, "next_auto_checkin_at"),
            last_sync_at: get_time(row, "last_sync_at"),
            last_checkin_at: get_time(row, "last_checkin_at"),
            last_sync_status: get_string(row, "last_sync_status"),
            last_checkin_status: get_string(row, "last_checkin_status"),
            last_sync_message: get_string(row, "last_sync_message"),
            last_checkin_message: get_string(row, "last_checkin_message"),
            tokens: Vec::new(),
            user_groups: Vec::new(),
            models: Vec::new(),
            channel_bindings: Vec::new(),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct SiteToken {
    pub id: i32,
    pub site_account_id: i32,
    pub name: String,
    pub token: String,
    pub value_status: String,
    pub group_key: String,
    pub group_name: String,
    pub enabled: bool,
    pub source: String,
    pub is_default: bool,
    pub last_sync_at: Option<DateTime<FixedOffset>>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for SiteToken {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            site_account_id: get_i32(row, "site_account_id"),
            name: get_string(row, "name"),
            token: get_string(row, "token"),
            value_status: {
                let v = get_string(row, "value_status");
                if v.is_empty() {
                    "ready".into()
                } else {
                    v
                }
            },
            group_key: get_string(row, "group_key"),
            group_name: get_string(row, "group_name"),
            enabled: get_bool(row, "enabled"),
            source: get_string(row, "source"),
            is_default: get_bool(row, "is_default"),
            last_sync_at: get_time(row, "last_sync_at"),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct SiteUserGroup {
    pub id: i32,
    pub site_account_id: i32,
    pub group_key: String,
    pub name: String,
    pub raw_payload: String,
    pub projection_disabled: bool,
    pub projection_suspended: bool,
    pub projection_suspend_reason: String,
    pub projection_suspended_at: Option<DateTime<FixedOffset>>,
    pub model_sync_status: String,
    pub model_sync_message: String,
    pub model_sync_authoritative: bool,
    pub model_sync_model_count: i32,
    pub last_model_sync_at: Option<DateTime<FixedOffset>>,
    pub last_model_sync_success_at: Option<DateTime<FixedOffset>>,
    pub model_sync_failure_count: i32,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for SiteUserGroup {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            site_account_id: get_i32(row, "site_account_id"),
            group_key: get_string(row, "group_key"),
            name: get_string(row, "name"),
            raw_payload: get_string(row, "raw_payload"),
            projection_disabled: get_bool(row, "projection_disabled"),
            projection_suspended: get_bool(row, "projection_suspended"),
            projection_suspend_reason: get_string(row, "projection_suspend_reason"),
            projection_suspended_at: get_time(row, "projection_suspended_at"),
            model_sync_status: {
                let v = get_string(row, "model_sync_status");
                if v.is_empty() {
                    "idle".into()
                } else {
                    v
                }
            },
            model_sync_message: get_string(row, "model_sync_message"),
            model_sync_authoritative: get_bool(row, "model_sync_authoritative"),
            model_sync_model_count: get_i32(row, "model_sync_model_count"),
            last_model_sync_at: get_time(row, "last_model_sync_at"),
            last_model_sync_success_at: get_time(row, "last_model_sync_success_at"),
            model_sync_failure_count: get_i32(row, "model_sync_failure_count"),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct SiteModel {
    pub id: i32,
    pub site_account_id: i32,
    pub group_key: String,
    pub model_name: String,
    pub source: String,
    pub route_type: String,
    pub route_source: String,
    pub manual_override: bool,
    pub route_raw_payload: String,
    pub route_updated_at: Option<DateTime<FixedOffset>>,
    pub disabled: bool,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for SiteModel {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            site_account_id: get_i32(row, "site_account_id"),
            group_key: {
                let v = get_string(row, "group_key");
                if v.is_empty() {
                    "default".into()
                } else {
                    v
                }
            },
            model_name: get_string(row, "model_name"),
            source: get_string(row, "source"),
            route_type: {
                let v = get_string(row, "route_type");
                if v.is_empty() {
                    "openai_chat".into()
                } else {
                    v
                }
            },
            route_source: {
                let v = get_string(row, "route_source");
                if v.is_empty() {
                    "sync_inferred".into()
                } else {
                    v
                }
            },
            manual_override: get_bool(row, "manual_override"),
            route_raw_payload: get_string(row, "route_raw_payload"),
            route_updated_at: get_time(row, "route_updated_at"),
            disabled: get_bool(row, "disabled"),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Default)]
pub struct SiteChannelBinding {
    pub id: i32,
    pub site_id: i32,
    pub site_account_id: i32,
    pub site_user_group_id: Option<i32>,
    pub group_key: String,
    pub channel_id: i32,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for SiteChannelBinding {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i32(row, "id"),
            site_id: get_i32(row, "site_id"),
            site_account_id: get_i32(row, "site_account_id"),
            site_user_group_id: row
                .try_get::<Option<i64>, _>("site_user_group_id")
                .ok()
                .flatten()
                .map(|v| v as i32),
            group_key: get_string(row, "group_key"),
            channel_id: get_i32(row, "channel_id"),
        })
    }
}

// ---------------------------------------------------------------------------
// Proxy pool
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ProxySubscription {
    pub id: u32,
    pub name: String,
    pub url: String,
    pub enabled: bool,
    pub fetch_via_proxy: bool,
    pub user_agent: String,
    pub update_interval_minutes: i32,
    pub node_count: i32,
    pub skipped_count: i32,
    pub upload_bytes: i64,
    pub download_bytes: i64,
    pub total_bytes: i64,
    pub expire_at: i64,
    pub last_synced_at: Option<DateTime<FixedOffset>>,
    pub last_error: String,
    pub created_at: Option<DateTime<FixedOffset>>,
    pub updated_at: Option<DateTime<FixedOffset>>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for ProxySubscription {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i64(row, "id") as u32,
            name: get_string(row, "name"),
            url: get_string(row, "url"),
            enabled: get_bool(row, "enabled"),
            fetch_via_proxy: get_bool(row, "fetch_via_proxy"),
            user_agent: get_string(row, "user_agent"),
            update_interval_minutes: get_i32(row, "update_interval_minutes"),
            node_count: get_i32(row, "node_count"),
            skipped_count: get_i32(row, "skipped_count"),
            upload_bytes: get_i64(row, "upload_bytes"),
            download_bytes: get_i64(row, "download_bytes"),
            total_bytes: get_i64(row, "total_bytes"),
            expire_at: get_i64(row, "expire_at"),
            last_synced_at: get_time(row, "last_synced_at"),
            last_error: get_string(row, "last_error"),
            created_at: get_time(row, "created_at"),
            updated_at: get_time(row, "updated_at"),
        })
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ProxyNode {
    pub id: u32,
    pub subscription_id: u32,
    pub node_key: String,
    pub name: String,
    pub protocol: String,
    pub server: String,
    pub port: i32,
    pub region: String,
    #[serde(skip_serializing)]
    pub outbound_json: String,
    pub status: String,
    pub last_latency_ms: i32,
    pub last_exit_ip: String,
    pub last_checked_at: Option<DateTime<FixedOffset>>,
    pub created_at: Option<DateTime<FixedOffset>>,
    pub updated_at: Option<DateTime<FixedOffset>>,
}

impl<'r> sqlx::FromRow<'r, SqliteRow> for ProxyNode {
    fn from_row(row: &'r SqliteRow) -> Result<Self, sqlx::Error> {
        Ok(Self {
            id: get_i64(row, "id") as u32,
            subscription_id: get_i64(row, "subscription_id") as u32,
            node_key: get_string(row, "node_key"),
            name: get_string(row, "name"),
            protocol: get_string(row, "protocol"),
            server: get_string(row, "server"),
            port: get_i32(row, "port"),
            region: {
                let v = get_string(row, "region");
                if v.is_empty() {
                    "Other".into()
                } else {
                    v
                }
            },
            outbound_json: get_string(row, "outbound_json"),
            status: {
                let v = get_string(row, "status");
                if v.is_empty() {
                    "active".into()
                } else {
                    v
                }
            },
            last_latency_ms: get_i32(row, "last_latency_ms"),
            last_exit_ip: get_string(row, "last_exit_ip"),
            last_checked_at: get_time(row, "last_checked_at"),
            created_at: get_time(row, "created_at"),
            updated_at: get_time(row, "updated_at"),
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_go_sqlite_timestamps() {
        let dt = parse_db_time("2026-12-22 02:52:56.026756249+08:00").unwrap();
        assert_eq!(dt.timestamp(), 1797879176);
        let rfc = parse_db_time("2026-12-22T02:52:56.026756249+08:00").unwrap();
        assert_eq!(dt, rfc);
        assert!(parse_db_time("").is_none());
    }

    #[test]
    fn group_relay_config_defaults_and_normalize() {
        let mut cfg = GroupRelayConfig::default();
        cfg.normalize();
        assert_eq!(cfg, GroupRelayConfig::defaults());
        assert_eq!(cfg.member_max_attempts, 2);
        assert_eq!(cfg.member_retry_interval_seconds, 3);
        assert_eq!(cfg.member_non_stream_response_timeout_seconds, 120);
        assert_eq!(cfg.member_stream_first_event_timeout_seconds, 30);
        assert_eq!(cfg.member_cooldown_seconds, 60);
        assert_eq!(cfg.member_affinity_seconds, 300);
        assert_eq!(cfg.max_total_attempts, 8);
        let mut partial = GroupRelayConfig {
            member_max_attempts: 5,
            ..Default::default()
        };
        partial.normalize();
        assert_eq!(partial.member_max_attempts, 5);
        assert_eq!(partial.max_total_attempts, 8);
    }

    #[test]
    fn route_policy_apply_and_validate() {
        let p = RoutePolicy {
            member_max_attempts: Some(4),
            max_total_attempts: Some(10),
            ..Default::default()
        };
        assert!(p.validate().is_ok());
        let cfg = p.apply(GroupRelayConfig::defaults());
        assert_eq!(cfg.member_max_attempts, 4);
        assert_eq!(cfg.max_total_attempts, 10);
        assert_eq!(cfg.member_cooldown_seconds, 60);
        let bad = RoutePolicy {
            max_total_attempts: Some(1001),
            ..Default::default()
        };
        assert!(bad.validate().is_err());
    }

    #[test]
    fn api_key_json_omitempty_matches_go() {
        let k = APIKey {
            id: 1,
            name: "a".into(),
            api_key: "sk-octopus-x".into(),
            enabled: true,
            expire_at: 0,
            max_cost: 0.0,
            supported_models: None,
        };
        let v = serde_json::to_value(&k).unwrap();
        assert!(v.get("expire_at").is_none());
        assert!(v.get("max_cost").is_none());
        assert!(v.get("supported_models").unwrap().is_null());
    }
}
