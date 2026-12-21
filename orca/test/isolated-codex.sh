#!/usr/bin/env bash
# Run fixture-only: no host /home, real API keys, LAN, or public interface are mounted.
set -euo pipefail
test -n "${ORCA_PEER_TEST_BINARY:?set to the compiled 'go test -c' binary}"
test -n "${ORCA_CODEX_CLI:?set to a local Codex executable}"
go_test=$(realpath "$ORCA_PEER_TEST_BINARY"); codex=$(realpath "$ORCA_CODEX_CLI"); u=$(id -u); g=$(id -g)
peer=${ORCA_TEST_HEADLESS_PEER:-}
if [[ -n "$peer" ]]; then peer=$(realpath "$peer"); fi
exec unshare -Urn bash -c '
set -eu
python3 -c "import fcntl,socket,struct;s=socket.socket();fcntl.ioctl(s,0x8914,struct.pack(\"16sH22x\",b\"lo\",1))"
peer_args=(); if [[ -n "$5" ]]; then peer_args=(--ro-bind "$5" /work/headless --setenv ORCA_TEST_HEADLESS_PEER /work/headless); fi
exec unshare --map-user="$1" --map-group="$2" -- bwrap --die-with-parent --unshare-pid --new-session --ro-bind /usr /usr --symlink usr/bin /bin --symlink usr/sbin /sbin --symlink usr/lib /lib --symlink usr/lib64 /lib64 --proc /proc --dev /dev --tmpfs /tmp --dir /etc --ro-bind /etc/passwd /etc/passwd --ro-bind /etc/group /etc/group --dir /work --dir /home --tmpfs /home/fixture --dir /opt --dir /opt/codex --dir /opt/codex/bin --ro-bind "$4" /opt/codex/bin/codex --ro-bind "$3" /work/peer.test --chdir /home/fixture --clearenv --setenv SSL_CERT_FILE /no-external-roots --setenv HOME /home/fixture --setenv TMPDIR /tmp --setenv PATH /opt/codex/bin:/usr/bin:/bin --setenv ORCA_CODEX_CLI /opt/codex/bin/codex --setenv ORCA_TEST_LOOPBACK_NAMESPACE 1 "${peer_args[@]}" -- /work/peer.test -test.v -test.run "^TestNativeCodexProfile$"
' gate "$u" "$g" "$go_test" "$codex" "$peer"
