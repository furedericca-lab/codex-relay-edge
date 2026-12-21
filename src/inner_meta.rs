//! Compact authenticated HTTP metadata. No history/dynamic dictionary for arbitrary header values.
use super::{B64, FIELDS, MAX_RECORD, Meta};
use base64::Engine;
use std::collections::BTreeMap;
const TAG: u8 = 0xe1;
const METHODS: &[&str] = &["", "POST", "GET", "HEAD", "PUT", "PATCH", "DELETE"];
const PATHS: &[&str] = &[
    "",
    "/v1/compress/responses",
    "/v1/compress/models",
    "/v1/compress/chat/completions",
];
const NAMES: &[&str] = &[
    "",
    "authorization",
    "x-relay-id",
    "x-relay-base",
    "x-relay-dict",
    "x-relay-prefix",
    "user-agent",
    "content-type",
    "x-relay-content-type",
    "x-request-id",
    "accept",
    "x-relay-edge",
    "x-relay-codec",
    "x-relay-hit",
    "x-relay-probe",
    "x-relay-remember",
    "cache-control",
    "x-accel-buffering",
    "x-decision-session",
    "openai-beta",
    "openai-organization",
    "openai-project",
];
fn is_digest(n: &str) -> bool {
    matches!(n, "x-relay-id" | "x-relay-base" | "x-relay-dict")
}
fn putstr(out: &mut Vec<u8>, v: &str) -> Option<()> {
    if v.len() > 32767 {
        return None;
    }
    out.extend_from_slice(&(v.len() as u16).to_be_bytes());
    out.extend_from_slice(v.as_bytes());
    Some(())
}
fn putsymbol(out: &mut Vec<u8>, t: &[&str], s: &str) -> Option<()> {
    if let Some(i) = t.iter().position(|&x| x == s) {
        out.push(i as u8);
        Some(())
    } else {
        out.push(255);
        putstr(out, s)
    }
}
fn hex_nibble(c: u8) -> Option<u8> {
    match c {
        b'0'..=b'9' => Some(c - b'0'),
        b'a'..=b'f' => Some(c - b'a' + 10),
        _ => None,
    }
}
fn digest_bytes(v: &str) -> Option<[u8; 32]> {
    let raw = v.as_bytes();
    if raw.len() != 64 {
        return None;
    }
    let mut out = [0; 32];
    for (d, c) in out.iter_mut().zip(raw.chunks_exact(2)) {
        *d = hex_nibble(c[0])? * 16 + hex_nibble(c[1])?
    }
    Some(out)
}
fn hex_s(v: &[u8]) -> String {
    let alphabet = b"0123456789abcdef";
    let mut s = String::with_capacity(2 * v.len());
    for b in v {
        s.push(alphabet[(b >> 4) as usize] as char);
        s.push(alphabet[(b & 15) as usize] as char)
    }
    s
}
struct Reader<'a>(&'a [u8]);
impl<'a> Reader<'a> {
    fn take(&mut self, n: usize) -> Option<&'a [u8]> {
        let (x, r) = self.0.split_at_checked(n)?;
        self.0 = r;
        Some(x)
    }
    fn byte(&mut self) -> Option<u8> {
        self.take(1)?.first().copied()
    }
    fn word(&mut self) -> Option<u16> {
        Some(u16::from_be_bytes(self.take(2)?.try_into().ok()?))
    }
    fn string(&mut self) -> Option<String> {
        let n = self.word()? as usize;
        if n > 32767 {
            return None;
        }
        Some(std::str::from_utf8(self.take(n)?).ok()?.to_owned())
    }
    fn symbol(&mut self, t: &[&str]) -> Option<String> {
        match self.byte()? {
            255 => self.string(),
            x => t.get(x as usize).map(|s| (*s).to_owned()),
        }
    }
}
impl Meta {
    pub fn encode(&self) -> Option<Vec<u8>> {
        if self.status > 599 || self.headers.len() > 96 {
            return None;
        }
        let mut o = Vec::with_capacity(256);
        o.push(TAG);
        putsymbol(&mut o, METHODS, &self.method)?;
        putsymbol(&mut o, PATHS, &self.path)?;
        o.extend_from_slice(&self.status.to_be_bytes());
        let (mut bits, mut count) = (0u16, 0u8);
        for (n, v) in &self.headers {
            if n.starts_with(':') {
                if !v.is_empty() {
                    return None;
                }
                let i = FIELDS.iter().position(|f| f.0 == n)?;
                bits |= 1 << i
            } else {
                count += 1
            }
        }
        o.extend_from_slice(&bits.to_be_bytes());
        o.push(count);
        for (n, vs) in &self.headers {
            if n.starts_with(':') {
                continue;
            }
            let n = n.to_ascii_lowercase();
            if n.is_empty() || n.len() > 128 || vs.is_empty() || vs.len() > 16 {
                return None;
            }
            putsymbol(&mut o, NAMES, &n)?;
            o.push(vs.len() as u8);
            for v in vs {
                if is_digest(&n)
                    && let Some(h) = digest_bytes(v)
                {
                    o.push(0x80);
                    o.extend_from_slice(&h)
                } else {
                    putstr(&mut o, v)?
                }
            }
        }
        match (
            &self.admission,
            self.issued,
            &self.reply,
            &self.response_psk,
        ) {
            (None, None, None, None) => o.push(0),
            (Some(a), Some(i), Some(r), Some(k)) if i > 0 => {
                o.push(1);
                o.extend_from_slice(&i.to_be_bytes());
                putstr(&mut o, a)?;
                for s in [r, k] {
                    let v = B64.decode(s).ok()?;
                    if v.len() != 32 {
                        return None;
                    }
                    o.extend_from_slice(&v)
                }
            }
            _ => return None,
        }
        (o.len() < MAX_RECORD).then_some(o)
    }
    pub fn decode(input: &[u8]) -> Option<Self> {
        if input.is_empty() || input.len() >= MAX_RECORD {
            return None;
        }
        let mut r = Reader(input);
        if r.byte()? != TAG {
            return None;
        }
        let method = r.symbol(METHODS)?;
        let path = r.symbol(PATHS)?;
        let status = r.word()?;
        let bits = r.word()?;
        if status > 599 || bits >> FIELDS.len() != 0 {
            return None;
        }
        let mut headers = BTreeMap::new();
        for (i, f) in FIELDS.iter().enumerate() {
            if bits & (1 << i) != 0 {
                headers.insert(f.0.to_owned(), vec![]);
            }
        }
        let count = r.byte()? as usize;
        if count + headers.len() > 96 {
            return None;
        }
        for _ in 0..count {
            let n = r.symbol(NAMES)?;
            if n.is_empty()
                || n.len() > 128
                || n.starts_with(':')
                || n.bytes().any(|b| b.is_ascii_uppercase())
                || headers.contains_key(&n)
            {
                return None;
            }
            let z = r.byte()? as usize;
            if z == 0 || z > 16 {
                return None;
            }
            let mut vs = Vec::with_capacity(z);
            for _ in 0..z {
                if r.0.first() == Some(&0x80) {
                    if !is_digest(&n) {
                        return None;
                    }
                    r.byte()?;
                    vs.push(hex_s(r.take(32)?))
                } else {
                    vs.push(r.string()?)
                }
            }
            headers.insert(n, vs);
        }
        let (mut issued, mut admission, mut reply, mut response_psk) = (None, None, None, None);
        match r.byte()? {
            0 => {}
            1 => {
                let i = i64::from_be_bytes(r.take(8)?.try_into().ok()?);
                if i <= 0 {
                    return None;
                }
                issued = Some(i);
                admission = Some(r.string()?);
                reply = Some(B64.encode(r.take(32)?));
                response_psk = Some(B64.encode(r.take(32)?));
            }
            _ => return None,
        }
        if !r.0.is_empty() {
            return None;
        }
        Some(Self {
            issued,
            admission,
            reply,
            response_psk,
            method,
            path,
            status,
            headers,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::Value;
    #[test]
    fn shared_metadata_interoperability_and_record_boundaries() {
        let cases: Vec<Value> =
            serde_json::from_str(include_str!("../testdata/inner-meta-v1.json")).unwrap();
        for c in cases {
            let m: Meta = serde_json::from_value(c["meta"].clone()).unwrap();
            let expected = c["hex"]
                .as_str()
                .unwrap()
                .as_bytes()
                .chunks_exact(2)
                .map(|x| u8::from_str_radix(std::str::from_utf8(x).unwrap(), 16).unwrap())
                .collect::<Vec<_>>();
            assert_eq!(m.encode().unwrap(), expected);
            let got = Meta::decode(&expected).unwrap();
            assert_eq!(serde_json::to_value(got).unwrap(), c["meta"]);
            for k in 0..expected.len() {
                assert!(Meta::decode(&expected[..k]).is_none())
            }
            let mut trailing = expected.clone();
            trailing.push(0);
            assert!(Meta::decode(&trailing).is_none());
        }
    }
}
