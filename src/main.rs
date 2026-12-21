mod cache;
mod enrollment;
mod headers;
mod inner;
mod relay;
mod replay;
mod stream;

use gateway_plugin_sdk::client::{PluginBuilder, PluginSession, SessionConfig};
use std::sync::Arc;
use tokio::sync::Semaphore;
use zeroize::Zeroizing;

#[tokio::main(flavor = "multi_thread", worker_threads = 2)]
async fn main() {
    if std::env::args().nth(1).as_deref() == Some("--generate-inner-key") {
        println!("{}", inner::gen_key());
        return;
    }
    if std::env::args_os()
        .nth(1)
        .is_some_and(|v| v == "--build-info")
    {
        println!(
            "codex-relay-edge {} flush_ms={} batch_bytes={} rpc_data_bytes={}",
            env!("CARGO_PKG_VERSION"),
            stream::FLUSH_AFTER.as_millis(),
            stream::BATCH_LIMIT_BYTES,
            stream::RPC_DATA_BYTES,
        );
        return;
    }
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
            !v.starts_with(inner::PREFIX)
                && (32..=128).contains(&v.len())
                && v.bytes()
                    .all(|c| c.is_ascii_alphanumeric() || c == b'-' || c == b'_')
        })
        .ok_or("incomplete configuration")?;
    let cfg = &session.handshake().configuration;
    let mode = inner::Mode::parse(
        cfg.get("inner-policy")
            .and_then(|v| v.as_str())
            .unwrap_or("off"),
    )
    .ok_or("invalid inner policy")?;
    let ik = cfg
        .get("inner-key")
        .and_then(|v| v.as_str())
        .filter(|v| !v.is_empty())
        .map(|v| inner::key(v).ok_or("invalid inner key"))
        .transpose()?;
    let state = Arc::new(relay::State {
        key: Zeroizing::new(key.as_bytes().to_vec()),
        inner: Arc::new(inner::Server::new(
            mode,
            ik,
            cfg.get("inner-state-dir").and_then(|v| v.as_str()),
            &session.handshake().instance_id,
            cfg.get("inner-public-endpoint").and_then(|v| v.as_str()),
        )?),
        cache: Arc::new(cache::Cache::default()),
        slots: Arc::new(Semaphore::new(8)),
    });
    if let Err(reason) = enrollment::start(cfg, state.clone()).await {
        if mode != inner::Mode::Off {
            return Err(reason.into());
        }
        // An optional control endpoint must never prevent an existing 0.2.0 client using unprotected/off.
        // Upgraded pinned clients will see unverifiable policy and fail closed.
        eprintln!("optional pairing origin unavailable: {reason}");
    }
    session.set_call_budgets([(gateway_plugin_sdk::Stage::Http, 600_000)].into())?;
    let admin = state.inner.clone();
    let registration = serde_json::from_value(serde_json::json!({
      "routes":[{"method":"GET","path":"transport","response_content_types":["application/json"]}],
      "resources":[{"path":"ui/transport.html"}],
      "pages":[{"id":"inner-transport","title":"Inner transport","description":"Configured protection and observed relay traffic","entry":"ui/transport.html","icon":null}]
    }))?;
    let plugin = PluginBuilder::from_json(include_bytes!("../plugin.json"))?
        .management(registration, move |call| {
            let admin = admin.clone();
            async move {
                let (code, data) = match (call.request.method.as_str(), call.request.path.as_str())
                {
                    ("GET", "transport") => (200, admin.stats()),
                    _ => (404, serde_json::json!({})),
                };
                Ok(gateway_plugin_sdk::client::TypedReply::new(
                    gateway_plugin_sdk::call::management::ManagementResponse {
                        status: code,
                        content_type: "application/json".into(),
                        headers: vec![headers::val("cache-control", "no-store")],
                    },
                )
                .with_payload(data.to_string().into_bytes()))
            }
        })?
        .middleware(move |call: relay::Incoming| {
            let state = state.clone();
            async move { relay::handle(call.0, state).await }
        })?
        .build()?;
    session.run(plugin).await?;
    Ok(())
}
