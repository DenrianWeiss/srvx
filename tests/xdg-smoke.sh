#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
bin=${SRVX_BUILD_DIR:-"$root/build"}
dir=$(mktemp -d /tmp/srvx-xdg.XXXXXXXX)
pid=
stop() {
    if [ -n "$pid" ]; then
        kill "$pid" 2>/dev/null || :
        wait "$pid" || :
        pid=
    fi
}
cleanup() { stop; rm -rf "$dir"; }
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
export HOME="$dir" XDG_CONFIG_HOME="$dir/c" XDG_DATA_HOME="$dir/d" XDG_RUNTIME_DIR="$dir/r" XDG_CONFIG_DIRS="$dir/etc"
mkdir -p "$dir/c/srvx" "$dir/r"
chmod 700 "$dir/r"
echo 'name = "xdg-test"' > "$dir/c/srvx/srvx.toml"
case $(uname) in
    Darwin) old="$HOME/Library/Application Support/srvx" ;;
    *) old="$XDG_CONFIG_HOME/srvx"; chmod 700 "$old" ;;
esac
ctl() { "$bin/srvxctl" "$@"; }
start() {
    "$bin/srvxd" --no-discovery --allow-multiple --listen 127.0.0.1:0 "$@" >"$dir/log" 2>&1 &
    pid=$!
    count=0
    until ctl devices >/dev/null 2>&1; do
        count=$((count+1))
        if [ "$count" -ge 50 ] || ! kill -0 "$pid" 2>/dev/null; then cat "$dir/log" >&2; exit 1; fi
        sleep .1
    done
}
export SRVX_ENDPOINT="$dir/old.sock"
start --data-dir "$old" --endpoint "$SRVX_ENDPOINT"
id=$(ctl init | cut -f2)
test -n "$id"
stop
unset SRVX_ENDPOINT
cp "$old/state.db" "$dir/before"
start
test -S "$dir/r/srvx.sock"
test -s "$dir/d/srvx/state.db"
test "$(ctl devices | cut -f1)" = "$id"
ctl devices | grep -F xdg-test
stop
cmp "$old/state.db" "$dir/before"
unset XDG_RUNTIME_DIR
start
test -S "$dir/d/srvx/srvx.sock"
test "$(ctl devices | cut -f1)" = "$id"
stop
echo "XDG startup and migration passed"
