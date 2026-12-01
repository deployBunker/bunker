#!/usr/bin/env bash
set -u
ID=df-d4-census
KEY=/etc/bunkerd/ssh/$ID
# This is byte-for-byte the argv the daemon passes to sh -c (Go source
# internal/agent/tools_observation.go:37): backslash-quote and double-backslash
# survive Go's string literal and reach the remote shell verbatim.
CMD='for t in toolsd rg go; do if command -v \"$t\" >/dev/null 2>&1; then printf \"%s\tpresent\n\" \"$t\"; else printf \"%s\tabsent\n\" \"$t\"; fi; done'
echo "=== argv-literal"
printf '%s\n' "$CMD"
echo "=== daemon-shaped run"
ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=1 -i "$KEY" "bunker-$ID@localhost" sh -c "$CMD" >/tmp/census-daemon.out 2>/tmp/census-daemon.err
echo "rc=$?"
echo "--- stdout"; cat -A /tmp/census-daemon.out
echo "--- stderr"; cat /tmp/census-daemon.err
echo "=== plain-quoted equivalent run"
ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=1 -i "$KEY" "bunker-$ID@localhost" sh -c 'for t in toolsd rg go; do if command -v "$t" >/dev/null 2>&1; then printf "%s\tpresent\n" "$t"; else printf "%s\tabsent\n" "$t"; fi; done' >/tmp/census-plain.out 2>/tmp/census-plain.err
echo "rc=$?"
echo "--- stdout"; cat -A /tmp/census-plain.out
echo "--- stderr"; cat /tmp/census-plain.err
echo "=== local tool presence on the agent"
ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=1 -i "$KEY" "bunker-$ID@localhost" sh -c 'id; echo PATH=$PATH; ls -l /usr/local/go/bin/go /usr/bin/rg /usr/local/bin/toolsd 2>&1' >/tmp/census-env.out 2>/tmp/census-env.err
echo "rc=$?"
cat /tmp/census-env.out
cat /tmp/census-env.err
