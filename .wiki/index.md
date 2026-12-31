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
