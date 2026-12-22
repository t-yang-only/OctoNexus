//! Group route state (mirrors `internal/relay/route.go`):
//! cooldown, single-probe recovery, affinity, load-balance cursor, plus key
//! concurrency slot acquisition integrated into selection.

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use crate::db::models::{Channel, Group, GroupItem, GroupRelayConfig};

pub const ROUTE_STREAM_BUFFER: usize = 16;

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq)]
pub struct RouteState {
    pub group_id: i32,
    pub current_item_id: i32,
    pub probe_item_id: i32,
    pub affinity_until: i64,
    pub cooldowns: HashMap<i32, i64>,
    #[serde(skip)]
    pub affinity_armed: bool,
    #[serde(skip)]
    pub load_balance_next: usize,
}

impl RouteState {
    pub fn empty(group_id: i32) -> Self {
        Self {
            group_id,
            cooldowns: HashMap::new(),
            ..Default::default()
        }
    }
}

pub struct RouteRegistry {
    inner: Mutex<HashMap<i32, RouteState>>,
    pub watchers: Mutex<Vec<tokio::sync::mpsc::Sender<RouteState>>>,
}

/// Process-wide route registry singleton, injected via `init_registry`.
static ACTIVE_REGISTRY: OnceLock<Arc<RouteRegistry>> = OnceLock::new();

pub fn init_registry(reg: Arc<RouteRegistry>) {
    let _ = ACTIVE_REGISTRY.set(reg);
}

fn registry() -> &'static Arc<RouteRegistry> {
    if let Some(r) = ACTIVE_REGISTRY.get() {
        return r;
    }
    static FALLBACK: OnceLock<Arc<RouteRegistry>> = OnceLock::new();
    FALLBACK.get_or_init(|| {
        Arc::new(RouteRegistry {
            inner: Mutex::new(HashMap::new()),
            watchers: Mutex::new(Vec::new()),
        })
    })
}

/// Resolve effective relay policy for a group + optional channel (mirrors op.ResolveRoutePolicy).
pub fn resolve_policy_for_state(
    state: &crate::state::AppState,
    group: &Group,
    channel: Option<&Channel>,
) -> GroupRelayConfig {
    crate::op::group::resolve_route_policy(state, Some(group), channel)
}

pub fn now_millis() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or(0)
}

/// Route state as returned with group responses. Manual mode derives current item
/// from `active_item_id` and has no cooldowns/affinity.
pub fn route_state_of(group: &Group) -> RouteState {
    if group.mode == "manual" {
        return RouteState {
            group_id: group.id,
            current_item_id: group.active_item_id,
            cooldowns: HashMap::new(),
            ..Default::default()
        };
    }
    let guard = match registry().inner.lock() {
        Ok(g) => g,
        Err(_) => return RouteState::empty(group.id),
    };
    match guard.get(&group.id) {
        Some(r) => r.clone(),
        None => RouteState::empty(group.id),
    }
}

pub fn reset_route_state(group_id: i32) {
    if let Ok(mut guard) = registry().inner.lock() {
        guard.remove(&group_id);
    }
}

pub fn open_route_stream() -> tokio::sync::mpsc::Receiver<RouteState> {
    let (tx, rx) = tokio::sync::mpsc::channel(ROUTE_STREAM_BUFFER);
    if let Ok(mut watchers) = registry().watchers.lock() {
        watchers.push(tx);
    }
    rx
}

fn publish_route(route: &RouteState) {
    let Ok(mut watchers) = registry().watchers.lock() else {
        return;
    };
    watchers.retain(|tx| tx.try_send(route.clone()).is_ok());
}

fn cleaned_route_locked<'a>(
    routes: &'a mut HashMap<i32, RouteState>,
    group: &Group,
) -> &'a mut RouteState {
    let route = routes
        .entry(group.id)
        .or_insert_with(|| RouteState::empty(group.id));
    let items: HashSet<i32> = group.items.iter().map(|i| i.id).collect();
    route.cooldowns.retain(|id, _| items.contains(id));
    if route.probe_item_id != 0 && !items.contains(&route.probe_item_id) {
        route.probe_item_id = 0;
    }
    if route.current_item_id != 0 && !items.contains(&route.current_item_id) {
        route.current_item_id = 0;
        route.affinity_until = 0;
        route.affinity_armed = false;
    }
    route
}

fn item_of(group: &Group, item_id: i32) -> Option<GroupItem> {
    group.items.iter().find(|i| i.id == item_id).cloned()
}

// ---------------------------------------------------------------------------
// Key concurrency limiter (mirrors `internal/relay/key_concurrency.go`)
// ---------------------------------------------------------------------------

#[derive(Debug, Default)]
pub struct KeyConcurrencyLimiter {
    inner: Mutex<HashMap<i32, usize>>,
    notify: tokio::sync::Notify,
}

impl KeyConcurrencyLimiter {
    pub fn try_acquire(&self, key_id: i32, limit: i32) -> bool {
        if key_id <= 0 || limit <= 0 {
            return true;
        }
        let Ok(mut map) = self.inner.lock() else {
            return true;
        };
        let active = map.get(&key_id).copied().unwrap_or(0);
        if active >= limit as usize {
            return false;
        }
        map.insert(key_id, active + 1);
        true
    }

    pub fn release(&self, key_id: i32) {
        if key_id <= 0 {
            return;
        }
        if let Ok(mut map) = self.inner.lock() {
            if let Some(active) = map.get_mut(&key_id) {
                if *active > 1 {
                    *active -= 1;
                } else {
                    map.remove(&key_id);
                }
            }
        }
        self.notify.notify_waiters();
    }

    pub async fn wait(&self) {
        self.notify.notified().await;
    }

    pub fn notify_future(&self) -> tokio::sync::futures::Notified<'_> {
        self.notify.notified()
    }
}

/// Process-wide key concurrency limiter.
static GLOBAL_LIMITER: OnceLock<Arc<KeyConcurrencyLimiter>> = OnceLock::new();

pub fn global_limiter() -> Arc<KeyConcurrencyLimiter> {
    GLOBAL_LIMITER
        .get_or_init(|| Arc::new(KeyConcurrencyLimiter::default()))
        .clone()
}

/// Holds an acquired key-concurrency slot; releases on drop.
pub struct KeyConcurrencySlot {
    pub key_id: i32,
    pub limiter: Arc<KeyConcurrencyLimiter>,
}

impl KeyConcurrencySlot {
    pub fn none() -> Self {
        Self {
            key_id: 0,
            limiter: Arc::new(KeyConcurrencyLimiter::default()),
        }
    }
    pub fn release(&mut self) {
        if self.key_id > 0 {
            self.limiter.release(self.key_id);
            self.key_id = 0;
        }
    }
}

impl Drop for KeyConcurrencySlot {
    fn drop(&mut self) {
        self.release();
    }
}

#[derive(Debug, Clone, Copy)]
pub struct KeyCapacityTarget {
    pub key_id: i32,
    pub limit: i32,
}

/// Build per-item key capacity targets (item_id -> key target) using current caches.
pub fn resolve_key_capacity_targets(
    state: &crate::state::AppState,
    items: &[GroupItem],
) -> HashMap<i32, KeyCapacityTarget> {
    let mut out = HashMap::new();
    let Ok(cache) = state.cache.read() else {
        return out;
    };
    for item in items {
        let Some(grant) = cache.channel_grants.get(&item.channel_grant_id) else {
            continue;
        };
        let Some(key) = cache.channel_keys.get(&grant.channel_key_id) else {
            continue;
        };
        if key.config.max_concurrency > 0 {
            out.insert(
                item.id,
                KeyCapacityTarget {
                    key_id: key.id,
                    limit: key.config.max_concurrency,
                },
            );
        }
    }
    out
}

fn acquire_item_slot(
    limiter: &Arc<KeyConcurrencyLimiter>,
    targets: &HashMap<i32, KeyCapacityTarget>,
    item: &GroupItem,
) -> Result<KeyConcurrencySlot, ()> {
    match targets.get(&item.id) {
        None => Ok(KeyConcurrencySlot::none()),
        Some(target) => {
            if limiter.try_acquire(target.key_id, target.limit) {
                Ok(KeyConcurrencySlot {
                    key_id: target.key_id,
                    limiter: limiter.clone(),
                })
            } else {
                Err(())
            }
        }
    }
}

pub enum PickResult {
    Picked {
        item: GroupItem,
        slot: KeyConcurrencySlot,
    },
    CapacityBlocked,
    None,
}

/// Pick a group item and atomically acquire its key concurrency slot.
pub fn pick_group_item_with_capacity(
    limiter: &Arc<KeyConcurrencyLimiter>,
    group: &Group,
    targets: &HashMap<i32, KeyCapacityTarget>,
) -> PickResult {
    match group.mode.as_str() {
        "manual" => pick_manual(group, limiter, targets),
        "load_balance" => pick_load_balance(group, limiter, targets),
        _ => pick_failover(group, limiter, targets),
    }
}

fn pick_manual(
    group: &Group,
    limiter: &Arc<KeyConcurrencyLimiter>,
    targets: &HashMap<i32, KeyCapacityTarget>,
) -> PickResult {
    let Some(active) = group.items.iter().find(|i| i.id == group.active_item_id) else {
        return PickResult::None;
    };
    if let Ok(slot) = acquire_item_slot(limiter, targets, active) {
        return PickResult::Picked {
            item: active.clone(),
            slot,
        };
    }
    for item in &group.items {
        if item.id == active.id {
            continue;
        }
        if let Ok(slot) = acquire_item_slot(limiter, targets, item) {
            return PickResult::Picked {
                item: item.clone(),
                slot,
            };
        }
    }
    PickResult::CapacityBlocked
}

fn pick_failover(
    group: &Group,
    limiter: &Arc<KeyConcurrencyLimiter>,
    targets: &HashMap<i32, KeyCapacityTarget>,
) -> PickResult {
    let mut routes = match registry().inner.lock() {
        Ok(g) => g,
        Err(_) => return PickResult::None,
    };
    let route = cleaned_route_locked(&mut routes, group);
    let now = now_millis();
    if route.affinity_until <= now {
        route.affinity_until = 0;
    }
    let mut capacity_blocked = false;

    // Affinity window: keep current member; if its capacity is full, overflow by priority.
    if route.current_item_id != 0 && route.affinity_until > now {
        if let Some(current) = item_of(group, route.current_item_id) {
            match acquire_item_slot(limiter, targets, &current) {
                Ok(slot) => return PickResult::Picked { item: current, slot },
                Err(()) => {
                    capacity_blocked = true;
                    let cooldowns = route.cooldowns.clone();
                    let probe_item_id = route.probe_item_id;
                    for item in &group.items {
                        if item.id == current.id {
                            continue;
                        }
                        let cooling = cooldowns.get(&item.id).copied().map(|d| d > now).unwrap_or(false);
                        if cooldowns.contains_key(&item.id) && cooling {
                            continue;
                        }
                        let is_expired_probe = cooldowns.contains_key(&item.id) && !cooling;
                        if is_expired_probe && probe_item_id != 0 {
                            continue;
                        }
                        match acquire_item_slot(limiter, targets, item) {
                            Ok(slot) => {
                                if is_expired_probe {
                                    route.probe_item_id = item.id;
                                    publish_route(route);
                                }
                                return PickResult::Picked { item: item.clone(), slot };
                            }
                            Err(()) => {
                                capacity_blocked = true;
                            }
                        }
                    }
                    return if capacity_blocked {
                        PickResult::CapacityBlocked
                    } else {
                        PickResult::None
                    };
                }
            }
        } else {
            route.affinity_until = 0;
        }
    }

    let mut iter_items = group.items.clone();
    for item in iter_items.drain(..) {
        if item.id == route.current_item_id {
            match acquire_item_slot(limiter, targets, &item) {
                Ok(slot) => return PickResult::Picked { item, slot },
                Err(()) => {
                    capacity_blocked = true;
                    continue;
                }
            }
        }
        let cooldown = route.cooldowns.get(&item.id).copied();
        if let Some(deadline) = cooldown {
            if deadline > now {
                continue;
            }
            if route.probe_item_id != 0 {
                continue;
            }
            match acquire_item_slot(limiter, targets, &item) {
                Ok(slot) => {
                    route.probe_item_id = item.id;
                    publish_route(route);
                    return PickResult::Picked { item, slot };
                }
                Err(()) => {
                    capacity_blocked = true;
                    continue;
                }
            }
        }
        match acquire_item_slot(limiter, targets, &item) {
            Ok(slot) => {
                if route.current_item_id != item.id {
                    route.current_item_id = item.id;
                    publish_route(route);
                }
                return PickResult::Picked { item, slot };
            }
            Err(()) => {
                capacity_blocked = true;
                continue;
            }
        }
    }
    if capacity_blocked {
        PickResult::CapacityBlocked
    } else {
        PickResult::None
    }
}

fn pick_load_balance(
    group: &Group,
    limiter: &Arc<KeyConcurrencyLimiter>,
    targets: &HashMap<i32, KeyCapacityTarget>,
) -> PickResult {
    let mut routes = match registry().inner.lock() {
        Ok(g) => g,
        Err(_) => return PickResult::None,
    };
    let route = cleaned_route_locked(&mut routes, group);
    let count = group.items.len();
    if count == 0 {
        return PickResult::None;
    }
    let now = now_millis();
    let start = if route.load_balance_next >= count {
        0
    } else {
        route.load_balance_next
    };
    let mut capacity_blocked = false;
    for offset in 0..count {
        let index = (start + offset) % count;
        let item = group.items[index].clone();
        let cooldown = route.cooldowns.get(&item.id).copied();
        if let Some(deadline) = cooldown {
            if deadline > now {
                continue;
            }
            if route.probe_item_id != 0 {
                continue;
            }
        }
        match acquire_item_slot(limiter, targets, &item) {
            Ok(slot) => {
                route.load_balance_next = (index + 1) % count;
                let is_probe = cooldown.is_some();
                if is_probe {
                    route.probe_item_id = item.id;
                }
                let changed = is_probe
                    || route.current_item_id != item.id
                    || route.affinity_until != 0
                    || route.affinity_armed;
                route.current_item_id = item.id;
                route.affinity_until = 0;
                route.affinity_armed = false;
                if changed {
                    publish_route(route);
                }
                return PickResult::Picked { item, slot };
            }
            Err(()) => {
                capacity_blocked = true;
                continue;
            }
        }
    }
    if capacity_blocked {
        PickResult::CapacityBlocked
    } else {
        PickResult::None
    }
}

/// Report a successful round: clear cooldown/probe, start affinity after a failover switch.
pub fn record_route_success(group: &Group, item_id: i32, mut policy: GroupRelayConfig) {
    if group.mode == "manual" {
        return;
    }
    policy.normalize();
    let mut routes = match registry().inner.lock() {
        Ok(g) => g,
        Err(_) => return,
    };
    let Some(route) = routes.get_mut(&group.id) else {
        return;
    };
    let now = now_millis();
    let mut changed = false;
    if route.probe_item_id == item_id {
        route.probe_item_id = 0;
        route.cooldowns.remove(&item_id);
        if group.mode == "load_balance" {
            route.current_item_id = item_id;
            route.affinity_until = 0;
            route.affinity_armed = false;
        } else if route.current_item_id == 0 || route.affinity_until <= now {
            route.current_item_id = item_id;
            route.affinity_until = 0;
        }
        changed = true;
    }
    if group.mode == "load_balance" {
        if route.current_item_id != item_id {
            route.current_item_id = item_id;
            changed = true;
        }
        if route.affinity_until != 0 || route.affinity_armed {
            route.affinity_until = 0;
            route.affinity_armed = false;
            changed = true;
        }
        if changed {
            publish_route(route);
        }
        return;
    }
    if route.current_item_id == item_id && route.affinity_armed && policy.member_affinity_seconds > 0 {
        route.affinity_armed = false;
        route.affinity_until = now + (policy.member_affinity_seconds as i64) * 1000;
        changed = true;
    }
    if changed {
        publish_route(route);
    }
}

/// Report a failed round: cool the member down once its failure budget is exhausted.
pub fn record_route_failure(
    group: &Group,
    item_id: i32,
    failures: i32,
    mut policy: GroupRelayConfig,
) -> bool {
    if group.mode == "manual" {
        return false;
    }
    policy.normalize();
    let mut routes = match registry().inner.lock() {
        Ok(g) => g,
        Err(_) => return false,
    };
    let Some(route) = routes.get_mut(&group.id) else {
        return false;
    };
    if route.probe_item_id != item_id && failures < policy.member_max_attempts {
        return false;
    }
    let now = now_millis();
    route
        .cooldowns
        .insert(item_id, now + (policy.member_cooldown_seconds as i64) * 1000);
    if route.probe_item_id == item_id {
        route.probe_item_id = 0;
    }
    if route.current_item_id == item_id {
        route.current_item_id = 0;
        route.affinity_until = 0;
        route.affinity_armed = group.mode != "load_balance";
    }
    if group.mode == "load_balance" {
        route.affinity_until = 0;
        route.affinity_armed = false;
    }
    publish_route(route);
    true
}

/// Release a probe lease when a request aborts without a verdict.
pub fn release_route_probe(group: &Group, item_id: i32) {
    let mut routes = match registry().inner.lock() {
        Ok(g) => g,
        Err(_) => return,
    };
    if let Some(route) = routes.get_mut(&group.id) {
        if route.probe_item_id == item_id {
            route.probe_item_id = 0;
            publish_route(route);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::db::models::Group;

    fn item(id: i32, grant: i32, priority: i32) -> GroupItem {
        GroupItem {
            id,
            group_id: 1,
            channel_grant_id: grant,
            priority,
            available: true,
            ..Default::default()
        }
    }

    fn group(mode: &str, items: Vec<GroupItem>) -> Group {
        group_with_id(1, mode, items)
    }

    fn group_with_id(id: i32, mode: &str, items: Vec<GroupItem>) -> Group {
        Group {
            id,
            name: "g".into(),
            match_regex: String::new(),
            mode: mode.into(),
            active_item_id: items.first().map(|i| i.id).unwrap_or(0),
            relay_config: GroupRelayConfig::defaults(),
            route_policy_mode: "custom".into(),
            items,
        }
    }

    fn limiter() -> Arc<KeyConcurrencyLimiter> {
        Arc::new(KeyConcurrencyLimiter::default())
    }

    #[test]
    fn manual_picks_active_and_ignores_cooldown() {
        let g = group("manual", vec![item(1, 11, 1), item(2, 22, 2)]);
        let lim = limiter();
        match pick_group_item_with_capacity(&lim, &g, &HashMap::new()) {
            PickResult::Picked { item, .. } => assert_eq!(item.id, 1),
            _ => panic!("expected pick"),
        }
    }

    #[test]
    fn manual_overflows_when_active_capacity_full() {
        let g = group("manual", vec![item(1, 11, 1), item(2, 22, 2)]);
        let lim = Arc::new(KeyConcurrencyLimiter::default());
        let mut targets = HashMap::new();
        targets.insert(1, KeyCapacityTarget { key_id: 100, limit: 1 });
        targets.insert(2, KeyCapacityTarget { key_id: 200, limit: 1 });
        let first = pick_group_item_with_capacity(&lim, &g, &targets);
        let PickResult::Picked { item: a, slot: slot_a } = first else { panic!("pick") };
        assert_eq!(a.id, 1);
        let second = pick_group_item_with_capacity(&lim, &g, &targets);
        let PickResult::Picked { item: b, slot: slot_b } = second else { panic!("pick2") };
        assert_eq!(b.id, 2);
        // both full -> capacity blocked
        assert!(matches!(
            pick_group_item_with_capacity(&lim, &g, &targets),
            PickResult::CapacityBlocked
        ));
        drop(slot_a);
        drop(slot_b);
        assert!(matches!(pick_group_item_with_capacity(&lim, &g, &targets), PickResult::Picked { .. }));
    }

    #[test]
    fn failover_priority_cooldown_and_probe() {
        reset_route_state(1001);
        let g = group_with_id(1001, "failover", vec![item(1, 11, 1), item(2, 22, 2)]);
        let lim = limiter();
        let r = pick_group_item_with_capacity(&lim, &g, &HashMap::new());
        let PickResult::Picked { item, .. } = r else { panic!() };
        assert_eq!(item.id, 1);
        // one failure below budget (2) does not cool
        assert!(!record_route_failure(&g, 1, 1, GroupRelayConfig::defaults()));
        // second failure cools item 1
        assert!(record_route_failure(&g, 1, 2, GroupRelayConfig::defaults()));
        let r = pick_group_item_with_capacity(&lim, &g, &HashMap::new());
        let PickResult::Picked { item, .. } = r else { panic!() };
        assert_eq!(item.id, 2);
        let st = route_state_of(&g);
        assert_eq!(st.current_item_id, 2);
        assert!(st.cooldowns.contains_key(&1));
        // affinity starts after success on the switched member
        record_route_success(&g, 2, GroupRelayConfig::defaults());
        let st = route_state_of(&g);
        assert!(st.affinity_until > now_millis());
    }

    #[test]
    fn load_balance_round_robin() {
        reset_route_state(1002);
        let g = group_with_id(1002, "load_balance", vec![item(1, 11, 1), item(2, 22, 2), item(3, 33, 3)]);
        let lim = limiter();
        let mut picked = Vec::new();
        for _ in 0..4 {
            if let PickResult::Picked { item, .. } = pick_group_item_with_capacity(&lim, &g, &HashMap::new()) {
                picked.push(item.id);
            }
        }
        assert_eq!(picked, vec![1, 2, 3, 1], "round robin picks should rotate");
    }
}
