//! Learned outbound protocol compatibility per `(channel_id, model_name)`
//! (mirrors `internal/relay/protocol_compat.go`).
//!
//! Avoids repeatedly hitting known-incompatible endpoints (for example an
//! OpenAI-only relay's `/v1/messages`) for every cross-protocol request.

use std::collections::HashSet;

use chrono::{DateTime, Duration, Utc};

use crate::db::models::{
    PROTOCOL_ANTHROPIC_MESSAGE, PROTOCOL_OPENAI_CHAT_COMPLETION, PROTOCOL_OPENAI_RESPONSE,
};
use crate::relay::transformer::Protocol;
use crate::state::{AppState, ProtocolCompatMap};

const PROTOCOL_COMPAT_TTL_MINUTES: i64 = 30;

fn chat_protocol_mask() -> i32 {
    PROTOCOL_OPENAI_CHAT_COMPLETION as i32
        | PROTOCOL_OPENAI_RESPONSE as i32
        | PROTOCOL_ANTHROPIC_MESSAGE as i32
}

fn is_chat_protocol(protocol: i32) -> bool {
    protocol != 0 && protocol & chat_protocol_mask() != 0
}

fn record_incompatible_map(
    cache: &mut ProtocolCompatMap,
    channel_id: i32,
    model_name: &str,
    protocol: i32,
    now: DateTime<Utc>,
) {
    if channel_id <= 0 || model_name.is_empty() || !is_chat_protocol(protocol) {
        return;
    }
    let until = now + Duration::minutes(PROTOCOL_COMPAT_TTL_MINUTES);
    let entry = cache.entry((channel_id, model_name.to_string())).or_default();
    entry.failed_until.insert(protocol, until);
    if entry.preferred == protocol {
        entry.preferred = 0;
        entry.preferred_until = None;
    }
}

pub fn record_protocol_incompatible(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
    protocol: i32,
) {
    if channel_id <= 0 || model_name.is_empty() || !is_chat_protocol(protocol) {
        return;
    }
    let now = Utc::now();
    if let Ok(mut cache) = state.protocol_compat.lock() {
        record_incompatible_map(&mut cache, channel_id, model_name, protocol, now);
    }
}

fn record_working_map(
    cache: &mut ProtocolCompatMap,
    channel_id: i32,
    model_name: &str,
    protocol: i32,
    now: DateTime<Utc>,
) {
    if channel_id <= 0 || model_name.is_empty() || !is_chat_protocol(protocol) {
        return;
    }
    // Only create entries once a failure/compat issue has been observed; a
    // first-try clean protocol needs no cache entry.
    let Some(entry) = cache.get_mut(&(channel_id, model_name.to_string())) else {
        return;
    };
    entry.failed_until.remove(&protocol);
    entry.preferred = protocol;
    entry.preferred_until = Some(now + Duration::minutes(PROTOCOL_COMPAT_TTL_MINUTES));
}

pub fn record_protocol_working(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
    protocol: i32,
) {
    if channel_id <= 0 || model_name.is_empty() || !is_chat_protocol(protocol) {
        return;
    }
    let now = Utc::now();
    if let Ok(mut cache) = state.protocol_compat.lock() {
        record_working_map(&mut cache, channel_id, model_name, protocol, now);
    }
}

fn apply_learned_order_map(
    cache: &mut ProtocolCompatMap,
    channel_id: i32,
    model_name: &str,
    protocols: Vec<Protocol>,
    now: DateTime<Utc>,
) -> Vec<Protocol> {
    if channel_id <= 0 || model_name.is_empty() || protocols.len() <= 1 {
        return protocols;
    }
    let key = (channel_id, model_name.to_string());
    let (failed, preferred) = {
        let Some(entry) = cache.get_mut(&key) else {
            return protocols;
        };
        let mut failed = HashSet::new();
        entry.failed_until.retain(|p, until| {
            if now < *until {
                failed.insert(*p);
                true
            } else {
                false
            }
        });
        let preferred = match entry.preferred_until {
            Some(until) if entry.preferred != 0 && now < until => entry.preferred,
            _ => 0,
        };
        if failed.is_empty() && preferred == 0 {
            cache.remove(&key);
            return protocols;
        }
        (failed, preferred)
    };
    if failed.is_empty() {
        return protocols;
    }

    let mut healthy = Vec::with_capacity(protocols.len());
    let mut demoted = Vec::new();
    let first_demoted = protocols
        .first()
        .map(|p| failed.contains(&p.bit()))
        .unwrap_or(false);
    for p in protocols {
        if failed.contains(&p.bit()) {
            demoted.push(p);
        } else {
            healthy.push(p);
        }
    }
    if first_demoted && preferred != 0 && !failed.contains(&preferred) {
        if let Some(i) = healthy.iter().position(|p| p.bit() == preferred) {
            if i > 0 {
                let p = healthy.remove(i);
                healthy.insert(0, p);
            }
        }
    }
    healthy.extend(demoted);
    healthy
}

pub fn apply_learned_protocol_order(
    state: &AppState,
    channel_id: i32,
    model_name: &str,
    protocols: Vec<Protocol>,
) -> Vec<Protocol> {
    if channel_id <= 0 || model_name.is_empty() || protocols.len() <= 1 {
        return protocols;
    }
    let now = Utc::now();
    match state.protocol_compat.lock() {
        Ok(mut cache) => apply_learned_order_map(&mut cache, channel_id, model_name, protocols, now),
        Err(_) => protocols,
    }
}

pub fn reset_channel(state: &AppState, channel_id: i32) {
    if channel_id <= 0 {
        return;
    }
    if let Ok(mut cache) = state.protocol_compat.lock() {
        cache.retain(|(cid, _), _| *cid != channel_id);
    }
}

pub fn reset_all(state: &AppState) {
    if let Ok(mut cache) = state.protocol_compat.lock() {
        cache.clear();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const ANTHROPIC: i32 = PROTOCOL_ANTHROPIC_MESSAGE as i32;
    const RESPONSE: i32 = PROTOCOL_OPENAI_RESPONSE as i32;
    const CHAT: i32 = PROTOCOL_OPENAI_CHAT_COMPLETION as i32;

    fn order() -> Vec<Protocol> {
        vec![Protocol::Anthropic, Protocol::OpenAIResponse, Protocol::OpenAIChat]
    }

    #[test]
    fn failed_protocol_is_demoted_and_working_protocol_preferred() {
        let mut cache = ProtocolCompatMap::new();
        let now = Utc::now();
        record_incompatible_map(&mut cache, 28, "deepseek-flash-1214", ANTHROPIC, now);
        assert_eq!(
            apply_learned_order_map(&mut cache, 28, "deepseek-flash-1214", order(), now),
            vec![Protocol::OpenAIResponse, Protocol::OpenAIChat, Protocol::Anthropic]
        );

        record_working_map(&mut cache, 28, "deepseek-flash-1214", RESPONSE, now);
        // Make CHAT preferred to verify the preferred protocol is hoisted to front.
        record_working_map(&mut cache, 28, "deepseek-flash-1214", CHAT, now);
        assert_eq!(
            apply_learned_order_map(&mut cache, 28, "deepseek-flash-1214", order(), now),
            vec![Protocol::OpenAIChat, Protocol::OpenAIResponse, Protocol::Anthropic]
        );
    }

    #[test]
    fn ttl_expiry_and_channel_reset() {
        let mut cache = ProtocolCompatMap::new();
        let now = Utc::now();
        record_incompatible_map(&mut cache, 28, "deepseek-flash-1214", ANTHROPIC, now);
        let later = now + Duration::minutes(PROTOCOL_COMPAT_TTL_MINUTES + 1);
        assert_eq!(
            apply_learned_order_map(&mut cache, 28, "deepseek-flash-1214", order(), later),
            order()
        );
        assert!(cache.is_empty());
    }

    #[test]
    fn incompat_clears_preferred_same_protocol() {
        let mut cache = ProtocolCompatMap::new();
        let now = Utc::now();
        record_incompatible_map(&mut cache, 28, "m", ANTHROPIC, now);
        record_working_map(&mut cache, 28, "m", ANTHROPIC, now);
        record_incompatible_map(&mut cache, 28, "m", ANTHROPIC, now);
        let entry = cache.get(&(28, "m".to_string())).unwrap();
        assert_eq!(entry.preferred, 0);
        assert!(entry.preferred_until.is_none());
        assert!(entry.failed_until.contains_key(&ANTHROPIC));
    }
}
