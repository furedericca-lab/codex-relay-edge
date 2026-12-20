#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
: "${RS_SRC:?Set RS_SRC to a Codex Proxy RS v3.68.0-rc.1 checkout}"
test "$(git -C "$RS_SRC" rev-parse HEAD)" = 77ee32405995bcc3a3085c40dbf59dcd4ba5d126 || { echo 'Expected the pinned RS commit.' >&2; exit 2; }
test "$(uname -sm)" = 'Linux x86_64' || { echo 'Run the native build on Linux x86_64.' >&2; exit 2; }
case "$(rustc -vV)" in *'host: x86_64-unknown-linux-gnu'*) ;; *) echo 'Expected x86_64-unknown-linux-gnu rustc.' >&2; exit 2;; esac
cd "$root"
cargo test --locked
cargo build --locked --release
target=${CARGO_TARGET_DIR:-$root/target}
case "$target" in /*) ;; *) target="$root/$target";; esac
binary="$target/release/relay-edge"
if [ -z "${CPR_PLUGIN:-}" ]; then
  CARGO_TARGET_DIR="$target/rs-tools" cargo build --manifest-path "$RS_SRC/backend/Cargo.toml" --locked --release -p codex-proxy-plugin-cli
  CPR_PLUGIN="$target/rs-tools/release/cpr-plugin"
fi
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
"$CPR_PLUGIN" package --manifest "$root/plugin.json" --binary "$binary" --target x86_64-unknown-linux-gnu --output-dir "$stage"
name="codex-relay-edge-$(sed -n 's/^[[:space:]]*"version": "\([^"]*\)",$/\1/p' plugin.json | head -1)-x86_64-unknown-linux-gnu.tar.gz"
mkdir -p dist
set -- "$stage"/*.tar.gz
test "$#" = 1 && test -f "$1"
cp -- "$1" "dist/$name"
(cd dist && sha256sum "$name" > "$name.sha256" && sha256sum -c "$name.sha256")
python3 scripts/check_package.py "dist/$name"
printf '%s\n' "$root/dist/$name"
