//! Generate a single checksummed wire frame. Finish only after a clean host EOF.
use crate::cache::{Cache, Side, Sum, WINDOW};
use gateway_plugin_sdk::{
    ErrorCode, PluginFault,
    client::{HttpBody, HttpFrame, PullResponseFuture, PullResponseStream},
};
use std::{collections::VecDeque, io::Write, sync::Arc, time::Duration};
use tokio::{sync::OwnedSemaphorePermit, time::Instant};
use zstd::stream::write::Encoder;

pub fn fault() -> PluginFault {
    PluginFault::new(ErrorCode::Upstream, "relay transport was interrupted")
}
pub struct Download {
    source: HttpBody,
    encoder: Option<Encoder<'static, Vec<u8>>>,
    output: VecDeque<u8>,
    delayed: Option<Instant>,
    first: bool,
    sse: bool,
    first_tail: [u8; 3],
    first_tail_len: usize,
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
            first: true,
            sse,
            first_tail: [0; 3],
            first_tail_len: 0,
            ended: false,
            cache: cache.map(|(c, s)| (c, s, Vec::new())),
            _slot: slot,
        })
    }
    fn boundary(&mut self, data: &[u8]) -> bool {
        if !self.sse {
            return true;
        }
        let mut found = false;
        for &x in data {
            let tail = &self.first_tail[..self.first_tail_len];
            if (x == b'\n' && tail.ends_with(b"\n"))
                || (x == b'\r' && tail.ends_with(b"\r"))
                || (x == b'\n' && tail.ends_with(b"\r\n\r"))
            {
                found = true;
                break;
            }
            if self.first_tail_len < 3 {
                self.first_tail[self.first_tail_len] = x;
                self.first_tail_len += 1
            } else {
                self.first_tail.rotate_left(1);
                self.first_tail[2] = x
            }
        }
        found
    }
    fn flush(&mut self) -> Result<(), PluginFault> {
        let e = self.encoder.as_mut().ok_or_else(fault)?;
        e.flush().map_err(|_| fault())?;
        self.output.extend(e.get_mut().drain(..));
        self.delayed = None;
        self.first = false;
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
        let flush = self.first && self.boundary(&data);
        let e = self.encoder.as_mut().ok_or_else(fault)?;
        e.write_all(&data).map_err(|_| fault())?;
        self.output.extend(e.get_mut().drain(..));
        if flush {
            self.flush()?
        } else if self.delayed.is_none() {
            self.delayed = Some(Instant::now() + Duration::from_millis(48));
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
                let n = self.output.len().min(4095);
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
    fn split_crlf_is_one_first_event() {
        let mut d = instance(true, &[]);
        d.push(b"data: first\r".to_vec()).unwrap();
        assert!(d.first);
        d.push(b"\n\r".to_vec()).unwrap();
        assert!(d.first);
        d.push(b"\n".to_vec()).unwrap();
        assert!(!d.first && !d.output.is_empty());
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
        drop(d); // cancellation: never calls finish()
        assert!(zstd::zstd_safe::find_frame_compressed_size(&partial).is_err());
    }
}
