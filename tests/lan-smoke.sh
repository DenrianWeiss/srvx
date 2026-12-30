#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
bin=${SRVX_BUILD_DIR:-"$root/build"}
dir=$(mktemp -d /tmp/srvx-test.XXXXXXXX)
pids=""
cleanup() {
    result=$?
    if [ "$result" -ne 0 ]; then
        for logfile in "$dir"/*.log; do
            if [ -s "$logfile" ]; then echo "$logfile" >&2; cat "$logfile" >&2; fi
        done
    fi
    if [ -n "$pids" ]; then
        kill $pids 2>/dev/null || :
        wait $pids 2>/dev/null || :
    fi
    rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

ctl() {
    node=$1
    shift
    "$bin/srvxctl" --endpoint "$dir/$node.sock" "$@"
}

for node in A B C; do
    set --
    if [ "$node" = C ]; then set -- --no-quic; fi
    "$bin/srvxd" "$@" --allow-multiple --name "$node" --data-dir "$dir/$node" --endpoint "$dir/$node.sock" \
        --listen 127.0.0.1:0 --no-discovery > "$dir/$node.log" 2>&1 &
    pids="$pids $!"
done
for node in A B C; do
    count=0
    until ctl "$node" devices >/dev/null 2>&1; do
        count=$((count + 1))
        if [ "$count" -ge 10 ]; then cat "$dir/$node.log" >&2; exit 1; fi
        sleep 1
    done
done

init=$(ctl B init)
device_b=$(printf '%s\n' "$init" | cut -f2)
ctl A join "$(ctl B invite)"
ctl C join "$(ctl B invite)"
for node in A B C; do
    count=0
    until [ "$(ctl "$node" devices | wc -l | tr -d ' ')" = 3 ]; do
        count=$((count + 1))
        if [ "$count" -ge 10 ]; then printf '%s\n' "$node did not learn all three devices" >&2; exit 1; fi
        sleep 1
    done
done

"$bin/srvxctl" --endpoint "$dir/B.sock" echo echo lan-smoke 1 > "$dir/echo.log" 2>&1 &
pids="$pids $!"
count=0
until [ "$(ctl A services "$device_b")" = "$(printf 'echo\t1')" ]; do
    count=$((count + 1))
    if [ "$count" -ge 10 ]; then cat "$dir/echo.log" >&2; exit 1; fi
    sleep 1
done
export SRVX_TRACE=1
"$bin/srvxctl" --endpoint "$dir/A.sock" send "$device_b" echo 1 stream alpha > "$dir/alpha" 2>"$dir/a-stream.log" &
a=$!
servers="$pids"
pids="$pids $a"
"$bin/srvxctl" --endpoint "$dir/C.sock" send "$device_b" echo 1 datagram beta gamma > "$dir/beta" 2>"$dir/c-dgram.log" &
c=$!
pids="$pids $c"
wait "$a"
wait "$c"
pids="$servers"
[ "$(cat "$dir/alpha")" = alpha ]
[ "$(cat "$dir/beta")" = "$(printf 'beta\ngamma')" ]
grep -Fx "transport=quic" "$dir/a-stream.log"
grep -Fx "transport=tcp" "$dir/c-dgram.log"

# A and B both support QUIC, including datagrams larger than a single UDP packet.
payload=$(printf '%4096s' x | tr ' ' x)
ctl A send "$device_b" echo 1 datagram "" "$payload" > "$dir/dgram" 2>"$dir/a-dgram.log"
grep -Fx "transport=quic" "$dir/a-dgram.log"
printf '\n%s\n' "$payload" > "$dir/expected"
cmp "$dir/expected" "$dir/dgram"

# C listens only on TCP. A must fall back automatically when connecting to C.
device_c=$(ctl C devices | awk '$4 == "self" {print $1}')
"$bin/srvxctl" --endpoint "$dir/C.sock" echo fallback fallback 1 > "$dir/fallback.log" 2>&1 &
pids="$pids $!"
count=0
until [ "$(ctl A services "$device_c")" = "$(printf 'fallback\t1')" ]; do
    count=$((count+1))
    if [ "$count" -ge 10 ]; then cat "$dir/fallback.log" >&2; exit 1; fi
    sleep 1
done
ctl A send "$device_c" fallback 1 datagram "hello" "over TCP" > "$dir/tcp" 2>"$dir/fallback-client.log"
grep -Fx "transport=tcp" "$dir/fallback-client.log"
printf 'hello\nover TCP\n' > "$dir/expected"
cmp "$dir/expected" "$dir/tcp"
printf '%s\n' "Three-node QUIC and TCP fallback smoke test passed"
