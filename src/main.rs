mod cache;
mod enrollment;
mod headers;
mod inner;
mod relay;
mod replay;
mod settings;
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
    let original = &session.handshake().configuration;
    let profile = settings::profile_path(original, &session.handshake().instance_id);
    let mode_before_profile =
        inner::Mode::parse(original["inner-policy"].as_str().unwrap_or("off"))
            .ok_or("invalid inner policy")?;
    let mut effective = match settings::with_profile(original, profile.as_deref()) {
        Ok(c) => c,
        Err(_) if mode_before_profile == inner::Mode::Off => original.clone(),
        Err(e) => return Err(e.into()),
    };
    // Stock RS clears the child environment. The account-home fallback is stable across
    // extracted package generations and applies to existing replay and origin storage too.
    if effective.get("inner-state-dir").is_none() {
        if let Some(dir) = profile
            .as_deref()
            .and_then(std::path::Path::parent)
            .and_then(std::path::Path::to_str)
        {
            effective["inner-state-dir"] = dir.into();
        }
    }
    let cfg = &effective;
    let mode = inner::Mode::parse(
        cfg.get("inner-policy")
            .and_then(|v| v.as_str())
            .unwrap_or("off"),
    )
    .ok_or("invalid inner policy")?;
    let mut ik = cfg
        .get("inner-key")
        .and_then(|v| v.as_str())
        .filter(|v| !v.is_empty())
        .map(|v| inner::key(v).ok_or("invalid inner key"))
        .transpose()?;
    if mode == inner::Mode::Forward && ik.is_none() {
        if !settings::origin_configured(cfg) {
            return Err("trusted pairing is not configured".into());
        }
        ik = Some(settings::high_from_state(profile.as_deref())?);
    }
    // Seeing existing material never rotates it. Record its existence while it is available
    // so deleting the secret cannot become an implicit reset through the normal settings page.
    if ik.is_some() {
        if let Err(reason) = settings::remember_high(profile.as_deref()) {
            // Preserve legacy manually supplied keys on read-only deployments; auto-provisioning
            // requires an owner-private writable state directory and will fail closed without it.
            eprintln!("{reason}");
        }
    }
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
    let mut origin_ready = settings::origin_configured(cfg);
    if let Err(reason) = enrollment::start(cfg, state.clone()).await {
        origin_ready = false;
        if mode != inner::Mode::Off {
            return Err(reason.into());
        }
        // An optional control endpoint must never prevent an existing 0.2.0 client using unprotected/off.
        // Upgraded pinned clients will see unverifiable policy and fail closed.
        eprintln!("optional pairing origin unavailable: {reason}");
    }
    session.set_call_budgets([(gateway_plugin_sdk::Stage::Http, 600_000)].into())?;
    let admin = state.inner.clone();
    let page = Arc::new(settings::Page {
        id: session.handshake().instance_id.clone(),
        artifact: session.handshake().artifact_sha256.clone(),
        origin_ready: tokio::sync::Mutex::new(origin_ready),
        state: state.clone(),
        profile,
    });
    let registration = serde_json::from_value(serde_json::json!({
      "routes":[{"method":"GET","path":"transport","response_content_types":["application/json"]},
                {"method":"GET","path":"settings","response_content_types":["application/json"]},
                {"method":"POST","path":"settings","request_content_types":["application/json"],"response_content_types":["application/json"]}],
      "resources":[{"path":"ui/transport.html"}],
      "pages":[{"id":"inner-transport","title":"Relay protection","description":"See the active relay connection","entry":"ui/transport.html","icon":null}]
    }))?;
    let plugin = PluginBuilder::from_json(include_bytes!("../plugin.json"))?
        .management(registration, move |call| {
            let admin = admin.clone();
            let page = page.clone();
            async move {
                let (code, data) = match (call.request.method.as_str(), call.request.path.as_str())
                {
                    ("GET", "transport") => (200, admin.stats()),
                    (method @ ("GET" | "POST"), "settings")
                        if call.context.stage == gateway_plugin_sdk::Stage::Management
                            && call.request.query.is_empty() =>
                    {
                        page.request(&call.host, method, &call.payload).await
                    }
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
