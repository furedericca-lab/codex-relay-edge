//! A pre-shared, separately provisioned secret authenticates policy over the existing relay URL.
//! The CDN carries an ordinary bounded POST with standard Noise messages. Its TLS certificate
//! is never used as proof of RS identity. First-flight replays perform no application action.
use crate::{inner, relay::State, settings};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD as B64};
use std::path::Path;
use zeroize::Zeroizing;

pub const BOOTSTRAP: &str = "/v1/compress/.inner/bootstrap";
const BOOTSTRAP_LABEL: &[u8] = b"codex-relay-edge/bootstrap/1";
pub const ROUTE: &str = "/v1/compress/.inner/pairing";
pub const PREFIX: &str = "cre3.";
pub const REQUEST_LEN: usize = 49; // Noise NNpsk0, one encrypted application byte.
const PROLOGUE: &[u8] = b"codex-relay-edge/pairing/1";

pub type Key = Zeroizing<[u8; 64]>;

fn identity_path(profile: Option<&Path>, namespace: &str) -> Option<std::path::PathBuf> {
    let p = profile?;
    Some(p.with_file_name(format!("{namespace}-{}", p.file_name()?.to_str()?)))
}

pub fn provision(profile: Option<&Path>) -> Result<Key, &'static str> {
    let p = identity_path(profile, "shared")
        .ok_or("invalid RS instance id or private state location")?;
    settings::high_from_state(Some(&p))
}

pub fn load(profile: Option<&Path>) -> Result<Option<Key>, &'static str> {
    let Some(p) = identity_path(profile, "shared") else {
        return Ok(None);
    };
    settings::open_managed_high(Some(&p))
}

pub fn forward(profile: Option<&Path>) -> Result<Key, &'static str> {
    let p = identity_path(profile, "shared-forward")
        .ok_or("invalid RS instance id or private state location")?;
    settings::high_from_state(Some(&p))
}

pub fn render(key: &Key) -> String {
    format!("{PREFIX}{}", B64.encode(&**key))
}

/// The independently random first half is used only inside the encrypted Standard admission
/// record. The other half is exclusively the Noise PSK. Neither is the old clear bearer.
pub fn standard_admission(key: &Key) -> Zeroizing<String> {
    Zeroizing::new(format!("private_{}", B64.encode(&key[..32])))
}

pub fn reply(key: &Key, incoming: &[u8], state: &State, bootstrap: bool) -> Option<Vec<u8>> {
    use hmac::{Hmac, Mac};
    if incoming.len() != REQUEST_LEN
        || (bootstrap && (!state.bootstrap || state.inner.mode == inner::Mode::Off))
    {
        return None;
    }
    let derived;
    let (label, psk) = if bootstrap {
        let mut mac = Hmac::<sha2::Sha256>::new_from_slice(&state.key).ok()?;
        mac.update(BOOTSTRAP_LABEL);
        derived = Zeroizing::new(<[u8; 32]>::from(mac.finalize().into_bytes()));
        (BOOTSTRAP_LABEL, &*derived)
    } else {
        (PROLOGUE, key[32..].try_into().ok()?)
    };
    let mut hs = snow::Builder::new("Noise_NNpsk0_25519_ChaChaPoly_SHA256".parse().ok()?)
        .prologue(label)
        .ok()?
        .psk(0, psk)
        .ok()?
        .build_responder()
        .ok()?;
    let mut flags = [0u8; 1];
    if hs.read_message(incoming, &mut flags).ok()? != 1 || flags[0] > 1 {
        return None;
    }

    let mode = state.inner.mode;
    let mut data = serde_json::json!({"version": 1, "mode": match mode {
        inner::Mode::Off => "off",
        inner::Mode::Standard => "standard",
        inner::Mode::Forward => "forward-secret",
    }});
    // Authenticated Off keeps the original relay protocol usable; only the distinct
    // legacy bearer is ever eligible for clear use. This does not disclose the Noise PSK.
    if bootstrap {
        if flags[0] != 1 {
            return None;
        }
        data["material"] = render(key).into();
    } else if mode == inner::Mode::Off {
        data["material"] = std::str::from_utf8(&state.key).ok()?.into();
    } else if flags[0] == 1 {
        data["material"] = state.inner.pairing_material()?.as_str().into();
    }
    let mut body = Zeroizing::new(serde_json::to_vec(&data).ok()?);
    if let Some(serde_json::Value::String(s)) = data.get_mut("material") {
        zeroize::Zeroize::zeroize(s);
    }
    let mut wire = vec![0; body.len() + 48];
    let written = hs.write_message(&body, &mut wire).ok()?;
    zeroize::Zeroize::zeroize(&mut *body);
    wire.truncate(written);
    Some(wire)
}
