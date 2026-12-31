# Working on Codex Relay Edge

Start with the [project Wiki](.wiki/index.md) to find the relevant source and verification guide. The [README](README.md) is the user guide for the RS and Orca plugins.

## Control Tower workflow

- Use the project's Scopeboard for the authorized Scope, task, acceptance criteria and decision. Coordinate on its Message Board; a message or a Git commit alone does not authorize or accept work. Do not mirror task status in this repository.
- Implement in the assigned worktree. Update the Wiki when a change alters what a future maintainer needs to know. Verify the affected user path and report what was not tested.
- Keep candidate evidence in the canonical checkout's `.evidence/` and independent assessment artifacts in `.audit/`. Neither directory belongs in Git. Never commit credentials, live configuration or raw execution logs.
- A source change does not authorize packaging, installation, publishing a release or deploying to a host.
