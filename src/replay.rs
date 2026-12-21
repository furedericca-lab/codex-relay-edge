//! Persist only accepted first-flight fingerprints. A confirmed SQLite commit
//! must precede an upstream operation; process-local replay state is insufficient.
use rusqlite::{Connection, OptionalExtension, TransactionBehavior, params};
#[cfg(unix)]
use std::os::unix::fs::{DirBuilderExt, MetadataExt, PermissionsExt};
use std::{
    fs,
    path::Path,
    sync::Mutex,
    time::{SystemTime, UNIX_EPOCH},
};
use zeroize::Zeroizing;
pub struct Journal(Mutex<Connection>);
fn now() -> Option<i64> {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .ok()?
        .as_secs()
        .try_into()
        .ok()
}
impl Journal {
    pub fn open(dir: &Path) -> Option<Self> {
        if !dir.is_absolute() {
            return None;
        }
        let mut builder = fs::DirBuilder::new();
        builder.recursive(true);
        #[cfg(unix)]
        builder.mode(0o700);
        builder.create(dir).ok()?;
        let meta = fs::symlink_metadata(dir).ok()?;
        if !meta.is_dir() {
            return None;
        }
        #[cfg(unix)]
        if meta.permissions().mode() & 0o077 != 0 || meta.uid() != effective_uid()? {
            return None;
        }
        let path = dir.join("v1-replay.sqlite3");
        if path.exists() && !fs::symlink_metadata(&path).ok()?.is_file() {
            return None;
        }
        let conn = Connection::open(path).ok()?;
        conn.busy_timeout(std::time::Duration::from_millis(500))
            .ok()?;
        conn.execute_batch("PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA secure_delete=ON; CREATE TABLE IF NOT EXISTS receiver (id INTEGER PRIMARY KEY CHECK(id=1), epoch INTEGER NOT NULL, sk BLOB NOT NULL); CREATE TABLE IF NOT EXISTS replay (fingerprint BLOB PRIMARY KEY, expires INTEGER NOT NULL) WITHOUT ROWID; CREATE INDEX IF NOT EXISTS expires_idx ON replay(expires); CREATE TABLE IF NOT EXISTS clock (id INTEGER PRIMARY KEY CHECK(id=1), high INTEGER NOT NULL); INSERT OR IGNORE INTO clock VALUES(1,0);").ok()?;
        Some(Self(Mutex::new(conn)))
    }
    pub fn receiver(&self) -> Option<(i64, Zeroizing<[u8; 32]>)> {
        let c = self.0.lock().ok()?;
        c.query_row("SELECT epoch,sk FROM receiver WHERE id=1", [], |r| {
            Ok((r.get(0)?, Zeroizing::new(r.get(1)?)))
        })
        .ok()
    }
    pub fn epoch(&self) -> Option<i64> {
        let c = self.0.lock().ok()?;
        let mut stmt = c
            .prepare_cached("SELECT epoch FROM receiver WHERE id=1")
            .ok()?;
        stmt.query_row([], |r| r.get(0)).ok()
    }
    pub fn initialize_receiver(&self, sk: &[u8]) -> Option<()> {
        let mut c = self.0.lock().ok()?;
        let tx = c
            .transaction_with_behavior(TransactionBehavior::Immediate)
            .ok()?;
        let old: i64 = tx
            .query_row("SELECT epoch FROM receiver WHERE id=1", [], |r| r.get(0))
            .optional()
            .ok()?
            .unwrap_or(0);
        if old != 0 {
            return None;
        }
        tx.execute(
            "INSERT INTO receiver(id,epoch,sk) VALUES(1,?,?)",
            params![old.checked_add(1)?, sk],
        )
        .ok()?;
        tx.commit().ok()
    }
    pub fn reserve(&self, fp: &[u8], at: i64, epoch: i64) -> bool {
        self.reserve_at(fp, at, now(), Some(epoch)).is_some()
    }
    fn reserve_at(&self, fp: &[u8], at: i64, now: Option<i64>, epoch: Option<i64>) -> Option<()> {
        let now = now?;
        if at < now - 120 || at > now + 30 {
            return None;
        }
        let mut c = self.0.lock().ok()?;
        let tx = c
            .transaction_with_behavior(TransactionBehavior::Immediate)
            .ok()?;
        if let Some(e) = epoch {
            let cur: i64 = tx
                .query_row("SELECT epoch FROM receiver WHERE id=1", [], |r| r.get(0))
                .ok()?;
            if cur != e {
                return None;
            }
        }
        let hi: i64 = tx
            .query_row("SELECT high FROM clock WHERE id=1", [], |r| r.get(0))
            .ok()?;
        if now < hi {
            return None;
        } // A clock rollback cannot re-admit a discarded fingerprint.
        tx.execute("UPDATE clock SET high=? WHERE id=1", [now])
            .ok()?;
        tx.execute("DELETE FROM replay WHERE expires<?", [now])
            .ok()?;
        let count: i64 = tx
            .query_row("SELECT count(*) FROM replay", [], |r| r.get(0))
            .ok()?;
        if count >= 4096 {
            return None;
        }
        if tx
            .execute(
                "INSERT OR IGNORE INTO replay(fingerprint,expires) VALUES(?,?)",
                params![fp, at + 120],
            )
            .ok()?
            != 1
        {
            return None;
        }
        tx.commit().ok()
    }
}
#[cfg(unix)]
pub(crate) fn effective_uid() -> Option<u32> {
    // This binary ships for Linux. Do not infer ownership from HOME or USER.
    fs::read_to_string("/proc/self/status")
        .ok()?
        .lines()
        .find(|v| v.starts_with("Uid:"))?
        .split_whitespace()
        .nth(2)?
        .parse()
        .ok()
}
#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;
    #[test]
    fn concurrent_duplicate_restart_freshness_rotation_and_missing_store() {
        let mut id = [0; 12];
        getrandom::fill(&mut id).unwrap();
        let d = std::env::temp_dir().join(format!("cre-test-{id:x?}"));
        let j = Arc::new(Journal::open(&d).unwrap());
        let accepted = std::thread::scope(|s| {
            let tasks = (0..12)
                .map(|_| s.spawn(|| j.reserve_at(b"pairA/first", 110, Some(110), None).is_some()))
                .collect::<Vec<_>>();
            tasks
                .into_iter()
                .filter_map(|t| t.join().ok())
                .filter(|b| *b)
                .count()
        });
        assert_eq!(accepted, 1);
        drop(j);
        let j = Journal::open(&d).unwrap();
        assert!(j.reserve_at(b"pairA/first", 110, Some(112), None).is_none());
        assert!(j.reserve_at(b"pairB/first", 110, Some(112), None).is_some());
        assert!(j.reserve_at(b"old", 0, Some(200), None).is_none());
        assert!(j.reserve_at(b"future", 160, Some(112), None).is_none());
        assert!(j.reserve_at(b"other", 111, Some(111), None).is_none());
        assert!(Journal::open(&d.join("v1-replay.sqlite3")).is_none());
        std::fs::remove_dir_all(&d).unwrap();
    }
}
