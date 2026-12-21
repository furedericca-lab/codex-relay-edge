# Orca local relay (candidate)

Orca supplies the control panel and its encrypted keyring. A bundled native process forwards **only** local Codex requests to a paired [RS server plugin](../README.md). No separate Decision Service deployment, system service, autostart, or new default Codex provider. The first version targets **Windows x64 and native Linux x64/arm64**. No macOS, WSL or SSH-workspace launch.

## Install and use

Panel control names below are translated into English.

1. Install Orca Desktop **v1.4.291 or later** and the stock Codex CLI. Get the Orca ZIP for your OS and architecture from [Releases](https://github.com/furedericca-lab/codex-relay-edge/releases) when available; verify its accompanying SHA-256 and extract it to a folder you will keep. Do **not** upload this ZIP to RS. The RS server needs its own enabled plugin and working model credentials.
2. In desktop Orca open **Settings → Plugins → Development folders…**, add the extracted `codex-relay-edge` folder, review its worker/capabilities and enable it. Open **Codex Relay Edge** in the right sidebar.
3. Enter the HTTPS RS origin or its full `/v1/compress` base and the **pair key**; choose **Install and connect**. The key is stored via Orca’s OS-backed secret store. Linux needs a logged-in desktop with an unlocked keyring; plaintext fallback is forbidden.
4. In **Optional Codex profile**, the default model API key variable is `OPENAI_API_KEY`. Change the **name** if your RS account uses a different variable; set its value in your usual terminal environment, not the panel. If your terminal uses a custom `CODEX_HOME`, enter the same absolute native directory on first install (Orca may filter it out of the worker’s environment).
5. In a local workspace choose **Open Codex through the relay**. It opens a background terminal in the selected workspace. In an external native terminal use `codex --profile codex-relay`. The dedicated `codex-relay.config.toml` sets `http://127.0.0.1:8792/v1/compress` for the Responses/SSE provider; the existing default config, model and key storage stay untouched. A stock Codex build supporting standalone named profiles is required. The normal Codex launch remains unchanged; it does not silently enroll in the relay.

Close the panel or Orca without choosing Stop to leave the independent process running. Reopen the panel to reattach. **Stop** ends the relay and active requests. It stays stopped across reopening; the opt-in profile does not fall back to a direct upstream. **Start** starts it again. After a reboot, open Orca and press Start. The counters are for this process lifetime; no content history or raw chat is saved.

**Rotate key:** save the new key, then apply. The saved and running revision differ until the native process accepts the change. Existing requests retain their original configuration; new ones use the new revision. Test connection checks pair authentication separately from the model key.

**Remove or recover:** click **Stop and remove local settings** twice, then remove the Orca development folder. A manually edited Codex profile is left untouched; resolve it before retrying. If Orca is unavailable, execute the installed `codex-relay-peer[.exe] stop` as the same user. On Windows the executable is under `%LOCALAPPDATA%\CodexRelayEdge\windows-x64\0.1.0\`; on Linux `~/.local/share/codex-relay-edge/linux-{x64,arm64}/0.1.0/`. Do not stop a process by port or guessed PID. A wrong-platform package, occupied port, unverified control endpoint, unavailable keyring or unavailable OS isolation prevents connection. Removing only the UI does not implicitly stop the peer; stop it first.

## Build and verification

Go 1.25+ and Python 3. Build one native ZIP at a time; source ZIPs lack the verified peer binary. All third-party binary notices are included. The Rust server and its release workflow are unchanged.

```sh
python3 orca/package.py --target windows-x64
python3 orca/package.py --target linux-x64
python3 orca/package.py --target linux-arm64
node --test orca/test/worker.test.mjs
(cd orca/peer && go test -race ./...)
```

Verify the extracted package with `orca plugin check <folder> --json` (the Linux CLI may be named `orca-ide`). For the packaged Linux lifecycle test use `bash orca/test/packaged-linux.sh dist/<linux-package>.zip` on an isolated Linux test machine that allows user/network namespaces and private Unix sockets. This uses a simulated Orca host plus the actual bundled peer; it does not test the desktop itself.

For a disposable native Windows test user with the port unused and no installed relay, point `ORCA_TEST_DISPOSABLE_WINDOWS_PEER` to the verified extracted peer executable and run `go test -v -run TestPackagedWindowsJobLifecycle` inside `orca/peer`. For a full acceptance run, hold a stream while quitting the real desktop, issue a second independent Codex request, reopen and compare the instance identifier, then stop/start. Audit results shall distinguish these on-device checks from source inspection, cross-compilation, and synthetic tests.

The peer speaks the public `zstd-r1` protocol (including request-prefix reuse, negotiated dictionaries, a single signalled cache-miss retry and byte-exact SSE). The client does not change the RS server’s 64 ms/96 KiB flush policy. The control channel is same-user only (Windows named pipe; Linux 0700 runtime directory/0600 Unix socket); credentials are transferred to the verified peer in memory. Windows requires an independent process outside the GUI job. In a Linux desktop app unit the launcher uses a temporary user scope or fails closed; nothing is installed at boot. External Codex profiles cannot authenticate the owner of a plain HTTP loopback listener. Only use a trusted single-user desktop. If the panel says another process owns 8792, resolve that conflict before issuing an external request.

**Candidate status:** build and protocol verification do not substitute for native desktop install, shutdown, vault or timing tests. Orca packages are pre-release builds; native performance parity has not been established.
