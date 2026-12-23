//! Database schema creation and migration compatibility layer.
//!
//! Mirrors the Go `internal/db/migrate` behaviour:
//! 1. before-migrations (legacy upgrade scripts 003/004/008/010/011/012)
//! 2. AutoMigrate equivalent (create missing tables / columns / indexes)
//! 3. after-migrations (005..007, 009, 013..029)
//!
//! Every migration is idempotent so it can run against both a fresh database
//! and a database created by the Go server.

use std::collections::HashSet;

use sqlx::{Row, SqlitePool};

const MIGRATION_SUCCESS: i32 = 1;

/// Final SQLite schema (must stay byte-compatible in column names/defaults with
/// the Go AutoMigrate output recorded in docs/parity-checklist.md §1.1).
const SCHEMA_SQLITE: &[&str] = &[
    "CREATE TABLE IF NOT EXISTS `users` (`id` integer PRIMARY KEY AUTOINCREMENT,`username` text,`password` text NOT NULL,CONSTRAINT `uni_users_username` UNIQUE (`username`))",
    "CREATE TABLE IF NOT EXISTS `channels` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`dialect` text NOT NULL DEFAULT \"generic\",`enabled` numeric DEFAULT true,`base_url` text,`openai_chat_completion_path` text DEFAULT \"/v1/chat/completions\",`openai_response_path` text DEFAULT \"/v1/responses\",`anthropic_message_path` text DEFAULT \"/v1/messages\",`openai_image_generation_path` text DEFAULT \"/v1/images/generations\",`openai_image_edit_path` text DEFAULT \"/v1/images/edits\",`openai_image_variation_path` text DEFAULT \"/v1/images/variations\",`proxy` numeric DEFAULT false,`channel_proxy` text,`custom_header` text,`param_override` text,`match_regex` text,`auto_group` integer DEFAULT 0,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,`schedule_enabled` numeric DEFAULT false,`schedule_start` text,`schedule_end` text,`schedule_days` text,`schedule_timezone` text,`route_policy` text,`ws_mode` varchar(16) NOT NULL DEFAULT \"auto\",`proxy_mode` varchar(16) NOT NULL DEFAULT \"\",`proxy_target` varchar(64) NOT NULL DEFAULT \"\",`proxy_fallback` varchar(16) NOT NULL DEFAULT \"fail\",CONSTRAINT `uni_channels_name` UNIQUE (`name`))",
    "CREATE TABLE IF NOT EXISTS `channel_keys` (`id` integer PRIMARY KEY AUTOINCREMENT,`channel_id` integer NOT NULL,`name` text NOT NULL,`key` text NOT NULL,`enabled` numeric DEFAULT true,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,`max_concurrency` integer DEFAULT 0,`proxy_mode` varchar(16) NOT NULL DEFAULT \"inherit\",`proxy_url` varchar(512) NOT NULL DEFAULT \"\",`proxy_target` varchar(64) NOT NULL DEFAULT \"\",`proxy_fallback` varchar(16) NOT NULL DEFAULT \"inherit\",CONSTRAINT `fk_channels_keys` FOREIGN KEY (`channel_id`) REFERENCES `channels`(`id`) ON DELETE CASCADE)",
    "CREATE TABLE IF NOT EXISTS `channel_models` (`id` integer PRIMARY KEY AUTOINCREMENT,`channel_id` integer NOT NULL,`name` text NOT NULL,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,`max_context_tokens` integer DEFAULT 0,`max_output_tokens` integer DEFAULT 0,`capabilities` text,CONSTRAINT `fk_channels_models` FOREIGN KEY (`channel_id`) REFERENCES `channels`(`id`) ON DELETE CASCADE)",
    "CREATE TABLE IF NOT EXISTS `channel_grants` (`id` integer PRIMARY KEY AUTOINCREMENT,`channel_model_id` integer NOT NULL,`channel_key_id` integer NOT NULL,`protocols` integer NOT NULL,CONSTRAINT `fk_channel_grants_channel_model` FOREIGN KEY (`channel_model_id`) REFERENCES `channel_models`(`id`) ON DELETE CASCADE,CONSTRAINT `fk_channel_grants_channel_key` FOREIGN KEY (`channel_key_id`) REFERENCES `channel_keys`(`id`) ON DELETE CASCADE)",
    "CREATE TABLE IF NOT EXISTS `groups` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`mode` text NOT NULL DEFAULT \"manual\",`active_item_id` integer NOT NULL DEFAULT 0,`relay_config` text,`match_regex` text,`route_policy_mode` text DEFAULT \"custom\",CONSTRAINT `uni_groups_name` UNIQUE (`name`))",
    "CREATE TABLE IF NOT EXISTS `group_items` (`id` integer PRIMARY KEY AUTOINCREMENT,`group_id` integer NOT NULL,`channel_grant_id` integer NOT NULL,`child_group_id` integer,`priority` integer NOT NULL,CONSTRAINT `fk_groups_items` FOREIGN KEY (`group_id`) REFERENCES `groups`(`id`) ON DELETE CASCADE)",
    "CREATE TABLE IF NOT EXISTS `llm_infos` (`name` text NOT NULL,`input` real,`output` real,`cache_read` real,`cache_write` real,PRIMARY KEY (`name`))",
    "CREATE TABLE IF NOT EXISTS `api_keys` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`api_key` text NOT NULL,`enabled` numeric DEFAULT true,`expire_at` integer,`max_cost` real,`supported_models` text)",
    "CREATE TABLE IF NOT EXISTS `settings` (`key` text,`value` text NOT NULL,PRIMARY KEY (`key`))",
    "CREATE TABLE IF NOT EXISTS `stats_totals` (`id` integer PRIMARY KEY AUTOINCREMENT,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
    "CREATE TABLE IF NOT EXISTS `stats_dailies` (`date` text,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,PRIMARY KEY (`date`))",
    "CREATE TABLE IF NOT EXISTS `stats_hourlies` (`hour` integer PRIMARY KEY AUTOINCREMENT,`date` text NOT NULL,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
    "CREATE TABLE IF NOT EXISTS `stats_api_keys` (`api_key_id` integer PRIMARY KEY AUTOINCREMENT,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer)",
    "CREATE TABLE IF NOT EXISTS `request_logs` (`id` integer PRIMARY KEY AUTOINCREMENT,`request_id` integer,`status` text NOT NULL,`started_at` datetime,`duration` integer,`first_token_duration` integer,`stream_duration` integer,`response_duration` integer,`model` text,`client_reasoning_effort` text,`reasoning_effort` text,`protocol` integer,`group_id` integer,`api_key_id` integer,`api_key_name` text,`prompt_tokens` integer,`completion_tokens` integer,`cached_tokens` integer,`write_cached_tokens` integer,`cost` real NOT NULL DEFAULT 0,`output_chars` integer,`round` integer,`channel_id` integer,`channel_name` text,`key_name` text,`target_channel_key` text,`target_model` text,`target_protocol` integer,`cleared` numeric NOT NULL DEFAULT false,`error` text,`request_body` TEXT,`response_body` TEXT,`effective_request_body` TEXT,`effective_request_headers` TEXT,`effective_request_url` text,`upstream_response_body` TEXT,`client_ip` text,`client_type` text,`user_agent` text)",
    "CREATE TABLE IF NOT EXISTS `sites` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`platform` varchar(32) NOT NULL,`base_url` text NOT NULL,`enabled` numeric DEFAULT true,`proxy` numeric DEFAULT false,`site_proxy` text,`use_system_proxy` numeric DEFAULT false,`external_checkin_url` text,`is_pinned` numeric DEFAULT false,`sort_order` integer DEFAULT 0,`global_weight` real DEFAULT 1,`custom_header` text,`route_base_urls` text,`default_route_type` varchar(32) NOT NULL DEFAULT \"\",`tags` text,`archived` numeric DEFAULT false,`archived_at` datetime,CONSTRAINT `uni_sites_name` UNIQUE (`name`))",
    "CREATE TABLE IF NOT EXISTS `site_accounts` (`id` integer PRIMARY KEY AUTOINCREMENT,`site_id` integer NOT NULL,`name` text NOT NULL,`credential_type` varchar(32) NOT NULL,`username` text,`password` text,`access_token` text,`api_key` text,`refresh_token` text,`token_expires_at` integer DEFAULT 0,`platform_user_id` integer,`account_proxy` text,`enabled` numeric DEFAULT true,`auto_sync` numeric DEFAULT true,`auto_checkin` numeric DEFAULT true,`random_checkin` numeric DEFAULT false,`checkin_interval_hours` integer DEFAULT 24,`checkin_random_window_minutes` integer DEFAULT 120,`balance` real DEFAULT 0,`balance_used` real DEFAULT 0,`today_income` real DEFAULT 0,`next_auto_checkin_at` datetime,`last_sync_at` datetime,`last_checkin_at` datetime,`last_sync_status` varchar(16) DEFAULT \"idle\",`last_checkin_status` varchar(16) DEFAULT \"idle\",`last_sync_message` text,`last_checkin_message` text,CONSTRAINT `fk_sites_accounts` FOREIGN KEY (`site_id`) REFERENCES `sites`(`id`))",
    "CREATE TABLE IF NOT EXISTS `site_tokens` (`id` integer PRIMARY KEY AUTOINCREMENT,`site_account_id` integer NOT NULL,`name` text,`token` text NOT NULL,`value_status` varchar(32) NOT NULL DEFAULT \"ready\",`group_key` text,`group_name` text,`enabled` numeric DEFAULT true,`source` text,`is_default` numeric DEFAULT false,`last_sync_at` datetime,CONSTRAINT `fk_site_accounts_tokens` FOREIGN KEY (`site_account_id`) REFERENCES `site_accounts`(`id`))",
    "CREATE TABLE IF NOT EXISTS `site_user_groups` (`id` integer PRIMARY KEY AUTOINCREMENT,`site_account_id` integer NOT NULL,`group_key` text NOT NULL,`name` text,`raw_payload` text,`projection_disabled` numeric DEFAULT false,`projection_suspended` numeric DEFAULT false,`projection_suspend_reason` text,`projection_suspended_at` datetime,`model_sync_status` varchar(32) NOT NULL DEFAULT \"idle\",`model_sync_message` text,`model_sync_authoritative` numeric DEFAULT false,`model_sync_model_count` integer DEFAULT 0,`last_model_sync_at` datetime,`last_model_sync_success_at` datetime,`model_sync_failure_count` integer DEFAULT 0,CONSTRAINT `fk_site_accounts_user_groups` FOREIGN KEY (`site_account_id`) REFERENCES `site_accounts`(`id`))",
    "CREATE TABLE IF NOT EXISTS `site_models` (`id` integer PRIMARY KEY AUTOINCREMENT,`site_account_id` integer NOT NULL,`group_key` text NOT NULL DEFAULT \"default\",`model_name` text NOT NULL,`source` text,`route_type` varchar(32) NOT NULL DEFAULT \"openai_chat\",`route_source` varchar(32) NOT NULL DEFAULT \"sync_inferred\",`manual_override` numeric DEFAULT false,`route_raw_payload` text,`route_updated_at` datetime,`disabled` numeric DEFAULT false,CONSTRAINT `fk_site_accounts_models` FOREIGN KEY (`site_account_id`) REFERENCES `site_accounts`(`id`))",
    "CREATE TABLE IF NOT EXISTS `site_channel_bindings` (`id` integer PRIMARY KEY AUTOINCREMENT,`site_id` integer NOT NULL,`site_account_id` integer NOT NULL,`site_user_group_id` integer,`group_key` text NOT NULL,`channel_id` integer NOT NULL,CONSTRAINT `fk_site_accounts_channel_bindings` FOREIGN KEY (`site_account_id`) REFERENCES `site_accounts`(`id`))",
    "CREATE TABLE IF NOT EXISTS `stats_site_model_hourlies` (`hour` integer,`site_account_id` integer,`group_key` varchar(128),`model_name` varchar(128),`date` varchar(8) NOT NULL,`last_request_at` integer NOT NULL DEFAULT 0,`input_token` integer,`output_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,PRIMARY KEY (`hour`,`site_account_id`,`group_key`,`model_name`))",
    "CREATE TABLE IF NOT EXISTS `stats_group_dailies` (`date` text,`group_key` text,`group_id` integer,`group_name` text,`input_token` integer,`output_token` integer,`cached_token` integer,`write_cached_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,PRIMARY KEY (`date`,`group_key`))",
    "CREATE TABLE IF NOT EXISTS `stats_key_dailies` (`date` text,`key_key` text,`channel_id` integer,`channel_name` text,`key_id` integer,`key_name` text,`input_token` integer,`output_token` integer,`cached_token` integer,`write_cached_token` integer,`input_cost` real,`output_cost` real,`wait_time` integer,`request_success` integer,`request_failed` integer,PRIMARY KEY (`date`,`key_key`))",
    "CREATE TABLE IF NOT EXISTS `proxy_subscriptions` (`id` integer PRIMARY KEY AUTOINCREMENT,`name` text NOT NULL,`url` text NOT NULL,`enabled` numeric NOT NULL DEFAULT true,`fetch_via_proxy` numeric NOT NULL DEFAULT false,`user_agent` text NOT NULL DEFAULT \"\",`update_interval_minutes` integer NOT NULL DEFAULT 360,`node_count` integer NOT NULL DEFAULT 0,`skipped_count` integer NOT NULL DEFAULT 0,`upload_bytes` integer NOT NULL DEFAULT 0,`download_bytes` integer NOT NULL DEFAULT 0,`total_bytes` integer NOT NULL DEFAULT 0,`expire_at` integer NOT NULL DEFAULT 0,`last_synced_at` datetime,`last_error` text,`created_at` datetime,`updated_at` datetime)",
    "CREATE TABLE IF NOT EXISTS `proxy_nodes` (`id` integer PRIMARY KEY AUTOINCREMENT,`subscription_id` integer NOT NULL,`node_key` text NOT NULL,`name` text NOT NULL,`protocol` text NOT NULL,`server` text NOT NULL,`port` integer NOT NULL,`region` text NOT NULL DEFAULT \"Other\",`outbound_json` text NOT NULL,`status` text NOT NULL DEFAULT \"active\",`last_latency_ms` integer NOT NULL DEFAULT 0,`last_exit_ip` text NOT NULL DEFAULT \"\",`last_checked_at` datetime,`created_at` datetime,`updated_at` datetime)",
    "CREATE TABLE IF NOT EXISTS `migration_records` (`version` integer PRIMARY KEY AUTOINCREMENT,`status` integer)",
];

const INDEX_SQLITE: &[&str] = &[
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_channel_grant` ON `channel_grants`(`channel_model_id`,`channel_key_id`)",
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_channel_key` ON `channel_keys`(`channel_id`,`name`)",
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_channel_model` ON `channel_models`(`channel_id`,`name`)",
    "CREATE INDEX IF NOT EXISTS `idx_group_grant` ON `group_items`(`group_id`,`channel_grant_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_group_items_child_group_id` ON `group_items`(`child_group_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_accounts_site_id` ON `site_accounts`(`site_id`)",
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_site_account_group` ON `site_user_groups`(`site_account_id`,`group_key`)",
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_site_account_group_model` ON `site_models`(`site_account_id`,`group_key`,`model_name`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_models_disabled` ON `site_models`(`disabled`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_models_route_type` ON `site_models`(`route_type`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_tokens_group_key` ON `site_tokens`(`group_key`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_tokens_site_account_id` ON `site_tokens`(`site_account_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_user_groups_model_sync_status` ON `site_user_groups`(`model_sync_status`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_user_groups_projection_suspended` ON `site_user_groups`(`projection_suspended`)",
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_site_account_channel_group` ON `site_channel_bindings`(`site_account_id`,`group_key`)",
    "CREATE UNIQUE INDEX IF NOT EXISTS `idx_site_channel_bindings_channel_id` ON `site_channel_bindings`(`channel_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_site_channel_bindings_site_id` ON `site_channel_bindings`(`site_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_sites_archived` ON `sites`(`archived`)",
    "CREATE INDEX IF NOT EXISTS `idx_stats_site_model_account_hour` ON `stats_site_model_hourlies`(`site_account_id`,`hour`)",
    "CREATE INDEX IF NOT EXISTS `idx_proxy_nodes_node_key` ON `proxy_nodes`(`node_key`)",
    "CREATE INDEX IF NOT EXISTS `idx_proxy_nodes_region` ON `proxy_nodes`(`region`)",
    "CREATE INDEX IF NOT EXISTS `idx_proxy_nodes_status` ON `proxy_nodes`(`status`)",
    "CREATE INDEX IF NOT EXISTS `idx_proxy_nodes_sub` ON `proxy_nodes`(`subscription_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_proxy_subscriptions_name` ON `proxy_subscriptions`(`name`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_api_key_id` ON `request_logs`(`api_key_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_channel_id` ON `request_logs`(`channel_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_channel_id_started_at_id` ON `request_logs` (`channel_id`, `started_at`, `id`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_client_ip` ON `request_logs`(`client_ip`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_client_type` ON `request_logs`(`client_type`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_model` ON `request_logs`(`model`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_request_id` ON `request_logs`(`request_id`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_started_at` ON `request_logs`(`started_at`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_started_at_id` ON `request_logs` (`started_at`, `id`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_status` ON `request_logs`(`status`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_status_started_at_id` ON `request_logs` (`status`, `started_at`, `id`)",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_target_model` ON `request_logs`(`target_model`)",
    // Partial indexes for the active (not cleared) log list. They let SQLite
    // satisfy the common `cleared = 0` filters and `ORDER BY started_at DESC,
    // id DESC` from the index without touching the body-heavy table rows.
    "CREATE INDEX IF NOT EXISTS `idx_request_log_active_started_at_id` ON `request_logs` (`started_at`, `id`) WHERE `cleared` = 0",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_active_model_started_at_id` ON `request_logs` (`model`, `started_at`, `id`) WHERE `cleared` = 0",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_active_status_started_at_id` ON `request_logs` (`status`, `started_at`, `id`) WHERE `cleared` = 0",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_active_channel_started_at_id` ON `request_logs` (`channel_id`, `started_at`, `id`) WHERE `cleared` = 0",
    "CREATE INDEX IF NOT EXISTS `idx_request_log_active_api_key_started_at_id` ON `request_logs` (`api_key_id`, `started_at`, `id`) WHERE `cleared` = 0",
];

/// Additive column repair list for Go databases created by older versions.
/// (table, column, column definition for SQLite)
const REPAIR_COLUMNS: &[(&str, &str, &str)] = &[
    ("channels", "schedule_enabled", "numeric DEFAULT false"),
    ("channels", "schedule_start", "text"),
    ("channels", "schedule_end", "text"),
    ("channels", "schedule_days", "text"),
    ("channels", "schedule_timezone", "text"),
    ("channels", "route_policy", "text"),
    ("channels", "ws_mode", "varchar(16) NOT NULL DEFAULT 'auto'"),
    ("channels", "proxy_mode", "varchar(16) NOT NULL DEFAULT ''"),
    ("channels", "proxy_target", "varchar(64) NOT NULL DEFAULT ''"),
    ("channels", "proxy_fallback", "varchar(16) NOT NULL DEFAULT 'fail'"),
    ("channels", "openai_image_generation_path", "text DEFAULT '/v1/images/generations'"),
    ("channels", "openai_image_edit_path", "text DEFAULT '/v1/images/edits'"),
    ("channels", "openai_image_variation_path", "text DEFAULT '/v1/images/variations'"),
    ("channel_keys", "max_concurrency", "integer DEFAULT 0"),
    ("channel_keys", "proxy_mode", "varchar(16) NOT NULL DEFAULT 'inherit'"),
    ("channel_keys", "proxy_url", "varchar(512) NOT NULL DEFAULT ''"),
    ("channel_keys", "proxy_target", "varchar(64) NOT NULL DEFAULT ''"),
    ("channel_keys", "proxy_fallback", "varchar(16) NOT NULL DEFAULT 'inherit'"),
    ("channel_models", "max_context_tokens", "integer DEFAULT 0"),
    ("channel_models", "max_output_tokens", "integer DEFAULT 0"),
    ("channel_models", "capabilities", "text"),
    ("groups", "match_regex", "text"),
    ("groups", "route_policy_mode", "text DEFAULT 'custom'"),
    ("group_items", "child_group_id", "integer"),
    ("request_logs", "cost", "real NOT NULL DEFAULT 0"),
    ("request_logs", "cleared", "numeric NOT NULL DEFAULT false"),
    ("request_logs", "effective_request_body", "TEXT"),
    ("request_logs", "effective_request_headers", "TEXT"),
    ("request_logs", "effective_request_url", "text"),
    ("request_logs", "upstream_response_body", "TEXT"),
    ("request_logs", "client_ip", "text"),
    ("request_logs", "client_type", "text"),
    ("request_logs", "user_agent", "text"),
    ("request_logs", "client_reasoning_effort", "text"),
    ("request_logs", "reasoning_effort", "text"),
    ("request_logs", "round", "integer"),
    ("request_logs", "channel_id", "integer"),
    ("request_logs", "channel_name", "text"),
    ("request_logs", "key_name", "text"),
    ("request_logs", "target_channel_key", "text"),
    ("request_logs", "target_model", "text"),
    ("request_logs", "target_protocol", "integer"),
    ("sites", "default_route_type", "varchar(32) NOT NULL DEFAULT ''"),
    ("site_accounts", "refresh_token", "text"),
    ("site_accounts", "token_expires_at", "integer DEFAULT 0"),
    ("site_accounts", "today_income", "real DEFAULT 0"),
    ("site_tokens", "value_status", "varchar(32) NOT NULL DEFAULT 'ready'"),
    ("site_user_groups", "projection_disabled", "numeric DEFAULT false"),
    ("site_user_groups", "projection_suspended", "numeric DEFAULT false"),
    ("site_user_groups", "projection_suspend_reason", "text"),
    ("site_user_groups", "projection_suspended_at", "datetime"),
    ("site_user_groups", "model_sync_status", "varchar(32) NOT NULL DEFAULT 'idle'"),
    ("site_user_groups", "model_sync_message", "text"),
    ("site_user_groups", "model_sync_authoritative", "numeric DEFAULT false"),
    ("site_user_groups", "model_sync_model_count", "integer DEFAULT 0"),
    ("site_user_groups", "last_model_sync_at", "datetime"),
    ("site_user_groups", "last_model_sync_success_at", "datetime"),
    ("site_user_groups", "model_sync_failure_count", "integer DEFAULT 0"),
    ("site_models", "group_key", "text NOT NULL DEFAULT 'default'"),
    ("site_models", "route_type", "varchar(32) NOT NULL DEFAULT 'openai_chat'"),
    ("site_models", "route_source", "varchar(32) NOT NULL DEFAULT 'sync_inferred'"),
    ("site_models", "manual_override", "numeric DEFAULT false"),
    ("site_models", "route_raw_payload", "text"),
    ("site_models", "route_updated_at", "datetime"),
    ("site_models", "disabled", "numeric DEFAULT false"),
    ("stats_site_model_hourlies", "last_request_at", "integer NOT NULL DEFAULT 0"),
];

pub async fn migrate(pool: &SqlitePool) -> Result<(), String> {
    ensure_migration_record_table(pool).await?;
    for version in [3, 4, 8, 10, 11, 12] {
        if migration_succeeded(pool, version).await? {
            continue;
        }
        run_before_migration(pool, version).await?;
        record_migration(pool, version).await?;
    }
    ensure_schema(pool).await?;
    for version in [
        5, 6, 7, 9, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29,
    ] {
        if migration_succeeded(pool, version).await? {
            continue;
        }
        run_after_migration(pool, version).await?;
        record_migration(pool, version).await?;
    }
    Ok(())
}

async fn ensure_migration_record_table(pool: &SqlitePool) -> Result<(), String> {
    sqlx::query("CREATE TABLE IF NOT EXISTS `migration_records` (`version` integer PRIMARY KEY AUTOINCREMENT,`status` integer)")
        .execute(pool)
        .await
        .map_err(|e| format!("create migration_records: {e}"))?;
    Ok(())
}

async fn migration_succeeded(pool: &SqlitePool, version: i32) -> Result<bool, String> {
    let row = sqlx::query("SELECT status FROM migration_records WHERE version = ?")
        .bind(version)
        .fetch_optional(pool)
        .await
        .map_err(|e| format!("query migration record {version}: {e}"))?;
    Ok(matches!(row, Some(r) if r.try_get::<i32, _>("status").unwrap_or(0) == MIGRATION_SUCCESS))
}

async fn record_migration(pool: &SqlitePool, version: i32) -> Result<(), String> {
    sqlx::query(
        "INSERT INTO migration_records(version, status) VALUES (?, ?) ON CONFLICT(version) DO UPDATE SET status = excluded.status",
    )
    .bind(version)
    .bind(MIGRATION_SUCCESS)
    .execute(pool)
    .await
    .map_err(|e| format!("record migration {version}: {e}"))?;
    Ok(())
}

async fn table_exists(pool: &SqlitePool, table: &str) -> Result<bool, String> {
    let row = sqlx::query("SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?")
        .bind(table)
        .fetch_optional(pool)
        .await
        .map_err(|e| e.to_string())?;
    Ok(row.is_some())
}

async fn has_column(pool: &SqlitePool, table: &str, column: &str) -> Result<bool, String> {
    if !table_exists(pool, table).await? {
        return Ok(false);
    }
    let rows = sqlx::query(&format!("PRAGMA table_info(`{table}`)"))
        .fetch_all(pool)
        .await
        .map_err(|e| e.to_string())?;
    Ok(rows.iter().any(|r| {
        r.try_get::<String, _>("name")
            .map(|n| n.eq_ignore_ascii_case(column))
            .unwrap_or(false)
    }))
}

async fn ensure_column(
    pool: &SqlitePool,
    table: &str,
    column: &str,
    definition: &str,
) -> Result<(), String> {
    if !table_exists(pool, table).await? {
        return Ok(());
    }
    if has_column(pool, table, column).await? {
        return Ok(());
    }
    sqlx::query(&format!(
        "ALTER TABLE `{table}` ADD COLUMN `{column}` {definition}"
    ))
    .execute(pool)
    .await
    .map_err(|e| format!("add column {table}.{column}: {e}"))?;
    Ok(())
}

async fn ensure_schema(pool: &SqlitePool) -> Result<(), String> {
    for stmt in SCHEMA_SQLITE {
        sqlx::query(stmt)
            .execute(pool)
            .await
            .map_err(|e| format!("schema statement failed: {e}; sql={stmt}"))?;
    }
    for (table, column, definition) in REPAIR_COLUMNS {
        ensure_column(pool, table, column, definition).await?;
    }
    for stmt in INDEX_SQLITE {
        sqlx::query(stmt)
            .execute(pool)
            .await
            .map_err(|e| format!("index statement failed: {e}; sql={stmt}"))?;
    }
    Ok(())
}

/// Before-AutoMigrate scripts (legacy upgrades). Fresh databases are no-ops.
async fn run_before_migration(pool: &SqlitePool, version: i32) -> Result<(), String> {
    match version {
        3 | 4 => Ok(()),
        8 => {
            // Guarded legacy group_items rebuild: fresh DB has no legacy shape.
            if !table_exists(pool, "group_items").await? {
                return Ok(());
            }
            if has_column(pool, "group_items", "channel_model_id").await? {
                // Legacy v8 shape requires the full Go migration 008; keep a
                // clear error instead of corrupting data.
                return Err("legacy 008 group_items migration requires Go baseline upgrade first".into());
            }
            Ok(())
        }
        10 => Ok(()),
        11 => {
            // #361: rebuild legacy channel_keys (channel_key column) before AutoMigrate.
            if !table_exists(pool, "channel_keys").await? {
                return Ok(());
            }
            if has_column(pool, "channel_keys", "channel_key").await?
                && !has_column(pool, "channel_keys", "key").await?
            {
                return Err("legacy channel_keys table detected; run Go baseline once to upgrade".into());
            }
            Ok(())
        }
        12 => {
            // api_keys.supported_models comma string -> JSON array.
            if !table_exists(pool, "api_keys").await? {
                return Ok(());
            }
            let rows = sqlx::query("SELECT id, supported_models FROM api_keys WHERE supported_models IS NOT NULL AND supported_models != ''")
                .fetch_all(pool)
                .await
                .map_err(|e| e.to_string())?;
            for row in rows {
                let id: i64 = row.try_get("id").map_err(|e| e.to_string())?;
                let raw: String = row.try_get("supported_models").map_err(|e| e.to_string())?;
                let trimmed = raw.trim();
                if trimmed.starts_with('[') {
                    continue;
                }
                let items: Vec<String> = trimmed
                    .split(',')
                    .map(|s| s.trim().to_string())
                    .filter(|s| !s.is_empty())
                    .collect();
                let encoded = serde_json::to_string(&items).map_err(|e| e.to_string())?;
                sqlx::query("UPDATE api_keys SET supported_models = ? WHERE id = ?")
                    .bind(encoded)
                    .bind(id)
                    .execute(pool)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            Ok(())
        }
        _ => Ok(()),
    }
}

/// After-AutoMigrate scripts. All idempotent data fixups.
async fn run_after_migration(pool: &SqlitePool, version: i32) -> Result<(), String> {
    match version {
        5 | 6 | 7 | 9 => Ok(()),
        13 => {
            ensure_setting_default(pool, "log_retention_days", "7").await?;
            Ok(())
        }
        14 => {
            sqlx::query("UPDATE settings SET value = '7' WHERE key = 'log_retention_days' AND value = '30'")
                .execute(pool)
                .await
                .map_err(|e| e.to_string())?;
            Ok(())
        }
        15 => {
            ensure_column(pool, "groups", "match_regex", "text").await?;
            // Drop legacy site_disabled_models table if present (data already
            // backfilled by Go migration when it ran).
            sqlx::query("DROP TABLE IF EXISTS site_disabled_models")
                .execute(pool)
                .await
                .map_err(|e| e.to_string())?;
            Ok(())
        }
        16 => {
            if table_exists(pool, "site_tokens").await?
                && has_column(pool, "site_tokens", "token").await?
                && has_column(pool, "site_tokens", "value_status").await?
            {
                sqlx::query("UPDATE site_tokens SET value_status = 'masked_pending' WHERE token LIKE '%*%' OR token LIKE '%•%'")
                    .execute(pool)
                    .await
                    .map_err(|e| e.to_string())?;
                sqlx::query("UPDATE site_tokens SET value_status = 'ready' WHERE value_status IS NULL OR value_status = ''")
                    .execute(pool)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            Ok(())
        }
        17 | 18 | 20 | 21 | 22 | 23 | 24 | 25 | 26 | 27 | 28 => Ok(()),
        19 => {
            // Unify sites.platform openai/claude/gemini -> api with default_route_type.
            if !table_exists(pool, "sites").await? {
                return Ok(());
            }
            for (old, route) in [("openai", "openai_chat"), ("claude", "anthropic"), ("gemini", "gemini")] {
                sqlx::query("UPDATE sites SET platform = 'api', default_route_type = CASE WHEN default_route_type IS NULL OR default_route_type = '' THEN ? ELSE default_route_type END WHERE platform = ?")
                    .bind(route)
                    .bind(old)
                    .execute(pool)
                    .await
                    .map_err(|e| e.to_string())?;
            }
            Ok(())
        }
        29 => {
            // proxy tables/columns already created by ensure_schema.
            Ok(())
        }
        _ => Ok(()),
    }
}

async fn ensure_setting_default(pool: &SqlitePool, key: &str, value: &str) -> Result<(), String> {
    if !table_exists(pool, "settings").await? {
        return Ok(());
    }
    sqlx::query("INSERT OR IGNORE INTO settings(key, value) VALUES (?, ?)")
        .bind(key)
        .bind(value)
        .execute(pool)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

/// Return the set of table names currently present in a SQLite database.
pub async fn list_tables(pool: &SqlitePool) -> Result<HashSet<String>, String> {
    let rows = sqlx::query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
        .fetch_all(pool)
        .await
        .map_err(|e| e.to_string())?;
    Ok(rows
        .iter()
        .filter_map(|r| r.try_get::<String, _>("name").ok())
        .collect())
}
