# Codex Relay Edge

**English** · [Traditional Chinese](README.zh.md)

**RS 0.2.2 · Orca 0.2.2** · source version

Codex Relay Edge compresses Codex requests and streamed responses between your computer and Codex Proxy RS. Switch compression on or off in Orca without interrupting a reply. If the RS plugin is already enabled, [start with the client](#2-install-the-orca-plugin-on-your-computer).

## Packages

**Download [RS and Orca 0.2.0](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.2.0).** Use the [0.2.0 instructions](https://github.com/furedericca-lab/codex-relay-edge/blob/orca-0.2.0/README.md) with these packages. The inner encryption described here requires 0.2.2 on both ends; [build 0.2.2 from source](#build-from-source) to use it. In WSL, use the Linux ZIP for your distribution's architecture.

| Install on | Platform | Package |
| --- | --- | --- |
| RS server | Linux x64 | [codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz) |
| Orca / CLI | Windows x64 | [codex-relay-edge-orca-0.2.0-windows-x64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-orca-0.2.0-windows-x64.zip) |
| Orca / CLI | Linux x64 | [codex-relay-edge-orca-0.2.0-linux-x64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-orca-0.2.0-linux-x64.zip) |
| Orca / CLI | Linux ARM64 | [codex-relay-edge-orca-0.2.0-linux-arm64.zip](https://github.com/furedericca-lab/codex-relay-edge/releases/download/orca-0.2.0/codex-relay-edge-orca-0.2.0-linux-arm64.zip) |

Download the matching `.sha256` from the same release. For the published Linux x64 client, run `sha256sum -c codex-relay-edge-orca-0.2.0-linux-x64.zip.sha256`. On Windows, run `Get-FileHash .\codex-relay-edge-orca-0.2.0-windows-x64.zip -Algorithm SHA256` and compare the digest. For a source build, use its generated checksum.

## 1. Install the RS plugin on your server

The steps below target the 0.2.2 source build.

Requirements: Codex Proxy RS **v3.68.0-rc.1+**, Linux x64 and **glibc 2.34+**.

1. In the RS web admin, open **Plugins** and choose the local upload option.
2. Upload the entire **`.tar.gz`** without extracting it. Confirm the preview says **Codex Relay Edge**.
3. Set **`relay-key`** to a private random value of 32–128 letters, digits, hyphens, or underscores. Save and enable the plugin.
4. Keep the key for Step 2. The client endpoint is `https://YOUR-RS-HOST/v1/compress`. Your existing RS model credentials and normal model routes stay unchanged.

### Optional: protect traffic inside HTTPS

RS has one inner-transport selector. It defaults to **Off**. Compression remains enabled; the two protected modes encrypt the compressed stream inside HTTPS. The data-plane TLS terminator still sees traffic lengths, timing and the outer relay endpoint. Protected conversations, model credentials and cache IDs are inside the inner stream.

| RS policy | Data transport after trusted setup |
| --- | --- |
| `off` | Original zstd-r1 over HTTPS; no inner encryption. Existing clients keep their URL, key and protocol. |
| `standard` | RFC 9180 HPKE (X25519/HKDF-SHA256/ChaCha20-Poly1305). With a saved public key, the first protected application request uses no additional handshake round trip. No forward-secrecy guarantee for recordings if the old private key leaks. |
| `forward-secret` | `Noise_NNpsk0_25519_ChaChaPoly_SHA256`, a separate group pairing secret and fresh ephemeral keys per session; one extra cold round trip, no early application data. Established lanes are reused. |

**Configure the direct pairing origin once per RS.** For data endpoint `https://HOST/v1/compress`, provision DNS-only `relay-pair.HOST`, port `9443`, directly to this RS. Give it a publicly trusted TLS 1.3 certificate whose **only DNS SAN is that exact name**, with its private key held on RS, outside the CDN. In plugin settings configure `inner-public-endpoint`, `pair-origin-listen` (for example `0.0.0.0:9443`), `pair-origin-cert` (PEM chain) and `pair-origin-key` (absolute path, private key mode `0600`). Keep that hostname and its certificate private key outside the CDN. The client rejects wildcard certificates, system-added CAs and redirects. Someone legitimately controlling that exact name and its publicly trusted certificate at first registration can impersonate it; pairing requires independent DNS/certificate control. After registration Orca also pins the public key.

`pair-origin-trusted-bearer` acknowledges this deployment's **unexposed** admission credential, not an encryption switch. Replace a credential already visible to an untrusted TLS intermediary **before** enabling any new pairing. Legacy/off traffic may expose the original bearer again; never reuse a known exposed credential for further enrollment. RS cannot determine who saw it historically. High mode needs a separate random `inner-key` on RS (generate once with the plugin binary's `--generate-inner-key`); it is never the admission bearer. This plugin instance represents one authorization group: do not reuse credentials across accounts, independent RS deployments or uncoordinated replicas.

**On each Orca device:** Keep the existing RS URL and bearer. The peer first reads the tier on the independent TLS origin without sending a credential. If protection is required, select **Enable encrypted connection** once. The original inputs stay unchanged; there is no key to copy or algorithm to select. High credentials live in the device's OS vault (Windows Credential Manager or Linux Secret Service); a locked or unavailable vault fails closed. Already-enrolled devices reconnect on restart, with new live sessions; adding or reinstalling one device does not replace the others. Closing Orca and OS startup remain separate from pairing persistence. Model traffic uses the original endpoint, including its CDN if configured.

Reverse proxies must preserve request headers `X-Cre-Session` and `X-Cre-Frame` beneath `/v1/compress/.inner/`. The latter carries at most 384 Base64URL characters of authenticated ciphertext on an established session; larger messages use the HTTP body. Do not log either header. Missing or ambiguous records fail closed; the peer never sends plaintext or retries an ambiguous model operation.

Orca can reuse a verified **protected** policy for up to 40 seconds and renews it before expiry. A cached **Off** result is status only: before each ordinary zstd/HTTPS or **Disable Compression** direct request, the gateway checks its pinned origin again, after preparing the local request. This adds a control round trip. A pinned, credential-free check may reuse its existing short-lived HTTPS connection; otherwise it opens and verifies a new one. A reused connection never authorizes a request without a fresh, non-cacheable policy response. The check carries neither the model request nor the bearer. If the authority cannot be verified, Orca blocks the request locally. A permitted pre-model cache-miss replay checks the policy again too.

A pre-upgrade legacy profile continues when there is no pairing DNS entry, shown as **unverified legacy**. On a fresh installation with a known old RS, explicitly confirm the legacy-only connection after discovery reports no entry. The exception is bound to the saved URL and credential. It cannot override a recorded identity, a TLS verification failure, or a protected policy. Never send confidential data over a new/unverified route.

A server change cannot recall a request already authorized and dispatched; verify the new protected policy before resuming sensitive traffic during a planned switch. Old clients are rejected by the relay when protection is enforced but may already have sent their request to the data-plane TLS terminator. Ordinary `/v1/*` requests from clients outside this gateway are outside the plugin's scope. Orca reports the verified RS policy separately from the last observed transport. RS shows the configured policy and the last authenticated request.

Keep the recipient identity, public marker and replay journal in `inner-state-dir` on a durable local disk; back them up/restore them together. Inconsistent state is rejected. The journal protects one RS instance across restarts. The historical compression measurements below do not characterize encrypted traffic.

## 2. Install the Orca plugin on your computer

Run Orca Desktop **v1.4.291+** and a Codex CLI with named profiles in the same environment. For WSL, run Linux Orca and Codex in the same distribution. The panel uses Traditional Chinese; this guide gives the controls in English.

1. Build the [0.2.2 Orca ZIP](#build-from-source) for your platform and extract it to a permanent location. In **Settings → Plugins → Development folders…**, add the folder containing `orca-plugin.json`, review the permissions and enable the plugin.
2. In the right sidebar, open **Codex Relay Edge → Connection Settings**. Enter the RS endpoint and the **pairing key** from Step 1. If you use a custom `CODEX_HOME` or model key variable, set it under **Codex Profile** first. Press **Save and Start**. Keep the **model API key** in Codex, not in this form.
3. If the verified RS policy requires encryption, select **Enable encrypted connection** once on this device. With encryption off, no activation is required.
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
| **Disable Compression** | When RS encryption is off or using an explicitly trusted legacy setup, use ordinary HTTPS to `/v1/…` without the relay credential. Unavailable when RS requires encryption. |

The switch affects **every conversation already using this gateway**. RS-required encryption takes precedence, so a saved direct preference cannot bypass it. It does not interrupt a reply in progress. Installing the plugin alone does not change your default provider. To use your usual Codex launch, [configure startup and the default provider](orca/README.md#default-routing-and-startup). Resume previously direct conversations once after that change.

The gateway remembers the last mode. After a reboot, press **Start Process** unless you configured automatic startup. Use **Disable Compression** to turn off compression; pressing **Stop Process** twice stops the gateway and interrupts connected clients.

### Change the RS endpoint or pairing key

While the gateway is running, open **Connection Settings**. Update the **RS Endpoint** or leave it unchanged if you only want to rotate the key. Enter the **Pairing Key** again and press **Apply and Save**. Use only a trusted HTTPS host: future requests in both modes send model credentials and conversation content there. Failed verification keeps the old connection. Successful changes apply to the next request and survive restart. The panel never displays the saved key.

| Environment | Private plaintext file |
| --- | --- |
| Linux / WSL | `~/.orca/codex-relay-edge/config.json` |
| Windows | `%USERPROFILE%\.orca\codex-relay-edge\config.json` |

The file contains only the RS endpoint and admission credential (`endpoint` and `key`). Enrollment state is separate, and the Forward Secrecy credential is held in the OS vault. Keep it private and outside your project. See the [Orca guide](orca/README.md) for startup, recovery and removal.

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

For Linux x64, extract `dist/codex-relay-edge-orca-0.2.2-linux-x64.zip` for [Step 2](#2-install-the-orca-plugin-on-your-computer).

**RS:** On Linux x64, install Rust 1.99.1, a C compiler, Git, Python 3 and binutils. The packaging script runs the Rust tests and verifies the archive.

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release ./scripts/package.sh
```

Packages and checksums are written to `dist/`. To publish, maintainers can run [Release RS and Orca](https://github.com/furedericca-lab/codex-relay-edge/actions/workflows/release.yml) manually on `main`, using a numeric tag for the RS version (`0.2.2` for RS `0.2.2`) or an `orca-` tag for the Orca version (for example, `orca-0.2.2`). Both builds must pass before publication. Releases are stable by default; select **Pre-release** only when needed. Uncheck **Publish to GitHub Releases** for a build-only run.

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
