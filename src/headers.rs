use gateway_plugin_sdk::call::middleware::MiddlewareHeader as Header;
use sha2::{Digest, Sha256};

pub fn one<'a>(hs: &'a [Header], name: &str) -> Option<&'a [u8]> {
    let mut values = hs.iter().filter(|h| h.name.eq_ignore_ascii_case(name));
    let v = values.next()?;
    values.next().is_none().then_some(v.value.as_slice())
}
pub fn has(hs: &[Header], name: &str) -> bool {
    hs.iter().any(|h| h.name.eq_ignore_ascii_case(name))
}
pub fn val(name: &str, v: impl Into<Vec<u8>>) -> Header {
    Header {
        name: name.to_owned(),
        value: v.into(),
    }
}
pub fn remove(hs: &mut Vec<Header>, name: &str) {
    hs.retain(|h| !h.name.eq_ignore_ascii_case(name));
}
pub fn set(hs: &mut Vec<Header>, name: &str, value: impl Into<Vec<u8>>) {
    remove(hs, name);
    hs.push(val(name, value));
}

/// Only relative, well-formed model paths may enter the gateway's normal router.
pub fn model_path(uri: &str) -> Option<String> {
    let (path, query) = uri
        .split_once('?')
        .map_or((uri, None), |(p, q)| (p, Some(q)));
    if path.len() > 8192
        || query
            .is_some_and(|q| q.len() > 8192 || q.bytes().any(|c| c < 32 || c == 127 || c == b'#'))
    {
        return None;
    }
    let rel = path.strip_prefix("/v1/compress/")?;
    for piece in rel.split('/') {
        if piece.is_empty()
            || matches!(piece, "." | "..")
            || !piece
                .bytes()
                .all(|c| c.is_ascii_alphanumeric() || b"-._~:".contains(&c))
        {
            return None;
        }
    }
    Some(match query {
        Some(q) => format!("/v1/{rel}?{q}"),
        None => format!("/v1/{rel}"),
    })
}

pub fn id(hs: &[Header], name: &str) -> Option<[u8; 32]> {
    let v = one(hs, name)?;
    if v.len() != 64 {
        return None;
    }
    let mut d = [0u8; 32];
    for (i, chunk) in v.chunks_exact(2).enumerate() {
        let parse = |c| match c {
            b'0'..=b'9' => Some(c - b'0'),
            b'a'..=b'f' => Some(c - b'a' + 10),
            _ => None,
        };
        d[i] = 16 * parse(chunk[0])? + parse(chunk[1])?;
    }
    Some(d)
}
pub fn hex(id: &[u8; 32]) -> String {
    format!("{:x}", sha2::digest::Output::<Sha256>::from(*id))
}

/// Opaque in-memory cache key; it never leaves this process. Partition by every authorization context.
pub fn scope(hs: &[Header], method: &str, uri: &str) -> Option<[u8; 32]> {
    let auths = ["authorization", "x-api-key", "x-goog-api-key"];
    if !auths
        .iter()
        .any(|n| one(hs, n).is_some_and(|v| !v.is_empty()))
    {
        return None;
    }
    for name in [
        "authorization",
        "x-openai-actor-authorization",
        "x-api-key",
        "x-goog-api-key",
        "openai-project",
        "openai-organization",
        "x-decision-session",
        "session_id",
        "conversation_id",
        "session-id",
        "thread-id",
        "x-codex-window-id",
        "x-codex-turn-metadata",
    ] {
        if has(hs, name) && one(hs, name).is_none() {
            return None;
        }
    }
    let modern = has(hs, "session-id") || has(hs, "thread-id") || has(hs, "x-codex-turn-metadata");
    if modern {
        for (key, legacy) in [
            ("session-id", "session_id"),
            ("thread-id", "conversation_id"),
        ] {
            let v = one(hs, key)?;
            if v.is_empty()
                || v.len() > 128
                || !v
                    .iter()
                    .all(|b| b.is_ascii_alphanumeric() || b"._:-".contains(b))
                || one(hs, legacy).is_some_and(|o| o != v)
            {
                return None;
            }
        }
    }
    let mut relevant: Vec<_> = hs
        .iter()
        .filter_map(|h| {
            let n = h.name.to_ascii_lowercase();
            let fixed = matches!(
                n.as_str(),
                "authorization"
                    | "x-api-key"
                    | "x-goog-api-key"
                    | "x-openai-actor-authorization"
                    | "openai-organization"
                    | "openai-project"
                    | "x-decision-session"
                    | "session_id"
                    | "conversation_id"
                    | "session-id"
                    | "thread-id"
            );
            (fixed || (n.starts_with("x-codex-") && !(modern && n == "x-codex-turn-metadata")))
                .then_some((n, h.value.as_slice()))
        })
        .collect();
    relevant.sort_by(|a, b| a.0.cmp(&b.0));
    let mut d = Sha256::new();
    let mut field = |v: &[u8]| {
        d.update((v.len() as u64).to_be_bytes());
        d.update(v)
    };
    field(method.as_bytes());
    field(uri.as_bytes());
    for (n, v) in relevant {
        field(n.as_bytes());
        field(v)
    }
    Some(d.finalize().into())
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn gate() {
        for u in [
            "/v1/compression",
            "/v1/compress",
            "/v1/compress/%2e%2e/admin",
            "/v1/compress/../admin",
            "/v1/compress//api",
            "https://else.test/v1/compress/models",
        ] {
            assert_eq!(model_path(u), None)
        }
        assert_eq!(
            model_path("/v1/compress/models?q=1").unwrap(),
            "/v1/models?q=1"
        );
    }
    #[test]
    fn partition() {
        let a = vec![
            val("Authorization", "Bearer alpha"),
            val("session-id", "s"),
            val("thread-id", "t"),
        ];
        let mut b = a.clone();
        b.push(val("x-codex-turn-metadata", "1"));
        assert_eq!(scope(&a, "POST", "/p"), scope(&b, "POST", "/p"));
        b[0].value = b"Bearer beta".to_vec();
        assert_ne!(scope(&a, "POST", "/p"), scope(&b, "POST", "/p"));
        assert!(scope(&[], "GET", "/p").is_none());
    }
}
