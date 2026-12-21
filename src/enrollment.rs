//! Optional separately terminated origin TLS listener. Its control routes are never registered
//! with RS middleware, and RS's public management panel never returns a high credential.
use crate::relay::State;
use bytes::Bytes;
use http_body_util::Full;
use hyper::{
    Method, Request, Response, StatusCode, Uri, body::Incoming, header, service::service_fn,
};
use hyper_util::rt::TokioIo;
use std::{convert::Infallible, fs, net::SocketAddr, path::Path, sync::Arc, time::Duration};
use subtle::ConstantTimeEq;
use tokio::{net::TcpListener, sync::Semaphore, time::timeout};
use tokio_rustls::{
    TlsAcceptor,
    rustls::{
        self, ServerConfig,
        pki_types::{CertificateDer, PrivateKeyDer, pem::PemObject},
    },
};

const POLICY: &str = "/.well-known/codex-relay-edge/v1/policy";
const ENROLL: &str = "/.well-known/codex-relay-edge/v1/enroll";
const DEADLINE: Duration = Duration::from_secs(6);
fn response(status: StatusCode, body: Vec<u8>) -> Response<Full<Bytes>> {
    Response::builder()
        .status(status)
        .header(header::CONTENT_TYPE, "application/json")
        .header(header::CACHE_CONTROL, "no-store, no-transform")
        .header(header::PRAGMA, "no-cache")
        .body(Full::new(Bytes::from(body)))
        .expect("static response")
}
async fn handle(
    req: Request<Incoming>,
    state: Arc<State>,
    host: Arc<str>,
    lease: Arc<lease::Generation>,
) -> Result<Response<Full<Bytes>>, Infallible> {
    let reject = |code| Ok(response(code, Vec::new()));
    if !lease.current() {
        return reject(StatusCode::SERVICE_UNAVAILABLE);
    }
    if req.headers().get_all(header::HOST).iter().count() != 1
        || req
            .headers()
            .get(header::HOST)
            .and_then(|x| x.to_str().ok())
            .is_none_or(|h| !h.eq_ignore_ascii_case(&format!("{host}:9443")))
        || req.uri().authority().is_some()
        || req.uri().query().is_some()
    {
        return reject(StatusCode::BAD_REQUEST);
    }
    if req.headers().contains_key(header::TRANSFER_ENCODING)
        || req
            .headers()
            .get(header::CONTENT_LENGTH)
            .is_some_and(|x| x.as_bytes() != b"0")
    {
        return reject(StatusCode::BAD_REQUEST);
    }
    let enroll = match (req.method(), req.uri().path()) {
        (&Method::GET, POLICY) => false,
        (&Method::POST, ENROLL) => true,
        _ => return reject(StatusCode::NOT_FOUND),
    };
    if !enroll && req.headers().contains_key(header::AUTHORIZATION) {
        return reject(StatusCode::BAD_REQUEST);
    }
    if enroll {
        if req.headers().get_all(header::AUTHORIZATION).iter().count() != 1 {
            return reject(StatusCode::UNAUTHORIZED);
        }
        let Some(b) = req
            .headers()
            .get(header::AUTHORIZATION)
            .and_then(|v| v.as_bytes().strip_prefix(b"Bearer "))
        else {
            return reject(StatusCode::UNAUTHORIZED);
        };
        if !bool::from(b.ct_eq(state.key.as_slice())) {
            return reject(StatusCode::UNAUTHORIZED);
        }
    }
    let Some(reply) = state.inner.pairing_payload(enroll) else {
        return reject(StatusCode::SERVICE_UNAVAILABLE);
    };
    if !lease.current() {
        return reject(StatusCode::SERVICE_UNAVAILABLE);
    }
    Ok(response(StatusCode::OK, reply))
}
pub fn direct_name(endpoint: &str) -> Option<String> {
    let u = endpoint.parse::<Uri>().ok()?;
    let h = u.host()?.to_ascii_lowercase();
    if u.scheme_str() != Some("https")
        || u.path_and_query()?.as_str() != "/v1/compress"
        || u.authority()?.as_str().contains('@')
        || h.parse::<std::net::IpAddr>().is_ok()
        || !h.contains('.')
        || h.len() > 234
        || !h.split('.').all(|l| {
            !l.is_empty()
                && l.len() <= 63
                && !l.starts_with('-')
                && !l.ends_with('-')
                && l.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'-')
        })
    {
        return None;
    }
    Some(format!("relay-pair.{h}"))
}
pub async fn start(cfg: &serde_json::Value, state: Arc<State>) -> Result<(), &'static str> {
    let s = |k: &str| cfg.get(k).and_then(|v| v.as_str()).unwrap_or("").trim();
    let addr = s("pair-origin-listen");
    let cert = s("pair-origin-cert");
    let key = s("pair-origin-key");
    if addr.is_empty() && cert.is_empty() && key.is_empty() {
        return Ok(());
    }
    // The operator must explicitly acknowledge that this distinct credential has not been
    // exposed to an untrusted TLS terminator. A previously observed bearer must first be replaced.
    if !cfg
        .get("pair-origin-trusted-bearer")
        .and_then(|v| v.as_bool())
        .unwrap_or(false)
    {
        return Err("trusted origin requires a previously unexposed admission credential");
    }
    let host: Arc<str> = direct_name(s("inner-public-endpoint"))
        .ok_or("trusted origin requires a canonical DNS-name HTTPS relay endpoint")?
        .into();
    let addr = addr
        .parse::<SocketAddr>()
        .map_err(|_| "invalid enrollment bind")?;
    if !(Path::new(cert).is_absolute() && Path::new(key).is_absolute()) {
        return Err("pair origin requires absolute certificate/key paths");
    }
    let identity = fs::symlink_metadata(key).map_err(|_| "pair TLS private key unavailable")?;
    if !identity.is_file() {
        return Err("pair TLS private key must be a regular file");
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        if identity.permissions().mode() & 0o077 != 0 {
            return Err("pair TLS private key must be owner-only");
        }
    }
    let certs = CertificateDer::pem_file_iter(cert)
        .map_err(|_| "invalid pair TLS chain")?
        .collect::<Result<Vec<_>, _>>()
        .map_err(|_| "invalid pair TLS chain")?;
    let sk = PrivateKeyDer::from_pem_file(key).map_err(|_| "invalid pair TLS private key")?;
    let mut config =
        ServerConfig::builder_with_provider(Arc::new(rustls::crypto::ring::default_provider()))
            .with_protocol_versions(&[&rustls::version::TLS13])
            .map_err(|_| "TLS 1.3 unavailable")?
            .with_no_client_auth()
            .with_single_cert(certs, sk)
            .map_err(|_| "pair TLS identity invalid")?;
    config.alpn_protocols = vec![b"http/1.1".to_vec()];
    config.max_early_data_size = 0;
    let (listener, owner, generation) = lease::acquire(cfg, addr, &host).await?;
    let accept = TlsAcceptor::from(Arc::new(config));
    let lim = Arc::new(Semaphore::new(8));
    tokio::spawn(async move {
        let mut poll = tokio::time::interval(Duration::from_millis(25));
        loop {
            let next = tokio::select! {
                biased;
                _ = poll.tick() => {if !generation.current() {break;} continue;},
                n = listener.accept() => n,
            };
            let Ok((tcp, _)) = next else { break };
            if !generation.current() {
                break;
            }
            let Ok(slot) = lim.clone().try_acquire_owned() else {
                continue;
            };
            let a = accept.clone();
            let state = state.clone();
            let host = host.clone();
            let lease = generation.clone();
            tokio::spawn(async move {
                let _slot = slot;
                let Ok(Ok(tls)) = timeout(DEADLINE, a.accept(tcp)).await else {
                    return;
                };
                if tls.get_ref().1.server_name() != Some(&*host) {
                    return;
                }
                let svc =
                    service_fn(move |r| handle(r, state.clone(), host.clone(), lease.clone()));
                let mut builder = hyper::server::conn::http1::Builder::new();
                builder.keep_alive(true).max_headers(16).max_buf_size(8192);
                // Reuse only inside the existing bounded listener lifetime. Each GET
                // still runs handle(), including the current generation checks.
                let mut connection =
                    std::pin::pin!(builder.serve_connection(TokioIo::new(tls), svc));
                tokio::select! {
                    _ = &mut connection => {}
                    _ = tokio::time::sleep(DEADLINE) => {
                        connection.as_mut().graceful_shutdown();
                        let _ = timeout(Duration::from_secs(1), &mut connection).await;
                    }
                }
            });
        }
        drop(listener);
        drop(owner);
    });
    Ok(())
}

// Stock RS starts a replacement process *before* retiring the previous instance. Use an
// owner-only, local nonsecret lease rather than address sharing (which could serve stale policy).
mod lease {
    use super::*;
    use sha2::{Digest, Sha256};
    use std::os::unix::fs::{DirBuilderExt, MetadataExt, OpenOptionsExt, PermissionsExt};
    use std::{
        fs::TryLockError,
        fs::{File, OpenOptions},
        io::Write,
        path::PathBuf,
    };
    pub(super) struct Generation {
        path: PathBuf,
        token: [u8; 16],
    }
    impl Generation {
        pub fn current(&self) -> bool {
            fs::read(&self.path).is_ok_and(|g| g.as_slice() == self.token)
        }
    }
    fn lockfile(path: &Path) -> Result<File, &'static str> {
        if fs::symlink_metadata(path)
            .is_ok_and(|m| !m.is_file() || m.permissions().mode() & 0o077 != 0)
        {
            return Err("unsafe trusted-origin state");
        }
        OpenOptions::new()
            .mode(0o600)
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .open(path)
            .map_err(|_| "trusted-origin state unavailable")
    }
    pub(super) async fn acquire(
        cfg: &serde_json::Value,
        addr: SocketAddr,
        host: &str,
    ) -> Result<(TcpListener, File, Arc<Generation>), &'static str> {
        let base = cfg
            .get("inner-state-dir")
            .and_then(|v| v.as_str())
            .filter(|p| !p.is_empty())
            .map(PathBuf::from)
            .or_else(|| {
                std::env::var_os("XDG_STATE_HOME")
                    .map(|p| PathBuf::from(p).join("codex-relay-edge"))
            })
            .or_else(|| {
                std::env::var_os("HOME")
                    .map(|p| PathBuf::from(p).join(".local/state/codex-relay-edge"))
            })
            .ok_or("trusted origin needs private state")?;
        if !base.is_absolute() {
            return Err("trusted-origin state must be absolute");
        }
        fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(&base)
            .map_err(|_| "trusted-origin state unavailable")?;
        let st = fs::symlink_metadata(&base).map_err(|_| "trusted-origin state unavailable")?;
        if !st.is_dir()
            || st.permissions().mode() & 0o077 != 0
            || Some(st.uid()) != crate::replay::effective_uid()
        {
            return Err("unsafe trusted-origin state directory");
        }
        let id = format!(
            "origin-{:x}",
            Sha256::digest(format!("{addr}|{host}").as_bytes())
        );
        let path = base.join(&id);
        let gate = lockfile(&path.with_extension("gate"))?;
        gate.try_lock()
            .map_err(|_| "overlapping trusted-origin update")?;
        let owner = lockfile(&path.with_extension("owner"))?;
        let predecessor = match owner.try_lock() {
            Ok(()) => false,
            Err(TryLockError::WouldBlock) => true,
            Err(_) => return Err("trusted-origin owner lock unavailable"),
        };
        let mut token = [0; 16];
        getrandom::fill(&mut token).map_err(|_| "trusted-origin state unavailable")?;
        let tmp = path.with_extension(format!("tmp-{}", std::process::id()));
        let mut f = OpenOptions::new()
            .mode(0o600)
            .write(true)
            .create_new(true)
            .open(&tmp)
            .map_err(|_| "trusted-origin generation unavailable")?;
        f.write_all(&token)
            .and_then(|_| fs::rename(&tmp, &path))
            .map_err(|_| "trusted-origin generation unavailable")?;
        if predecessor {
            let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
            loop {
                match owner.try_lock() {
                    Ok(()) => break,
                    Err(TryLockError::WouldBlock) if tokio::time::Instant::now() < deadline => {
                        tokio::time::sleep(Duration::from_millis(20)).await
                    }
                    _ => return Err("trusted-origin handoff timed out"),
                };
            }
        }
        // A port owned by any unrelated process still fails. Never declare the successor
        // ready until its socket is bound, using the prevalidated TLS identity.
        let listener = TcpListener::bind(addr)
            .await
            .map_err(|_| "pair TLS bind failed")?;
        Ok((listener, owner, Arc::new(Generation { path, token })))
    }
}
