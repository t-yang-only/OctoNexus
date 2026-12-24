//! Group operations mirroring `internal/op/group.go`, `group_nested.go`,
//! `route_policy.go`, `group_auto_group.go` and `projected_channel_auto_group.go`.

use std::collections::{HashMap, HashSet};

use chrono::Utc;

use crate::db::models::*;
use crate::schedule;
use crate::settings;
use crate::state::{AppState, ConfigCache};

pub const MAX_GROUP_NESTING_DEPTH: i32 = 8;

pub async fn refresh_cache(state: &AppState) -> Result<(), String> {
    let mut groups: Vec<Group> = sqlx::query_as("SELECT * FROM groups ORDER BY id")
        .fetch_all(&state.db)
        .await
        .map_err(|e| format!("failed to load groups: {e}"))?;
    for g in groups.iter_mut() {
        let mut items: Vec<GroupItem> =
            sqlx::query_as("SELECT * FROM group_items WHERE group_id = ? ORDER BY priority ASC, id ASC")
                .bind(g.id)
                .fetch_all(&state.db)
                .await
                .map_err(|e| format!("failed to load group items: {e}"))?;
        sort_group_items(&mut items);
        g.items = items;
        g.route_policy_mode = normalize_route_policy_mode(&g.route_policy_mode);
        if !valid_route_policy_mode(&g.route_policy_mode) {
            g.route_policy_mode = "custom".into();
        }
        g.relay_config.normalize();
    }
    let bindings: Vec<SiteChannelBinding> = sqlx::query_as("SELECT * FROM site_channel_bindings")
        .fetch_all(&state.db)
        .await
        .unwrap_or_default();
    if let Ok(mut cache) = state.cache.write() {
        cache.groups.clear();
        cache.group_names.clear();
        for g in groups {
            cache.group_names.insert(g.name.clone(), g.id);
            cache.groups.insert(g.id, g);
        }
        cache.site_bindings = bindings.into_iter().map(|b| (b.channel_id, b)).collect();
    }
    Ok(())
}

fn sort_group_items(items: &mut [GroupItem]) {
    items.sort_by(|a, b| a.priority.cmp(&b.priority).then_with(|| a.id.cmp(&b.id)));
}

pub fn normalize_route_policy_mode(mode: &str) -> String {
    let trimmed = mode.trim();
    if trimmed.is_empty() {
        "custom".to_string()
    } else {
        trimmed.to_string()
    }
}

pub fn valid_route_policy_mode(mode: &str) -> bool {
    mode == "custom" || mode == "inherit"
}

pub fn valid_group_mode(mode: &str) -> bool {
    mode == "manual" || mode == "failover" || mode == "load_balance"
}

fn group_item_child_id(item: &GroupItem) -> i32 {
    match item.child_group_id {
        Some(id) if id > 0 => id,
        _ => 0,
    }
}

pub fn list(state: &AppState) -> Vec<Group> {
    let cache = match state.cache.read() {
        Ok(c) => c,
        Err(_) => return Vec::new(),
    };
    let mut groups: Vec<Group> = cache
        .groups
        .values()
        .map(|g| group_snapshot(&cache, g))
        .collect();
    groups.sort_by(|a, b| a.name.cmp(&b.name));
    groups
}

pub fn get(state: &AppState, id: i32) -> Result<Group, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    let group = cache
        .groups
        .get(&id)
        .ok_or_else(|| "group not found".to_string())?;
    Ok(group_snapshot(&cache, group))
}

pub fn list_model(state: &AppState) -> Vec<String> {
    let cache = match state.cache.read() {
        Ok(c) => c,
        Err(_) => return Vec::new(),
    };
    let mut names: Vec<String> = cache.groups.values().map(|g| g.name.clone()).collect();
    names.sort();
    names
}

pub fn get_by_name(state: &AppState, name: &str) -> Result<Group, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    let id = cache
        .group_names
        .get(name)
        .ok_or_else(|| "group not found".to_string())?;
    let group = cache
        .groups
        .get(id)
        .ok_or_else(|| "group not found".to_string())?;
    let mut snapshot = group_snapshot(&cache, group);
    snapshot.items.retain(|i| i.available);
    Ok(snapshot)
}

pub fn fill_direct_group_item(cache: &ConfigCache, item: &mut GroupItem) -> bool {
    if item.channel_grant_id <= 0 {
        return false;
    }
    let Some(grant) = cache.channel_grants.get(&item.channel_grant_id) else {
        return false;
    };
    item.protocols = grant.protocols;
    let (Some(model), Some(key)) = (
        cache.channel_models.get(&grant.channel_model_id),
        cache.channel_keys.get(&grant.channel_key_id),
    ) else {
        return false;
    };
    item.channel_id = model.channel_id;
    item.model_name = model.name.clone();
    item.max_context_tokens = model.max_context_tokens;
    item.max_output_tokens = model.max_output_tokens;
    item.capabilities = model.capabilities.clone();
    item.key_name = key.config.name.clone();
    let Some(channel) = cache.channels.get(&model.channel_id) else {
        return false;
    };
    item.channel_name = channel.config.name.clone();
    let now = Utc::now().fixed_offset();
    let available = schedule::is_available_at(
        channel.config.enabled,
        channel.config.schedule_enabled,
        &channel.config.schedule_start,
        &channel.config.schedule_end,
        &channel.config.schedule_days,
        &channel.config.schedule_timezone,
        now,
    ) && key.config.enabled;
    item.available = available;
    available
}

fn group_has_available_leaf(
    cache: &ConfigCache,
    group_id: i32,
    visiting: &mut HashSet<i32>,
    depth: i32,
) -> bool {
    if depth > MAX_GROUP_NESTING_DEPTH || visiting.contains(&group_id) {
        return false;
    }
    let Some(group) = cache.groups.get(&group_id) else {
        return false;
    };
    visiting.insert(group_id);
    let mut found = false;
    for item in &group.items {
        let child_id = group_item_child_id(item);
        if child_id > 0 {
            if group_has_available_leaf(cache, child_id, visiting, depth + 1) {
                found = true;
                break;
            }
            continue;
        }
        let mut leaf = item.clone();
        if fill_direct_group_item(cache, &mut leaf) {
            found = true;
            break;
        }
    }
    visiting.remove(&group_id);
    found
}

fn snapshot_group_item(cache: &ConfigCache, item: &mut GroupItem, root_group_id: i32) {
    let child_id = group_item_child_id(item);
    if child_id > 0 {
        item.channel_grant_id = 0;
        let Some(child) = cache.groups.get(&child_id) else {
            item.available = false;
            return;
        };
        item.child_group_name = child.name.clone();
        let mut visiting = HashSet::new();
        if root_group_id != 0 {
            visiting.insert(root_group_id);
        }
        item.available = group_has_available_leaf(cache, child_id, &mut visiting, 1);
        return;
    }
    fill_direct_group_item(cache, item);
}

pub fn group_snapshot(cache: &ConfigCache, group: &Group) -> Group {
    let mut out = group.clone();
    out.items = group.items.clone();
    for item in out.items.iter_mut() {
        snapshot_group_item(cache, item, group.id);
    }
    out
}

/// Run-time view for relay: expand nested child groups into ordered available leaf items.
pub fn resolve_group_runtime(cache: &ConfigCache, root: &Group) -> Group {
    let mut items = root.items.clone();
    sort_group_items(&mut items);

    let mut flat: Vec<GroupItem> = Vec::with_capacity(items.len());
    let mut seen_item_ids: HashSet<i32> = HashSet::new();
    let mut seen_grant_ids: HashSet<i32> = HashSet::new();
    let mut candidate_grant_by_item_id: HashMap<i32, i32> = HashMap::new();
    let mut visiting: HashSet<i32> = HashSet::new();
    if root.id != 0 {
        visiting.insert(root.id);
    }
    for item in &items {
        let child_id = group_item_child_id(item);
        if child_id > 0 {
            collect_runtime_leaves(
                cache,
                child_id,
                1,
                &mut visiting,
                &mut seen_item_ids,
                &mut seen_grant_ids,
                &mut candidate_grant_by_item_id,
                &mut flat,
            );
            continue;
        }
        append_runtime_leaf(
            cache,
            item.clone(),
            &mut seen_item_ids,
            &mut seen_grant_ids,
            &mut candidate_grant_by_item_id,
            &mut flat,
        );
    }
    for (i, item) in flat.iter_mut().enumerate() {
        item.priority = (i + 1) as i32;
    }

    let mut out = root.clone();
    if out.mode == "manual" && out.active_item_id != 0 {
        let flat_ids: HashSet<i32> = flat.iter().filter(|i| i.id != 0).map(|i| i.id).collect();
        for item in &items {
            if item.id != out.active_item_id {
                continue;
            }
            let child_id = group_item_child_id(item);
            if child_id > 0 {
                let mut remapped = 0;
                if let Some(leaf_id) = resolve_child_active_leaf(cache, child_id, 1, &mut visiting) {
                    remapped = leaf_id;
                    if !flat_ids.contains(&leaf_id) {
                        if let Some(grant_id) = candidate_grant_by_item_id.get(&leaf_id) {
                            for leaf in &flat {
                                if leaf.channel_grant_id == *grant_id {
                                    remapped = leaf.id;
                                    break;
                                }
                            }
                        }
                    }
                }
                out.active_item_id = remapped;
            }
            break;
        }
    }
    out.items = flat;
    out
}

pub fn get_by_name_for_relay(state: &AppState, name: &str) -> Result<Group, String> {
    let cache = state.cache.read().map_err(|e| e.to_string())?;
    let id = cache
        .group_names
        .get(name)
        .ok_or_else(|| "group not found".to_string())?;
    let group = cache
        .groups
        .get(id)
        .ok_or_else(|| "group not found".to_string())?;
    Ok(resolve_group_runtime(&cache, group))
}

#[allow(clippy::too_many_arguments)]
fn collect_runtime_leaves(
    cache: &ConfigCache,
    group_id: i32,
    depth: i32,
    visiting: &mut HashSet<i32>,
    seen_item_ids: &mut HashSet<i32>,
    seen_grant_ids: &mut HashSet<i32>,
    candidate_grant_by_item_id: &mut HashMap<i32, i32>,
    out: &mut Vec<GroupItem>,
) {
    if depth > MAX_GROUP_NESTING_DEPTH || visiting.contains(&group_id) {
        return;
    }
    let Some(group) = cache.groups.get(&group_id) else {
        return;
    };
    visiting.insert(group_id);
    let mut items = group.items.clone();
    sort_group_items(&mut items);
    for item in items {
        let child_id = group_item_child_id(&item);
        if child_id > 0 {
            collect_runtime_leaves(
                cache,
                child_id,
                depth + 1,
                visiting,
                seen_item_ids,
                seen_grant_ids,
                candidate_grant_by_item_id,
                out,
            );
            continue;
        }
        append_runtime_leaf(
            cache,
            item,
            seen_item_ids,
            seen_grant_ids,
            candidate_grant_by_item_id,
            out,
        );
    }
    visiting.remove(&group_id);
}

fn append_runtime_leaf(
    cache: &ConfigCache,
    item: GroupItem,
    seen_item_ids: &mut HashSet<i32>,
    seen_grant_ids: &mut HashSet<i32>,
    candidate_grant_by_item_id: &mut HashMap<i32, i32>,
    out: &mut Vec<GroupItem>,
) {
    if item.channel_grant_id <= 0 {
        return;
    }
    let mut leaf = item;
    leaf.child_group_id = None;
    leaf.child_group_name.clear();
    if !fill_direct_group_item(cache, &mut leaf) {
        return;
    }
    if leaf.id != 0 {
        candidate_grant_by_item_id.insert(leaf.id, leaf.channel_grant_id);
        if seen_item_ids.contains(&leaf.id) {
            return;
        }
    }
    if seen_grant_ids.contains(&leaf.channel_grant_id) {
        return;
    }
    if leaf.id != 0 {
        seen_item_ids.insert(leaf.id);
    }
    seen_grant_ids.insert(leaf.channel_grant_id);
    out.push(leaf);
}

fn resolve_child_active_leaf(
    cache: &ConfigCache,
    group_id: i32,
    depth: i32,
    visiting: &mut HashSet<i32>,
) -> Option<i32> {
    if depth > MAX_GROUP_NESTING_DEPTH || visiting.contains(&group_id) {
        return None;
    }
    let group = cache.groups.get(&group_id)?;
    visiting.insert(group_id);
    let mut items = group.items.clone();
    sort_group_items(&mut items);
    if group.mode == "manual" && group.active_item_id != 0 {
        for item in &items {
            if item.id != group.active_item_id {
                continue;
            }
            let child_id = group_item_child_id(item);
            if child_id > 0 {
                if let Some(leaf_id) = resolve_child_active_leaf(cache, child_id, depth + 1, visiting) {
                    visiting.remove(&group_id);
                    return Some(leaf_id);
                }
            } else if item.channel_grant_id > 0 {
                let mut leaf = item.clone();
                if fill_direct_group_item(cache, &mut leaf) {
                    visiting.remove(&group_id);
                    return Some(leaf.id);
                }
            }
            break;
        }
    }
    let result = first_available_leaf_in_items(cache, &items, depth, visiting);
    visiting.remove(&group_id);
    result
}

fn first_available_leaf_in_items(
    cache: &ConfigCache,
    items: &[GroupItem],
    depth: i32,
    visiting: &mut HashSet<i32>,
) -> Option<i32> {
    for item in items {
        let child_id = group_item_child_id(item);
        if child_id > 0 {
            if let Some(leaf_id) = first_available_leaf(cache, child_id, depth + 1, visiting) {
                return Some(leaf_id);
            }
            continue;
        }
        if item.channel_grant_id <= 0 {
            continue;
        }
        let mut leaf = item.clone();
        if fill_direct_group_item(cache, &mut leaf) {
            return Some(leaf.id);
        }
    }
    None
}

fn first_available_leaf(
    cache: &ConfigCache,
    group_id: i32,
    depth: i32,
    visiting: &mut HashSet<i32>,
) -> Option<i32> {
    if depth > MAX_GROUP_NESTING_DEPTH || visiting.contains(&group_id) {
        return None;
    }
    let group = cache.groups.get(&group_id)?;
    visiting.insert(group_id);
    let mut items = group.items.clone();
    sort_group_items(&mut items);
    let result = first_available_leaf_in_items(cache, &items, depth, visiting);
    visiting.remove(&group_id);
    result
}

// ---------------------------------------------------------------------------
// Create / update / delete
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, serde::Deserialize)]
pub struct GroupItemInput {
    #[serde(default)]
    pub channel_grant_id: i32,
    #[serde(default)]
    pub child_group_id: i32,
}

#[derive(Debug, Clone, Default, serde::Deserialize)]
pub struct GroupCreateRequest {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub match_regex: Option<String>,
    #[serde(default)]
    pub mode: Option<String>,
    #[serde(default)]
    pub relay_config: GroupRelayConfig,
    #[serde(default)]
    pub route_policy_mode: Option<String>,
    #[serde(default)]
    pub items: Vec<GroupItemInput>,
}

#[derive(Debug, Clone, Default, serde::Deserialize)]
pub struct GroupUpdateRequest {
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub match_regex: Option<String>,
    #[serde(default)]
    pub mode: Option<String>,
    #[serde(default)]
    pub relay_config: Option<GroupRelayConfig>,
    #[serde(default)]
    pub route_policy_mode: Option<String>,
    #[serde(default)]
    pub items: Option<Vec<GroupItemInput>>,
    #[serde(default)]
    pub active_item_id: Option<i32>,
}

async fn prepare_group_items(
    pool: &sqlx::SqlitePool,
    requested: &[GroupItemInput],
) -> Result<Vec<GroupItem>, String> {
    let mut items = Vec::with_capacity(requested.len());
    let mut seen_grants = HashSet::new();
    let mut seen_children = HashSet::new();
    for (i, input) in requested.iter().enumerate() {
        let index = i + 1;
        if input.channel_grant_id < 0 || input.child_group_id < 0 {
            return Err(format!("group item {index} has invalid reference id"));
        }
        let has_grant = input.channel_grant_id > 0;
        let has_child = input.child_group_id > 0;
        if has_grant && has_child {
            return Err(format!(
                "group item {index} must reference either channel_grant_id or child_group_id, not both"
            ));
        }
        if !has_grant && !has_child {
            return Err(format!(
                "group item {index} must reference a channel grant or a child group"
            ));
        }
        let mut item = GroupItem {
            priority: index as i32,
            ..Default::default()
        };
        if has_child {
            let child_id = input.child_group_id;
            if !seen_children.insert(child_id) {
                return Err(format!("duplicate child group {child_id} in group items"));
            }
            item.child_group_id = Some(child_id);
            items.push(item);
            continue;
        }
        if !seen_grants.insert(input.channel_grant_id) {
            return Err(format!(
                "duplicate channel grant {} in group items",
                input.channel_grant_id
            ));
        }
        let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM channel_grants WHERE id = ?")
            .bind(input.channel_grant_id)
            .fetch_one(pool)
            .await
            .map_err(|e| format!("failed to inspect channel grant {}: {e}", input.channel_grant_id))?;
        if count == 0 {
            return Err(format!("channel grant {} not found", input.channel_grant_id));
        }
        item.channel_grant_id = input.channel_grant_id;
        items.push(item);
    }
    Ok(items)
}

fn validate_group_nesting_with_cache(
    cache: &ConfigCache,
    group_id: i32,
    proposed: &[GroupItem],
) -> Result<(), String> {
    #[allow(clippy::too_many_arguments)]
    fn walk(
        cache: &ConfigCache,
        proposed: &[GroupItem],
        group_id: i32,
        owner_id: i32,
        items: &[GroupItem],
        depth: i32,
        visiting: &mut HashSet<i32>,
    ) -> Result<(), String> {
        if depth > MAX_GROUP_NESTING_DEPTH {
            return Err(format!(
                "group nesting depth exceeds limit {MAX_GROUP_NESTING_DEPTH}"
            ));
        }
        for item in items {
            let child_id = group_item_child_id(item);
            if child_id == 0 {
                continue;
            }
            if child_id == owner_id && group_id != 0 && owner_id == group_id {
                return Err("group cannot reference itself".into());
            }
            if child_id == owner_id || (group_id != 0 && child_id == group_id) {
                return Err(format!("group reference cycle detected on group {child_id}"));
            }
            if visiting.contains(&child_id) {
                return Err(format!("group reference cycle detected on group {child_id}"));
            }
            let child_items = if group_id != 0 && child_id == group_id {
                proposed.to_vec()
            } else if let Some(child) = cache.groups.get(&child_id) {
                child.items.clone()
            } else {
                return Err(format!("child group {child_id} not found"));
            };
            if depth + 1 > MAX_GROUP_NESTING_DEPTH {
                return Err(format!(
                    "group nesting depth exceeds limit {MAX_GROUP_NESTING_DEPTH}"
                ));
            }
            visiting.insert(child_id);
            let result = walk(cache, proposed, group_id, child_id, &child_items, depth + 1, visiting);
            visiting.remove(&child_id);
            result?;
        }
        Ok(())
    }
    let mut visiting = HashSet::new();
    if group_id != 0 {
        visiting.insert(group_id);
    }
    walk(cache, proposed, group_id, group_id, proposed, 0, &mut visiting)
}

/// Validate nesting with DB fallback for groups not yet in cache (used during fresh cache loads).
async fn validate_group_nesting_db(
    pool: &sqlx::SqlitePool,
    groups: &HashMap<i32, Group>,
    group_id: i32,
    proposed: &[GroupItem],
) -> Result<(), String> {
    let cache = ConfigCache {
        groups: groups.clone(),
        ..Default::default()
    };
    // Fast path: all references resolvable in cache.
    if let Ok(()) = validate_group_nesting_with_cache(&cache, group_id, proposed) {
        return Ok(());
    }
    // Fall back: verify existence of unknown child groups in DB.
    for item in proposed {
        let child_id = group_item_child_id(item);
        if child_id > 0 && !groups.contains_key(&child_id) {
            let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM groups WHERE id = ?")
                .bind(child_id)
                .fetch_one(pool)
                .await
                .map_err(|e| e.to_string())?;
            if count == 0 {
                return Err(format!("child group {child_id} not found"));
            }
        }
    }
    validate_group_nesting_with_cache(&cache, group_id, proposed)
}

async fn sync_group_items(
    tx: &mut sqlx::Transaction<'_, sqlx::Sqlite>,
    group_id: i32,
    requested: &[GroupItem],
) -> Result<(), String> {
    let existing: Vec<GroupItem> =
        sqlx::query_as("SELECT * FROM group_items WHERE group_id = ? ORDER BY priority ASC, id ASC")
            .bind(group_id)
            .fetch_all(&mut **tx)
            .await
            .map_err(|e| format!("failed to load group items: {e}"))?;
    let mut existing_by_grant: HashMap<i32, GroupItem> = HashMap::new();
    let mut existing_by_child: HashMap<i32, GroupItem> = HashMap::new();
    for item in existing {
        let child_id = group_item_child_id(&item);
        if child_id > 0 {
            existing_by_child.insert(child_id, item);
        } else if item.channel_grant_id > 0 {
            existing_by_grant.insert(item.channel_grant_id, item);
        }
    }
    for (priority, req) in requested.iter().enumerate() {
        let child_id = group_item_child_id(req);
        let current = if child_id > 0 {
            existing_by_child.remove(&child_id)
        } else {
            existing_by_grant.remove(&req.channel_grant_id)
        };
        match current {
            Some(cur) => {
                let new_priority = (priority + 1) as i32;
                if cur.priority != new_priority {
                    sqlx::query("UPDATE group_items SET priority = ? WHERE id = ?")
                        .bind(new_priority)
                        .bind(cur.id)
                        .execute(&mut **tx)
                        .await
                        .map_err(|e| format!("failed to update group item: {e}"))?;
                }
            }
            None => {
                sqlx::query("INSERT INTO group_items(group_id, channel_grant_id, child_group_id, priority) VALUES (?, ?, ?, ?)")
                    .bind(group_id)
                    .bind(req.channel_grant_id)
                    .bind(req.child_group_id)
                    .bind((priority + 1) as i32)
                    .execute(&mut **tx)
                    .await
                    .map_err(|e| format!("failed to create group item: {e}"))?;
            }
        }
    }
    let mut deleted_ids: Vec<i32> = existing_by_grant.values().map(|i| i.id).collect();
    deleted_ids.extend(existing_by_child.values().map(|i| i.id));
    if deleted_ids.is_empty() {
        return Ok(());
    }
    for id in &deleted_ids {
        sqlx::query("UPDATE groups SET active_item_id = 0 WHERE id = ? AND active_item_id = ?")
            .bind(group_id)
            .bind(id)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to clear active item: {e}"))?;
    }
    for id in deleted_ids {
        sqlx::query("DELETE FROM group_items WHERE id = ?")
            .bind(id)
            .execute(&mut **tx)
            .await
            .map_err(|e| format!("failed to delete group items: {e}"))?;
    }
    Ok(())
}

pub async fn create(state: &AppState, req: &GroupCreateRequest) -> Result<Group, String> {
    let name = req.name.trim().to_string();
    if name.is_empty() {
        return Err("group name is required".into());
    }
    let items = prepare_group_items(&state.db, &req.items).await?;
    let groups_snapshot = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        cache.groups.clone()
    };
    validate_group_nesting_db(&state.db, &groups_snapshot, 0, &items).await?;
    let mut mode = req.mode.clone().unwrap_or_default();
    if mode.is_empty() {
        mode = "manual".into();
    }
    if !valid_group_mode(&mode) {
        return Err("invalid group relay mode".into());
    }
    let route_policy_mode = normalize_route_policy_mode(req.route_policy_mode.as_deref().unwrap_or(""));
    if !valid_route_policy_mode(&route_policy_mode) {
        return Err("invalid group route policy mode".into());
    }
    let mut relay_config = req.relay_config.clone();
    relay_config.normalize();
    let match_regex = req.match_regex.as_deref().unwrap_or("").trim().to_string();

    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    let id: i64 = sqlx::query_scalar(
        "INSERT INTO groups(name, mode, active_item_id, relay_config, match_regex, route_policy_mode) VALUES (?, ?, 0, ?, ?, ?) RETURNING id",
    )
    .bind(&name)
    .bind(&mode)
    .bind(serde_json::to_string(&relay_config).unwrap_or_else(|_| "{}".into()))
    .bind(&match_regex)
    .bind(&route_policy_mode)
    .fetch_one(&mut *tx)
    .await
    .map_err(|e| e.to_string())?;
    sync_group_items(&mut tx, id as i32, &items).await?;
    tx.commit().await.map_err(|e| e.to_string())?;

    let mut group = Group {
        id: id as i32,
        name: name.clone(),
        match_regex,
        mode,
        active_item_id: 0,
        relay_config,
        route_policy_mode,
        items: Vec::new(),
    };
    let mut stored_items: Vec<GroupItem> =
        sqlx::query_as("SELECT * FROM group_items WHERE group_id = ? ORDER BY priority ASC, id ASC")
            .bind(group.id)
            .fetch_all(&state.db)
            .await
            .unwrap_or_default();
    sort_group_items(&mut stored_items);
    group.items = stored_items;
    {
        let mut cache = state.cache.write().map_err(|e| e.to_string())?;
        cache.group_names.insert(group.name.clone(), group.id);
        cache.groups.insert(group.id, group.clone());
        Ok(group_snapshot(&cache, &group))
    }
}

pub async fn update(
    state: &AppState,
    id: i32,
    req: &GroupUpdateRequest,
) -> Result<Group, String> {
    let (old_group, old_name) = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        let g = cache
            .groups
            .get(&id)
            .cloned()
            .ok_or_else(|| "group not found".to_string())?;
        let name = g.name.clone(); (g, name)
    };
    let mut new_name = old_group.name.clone();
    let mut new_mode = old_group.mode.clone();
    let mut new_route_mode = old_group.route_policy_mode.clone();
    let mut new_regex = old_group.match_regex.clone();
    let mut new_relay = old_group.relay_config.clone();

    if let Some(name) = &req.name {
        let trimmed = name.trim().to_string();
        if trimmed.is_empty() {
            return Err("group name is required".into());
        }
        new_name = trimmed;
    }
    if let Some(mode) = &req.mode {
        let m = if mode.is_empty() {
            "manual".to_string()
        } else {
            mode.clone()
        };
        if !valid_group_mode(&m) {
            return Err("invalid group relay mode".into());
        }
        new_mode = m;
    }
    if let Some(mode) = &req.route_policy_mode {
        let m = normalize_route_policy_mode(mode);
        if !valid_route_policy_mode(&m) {
            return Err("invalid group route policy mode".into());
        }
        new_route_mode = m;
    }
    if let Some(regex) = &req.match_regex {
        new_regex = regex.trim().to_string();
    }
    if let Some(cfg) = &req.relay_config {
        let mut c = cfg.clone();
        c.normalize();
        new_relay = c;
    }

    let requested_items = match &req.items {
        Some(items) => Some(prepare_group_items(&state.db, items).await?),
        None => None,
    };

    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    sqlx::query("UPDATE groups SET name = ?, mode = ?, match_regex = ?, route_policy_mode = ?, relay_config = ? WHERE id = ?")
        .bind(&new_name)
        .bind(&new_mode)
        .bind(&new_regex)
        .bind(&new_route_mode)
        .bind(serde_json::to_string(&new_relay).unwrap_or_else(|_| "{}".into()))
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| format!("failed to update group: {e}"))?;
    if let Some(items) = &requested_items {
        let groups_snapshot = {
            let cache = state.cache.read().map_err(|e| e.to_string())?;
            cache.groups.clone()
        };
        validate_group_nesting_db(&state.db, &groups_snapshot, id, items).await?;
        sync_group_items(&mut tx, id, items).await?;
    }
    tx.commit().await.map_err(|e| e.to_string())?;

    let mut items: Vec<GroupItem> =
        sqlx::query_as("SELECT * FROM group_items WHERE group_id = ? ORDER BY priority ASC, id ASC")
            .bind(id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| e.to_string())?;
    sort_group_items(&mut items);
    let mut active_item_id = old_group.active_item_id;
    if active_item_id != 0 && !items.iter().any(|i| i.id == active_item_id) {
        sqlx::query("UPDATE groups SET active_item_id = 0 WHERE id = ?")
            .bind(id)
            .execute(&state.db)
            .await
            .map_err(|e| format!("failed to clear active item: {e}"))?;
        active_item_id = 0;
    }
    if let Some(requested_active) = req.active_item_id {
        if requested_active != 0 && !items.iter().any(|i| i.id == requested_active) {
            return Err("group item not found".into());
        }
        sqlx::query("UPDATE groups SET active_item_id = ? WHERE id = ?")
            .bind(requested_active)
            .bind(id)
            .execute(&state.db)
            .await
            .map_err(|e| format!("failed to update active item: {e}"))?;
        active_item_id = requested_active;
    }

    let group = Group {
        id,
        name: new_name,
        match_regex: new_regex,
        mode: new_mode,
        active_item_id,
        relay_config: new_relay,
        route_policy_mode: new_route_mode,
        items,
    };
    let mut cache = state.cache.write().map_err(|e| e.to_string())?;
    cache.group_names.insert(group.name.clone(), group.id);
    if old_name != group.name {
        cache.group_names.remove(&old_name);
    }
    cache.groups.insert(group.id, group.clone());
    Ok(group_snapshot(&cache, &group))
}

pub async fn delete(state: &AppState, id: i32) -> Result<(), String> {
    let (name, _) = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        let g = cache
            .groups
            .get(&id)
            .cloned()
            .ok_or_else(|| "group not found".to_string())?;
        (g.name.clone(), g)
    };
    let referencing: Vec<GroupItem> =
        sqlx::query_as("SELECT * FROM group_items WHERE child_group_id = ?")
            .bind(id)
            .fetch_all(&state.db)
            .await
            .map_err(|e| format!("failed to load referencing group items: {e}"))?;
    let referencing_ids: Vec<i32> = referencing.iter().map(|i| i.id).collect();
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    for ref_id in &referencing_ids {
        sqlx::query("UPDATE groups SET active_item_id = 0 WHERE active_item_id = ?")
            .bind(ref_id)
            .execute(&mut *tx)
            .await
            .map_err(|e| format!("failed to clear active items: {e}"))?;
    }
    for item in &referencing {
        sqlx::query("DELETE FROM group_items WHERE id = ?")
            .bind(item.id)
            .execute(&mut *tx)
            .await
            .map_err(|e| format!("failed to delete referencing group items: {e}"))?;
    }
    sqlx::query("DELETE FROM group_items WHERE group_id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| format!("failed to delete group items: {e}"))?;
    sqlx::query("DELETE FROM groups WHERE id = ?")
        .bind(id)
        .execute(&mut *tx)
        .await
        .map_err(|e| format!("failed to delete group: {e}"))?;
    tx.commit().await.map_err(|e| e.to_string())?;

    let mut cache = state.cache.write().map_err(|e| e.to_string())?;
    cache.groups.remove(&id);
    cache.group_names.remove(&name);
    let mut removed_by_group: HashMap<i32, HashSet<i32>> = HashMap::new();
    for item in &referencing {
        removed_by_group.entry(item.group_id).or_default().insert(item.id);
    }
    for (group_id, removed_ids) in removed_by_group {
        if group_id == id {
            continue;
        }
        if let Some(cached) = cache.groups.get_mut(&group_id) {
            cached.items.retain(|item| !removed_ids.contains(&item.id));
            if removed_ids.contains(&cached.active_item_id) {
                cached.active_item_id = 0;
            }
        }
    }
    Ok(())
}

// ---------------------------------------------------------------------------
// Route policy
// ---------------------------------------------------------------------------

pub fn route_policy_defaults(state: &AppState) -> GroupRelayConfig {
    let mut config = GroupRelayConfig::defaults();
    if let Ok(raw) = state.setting_get_string(settings::KEY_ROUTE_POLICY_DEFAULTS) {
        if let Some(parsed) = settings::parse_route_policy_defaults(&raw) {
            config = parsed;
        }
    }
    config.normalize();
    config
}

pub fn resolve_route_policy(
    state: &AppState,
    group: Option<&Group>,
    channel: Option<&Channel>,
) -> GroupRelayConfig {
    let Some(group) = group else {
        return route_policy_defaults(state);
    };
    let mode = normalize_route_policy_mode(&group.route_policy_mode);
    if mode == "inherit" {
        let mut config = route_policy_defaults(state);
        if let Some(ch) = channel {
            if !is_route_policy_empty(&ch.config.route_policy) {
                config = ch.config.route_policy.apply(config);
            }
        }
        config.normalize();
        return config;
    }
    let mut config = group.relay_config.clone();
    config.normalize();
    config
}

fn is_route_policy_empty(p: &RoutePolicy) -> bool {
    p.member_max_attempts.is_none()
        && p.member_retry_interval_seconds.is_none()
        && p.member_non_stream_response_timeout_seconds.is_none()
        && p.member_stream_first_event_timeout_seconds.is_none()
        && p.member_cooldown_seconds.is_none()
        && p.member_affinity_seconds.is_none()
        && p.max_total_attempts.is_none()
}

// ---------------------------------------------------------------------------
// Auto grouping (#105: match_regex evaluated first when non-empty)
// ---------------------------------------------------------------------------

pub fn global_auto_group_mode(state: &AppState) -> i32 {
    let value = state
        .setting_get_string(settings::KEY_PROJECTED_CHANNEL_AUTO_GROUP_ENABLED)
        .unwrap_or_else(|_| "0".into());
    settings::parse_auto_group_setting_value(&value).unwrap_or(0)
}

pub fn effective_projected_channel_auto_group(state: &AppState, channel: &Channel) -> i32 {
    let global = global_auto_group_mode(state);
    if global != 0 {
        global
    } else {
        channel.config.auto_group
    }
}

pub fn channel_grant_ids_by_model(cache: &ConfigCache, channel_id: i32) -> HashMap<String, Vec<i32>> {
    let mut result: HashMap<String, Vec<i32>> = HashMap::new();
    if channel_id <= 0 {
        return result;
    }
    for grant in cache.channel_grants.values() {
        let Some(model) = cache.channel_models.get(&grant.channel_model_id) else {
            continue;
        };
        if model.channel_id != channel_id {
            continue;
        }
        let name = model.name.trim().to_string();
        if name.is_empty() {
            continue;
        }
        result.entry(name).or_default().push(grant.id);
    }
    for ids in result.values_mut() {
        ids.sort();
    }
    result
}

pub fn match_auto_group_model_names(
    group: &Group,
    auto_group: i32,
    model_names: &[String],
) -> Vec<String> {
    let mut matched = Vec::new();
    let regex = group.match_regex.trim();
    if !regex.is_empty() {
        let Ok(re) = fancy_regex::Regex::new(regex) else {
            return matched;
        };
        for name in model_names {
            if re.is_match(name).unwrap_or(false) {
                matched.push(name.clone());
            }
        }
        return matched;
    }
    match auto_group {
        2 => {
            // Exact (case-insensitive against group name)
            for name in model_names {
                if name.eq_ignore_ascii_case(&group.name) {
                    matched.push(name.clone());
                }
            }
        }
        1 => {
            // Fuzzy: group name substring
            let group_name = group.name.trim().to_ascii_lowercase();
            if group_name.is_empty() {
                return matched;
            }
            for name in model_names {
                if name.to_ascii_lowercase().contains(&group_name) {
                    matched.push(name.clone());
                }
            }
        }
        3 => {
            // Regex mode without match_regex mirrors Go: falls back to equal fold.
            for name in model_names {
                if name.eq_ignore_ascii_case(&group.name) {
                    matched.push(name.clone());
                }
            }
        }
        _ => {}
    }
    matched
}

async fn add_group_items_for_channel_grants(
    state: &AppState,
    group_id: i32,
    grant_ids: &[i32],
) -> Result<bool, String> {
    if grant_ids.is_empty() {
        return Ok(false);
    }
    let mut added = false;
    let mut tx = state.db.begin().await.map_err(|e| e.to_string())?;
    let existing: Vec<GroupItem> =
        sqlx::query_as("SELECT * FROM group_items WHERE group_id = ?")
            .bind(group_id)
            .fetch_all(&mut *tx)
            .await
            .map_err(|e| format!("failed to load group items: {e}"))?;
    let mut seen: HashSet<i32> = existing.iter().map(|i| i.channel_grant_id).collect();
    let mut max_priority = existing.iter().map(|i| i.priority).max().unwrap_or(0);
    let existing_grants: HashSet<i32> = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        cache.channel_grants.keys().copied().collect()
    };
    for gid in grant_ids {
        if *gid <= 0 || seen.contains(gid) || !existing_grants.contains(gid) {
            continue;
        }
        seen.insert(*gid);
        max_priority += 1;
        sqlx::query("INSERT INTO group_items(group_id, channel_grant_id, child_group_id, priority) VALUES (?, ?, NULL, ?)")
            .bind(group_id)
            .bind(gid)
            .bind(max_priority)
            .execute(&mut *tx)
            .await
            .map_err(|e| format!("failed to create group item: {e}"))?;
        added = true;
    }
    tx.commit().await.map_err(|e| e.to_string())?;
    Ok(added)
}

/// Append matching channel grants into matching groups. Returns true when changed.
pub async fn channel_auto_group_with_mode(
    state: &AppState,
    channel_id: i32,
    auto_group: i32,
) -> Result<bool, String> {
    if auto_group == 0 {
        return Ok(false);
    }
    let (grants_by_model, groups) = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        let grants = channel_grant_ids_by_model(&cache, channel_id);
        let mut groups: Vec<Group> = cache.groups.values().cloned().collect();
        groups.sort_by_key(|g| g.id);
        (grants, groups)
    };
    if grants_by_model.is_empty() {
        return Ok(false);
    }
    let mut model_names: Vec<String> = grants_by_model.keys().cloned().collect();
    model_names.sort();

    let mut changed = false;
    for group in &groups {
        let matched = match_auto_group_model_names(group, auto_group, &model_names);
        if matched.is_empty() {
            continue;
        }
        let mut grant_ids = Vec::new();
        for name in &matched {
            if let Some(ids) = grants_by_model.get(name) {
                grant_ids.extend(ids.iter().copied());
            }
        }
        if add_group_items_for_channel_grants(state, group.id, &grant_ids).await? {
            changed = true;
        }
    }
    if changed {
        refresh_cache(state).await?;
    }
    Ok(changed)
}

/// Run auto grouping for target channels (all when empty).
pub async fn run_group_auto_group(
    state: &AppState,
    channel_ids: Option<&[i32]>,
) -> Result<(), String> {
    let (target_ids, managed_ids) = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        let mut targets: Vec<i32> = match channel_ids {
            Some(ids) if !ids.is_empty() => {
                let mut out = Vec::new();
                for id in ids {
                    if !cache.channels.contains_key(id) {
                        return Err(format!("channel not found: {id}"));
                    }
                    out.push(*id);
                }
                out
            }
            _ => cache.channels.keys().copied().collect(),
        };
        targets.sort();
        targets.dedup();
        (targets, Vec::<i32>::new())
    };
    let _ = managed_ids;
    let managed_bindings: HashSet<i32> = match sqlx::query_scalar::<_, i32>(
        "SELECT channel_id FROM site_channel_bindings",
    )
    .fetch_all(&state.db)
    .await
    {
        Ok(ids) => ids.into_iter().collect(),
        Err(_) => HashSet::new(),
    };
    let global_mode = global_auto_group_mode(state);
    for id in target_ids {
        let channel = {
            let cache = state.cache.read().map_err(|e| e.to_string())?;
            cache.channels.get(&id).cloned()
        };
        let Some(channel) = channel else {
            continue;
        };
        let mut mode = channel.config.auto_group;
        if managed_bindings.contains(&id) && global_mode != 0 {
            mode = global_mode;
        }
        if mode == 0 {
            continue;
        }
        channel_auto_group_with_mode(state, id, mode).await?;
    }
    Ok(())
}

pub async fn auto_group_all_projected_channels(state: &AppState) -> Result<(), String> {
    let mode = global_auto_group_mode(state);
    if mode == 0 {
        return Ok(());
    }
    let channel_ids: Vec<i32> = sqlx::query_scalar("SELECT channel_id FROM site_channel_bindings")
        .fetch_all(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    for id in channel_ids {
        channel_auto_group_with_mode(state, id, mode).await?;
    }
    Ok(())
}

// ---------------------------------------------------------------------------
// GroupAutoGroupConfig DTOs & operations
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, Default, serde::Serialize)]
pub struct GroupAutoGroupSource {
    pub channel_id: i32,
    pub channel_name: String,
    pub enabled: bool,
    pub managed: bool,
    pub auto_group: i32,
    pub effective_auto_group: i32,
    pub global_override: bool,
    pub model_count: usize,
    pub models: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub site_id: Option<i32>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub site_name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub site_account_id: Option<i32>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub site_account_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub site_group_key: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub site_group_name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub endpoint_type: String,
}

#[derive(Debug, Clone, Default, serde::Serialize)]
pub struct GroupAutoGroupConfig {
    pub projected_global_auto_group: i32,
    pub sources: Vec<GroupAutoGroupSource>,
}

#[derive(Debug, Clone, Default, serde::Deserialize)]
pub struct GroupAutoGroupSourceUpdateRequest {
    #[serde(default)]
    pub channel_id: i32,
    #[serde(default)]
    pub auto_group: Option<i32>,
}

#[derive(Debug, Clone, Default, serde::Deserialize)]
pub struct GroupAutoGroupConfigUpdateRequest {
    #[serde(default)]
    pub projected_global_auto_group: Option<i32>,
    #[serde(default)]
    pub items: Vec<GroupAutoGroupSourceUpdateRequest>,
    #[serde(default)]
    pub run_now: bool,
}

fn channel_auto_group_model_names(cache: &ConfigCache, channel_id: i32) -> Vec<String> {
    let mut names: Vec<String> = cache
        .channel_models
        .values()
        .filter(|m| m.channel_id == channel_id)
        .map(|m| m.name.trim().to_string())
        .filter(|n| !n.is_empty())
        .collect();
    names.sort();
    names
}

fn channel_endpoint_type(cache: &ConfigCache, channel_id: i32) -> String {
    let mut protocols = 0i32;
    for grant in cache.channel_grants.values() {
        if let Some(model) = cache.channel_models.get(&grant.channel_model_id) {
            if model.channel_id == channel_id {
                protocols |= grant.protocols;
            }
        }
    }
    if protocols & PROTOCOL_ANTHROPIC_MESSAGE as i32 != 0 {
        "anthropic".into()
    } else if protocols & PROTOCOL_OPENAI_RESPONSE as i32 != 0 {
        "openai_response".into()
    } else if protocols & PROTOCOL_OPENAI_CHAT_COMPLETION as i32 != 0 {
        "openai_chat".into()
    } else {
        String::new()
    }
}

pub async fn auto_group_config_get(state: &AppState) -> Result<GroupAutoGroupConfig, String> {
    let bindings: HashMap<i32, SiteChannelBinding> = {
        let rows: Vec<SiteChannelBinding> =
            sqlx::query_as("SELECT * FROM site_channel_bindings")
                .fetch_all(&state.db)
                .await
                .map_err(|e| e.to_string())?;
        rows.into_iter().map(|b| (b.channel_id, b)).collect()
    };
    let global_mode = global_auto_group_mode(state);
    type SourceBase = (i32, Vec<String>, i32, String);
    let (channels, sources_base): (Vec<Channel>, Vec<SourceBase>) = {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        let mut ids: Vec<i32> = cache.channels.keys().copied().collect();
        ids.sort();
        let mut base = Vec::new();
        let mut chs = Vec::new();
        for id in ids {
            let Some(ch) = cache.channels.get(&id) else {
                continue;
            };
            chs.push(ch.clone());
            base.push((
                id,
                channel_auto_group_model_names(&cache, id),
                ch.config.auto_group,
                channel_endpoint_type(&cache, id),
            ));
        }
        (chs, base)
    };
    let mut sources = Vec::with_capacity(channels.len());
    for ((id, models, auto_group, endpoint), ch) in sources_base.into_iter().zip(channels.iter()) {
        let binding = bindings.get(&id);
        let managed = binding.is_some();
        let global_override = managed && global_mode != 0;
        let effective = if global_override { global_mode } else { auto_group };
        let mut source = GroupAutoGroupSource {
            channel_id: id,
            channel_name: ch.config.name.clone(),
            enabled: ch.config.enabled,
            managed,
            auto_group,
            effective_auto_group: effective,
            global_override,
            model_count: models.len(),
            models,
            endpoint_type: endpoint,
            ..Default::default()
        };
        if let Some(binding) = binding {
            source.site_id = Some(binding.site_id);
            source.site_account_id = Some(binding.site_account_id);
            let base_group_key = binding
                .group_key
                .split_once('|')
                .map(|(g, _)| g.to_string())
                .unwrap_or_else(|| binding.group_key.clone());
            source.site_group_key = base_group_key.clone();
            source.site_group_name = base_group_key.clone();
            let site_row: Option<(String,)> = sqlx::query_as("SELECT name FROM sites WHERE id = ?")
                .bind(binding.site_id)
                .fetch_optional(&state.db)
                .await
                .ok()
                .flatten();
            if let Some((site_name,)) = site_row {
                source.site_name = site_name;
                let account_row: Option<(String,)> = sqlx::query_as("SELECT name FROM site_accounts WHERE id = ?")
                    .bind(binding.site_account_id)
                    .fetch_optional(&state.db)
                    .await
                    .ok()
                    .flatten();
                if let Some((account_name,)) = account_row {
                    source.site_account_name = account_name;
                }
                if let Some(group_id) = binding.site_user_group_id {
                    let group_row: Option<(String, String)> = sqlx::query_as(
                        "SELECT group_key, name FROM site_user_groups WHERE id = ?",
                    )
                    .bind(group_id)
                    .fetch_optional(&state.db)
                    .await
                    .ok()
                    .flatten();
                    if let Some((gk, gn)) = group_row {
                        source.site_group_key = gk.clone();
                        source.site_group_name = if gn.is_empty() { gk } else { gn };
                    }
                }
            }
        }
        sources.push(source);
    }
    sources.sort_by(|a, b| {
        let left = auto_group_source_sort_name(a);
        let right = auto_group_source_sort_name(b);
        left.cmp(&right).then_with(|| a.channel_id.cmp(&b.channel_id))
    });
    Ok(GroupAutoGroupConfig {
        projected_global_auto_group: global_mode,
        sources,
    })
}

fn auto_group_source_sort_name(s: &GroupAutoGroupSource) -> String {
    if s.managed {
        [
            s.site_name.as_str(),
            s.site_account_name.as_str(),
            s.site_group_name.as_str(),
            s.endpoint_type.as_str(),
            s.channel_name.as_str(),
        ]
        .join("/")
        .to_lowercase()
    } else {
        s.channel_name.to_lowercase()
    }
}

pub async fn auto_group_config_update(
    state: &AppState,
    req: &GroupAutoGroupConfigUpdateRequest,
) -> Result<GroupAutoGroupConfig, String> {
    if let Some(mode) = req.projected_global_auto_group {
        if !(0..=3).contains(&mode) {
            return Err("invalid projected global auto group type".into());
        }
    }
    let mut seen = HashSet::new();
    {
        let cache = state.cache.read().map_err(|e| e.to_string())?;
        for item in &req.items {
            if item.channel_id <= 0 {
                return Err("channel id is required".into());
            }
            if !seen.insert(item.channel_id) {
                return Err(format!("duplicate channel: {}", item.channel_id));
            }
            if !cache.channels.contains_key(&item.channel_id) {
                return Err(format!("channel not found: {}", item.channel_id));
            }
            if let Some(mode) = item.auto_group {
                if !(0..=3).contains(&mode) {
                    return Err("invalid auto group type".into());
                }
            }
        }
    }
    if let Some(mode) = req.projected_global_auto_group {
        state
            .setting_set(
                settings::KEY_PROJECTED_CHANNEL_AUTO_GROUP_ENABLED,
                &mode.to_string(),
            )
            .await?;
        if mode != 0 {
            auto_group_all_projected_channels(state).await?;
        }
    }
    for item in &req.items {
        if let Some(mode) = item.auto_group {
            sqlx::query("UPDATE channels SET auto_group = ? WHERE id = ?")
                .bind(mode)
                .bind(item.channel_id)
                .execute(&state.db)
                .await
                .map_err(|e| e.to_string())?;
            if let Ok(mut cache) = state.cache.write() {
                if let Some(ch) = cache.channels.get_mut(&item.channel_id) {
                    ch.config.auto_group = mode;
                }
            }
        }
    }
    if req.run_now {
        run_group_auto_group(state, None).await?;
    }
    auto_group_config_get(state).await
}
