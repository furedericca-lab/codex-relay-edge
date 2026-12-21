mod cache;
mod enrollment;
mod headers;
mod inner;
mod relay;
mod replay;
mod settings;
mod shared_pair;
mod stream;

use gateway_plugin_sdk::client::{PluginBuilder, PluginSession, SessionConfig};
use std::sync::Arc;
use tokio::sync::Semaphore;
use zeroize::Zeroizing;

#[tokio::main(flavor = "multi_thread", worker_threads = 2)]
async fn main() {
    if std::env::args().nth(1).as_deref() == Some("--provision-pairing-key") {
        use std::io::IsTerminal;
        if !std::io::stdout().is_terminal() {
            eprintln!(
                "use a trusted local terminal or SSH session; do not pipe the pairing key to logs"
            );
            std::process::exit(2);
        }
        let args: Vec<_> = std::env::args().skip(2).collect();
        if !(1..=2).contains(&args.len()) {
            eprintln!("usage: relay-edge --provision-pairing-key INSTANCE_ID [PRIVATE_STATE_DIR]");
            std::process::exit(2);
        }
        let mut cfg = serde_json::json!({});
        if let Some(dir) = args.get(1) {
            cfg["inner-state-dir"] = serde_json::json!(dir);
        }
        let profile = settings::profile_path(&cfg, &args[0]);
        match shared_pair::provision(profile.as_deref()) {
            Ok(key) => println!(
                "{}",
                zeroize::Zeroizing::new(shared_pair::render(&key)).as_str()
            ),
            Err(_) => {
                eprintln!(
                    "could not provision a pairing key; check the RS service account and private state"
                );
                std::process::exit(1);
            }
        }
        return;
    }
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
    let mut shared = match shared_pair::load(profile.as_deref()) {
        Ok(v) => v,
        Err(_)
            if matches!(
                original["inner-policy"].as_str(),
                None | Some("off" | "關閉")
            ) =>
        {
            None
        }
        Err(e) => return Err(e.into()),
    };
    let mode_before_profile =
        inner::Mode::parse(original["inner-policy"].as_str().unwrap_or("off"))
            .ok_or("invalid inner policy")?;
    let mut effective = match settings::with_profile(original, profile.as_deref()) {
        Ok(c) => c,
        Err(_) if mode_before_profile == inner::Mode::Off || shared.is_some() => original.clone(),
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
    let bootstrap = mode != inner::Mode::Off && cfg["trust-relay-key"] == true;
    if bootstrap && shared.is_none() {
        shared = Some(shared_pair::provision(profile.as_deref()).inspect_err(|_| {
            eprintln!("relay-edge: cannot initialize pairing identity; check private state directory ownership, permissions and existing identity files");
        })?);
    }
    let legacy_trusted = settings::origin_configured(cfg);
    if mode != inner::Mode::Off && shared.is_none() && !legacy_trusted {
        eprintln!(
            "relay-edge: enable trusted relay-key pairing or provision a private pairing key"
        );
        return Err("trusted pairing is not configured".into());
    }
    let shared_forward = mode == inner::Mode::Forward && shared.is_some();
    let mut ik = if shared_forward {
        // Devices migrated through the original URL never receive an old potentially
        // exposed Forward credential; keep the independent legacy identity intact.
        Some(shared_pair::forward(profile.as_deref())?)
    } else {
        cfg.get("inner-key")
            .and_then(|v| v.as_str())
            .filter(|v| !v.is_empty())
            .map(|v| inner::key(v).ok_or("invalid inner key"))
            .transpose()?
    };
    if mode == inner::Mode::Forward && ik.is_none() {
        ik = Some(settings::high_from_state(profile.as_deref())?);
    }
    // Seeing existing material never rotates it. Record its existence while it is available
    // so deleting the secret cannot become an implicit reset through the normal settings page.
    if ik.is_some() && !shared_forward {
        if let Err(reason) = settings::remember_high(profile.as_deref()) {
            // Preserve legacy manually supplied keys on read-only deployments; auto-provisioning
            // requires an owner-private writable state directory and will fail closed without it.
            eprintln!("{reason}");
        }
    }
    let state = Arc::new(relay::State {
        key: Zeroizing::new(key.as_bytes().to_vec()),
        shared,
        bootstrap,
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
    let mut origin_ready = legacy_trusted || state.shared.is_some();
    // If the new authority is provisioned, protected pairing never starts an old
    // listener or uses its untrusted-bearer gate. Off may still answer an existing
    // pinned legacy client's policy query (its reply contains no inner secret).
    if (state.shared.is_none() || mode == inner::Mode::Off)
        && let Err(reason) = enrollment::start(cfg, state.clone()).await
    {
        origin_ready = state.shared.is_some();
        if mode != inner::Mode::Off {
            return Err(reason.into());
        }
        // An optional control endpoint must never prevent an existing 0.2.0 client using unprotected/off.
        // Upgraded pinned clients will see unverifiable policy and fail closed.
        eprintln!("optional pairing origin unavailable: {reason}");
    }
    session.set_call_budgets([(gateway_plugin_sdk::Stage::Http, 600_000)].into())?;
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
      "resources":[], "pages":[]
    }))?;
    let plugin = PluginBuilder::from_json(include_bytes!("../plugin.json"))?
        .management(registration, move |call| {
            let page = page.clone();
            async move {
                let (code, data) = match (call.request.method.as_str(), call.request.path.as_str())
                {
                    ("GET", "transport") => (200, page.transport_status()),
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
