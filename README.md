# Codex Relay Edge

An HTTP compression plugin for [Codex Proxy RS](https://github.com/zyycn/codex-proxy-rs). The gateway handles clients, accounts and model routing as usual. A paired local relay speaks **zstd-r1** only on `/v1/compress` and its descendants. Ordinary model paths and the management UI are outside the plugin’s registered scope.

## Install or update

1. Use **RS v3.68.0-rc.1 or a later stable release that passes the compatibility gate**, on Linux x86_64 with glibc **2.34 or newer**. Check the archive’s SHA-256 against the separately supplied checksum.
2. Open the RS management page → Plugins → local upload. Upload the **entire `.tar.gz`**, preview it and confirm the expected plugin **Codex Relay Edge**.
3. For an existing relay, select the new artifact on its existing configuration and confirm the version switch. The hidden identity remains `decision-service.relay-edge` so the saved `relay-key` can be retained. Do not delete the old configuration or reimport a key just to update.
4. On a new installation, set `relay-key` to the matching 32–128 character pair secret (letters, digits, hyphen or underscore), save and enable. No compatibility override should be necessary on the tested RC.
5. Point the local relay’s peer URL at `https://YOUR-RS-HOST/v1/compress`. Use HTTPS on the network. Clients continue using their normal RS model credentials; the pair secret is separate.

The plugin runs as a **trusted process**. Only install an archive from a source you trust. It does not open a listener, store request logs, select model accounts or grant model access. The publisher and middleware ID remain visible in RS’s technical metadata even though the product’s display name is Codex Relay Edge.

## Maintainers

Use Rust 1.99.1, Python 3 and `readelf` (binutils). The SDK and official packager are pinned to RS `v3.68.0-rc.1`. The build checks the upload archive and rejects a binary that requires glibc newer than 2.34. See the [relay contract](.wiki/relay.md) and [tracked scope](.scope/rs-368.md). Build on Linux x86_64:

```sh
git clone --depth 1 --branch v3.68.0-rc.1 https://github.com/zyycn/codex-proxy-rs /tmp/rs-release
RS_SRC=/tmp/rs-release bash scripts/package.sh
```

Before upgrading RS, run the [actual web upload and compatibility gate](.wiki/rs-upgrades.md) with the target RS bundle. The engine range admits later stable releases. Run this gate on a new prerelease or a changed plugin protocol/capability, and stop if RS shows a compatibility warning.

To roll back, use RS’s saved configuration/version history. An older artifact that requires RS 3.67 cannot be assumed compatible with 3.68; plan host and artifact rollback together if necessary.
