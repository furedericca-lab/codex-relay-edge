# Qualify an RS upgrade

The plugin's engine range starts at `3.68.0-rc.1` and admits later stable releases, including future major versions. The package format, middleware capability, runtime registration, and operating-system loader are separate compatibility checks. A different train's prerelease can be rejected by Rust semver; do not force installation. A same-train RC allowed by semver still needs this gate.

## Local gate before changing the server

1. Verify the official RS Linux AMD64 release archive against its release checksum and unpack it to a **new** directory. The gate needs the release's binary, `deploy/config.example.yaml`, and `web/dist`. Do not point it at a running instance or an old data directory.
2. On a Debian-family Linux x86_64 test machine, use a non-root account with user/network namespaces enabled. Install PostgreSQL, Redis, Bubblewrap, curl, Python 3, zstd and binutils. Install Playwright and its Chromium dependencies in a virtual environment:

   ```sh
   python3 -m venv /tmp/relay-edge-web-qa
   /tmp/relay-edge-web-qa/bin/python -m pip install playwright==1.62.0
   /tmp/relay-edge-web-qa/bin/python -m playwright install --only-shell chromium
   ```

   When the Playwright CDN is unavailable, set `RS_QA_CHROMIUM` to an installed Chromium executable. This still runs Chromium with its sandbox enabled.

3. Use the plugin archive **and its adjacent `.sha256` file**, then run:

   ```sh
   RS_QA_PYTHON=/tmp/relay-edge-web-qa/bin/python \
     bash qa/run-rs-gate.sh /path/to/unpacked-rs-release \
       dist/codex-relay-edge-0.2.0-x86_64-unknown-linux-gnu.tar.gz
   ```

The test signs into the real RS web page, selects the archive, previews it, uploads it, fills the disposable relay key, and clicks **Save and enable**. It uses a new PostgreSQL/Redis and a synthetic model in a loopback-only network; the trusted worker cannot see the caller's home or credential store. It verifies the browser did not send a compatibility override and tests path filtering, pair/model authorization, equivalent plain and compressed bodies, actual partial output on a truncated SSE stream, and unaffected normal traffic with the worker stopped or disabled. It restarts the disabled worker with its stored key and checks both the retained key and a wrong key. All lab accounts and keys are disposable. Keep a test report with the RS release and artifact digest. Set `RS_QA_KEEP_STATE=1` only when you need the private lab state to debug.

A compatibility warning, new package protocol, middleware capability change, or altered sample config requires examining the upstream release and repeating the release gate. Use the SDK and packager pinned to the version under evaluation if the existing protocol stops working; do not simply override the warning. When upgrading an existing installation, separately verify that the existing instance can switch versions with its saved `relay-key`, without deleting or recreating the instance.

The release target is Linux x86_64 GNU, glibc 2.34 or newer. No Windows, macOS, MUSL or ARM archive is provided.
