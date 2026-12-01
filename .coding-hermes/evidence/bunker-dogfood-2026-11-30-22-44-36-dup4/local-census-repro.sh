#!/usr/bin/env bash
# Reproduce the exact command string the daemon hands to `sh -c`
# (internal/agent/tools_observation.go:37) on this host, no network involved.
CMD='for t in toolsd rg go; do if command -v \"$t\" >/dev/null 2>&1; then printf \"%s\tpresent\n\" \"$t\"; else printf \"%s\tabsent\n\" \"$t\"; fi; done'
echo "=== as daemon sends it"
printf '%s\n' "$CMD"
for shell in sh bash dash; do
  command -v "$shell" >/dev/null 2>&1 || { echo "$shell: not installed"; continue; }
  echo "=== $shell"
  "$shell" -c "$CMD" >/tmp/census-local-$shell.out 2>/tmp/census-local-$shell.err
  echo "rc=$?"
  echo "stdout:"; cat -A /tmp/census-local-$shell.out
  echo "stderr:"; cat /tmp/census-local-$shell.err
done
echo "=== well-quoted equivalent (no backslashes around quotes)"
for shell in sh bash dash; do
  command -v "$shell" >/dev/null 2>&1 || continue
  echo "=== $shell plain"
  "$shell" -c 'for t in toolsd rg go; do if command -v "$t" >/dev/null 2>&1; then printf "%s\tpresent\n" "$t"; else printf "%s\tabsent\n" "$t"; fi; done' >/tmp/census-plain-$shell.out 2>/tmp/census-plain-$shell.err
  echo "rc=$?"
  echo "stdout:"; cat -A /tmp/census-plain-$shell.out
  echo "stderr:"; cat /tmp/census-plain-$shell.err
done
