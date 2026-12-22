use std::io::{Read, Write};
use std::path::{Component, Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

use axum::extract::State;
use axum::response::Response;
use serde::Deserialize;

use crate::state::AppState;

const UPDATE_URL: &str = "https://github.com/bestruirui/octopus/releases/latest/download";
const UPDATE_API_URL: &str = "https://api.github.com/repos/bestruirui/octopus/releases/latest";

#[derive(Debug, Default, Deserialize, serde::Serialize)]
pub struct LatestInfo {
    #[serde(default)]
    pub tag_name: String,
    #[serde(default)]
    pub published_at: String,
    #[serde(default)]
    pub body: String,
    #[serde(default)]
    pub message: String,
}

async fn do_update_request(state: &AppState, url: &str, use_proxy: bool) -> Result<Vec<u8>, String> {
    let client = if use_proxy {
        let proxy_url = state
            .setting_get_string(crate::settings::KEY_PROXY_URL)
            .unwrap_or_default();
        if proxy_url.trim().is_empty() {
            return Err("proxy url is empty".into());
        }
        state.rhttp.system(proxy_url.trim())?
    } else {
        state.rhttp.direct()?
    };
    let mut builder = client
        .get(url)
        .header(reqwest::header::USER_AGENT, format!("octopus/{}", crate::config::APP_VERSION));
    if let Ok(pat) = std::env::var("OCTOPUS_GITHUB_PAT") {
        if !pat.trim().is_empty() {
            builder = builder.header(reqwest::header::AUTHORIZATION, format!("Bearer {}", pat.trim()));
        }
    }
    let resp = tokio::time::timeout(Duration::from_secs(30), builder.send())
        .await
        .map_err(|_| "request timeout".to_string())?
        .map_err(|e| e.to_string())?;
    let bytes = resp.bytes().await.map_err(|e| e.to_string())?;
    Ok(bytes.to_vec())
}

async fn do_request_with_fallback(state: &AppState, url: &str) -> Result<Vec<u8>, String> {
    match do_update_request(state, url, false).await {
        Ok(data) => Ok(data),
        Err(e) => {
            tracing::warn!("direct request failed, trying with proxy: {e}");
            do_update_request(state, url, true).await
        }
    }
}

pub async fn latest(State(state): State<Arc<AppState>>) -> Response {
    let body = match do_request_with_fallback(&state, UPDATE_API_URL).await {
        Ok(b) => b,
        Err(e) => return crate::resp::error(500, e),
    };
    let info: LatestInfo = match serde_json::from_slice(&body) {
        Ok(v) => v,
        Err(e) => return crate::resp::error(500, e.to_string()),
    };
    if !info.message.is_empty() {
        return crate::resp::error(500, format!("failed to get latest info: {}", info.message));
    }
    crate::resp::success(info)
}

pub async fn now_version() -> Response {
    crate::resp::success(crate::config::APP_VERSION)
}

fn download_filename() -> Result<&'static str, String> {
    let os = std::env::consts::OS;
    let arch = std::env::consts::ARCH;
    let name = match (os, arch) {
        ("windows", "x86_64") => "octopus-windows-amd64.zip",
        ("macos", "x86_64") => "octopus-darwin-amd64.zip",
        ("macos", "aarch64") => "octopus-darwin-arm64.zip",
        ("linux", "x86") => "octopus-linux-386.zip",
        ("linux", "x86_64") => "octopus-linux-amd64.zip",
        ("linux", "arm") => "octopus-linux-arm.zip",
        ("linux", "aarch64") => "octopus-linux-arm64.zip",
        ("android", "x86") => "octopus-android-386.zip",
        ("android", "x86_64") => "octopus-android-amd64.zip",
        ("android", "arm") => "octopus-android-arm.zip",
        ("android", "aarch64") => "octopus-android-arm64.zip",
        _ => return Err(format!("unsupported platform: {os}/{arch}")),
    };
    Ok(name)
}

fn unzip_to(data: &[u8], dest: &Path) -> Result<(), String> {
    let reader = std::io::Cursor::new(data);
    let mut archive = zip::ZipArchive::new(reader).map_err(|e| e.to_string())?;
    for i in 0..archive.len() {
        let mut file = archive.by_index(i).map_err(|e| e.to_string())?;
        let name = file.name().to_string();
        let rel = Path::new(&name);
        if rel.is_absolute()
            || rel
                .components()
                .any(|c| matches!(c, Component::ParentDir | Component::RootDir | Component::Prefix(_)))
        {
            return Err(format!("invalid file path: {name}"));
        }
        let out_path = dest.join(rel);
        if file.is_dir() {
            std::fs::create_dir_all(&out_path).map_err(|e| e.to_string())?;
            continue;
        }
        if let Some(mode) = file.unix_mode() {
            if mode & 0o170000 == 0o120000 {
                continue;
            }
        }
        if let Some(parent) = out_path.parent() {
            std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
        }
        let mut out = std::fs::File::create(&out_path).map_err(|e| e.to_string())?;
        let mut buf = Vec::new();
        file.read_to_end(&mut buf).map_err(|e| e.to_string())?;
        out.write_all(&buf).map_err(|e| e.to_string())?;
        if let Some(mode) = file.unix_mode() {
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                let _ = std::fs::set_permissions(&out_path, std::fs::Permissions::from_mode(mode & 0o777));
            }
            let _ = mode;
        }
    }
    Ok(())
}

fn copy_file(src: &Path, dst: &Path) -> Result<(), String> {
    let mut input = std::fs::File::open(src).map_err(|e| e.to_string())?;
    if let Some(parent) = dst.parent() {
        std::fs::create_dir_all(parent).map_err(|e| e.to_string())?;
    }
    let mut output = std::fs::File::create(dst).map_err(|e| e.to_string())?;
    std::io::copy(&mut input, &mut output)
        .map_err(|e| e.to_string())?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(dst, std::fs::Permissions::from_mode(0o755));
    }
    Ok(())
}

pub async fn update_func(State(state): State<Arc<AppState>>) -> Response {
    if let Err(e) = update_core(&state).await {
        return crate::resp::error(500, e);
    }
    crate::resp::success("update success")
}

async fn update_core(state: &Arc<AppState>) -> Result<(), String> {
    let filename = download_filename()?;
    let download_url = format!("{UPDATE_URL}/{filename}");
    let data = do_request_with_fallback(state, &download_url).await?;
    let exec_path: PathBuf = std::env::current_exe().map_err(|e| e.to_string())?;
    let exec_name = exec_path
        .file_name()
        .and_then(|n| n.to_str())
        .ok_or_else(|| "invalid executable path".to_string())?
        .to_string();
    let tmp_dir = std::env::temp_dir().join(format!("{exec_name}-update-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&tmp_dir);
    std::fs::create_dir_all(&tmp_dir).map_err(|e| e.to_string())?;
    let result = (|| -> Result<(), String> {
        unzip_to(&data, &tmp_dir)?;
        let new_exec = tmp_dir.join(&exec_name);
        if !new_exec.is_file() {
            return Err("new executable not found in archive root".into());
        }
        let old_path = PathBuf::from(format!("{}.old", exec_path.display()));
        std::fs::rename(&exec_path, &old_path).map_err(|e| e.to_string())?;
        if let Err(e) = copy_file(&new_exec, &exec_path) {
            let _ = std::fs::rename(&old_path, &exec_path);
            return Err(e);
        }
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            if let Ok(meta) = std::fs::metadata(&old_path) {
                let _ = std::fs::set_permissions(&exec_path, std::fs::Permissions::from_mode(meta.permissions().mode()));
            }
        }
        let _ = std::fs::remove_file(&old_path);
        Ok(())
    })();
    let _ = std::fs::remove_dir_all(&tmp_dir);
    result?;
    tracing::info!("update core success, restarting {}", exec_path.display());
    restart_executable(&exec_path);
    Ok(())
}

fn restart_executable(exec_path: &Path) {
    let args: Vec<std::ffi::OsString> = std::env::args_os().skip(1).collect();
    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        let err = std::process::Command::new(exec_path).args(&args).exec();
        tracing::error!("restarting failed: {err}");
        std::process::exit(1);
    }
    #[cfg(not(unix))]
    {
        let _ = exec_path;
        match std::process::Command::new(exec_path).args(&args).spawn() {
            Ok(_) => std::process::exit(0),
            Err(e) => tracing::error!("restarting failed: {e}"),
        }
    }
}
