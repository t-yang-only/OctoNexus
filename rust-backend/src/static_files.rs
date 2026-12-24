//! Embedded frontend static file serving (mirrors `internal/server/middleware/static.go`).
//!
//! Reuses the existing Vite build output at `../static/out` via `rust-embed`,
//! supporting `.gz` negotiation, immutable asset caching and SPA fallback.

use axum::http::{header, HeaderMap, StatusCode};
use axum::response::{IntoResponse, Response};
use rust_embed::RustEmbed;

#[derive(RustEmbed)]
#[folder = "../static/out"]
struct Assets;

fn content_type_for(path: &str) -> &'static str {
    let ext = path.rsplit('.').next().unwrap_or("").to_ascii_lowercase();
    match ext.as_str() {
        "html" => "text/html; charset=utf-8",
        "js" | "mjs" => "text/javascript; charset=utf-8",
        "css" => "text/css; charset=utf-8",
        "json" => "application/json",
        "svg" => "image/svg+xml",
        "png" => "image/png",
        "jpg" | "jpeg" => "image/jpeg",
        "ico" => "image/x-icon",
        "webp" => "image/webp",
        "woff" => "font/woff",
        "woff2" => "font/woff2",
        "ttf" => "font/ttf",
        "txt" => "text/plain; charset=utf-8",
        "map" => "application/json",
        "wasm" => "application/wasm",
        _ => "application/octet-stream",
    }
}

fn accepts_gzip(headers: &HeaderMap) -> bool {
    headers
        .get(header::ACCEPT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(|v| v.to_ascii_lowercase().contains("gzip"))
        .unwrap_or(false)
}

fn serve_file(path: &str, headers: &HeaderMap) -> Option<Response> {
    let key = path.trim_start_matches('/');
    let gz_name = format!("{key}.gz");
    let gz = Assets::get(&gz_name);
    let raw = Assets::get(key);
    let accepts = accepts_gzip(headers);

    let (bytes, encoding, content_type) = if accepts {
        match (gz, raw) {
            (Some(f), _) => (f.data.into_owned(), Some("gzip"), content_type_for(key)),
            (None, Some(f)) => (f.data.into_owned(), None, content_type_for(key)),
            (None, None) => return None,
        }
    } else {
        match (raw, gz) {
            (Some(f), _) => (f.data.into_owned(), None, content_type_for(key)),
            (None, Some(f)) => {
                // Only .gz exists: inflate for clients without gzip support.
                let inflated = inflate_gzip(&f.data)?;
                (inflated, None, content_type_for(key))
            }
            (None, None) => return None,
        }
    };

    let mut res = (StatusCode::OK, bytes).into_response();
    let h = res.headers_mut();
    h.insert(header::CONTENT_TYPE, header::HeaderValue::from_static(content_type));
    if let Some(enc) = encoding {
        h.insert(header::CONTENT_ENCODING, header::HeaderValue::from_static(enc));
        h.insert(header::VARY, header::HeaderValue::from_static("Accept-Encoding"));
    }
    let cache = if key.starts_with("assets/") {
        "public, max-age=31536000, immutable"
    } else {
        "no-cache"
    };
    h.insert(header::CACHE_CONTROL, header::HeaderValue::from_static(cache));
    Some(res)
}

fn inflate_gzip(data: &[u8]) -> Option<Vec<u8>> {
    use std::io::Read;
    let mut decoder = flate2::read::GzDecoder::new(data);
    let mut out = Vec::new();
    decoder.read_to_end(&mut out).ok()?;
    Some(out)
}

/// Whether the exact static file (or its `.gz` form) exists in the embedded assets.
pub fn exists(path: &str) -> bool {
    let clean = if path.is_empty() || path == "/" { "index.html" } else { path.trim_start_matches('/') };
    Assets::get(clean).is_some() || Assets::get(&format!("{clean}.gz")).is_some()
}

/// Serve a static path (already cleaned, starting with `/`). Returns 404 when
/// nothing matches (caller handles SPA fallback).
pub fn serve(path: &str, headers: &HeaderMap) -> Response {
    let clean = if path.is_empty() || path == "/" { "/index.html" } else { path };
    if let Some(res) = serve_file(clean, headers) {
        return res;
    }
    not_found_plain()
}

/// SPA fallback: serve `index.html` for any non-API path.
pub fn serve_spa(headers: &HeaderMap) -> Response {
    if let Some(res) = serve_file("/index.html", headers) {
        return res;
    }
    not_found_plain()
}

/// Go gin returns plain-text `404 page not found` for unmatched routes.
pub fn not_found_plain() -> Response {
    (StatusCode::NOT_FOUND, "404 page not found").into_response()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn embedded_assets_contain_index() {
        assert!(Assets::get("index.html.gz").is_some() || Assets::get("index.html").is_some(), "index missing");
        assert!(Assets::get("favicon.ico").is_some());
    }

    #[test]
    fn content_types() {
        assert_eq!(content_type_for("/assets/a.js"), "text/javascript; charset=utf-8");
        assert_eq!(content_type_for("/assets/a.css"), "text/css; charset=utf-8");
        assert_eq!(content_type_for("/index.html"), "text/html; charset=utf-8");
    }

    #[test]
    fn gzip_negotiation() {
        let mut h = HeaderMap::new();
        h.insert(header::ACCEPT_ENCODING, header::HeaderValue::from_static("gzip, deflate"));
        let res = serve("/index.html", &h);
        assert_eq!(res.status(), StatusCode::OK);
        assert_eq!(
            res.headers().get(header::CONTENT_ENCODING).and_then(|v| v.to_str().ok()),
            Some("gzip")
        );
        let res2 = serve("/does-not-exist", &HeaderMap::new());
        assert_eq!(res2.status(), StatusCode::NOT_FOUND);
    }
}
