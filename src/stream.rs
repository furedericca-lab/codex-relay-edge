//! Generate a single checksummed wire frame. Finish only after a clean host EOF.
use crate::cache::{Cache, Side, Sum, WINDOW};
use gateway_plugin_sdk::{
    ErrorCode, PluginFault,
    client::{HttpBody, HttpFrame, PullResponseFuture, PullResponseStream},
};
use std::{collections::VecDeque, io::Write, sync::Arc, time::Duration};
use tokio::{sync::OwnedSemaphorePermit, time::Instant};
use zstd::stream::write::Encoder;

pub(crate) const FLUSH_AFTER: Duration = Duration::from_millis(64);
pub(crate) const BATCH_LIMIT_BYTES: usize = 96 * 1024;
pub(crate) const RPC_DATA_BYTES: usize = 4095;

pub fn fault() -> PluginFault {
    PluginFault::new(ErrorCode::Upstream, "relay transport was interrupted")
}
// This bounded scanner only decides when to flush. It does not normalize bytes
// or interpret application events (including finish markers).
#[derive(Default)]
struct SseDispatch {
    bom: usize,
    after_cr: bool,
    line: SseLine,
    has_data: bool,
}

enum SseLine {
    Field(usize),
    Data,
    Other,
}

impl Default for SseLine {
    fn default() -> Self {
        Self::Field(0)
    }
}

impl SseDispatch {
    fn sees_event(&mut self, bytes: &[u8]) -> bool {
        const BOM: &[u8] = b"\xef\xbb\xbf";
        const DATA: &[u8] = b"data";
        for &byte in bytes {
            if let Some(&expected) = BOM.get(self.bom) {
                if byte == expected {
                    self.bom += 1;
                    continue;
                }
                if self.bom != 0 {
                    // Incomplete BOM bytes are characters of the first field.
                    self.line = SseLine::Other;
                }
                self.bom = BOM.len();
            }
            // CR always ends a line. The LF of a CRLF pair is not a second
            // empty line, even when it arrives in a separate HTTP body frame.
            if std::mem::take(&mut self.after_cr) && byte == b'\n' {
                continue;
            }
            if matches!(byte, b'\r' | b'\n') {
                self.after_cr = byte == b'\r';
                match std::mem::take(&mut self.line) {
                    SseLine::Field(0) if self.has_data => return true,
                    SseLine::Field(n) if n == DATA.len() => self.has_data = true,
                    SseLine::Data => self.has_data = true,
                    _ => {}
                }
            } else if let SseLine::Field(n) = self.line {
                self.line = if DATA.get(n) == Some(&byte) {
                    SseLine::Field(n + 1)
                } else if n == DATA.len() && byte == b':' {
                    SseLine::Data
                } else {
                    SseLine::Other
                };
            }
        }
        false
    }
}

enum FirstFlush {
    Body,
    Event(SseDispatch),
    Consumed,
}

pub struct Download {
    source: HttpBody,
    encoder: Option<Encoder<'static, Vec<u8>>>,
    output: VecDeque<u8>,
    delayed: Option<Instant>,
    pending: usize,
    first: FirstFlush,
    ended: bool,
    cache: Option<(Arc<Cache>, Sum, Vec<u8>)>,
    _slot: OwnedSemaphorePermit,
}
impl Download {
    pub fn new(
        source: HttpBody,
        dict: &[u8],
        sse: bool,
        cache: Option<(Arc<Cache>, Sum)>,
        slot: OwnedSemaphorePermit,
    ) -> Result<Self, PluginFault> {
        let mut e = Encoder::with_dictionary(Vec::new(), if dict.is_empty() { 8 } else { 4 }, dict)
            .map_err(|_| fault())?;
        e.include_checksum(true)
            .and_then(|_| e.window_log(20))
            .map_err(|_| fault())?;
        if dict.is_empty() {
            use zstd::zstd_safe::CParameter;
            e.set_parameter(CParameter::HashLog(17))
                .and_then(|_| e.set_parameter(CParameter::ChainLog(17)))
                .map_err(|_| fault())?;
        }
        Ok(Self {
            source,
            encoder: Some(e),
            output: VecDeque::new(),
            delayed: None,
            pending: 0,
            first: if sse {
                FirstFlush::Event(SseDispatch::default())
            } else {
                FirstFlush::Body
            },
            ended: false,
            cache: cache.map(|(c, s)| (c, s, Vec::new())),
            _slot: slot,
        })
    }
    pub(crate) fn drained(&self) -> bool {
        self.ended && self.output.is_empty()
    }
    fn flush(&mut self) -> Result<(), PluginFault> {
        let e = self.encoder.as_mut().ok_or_else(fault)?;
        e.flush().map_err(|_| fault())?;
        self.output.extend(e.get_mut().drain(..));
        self.delayed = None;
        self.pending = 0;
        Ok(())
    }
    fn push(&mut self, data: Vec<u8>) -> Result<(), PluginFault> {
        if data.is_empty() {
            return Ok(());
        }
        if let Some((_, _, v)) = &mut self.cache {
            if data.len() > WINDOW - v.len() {
                self.cache = None
            } else {
                v.extend_from_slice(&data)
            }
        }
        let flush = match &mut self.first {
            FirstFlush::Body => true,
            FirstFlush::Event(event) => event.sees_event(&data),
            FirstFlush::Consumed => false,
        };
        let mut rest = data.as_slice();
        while !rest.is_empty() {
            let take = rest.len().min(BATCH_LIMIT_BYTES - self.pending);
            let e = self.encoder.as_mut().ok_or_else(fault)?;
            e.write_all(&rest[..take]).map_err(|_| fault())?;
            self.output.extend(e.get_mut().drain(..));
            self.pending += take;
            rest = &rest[take..];
            if self.pending == BATCH_LIMIT_BYTES {
                self.flush()?;
            }
        }
        if flush {
            if self.pending != 0 {
                self.flush()?;
            }
            self.first = FirstFlush::Consumed;
        } else if self.pending != 0 && self.delayed.is_none() {
            self.delayed = Some(Instant::now() + FLUSH_AFTER);
        }
        Ok(())
    }
    fn finish(&mut self) -> Result<(), PluginFault> {
        if let Some(e) = self.encoder.take() {
            self.output.extend(e.finish().map_err(|_| fault())?)
        }
        if let Some((c, s, v)) = self.cache.take() {
            c.save(s, Side::Download, v)
        }
        self.delayed = None;
        self.ended = true;
        Ok(())
    }
    async fn poll(&mut self) -> Result<Option<Vec<u8>>, PluginFault> {
        loop {
            if !self.output.is_empty() {
                let n = self.output.len().min(RPC_DATA_BYTES);
                let mut part = Vec::with_capacity(n + 1);
                part.push(0);
                part.extend(self.output.drain(..n));
                return Ok(Some(part));
            }
            if self.ended {
                return Ok(None);
            }
            let frame = if let Some(limit) = self.delayed {
                tokio::select! {biased; ()=tokio::time::sleep_until(limit)=>{self.flush()?;continue}, f=self.source.read()=>f?}
            } else {
                self.source.read().await?
            };
            match frame {
                Some(HttpFrame::Data(v)) => self.push(v)?,
                Some(HttpFrame::Trailers(_)) => {}
                None => self.finish()?,
            }
        }
    }
}
impl PullResponseStream for Download {
    fn next(&mut self) -> PullResponseFuture<'_> {
        Box::pin(async move {
            let r = self.poll().await;
            if r.is_err() {
                self.ended = true;
                self.encoder = None;
                self.cache = None;
            }
            r.transpose()
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Read;
    use tokio::sync::Semaphore;

    fn instance(sse: bool, dict: &[u8]) -> Download {
        let permit = Arc::new(Semaphore::new(1)).try_acquire_owned().unwrap();
        Download::new(HttpBody::empty(), dict, sse, None, permit).unwrap()
    }

    #[test]
    fn recognizes_complete_first_event_with_all_legal_line_endings() {
        for end in [
            b"\n\n".as_slice(),
            b"\r\r",
            b"\n\r",
            b"\r\n\r",
            b"\n\r\n",
            b"\r\r\n",
            b"\r\n\n",
            b"\r\n\r\n",
        ] {
            let raw = [b"data: first", end].concat();
            for split in 0..=raw.len() {
                let mut p = SseDispatch::default();
                assert!(
                    p.sees_event(&raw[..split]) || p.sees_event(&raw[split..]),
                    "missing event for {end:?} split at {split}"
                );
            }
        }
        for end in [b"\n".as_slice(), b"\r", b"\r\n"] {
            let mut p = SseDispatch::default();
            assert!(!p.sees_event(&[b"data: only a line", end].concat()));
        }
        let mut d = instance(true, &[]);
        d.push(b"data: first\r".to_vec()).unwrap();
        d.push(b"\n".to_vec()).unwrap();
        assert!(matches!(d.first, FirstFlush::Event(_)));
        d.push(b"\r".to_vec()).unwrap();
        assert!(matches!(d.first, FirstFlush::Consumed) && !d.output.is_empty());
    }

    #[test]
    fn comments_and_non_data_fields_never_consume_first_data_hint() {
        let mut d = instance(true, &[]);
        d.push(b": data: heartbeat\r\n\r\nid: 1\revent: ignored\nretry: 50\n\nData: ignored\n data: ignored\ndata-extra: ignored\n\n".to_vec()).unwrap();
        assert!(matches!(d.first, FirstFlush::Event(_)) && d.output.is_empty());
        d.flush().unwrap(); // timer may send comments before the first data event
        let heartbeat_size = d.output.len();
        d.push(b"da".to_vec()).unwrap();
        assert_eq!(d.output.len(), heartbeat_size);
        d.push(b"ta: first\n\n".to_vec()).unwrap();
        assert!(matches!(d.first, FirstFlush::Consumed));
        assert!(d.output.len() > heartbeat_size);
    }

    #[test]
    fn timer_before_data_event_preserves_immediate_event_flush() {
        let mut d = instance(true, &[]);
        d.push(b"data: part".to_vec()).unwrap();
        assert!(d.delayed.is_some());
        d.flush().unwrap(); // the same flush called by the real deadline
        let partial_size = d.output.len();
        d.push(b" two\r\n".to_vec()).unwrap();
        assert_eq!(d.output.len(), partial_size);
        d.push(b"\r".to_vec()).unwrap();
        assert!(matches!(d.first, FirstFlush::Consumed));
        assert!(d.output.len() > partial_size && d.delayed.is_none());
    }

    #[test]
    fn records_with_empty_data_still_dispatch_and_utf8_bom_is_detected_across_chunks() {
        for field in [b"data".as_slice(), b"data:", b"data: "] {
            let mut p = SseDispatch::default();
            for &b in b"\xef\xbb\xbf" {
                assert!(!p.sees_event(&[b]));
            }
            assert!(!p.sees_event(field));
            assert!(!p.sees_event(b"\r\n"));
            assert!(p.sees_event(b"\n"));
        }
        let mut malformed = SseDispatch::default();
        assert!(!malformed.sees_event(b"\xefdata: not the data field\n\n"));
        assert!(malformed.sees_event(b"data: next\n\n"));
    }

    #[test]
    fn ordinary_response_flushes_the_first_body_bytes_without_scanning_sse() {
        let mut d = instance(false, &[]);
        d.push(b"{".to_vec()).unwrap();
        assert!(matches!(d.first, FirstFlush::Consumed));
        assert!(!d.output.is_empty() && d.delayed.is_none());
    }

    #[test]
    fn repeated_size_flushes_do_not_consume_first_data_hint() {
        let mut d = instance(true, &[]);
        let mut data = b"data: ".to_vec();
        data.resize(2 * BATCH_LIMIT_BYTES + 11, b'a');
        d.push(data).unwrap();
        assert_eq!(d.pending, 11);
        assert!(d.delayed.is_some() && matches!(d.first, FirstFlush::Event(_)));
        let bytes_after_cap = d.output.len();
        assert!(bytes_after_cap > 0);
        d.push(b"\n\n".to_vec()).unwrap();
        assert!(d.output.len() > bytes_after_cap);
        assert!(d.delayed.is_none() && matches!(d.first, FirstFlush::Consumed));
    }

    #[tokio::test]
    async fn roundtrip_preserves_sse_and_one_complete_frame() {
        let body = b": comment\r\nevent: x\r\ndata:   foo\n\r\n\0suffix";
        for dictionary in [
            vec![],
            [b"\0".as_slice(), b"seed".repeat(50).as_slice()].concat(),
        ] {
            let mut d = instance(true, &dictionary);
            for chunk in body.chunks(7) {
                d.push(chunk.to_vec()).unwrap();
            }
            d.finish().unwrap();
            let mut wire = Vec::new();
            while let Some(raw) = d.poll().await.unwrap() {
                assert_eq!(raw[0], 0);
                wire.extend_from_slice(&raw[1..]);
            }
            assert_eq!(
                zstd::zstd_safe::find_frame_compressed_size(&wire),
                Ok(wire.len())
            );
            assert_ne!(wire[4] & 4, 0, "checksum flag must be present");
            let mut result = Vec::new();
            zstd::stream::read::Decoder::with_dictionary(&wire[..], &dictionary)
                .unwrap()
                .read_to_end(&mut result)
                .unwrap();
            assert_eq!(result, body);
        }
    }

    #[test]
    fn partial_source_has_no_completion_or_checksum_trailer() {
        let mut d = instance(true, &[]);
        d.push(b"event: response.created\ndata: {}\n\n".to_vec())
            .unwrap();
        let partial: Vec<_> = d.output.drain(..).collect();
        assert!(
            !partial.is_empty(),
            "positive prefix required for this test"
        );
        drop(d); // cancellation: never calls finish()
        assert!(zstd::zstd_safe::find_frame_compressed_size(&partial).is_err());
    }
}
