#!/bin/sh
# Supply the previous state.json-based srvxd executable as the only argument.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
bin=${SRVX_BUILD_DIR:-"$root/build"}
legacy=${1:?provide the state.json version of srvxd}
dir=$(mktemp -d /tmp/srvx-upgrade.XXXXXXXX)
daemon=
echo_pid=
stop() {
    if [ -n "$echo_pid" ]; then
        kill "$echo_pid" 2>/dev/null || :
        wait "$echo_pid" 2>/dev/null || :
        echo_pid=
    fi
    if [ -n "$daemon" ]; then
        kill "$daemon" 2>/dev/null || :
        wait "$daemon" 2>/dev/null || :
        daemon=
    fi
}
cleanup() { stop; rm -rf "$dir"; }
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
export SRVX_ENDPOINT="$dir/test.sock"
ctl() { "$bin/srvxctl" --endpoint "$SRVX_ENDPOINT" "$@"; }
start() {
    "$@" --data-dir "$dir/data" --endpoint "$SRVX_ENDPOINT" --listen 127.0.0.1:0 --no-discovery >"$dir/start.log" 2>&1 &
    daemon=$!
    count=0
    until ctl devices >/dev/null 2>&1; do
        count=$((count+1))
        if [ "$count" -ge 50 ] || ! kill -0 "$daemon" 2>/dev/null; then cat "$dir/start.log" >&2; exit 1; fi
        sleep .1
    done
}
verify_binding() {
    "$bin/srvxctl" echo echo old-workspace "$1" > "$dir/echo.log" 2>&1 &
    echo_pid=$!
    count=0
    until grep -qx "$(printf 'echo\t73')" "$dir/echo.log"; do
        count=$((count+1))
        if [ "$count" -ge 50 ] || ! kill -0 "$echo_pid" 2>/dev/null; then cat "$dir/echo.log" >&2; exit 1; fi
        sleep .1
    done
}
start "$legacy"
identity=$(ctl init | cut -f2)
test -n "$identity"
verify_binding 73
stop
cp "$dir/data/state.json" "$dir/before"
for run in 1 2; do
    start "$bin/srvxd" --allow-multiple
    test -s "$dir/data/state.db"
    test "$(ctl devices | cut -f1)" = "$identity"
    verify_binding 0
    stop
    cmp "$dir/before" "$dir/data/state.json"
done
echo "Upgrade preserved identity and service number across two starts"
