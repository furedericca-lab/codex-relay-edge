# Codex Relay Edge

An HTTP compression plugin for [Codex Proxy RS](https://github.com/zyycn/codex-proxy-rs). A paired local relay speaks **zstd-r1** on `/v1/compress` and its descendants. Ordinary model APIs and the management UI stay on the normal RS path.

## Install or update

Requirements: **Linux x86_64 (GNU), glibc 2.34 or newer**, and **Codex Proxy RS v3.68.0-rc.1 or newer**. Installation was verified on [v3.68.0-rc.1](https://github.com/zyycn/codex-proxy-rs/releases/tag/v3.68.0-rc.1). Check each later RS version in a test instance before upgrading; do not override a compatibility warning.

1. Download the `.tar.gz` and its matching `.sha256` from [Releases](https://github.com/furedericca-lab/codex-relay-edge/releases). In the download directory, run `sha256sum -c codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz.sha256` for version 0.2.0.
2. In the RS management page, open **Plugins** and upload the entire `.tar.gz`. Check that the preview says **Codex Relay Edge**.
3. For an update, select the new archive on the existing plugin instance. Its internal ID stays `decision-service.relay-edge`, so the saved key can stay in place. For a new instance, configure the same `relay-key` on both ends (32–128 letters, digits, hyphens, or underscores), then save and enable.
4. Point the paired relay to `https://YOUR-RS-HOST/v1/compress`. Keep the normal model credentials separate from the pair key.

RS runs this archive as a **trusted process**. Install it only from a source you trust. The plugin accepts model paths under the existing RS gateway, not arbitrary upstream URLs. It preserves response and SSE body bytes and adds no success event after a stream error. To roll back, check the previous artifact's supported RS version before switching the instance or host.

## Build

Use Rust **1.99.1**, a C compiler, Git, Python 3 and binutils on Linux x86_64. The SDK and official packager are pinned to the same RS commit. The package script runs the Rust tests and fails if the archive requires glibc newer than 2.34.

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

The uploadable archive and checksum are written to `dist/`.

## Publish a release

Open **Actions → Release RS and Orca → Run workflow**, select `main`, and enter a tag matching the RS plugin version (`0.2` for RS `0.2.0`). The Orca version comes from its own manifest. Uncheck **Publish to GitHub Releases** for a build-only run; artifacts then remain in the Actions run.

The two build jobs run in parallel. The workflow publishes one [GitHub pre-release](https://github.com/furedericca-lab/codex-relay-edge/releases) only after both jobs and the final checksum gate pass. It includes the RS Linux x64 archive and the Orca ZIPs for Windows x64, Linux x64 and Linux arm64, each with a SHA-256 file. Pushes and merges never trigger publishing. Native desktop lifecycle tests are separate from CI.

## Orca desktop client

The optional [Orca local relay](orca/README.md) provides the paired desktop side on Windows and Linux. It installs separately from the RS server archive; Codex uses an opt-in local provider.
