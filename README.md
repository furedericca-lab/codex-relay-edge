# Codex Relay Edge

**English** · [Traditional Chinese](README.zh.md)

**Source: RS 0.2.9 · Orca 0.2.9**

Codex Relay Edge compresses Codex requests and streamed responses between your computer and Codex Proxy RS. Switch compression on or off in Orca without interrupting a reply. If the RS plugin is already enabled, [start with the client](#2-install-the-orca-plugin-on-your-computer).

## Packages

Find published builds on [GitHub Releases](https://github.com/furedericca-lab/codex-relay-edge/releases). The 0.2.9 package links below become available when the release is published. The Orca ZIP includes the desktop panel and the [headless CLI](#wsl-and-headless-terminals). In WSL, use the Linux ZIP for your distribution's architecture.

| Install on | Platform | Package |
| --- | --- | --- |
| RS server | Linux x64 | [codex-relay-edge-0.2.9-x86_64-unknown-linux-gnu.tar.gz](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.9/codex-relay-edge-0.2.9-x86_64-unknown-linux-gnu.tar.gz) |
| Orca / CLI | Windows x64 | [codex-relay-edge-orca-0.2.9-windows-x64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.9/codex-relay-edge-orca-0.2.9-windows-x64.zip) |
| Orca / CLI | Linux x64 | [codex-relay-edge-orca-0.2.9-linux-x64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.9/codex-relay-edge-orca-0.2.9-linux-x64.zip) |
| Orca / CLI | Linux ARM64 | [codex-relay-edge-orca-0.2.9-linux-arm64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.9/codex-relay-edge-orca-0.2.9-linux-arm64.zip) |

Download the matching `.sha256` from the same release. For the published Linux x64 client, run `sha256sum -c codex-relay-edge-orca-0.2.9-linux-x64.zip.sha256`. On Windows, run `Get-FileHash .\codex-relay-edge-orca-0.2.9-windows-x64.zip -Algorithm SHA256` and compare the digest. For a source build, use its generated checksum.

## 1. Install the RS plugin on your server

Use the Linux x64 RS archive from [Packages](#packages).

Requirements: Codex Proxy RS **v3.70.0** or a later host supporting RPC 9, middleware 7 and management 2; Linux x64 and **glibc 2.34+**.

**Upgrading an existing instance?** RS v3.70.0 cannot load the published 0.2.8 server package. Plan a pause in relay traffic. Keep the RS database and private state directory, upload the new RS package and switch the existing instance to it. Check that it is running without a compatibility warning before resuming. Do not recreate the instance or replace its keys. The RPC change does not require a new Orca client.

1. In the RS web admin, open **Plugins** and choose the local upload option.
2. Upload the entire **`.tar.gz`** without extracting it. Confirm the preview says **Codex Relay Edge**.
3. Set **`relay-key`** to a private random value of 32–128 letters, digits, hyphens, or underscores. Save and enable the plugin.
4. Keep the key for Step 2. The client endpoint is `https://YOUR-RS-HOST/v1/compress`. Your existing RS model credentials and normal model routes stay unchanged.

### Optional: protect traffic inside HTTPS

**Off is the default.** Leave it off to keep using the existing RS URL, relay key, compression and HTTPS. Existing clients do not need to change their settings.

**RS container storage.** New installations in the stock RS container store pairing and replay state in `/app/.runtime/data/codex-relay-edge` on the persistent data volume. Keep the volume across upgrades. Do not change permissions on `/app`. An explicit `inner-state-dir`, `XDG_STATE_HOME`, or an existing account state directory takes precedence, in that order. The plugin never copies or migrates identities.

**Trusted first pairing.** Use a unique, high-entropy `relay-key` known only to trusted participants. Ordinary relay traffic exposes it to the HTTPS terminator. If the path was not trusted, rotate the key before enabling this option and keep ordinary traffic stopped.

1. Pause model traffic and upgrade the server and clients. In **Plugins → Codex Relay Edge → Settings**, choose **Standard** or **Forward Secrecy** and enable **Trust relay-key for first pairing**. Save together. RS creates a separate random pairing identity in its private state directory or reuses the existing one. Back up that directory securely.
2. In Orca, choose **Pair and Enable Encryption**. Leave the key blank to use the saved relay key at the same endpoint (no legacy origin pin). A newly entered relay key takes priority. For a new or changed endpoint, enter its own relay key. Once paired, the panel shows **Paired · Standard Encryption** or **Paired · Forward Secrecy** instead of the button.
3. Verify the protected tier with a short request. Turn off **Trust relay-key for first pairing** after onboarding. While enabled, *every* holder of the relay key can enroll. Disabling it or rotating the relay key does not revoke enrolled devices.

The same HTTPS endpoint carries two bounded Noise NNpsk0 exchanges. The first uses HMAC-SHA256 keyed by the relay key over the bootstrap label `codex-relay-edge/bootstrap/1` as its PSK and that label as its prologue. It returns the separate pairing credential only inside the encrypted reply. The second authenticates the active tier using that credential. No bootstrap credential goes in an HTTP header. The gateway probes the protected route before saving the connection to the system vault.

Manual pairing remains available for 0.2.5 clients or untrusted past paths. Leave the trust option off and run `./bin/relay-edge --provision-pairing-key INSTANCE_ID [PRIVATE_STATE_DIR]` in a trusted terminal under the RS service account. Enter the resulting `cre3.` value only in the trusted client. Existing manual installations do not opt into relay-key enrollment on upgrade. Keep a matching backup before changing tiers or rolling back.

| RS policy | Behavior |
| --- | --- |
| Off | Original zstd-r1 over HTTPS, with no inner encryption. |
| Standard | ChaCha20-Poly1305. After pairing, the first encrypted request needs no extra handshake round trip. |
| Forward Secrecy | Noise with fresh session keys. A new session takes one extra round trip; subsequent requests can reuse that session. |

A request already sent cannot be recalled by changing the server policy. When switching a live deployment to encryption, verify the protected status before resuming sensitive requests. Ordinary requests made outside this gateway are outside the plugin's scope.

## 2. Install the Orca plugin on your computer

Run Orca Desktop **v1.4.291+** and a Codex CLI with named profiles in the same environment. For WSL, run Linux Orca and Codex in the same distribution. The panel uses Traditional Chinese; this guide gives the controls in English.

1. Download the [Orca ZIP for your platform](#packages) and extract it to a permanent location. In **Settings → Plugins → Development folders…**, add the folder containing `orca-plugin.json`, review the permissions and enable the plugin.
2. In **Codex Relay Edge → Connection Settings**, enter the RS endpoint. If needed, set a custom `CODEX_HOME` or model key variable under **Codex Profile**. Keep the model API key in Codex.
3. For encryption, follow [trusted pairing](#optional-protect-traffic-inside-https). For **Off**, enter the existing `relay-key` and press **Save and Start**. For a manual `cre3.` credential, save it first, then choose **Pair and Enable Encryption** if prompted.
4. Run `codex --profile codex-relay` with the model key in `OPENAI_API_KEY` or your selected variable. Send a short message and check for **Completed** in **Recent Activity**. **Test Endpoint** only verifies pairing.

## 3. Use the gateway by default (optional)

**Profile only:** Keep using `codex --profile codex-relay` and skip this step.

**Normal Orca / Codex launch:** Follow the steps below. Neither installation nor the compression switch edits your default provider.

1. Verify a completed request in Step 2. [Set up automatic startup on Linux / WSL or Windows](orca/README.md#1-start-the-installed-gateway-with-your-user-session), or press **Start Process** before using Codex after login.
2. Back up `~/.codex/config.toml` (or `$CODEX_HOME/config.toml`). Find the top-level `model_provider`. For example, if it is `"OpenAI"`, edit the existing `[model_providers.OpenAI]` table. Only proceed if it uses the same RS host and Responses API. Update or add these fields without duplicating keys or changing authentication:

   ```toml
   base_url = "http://127.0.0.1:8792/v1/compress"
   supports_websockets = false
   ```

   This is the **Codex local URL**, not the panel’s **RS endpoint**. If there is no matching provider, use the dedicated profile.
3. Launch normally. For older conversations, wait for the reply to finish and reopen once or use `codex resume`. With RS encryption off, send a message in each mode in the same conversation and confirm that **Compressed** and **Uncompressed** each increase by one. With Standard or Forward Secrecy required, verify a successful protected request instead.

**Undo:** Restore the original provider settings and reopen conversations before stopping the gateway. To disable compression only, use **Disable Compression**. Stopping the gateway disconnects clients still using the local URL.

### Switch compression

Read the current mode under **Global Compression**. The button shows the **next action**. The green **Running** and red **Stopped** badges refer to the local process. Both modes keep the local gateway running at `http://127.0.0.1:8792/v1/compress`.

| Button | What the next request uses |
| --- | --- |
| **Enable Compression** | Compressed HTTPS to RS `/v1/compress/…`. |
| **Disable Compression** | When RS encryption is off, use ordinary HTTPS to `/v1/…` without the relay credential. Unavailable when RS requires encryption. |

The switch affects **every conversation already using this gateway**. RS-required encryption takes precedence, so a saved direct preference cannot bypass it. It does not interrupt a reply in progress. Installing the plugin alone does not change your default provider. To use your usual Codex launch, [configure startup and the default provider](orca/README.md#default-routing-and-startup). Resume previously direct conversations once after that change.

The gateway remembers the last mode. After a reboot, press **Start Process** unless you configured automatic startup. Use **Disable Compression** to turn off compression; pressing **Stop Process** twice stops the gateway and interrupts connected clients.

### Change the RS endpoint or pairing key

While the gateway is running, open **Connection Settings**. Update the **RS Endpoint** or leave it unchanged if you only want to rotate the key. Enter the **Pairing Key** again. Choose **Pair and Enable Encryption** for trusted first pairing or **Apply and Save** for an ordinary connection or manual credential. Use only a trusted HTTPS host: future requests in both modes send model credentials and conversation content there. Failed verification keeps the old connection. Successful changes apply to the next request and survive restart. The panel never displays the saved key.

| Environment | Private plaintext file |
| --- | --- |
| Linux / WSL | `~/.orca/codex-relay-edge/config.json` |
| Windows | `%USERPROFILE%\.orca\codex-relay-edge\config.json` |

The file contains the RS endpoint and either an ordinary relay key or a vault reference. The `cre3.` pairing credential stays in the OS vault. Enrollment state is separate. Keep it private and outside your project. See the [Orca guide](orca/README.md) for startup, recovery and removal.

## WSL and headless terminals

Without Orca Desktop, extract the ZIP where Codex runs. For WSL, use the Linux ZIP for your distribution. From `codex-relay-edge/bin`, run:

```sh
./codex-relay-peer run --remote https://YOUR-RS-HOST
```

This foreground command does not enroll or track the trusted encryption policy; use the Orca gateway for protected connections. Enter the pairing key at the hidden prompt. After **Ready**, run `codex --profile codex-relay` in a second terminal in the same environment. Ctrl+C stops the foreground process. This command does not save the key or respond to the Orca buttons. Do not run it alongside the gateway on the same port. See the [CLI guide](orca/README.md#headless-cli) for PowerShell and noninteractive startup.

## Build from source

**Orca:** From the repository root, with Go 1.25+ and Python 3, select `windows-x64`, `linux-x64`, or `linux-arm64`:

```sh
python3 orca/package.py --target linux-x64
```

For Linux x64, extract `dist/codex-relay-edge-orca-0.2.9-linux-x64.zip` for [Step 2](#2-install-the-orca-plugin-on-your-computer).

**RS:** On Linux x64, install Rust 1.99.1, a C compiler, Git, Python 3 and binutils. The packaging script runs the Rust tests and verifies the archive.

```sh
git clone --depth 1 --branch v3.70.0 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

Packages and checksums are written to `dist/`. See the [stock RS checks](.wiki/index.md#how-to-verify-rs-compatibility) for startup, streaming and upgrade tests.

To publish, maintainers can run [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml) manually on `main`, using `orca-0.2.9` or `0.2.9`. Both plugin manifests must match the tag version. Both builds must pass before publication. Releases are stable by default; select **Pre-release** only when needed. Uncheck **Publish to GitHub Releases** for a build-only run.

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

In a separate 0.2.2 weak-network simulation (profile B, 20 attempts per mode), Standard and Off each completed 19 requests. Standard used less traffic in that run; the same test case twice paused for about 1.43 seconds after the first text, versus about 40 ms with Off. Forward Secrecy adds one round trip on a new session; reuse avoids that handshake on subsequent requests.

Developer checks: `scripts/verify-inner.sh quick` runs unit and UI tests; `artifact`, `stock`, `warm`, `policy`, and `weaknet` exercise local packaged compatibility, continuous control traffic and paired performance. Run each with its indicated fixture inputs; no production credentials are needed.
