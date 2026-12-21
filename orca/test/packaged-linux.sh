#!/usr/bin/env bash
set -euo pipefail
if [[ $# != 1 ]];then echo "Usage: bash packaged-linux.sh PATH/TO/LINUX-PLUGIN.zip" >&2;exit 2;fi
qa=$(cd -- "$(dirname "$0")" && pwd); tmp=$(mktemp -d);trap 'rm -rf -- "$tmp"' EXIT
unzip -q "$1" -d "$tmp"
# Only a synthetic server can receive the test requests; no production host is reachable.
unshare -Urn bash -c 'set -eu
python3 -c "import fcntl,socket,struct;s=socket.socket();fcntl.ioctl(s,0x8914,struct.pack(\"16sH22x\",b\"lo\",1))"
exec node "$1/package-lifecycle.mjs" "$2/codex-relay-edge"' tests "$qa" "$tmp"
