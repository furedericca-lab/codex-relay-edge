# Codex Relay Edge

**English** · [Traditional Chinese](README.zh.md)

**RS 0.2.0 · Orca 0.2.0**

Codex Relay Edge compresses Codex requests and streamed responses between your computer and Codex Proxy RS. Switch compression on or off in Orca without interrupting a reply. If the RS plugin is already enabled, [start with the client](#2-install-the-orca-plugin-on-your-computer).

## Packages

[Build the packages from source](#build-from-source) or look for the exact filenames below in [Releases](https://github.com/furedericca-lab/codex-relay-edge/releases). The Orca ZIP contains the desktop panel and the [headless CLI](#wsl-and-headless-terminals). For WSL, use the Linux ZIP for your distribution.

| Install on | Platform | Package |
| --- | --- | --- |
| RS server | Linux x64 | `codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz` |
| Orca / CLI | Windows x64 | `codex-relay-edge-orca-0.2.0-windows-x64.zip` |
| Orca / CLI | Linux x64 | `codex-relay-edge-orca-0.2.0-linux-x64.zip` |
| Orca / CLI | Linux ARM64 | `codex-relay-edge-orca-0.2.0-linux-arm64.zip` |

Verify the package against its `.sha256` file. For the Linux x64 client, run `sha256sum -c codex-relay-edge-orca-0.2.0-linux-x64.zip.sha256` in the download folder. On Windows, compare the output of `Get-FileHash .\codex-relay-edge-orca-0.2.0-windows-x64.zip -Algorithm SHA256` with the checksum.

## 1. Install the RS plugin on your server

Requirements: Codex Proxy RS **v3.68.0-rc.1+**, Linux x64 and **glibc 2.34+**.

1. In the RS web admin, open **Plugins** and choose the local upload option.
2. Upload the entire **`.tar.gz`** without extracting it. Confirm the preview says **Codex Relay Edge**.
3. Set **`relay-key`** to a private random value of 32–128 letters, digits, hyphens, or underscores. Save and enable the plugin.
4. Keep the key for Step 2. The client endpoint is `https://YOUR-RS-HOST/v1/compress`. Your existing RS model credentials and normal model routes stay unchanged.

## 2. Install the Orca plugin on your computer

Run Orca Desktop **v1.4.291+** and a Codex CLI with named profiles in the same environment. For WSL, run Linux Orca and Codex in the same distribution.

1. Extract the [Orca ZIP](#packages) for your platform to a permanent location. In **Settings → Plugins → Development folders…**, add the folder containing `orca-plugin.json`, review the permissions and enable the plugin.
2. In the right sidebar, open **Codex Relay Edge → 連線設定**. Enter the RS endpoint and the **pairing key** from Step 1. If you use a custom `CODEX_HOME` or model key variable, set it under **Codex 選用設定檔** first. Press **儲存並啟動** (save and start). Keep the **model API key** in Codex, not in this form.
3. Run `codex --profile codex-relay` with the model key in `OPENAI_API_KEY` or your selected variable. Send a short message and check for **完成** in **最近活動**. **測試對端** only verifies pairing.

## 3. Use the gateway by default (optional)

**Profile only:** Keep using `codex --profile codex-relay` and skip this step.

**Normal Orca / Codex launch:** Follow the steps below. Neither installation nor the compression switch edits your default provider.

1. Verify a completed request in Step 2. [Set up automatic startup on Linux / WSL or Windows](orca/README.md#1-start-the-installed-gateway-with-your-user-session), or press **啟動程序** before using Codex after login.
2. Back up `~/.codex/config.toml` (or `$CODEX_HOME/config.toml`). Find the top-level `model_provider`. For example, if it is `"OpenAI"`, edit the existing `[model_providers.OpenAI]` table. Only proceed if it uses the same RS host and Responses API. Update or add these fields without duplicating keys or changing authentication:

   ```toml
   base_url = "http://127.0.0.1:8792/v1/compress"
   supports_websockets = false
   ```

   This is the **Codex local URL**, not the panel’s **RS endpoint**. If there is no matching provider, use the dedicated profile.
3. Launch normally. For older conversations, wait for the reply to finish and reopen once or use `codex resume`. Send a message in each mode in the same conversation. Verify that **壓縮** and **普通** each increment under **運行負載**.

**Undo:** Restore the original provider settings and reopen conversations before stopping the gateway. To disable compression only, use **壓縮關閉**. Stopping the gateway disconnects clients still using the local URL.

### Switch compression

Read the current mode under **全局壓縮**. The button shows the **next action**. The green **運行中** and red **已停止** badges refer to the local process. Both modes keep the local gateway running at `http://127.0.0.1:8792/v1/compress`.

| Button | What the next request uses |
| --- | --- |
| **壓縮開啟** (enable) | Compressed HTTPS to RS `/v1/compress/…`. |
| **壓縮關閉** (disable) | Ordinary HTTPS to the same RS host at `/v1/…`, without the pairing key. |

The switch affects **every conversation already using this gateway**. It does not interrupt a reply in progress. Installing the plugin alone does not change your default provider. To use your usual Codex launch, [configure startup and the default provider](orca/README.md#default-routing-and-startup). Resume previously direct conversations once after that change.

The gateway remembers the last mode. After a reboot, press **啟動程序** unless you configured automatic startup. Use **壓縮關閉** to turn off compression; pressing **停止程序** twice stops the gateway and interrupts connected clients.

### Change the RS endpoint or pairing key

While running, open **連線設定**, edit **RS 對端網址** (leave unchanged for key rotation), re-enter **配對金鑰** and press **應用並儲存**. Use only a trusted HTTPS host: future requests in both modes send model credentials and conversation content there. Failed verification keeps the old connection. Successful changes apply to the next request and survive restart. The panel never displays the saved key.

| Environment | Private plaintext file |
| --- | --- |
| Linux / WSL | `~/.orca/codex-relay-edge/config.json` |
| Windows | `%USERPROFILE%\.orca\codex-relay-edge\config.json` |

The file contains only the RS endpoint and pairing key (`endpoint` and `key`). Keep it private and outside your project. See the [Orca guide](orca/README.md) for startup, recovery and removal.

## WSL and headless terminals

Without Orca Desktop, extract the ZIP where Codex runs. For WSL, use the Linux ZIP for your distribution. From `codex-relay-edge/bin`, run:

```sh
./codex-relay-peer run --remote https://YOUR-RS-HOST
```

Enter the pairing key at the hidden prompt. After **Ready**, run `codex --profile codex-relay` in a second terminal in the same environment. Ctrl+C stops the foreground process. This command does not save the key or respond to the Orca buttons. Do not run it alongside the gateway on the same port. See the [CLI guide](orca/README.md#headless-cli) for PowerShell and noninteractive startup.

## Build from source

**Orca:** From the repository root, with Go 1.25+ and Python 3, select `windows-x64`, `linux-x64`, or `linux-arm64`:

```sh
python3 orca/package.py --target linux-x64
```

For Linux x64, extract `dist/codex-relay-edge-orca-0.2.0-linux-x64.zip` for [Step 2](#2-install-the-orca-plugin-on-your-computer).

**RS:** On Linux x64, install Rust 1.99.1, a C compiler, Git, Python 3 and binutils. The packaging script runs the Rust tests and verifies the archive.

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

Packages and checksums are written to `dist/`. To publish, maintainers can run [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml) manually on `main`, using a numeric tag for the RS version (`0.2` for RS `0.2.0`) or an `orca-` tag for the Orca version (for example, `orca-0.2.0`). Both builds must pass before publication. Releases are stable by default; select **Pre-release** only when needed. Uncheck **Publish to GitHub Releases** for a build-only run.

## Relay behavior

- With compression enabled, the local relay compresses HTTP request and response bodies over the HTTPS link to RS. It can reuse unchanged conversation context across turns when both peers have the same cached prefix.
- The relay restores SSE bytes before passing them to Codex. An interrupted response does not produce a success event.
- The panel shows request counts, recent activity and cumulative body savings across both modes. Savings exclude HTTP headers, TLS and other network overhead.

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
