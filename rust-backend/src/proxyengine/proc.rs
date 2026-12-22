//! Platform-specific process helpers are implemented inline in `manager.rs`
//! (Linux: setsid + PR_SET_PDEATHSIG, process-group SIGTERM/SIGKILL; other
//! platforms: best-effort kill). This module is reserved for future split.
