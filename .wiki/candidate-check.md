# v0.2.0 RC compatibility check

Local, offline Linux x86_64 builds and host comparisons. A is the previously distributed 0.1.0 artifact on its supported RS 3.67.0. B is the new 0.2.0 artifact on RS 3.68.0-rc.1. Both used fresh databases, restricted filesystems, a loopback-only network, disposable keys, and one local model fixture service; no production traffic or accounts. A and B include a host version change.

Both artifacts were previewed, uploaded through RS management and enabled without a compatibility override. B advertised both path patterns and started with the original credential field. Missing model or relay credentials received HTTP 401; authenticated model listings matched. Aborted SSE did not produce a successful completion. With B's worker explicitly stopped in place, native models and admin still returned 200 and the adjacent unmatched path returned 404. Disabling B also left models/admin available.

## Same-source response checks

The decoded output exactly matched the direct host output in each replay; the output hashes matched A versus B. These are compressed **HTTP body bytes**, not TCP bytes or speed measurements. Event grouping can change observed compression by run.

| Replay | A bytes | B bytes |
|---|---:|---:|
| Short Codex-style session | 2,060 | 1,626 |
| Long text | 2,456 | 2,022 |
| Tool calls | 1,257 | 909 |
| Source events | 13,069 | 12,734 |
| PNG-heavy events | 43,693 | 43,658 |

The inherited mixed corpus included an intermediate completion marker. Both real hosts stopped at it. Replaying a protocol-valid full version with the single completion moved to the end produced 592,920 plain bytes and 60,942 compressed bytes on B (534,918 to 17,232 without the image). These numbers must not be compared to the prematurely terminated mixed corpus.

Eight local Rust tests passed, covering path/version gates, scope partitioning, exact frame limits, cross-chunk first-event handling, checksum, byte restoration and early disconnection. Source-only validation is distinct from RS installation. Quantified weak-network A/B and an independently reviewed release are separate gates; neither is claimed by this candidate note.

## Corrective work branch

The repaired candidate fixes dispatchable first-data detection without rewriting SSE, including heartbeat-only blocks, fragmented records, CR/LF and a timeout before a full data record. It uses a fixed 64 ms / 96 KiB flush policy and the existing 4,095-byte RPC data slice. The real RS RC web route is used by the [compatibility gate](rs-upgrades.md), including preview, upload and enablement without an override.

The same-RS 48/64 ms controlled experiment showed lower packet counts at 64 ms but mixed results under induced loss; this choice is not a performance pass. The approved old package must run on RS 3.67.0, so a comparison to the repaired RC includes a host-version change. Publish no claim of weak-network non-regression until the release comparison is verified.
