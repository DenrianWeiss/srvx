#!/bin/sh
# Requires TCP loopback and Unix sockets. Only use on a test user with no
# already running srvxd. All daemon data is temporary.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
bin=${SRVX_BUILD_DIR:-"$root/build"}
dir=$(mktemp -d /tmp/srvx-start.XXXXXXXX)
first=
second=
cleanup() {
    for pid in "$first" "$second"; do
        if [ -n "$pid" ]; then
            kill "$pid" 2>/dev/null || :
            wait "$pid" 2>/dev/null || :
        fi
    done
    rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

start() {
    name=$1
    shift
    "$bin/srvxd" --no-discovery --listen 127.0.0.1:0 --data-dir "$dir/$name" "$@" >"$dir/$name.log" 2>&1 &
    current=$!
    if [ "$name" = first ]; then first=$current; else second=$current; fi
    tries=0
    until "$bin/srvxctl" --endpoint "$dir/$name/srvx.sock" devices >/dev/null 2>&1; do
        tries=$((tries+1))
        if ! kill -0 "$current" 2>/dev/null || [ "$tries" -ge 50 ]; then cat "$dir/$name.log" >&2; exit 1; fi
        sleep .1
    done
}
reject() {
    expected=$1
    shift
    "$bin/srvxd" --no-discovery --listen 127.0.0.1:0 "$@" >"$dir/duplicate.log" 2>&1 &
    pid=$!
    tries=0
    while kill -0 "$pid" 2>/dev/null; do
        tries=$((tries+1))
        if [ "$tries" -ge 30 ]; then kill "$pid"; wait "$pid" || :; echo "duplicate did not exit" >&2; exit 1; fi
        sleep .1
    done
    if wait "$pid"; then echo "duplicate returned success" >&2; exit 1; fi
    grep -F "$expected" "$dir/duplicate.log"
}
start first
reject "already running" --data-dir "$dir/other"
test ! -e "$dir/other"
reject "already locked" --allow-multiple --data-dir "$dir/first"
reject "already in use" --allow-multiple --data-dir "$dir/other" --endpoint "$dir/first/srvx.sock"
start second --allow-multiple
kill -KILL "$first"
wait "$first" 2>/dev/null || :
first=
reject "already running" --data-dir "$dir/first"
kill "$second"
wait "$second"
second=
# Kernel locks are released even on SIGKILL. Recover the stale IPC pathname.
start first
echo "Instance checks passed"
