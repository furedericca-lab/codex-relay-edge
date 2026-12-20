#!/usr/bin/env bash
# Run only against a verified, unpacked upstream Linux release. No production state is mounted.
set -euo pipefail
here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [[ ${1-} != --inside ]]; then
  if (( $# != 2 )) || [[ $(uname -sm) != 'Linux x86_64' ]] || (( EUID == 0 )); then
    printf 'Usage (as a non-root Linux x86_64 user): %s UPSTREAM_RELEASE_DIR PLUGIN.tar.gz\n' "$0" >&2
    exit 2
  fi
  rs=$(realpath -- "$1"); archive=$(realpath -- "$2")
  test -x "$rs/codex-proxy-rs"
  test -r "$rs/deploy/config.example.yaml"
  test -r "$rs/web/dist/index.html"
  # Preserve virtualenv interpreter paths so the smoke can import Playwright.
  python=${RS_QA_PYTHON:-$(command -v python3)}
  [[ "$python" = /* && -x "$python" ]]
  browsers=${PLAYWRIGHT_BROWSERS_PATH:-$HOME/.cache/ms-playwright}
  "$python" "$here/check_package.py" "$archive"
  pg=${RS_QA_PG_BIN:-$(pg_config --bindir)}
  share=${RS_QA_PG_SHARE:-$(pg_config --sharedir)}
  redis=${RS_QA_REDIS_BIN:-$(command -v redis-server)}
  exec env -i PATH=/usr/bin:/bin HOME=/tmp LANG=C.UTF-8 \
    unshare -Urn bash -c '
      set -eu
      # Enable only loopback in the new namespace without adding network routes.
      python3 -c "import fcntl,socket,struct;s=socket.socket();fcntl.ioctl(s,0x8914,struct.pack(\"16sH22x\",b\"lo\",1))"
      uid=$1; gid=$2; shift 2
      exec unshare --map-user="$uid" --map-group="$gid" -- "$@"
    ' rs-lab "$(id -u)" "$(id -g)" "$here/run-rs-gate.sh" --inside \
    "$rs" "$archive" "$python" "$browsers" "$pg" "$share" "$redis" \
    "${RS_QA_TEST_LIBS:-}" "${RS_QA_KEEP_STATE:-0}" "${RS_QA_CHROMIUM:-}"
fi
shift
rs=$1; archive=$2; python=$3; browsers=$4; pg=$5; pgshare=$6; redis=$7; testlibs=$8; keep=$9
python3 -c 'assert [line.split(":",1)[0].strip() for line in open("/proc/net/dev") if ":" in line]==["lo"]'
umask 077
s=$(mktemp -d /tmp/rs-relay-gate.XXXXXX)
mkdir "$s/deploy" "$s/.runtime" "$s/home" "$s/run" "$s/cache"
pg_pid=; rd_pid=; rs_pid=
cleanup() {
  for pid in "$rs_pid" "$rd_pid" "$pg_pid"; do [[ ! $pid ]] || kill "$pid" 2>/dev/null || true; done
  wait 2>/dev/null || true
  if [[ "$keep" == 1 ]]; then printf 'Private lab state: %s\n' "$s" >&2; else rm -rf -- "$s"; fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM
export LAB_STATE="$s" HOME="$s/home" XDG_RUNTIME_DIR="$s/run" XDG_CACHE_HOME="$s/cache"
export LAB_RS_URL=http://127.0.0.1:18180 LAB_ADMIN_USER=admin@cpr.local LAB_WEB_UPLOAD=1
export PLAYWRIGHT_BROWSERS_PATH="$browsers"
if [[ -n "${10:-}" ]]; then export LAB_CHROMIUM="${10}"; fi
export LAB_ADMIN_PASSWORD="$(python3 -c 'import secrets;print("Test"+secrets.token_urlsafe(24))')"
pgpass="$(python3 -c 'import secrets;print(secrets.token_hex(18))')"
rdpass="$(python3 -c 'import secrets;print(secrets.token_hex(18))')"
printf '%s\n' "$pgpass" >"$s/pgpass"
python3 - "$rs" "$s" "$pgpass" "$rdpass" "$LAB_ADMIN_PASSWORD" <<'PYCFG'
from pathlib import Path
import sys
source,state,db,redis,admin=sys.argv[1:]
p=Path(source)/"deploy/config.example.yaml"
cfg=p.read_text()
for old,new in (
    ("    port: 8080","    port: 18180"),
    (":5432/codex_proxy",":15432/codex_proxy"),
    ("redis://127.0.0.1:6379/","redis://127.0.0.1:16379/"),
    ("&postgres_password ''",f"&postgres_password '{db}'"),
    ("&redis_password ''",f"&redis_password '{redis}'"),
    ("default_password: ''",f"default_password: '{admin}'"),
    ("'../frontend/dist'","'/rs/web'"),
):
    if cfg.count(old)!=1:
        raise SystemExit("Upstream example config changed; qualify the new release before using this gate.")
    cfg=cfg.replace(old,new)
Path(state,"deploy/config.yaml").write_text(cfg)
PYCFG
LD_LIBRARY_PATH="$testlibs" "$pg/initdb" -D "$s/pg" -L "$pgshare" --no-sync --no-locale --encoding=UTF8 \
  --username=codex_proxy --pwfile="$s/pgpass" --auth-local=scram-sha-256 --auth-host=scram-sha-256 >"$s/initdb.log" 2>&1 \
  || { echo 'Failed to initialize disposable PostgreSQL.' >&2; exit 1; }
LD_LIBRARY_PATH="$testlibs" "$pg/postgres" -D "$s/pg" -h 127.0.0.1 -p 15432 -c unix_socket_directories='' -c fsync=off >"$s/pg.log" 2>&1 &
pg_pid=$!
for _ in {1..100}; do
  if LD_LIBRARY_PATH="$testlibs" "$pg/pg_isready" -q -h 127.0.0.1 -p 15432; then break; fi
  kill -0 "$pg_pid" 2>/dev/null || { echo 'Disposable PostgreSQL failed.' >&2; exit 1; }
  sleep .2
done
PGPASSWORD="$pgpass" LD_LIBRARY_PATH="$testlibs" "$pg/createdb" -h 127.0.0.1 -p 15432 -U codex_proxy codex_proxy
printf 'bind 127.0.0.1\nport 16379\nprotected-mode yes\nsave ""\nappendonly no\nrequirepass %s\n' "$rdpass" >"$s/redis.conf"
LD_LIBRARY_PATH="$testlibs" "$redis" "$s/redis.conf" >"$s/redis.log" 2>&1 &
rd_pid=$!
for _ in {1..100}; do
  if [[ "$(REDISCLI_AUTH="$rdpass" LD_LIBRARY_PATH="$testlibs" "${redis%/*}/redis-cli" -p 16379 ping 2>/dev/null)" == PONG ]]; then break; fi
  kill -0 "$rd_pid" 2>/dev/null || { echo 'Disposable Redis failed.' >&2; exit 1; }
  sleep .2
done
# The trusted-process plugin inherits this filesystem, never the caller's home.
bwrap --unshare-user --unshare-pid --unshare-uts --unshare-ipc --new-session --die-with-parent \
  --ro-bind /usr/bin /usr/bin --ro-bind /usr/lib /usr/lib --ro-bind /usr/lib64 /usr/lib64 \
  --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib64 /lib64 \
  --tmpfs /tmp --proc /proc --dev /dev --dir /etc --dir /home --dir /root \
  --ro-bind /usr/share/ca-certificates/mozilla/ISRG_Root_X1.crt /etc/ssl/certs/ca-certificates.crt \
  --ro-bind "$rs/codex-proxy-rs" /rs/codex-proxy-rs --ro-bind "$rs/web/dist" /rs/web \
  --ro-bind "$s/deploy" /lab/deploy --bind "$s/.runtime" /lab/.runtime --bind "$s/home" /lab/home \
  --bind "$s/cache" /lab/cache --bind "$s/run" /lab/run --cap-drop ALL --clearenv \
  --setenv HOME /lab/home --setenv PATH /usr/bin:/bin --setenv LANG C.UTF-8 \
  --setenv XDG_CACHE_HOME /lab/cache --setenv XDG_RUNTIME_DIR /lab/run --chdir /lab \
  -- /rs/codex-proxy-rs >"$s/rs.log" 2>&1 &
rs_pid=$!
export LAB_RS_PID="$rs_pid"
ready=0
for _ in {1..450}; do
  if [[ "$(curl --noproxy '*' -s -o /dev/null -w '%{http_code}' --max-time 1 "$LAB_RS_URL/healthz" || true)" == 204 ]]; then
    ready=1; break
  fi
  kill -0 "$rs_pid" 2>/dev/null || break
  sleep .2
done
test "$ready" = 1 || { echo 'RS did not start in the private lab.' >&2; exit 1; }
"$python" "$here/rs_smoke.py" "$archive" B
cat "$s/relay-smoke-results.json"
