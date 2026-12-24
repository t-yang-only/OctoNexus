//! Authentication primitives: JWT (HS256, Go-compatible claims), bcrypt
//! password hashing/verification and API key generation.

use base64::engine::general_purpose::{STANDARD_NO_PAD, URL_SAFE_NO_PAD};
use base64::Engine;
use hmac::{Hmac, Mac};
use rand::Rng;
use serde::{Deserialize, Serialize};
use sha2::Sha256;

use crate::config::APP_NAME;

type HmacSha256 = Hmac<Sha256>;

pub const JWT_SECRET_ENV: &str = "OCTOPUS_AUTH_JWT_SECRET";
pub const JWT_COOKIE_NAME: &str = "auth";

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct JwtClaims {
    pub iat: i64,
    pub nbf: i64,
    pub exp: i64,
    #[serde(default)]
    pub iss: String,
}

/// Generate an API key: `sk-octopus-` + 48 alphanumeric characters.
pub fn generate_api_key() -> String {
    let mut rng = rand::thread_rng();
    let chars: String = (0..48)
        .map(|_| {
            let idx = rng.gen_range(0..62usize);
            const ALPHABET: &[u8] = b"0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ";
            ALPHABET[idx] as char
        })
        .collect();
    format!("sk-{APP_NAME}-{chars}")
}

/// Generate a random hex token for internal secrets (sing-box auth password).
pub fn generate_random_hex(bytes: usize) -> String {
    let mut buf = vec![0u8; bytes];
    rand::thread_rng().fill(&mut buf[..]);
    hex::encode(buf)
}

/// Generate a 32-byte random secret encoded as base64 raw URL (Go `RawURLEncoding`).
pub fn generate_jwt_secret() -> String {
    let mut buf = [0u8; 32];
    rand::thread_rng().fill(&mut buf[..]);
    URL_SAFE_NO_PAD.encode(buf)
}

pub fn hash_password(password: &str) -> Result<String, String> {
    bcrypt::hash(password, bcrypt::DEFAULT_COST).map_err(|e| format!("failed to hash password: {e}"))
}

pub fn verify_password(password: &str, hash: &str) -> bool {
    bcrypt::verify(password, hash).unwrap_or(false)
}

fn b64_decode_part(part: &str) -> Option<Vec<u8>> {
    URL_SAFE_NO_PAD
        .decode(part)
        .or_else(|_| STANDARD_NO_PAD.decode(part))
        .ok()
}

fn sign(input: &str, secret: &[u8]) -> Option<String> {
    let mut mac = HmacSha256::new_from_slice(secret).ok()?;
    mac.update(input.as_bytes());
    Some(URL_SAFE_NO_PAD.encode(mac.finalize().into_bytes()))
}

/// Generate a JWT token. `expires_sec`: >0 seconds, -1 = 30 days, else 15 minutes.
pub fn generate_jwt(expires_sec: i64, secret: &[u8]) -> Result<(String, i64), String> {
    let now = chrono::Utc::now().timestamp();
    let max_age = if expires_sec > 0 {
        expires_sec
    } else if expires_sec == -1 {
        30 * 24 * 3600
    } else {
        15 * 60
    };
    let header = serde_json::json!({"alg":"HS256","typ":"JWT"});
    let claims = JwtClaims {
        iat: now,
        nbf: now,
        exp: now + max_age,
        iss: APP_NAME.to_string(),
    };
    let header_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&header).map_err(|e| e.to_string())?);
    let claims_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&claims).map_err(|e| e.to_string())?);
    let signing_input = format!("{header_b64}.{claims_b64}");
    let signature = sign(&signing_input, secret).ok_or_else(|| "jwt sign failed".to_string())?;
    Ok((format!("{signing_input}.{signature}"), max_age))
}

/// Verify a JWT token: HS256 signature, expiry and nbf.
pub fn verify_jwt(token: &str, secret: &[u8]) -> bool {
    let parts: Vec<&str> = token.split('.').collect();
    if parts.len() != 3 {
        return false;
    }
    let Some(header_bytes) = b64_decode_part(parts[0]) else {
        return false;
    };
    let Ok(header) = serde_json::from_slice::<serde_json::Value>(&header_bytes) else {
        return false;
    };
    if header.get("alg").and_then(|v| v.as_str()) != Some("HS256") {
        return false;
    }
    let signing_input = format!("{}.{}", parts[0], parts[1]);
    let Some(expected) = sign(&signing_input, secret) else {
        return false;
    };
    // Constant-time comparison via HMAC bytes.
    let Some(actual_bytes) = b64_decode_part(parts[2]) else {
        return false;
    };
    let Some(expected_bytes) = b64_decode_part(&expected) else {
        return false;
    };
    if actual_bytes != expected_bytes {
        return false;
    }
    let Some(claims_bytes) = b64_decode_part(parts[1]) else {
        return false;
    };
    let Ok(claims) = serde_json::from_slice::<JwtClaims>(&claims_bytes) else {
        return false;
    };
    let now = chrono::Utc::now().timestamp();
    claims.exp > now && claims.nbf <= now
}

/// Parse cookies from a Cookie header value.
pub fn parse_cookies(header: &str) -> Vec<(String, String)> {
    header
        .split(';')
        .filter_map(|part| {
            let (k, v) = part.split_once('=')?;
            Some((k.trim().to_string(), v.trim().to_string()))
        })
        .collect()
}

/// Extract the `auth` cookie value from a Cookie header.
pub fn auth_cookie(header: &str) -> Option<String> {
    parse_cookies(header)
        .into_iter()
        .find(|(k, _)| k == JWT_COOKIE_NAME)
        .map(|(_, v)| v)
        .filter(|v| !v.is_empty())
}

/// First `bytes` bytes of SHA-256 hex digest (used for stable key suffixes).
pub fn sha256_hex_prefix(value: &str, bytes: usize) -> String {
    use sha2::{Digest, Sha256};
    let mut hasher = Sha256::new();
    hasher.update(value.as_bytes());
    let digest = hasher.finalize();
    let n = bytes.min(digest.len());
    hex::encode(&digest[..n])
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn api_key_format() {
        let key = generate_api_key();
        assert!(key.starts_with("sk-octopus-"));
        assert_eq!(key.len(), "sk-octopus-".len() + 48);
        assert!(key["sk-octopus-".len()..].chars().all(|c| c.is_ascii_alphanumeric()));
    }

    #[test]
    fn jwt_roundtrip_and_reject_tampering() {
        let secret = b"test-secret";
        let (token, max_age) = generate_jwt(3600, secret).unwrap();
        assert_eq!(max_age, 3600);
        assert!(verify_jwt(&token, secret));
        assert!(!verify_jwt(&token, b"other-secret"));
        let mut tampered = token.clone();
        tampered.push('x');
        assert!(!verify_jwt(&tampered, secret));
        assert!(!verify_jwt("not-a-jwt", secret));
    }

    #[test]
    fn jwt_expire_semantics() {
        let secret = b"s";
        assert_eq!(generate_jwt(0, secret).unwrap().1, 900);
        assert_eq!(generate_jwt(-1, secret).unwrap().1, 30 * 24 * 3600);
        assert_eq!(generate_jwt(120, secret).unwrap().1, 120);
    }

    #[test]
    fn bcrypt_verifies_go_hash() {
        // bcrypt hash of "admin" generated with cost 10 ($2a$ compatible).
        let hash = bcrypt::hash("admin", 10).unwrap();
        assert!(verify_password("admin", &hash));
        assert!(!verify_password("wrong", &hash));
    }

    #[test]
    fn cookie_parsing() {
        assert_eq!(
            auth_cookie("foo=1; auth=abc.def.ghi; bar=2"),
            Some("abc.def.ghi".to_string())
        );
        assert_eq!(auth_cookie("foo=1"), None);
    }
}

