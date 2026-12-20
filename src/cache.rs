use sha2::{Digest, Sha256};
use std::{
    collections::VecDeque,
    sync::{Arc, Mutex},
    time::{Duration, Instant},
};
use zeroize::Zeroizing;

pub type Sum = [u8; 32];
pub type Bytes = Arc<Zeroizing<Vec<u8>>>;
pub const WINDOW: usize = 96 * 1024;
pub const MIN_PREFIX: usize = 16 * 1024;
pub const MAX_REQUEST: usize = 2 * 1024 * 1024;
const CAPACITY: usize = 24 * 1024 * 1024;
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Side {
    Upload,
    Download,
}
struct Item {
    scope: Sum,
    id: Sum,
    which: Side,
    time: Instant,
    data: Bytes,
}
#[derive(Default)]
pub struct Cache(Mutex<VecDeque<Item>>);
pub fn sum(b: &[u8]) -> Sum {
    Sha256::digest(b).into()
}
impl Cache {
    pub fn lookup(&self, scope: Sum, side: Side, id: Sum) -> Option<Bytes> {
        let mut q = self.0.lock().ok()?;
        q.retain(|e| e.time.elapsed() < Duration::from_secs(1200));
        q.iter()
            .rev()
            .find(|e| (e.scope, e.id, e.which) == (scope, id, side))
            .map(|e| e.data.clone())
    }
    pub fn save(&self, scope: Sum, side: Side, data: Vec<u8>) {
        if side == Side::Upload && !(MIN_PREFIX..=MAX_REQUEST).contains(&data.len())
            || side == Side::Download && (data.len() > WINDOW || data.is_empty())
        {
            return;
        }
        let id = sum(&data);
        let Ok(mut q) = self.0.lock() else { return };
        let mut keep = 0;
        // Keep at most one older entry for this scope and direction, plus the new one.
        let previous = q
            .iter()
            .rev()
            .find(|e| (e.scope, e.which) == (scope, side) && e.id != id)
            .map(|e| e.id);
        q.retain(|e| {
            let carry = e.time.elapsed() < Duration::from_secs(1200)
                && ((e.scope, e.which) != (scope, side) || Some(e.id) == previous);
            if carry {
                keep += e.data.len()
            };
            carry
        });
        while keep + data.len() > CAPACITY || q.len() >= 32 {
            let Some(e) = q.pop_front() else { break };
            keep -= e.data.len();
        }
        q.push_back(Item {
            scope,
            id,
            which: side,
            time: Instant::now(),
            data: Arc::new(Zeroizing::new(data)),
        });
    }
}
pub fn dict(bytes: &[u8]) -> Vec<u8> {
    if bytes.is_empty() {
        return Vec::new();
    }
    let tail = &bytes[bytes.len().saturating_sub(WINDOW)..];
    let mut v = Vec::with_capacity(tail.len() + 1);
    v.push(0);
    v.extend_from_slice(tail);
    v
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn isolated() {
        let c = Cache::default();
        let v = vec![4; MIN_PREFIX];
        let id = sum(&v);
        c.save([1; 32], Side::Upload, v);
        assert!(c.lookup([1; 32], Side::Upload, id).is_some());
        assert!(c.lookup([2; 32], Side::Upload, id).is_none());
        assert!(c.lookup([1; 32], Side::Download, id).is_none());
    }
}
