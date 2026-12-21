//! The RS instance owns the policy and secrets. A page request can change only this instance's
//! three-valued policy, using the registered admin-only bridge and stock revision-checked update.
use crate::{headers, inner};
use gateway_plugin_sdk::{
    call::middleware::http as wire,
    client::{HostClient, HttpBody, HttpRequest},
};
use serde::Deserialize;
use serde_json::{Value, json};
use std::{
    fs,
    os::unix::fs::{MetadataExt, PermissionsExt},
    path::{Path, PathBuf},
};
use zeroize::Zeroizing;

type Error = (u16, &'static str);
const HOST: Error = (
    503,
    "RS could not confirm the current settings. Refresh before retrying.",
);
const CHANGED: Error = (
    409,
    "RS settings changed. Reopen the plugin page to see the active tier.",
);
const ORIGIN: Error = (
    409,
    "Provision a private pairing key on the RS host before using a protected tier.",
);
const RESTORE: Error = (
    409,
    "Restore the saved Forward Secrecy identity before enabling it; no replacement was generated.",
);
const LIST: &str = "/api/admin/plugins/instances";
const UPDATE: &str = "/api/admin/plugins/instances/update";
const PROVISION: [&str; 5] = [
    "inner-public-endpoint",
    "pair-origin-listen",
    "pair-origin-cert",
    "pair-origin-key",
    "pair-origin-trusted-bearer",
];

fn home_state_dir(home: &Path) -> Option<PathBuf> {
    let legacy = home.join(".local/state/codex-relay-edge");
    match fs::symlink_metadata(&legacy) {
        Ok(_) => return Some(legacy),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(_) => return None,
    }
    let runtime = home.join(".runtime");
    let data = runtime.join("data");
    let uid = crate::replay::effective_uid()?;
    for path in [&runtime, &data] {
        let meta = match fs::symlink_metadata(path) {
            Ok(meta) => meta,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Some(legacy),
            Err(_) => return None,
        };
        if !meta.is_dir()
            || meta.mode() & 0o022 != 0
            || !(meta.uid() == uid || (path == &runtime && meta.uid() == 0))
        {
            return None;
        }
    }
    Some(data.join("codex-relay-edge"))
}

pub fn profile_path(cfg: &Value, id: &str) -> Option<PathBuf> {
    if id.is_empty()
        || id.len() > 128
        || !id
            .bytes()
            .all(|v| v.is_ascii_alphanumeric() || matches!(v, b'-' | b'_' | b'.'))
    {
        return None;
    }
    let explicit = cfg
        .get("inner-state-dir")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .map(PathBuf::from)
        .or_else(|| {
            std::env::var_os("XDG_STATE_HOME").map(|s| PathBuf::from(s).join("codex-relay-edge"))
        });
    let base = if let Some(path) = explicit {
        path
    } else if let Some(home) =
        std::env::home_dir().filter(|h| h.is_absolute() && h.parent().is_some() && h.is_dir())
    {
        home_state_dir(&home)?
    } else {
        PathBuf::from("/var/lib/codex-relay-edge")
    };
    base.is_absolute()
        .then(|| base.join(format!("pair-origin-{id}.json")))
}
// This nonsecret marker stays with the instance's durable state, not its stock RS config.
// Consequently rollback to the previous manifest never sees unknown configuration keys.
fn seen_location(profile: Option<&Path>) -> Result<PathBuf, Error> {
    let p = profile.ok_or(RESTORE)?.with_extension("high-seen");
    let d = p.parent().ok_or(RESTORE)?;
    use std::os::unix::fs::DirBuilderExt;
    fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(d)
        .map_err(|_| RESTORE)?;
    if !owned(d, false) {
        return Err(RESTORE);
    }
    Ok(p)
}
fn high_seen(profile: Option<&Path>) -> Result<bool, Error> {
    let p = seen_location(profile)?;
    match fs::symlink_metadata(&p) {
        Ok(_) if owned(&p, true) && fs::read(&p).ok().as_deref() == Some(b"v1\n") => Ok(true),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
        _ => Err(RESTORE),
    }
}
fn can_store_marker(profile: Option<&Path>) -> Result<(), Error> {
    use std::os::unix::fs::OpenOptionsExt;
    let p = seen_location(profile)?.with_extension(format!("probe-{}", std::process::id()));
    let f = fs::OpenOptions::new()
        .create_new(true)
        .write(true)
        .mode(0o600)
        .open(&p)
        .map_err(|_| RESTORE)?;
    let ok = f.sync_all();
    drop(f);
    let rm = fs::remove_file(p);
    ok.and(rm).map_err(|_| RESTORE)
}
pub fn remember_high(profile: Option<&Path>) -> Result<(), &'static str> {
    use std::{io::Write, os::unix::fs::OpenOptionsExt};
    const BAD: &str = "cannot preserve Forward Secrecy identity marker";
    if high_seen(profile).map_err(|_| BAD)? {
        return Ok(());
    }
    let p = seen_location(profile).map_err(|_| BAD)?;
    // Publish only complete markers, even when two stock generations overlap.
    let t = p.with_extension(format!("high-tmp-{}", std::process::id()));
    let mut f = fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(0o600)
        .open(&t)
        .map_err(|_| BAD)?;
    let written = (|| {
        f.write_all(b"v1\n")?;
        f.sync_all()?;
        fs::rename(&t, &p)?;
        fs::File::open(p.parent().unwrap())?.sync_all()
    })();
    if written.is_err() {
        let _ = fs::remove_file(t);
        return Err(BAD);
    }
    Ok(())
}
// The stock RS form has no callback to generate a secret while saving a tier. When
// High is selected there, create the initial identity in the owner-private state directory.
// Explicit existing credentials still win; an identity known to have existed is never reset.
pub fn open_managed_high(
    profile: Option<&Path>,
) -> Result<Option<Zeroizing<[u8; 64]>>, &'static str> {
    const ERR: &str = "restore the private pairing identity";
    let Some(profile) = profile else {
        return Ok(None);
    };
    let key = profile.with_extension("high-key");
    if key.parent().is_none_or(|p| !owned(p, false)) {
        return match key.parent().map(fs::symlink_metadata) {
            Some(Err(e)) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
            _ => Err(ERR),
        };
    }
    match fs::symlink_metadata(&key) {
        Ok(m) if owned(&key, true) && m.len() <= 128 => {
            let encoded = Zeroizing::new(fs::read_to_string(key).map_err(|_| ERR)?);
            if !high_seen(Some(profile)).map_err(|_| ERR)? {
                return Err(ERR);
            }
            inner::key(encoded.trim_end()).map(Some).ok_or(ERR)
        }
        Err(e)
            if e.kind() == std::io::ErrorKind::NotFound
                && !high_seen(Some(profile)).map_err(|_| ERR)? =>
        {
            Ok(None)
        }
        _ => Err(ERR),
    }
}
pub fn high_from_state(profile: Option<&Path>) -> Result<Zeroizing<[u8; 64]>, &'static str> {
    use std::io::Write;
    use std::os::unix::fs::OpenOptionsExt;
    const ERR: &str = "restore the private Forward Secrecy identity";
    let marker = seen_location(profile).map_err(|_| ERR)?;
    let dir = marker.parent().ok_or(ERR)?;
    let path = marker.with_extension("high-key");
    let lock_path = marker.with_extension("high-lock");
    let lock = fs::OpenOptions::new()
        .create(true)
        .truncate(false)
        .read(true)
        .write(true)
        .mode(0o600)
        .custom_flags(0o400000)
        .open(&lock_path)
        .map_err(|_| ERR)?;
    if !owned(&lock_path, true) {
        return Err(ERR);
    }
    lock.lock().map_err(|_| ERR)?;
    match fs::symlink_metadata(&path) {
        Ok(m) => {
            if !owned(&path, true) || m.len() > 128 {
                return Err(ERR);
            }
            let encoded = Zeroizing::new(fs::read_to_string(&path).map_err(|_| ERR)?);
            let key = inner::key(encoded.trim_end()).ok_or(ERR)?;
            remember_high(profile).map_err(|_| ERR)?;
            return Ok(key);
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        _ => return Err(ERR),
    }
    if high_seen(profile).map_err(|_| ERR)? {
        return Err(ERR);
    }
    let encoded = Zeroizing::new(inner::gen_key());
    let temp = marker.with_extension(format!("new-high-key-{}", std::process::id()));
    let mut f = fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(0o600)
        .open(&temp)
        .map_err(|_| ERR)?;
    let written = (|| {
        f.write_all(encoded.as_bytes())?;
        f.sync_all()?;
        fs::rename(&temp, &path)?;
        fs::File::open(dir)?.sync_all()
    })();
    if written.is_err() {
        let _ = fs::remove_file(&temp);
        return Err(ERR);
    }
    remember_high(profile).map_err(|_| ERR)?;
    inner::key(&encoded).ok_or(ERR)
}

fn owned(path: &Path, file: bool) -> bool {
    fs::symlink_metadata(path).is_ok_and(|m| {
        (if file {
            m.is_file() && m.nlink() == 1
        } else {
            m.is_dir()
        }) && m.permissions().mode() & 0o077 == 0
            && Some(m.uid()) == crate::replay::effective_uid()
    })
}
// The origin endpoint, listener and certificate paths come wholly from one administrator-provisioned source.
// The independent admin confirmation may be set explicitly in the RS form, including denial.
pub fn with_profile(cfg: &Value, path: Option<&Path>) -> Result<Value, &'static str> {
    if PROVISION[..4].iter().any(|k| cfg.get(k).is_some()) {
        return Ok(cfg.clone());
    }
    let Some(path) = path else {
        return Ok(cfg.clone());
    };
    match fs::symlink_metadata(path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(cfg.clone()),
        Ok(m)
            if m.len() <= 8192
                && path.parent().is_some_and(|d| owned(d, false))
                && owned(path, true) => {}
        _ => return Err("invalid private pairing profile"),
    }
    let v: Value =
        serde_json::from_slice(&fs::read(path).map_err(|_| "unreadable private pairing profile")?)
            .map_err(|_| "invalid private pairing profile")?;
    let fields = v
        .as_object()
        .filter(|o| o.keys().all(|k| PROVISION.contains(&k.as_str())) && o.len() == PROVISION.len())
        .ok_or("incomplete private pairing profile")?;
    let mut out = cfg.clone();
    for (k, v) in fields {
        if k != PROVISION[4] || cfg.get(k).is_none() {
            out[k] = v.clone();
        }
    }
    Ok(out)
}
pub fn origin_configured(cfg: &Value) -> bool {
    cfg["pair-origin-trusted-bearer"].as_bool() == Some(true)
        && cfg["inner-public-endpoint"]
            .as_str()
            .and_then(crate::enrollment::direct_name)
            .is_some()
        && cfg["pair-origin-listen"]
            .as_str()
            .and_then(|s| s.parse::<std::net::SocketAddr>().ok())
            .is_some_and(|s| s.port() == 9443)
        && ["pair-origin-cert", "pair-origin-key"]
            .iter()
            .all(|k| cfg[*k].as_str().is_some_and(|p| Path::new(p).is_absolute()))
}
pub struct Page {
    pub id: String,
    pub artifact: String,
    pub origin_ready: tokio::sync::Mutex<bool>,
    pub state: std::sync::Arc<crate::relay::State>,
    pub profile: Option<PathBuf>,
}
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Change {
    mode: String,
    revision: u64,
}
fn wire_name(mode: inner::Mode) -> &'static str {
    match mode {
        inner::Mode::Off => "off",
        inner::Mode::Standard => "standard",
        inner::Mode::Forward => "forward-secret",
    }
}
fn stored_name(mode: inner::Mode) -> &'static str {
    match mode {
        inner::Mode::Off => "關閉",
        inner::Mode::Standard => "標準",
        inner::Mode::Forward => "前向保密",
    }
}
fn secret(row: &Value, k: &str) -> bool {
    row["secretFields"]
        .as_array()
        .is_some_and(|s| s.iter().any(|v| v.as_str() == Some(k)))
}
pub fn error(e: Error) -> (u16, Value) {
    (
        e.0,
        json!({"code":if e == ORIGIN {"origin"} else if e == RESTORE {"restore"} else if e == CHANGED {"stale"} else {"unavailable"},"message":e.1}),
    )
}
async fn dispatch(
    host: &HostClient,
    path: &'static str,
    data: Option<Vec<u8>>,
) -> Result<Value, Error> {
    let post = data.is_some();
    let mut r = host
        .dispatch_http(HttpRequest {
            settings: Value::Null,
            method: if post { "POST" } else { "GET" }.into(),
            uri: path.into(),
            version: wire::Version::Http11,
            headers: if post {
                vec![headers::val("content-type", "application/json")]
            } else {
                vec![]
            },
            timeout_ms: Some(15000),
            body: data
                .map(HttpBody::from_bytes)
                .unwrap_or_else(HttpBody::empty),
        })
        .await
        .map_err(|_| HOST)?;
    if r.status != 200 {
        return Err(if r.status == 409 { CHANGED } else { HOST });
    }
    let b = inner::collect(&mut r.body, 2 * 1024 * 1024)
        .await
        .map_err(|_| HOST)?;
    let mut v = serde_json::from_slice::<Value>(&b).map_err(|_| HOST)?;
    if !v.is_object() || v.get("data").is_none() {
        return Err(HOST);
    }
    Ok(v["data"].take())
}
fn patch(
    row: &Value,
    change: &Change,
    ready: bool,
    profile: Option<&Path>,
    shared: bool,
) -> Result<Option<Value>, Error> {
    let mode = match change.mode.as_str() {
        "off" => inner::Mode::Off,
        "standard" => inner::Mode::Standard,
        "forward-secret" => inner::Mode::Forward,
        _ => return Err((400, "Unknown tier.")),
    };
    if row["revision"].as_u64() != Some(change.revision) {
        return Err(CHANGED);
    }
    let mut cfg = row["configuration"].clone();
    if !cfg.is_object()
        || row["id"].as_str().is_none()
        || row["name"].as_str().is_none()
        || row["artifactSha256"].as_str().is_none()
        || !row["bindings"].is_array()
        || !row["secretFields"].is_array()
        || row["enabled"] != true
    {
        return Err(HOST);
    }
    let prev = inner::Mode::parse(cfg["inner-policy"].as_str().unwrap_or("off")).ok_or(HOST)?;
    if prev == mode {
        return Ok(None);
    }
    if mode != inner::Mode::Off && !ready {
        return Err(ORIGIN);
    }
    let mut secrets = json!({});
    if mode == inner::Mode::Forward && !shared && !secret(row, "inner-key") {
        if prev == inner::Mode::Forward || high_seen(profile)? {
            return Err(RESTORE);
        }
        // Never derive a key from the relay bearer. RS stores this generated material in its
        // existing encrypted secret field in the same CAS transaction as the mode change.
        can_store_marker(profile)?;
        let k = Zeroizing::new(inner::gen_key());
        secrets["inner-key"] = Value::String(k.to_string());
    }
    cfg["inner-policy"] = stored_name(mode).into();
    Ok(Some(
        json!({"id":row["id"],"instance":{"name":row["name"],"artifactSha256":row["artifactSha256"],
        "enabled":true,"expectedRevision":change.revision,"configuration":cfg,"bindings":row["bindings"],"secrets":secrets}}),
    ))
}
impl Page {
    pub fn transport_status(&self) -> Value {
        let mut status = self.state.inner.stats();
        if let (Some(dir), Ok(exe), Some(uid)) = (
            self.profile
                .as_deref()
                .and_then(Path::parent)
                .and_then(Path::to_str),
            std::env::current_exe(),
            crate::replay::effective_uid(),
        ) && let Some(exe) = exe.to_str()
        {
            status["local_provision"] = json!({
                "exe":exe, "args":["--provision-pairing-key",&self.id,dir], "uid":uid
            });
        }
        status
    }

    async fn own(&self, host: &HostClient) -> Result<Value, Error> {
        let mut v = dispatch(host, LIST, None).await?;
        let rows = v.as_array_mut().ok_or(HOST)?;
        let row = rows
            .iter_mut()
            .find(|r| r["id"] == self.id)
            .ok_or(CHANGED)?;
        if row["artifactSha256"] != self.artifact
            || row["running"] != true
            || row["enabled"] != true
            || row["runtime"]["actualRevision"] != row["revision"]
            || row["runtime"]["actualArtifactSha256"] != self.artifact
        {
            return Err(CHANGED);
        }
        Ok(row.take())
    }
    async fn recheck_off_origin(&self, row: &Value) -> bool {
        // Re-read only the saved, independently provisioned configuration on an explicit click.
        // Do not infer trust from a DNS response and never send an admission bearer.
        let mut ready = self.origin_ready.lock().await;
        if *ready || !matches!(self.state.inner.mode, inner::Mode::Off) {
            return *ready;
        }
        let Ok(mut cfg) = with_profile(&row["configuration"], self.profile.as_deref()) else {
            return false;
        };
        if cfg["trust-relay-key"] == true
            || crate::shared_pair::load(self.profile.as_deref()).is_ok_and(|v| v.is_some())
        {
            *ready = true;
            return true;
        }
        if !origin_configured(&cfg) {
            return false;
        }
        if cfg.get("inner-state-dir").is_none() {
            if let Some(dir) = self
                .profile
                .as_deref()
                .and_then(Path::parent)
                .and_then(Path::to_str)
            {
                cfg["inner-state-dir"] = dir.into();
            }
        }
        let Ok(control) = inner::Server::new(
            inner::Mode::Off,
            None,
            None,
            &self.id,
            cfg["inner-public-endpoint"].as_str(),
        ) else {
            return false;
        };
        let off = std::sync::Arc::new(crate::relay::State {
            inner: std::sync::Arc::new(control),
            key: self.state.key.clone(),
            shared: None,
            bootstrap: false,
            cache: self.state.cache.clone(),
            slots: self.state.slots.clone(),
        });
        *ready = crate::enrollment::start(&cfg, off).await.is_ok();
        *ready
    }
    async fn handle(
        &self,
        host: &HostClient,
        method: &str,
        body: &[u8],
    ) -> Result<(u16, Value), Error> {
        if body.len() > 192 || (method == "GET" && !body.is_empty()) {
            return Err((400, "Invalid settings request."));
        }
        let row = self.own(host).await?;
        if method == "GET" {
            return Ok((
                200,
                json!({"mode":wire_name(self.state.inner.mode),"revision":row["revision"],"originReady":*self.origin_ready.lock().await,
                "profilePath":self.profile.as_ref().and_then(|p|p.to_str())}),
            ));
        }
        let change: Change = serde_json::from_slice(body)
            .map_err(|_| (400, "Use one tier and its current revision."))?;
        if change.revision != row["revision"].as_u64().ok_or(HOST)? {
            return Err(CHANGED);
        }
        let ready = match change.mode.as_str() {
            "standard" | "forward-secret" => self.recheck_off_origin(&row).await,
            "off" => false,
            _ => return Err((400, "Unknown tier.")),
        };
        let shared = crate::shared_pair::load(self.profile.as_deref()).is_ok_and(|v| v.is_some());
        if let Some(update) = patch(
            &row,
            &change,
            ready,
            self.profile.as_deref(),
            shared || row["configuration"]["trust-relay-key"] == true,
        )? {
            dispatch(
                host,
                UPDATE,
                Some(serde_json::to_vec(&update).map_err(|_| HOST)?),
            )
            .await?;
        }
        Ok((200, json!({"saved":true})))
    }
    pub async fn request(&self, host: &HostClient, method: &str, body: &[u8]) -> (u16, Value) {
        self.handle(host, method, body).await.unwrap_or_else(error)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::DirBuilderExt;
    fn fixture() -> (PathBuf, PathBuf) {
        let mut bytes = [0u8; 16];
        getrandom::fill(&mut bytes).unwrap();
        let dir =
            std::env::temp_dir().join(format!("cre-settings-{:x}", u128::from_ne_bytes(bytes)));
        std::fs::DirBuilder::new().mode(0o700).create(&dir).unwrap();
        let file = dir.join("profile.json");
        (dir, file)
    }
    fn row() -> Value {
        json!({"id":"one","name":"existing","enabled":true,"revision":7,"artifactSha256":"abc",
        "configuration":{"custom-fixture":"preserve"},"bindings":[{"a":true}],"secretFields":["relay-key"]})
    }
    fn change(mode: &str, revision: u64) -> Change {
        Change {
            mode: mode.into(),
            revision,
        }
    }
    #[test]
    fn changes_touch_only_this_tier_with_correct_revision_and_trust() {
        let r = row();
        assert_eq!(
            patch(&r, &change("off", 7), false, None, false).unwrap(),
            None
        );
        assert_eq!(
            patch(&r, &change("standard", 6), true, None, false),
            Err(CHANGED)
        );
        assert_eq!(
            patch(&r, &change("standard", 7), false, None, false),
            Err(ORIGIN)
        );
        assert!(patch(&r, &change("legacy", 7), true, None, false).is_err());
        assert!(
            serde_json::from_value::<Change>(json!({"mode":"off","revision":7,"id":"foreign"}))
                .is_err()
        );
        let v = patch(&r, &change("standard", 7), true, None, false)
            .unwrap()
            .unwrap();
        assert_eq!(v["instance"]["secrets"], json!({}));
        assert_eq!(v["instance"]["bindings"], r["bindings"]);
        assert_eq!(
            v["instance"]["configuration"],
            json!({"custom-fixture":"preserve","inner-policy":"標準"})
        );
    }
    #[test]
    fn high_requires_new_or_existing_secret_never_replaces_lost_identity() {
        let (dir, path) = fixture();
        let mut r = row();
        let fresh = patch(&r, &change("forward-secret", 7), true, Some(&path), false)
            .unwrap()
            .unwrap();
        assert!(inner::key(fresh["instance"]["secrets"]["inner-key"].as_str().unwrap()).is_some());
        remember_high(Some(&path)).unwrap();
        assert_eq!(
            patch(&r, &change("forward-secret", 7), true, Some(&path), false),
            Err(RESTORE)
        );
        r["secretFields"] = json!(["inner-key", "relay-key"]);
        let old = patch(&r, &change("forward-secret", 7), true, Some(&path), false)
            .unwrap()
            .unwrap();
        assert_eq!(old["instance"]["secrets"], json!({}));
        assert!(fs::read(path.with_extension("high-seen")).unwrap() == b"v1\n");
        fs::remove_dir_all(dir).unwrap();
    }
    #[test]
    fn explicit_or_partial_origin_never_inherits_trust_from_private_profile() {
        let (dir, path) = fixture();
        let prof = json!({"inner-public-endpoint":"https://example.invalid/v1/compress","pair-origin-listen":"127.0.0.1:9443","pair-origin-cert":"/example/cert","pair-origin-key":"/example/key","pair-origin-trusted-bearer":true});
        fs::write(&path, prof.to_string()).unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o600)).unwrap();
        assert!(origin_configured(
            &with_profile(&json!({}), Some(&path)).unwrap()
        ));
        let deny = json!({"pair-origin-trusted-bearer":false});
        let denied = with_profile(&deny, Some(&path)).unwrap();
        assert_eq!(denied[PROVISION[4]], false);
        assert!(!origin_configured(&denied));
        let incomplete = json!({"pair-origin-key":"/explicit"});
        assert_eq!(with_profile(&incomplete, Some(&path)).unwrap(), incomplete);
        fs::set_permissions(&path, fs::Permissions::from_mode(0o644)).unwrap();
        assert!(with_profile(&json!({}), Some(&path)).is_err());
        fs::set_permissions(&path, fs::Permissions::from_mode(0o600)).unwrap();
        let mut v = prof.clone();
        v["inner-key"] = "unexpected".into();
        fs::write(&path, v.to_string()).unwrap();
        assert!(with_profile(&json!({}), Some(&path)).is_err());
        let link = dir.join("reference");
        std::os::unix::fs::symlink(&path, &link).unwrap();
        assert!(with_profile(&json!({}), Some(&link)).is_err());
        assert!(profile_path(&json!({"inner-state-dir":dir}), "../../wrong").is_none());
        assert!(profile_path(&json!({"inner-state-dir":dir}), "publisher.plugin-1").is_some());
        fs::remove_dir_all(dir).unwrap();
    }
    #[test]
    fn stock_data_volume_persists_pairing_and_replay_across_restarts() {
        let (home, _) = fixture();
        let data = home.join(".runtime/data");
        fs::DirBuilder::new()
            .recursive(true)
            .mode(0o755)
            .create(&data)
            .unwrap();
        let state = data.join("codex-relay-edge");
        let start = || {
            let base = home_state_dir(&home).unwrap();
            assert_eq!(base, state);
            let profile = base.join("pair-origin-test.json");
            let key = crate::shared_pair::provision(Some(&profile)).unwrap();
            let forward = crate::shared_pair::forward(Some(&profile)).unwrap();
            let standard =
                inner::Server::new(inner::Mode::Standard, None, base.to_str(), "test", None)
                    .unwrap();
            (key, forward, standard.public().unwrap())
        };
        let first = start();
        assert!(owned(&state, false));
        assert!(!home.join(".local").exists());
        assert!(first == start());
        fs::remove_dir_all(home).unwrap();
    }
    #[test]
    fn existing_home_identity_takes_precedence_over_stock_data() {
        let (home, _) = fixture();
        let legacy = home.join(".local/state/codex-relay-edge");
        assert_eq!(home_state_dir(&home).unwrap(), legacy);
        let profile = legacy.join("pair-origin-test.json");
        let key = crate::shared_pair::provision(Some(&profile)).unwrap();
        fs::DirBuilder::new()
            .recursive(true)
            .mode(0o700)
            .create(home.join(".runtime/data"))
            .unwrap();
        assert_eq!(home_state_dir(&home).unwrap(), legacy);
        assert!(crate::shared_pair::load(Some(&profile)).unwrap().unwrap() == key);
        fs::set_permissions(&legacy, fs::Permissions::from_mode(0o755)).unwrap();
        assert_eq!(home_state_dir(&home).unwrap(), legacy);
        assert!(crate::shared_pair::load(Some(&profile)).is_err());
        fs::remove_dir_all(home).unwrap();
    }
    #[test]
    fn unsafe_stock_volume_never_redirects_pairing_state() {
        let (home, _) = fixture();
        let runtime = home.join(".runtime");
        let data = runtime.join("data");
        fs::DirBuilder::new().mode(0o700).create(&runtime).unwrap();
        std::os::unix::fs::symlink(&home, &data).unwrap();
        assert!(home_state_dir(&home).is_none());
        fs::remove_file(&data).unwrap();
        fs::create_dir(&data).unwrap();
        fs::set_permissions(&data, fs::Permissions::from_mode(0o777)).unwrap();
        assert!(home_state_dir(&home).is_none());
        fs::remove_dir_all(home).unwrap();
    }
    #[test]
    fn stock_high_generates_once_and_rejects_deleted_keys() {
        let (dir, profile) = fixture();
        let first = high_from_state(Some(&profile)).unwrap();
        assert_eq!(&*first, &*high_from_state(Some(&profile)).unwrap());
        let p = profile.with_extension("high-key");
        assert_eq!(fs::metadata(&p).unwrap().mode() & 0o777, 0o600);
        fs::remove_file(p).unwrap();
        assert!(high_from_state(Some(&profile)).is_err());
        fs::remove_dir_all(dir).unwrap();
    }
    #[test]
    fn local_pairing_does_not_reuse_high_material_or_reset_if_lost() {
        let (dir, profile) = fixture();
        assert!(crate::shared_pair::load(Some(&profile)).unwrap().is_none());
        let p = crate::shared_pair::provision(Some(&profile)).unwrap();
        let high = high_from_state(Some(&profile)).unwrap();
        let forward = crate::shared_pair::forward(Some(&profile)).unwrap();
        assert_ne!(*p, *high);
        assert_ne!(*forward, *p);
        assert_ne!(*forward, *high);
        assert_eq!(
            *forward,
            *crate::shared_pair::forward(Some(&profile)).unwrap()
        );
        assert_eq!(
            *crate::shared_pair::load(Some(&profile)).unwrap().unwrap(),
            *p
        );
        assert_eq!(*crate::shared_pair::provision(Some(&profile)).unwrap(), *p);
        fs::remove_file(dir.join("shared-profile.high-key")).unwrap();
        assert!(crate::shared_pair::load(Some(&profile)).is_err());
        assert!(crate::shared_pair::provision(Some(&profile)).is_err());
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn stock_schema_requires_explicit_trust_and_no_extension_page() {
        let manifest: Value = serde_json::from_str(include_str!("../plugin.json")).unwrap();
        let schema = &manifest["configurationSchema"];
        assert_eq!(schema["properties"].as_object().unwrap().len(), 4);
        assert_eq!(schema["properties"]["trust-relay-key"]["default"], false);
        assert!(manifest.get("resources").is_none());
        assert_eq!(
            schema["patternProperties"]["^pair-origin-trusted-bearer$"]["type"],
            "boolean"
        );
        assert_eq!(schema["required"], json!(["relay-key"]));
        assert_eq!(
            schema["properties"]["inner-policy"]["enum"],
            json!(["關閉", "標準", "前向保密"])
        );
        assert_eq!(schema["properties"]["inner-policy"]["default"], "關閉");
        assert_eq!(schema["additionalProperties"], false);
    }
}
