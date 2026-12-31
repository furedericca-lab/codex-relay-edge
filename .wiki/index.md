# Codex Relay Edge Wiki

Use this page to find where the relay runs and which guide to use when changing it. For installation and day-to-day operation, see the [user guide](../README.md) or its [Traditional Chinese edition](../README.zh.md).

## Architecture and interfaces

| Component | Responsibility | Symbols and entry points |
| --- | --- | --- |
| RS plugin | Runs inside the Codex Proxy RS plugin system and handles incoming relay calls. | [Plugin manifest](../plugin.json); `src/main.rs::start`, `src/relay.rs::handle` |
| Orca peer | Runs the local gateway used by Codex. The same peer executable also provides a foreground CLI for headless sessions. | `orca/peer/main.go::main`, `orca/peer/cli.go::runCLI`; [headless CLI guide](../orca/README.md#headless-cli) |
| Orca desktop plugin | Connects the controls in the desktop panel to the peer. | [Plugin manifest](../orca/plugin/orca-plugin.json); `orca/plugin/worker.mjs::activate`, `orca/plugin/worker.mjs::bridge` |

Switching compression on or off does not interrupt a reply already in flight. The relay restores the event stream before returning it to Codex; an interrupted response must not be reported as a success. See [relay behavior](../README.md#relay-behavior).

## Build, verification and recovery

- [Build from source](../README.md#build-from-source) covers the separate RS and Orca packages. A source checkout is not an installed or published release.
- [Orca build and verification](../orca/README.md#build-and-verification) distinguishes unit tests, packaged peer checks and real desktop checks. Use disposable test settings; do not stop an active gateway to free a test port.
- For startup or removal, use the [default routing](../orca/README.md#default-routing-and-startup) and [recovery](../orca/README.md#recovery-and-removal) guides.

## How to verify RS compatibility

The engine range alone does not guarantee compatibility. Check the host’s [supported contracts](https://github.com/zyycn/codex-proxy-rs/blob/e110812fe1b6726459ce709ec11e7cb4f59c9643/backend/crates/gateway-plugin/runtime/plugin-host-compatibility.json) and the package produced by its CLI.

| Stock host | RS plugin | Manifest | RPC | HTTP middleware | Management |
| --- | --- | --- | --- | --- | --- |
| v3.70.0 | 0.2.9 | 2 | 9 | 7 | 2 |
| v3.68.0-rc.1 (upgrade fixture only) | published 0.2.8 | 2 | 7 | 6 | 2 |

Rebuild with the matching SDK and `cpr-plugin`; editing the manifest cannot change the executable’s handshake. The SDK handles RPC 9 handshake data, separate call context, Base64 header values and stream fragments. Keep the SDK tag and lockfile, [package script](../scripts/package.sh), [archive checks](../scripts/check_package.py), [CI checkout](../.github/workflows/release.yml) and [test host](../tests/rs_sdk_fixture.py) aligned. RS stores one artifact per plugin ID, version and platform. Use a new version for changed bytes, not a repack of a published version.

1. Follow [Build from source](../README.md#build-from-source). The script runs `cargo test --locked`, builds the release binary and checks the packaged manifest, ELF and checksum. This does not prove startup.
2. In a disposable Linux x64 environment use an unprivileged account, loopback only and free ports 18180, 8792 and 9443. Use Go 1.25+, Python 3.11+ and OpenSSL. Under a writable `RELAY_STOCK_RUNTIME`, extract the [v3.70.0 Linux amd64 release](https://github.com/zyycn/codex-proxy-rs/releases/tag/v3.70.0) as `codex-proxy-rs/codex-proxy-rs` and unpack PostgreSQL 17, Redis 8 and dependencies under `usr/` (Debian layout). Use the published [0.2.0 Linux x64 Orca ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.2.0) as the unchanged legacy client.
3. Run from the project root, using absolute paths. For the second command also extract the [v3.68.0-rc.1](https://github.com/zyycn/codex-proxy-rs/releases/tag/v3.68.0-rc.1) Linux amd64 executable to `$RELAY_STOCK_RUNTIME/previous/codex-proxy-rs` and supply the published [0.2.8 RS archive](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.2.8).

```sh
export RS_SRC=/tmp/rs-release RELAY_STOCK_RUNTIME=/path/to/lab RELAY_ORCA_OLD_ZIP=/path/to/old-client.zip
./scripts/verify-inner.sh stock
RELAY_SETUP_CHECK=1 RELAY_TEST_OLD_PACKAGE=/path/to/old-server.tar.gz ./scripts/verify-inner.sh stock
```

[Stock checks](../tests/stock_matrix.py) use disposable credentials and a synthetic upstream. Require a running instance without a warning or load error, direct/relayed SSE parity including a truncated response, rejected invalid credentials and policy changes without fallback. The upgrade run keeps the same database, reproduces the old plugin load error on v3.70.0 and switches the existing instance without replacing its relay secret or bindings.
