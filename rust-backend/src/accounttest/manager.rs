//! On-demand verified Dubias reference cache shared with the Go backend format.

use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::Value;
use sha2::{Digest, Sha256};
use tokio::sync::Mutex;

use super::dubias_core::Detector;
use super::types::FingerprintStatus;

const SOURCE_URLS: [&str; 2] = [
    "https://lm.ikale.io/data/",
    "https://cdn.jsdmirror.com/npm/lmfpd-data@latest/",
];
const CACHE_TTL_MS: i64 = 86_400_000;
const MAX_COMPRESSED_BYTES: usize = 64 * 1024 * 1024;
const MAX_DETECTOR_BYTES: usize = 64 * 1024 * 1024;
const MAX_BUNDLE_BYTES: usize = 1024 * 1024;
const DETECTOR_FILE: &str = "shared_detector.bin";

struct Inner {
    detector: Option<Arc<Detector>>,
    status: FingerprintStatus,
}

pub struct FingerprintManager {
    cache_path: PathBuf,
    inner: Mutex<Inner>,
    refresh_lock: Mutex<()>,
}

struct CachedData {
    detector: Arc<Detector>,
    version: String,
    checked_at_ms: i64,
}

fn base_status() -> FingerprintStatus {
    FingerprintStatus {
        ready: false,
        stale: true,
        source_url: SOURCE_URLS[0].to_string(),
        ..Default::default()
    }
}

fn now_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as i64)
        .unwrap_or_default()
}

fn modified_ms(meta: &std::fs::Metadata) -> i64 {
    meta.modified()
        .ok()
        .and_then(|t| t.duration_since(UNIX_EPOCH).ok())
        .map(|d| d.as_millis() as i64)
        .unwrap_or_else(now_ms)
}

fn sha256_hex(bytes: &[u8]) -> String {
    hex::encode(Sha256::digest(bytes))
}

struct BundleInfo {
    sha256: String,
    parts: Vec<String>,
}

fn parse_bundle(bundle: &[u8]) -> Result<BundleInfo, String> {
    let value: Value = serde_json::from_slice(bundle).map_err(|e| e.to_string())?;
    if value["schema"] != "lmfpd-data-v1" || value["detector_schema"] != "shared-detector-v2" {
        return Err("incompatible Dubias bundle schema".into());
    }
    if !value["models"]
        .as_array()
        .is_some_and(|models| (2..=1024).contains(&models.len()))
    {
        return Err("invalid Dubias model list".into());
    }
    let file = &value["files"][DETECTOR_FILE];
    let sha256 = file["sha256"]
        .as_str()
        .filter(|s| s.len() == 64 && s.bytes().all(|b| b.is_ascii_hexdigit()))
        .ok_or_else(|| "invalid Dubias detector checksum".to_string())?
        .to_string();
    let parts = file["parts"]
        .as_array()
        .ok_or_else(|| "invalid Dubias chunk list".to_string())?
        .iter()
        .map(|v| v.as_str().map(str::to_string))
        .collect::<Option<Vec<_>>>()
        .ok_or_else(|| "invalid Dubias chunk list".to_string())?;
    if parts.is_empty() || parts.len() > 32 {
        return Err("invalid Dubias chunk list".into());
    }
    for (index, part) in parts.iter().enumerate() {
        let prefix = format!("{DETECTOR_FILE}.");
        let suffix = format!(".{index}.zst");
        let valid = part
            .strip_prefix(&prefix)
            .and_then(|s| s.strip_suffix(&suffix))
            .is_some_and(|hash| {
                hash.len() == 16 && hash.bytes().all(|b| b.is_ascii_hexdigit())
            });
        if !valid {
            return Err("unsafe Dubias chunk name".into());
        }
    }
    Ok(BundleInfo { sha256, parts })
}

fn read_cache(path: &Path) -> Result<CachedData, String> {
    let meta = std::fs::metadata(path).map_err(|e| e.to_string())?;
    let content = std::fs::read(path).map_err(|e| e.to_string())?;
    if content.len() < 4 || content.len() > MAX_BUNDLE_BYTES + MAX_DETECTOR_BYTES + 4 {
        return Err("reference data cache is invalid".into());
    }
    let length = u32::from_le_bytes([content[0], content[1], content[2], content[3]]) as usize;
    if length == 0 || length > MAX_BUNDLE_BYTES || 4 + length > content.len() {
        return Err("reference data cache is invalid".into());
    }
    let bundle = &content[4..4 + length];
    let detector_bytes = &content[4 + length..];
    let info = parse_bundle(bundle)?;
    if sha256_hex(detector_bytes) != info.sha256 {
        return Err("cached detector checksum mismatch".into());
    }
    let detector = Detector::from_bytes(bundle, detector_bytes).map_err(|e| e.to_string())?;
    Ok(CachedData {
        detector: Arc::new(detector),
        version: info.sha256,
        checked_at_ms: modified_ms(&meta),
    })
}

fn write_cache(path: &Path, bundle: &[u8], detector: &[u8]) -> Result<(), String> {
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
    }
    let mut content = Vec::with_capacity(4 + bundle.len() + detector.len());
    content.extend_from_slice(&(bundle.len() as u32).to_le_bytes());
    content.extend_from_slice(bundle);
    content.extend_from_slice(detector);
    let suffix: String = {
        let mut bytes = [0u8; 8];
        rand::RngCore::fill_bytes(&mut rand::rngs::OsRng, &mut bytes);
        bytes.iter().map(|b| format!("{b:02x}")).collect()
    };
    let mut tmp = path.as_os_str().to_os_string();
    tmp.push(format!(".tmp-{suffix}"));
    let tmp = PathBuf::from(tmp);
    std::fs::write(&tmp, content).map_err(|e| e.to_string())?;
    if let Err(error) = std::fs::rename(&tmp, path) {
        let _ = std::fs::remove_file(&tmp);
        return Err(error.to_string());
    }
    Ok(())
}

async fn fetch_bytes(client: &reqwest::Client, url: &str, limit: usize, timeout: Duration) -> Result<Vec<u8>, String> {
    let response = tokio::time::timeout(timeout, client.get(url).send())
        .await
        .map_err(|_| "download timed out".to_string())?
        .map_err(|e| e.without_url().to_string())?
        .error_for_status()
        .map_err(|e| e.without_url().to_string())?;
    let mut response = response;
    let mut out = Vec::new();
    while let Some(chunk) = response.chunk().await.map_err(|e| e.without_url().to_string())? {
        if out.len() + chunk.len() > limit {
            return Err("Dubias download too large".into());
        }
        out.extend_from_slice(&chunk);
    }
    Ok(out)
}

fn touch_cache(path: &Path) {
    if let Ok(file) = std::fs::OpenOptions::new().write(true).open(path) {
        let _ = file.set_modified(SystemTime::now());
    }
}

async fn refresh_from(
    client: &reqwest::Client,
    source: &str,
    cache_path: &Path,
    cached_version: &str,
) -> Result<Option<CachedData>, String> {
    let bundle = fetch_bytes(client, &format!("{source}bundle.json"), MAX_BUNDLE_BYTES, Duration::from_secs(15)).await?;
    let info = parse_bundle(&bundle)?;
    if !cached_version.is_empty() && info.sha256 == cached_version {
        touch_cache(cache_path);
        return Ok(None);
    }
    let mut compressed = Vec::new();
    for part in &info.parts {
        let remaining = MAX_COMPRESSED_BYTES.saturating_sub(compressed.len());
        if remaining == 0 {
            return Err("Dubias download too large".into());
        }
        let chunk = fetch_bytes(client, &format!("{source}chunks/{part}"), remaining, Duration::from_secs(120)).await?;
        compressed.extend_from_slice(&chunk);
    }
    let detector_bytes = tokio::task::spawn_blocking(move || -> Result<Vec<u8>, String> {
        use std::io::Read;
        let mut decoder = ruzstd::decoding::StreamingDecoder::new(compressed.as_slice())
            .map_err(|e| e.to_string())?;
        let mut out = Vec::new();
        decoder.read_to_end(&mut out).map_err(|e| e.to_string())?;
        Ok(out)
    })
    .await
    .map_err(|e| e.to_string())??;
    if detector_bytes.len() > MAX_DETECTOR_BYTES {
        return Err("Dubias detector is too large".into());
    }
    if sha256_hex(&detector_bytes) != info.sha256 {
        return Err("detector SHA-256 mismatch".into());
    }
    let detector = Detector::from_bytes(&bundle, &detector_bytes).map_err(|e| e.to_string())?;
    write_cache(cache_path, &bundle, &detector_bytes)?;
    Ok(Some(CachedData {
        detector: Arc::new(detector),
        version: info.sha256,
        checked_at_ms: now_ms(),
    }))
}

async fn download_detector(cache_path: &Path, cached_version: &str) -> Result<Option<CachedData>, String> {
    let client = reqwest::Client::builder()
        .connect_timeout(Duration::from_secs(30))
        .user_agent(format!("OctoNexus/{} (Dubias)", crate::config::APP_VERSION))
        .build()
        .map_err(|e| e.to_string())?;
    let mut failures = Vec::new();
    for source in SOURCE_URLS {
        match refresh_from(&client, source, cache_path, cached_version).await {
            Ok(result) => return Ok(result),
            Err(error) => failures.push(format!("{source} ({error})")),
        }
    }
    Err(format!("cannot download reference data from {}", failures.join(", ")))
}

fn status_from_cache(cached: &CachedData) -> FingerprintStatus {
    FingerprintStatus {
        ready: true,
        detector_sha256: Some(cached.version.clone()),
        built_at: Some(cached.detector.built_at().to_string()),
        model_count: Some(cached.detector.model_count()),
        reference_models: cached.detector.model_ids(),
        sample_count: Some(cached.detector.sample_count()),
        last_checked_at: Some(cached.checked_at_ms),
        stale: now_ms().saturating_sub(cached.checked_at_ms) >= CACHE_TTL_MS,
        source_url: SOURCE_URLS[0].to_string(),
        error: None,
    }
}

impl FingerprintManager {
    pub fn new(cache_path: PathBuf) -> Self {
        Self {
            cache_path,
            inner: Mutex::new(Inner {
                detector: None,
                status: base_status(),
            }),
            refresh_lock: Mutex::new(()),
        }
    }

    pub async fn status(&self) -> FingerprintStatus {
        let mut inner = self.inner.lock().await;
        if inner.detector.is_none() {
            if let Ok(cached) = read_cache(&self.cache_path) {
                inner.detector = Some(cached.detector.clone());
                inner.status = status_from_cache(&cached);
            }
        }
        if let Some(last) = inner.status.last_checked_at {
            inner.status.stale = now_ms().saturating_sub(last) >= CACHE_TTL_MS;
        }
        inner.status.clone()
    }

    pub async fn refresh(&self) -> FingerprintStatus {
        let _guard = self.refresh_lock.lock().await;
        let version = {
            let mut inner = self.inner.lock().await;
            if inner.detector.is_none() {
                if let Ok(cached) = read_cache(&self.cache_path) {
                    let status = status_from_cache(&cached);
                    inner.detector = Some(cached.detector);
                    inner.status = status;
                }
            }
            inner
                .status
                .detector_sha256
                .clone()
                .unwrap_or_default()
        };
        match download_detector(&self.cache_path, &version).await {
            Ok(Some(cached)) => {
                let mut inner = self.inner.lock().await;
                inner.detector = Some(cached.detector.clone());
                inner.status = status_from_cache(&cached);
                inner.status.clone()
            }
            Ok(None) => {
                let mut inner = self.inner.lock().await;
                if let Ok(cached) = read_cache(&self.cache_path) {
                    let status = status_from_cache(&cached);
                    inner.detector = Some(cached.detector);
                    inner.status = status;
                } else if inner.status.ready {
                    inner.status.last_checked_at = Some(now_ms());
                    inner.status.stale = false;
                }
                inner.status.error = None;
                inner.status.clone()
            }
            Err(error) => {
                let mut inner = self.inner.lock().await;
                inner.status.error = Some(error);
                inner.status.clone()
            }
        }
    }

    pub async fn ensure(&self) -> Result<(Arc<Detector>, FingerprintStatus), String> {
        {
            let mut inner = self.inner.lock().await;
            if inner.detector.is_none() {
                if let Ok(cached) = read_cache(&self.cache_path) {
                    inner.detector = Some(cached.detector.clone());
                    inner.status = status_from_cache(&cached);
                }
            }
            if let Some(detector) = inner.detector.clone() {
                if let Some(last) = inner.status.last_checked_at {
                    inner.status.stale = now_ms().saturating_sub(last) >= CACHE_TTL_MS;
                }
                return Ok((detector, inner.status.clone()));
            }
        }
        let status = self.refresh().await;
        let inner = self.inner.lock().await;
        match inner.detector.clone() {
            Some(detector) => Ok((detector, inner.status.clone())),
            None => Err(status
                .error
                .clone()
                .unwrap_or_else(|| "Dubias reference data unavailable".to_string())),
        }
    }
}
