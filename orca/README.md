# Codex Relay Edge for Orca

[English overview](../README.md) · [Chinese overview](../README.zh.md) · [Build the ZIP](#build-and-verification)

This guide covers the **0.2.2 source version**. For the [published 0.2.0 packages](https://github.com/furedericca-lab/codex-relay-edge/releases/tag/orca-0.2.0), use the [matching install guide](https://github.com/furedericca-lab/codex-relay-edge/blob/orca-0.2.0/orca/README.md). For 0.2.2, [build the ZIP](#build-and-verification) and install the matching RS plugin to use inner encryption. One local gateway serves all connected conversations:

For the operator's direct origin requirements, see [inner transport setup](../README.md#optional-protect-traffic-inside-https). Keep your existing URL and bearer. Under **Connection Settings**, the peer verifies the RS policy separately. If RS requires a protected tier, choose **Enable encrypted connection** once per device. No manual key paste, separate algorithm selector, or per-device registration in RS is needed. The second status line reports the last observed transport; the verified RS policy is shown separately. After quitting/reopening or restarting the computer, starting the same peer reuses its saved enrollment and negotiates a fresh live session. A new installation needs its own one-time click. When installing against a known legacy-only RS, explicitly authorize legacy HTTPS after discovery reports no pairing record; this cannot override a trusted pin or TLS error.

The standard tier stores the RS public identity in private local state. The high-tier credential never enters the desktop config file: Windows uses Credential Manager, Linux uses the login collection of the Secret Service API. Unlock the vault before using high mode. Headless WSL without Secret Service cannot persist a high-tier enrollment; the peer reports this rather than falling back to a plaintext secret file. An unavailable or changed control identity blocks a protected route. High pairing is shared within this RS authorization group only; independent RS deployments need independent credentials.

| Setup | How to start Codex | What the panel controls |
| --- | --- | --- |
| [Dedicated profile](#install-and-use) | `codex --profile codex-relay` | Conversations using the profile. Your default provider stays unchanged. |
| [Default provider](#default-routing-and-startup) | Launch Codex as usual | All conversations using the configured local gateway, including existing ones after a one-time resume. |
| [Headless CLI](#headless-cli) | Start `run` in one terminal, then use the profile in another | Nothing. This is a separate foreground process. |

Use only one process on `127.0.0.1:8792`. Run Orca, the gateway and Codex in the **same environment**: Windows x64, Linux x64/arm64 or a single WSL distribution running Linux Orca. Windows Orca does not control a separate WSL instance. Only use a trusted single-user system: a Codex HTTP profile cannot verify which process owns a loopback port.

## Install and use

The panel uses Traditional Chinese. Control names below are English translations.

1. Use Orca Desktop **v1.4.291+**, a Codex CLI with named profile support and a configured [RS plugin](../README.md#1-install-the-rs-plugin-on-your-server). Build the [0.2.2 ZIP for your platform](#build-and-verification) and extract it to a permanent location.
2. Open **Settings → Plugins → Development folders…**, add the extracted folder containing `orca-plugin.json`, review the worker permissions and enable the plugin. Do not load the unbuilt `orca/plugin` directory.
3. In the right sidebar, open **Codex Relay Edge → Connection Settings**. Enter your **RS Endpoint** (`https://YOUR-RS-HOST` or `https://YOUR-RS-HOST/v1/compress`) and **Pairing Key** (the RS plugin’s `relay-key`). Do not enter your model API key.
4. If needed, expand **Codex Profile** before the first start. Enter the **name** of your model key environment variable (default `OPENAI_API_KEY`) and your absolute `CODEX_HOME` if nonstandard. Press **Save and Start**. The panel creates `codex-relay.config.toml` in that home without replacing an edited profile.
5. If the verified RS policy requires encryption, select **Enable encrypted connection** once. No activation is needed when it is off.
6. With your model API key available in the launch environment, choose **Open Codex with Dedicated Profile** in a local workspace or run `codex --profile codex-relay`. Send a short message. **Test Endpoint** checks the pairing key only; a streamed answer and **Completed** in **Recent Activity** verify the model request.

The first successful setup enables compression for the dedicated profile. To resume an existing conversation through that profile, use `codex resume --profile codex-relay`. The regular `codex` command still uses your default provider.

### Compression and process controls

The **Global Compression** row describes the current mode. The compression button names the **next action**:

| Current status | Button | Result for subsequent requests |
| --- | --- | --- |
| **On · Compressed** | **Disable Compression** | Ordinary HTTPS to `/v1/…` without relay credentials, only when encryption is off or using an explicitly trusted legacy setup. |
| **Off · Ordinary HTTPS** | **Enable Compression** | Verify pairing, then compress requests and responses over `/v1/compress/…`. |

All conversations using the local gateway share the setting. If RS requires encryption, direct mode is unavailable; a previously saved direct preference cannot bypass the protected relay. A request already in progress finishes on its original route. Switching does not replay it, restart Codex or erase history. **Disable Compression** leaves the listener running.

The green **Running** and red **Stopped** badges show whether the local process is running, independently of compression. Press **Stop Process** twice within seven seconds to stop the process. This interrupts connected clients. Press **Start Process** to restart it with the saved mode.

Closing the panel does not stop the gateway. After a reboot, press **Start Process** to restore the last saved mode unless you configured [automatic startup](#default-routing-and-startup).

**Runtime Load** counts requests since the gateway started. **Body Savings** compares original and transmitted body bytes across **both** modes. It excludes headers, TLS and other network overhead. During requests it keeps the last settled percentage, including after reopening the panel. A dash means no settled body totals yet. Switching modes does not reset the counters.

### Change the RS endpoint or pairing key

While running, open **Connection Settings**. Edit **RS Endpoint** or leave it unchanged for a key rotation. Enter the pairing key again (32–128 ASCII letters, digits, hyphens or underscores) and press **Apply and Save**. Only use a trusted HTTPS host: subsequent requests in **both modes** send model credentials and conversation content there. The pairing probe uses the entered key, not the model API key. It does not verify model access.

Failed verification leaves the saved pair and mode intact. Success switches the next request without interrupting active streams. The verified endpoint persists across restarts. The panel never displays the stored key.

| Environment | Private connection file |
| --- | --- |
| Linux / WSL | `~/.orca/codex-relay-edge/config.json` |
| Windows | `%USERPROFILE%\.orca\codex-relay-edge\config.json` |

The desktop plugin stores **`config.json`** as plaintext in your home directory. Keep the directory private and out of sync folders. Linux and WSL use directory mode `0700` and file mode `0600`; on Windows restrict access to your user profile. The file contains only `endpoint` (HTTPS RS URL) and `key` (pairing key). The compression switch stays in `mode`. Trusted enrollment state is stored separately; the Forward Secrecy credential stays in the OS vault. The gateway reads the connection only from `config.json` after setup. Missing or invalid credentials prevent normal startup.

## Default routing and startup

The plugin does not rewrite the default Codex configuration or create a login service. **Set up a reliable gateway first.** If it stops, clients configured for loopback cannot reach RS. There is no silent fallback.

### 1. Start the installed gateway with your user session

After the initial panel setup, wait for active replies to finish. Press **Stop Process** twice before starting a supervisor. Use the installed binary, not another copy from the ZIP. Run it under the same user as Orca with `gateway`. The gateway reads the saved key and mode. The panel can start and stop the enabled Linux user service shown below. Manage other supervisors, including Windows logon tasks, with their own tools.

**Linux / WSL:** On systems with a systemd user manager, create `~/.config/systemd/user/codex-relay-edge.service`. Use `linux-arm64` instead of `linux-x64` on ARM64.

```ini
[Unit]
Description=Codex Relay Edge local gateway

[Service]
ExecStart=%h/.local/share/codex-relay-edge/linux-x64/0.2.2/codex-relay-peer gateway
Restart=always
RestartSec=2
UMask=0077
NoNewPrivileges=yes
LimitCORE=0

[Install]
WantedBy=default.target
```

```sh
systemctl --user daemon-reload
systemctl --user enable --now codex-relay-edge.service
systemctl --user status codex-relay-edge.service
```

This starts with the user manager; it does not boot WSL. **Stop Process** stops the service without disabling future automatic startup. Without a supervisor, press **Start Process** after login.

**Windows:** For an optional per-user logon task, use these separate fields:

- Program: `%LOCALAPPDATA%\CodexRelayEdge\windows-x64\0.2.2\codex-relay-peer.exe` (resolve the absolute path for the current account).
- Arguments: `gateway`. Do not put the pairing key in the task.

### 2. Point the default provider at the local gateway

Check that the gateway owns port 8792 and that **Test Endpoint** succeeds. Back up your private `$CODEX_HOME/config.toml` (default `~/.codex/config.toml`). In the **existing Responses provider for the same RS host** (`[model_providers.<id>]`), update these fields without duplicating them:

```toml
base_url = "http://127.0.0.1:8792/v1/compress"
supports_websockets = false
```

Use HTTP/SSE with WebSockets disabled. Keep the provider name, authentication, extra headers, model catalog and other providers unchanged. Do not replace the remote RS address in the gateway with the loopback URL.

### 3. Resume old conversations once

New conversations using that provider now use the local gateway without `--profile`. For conversations opened before the change, let the current reply finish, then reopen the conversation or use `codex resume` to select it. After that, switching modes requires no reload. Profiles with their own remote URL and other Codex homes remain separate.

With RS encryption off, send a short message, switch modes, then send another in the **same conversation**. Check the **Ordinary** and **Compressed** counts in **Runtime Load**. With encryption required, confirm the protected status and a streamed reply instead.

## Recovery and removal

- **No activity:** Check whether the conversation uses the local provider. Verify the Codex home, selected profile and host. A successful pairing test does not count as a model request.
- **Port 8792 occupied:** Identify its owner before sending requests. Do not start a second peer or kill a process by guessed PID.
- **Return to direct Codex access:** Restore the original provider URL and reopen affected sessions **before** stopping the gateway. If you only want to disable compression, use **Disable Compression** instead.
- **Orca unavailable:** For a panel-managed gateway, run the installed `codex-relay-peer stop` as the same user. For a supervised gateway, use the service manager.
- **Remove the plugin:** For a supervised gateway, disable its user service or logon task first. Once the supervisor is stopped, or if you started the gateway from the panel, choose **Local Process → Remove Dedicated Configuration** twice to confirm. Remove the development folder in Orca. An edited profile and the connection file are not automatically deleted.

## Headless CLI

Use this **instead of** the panel or supervised gateway, only with RS encryption off or on a trusted legacy RS. The foreground CLI does not enroll or track inner encryption. Extract the ZIP where Codex runs. For WSL, use the Linux ZIP for that distribution. From `codex-relay-edge/bin`, run:

```sh
./codex-relay-peer run --remote https://YOUR-RS-HOST
```

On Linux, use `chmod u+x codex-relay-peer` first if extraction removed execute permission. In PowerShell use `.\codex-relay-peer.exe run --remote https://YOUR-RS-HOST`.

Enter the pairing key at the hidden prompt. Wait for **Ready**: the process has bound the port, verified pairing and created or matched the dedicated profile. It does not read or save the desktop connection file. For noninteractive startup, use `--key-stdin` and pipe one key from a secret provider that closes the pipe. Never put a key in a command, URL, profile or log.

In another terminal with the same OS, distribution and Codex home, run `codex --profile codex-relay`. Provide your model API key via `OPENAI_API_KEY`, or pass `--model-env NAME` to the peer to use another variable. A manually changed profile is not overwritten.

Ctrl+C, closing the terminal or shutting down WSL stops this process. Each restart needs the pairing key again. To remove this setup, stop the process and remove only the generated `codex-relay.config.toml` after confirming it is no longer in use. Do not remove the global `config.toml`.

## Build and verification

From the repository root, use Go 1.25+ and Python 3. Choose one target. Packages and SHA-256 files are written to `dist/`; source ZIPs lack the verified peer binary. All third-party binary notices are included. The RS package is maintained separately; the release workflow builds both packages.

```sh
python3 orca/package.py --target windows-x64
python3 orca/package.py --target linux-x64
python3 orca/package.py --target linux-arm64
```

Run the tests with port 8792 free in the test environment. Do not stop a live gateway just to run the suite.

```sh
node --test orca/test/*.test.mjs
(cd orca/peer && go test -race ./...)
```

On Linux, `go test -run TestHeadlessCLIProcess` in `orca/peer` exercises the actual foreground executable against a disposable HTTPS fixture. To test a packaged executable, set `ORCA_TEST_HEADLESS_PEER` to its absolute path. `python3 orca/test/headless-tty.py /path/to/codex-relay-peer` checks hidden input and terminal restoration. These checks require an unused port 8792; no production credentials are used.

Verify the extracted package with `orca plugin check <folder> --json` (the Linux CLI may be named `orca-ide`). For the packaged Linux lifecycle test use `bash orca/test/packaged-linux.sh dist/<linux-package>.zip` on an isolated Linux test machine that allows user/network namespaces and private Unix sockets. This exercises the bundled peer and a simulated Orca host, including a mode change during a stream, a rejected key rotation and a restart. It does not test the desktop itself.

For a disposable native Windows test user with the port unused and no installed relay, point `ORCA_TEST_DISPOSABLE_WINDOWS_PEER` to the verified extracted peer executable and run `go test -v -run TestPackagedWindowsJobLifecycle` inside `orca/peer`. For a full acceptance run, hold a stream while quitting the real desktop, issue a second independent Codex request, reopen and compare the instance identifier, then stop/start. Run this check on a disposable desktop, not a live gateway.

## Protocol and process isolation

The peer speaks the public `zstd-r1` protocol (including request-prefix reuse, negotiated dictionaries, a single signalled cache-miss retry and byte-exact SSE). The client does not change the RS server’s 64 ms/96 KiB flush policy.

For verified Off, the gateway rechecks the pinned policy origin before every plaintext or compressed dispatch without inner encryption. This includes ordinary direct mode. Protected requests keep their verified lease, refreshed before expiry, and do not add a control round trip on a healthy warm lane. A cached Off status cannot authorize a subsequent request. The foreground `run` command does not enroll or track this policy; use the Orca gateway for protected traffic.

The control channel is same-user only (Windows named pipe; Linux 0700 runtime directory/0600 Unix socket); credentials are transferred to the verified peer in memory. Windows requires an independent process outside the GUI job. In a Linux desktop app unit the launcher uses a temporary user scope or fails closed; the plugin does not install a login service.

**Verification scope:** build and protocol checks do not substitute for native desktop lifecycle, file permissions or timing tests.
