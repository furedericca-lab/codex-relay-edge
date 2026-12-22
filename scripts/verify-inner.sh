#!/usr/bin/env bash
# Use only local fixture hosts. Every artifact test requires the actual packaged bytes.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
export RELAY_TEST_PACKAGE="${RELAY_TEST_PACKAGE:-$ROOT/dist/codex-relay-edge-0.2.8-x86_64-unknown-linux-gnu.tar.gz}"
export RELAY_ORCA_ZIP="${RELAY_ORCA_ZIP:-$ROOT/dist/codex-relay-edge-orca-0.2.8-linux-x64.zip}"
go_lab() { (cd "$ROOT/orca/peer"; go test -count=1 -v -run "$1" . "${@:2}"); }
pkg() { test -f "$RELAY_TEST_PACKAGE" || { echo "Build RS plugin archive or set RELAY_TEST_PACKAGE" >&2;exit 1; }; }
case "${1:-quick}" in
quick)
  cargo test --locked
  (cd orca/peer; go test -race ./...; go vet ./...)
  node --test orca/test/*.test.mjs;;
artifact)
  pkg; : "${RELAY_TEST_OLD_PACKAGE:?Set historical RS package}" "${RELAY_ORCA_OLD_ZIP:?Set historical native Orca package}"
  go_lab '^(TestTrustedRelayBootstrap|TestPackagedInnerTransport|TestPairedBinaries|TestFreshGatewayLegacyPackage|TestInlineAndBodyProxyConformance|TestTrustedOriginPackagedFiveDeviceLifecycle|TestSyntheticArtifacts)$';;
warm)
  pkg; test -f "$RELAY_ORCA_ZIP"; export RELAY_WARM_ROUNDS="${RELAY_WARM_ROUNDS:-500}"
  go_lab '^TestWarmArtifactABBA$';;
policy)
  pkg; export RELAY_WALL_POLICY=1; go_lab '^TestTimedGatewayPolicyAccounting$';;
weaknet)
  pkg; : "${RELAY_WEAK_PY:?Set paired weak-network driver}" "${RELAY_WEAK_ENGINE:?Set paired gVisor helper}"
  export RELAY_ROUNDS="${RELAY_ROUNDS:-20}"
  for RELAY_PROFILE in clean A B;do for RELAY_TIER in off standard forward-secret;do
    export RELAY_TIER RELAY_PROFILE;go_lab '^TestPacketImpairment$' -parallel=8
  done; done;;
stock)
  pkg; : "${RELAY_STOCK_RUNTIME:?Set directory holding pinned stock RS and isolated PostgreSQL/Redis packages}" "${RS_SRC:?Set compatible upstream checkout}" "${RELAY_ORCA_OLD_ZIP:?Set native canonical v0.2.0 archive}"
  # The harness checks archive hashes, only talks to loopback, and uses temporary random credentials.
  # Reserve loopback 18180 (RS), 8792 (old Orca), 9443 (pair origin). No existing service is stopped.
  tmp=$(mktemp -d); trap 'rm -f -- "$tmp/stock-gate"; rmdir "$tmp"' EXIT
  (cd orca/peer;go test -c -o "$tmp/stock-gate" .)
  RELAY_STOCK_TEST_BIN="$tmp/stock-gate" python3 tests/stock_matrix.py;;
*) echo 'usage: scripts/verify-inner.sh {quick|artifact|warm|policy|weaknet|stock}' >&2; exit 2;;
esac
