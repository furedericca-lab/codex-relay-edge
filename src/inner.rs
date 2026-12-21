//! Inner transport v1. Cryptography is delegated to Noise and RFC 9180 HPKE.
//! A short-lived, single-use ticket owns both directional transport states.
#[path = "inner_meta.rs"]
mod metadata;
use crate::{headers as h, stream::fault};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD as B64};
use gateway_plugin_sdk::{
    PluginFault,
    call::middleware::MiddlewareHeader as Header,
    client::{HttpBody, HttpFrame},
};
use hpke::{
    Deserializable, Kem, OpModeR, OpModeS, PskBundle, Serializable,
    aead::{AeadCtxR, AeadCtxS, ChaCha20Poly1305},
    kdf::HkdfSha256,
    kem::X25519HkdfSha256,
    setup_receiver, setup_sender,
};
use serde::{Deserialize, Serialize};
type K = X25519HkdfSha256;
type Enc = AeadCtxS<ChaCha20Poly1305, HkdfSha256, K>;
type Dec = AeadCtxR<ChaCha20Poly1305, HkdfSha256, K>;
const DOWN: &[u8] = b"codex-relay-edge/1/response";
const UP: &[u8] = b"codex-relay-edge/1/request";
const HS: &[u8] = b"codex-relay-edge/1/enrollment";
use std::{
    collections::{BTreeMap, HashMap},
    sync::Mutex,
    time::{Duration, Instant},
};
use zeroize::Zeroizing;
pub const HELLO: &str = "/v1/compress/.inner/hello";
pub const DATA: &str = "/v1/compress/.inner/data";
pub const FIRST: &str = "/v1/compress/.inner/first";
pub const PREFIX: &str = "cre2.";
const PROLOGUE: &[u8] = b"codex-relay-edge/inner/1";
pub const MAX_RECORD: usize = 32768;
pub const WIRE_MAX: usize = (16 << 20) + (256 << 10);
const TTL: Duration = Duration::from_secs(60);
#[derive(Copy, Clone, PartialEq, Eq)]
pub enum Mode {
    Off = 0,
    Standard = 2,
    Forward = 3,
}
impl Mode {
    pub fn parse(s: &str) -> Option<Self> {
        Some(match s {
            "off" | "關閉" => Self::Off,
            "standard" | "標準" => Self::Standard,
            "forward-secret" | "前向保密" => Self::Forward,
            _ => return None,
        })
    }
    pub fn label(self) -> &'static str {
        match self {
            Self::Off => "off",
            Self::Standard => "ChaCha20-Poly1305",
            Self::Forward => "Noise_NNpsk0_25519_ChaChaPoly_SHA256",
        }
    }
}
pub fn key(s: &str) -> Option<Zeroizing<[u8; 64]>> {
    let mut out = Zeroizing::new([0; 64]);
    (B64.decode_slice(s.strip_prefix(PREFIX)?, &mut *out).ok()? == 64).then_some(out)
}
pub fn gen_key() -> String {
    let mut k = Zeroizing::new([0u8; 64]);
    getrandom::fill(&mut *k).expect("OS random");
    format!("{PREFIX}{}", B64.encode(&*k))
}
/// Keep a durable public identity marker outside the SQLite directory. The marker and
/// database are a pair: neither side may silently replace its missing counterpart.
fn identity_journal(base: &std::path::Path, id: &str) -> Option<crate::replay::Journal> {
    use std::fs;
    use std::io::Write;
    #[cfg(unix)]
    use std::os::unix::fs::{DirBuilderExt, OpenOptionsExt, PermissionsExt};
    if !base.is_absolute() {
        return None;
    };
    let mut builder = fs::DirBuilder::new();
    builder.recursive(true);
    #[cfg(unix)]
    builder.mode(0o700);
    builder.create(base).ok()?;
    let meta = fs::symlink_metadata(base).ok()?;
    if !meta.is_dir() {
        return None;
    }
    #[cfg(unix)]
    if meta.permissions().mode() & 0o077 != 0 {
        return None;
    }
    let db = base.join(id);
    let marker = base.join(format!("{id}.public"));
    let lockpath = base.join(format!("{id}.lock"));
    if fs::symlink_metadata(&lockpath).is_ok_and(|m| !m.is_file()) {
        return None;
    }
    let mut opts = fs::OpenOptions::new();
    opts.read(true).write(true).create(true).truncate(false);
    #[cfg(unix)]
    opts.mode(0o600);
    let lock = opts.open(lockpath).ok()?;
    lock.lock().ok()?;
    let has_db = db.join("v1-replay.sqlite3").try_exists().ok()?;
    let has_marker = marker.try_exists().ok()?;
    if has_db != has_marker {
        return None;
    }
    let j = crate::replay::Journal::open(&db)?;
    if has_db {
        if !fs::symlink_metadata(&marker).ok()?.is_file() {
            return None;
        };
        let (_, sk) = j.receiver()?;
        let key = <K as Kem>::PrivateKey::from_bytes(&*sk).ok()?;
        if fs::read(&marker).ok()?.as_slice() != K::sk_to_pk(&key).to_bytes().as_slice() {
            return None;
        }
    } else {
        let (sk, pk) = K::gen_keypair(&mut rand::rng());
        let secret: Zeroizing<[u8; 32]> = Zeroizing::new(sk.to_bytes().into());
        j.initialize_receiver(&*secret)?;
        let mut f = fs::OpenOptions::new();
        f.write(true).create_new(true);
        #[cfg(unix)]
        f.mode(0o600);
        let mut f = f.open(marker).ok()?;
        f.write_all(&pk.to_bytes()).ok()?;
        f.sync_all().ok()?;
        fs::File::open(&db).ok()?.sync_all().ok()?;
        fs::File::open(base).ok()?.sync_all().ok()?;
    }
    Some(j)
}
enum Cipher {
    RunningHpke {
        up: Option<Box<Dec>>,
        down: Box<Enc>,
    },
    Noise(Box<snow::TransportState>),
}
pub struct Ticket {
    state: Cipher,
    born: Instant,
    mode: Mode,
    epoch: i64,
}
pub struct Server {
    pub mode: Mode,
    psk: Option<Zeroizing<[u8; 64]>>,
    states: Mutex<HashMap<String, Ticket>>,
    journal: Option<crate::replay::Journal>,
    endpoint: String,
    observed: std::sync::atomic::AtomicU8,
    verified: std::sync::atomic::AtomicU64,
}
impl Server {
    pub fn new(
        mode: Mode,
        psk: Option<Zeroizing<[u8; 64]>>,
        location: Option<&str>,
        instance: &str,
        endpoint: Option<&str>,
    ) -> Result<Self, &'static str> {
        if mode == Mode::Forward && psk.is_none() {
            return Err("protected mode needs separate inner-key");
        }
        let journal = if mode == Mode::Standard {
            let dir = location
                .map(std::path::PathBuf::from)
                .or_else(|| {
                    std::env::var_os("XDG_STATE_HOME")
                        .map(|v| std::path::PathBuf::from(v).join("codex-relay-edge"))
                })
                .or_else(|| {
                    std::env::var_os("HOME")
                        .map(|v| std::path::PathBuf::from(v).join(".local/state/codex-relay-edge"))
                })
                .ok_or("standard needs private replay directory")?;
            use sha2::{Digest, Sha256};
            let id = B64.encode(Sha256::digest(instance.as_bytes()));
            Some(identity_journal(&dir,&id).ok_or("medium identity/replay unavailable: restore the state directory and identity marker")?)
        } else {
            None
        };
        Ok(Self {
            journal,
            endpoint: endpoint.unwrap_or_default().to_owned(),
            mode,
            psk,
            states: Mutex::new(HashMap::new()),
            observed: 255.into(),
            verified: 0.into(),
        })
    }
    pub fn public(&self) -> Option<(i64, String)> {
        let (epoch, raw) = self.journal.as_ref()?.receiver()?;
        let sk = <K as Kem>::PrivateKey::from_bytes(&*raw).ok()?;
        Some((epoch, B64.encode(K::sk_to_pk(&sk).to_bytes())))
    }
    pub fn observe(&self, mode: Mode) {
        self.observed
            .store(mode as u8, std::sync::atomic::Ordering::Relaxed);
        self.verified
            .fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    }
    pub fn pairing_material(&self) -> Option<Zeroizing<String>> {
        match self.mode {
            Mode::Off => None,
            Mode::Standard => Some(Zeroizing::new(self.public()?.1)),
            Mode::Forward => Some(Zeroizing::new(format!(
                "{PREFIX}{}",
                B64.encode(&**self.psk.as_ref()?)
            ))),
        }
    }
    pub fn pairing_payload(&self, authorized: bool) -> Option<Vec<u8>> {
        let mode = match self.mode {
            Mode::Off => "off",
            Mode::Standard => "standard",
            Mode::Forward => "forward-secret",
        };
        let mut data = serde_json::json!({"version":1,"endpoint":self.endpoint,"mode":mode});
        if authorized {
            match self.mode {
                Mode::Standard => {
                    data["material"] = self.public()?.1.into();
                }
                Mode::Forward => {
                    data["material"] =
                        format!("{PREFIX}{}", B64.encode(&**self.psk.as_ref()?)).into();
                }
                Mode::Off => {}
            }
        }
        serde_json::to_vec(&data).ok()
    }
    pub fn stats(&self) -> serde_json::Value {
        let get = std::sync::atomic::Ordering::Relaxed;
        let observed = match self.observed.load(get) {
            0 => Mode::Off.label(),
            2 => Mode::Standard.label(),
            3 => Mode::Forward.label(),
            _ => "no authenticated request yet",
        };
        let public = self.public();
        let card = public.as_ref().and_then(|(_, pk)| {
            if !self.endpoint.starts_with("https://") || !self.endpoint.ends_with("/v1/compress") {
                return None;
            }
            Some(format!(
                "cre2.pub.{}.{}",
                pk,
                B64.encode(self.endpoint.as_bytes())
            ))
        });
        serde_json::json!({"key_version":public.as_ref().map_or(0,|v|v.0),"medium_public_key":card,"configured":self.mode.label(),"observed":observed,"authenticated_requests":self.verified.load(get)})
    }
    pub fn hello(&self, hello: &[u8]) -> Option<Vec<u8>> {
        use hmac::{Hmac, Mac};
        use sha2::Sha256;
        let psk = self.psk.as_ref()?;
        if self.mode != Mode::Forward || hello.len() != 112 {
            return None;
        }
        // The two independently generated secrets have different purposes: this cheap
        // admission check bounds work before ECDH, while the second is the protocol PSK.
        let mut mac = Hmac::<Sha256>::new_from_slice(&psk[..32]).ok()?;
        mac.update(HS);
        mac.update(&hello[..80]);
        mac.verify_slice(&hello[80..]).ok()?;
        let protocol: &[u8; 32] = psk[32..64].try_into().ok()?;
        let mut sid = [0u8; 16];
        getrandom::fill(&mut sid).ok()?;
        let mut body = Zeroizing::new(vec![self.mode as u8]);
        body.extend_from_slice(&sid);
        let mut hs = snow::Builder::new("Noise_NNpsk0_25519_ChaChaPoly_SHA256".parse().ok()?)
            .prologue(PROLOGUE)
            .ok()?
            .psk(0, protocol)
            .ok()?
            .build_responder()
            .ok()?;
        if hs.read_message(&hello[32..80], &mut []).ok()? != 0 {
            return None;
        }
        let mut out = vec![0u8; 256];
        out[0] = 3;
        let n = hs.write_message(&body, &mut out[1..]).ok()?;
        out.truncate(1 + n);
        let mut sessions = self.states.lock().ok()?;
        sessions.retain(|_, e| e.born.elapsed() < TTL);
        if sessions.len() >= 128 {
            return None;
        }
        sessions.insert(
            B64.encode(sid),
            Ticket {
                state: Cipher::Noise(Box::new(hs.into_transport_mode().ok()?)),
                born: Instant::now(),
                mode: self.mode,
                epoch: 0,
            },
        );
        Some(out)
    }
    pub fn first(
        &self,
        bytes: &[u8],
        legacy: Option<&[u8]>,
        private: Option<&[u8]>,
    ) -> Option<Opened> {
        use sha2::{Digest, Sha256};
        if self.mode != Mode::Standard {
            return None;
        }
        let (enc, records) = bytes.split_at_checked(32)?;
        let encaps = <K as Kem>::EncappedKey::from_bytes(enc).ok()?;
        let (epoch, raw) = self.journal.as_ref()?.receiver()?;
        let sk = <K as Kem>::PrivateKey::from_bytes(&*raw).ok()?;
        let mut up =
            setup_receiver::<ChaCha20Poly1305, HkdfSha256, K>(&OpModeR::Base, &sk, &encaps, UP)
                .ok()?;
        let (mut meta, body) = read_records(records, &mut ReadCipher::Hpke(&mut up))?;
        let cred = Zeroizing::new(meta.admission.take()?);
        use subtle::ConstantTimeEq;
        if !cred.strip_prefix("bearer.").is_some_and(|v| {
            let v = v.as_bytes();
            legacy.is_some_and(|k| bool::from(v.ct_eq(k)))
                | private.is_some_and(|k| bool::from(v.ct_eq(k)))
        }) {
            return None;
        }
        let protocol = Zeroizing::new(B64.decode(meta.response_psk.take()?).ok()?);
        if protocol.len() != 32 {
            return None;
        }
        let reply = B64.decode(meta.reply.take()?).ok()?;
        let pk = <K as Kem>::PublicKey::from_bytes(&reply).ok()?;
        let at = meta.issued.take()?;
        let mut fp = Sha256::new();
        fp.update(K::sk_to_pk(&sk).to_bytes());
        fp.update(enc);
        if !self.journal.as_ref()?.reserve(&fp.finalize(), at, epoch) {
            return None;
        }
        let info = [DOWN, enc].concat();
        let (replyenc, down) = setup_sender::<ChaCha20Poly1305, HkdfSha256, K, _>(
            &OpModeS::Psk(PskBundle::new(&protocol, HS).ok()?),
            &pk,
            &info,
            &mut rand::rng(),
        )
        .ok()?;
        Some(Opened {
            meta,
            body,
            writer: Writer {
                born: Instant::now(),
                prefix: replyenc.to_bytes().to_vec(),
                mode: self.mode,
                epoch,
                cipher: WriteCipher::Hpke(Box::new(down), Box::new(up)),
            },
        })
    }
    pub fn finish_data(&self, mut w: Writer, last: &[u8]) -> Result<Vec<u8>, PluginFault> {
        let mut pool = self.states.lock().map_err(|_| fault())?;
        pool.retain(|_, s| s.born.elapsed() < TTL);
        if w.born.elapsed() >= TTL || pool.len() >= 128 {
            return w.terminal(&[], last);
        }
        // The ticket is checked against the current DB epoch before *every* subsequent
        // model call in take(). It is never usable merely because it was emitted.
        let id: [u8; 16] = rand::random();
        let frame = w.terminal(&id, last)?;
        let state = match w.cipher {
            WriteCipher::Noise(n) => Cipher::Noise(n),
            WriteCipher::Hpke(d, u) => Cipher::RunningHpke {
                up: Some(u),
                down: d,
            },
        };
        pool.insert(
            B64.encode(id),
            Ticket {
                mode: w.mode,
                epoch: w.epoch,
                born: w.born,
                state,
            },
        );
        Ok(frame)
    }
    pub fn take(&self, id: &[u8]) -> Option<Ticket> {
        if id.len() != 22 {
            return None;
        }
        self.states
            .lock()
            .ok()?
            .remove(std::str::from_utf8(id).ok()?)
            .filter(|s| {
                s.born.elapsed() < TTL
                    && (s.mode != Mode::Standard
                        || self.journal.as_ref().and_then(|j| j.epoch()) == Some(s.epoch))
            })
    }
}
#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Meta {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    #[serde(rename = "a")]
    pub admission: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    #[serde(rename = "k")]
    pub response_psk: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    #[serde(rename = "r")]
    pub reply: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    #[serde(rename = "i")]
    pub issued: Option<i64>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    #[serde(rename = "m")]
    pub method: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    #[serde(rename = "p")]
    pub path: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    #[serde(rename = "s")]
    pub status: u16,
    #[serde(default)]
    #[serde(rename = "h")]
    pub headers: BTreeMap<String, Vec<String>>,
}
fn is_zero(v: &u16) -> bool {
    *v == 0
}
/// Static exact public header pairs; never use dynamic compression on authentication values.
const FIELDS: &[(&str, &str, &str)] = &[
    (":0", "cache-control", "no-store, no-transform"),
    (":1", "x-accel-buffering", "no"),
    (":2", "x-relay-codec", "zstd-r1"),
    (":3", "content-type", "application/zstd"),
    (":4", "x-relay-content-type", "text/event-stream"),
    (":5", "x-relay-content-type", "application/json"),
    (":6", "x-relay-remember", "1"),
    (":7", "x-relay-hit", "0"),
    (":8", "x-relay-hit", "1"),
    (":9", "x-relay-probe", "GET"),
    (":a", "content-type", "application/json"),
    (":b", "cache-control", "no-store"),
];
impl Meta {
    pub fn request_headers(self) -> Option<Vec<Header>> {
        if self.headers.len() > 96 {
            return None;
        }
        let mut result = Vec::new();
        let mut seen = std::collections::BTreeSet::new();
        for (mut name, mut values) in self.headers {
            if name.starts_with(':') {
                let (_, h, v) = FIELDS.iter().find(|(a, _, _)| *a == name)?;
                if !values.is_empty() {
                    return None;
                }
                name = (*h).into();
                values.push((*v).into());
            }
            if !seen.insert(name.to_ascii_lowercase()) {
                return None;
            }
            if name.is_empty()
                || name.len() > 128
                || !name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
            {
                return None;
            }
            if values.is_empty() || values.len() > 16 || name.eq_ignore_ascii_case("x-relay-key") {
                return None;
            }
            for v in values {
                if v.bytes().any(|b| b < 32 && b != b'\t' || b == 127) {
                    return None;
                }
                result.push(h::val(&name, v.into_bytes()))
            }
        }
        Some(result)
    }
    pub fn response(status: u16, hs: &[Header]) -> Option<Self> {
        let mut headers: BTreeMap<String, Vec<String>> = BTreeMap::new();
        for h in hs {
            headers
                .entry(h.name.clone())
                .or_default()
                .push(String::from_utf8(h.value.clone()).ok()?)
        }
        for &(alias, h, v) in FIELDS {
            if headers.get(h).is_some_and(|vs| vs.len() == 1 && vs[0] == v) {
                headers.remove(h);
                headers.insert(alias.into(), vec![]);
            }
        }
        Some(Self {
            admission: None,
            response_psk: None,
            reply: None,
            issued: None,
            method: String::new(),
            path: String::new(),
            status,
            headers,
        })
    }
}
enum ReadCipher<'a> {
    Noise(&'a mut snow::TransportState),
    Hpke(&'a mut Dec),
}
pub enum WriteCipher {
    Noise(Box<snow::TransportState>),
    Hpke(Box<Enc>, Box<Dec>),
}
pub struct Writer {
    epoch: i64,
    born: Instant,
    pub prefix: Vec<u8>,
    cipher: WriteCipher,
    pub mode: Mode,
}
pub struct Opened {
    pub meta: Meta,
    pub body: Vec<u8>,
    pub writer: Writer,
}
impl Ticket {
    pub fn open(mut self, bytes: &[u8]) -> Option<Opened> {
        let mut up = None;
        match &mut self.state {
            Cipher::Noise(_) => {}
            Cipher::RunningHpke { up: u, .. } => up = Some(u.take()?),
        };
        let (mut meta, body) = match &mut self.state {
            Cipher::Noise(s) => read_records(bytes, &mut ReadCipher::Noise(s))?,
            _ => read_records(bytes, &mut ReadCipher::Hpke(up.as_mut()?))?,
        };
        if meta.reply.take().is_some()
            || meta.issued.take().is_some()
            || meta.admission.is_some()
            || meta.response_psk.is_some()
        {
            return None;
        }
        let prefix = vec![];
        let cipher = match self.state {
            Cipher::Noise(s) => WriteCipher::Noise(s),
            Cipher::RunningHpke { down, .. } => WriteCipher::Hpke(down, up?),
        };
        Some(Opened {
            meta,
            body,
            writer: Writer {
                born: self.born,
                epoch: self.epoch,
                cipher,
                prefix,
                mode: self.mode,
            },
        })
    }
}
fn read_records(mut bytes: &[u8], dec: &mut ReadCipher<'_>) -> Option<(Meta, Vec<u8>)> {
    let mut meta = None;
    let mut body = Vec::new();
    let mut finished = false;
    while !bytes.is_empty() {
        if finished {
            return None;
        }
        let (len, rest) = bytes.split_at_checked(2)?;
        let n = u16::from_be_bytes(len.try_into().ok()?) as usize;
        if n < 17 || n > MAX_RECORD + 17 {
            return None;
        }
        let (record, tail) = rest.split_at_checked(n)?;
        bytes = tail;
        let p = match dec {
            ReadCipher::Noise(s) => {
                let mut d = vec![0; n];
                let n = s.read_message(record, &mut d).ok()?;
                d.truncate(n);
                d
            }
            ReadCipher::Hpke(s) => s.open(record, &[]).ok()?,
        };
        let (&kind, p) = p.split_first()?;
        match kind {
            b'Q' if meta.is_none() && bytes.is_empty() => {
                let (sz, rest) = p.split_at_checked(2)?;
                let (enc, last) =
                    rest.split_at_checked(u16::from_be_bytes(sz.try_into().ok()?) as usize)?;
                meta = Some(Meta::decode(enc)?);
                body.extend_from_slice(last);
                finished = true;
            }
            b'H' if meta.is_none() && p.len() <= MAX_RECORD => meta = Some(Meta::decode(p)?),
            b'D' if meta.is_some() && !p.is_empty() && body.len() + p.len() <= WIRE_MAX => {
                body.extend_from_slice(p)
            }
            b'F' if meta.is_some() && p.is_empty() => finished = true,
            _ => return None,
        }
    }
    if !finished {
        return None;
    }
    Some((meta?, body))
}
impl Writer {
    fn terminal(&mut self, ticket: &[u8], last: &[u8]) -> Result<Vec<u8>, PluginFault> {
        if last.is_empty() {
            return self.record(b'F', ticket);
        }
        let mut payload = Vec::with_capacity(1 + ticket.len() + last.len());
        payload.push(ticket.len() as u8);
        payload.extend_from_slice(ticket);
        payload.extend_from_slice(last);
        self.record(b'T', &payload)
    }
    pub fn record(&mut self, k: u8, b: &[u8]) -> Result<Vec<u8>, PluginFault> {
        if b.len() > MAX_RECORD {
            return Err(fault());
        }
        let mut p = Vec::with_capacity(b.len() + 1);
        p.push(k);
        p.extend_from_slice(b);
        let c = match &mut self.cipher {
            WriteCipher::Noise(s) => {
                let mut v = vec![0; p.len() + 16];
                let n = s.write_message(&p, &mut v).map_err(|_| fault())?;
                v.truncate(n);
                v
            }
            WriteCipher::Hpke(s, _) => s.seal(&p, &[]).map_err(|_| fault())?,
        };
        let mut out = Vec::with_capacity(c.len() + 2);
        out.extend_from_slice(&(c.len() as u16).to_be_bytes());
        out.extend(c);
        Ok(out)
    }
}
pub async fn collect(b: &mut HttpBody, limit: usize) -> Result<Vec<u8>, PluginFault> {
    let mut out = vec![];
    while let Some(f) = b.read().await? {
        match f {
            HttpFrame::Data(v) if v.len() <= limit - out.len() => out.extend(v),
            _ => return Err(fault()),
        }
    }
    Ok(out)
}

#[cfg(test)]
mod lifecycle_tests {
    use super::*;
    #[test]
    fn auto_identity_is_stable_and_missing_or_corrupt_state_fails_closed() {
        let temp = std::env::temp_dir().join(format!(
            "cre-lifecycle-{}",
            B64.encode(rand::random::<[u8; 16]>())
        ));
        let p = |id: &str| {
            let j = identity_journal(&temp, id)?;
            let (_, k) = j.receiver()?;
            Some(K::sk_to_pk(&<K as Kem>::PrivateKey::from_bytes(&*k).ok()?).to_bytes())
        };
        let a = p("a").unwrap();
        assert_eq!(p("a").unwrap(), a);
        std::fs::remove_file(temp.join("a/v1-replay.sqlite3")).unwrap();
        assert!(p("a").is_none());
        assert!(!temp.join("a/v1-replay.sqlite3").exists());
        assert!(p("b").is_some());
        std::fs::write(temp.join("b.public"), b"bad marker").unwrap();
        assert!(p("b").is_none());
        assert!(p("c").is_some());
        std::fs::remove_file(temp.join("c.public")).unwrap();
        assert!(p("c").is_none());
        std::fs::remove_dir_all(temp).unwrap();
    }
}
