use crate::{
    cache::{self, Cache, Side, Sum},
    headers as h, inner,
    stream::{Download, fault},
};
use gateway_plugin_sdk::{
    PluginFault, Stage,
    call::middleware::{MiddlewareHeader as Header, http as wire},
    client::{
        CallReply, HttpBody, HttpCall, HttpFrame, HttpResponse, MiddlewareInput, MiddlewareOutput,
        PluginCall, PullResponseFuture, PullResponseStream, ResponseStream,
    },
};
use serde_json::json;
use std::{io::Read, sync::Arc};
use subtle::ConstantTimeEq;
use tokio::sync::Semaphore;
use zeroize::Zeroizing;

const CAP: usize = 16 * 1024 * 1024;
const ENVELOPE: &str = "zstd-r1";
pub struct State {
    pub inner: Arc<inner::Server>,
    pub key: Zeroizing<Vec<u8>>,
    pub bootstrap: bool,
    pub shared: Option<crate::shared_pair::Key>,
    pub cache: Arc<Cache>,
    pub slots: Arc<Semaphore>,
}
pub struct Incoming(pub HttpCall);
pub struct Out(CallReply);
impl MiddlewareInput for Incoming {
    type Output = Out;
    fn accepts(s: Stage) -> bool {
        s == Stage::Http
    }
    fn decode(c: PluginCall) -> Result<Self, PluginFault> {
        HttpCall::try_from(c).map(Self)
    }
}
impl MiddlewareOutput for Out {
    fn encode(self) -> Result<CallReply, PluginFault> {
        Ok(self.0)
    }
}
enum Reply {
    Plain(HttpResponse),
    Stream(wire::Response, Box<Download>),
}
type ResultOut = Result<Reply, PluginFault>;
impl Reply {
    fn plain(self) -> Result<Out, PluginFault> {
        match self {
            Self::Plain(x) => Ok(Out(x.into_reply()?)),
            Self::Stream(head, source) => stream_reply(head, source),
        }
    }
    async fn seal(
        self,
        mut w: inner::Writer,
        server: Arc<inner::Server>,
    ) -> Result<Out, PluginFault> {
        let (status, hs, src) = match self {
            Self::Plain(r) => (r.status, r.headers, SealBody::Plain(r.body)),
            Self::Stream(r, b) => (r.status, r.headers, SealBody::Stream(b)),
        };
        let m = inner::Meta::response(status, &hs).ok_or_else(fault)?;
        let mut pending = std::mem::take(&mut w.prefix);
        pending.extend(w.record(b'H', &m.encode().ok_or_else(fault)?)?);
        let src = match src {
            SealBody::Plain(mut b) => {
                // All ordinary replies here are small codec errors/probes or a verified bodyless response.
                // The complete authenticated result fits the SDK inline response rather than a new RPC stream.
                let body = inner::collect(&mut b, 2048).await?;
                pending.extend(server.finish_data(w, &body)?);
                let mut resp = HttpResponse::new(200, HttpBody::from_bytes(pending));
                resp.headers = outer_headers();
                return Ok(Out(resp.into_reply()?));
            }
            v => v,
        };
        let stream = Sealed {
            writer: Some(w),
            server,
            source: src,
            pending: pending.into(),
            join_header: true,
            done: false,
        };
        stream_reply(
            wire::Response {
                status: 200,
                version: wire::Version::Http11,
                headers: outer_headers(),
                body: wire::Body::Stream,
                response: None,
                session: false,
            },
            Box::new(stream),
        )
    }
}
fn outer_headers() -> Vec<Header> {
    vec![
        h::val("content-type", "application/octet-stream"),
        h::val("cache-control", "no-store, no-transform"),
        h::val("x-accel-buffering", "no"),
    ]
}
fn stream_reply(
    meta: wire::Response,
    stream: Box<dyn PullResponseStream>,
) -> Result<Out, PluginFault> {
    Ok(Out(CallReply::stream(
        serde_json::to_value(meta).map_err(|_| fault())?,
        vec![],
        ResponseStream::pull(stream),
    )))
}
enum SealBody {
    Plain(HttpBody),
    Stream(Box<Download>),
}
struct Sealed {
    writer: Option<inner::Writer>,
    server: Arc<inner::Server>,
    source: SealBody,
    pending: std::collections::VecDeque<u8>,
    join_header: bool,
    done: bool,
}
impl Sealed {
    async fn pull(&mut self) -> Result<Option<Vec<u8>>, PluginFault> {
        loop {
            // The encrypted header rides on the first available compressed bytes. Do not add
            // a timer or wait for a future chunk once any useful bytes can be forwarded.
            if !self.pending.is_empty() && !std::mem::take(&mut self.join_header) {
                let mut v = vec![0];
                v.extend(
                    self.pending
                        .drain(..self.pending.len().min(crate::stream::RPC_DATA_BYTES)),
                );
                return Ok(Some(v));
            }
            if self.done {
                return Ok(None);
            }
            let chunk = match &mut self.source {
                SealBody::Plain(b) => match b.read().await? {
                    None => None,
                    Some(HttpFrame::Data(x)) => Some(x),
                    _ => return Err(fault()),
                },
                SealBody::Stream(b) => match b.next().await.transpose()? {
                    None => None,
                    Some(x) if x.first() == Some(&0) => Some(x[1..].to_vec()),
                    _ => return Err(fault()),
                },
            };
            match chunk {
                Some(x) => {
                    let terminal = matches!(&self.source, SealBody::Stream(b) if b.drained());
                    let mut chunks = x
                        .chunks(if terminal {
                            inner::MAX_RECORD - 17
                        } else {
                            inner::MAX_RECORD
                        })
                        .peekable();
                    while let Some(c) = chunks.next() {
                        if terminal && chunks.peek().is_none() {
                            self.done = true;
                            self.pending.extend(
                                self.server
                                    .finish_data(self.writer.take().ok_or_else(fault)?, c)?,
                            );
                        } else {
                            self.pending
                                .extend(self.writer.as_mut().ok_or_else(fault)?.record(b'D', c)?)
                        }
                    }
                    if terminal && !self.done {
                        self.done = true;
                        self.pending.extend(
                            self.server
                                .finish_data(self.writer.take().ok_or_else(fault)?, &[])?,
                        );
                    }
                }
                None => {
                    self.done = true;
                    self.pending.extend(
                        self.server
                            .finish_data(self.writer.take().ok_or_else(fault)?, &[])?,
                    )
                }
            }
        }
    }
}
impl PullResponseStream for Sealed {
    fn next(&mut self) -> PullResponseFuture<'_> {
        Box::pin(async move {
            let r = self.pull().await;
            if r.is_err() {
                self.done = true
            }
            r.transpose()
        })
    }
}
fn simple(code: u16, body: Vec<u8>, headers: Vec<Header>) -> ResultOut {
    let mut r = HttpResponse::new(
        code,
        if body.is_empty() {
            HttpBody::empty()
        } else {
            HttpBody::from_bytes(body)
        },
    );
    r.headers = headers;
    Ok(Reply::Plain(r))
}
fn fail(code: u16, name: &str) -> ResultOut {
    simple(
        code,
        json!({"error":{"code":name}}).to_string().into_bytes(),
        vec![
            h::val("content-type", "application/json"),
            h::val("cache-control", "no-store"),
        ],
    )
}
fn probe(hit: bool) -> ResultOut {
    simple(
        204,
        vec![],
        vec![
            h::val("x-relay-codec", ENVELOPE),
            h::val("x-relay-hit", if hit { "1" } else { "0" }),
            h::val("cache-control", "no-store, no-transform"),
        ],
    )
}
fn miss() -> ResultOut {
    simple(
        409,
        b"{\"error\":{\"code\":\"RELAY_BASE_MISS\"}}".to_vec(),
        vec![
            h::val("x-relay-codec", ENVELOPE),
            h::val("x-relay-hit", "0"),
            h::val("content-type", "application/json"),
            h::val("cache-control", "no-store"),
        ],
    )
}

fn unpack(input: &[u8], limit: usize) -> Option<Vec<u8>> {
    if zstd::zstd_safe::find_frame_compressed_size(input).ok()? != input.len() {
        return None;
    }
    let mut d = zstd::stream::read::Decoder::new(input).ok()?;
    d.window_log_max(23).ok()?;
    let mut plain = Vec::new();
    d.take(limit as u64 + 1).read_to_end(&mut plain).ok()?;
    (plain.len() <= limit).then_some(plain)
}
fn to_model(name: &str) -> bool {
    matches!(
        name,
        "accept"
            | "content-type"
            | "authorization"
            | "user-agent"
            | "openai-beta"
            | "openai-organization"
            | "openai-project"
            | "last-event-id"
            | "session-id"
            | "thread-id"
            | "session_id"
            | "conversation_id"
            | "x-decision-session"
            | "x-request-id"
            | "x-openai-actor-authorization"
            | "x-api-key"
            | "x-goog-api-key"
            | "anthropic-version"
            | "anthropic-beta"
    ) || name.starts_with("x-codex-")
}
fn to_client(name: &str) -> bool {
    matches!(
        name,
        "content-type"
            | "content-language"
            | "content-disposition"
            | "retry-after"
            | "request-id"
            | "x-request-id"
            | "openai-processing-ms"
            | "openai-model"
            | "x-models-etag"
            | "x-reasoning-included"
            | "www-authenticate"
    ) || name.starts_with("x-ratelimit-")
        || name.starts_with("x-codex-")
}
fn permitted_method(m: &str) -> bool {
    matches!(m, "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE")
}

pub async fn handle(mut call: HttpCall, s: Arc<State>) -> Result<Out, PluginFault> {
    let route = call.request.uri.as_str();
    let bootstrap = route == crate::shared_pair::BOOTSTRAP;
    if bootstrap || route == crate::shared_pair::ROUTE {
        if call.request.method != "POST"
            || h::one(&call.request.headers, "content-type") != Some(b"application/octet-stream")
            || h::has(&call.request.headers, "authorization")
            || h::has(&call.request.headers, "x-relay-key")
            || h::has(&call.request.headers, "content-encoding")
        {
            return fail(400, "RELAY_PAIRING_FAILED")?.plain();
        }
        if s.shared.is_none() || (bootstrap && !s.bootstrap) {
            return fail(409, "RELAY_PAIRING_UNAVAILABLE")?.plain();
        }
        let Ok(_permit) = s.slots.clone().try_acquire_owned() else {
            return fail(503, "RELAY_BUSY")?.plain();
        };
        let bytes = inner::collect(&mut call.request.body, crate::shared_pair::REQUEST_LEN).await?;
        return match tokio::task::spawn_blocking(move || {
            crate::shared_pair::reply(s.shared.as_ref()?, &bytes, &s, bootstrap)
        })
        .await
        .map_err(|_| fault())?
        {
            Some(v) => simple(
                200,
                v,
                vec![
                    h::val("content-type", "application/octet-stream"),
                    h::val("cache-control", "no-store, no-transform"),
                ],
            )?
            .plain(),
            None => fail(401, "RELAY_PAIRING_FAILED")?.plain(),
        };
    }
    if route == inner::HELLO {
        if call.request.method != "POST" {
            return fail(405, "RELAY_HTTP_ONLY")?.plain();
        }
        let _permit = s.slots.clone().try_acquire_owned().map_err(|_| fault())?;
        let bytes = inner::collect(&mut call.request.body, 112).await?;
        return match s.inner.hello(&bytes) {
            Some(v) => {
                // The complete handshake reply is not a stream. Preserve cache and
                // transformation controls, without a streaming proxy hint or HTTP chunks.
                let length = v.len().to_string();
                simple(
                    200,
                    v,
                    vec![
                        h::val("content-type", "application/octet-stream"),
                        h::val("cache-control", "no-store, no-transform"),
                        h::val("content-length", length.into_bytes()),
                    ],
                )?
                .plain()
            }
            None => fail(401, "RELAY_INNER_AUTH")?.plain(),
        };
    }
    if route == inner::DATA || route == inner::FIRST {
        let is_first = route == inner::FIRST;
        if call.request.method != "POST" {
            return fail(405, "RELAY_HTTP_ONLY")?.plain();
        }
        let slot = s.slots.clone().try_acquire_owned().map_err(|_| fault())?;
        if is_first && s.inner.mode != inner::Mode::Standard {
            return fail(426, "RELAY_POLICY_REQUIRES_VERIFICATION")?.plain();
        }
        let session = if is_first {
            None
        } else {
            match h::one(&call.request.headers, "x-cre-session").and_then(|id| s.inner.take(id)) {
                Some(v) => Some(v),
                None => return fail(401, "RELAY_INNER_AUTH")?.plain(),
            }
        };
        let bytes = if h::has(&call.request.headers, "x-cre-frame") {
            use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD as U};
            let inline = h::one(&call.request.headers, "x-cre-frame")
                .filter(|v| v.len() <= 384)
                .and_then(|v| U.decode(v).ok())
                .filter(|v| !v.is_empty() && v.len() <= 288);
            let Some(frame) = inline else {
                return fail(400, "RELAY_BAD_INNER_FRAME")?.plain();
            };
            if is_first || call.request.body.read().await?.is_some() {
                return fail(400, "RELAY_BAD_INNER_FRAME")?.plain();
            }
            frame
        } else {
            inner::collect(&mut call.request.body, inner::WIRE_MAX).await?
        };
        let opened = if let Some(ticket) = session {
            ticket.open(&bytes)
        } else {
            let server = s.clone();
            tokio::task::spawn_blocking(move || {
                let legacy = server.shared.is_none().then_some(server.key.as_slice());
                let private = server
                    .shared
                    .as_ref()
                    .map(crate::shared_pair::standard_admission);
                server
                    .inner
                    .first(&bytes, legacy, private.as_ref().map(|v| v.as_bytes()))
            })
            .await
            .map_err(|_| fault())?
        };
        let Some(mut o) = opened else {
            return fail(401, "RELAY_INNER_AUTH")?.plain();
        };
        if o.meta.status != 0
            || !permitted_method(&o.meta.method)
            || o.meta.path.starts_with("/v1/compress/.inner/")
            || h::model_path(&o.meta.path).is_none()
        {
            return Err(fault());
        }
        call.request.method = std::mem::take(&mut o.meta.method);
        call.request.uri = std::mem::take(&mut o.meta.path);
        call.request.headers = o.meta.request_headers().ok_or_else(fault)?;
        call.request.body = HttpBody::from_bytes(o.body);
        // Only verified metadata reaches the original codec. Never send credentials in clear outside.
        drop(slot);
        s.inner.observe(o.writer.mode);
        let server = s.inner.clone();
        let reply = legacy(call, s, true).await?.seal(o.writer, server).await?;
        return Ok(reply);
    }
    if s.inner.mode != inner::Mode::Off {
        return fail(426, "RELAY_INNER_REQUIRED")?.plain();
    }
    legacy(call, s, false).await?.plain()
}
async fn legacy(call: HttpCall, s: Arc<State>, verified: bool) -> ResultOut {
    let HttpCall {
        mut request, next, ..
    } = call;
    let Some(target) = h::model_path(&request.uri) else {
        return fail(404, "RELAY_ROUTE_NOT_FOUND");
    };
    let hs = &request.headers;
    if !verified && !h::one(hs, "x-relay-key").is_some_and(|k| bool::from(k.ct_eq(&s.key))) {
        return fail(401, "RELAY_UNAUTHORIZED");
    }
    if !verified {
        s.inner.observe(inner::Mode::Off)
    }
    if h::one(hs, "x-relay-codec") != Some(ENVELOPE.as_bytes()) {
        return fail(406, "RELAY_REQUIRES_ZSTD");
    }
    if !permitted_method(&request.method) || h::has(hs, "upgrade") {
        return fail(405, "RELAY_HTTP_ONLY");
    }
    if h::has(hs, "content-encoding") {
        return fail(415, "RELAY_CODING_INVALID");
    }
    let private = [
        "x-relay-id",
        "x-relay-base",
        "x-relay-prefix",
        "x-relay-dict",
        "x-relay-probe",
        "x-relay-content-type",
    ];
    if private
        .iter()
        .any(|k| h::has(hs, k) && h::one(hs, k).is_none())
        || h::has(hs, "x-relay-base") != h::has(hs, "x-relay-prefix")
        || h::has(hs, "x-relay-base") && !h::has(hs, "x-relay-id")
    {
        return fail(400, "RELAY_BAD_REFERENCE");
    }
    let Ok(slot) = s.slots.clone().try_acquire_owned() else {
        return fail(503, "RELAY_BUSY");
    };
    let mut bytes = Vec::new();
    while let Some(f) = request.body.read().await? {
        match f {
            HttpFrame::Data(v) => {
                if v.len() > CAP + 128 * 1024 - bytes.len() {
                    return fail(413, "RELAY_BODY_LIMIT");
                }
                bytes.extend_from_slice(&v)
            }
            HttpFrame::Trailers(_) => return fail(400, "RELAY_UNSUPPORTED_TRAILERS"),
        }
    }
    if let Some(p) = h::one(hs, "x-relay-probe") {
        let Ok(m) = std::str::from_utf8(p) else {
            return fail(400, "RELAY_BAD_PROBE");
        };
        if request.method != "HEAD"
            || m == "HEAD"
            || !permitted_method(m)
            || !bytes.is_empty()
            || h::has(hs, "x-relay-base")
        {
            return fail(400, "RELAY_BAD_PROBE");
        }
        let Some(want) = h::id(hs, "x-relay-id") else {
            return fail(400, "RELAY_BAD_PROBE");
        };
        let hit = h::scope(hs, m, &request.uri)
            .and_then(|t| s.cache.lookup(t, Side::Upload, want))
            .is_some();
        return probe(hit);
    }
    let head = request.method == "HEAD";
    let scope = h::scope(hs, &request.method, &request.uri);
    let mut response_base = None;
    if h::has(hs, "x-relay-dict") {
        let Some(id) = h::id(hs, "x-relay-dict") else {
            return fail(400, "RELAY_BAD_DICT");
        };
        response_base = scope
            .and_then(|tag| s.cache.lookup(tag, Side::Download, id))
            .map(|v| (id, v));
    }
    let coded = !bytes.is_empty() || h::has(hs, "x-relay-id") || h::has(hs, "x-relay-base");
    let mut plain = Vec::new();
    if coded {
        if h::one(hs, "content-type") != Some(b"application/zstd") {
            return fail(415, "RELAY_REQUIRES_ZSTD");
        }
        let Some(needed) = h::id(hs, "x-relay-id") else {
            return fail(400, "RELAY_DIGEST_MISMATCH");
        };
        if h::has(hs, "x-relay-base") {
            let Some(id) = h::id(hs, "x-relay-base") else {
                return fail(400, "RELAY_BAD_REFERENCE");
            };
            let Some(len) = h::one(hs, "x-relay-prefix")
                .and_then(|v| std::str::from_utf8(v).ok())
                .and_then(|v| v.parse::<usize>().ok())
            else {
                return fail(400, "RELAY_BAD_REFERENCE");
            };
            let Some(base) = scope.and_then(|k| s.cache.lookup(k, Side::Upload, id)) else {
                return miss();
            };
            if !(cache::MIN_PREFIX..=base.len()).contains(&len) {
                return fail(400, "RELAY_BAD_REFERENCE");
            }
            plain.extend_from_slice(&base[..len]);
        }
        if !bytes.is_empty() {
            let remain = CAP - plain.len();
            let suffix = tokio::task::spawn_blocking(move || unpack(&bytes, remain))
                .await
                .map_err(|_| fault())?;
            let Some(suffix) = suffix else {
                return fail(400, "RELAY_DECODE_FAILED");
            };
            if plain.is_empty() {
                plain = suffix
            } else {
                plain.extend(suffix)
            }
        } else if plain.is_empty() {
            return fail(400, "RELAY_MISSING_BODY");
        }
        if cache::sum(&plain) != needed {
            return fail(400, "RELAY_DIGEST_MISMATCH");
        }
        if let Some(k) = scope
            && (cache::MIN_PREFIX..=cache::MAX_REQUEST).contains(&plain.len())
        {
            s.cache.save(k, Side::Upload, plain.clone());
        }
    }
    let preferred = response_base.as_ref().map(|(id, _)| *id);
    let dict = response_base
        .as_ref()
        .map_or_else(|| cache::dict(&plain), |(_, v)| cache::dict(v));
    let original_media = h::one(hs, "x-relay-content-type").map(<[u8]>::to_vec);
    request
        .headers
        .retain(|v| to_model(&v.name.to_ascii_lowercase()));
    if coded {
        h::remove(&mut request.headers, "content-type");
        if let Some(m) = original_media {
            request.headers.push(h::val("content-type", m))
        }
    }
    // No caller-supplied address, loopback socket, API key or direct upstream request.
    // The existing host chain receives the model credential unchanged and performs its normal checks.
    request.uri = target;
    request.body = if plain.is_empty() {
        HttpBody::empty()
    } else {
        HttpBody::from_bytes(plain)
    };
    let mut out = next.run(request).await?;
    if (300..400).contains(&out.status) && out.status != 304 {
        return fail(502, "RELAY_REDIRECT_REJECTED");
    }
    let bodyless = head || matches!(out.status, 204 | 205 | 304);
    if h::has(&out.headers, "content-encoding")
        && h::one(&out.headers, "content-encoding") != Some(b"identity")
    {
        return fail(502, "RELAY_UNEXPECTED_CODING");
    }
    let media = h::one(&out.headers, "content-type").map(<[u8]>::to_vec);
    let sse = media
        .as_deref()
        .and_then(|m| std::str::from_utf8(m).ok())
        .and_then(|m| m.split(';').next())
        .is_some_and(|m| m.trim().eq_ignore_ascii_case("text/event-stream"));
    let private_out = out
        .headers
        .iter()
        .filter(|h| h.name.eq_ignore_ascii_case("cache-control"))
        .any(|h| {
            String::from_utf8_lossy(&h.value)
                .split(',')
                .any(|s| s.trim().eq_ignore_ascii_case("no-store"))
        });
    let remember: Option<(Arc<Cache>, Sum)> = scope
        .filter(|_| sse && !private_out && (200..300).contains(&out.status))
        .map(|k| (s.cache.clone(), k));
    out.headers
        .retain(|h| to_client(&h.name.to_ascii_lowercase()));
    h::set(&mut out.headers, "cache-control", "no-store, no-transform");
    h::set(&mut out.headers, "x-accel-buffering", "no");
    if bodyless {
        out.body = HttpBody::empty();
        return Ok(Reply::Plain(out));
    }
    h::set(&mut out.headers, "x-relay-codec", ENVELOPE);
    h::set(&mut out.headers, "content-type", "application/zstd");
    if let Some(m) = media {
        h::set(&mut out.headers, "x-relay-content-type", m)
    }
    if let Some(d) = preferred {
        h::set(&mut out.headers, "x-relay-dict", h::hex(&d))
    }
    if remember.is_some() {
        h::set(&mut out.headers, "x-relay-remember", "1")
    }
    let response = wire::Response {
        status: out.status,
        version: out.version,
        headers: out.headers,
        body: wire::Body::Stream,
        response: None,
        session: false,
    };
    let stream = Download::new(out.body, &dict, sse, remember, slot)?;
    Ok(Reply::Stream(response, Box::new(stream)))
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn exactly_one_request_frame() {
        let buf = zstd::bulk::compress(b"hello", 3).unwrap();
        assert_eq!(unpack(&buf, 5).unwrap(), b"hello");
        assert!(unpack(&buf, 4).is_none());
        assert!(unpack(&[buf.as_slice(), buf.as_slice()].concat(), 100).is_none());
        assert!(unpack(&buf[..buf.len() - 1], 100).is_none());
    }
    #[test]
    fn supported_release() {
        let v =
            serde_json::from_slice::<serde_json::Value>(include_bytes!("../plugin.json")).unwrap();
        let req =
            semver::VersionReq::parse(v["engines"]["codex-proxy-rs"].as_str().unwrap()).unwrap();
        for (name, ok) in [
            ("3.67.0", false),
            ("3.68.0-beta.2", false),
            ("3.68.0-rc.1", true),
            ("3.68.0-rc.2", true),
            ("3.68.0", true),
            ("3.68.1", true),
            ("3.69.0-rc.1", false),
            ("3.72.1", true),
            ("4.0.0", true),
        ] {
            assert_eq!(req.matches(&name.parse().unwrap()), ok);
        }
    }
}
