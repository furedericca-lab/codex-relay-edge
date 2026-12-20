---
description: Resolve the remaining weak-network regressions in Codex Relay Edge.
status: open
mode: single
---

# Relay weak-network follow-up

## Context and outcome

This is an open, deferred follow-up to the [RS transition](../rs-368.md). The maintainer approved sharing the verified package on the work branch now; the weak-network no-regression gate has not passed. This record authorizes neither a main merge nor deployment.

The archived 0.1.0 runs on RS 3.67.0. The new 0.2.0 targets RS 3.68.0-rc.1 using native path registration for `/v1/compress` and its descendants, the existing instance identity and saved pair key, and corrected first-data SSE framing. The released candidate uses a fixed **64 ms / 96 KiB (98,304 bytes)** batch policy and a **4,095-byte** RPC data slice. The actual web preview, upload, enablement, restart, and in-place upgrade passed without a compatibility override or re-entering the key. Ten synthetic fixture replays restored exact bytes; independent tests emitted no successful SSE termination after a zstd or HTTP transport cut.

## Findings: packaged old versus new

Each profile offered **20** requests to each actual package, with identical synthetic inputs and seeds and at most one retry. Arrows show old → new. Byte counts include traffic from failed offers and retries, divided by completed offers. Timing p95s are nearest-rank over completed offers; first text includes any retry delay, whereas the maximum SSE gap comes from the successful stream.

| Profile | First-attempt / completed | Upload / download bytes per completion | First text / max SSE gap p95 (ms) | TCP retransmissions |
| --- | --- | --- | --- | --- |
| Clean | 20/20 → 20/20 | 1,866/3,834 → 1,877/3,846 | 117/107 → 157/105 | 0 → 0 |
| A | 14/19 → 13/19 | 2,799/7,741 → 2,936/7,919 | 18,683/2,669 → 17,061/2,686 | 160 → 174 |
| B | 17/19 → 17/19 | 2,089/5,217 → 2,122/5,336 | 21,443/5,999 → 19,117/8,631 | 66 → 73 |

A used 200 ms RTT, ±50 ms jitter, and 30% loss. B used 300 ms RTT, ±200 ms one-way jitter, 12.5% loss with 60% correlation, and 5% conditional reorder. These were isolated simulated TCP runs, not tests on a mobile network or production traffic. Changing the supported RS host from 3.67.0 to 3.68.0-rc.1 confounds old/new plugin attribution.

In B, both packages completed the same 19 seeds, so nearest-rank p95 is the maximum. Seed 16 alone raised the new tail: its retry gap was 247 → 8,631 ms. Removing that paired seed changes the p95 comparison to 5,999 → 6,008 ms, and the paired median gap change is +2.9 ms. An independent order-reversed check of five selected B seeds (7, 10, 13, 16, 18), twice per package, did not reproduce the 8.631 s result: seed 16 was 409/321 ms old and 325/185 ms new. The check still moved completed offers **9/10 → 8/10**, with first attempts 6/10 → 6/10 and retransmissions 68 → 67. It is a targeted diagnostic, not a new overall baseline. The evidence does not isolate a program defect to one timer or code path.

## Goals, boundaries and next verification

- Keep exact SSE, no success on truncation, and ordinary RS APIs and administration outside the relay worker's path. This follow-up does not change the published package, parameters, authentication, or wire format.
- Future implementation targets, if a cause is confirmed: `src/stream.rs` and transport checks under `qa/`. Keep the next change bounded; do not use a blind timer sweep.
- Compare the currently released package with any proposed revision **on the same supported RS host** to control for host changes. Retain the supported 3.67.0/0.1.0 reference as a separate interoperability comparison. Replay the same synthetic inputs under clean/A/B; repeat in reversed order. Record loaded ELF hashes, all-offered bytes, retries and completion counts, shared-success p95s and medians, and retransmission timestamps aligned with SSE events. Do not log keys or request content.
- Close only after the [web and compatibility gate](../../.wiki/rs-upgrades.md) and wire-truncation checks pass, and repeated results meet no regression on per-profile wire, completion, and latency measures. Do not pool away a profile regression. Escalate if a protocol change, compatibility override, production rollout, or relaxation of the acceptance gate is needed.
- Open question: where do B losses and retries place the long gaps? A seed does not pin which packets are dropped when packetization or scheduling changes. If a later experiment fails, retain the fixed candidate and its matching host; do not force an older package onto an unsupported host.

## Evidence and build provenance

`codex-relay-edge-0.2.0-rs368-b5d321e60-linux-amd64.tar.gz` was verified from a clean build at source commit `b5d321e60ad7b44b85d5bdf9037a7419400959cc` (tree `d779647792fe62350d44e2527d3b7b451222b496`).

- Archive SHA-256: `30b9226630f5e54b5cdb746cc47a6174a9258d0d5277feef8f6da5f747f105ef`.
- ELF SHA-256: `3f7ca07b42e921fc9a6462834ffe7d7f1dd33f76b13b4b1e71ee96656705b3b4`.
- Linux x86_64 GNU, glibc 2.34 minimum, package protocol 7. This follow-up record changes documentation only and does not require rebuilding that verified archive.
