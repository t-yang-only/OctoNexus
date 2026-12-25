use crate::auth;
use crate::db::models::User;
use crate::state::AppState;
use sqlx::SqlitePool;

pub async fn user_init(state: &AppState) -> Result<(), String> {
    let existing: Result<User, _> =
        sqlx::query_as("SELECT id, username, password FROM users ORDER BY id LIMIT 1")
            .fetch_one(&state.db)
            .await;
    if let Ok(user) = existing {
        if let Ok(mut guard) = state.user.write() {
            *guard = Some(user);
        }
        return Ok(());
    }

    let hashed = auth::hash_password("admin")?;
    sqlx::query("INSERT INTO users(username, password) VALUES (?, ?)")
        .bind("admin")
        .bind(&hashed)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    let user = User {
        id: 1,
        username: "admin".into(),
        password: hashed,
    };
    tracing::info!("initial user: admin, password: admin");
    if let Ok(mut guard) = state.user.write() {
        *guard = Some(user);
    }
    Ok(())
}

/// Resolve the JWT secret: env > settings.jwt_secret > generate & persist.
pub async fn resolve_jwt_secret(state: &AppState) -> Result<Vec<u8>, String> {
    if let Ok(env) = std::env::var(auth::JWT_SECRET_ENV) {
        if !env.is_empty() {
            return Ok(env.into_bytes());
        }
    }
    if let Ok(secret) = state.setting_get_string(crate::settings::KEY_JWT_SECRET) {
        if !secret.is_empty() {
            return Ok(secret.into_bytes());
        }
    }
    let generated = auth::generate_jwt_secret();
    if let Err(e) = state
        .setting_set(crate::settings::KEY_JWT_SECRET, &generated)
        .await
    {
        tracing::warn!("failed to persist JWT secret: {e}");
    }
    Ok(generated.into_bytes())
}

pub fn get(state: &AppState) -> Option<User> {
    state.user.read().ok().and_then(|g| g.clone())
}

pub fn verify(state: &AppState, username: &str, password: &str) -> bool {
    let Some(user) = get(state) else {
        return false;
    };
    if user.username != username {
        return false;
    }
    auth::verify_password(password, &user.password)
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ChangePasswordError {
    InvalidOldPassword,
    Internal(String),
}

pub async fn change_password(
    state: &AppState,
    old_password: &str,
    new_password: &str,
) -> Result<(), ChangePasswordError> {
    let Some(user) = get(state) else {
        return Err(ChangePasswordError::Internal("user not found".into()));
    };
    if !auth::verify_password(old_password, &user.password) {
        return Err(ChangePasswordError::InvalidOldPassword);
    }
    let hashed = auth::hash_password(new_password).map_err(ChangePasswordError::Internal)?;
    sqlx::query("UPDATE users SET password = ? WHERE id = ?")
        .bind(&hashed)
        .bind(user.id)
        .execute(&state.db)
        .await
        .map_err(|e| ChangePasswordError::Internal(format!("failed to update password: {e}")))?;
    if let Ok(mut guard) = state.user.write() {
        if let Some(u) = guard.as_mut() {
            u.password = hashed;
        }
    }
    Ok(())
}

pub async fn change_username(state: &AppState, new_username: &str) -> Result<(), String> {
    let Some(user) = get(state) else {
        return Err("user not found".into());
    };
    if user.username == new_username {
        return Err("new username is the same as the old username".into());
    }
    sqlx::query("UPDATE users SET username = ? WHERE id = ?")
        .bind(new_username)
        .bind(user.id)
        .execute(&state.db)
        .await
        .map_err(|e| e.to_string())?;
    if let Ok(mut guard) = state.user.write() {
        if let Some(u) = guard.as_mut() {
            u.username = new_username.to_string();
        }
    }
    Ok(())
}

/// CLI passwd command: update first user's password.
pub async fn set_password_cli(db: &SqlitePool, password: &str) -> Result<(), String> {
    if password.is_empty() {
        return Err("password must not be empty".into());
    }
    let user: User = sqlx::query_as("SELECT id, username, password FROM users ORDER BY id LIMIT 1")
        .fetch_one(db)
        .await
        .map_err(|e| format!("failed to load user: {e}"))?;
    let hashed = auth::hash_password(password)?;
    sqlx::query("UPDATE users SET password = ? WHERE id = ?")
        .bind(&hashed)
        .bind(user.id)
        .execute(db)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}
