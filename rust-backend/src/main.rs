use clap::{Parser, Subcommand};
use tracing_subscriber::EnvFilter;

use octonexus::config::Config;
use octonexus::state::AppState;

#[derive(Parser)]
#[command(name = "octopus", version, about = "all ai service in one place")]
struct Cli {
    #[command(subcommand)]
    command: Commands,
}

#[derive(Subcommand)]
enum Commands {
    Start {
        #[arg(long)]
        config: Option<String>,
    },
    Passwd {
        password: String,
        #[arg(long)]
        config: Option<String>,
    },
    Version,
}

fn init_tracing(level: &str) {
    let filter = EnvFilter::try_from_default_env()
        .unwrap_or_else(|_| EnvFilter::new(level));
    let _ = tracing_subscriber::fmt()
        .with_env_filter(filter)
        .with_target(false)
        .with_writer(std::io::stdout)
        .try_init();
}

fn main() {
    let cli = Cli::parse();
    match cli.command {
        Commands::Version => {
            println!("Version: {}", octonexus::config::APP_VERSION);
        }
        Commands::Passwd { password, config } => {
            let runtime = match tokio::runtime::Runtime::new() {
                Ok(r) => r,
                Err(e) => {
                    eprintln!("runtime error: {e}");
                    std::process::exit(1);
                }
            };
            let res = runtime.block_on(async move {
                let cfg = Config::load(config.as_deref().unwrap_or(""))?;
                let db = octonexus::db::init_db(&cfg.database.db_type, &cfg.database.path).await?;
                octonexus::op::user::set_password_cli(&db, &password).await?;
                db.close().await;
                Ok::<(), String>(())
            });
            match res {
                Ok(()) => {
                    println!("Password updated. Restart the running server to apply the change.");
                }
                Err(e) => {
                    eprintln!("error: {e}");
                    std::process::exit(1);
                }
            }
        }
        Commands::Start { config } => {
            if let Err(e) = run_start(config) {
                eprintln!("start error: {e}");
                std::process::exit(1);
            }
        }
    }
}

fn run_start(config_path: Option<String>) -> Result<(), String> {
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .map_err(|e| format!("build tokio runtime: {e}"))?;
    runtime.block_on(async move {
        let cfg = Config::load(config_path.as_deref().unwrap_or(""))?;
        init_tracing(&cfg.log.level);
        tracing::info!("Starting OctoNexus {} ({})", octonexus::config::APP_VERSION, cfg.listen_addr());

        let db = octonexus::db::init_db(&cfg.database.db_type, &cfg.database.path).await?;
        let state = AppState::init(db, cfg.clone()).await?;

        // Proxy pool init: ensure sing-box auth password, warm node cache, sync engine.
        if let Err(e) = octonexus::op::proxy_pool::proxy_pool_init(&state).await {
            tracing::warn!("proxy pool init warning: {e}");
        }

        octonexus::relay::state::spawn_pruner(state.clone());
        octonexus::task::init_and_spawn(state.clone());

        let app = octonexus::app::build_app(state.clone());
        let listener = tokio::net::TcpListener::bind(cfg.listen_addr())
            .await
            .map_err(|e| format!("bind {}: {e}", cfg.listen_addr()))?;
        tracing::info!("HTTP server listening on {}", cfg.listen_addr());

        let shutdown = shutdown_signal();
        let state_for_shutdown = state.clone();
        let server = axum::serve(
            listener,
            app.into_make_service_with_connect_info::<std::net::SocketAddr>(),
        )
        .with_graceful_shutdown(shutdown);
        if let Err(e) = server.await {
            tracing::error!("http server error: {e}");
        }

        // Shutdown LIFO: drain HTTP -> stop sing-box -> flush logs/stats -> close DB.
        if let Err(e) = octonexus::op::proxy_pool::proxy_pool_stop(&state).await {
            tracing::warn!("proxy pool stop: {e}");
        }
        if let Err(e) = octonexus::op::stats::save_cache(&state_for_shutdown).await {
            tracing::warn!("save cache: {e}");
        }
        state_for_shutdown.db.close().await;
        Ok(())
    })
}

async fn shutdown_signal() {
    let ctrl_c = async {
        let _ = tokio::signal::ctrl_c().await;
    };
    #[cfg(unix)]
    let terminate = async {
        if let Ok(mut sig) = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate()) {
            sig.recv().await;
        }
    };
    #[cfg(not(unix))]
    let terminate = std::future::pending::<()>();
    tokio::select! {
        _ = ctrl_c => {}
        _ = terminate => {}
    }
    tracing::info!("shutdown signal received");
}
