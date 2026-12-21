# Codex Relay Edge

**English** · [Traditional Chinese](README.zh.md)

Compress Codex traffic between your computer and your Codex Proxy RS server. Install the **RS plugin on the server** and the **Orca plugin on your computer**. If the server plugin is already enabled, skip to [Step 2](#2-install-the-orca-plugin-on-your-computer). For Codex in WSL or a terminal without Orca Desktop, use the [same-environment CLI](https://github.com/furedericca-lab/codex-relay-edge/blob/main/orca/README.md#headless-cli). The Orca 0.1.1 ZIPs below include the `run` command.

## Download

Choose the prebuilt packages from [Release Orca 0.1.1](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.1.1). The RS plugin is **0.2.0** and the Orca plugin is **0.1.1**. If RS 0.2.0 is already running, you only need the Orca ZIP.

| Install on | Platform | Package | Checksum |
| --- | --- | --- | --- |
| RS server | Linux x64 | [Download TAR.GZ](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz.sha256) |
| Orca / relay CLI | Windows x64 | [Download ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-windows-x64.zip) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-windows-x64.zip.sha256) |
| Orca / relay CLI | Linux x64 | [Download ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-x64.zip) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-x64.zip.sha256) |
| Orca / relay CLI | Linux ARM64 | [Download ZIP](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-arm64.zip) | [SHA-256](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.1.1/codex-relay-edge-orca-0.1.1-linux-arm64.zip.sha256) |

Choose the named files under **Assets**. GitHub’s **Source code** archives do not contain the installable plugins. On Linux, save the package and its checksum in the same folder and run `sha256sum -c codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz.sha256` for the RS package (use your ZIP’s `.sha256` filename for Orca). On Windows, use PowerShell’s `Get-FileHash .\codex-relay-edge-orca-0.1.1-windows-x64.zip -Algorithm SHA256` and compare the hash with the matching checksum file.

## Relay behavior

- The local relay compresses HTTP request and response bodies over the HTTPS link to RS. It can reuse unchanged conversation context across turns when both peers have the same cached prefix.
- The relay restores SSE bytes before passing them to Codex. An interrupted response does not produce a success event.
- The Orca panel shows active requests, streams and recent activity. The relay uses `/v1/compress`; ordinary RS routes stay unchanged.

## Measurements

In a loopback test of the relay service, compressed SSE response bodies were **89% smaller** for a mixed stream (text, code, tool calls and PNG), **97% smaller** for session text, and **25% smaller** for a PNG-heavy stream. These counts exclude network overhead.

In a separate simulated **200 ms RTT / 30% packet-loss** test with the same synthetic inputs:

| Metric | Direct HTTP/SSE | Relay service |
| --- | ---: | ---: |
| Upload per completed request | 89.2 KiB | 17.0 KiB |
| Download per completed request | 110.3 KiB | 23.2 KiB |
| Completed requests | 14/20 | 19/20 |
| Maximum SSE gap (p95) | 5.82 s | 11.20 s |

The network counts include headers, lost packets, retransmissions and failed attempts. These are historical measurements of the relay service.

## 1. Install the RS plugin on your server

Requires Codex Proxy RS **v3.68.0-rc.1 or later compatible stable releases**, on Linux x64 with **glibc 2.34+**. Verify compatibility before upgrading RS; do not override a warning.

1. In the RS web admin, open **Plugins** and choose the local upload option.
2. Upload the entire **`.tar.gz`** without extracting it. Confirm the preview says **Codex Relay Edge**.
3. Set **`relay-key`** to a private random value of 32–128 letters, digits, hyphens, or underscores. Save and enable the plugin. For an upgrade, switch versions on the **existing** plugin instance to retain its key and settings.
4. Keep the key for Step 2. The client endpoint is `https://YOUR-RS-HOST/v1/compress`. Your existing RS model credentials and normal model routes stay unchanged.

## 2. Install the Orca plugin on your computer

Requires **Orca Desktop v1.4.291+** and a native Codex CLI that supports standalone named profiles. On Linux, use a desktop session with its system keyring unlocked. This desktop panel starts Codex in native workspaces only. A WSL distribution runs its own Linux peer via the [headless CLI](https://github.com/furedericca-lab/codex-relay-edge/blob/main/orca/README.md#headless-cli); it does not connect through Windows Orca. macOS is outside the project’s platform targets.

1. Extract the ZIP for your OS and keep the extracted **`codex-relay-edge`** folder somewhere permanent. In Orca, go to **Settings → Plugins → Development folders…**, add that folder (the one containing `orca-plugin.json`), then enable the plugin.
2. Open **Codex Relay Edge** in the right sidebar. Enter the RS HTTPS endpoint and the matching **pair key**. Before installing, expand **Optional Codex profile** if you need to use a custom model-key environment variable **name** or an existing custom `CODEX_HOME` (use its absolute path).
3. Keep your **model API key** in Codex’s launch environment (`OPENAI_API_KEY` by default). Do not paste it into the panel. The panel control names in this guide are translated into English. Press **Install and connect**, then **Test peer**.
4. Choose a native local workspace and click **Open Codex through the relay**, or launch it in a native terminal:

   ```sh
   codex --profile codex-relay
   ```

5. Send a short test message. Check that text streams back and the panel’s **Recent activity** shows a new request and completion. A successful **Test peer** confirms pairing only. Your normal Codex launch still uses its existing settings.

**Start and stop:** Use **Stop** to stop the relay and **Start** to start it again. After a reboot, start it from Orca. This preview is designed to keep the relay running when Orca exits; verify it on your desktop with a fresh `codex --profile codex-relay` request after fully quitting Orca. If port `8792` is occupied, resolve the conflict before sending requests through the profile.

**Uninstall:** In Orca, click **Stop and remove local settings** twice to confirm, then remove the development folder from **Settings → Plugins**. To remove the server side, disable it in the RS admin.

## WSL and headless terminals

Download the matching 0.1.1 ZIP above. For WSL, use the Linux ZIP for your distribution’s architecture, not the Windows ZIP. Extract it in the same environment where Codex runs, enter `codex-relay-edge/bin`, and run `./codex-relay-peer run --remote https://YOUR-RS-HOST`. If extraction removed executable permission, run `chmod u+x codex-relay-peer` first. Enter the pairing key at the hidden prompt. When it prints **Ready**, open a second terminal in the same OS or WSL distribution and run `codex --profile codex-relay` with your usual model API key. Ctrl+C in the first terminal stops the relay. The [CLI guide](https://github.com/furedericca-lab/codex-relay-edge/blob/main/orca/README.md#headless-cli) covers PowerShell, noninteractive startup and removal.

## Build from source (optional)

**RS:** On Linux x64, install Rust 1.99.1, a C compiler, Git, Python 3 and binutils. The packaging script runs the Rust tests and checks the resulting archive’s glibc compatibility.

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

**Orca:** With Go 1.25+ and Python 3, select `windows-x64`, `linux-x64`, or `linux-arm64`:

```sh
python3 orca/package.py --target linux-x64
```

Packages and checksums are written to `dist/`. To publish, maintainers can run [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml) manually on `main`, using a numeric tag for the RS version (`0.2` for RS `0.2.0`) or an `orca-` tag for the Orca version (for example, `orca-0.1.1`). Both builds must pass before publication. Releases are stable by default; select **Pre-release** only when needed. Uncheck **Publish to GitHub Releases** for a build-only run.
