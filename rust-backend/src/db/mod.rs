//! Database layer: SQLite connection pool with Go-compatible PRAGMAs.
//!
//! The deployed Go service and the staging target use SQLite (`data/data.db`),
//! so the Rust service is built around `sqlx::SqlitePool`. Non-SQLite database
//! types are rejected at startup with an explicit error instead of silently
//! downgrading behavior.

pub mod migrate;
pub mod models;

use std::str::FromStr;
use std::time::Duration;

use sqlx::sqlite::{SqliteConnectOptions, SqliteJournalMode, SqlitePoolOptions, SqliteSynchronous};
use sqlx::SqlitePool;

pub type Db = SqlitePool;

/// Open a SQLite pool applying the exact PRAGMA set used by the Go server.
pub async fn connect(db_type: &str, dsn: &str) -> Result<Db, String> {
    if db_type != "sqlite" {
        return Err(format!(
            "unsupported database type \"{db_type}\" in this build (sqlite is required)"
        ));
    }
    let opts = if dsn == ":memory:" {
        SqliteConnectOptions::from_str("sqlite::memory:")
            .map_err(|e| format!("parse sqlite dsn: {e}"))?
    } else {
        SqliteConnectOptions::new()
            .filename(dsn)
            .create_if_missing(true)
    };
    let opts = opts
        .journal_mode(SqliteJournalMode::Wal)
        .synchronous(SqliteSynchronous::Normal)
        // SQLite's page cache is per connection. The Go server keeps only a
        // couple of idle connections, while sqlx retains up to max_connections:
        // 100 connections x 40MB cache ballooned RSS and swapped the shared
        // beta host, stalling request-log reads/writes. 8MB per connection and
        // a small pool keep the hot working set cached without exhausting RAM.
        .pragma("cache_size", "-8000")
        .pragma("busy_timeout", "5000")
        .pragma("foreign_keys", "ON")
        .pragma("auto_vacuum", "INCREMENTAL")
        .pragma("mmap_size", "268435456")
        .pragma("locking_mode", "NORMAL")
        // Batch large request-log rows without checkpointing every ~4MB.
        .pragma("wal_autocheckpoint", "4000")
        // Filtered log ordering/grouping uses temp B-trees; keep them in RAM.
        .pragma("temp_store", "MEMORY");
    let pool = SqlitePoolOptions::new()
        .max_connections(16)
        .max_lifetime(Duration::from_secs(3600))
        .idle_timeout(Duration::from_secs(60))
        .connect_with(opts)
        .await
        .map_err(|e| format!("open sqlite database: {e}"))?;
    Ok(pool)
}

/// Initialize the database: connect, run before-migrations, create/repair schema,
/// and run after-migrations.
pub async fn init_db(db_type: &str, dsn: &str) -> Result<Db, String> {
    let pool = connect(db_type, dsn).await?;
    migrate::migrate(&pool).await?;
    Ok(pool)
}

#[cfg(test)]
pub async fn memory_db() -> Db {
    let opts = SqliteConnectOptions::from_str("sqlite::memory:")
        .unwrap()
        .pragma("foreign_keys", "ON")
        .pragma("busy_timeout", "5000");
    let pool = SqlitePoolOptions::new()
        .max_connections(1)
        .connect_with(opts)
        .await
        .unwrap();
    migrate::migrate(&pool).await.unwrap();
    pool
}
