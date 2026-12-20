mod cache;
mod headers;
mod relay;
mod stream;

use gateway_plugin_sdk::client::{PluginBuilder, PluginSession, SessionConfig};
use std::sync::Arc;
use tokio::sync::Semaphore;
use zeroize::Zeroizing;

#[tokio::main(flavor = "multi_thread", worker_threads = 2)]
async fn main() {
    if start().await.is_err() {
        eprintln!("relay-edge: initialization or host session failed");
        std::process::exit(1);
    }
}
async fn start() -> Result<(), Box<dyn std::error::Error>> {
    let mut session = PluginSession::accept(
        tokio::io::stdin(),
        tokio::io::stdout(),
        SessionConfig::default(),
    )
    .await?;
    let key = session
        .handshake()
        .configuration
        .get("relay-key")
        .and_then(|v| v.as_str())
        .filter(|v| {
            (32..=128).contains(&v.len())
                && v.bytes()
                    .all(|c| c.is_ascii_alphanumeric() || c == b'-' || c == b'_')
        })
        .ok_or("incomplete configuration")?;
    let state = Arc::new(relay::State {
        key: Zeroizing::new(key.as_bytes().to_vec()),
        cache: Arc::new(cache::Cache::default()),
        slots: Arc::new(Semaphore::new(8)),
    });
    session.set_call_budgets([(gateway_plugin_sdk::Stage::Http, 600_000)].into())?;
    let plugin = PluginBuilder::from_json(include_bytes!("../plugin.json"))?
        .middleware(move |call: relay::Incoming| {
            let state = state.clone();
            async move { relay::handle(call.0, state).await }
        })?
        .build()?;
    session.run(plugin).await?;
    Ok(())
}
