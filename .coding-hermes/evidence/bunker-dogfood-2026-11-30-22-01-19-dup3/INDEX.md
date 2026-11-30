# Evidence — tick bunker-dogfood-2026-11-30-22-01-19, delivery 3 (records-only receipt)

Surface walked: `bunker connect SERVER_URL` (README Connect section; the one
documented surface no prior delivery of this tick touched). CLI built from
HEAD be640713 (`bunker 0.4.0`, commit `be64071`, go1.26.11) into the scratch
root; run on a scratch HOME so nothing outside the repo tree changed.

| file | what |
|---|---|
| `arms.log` | raw probe transcript (timestamps, `/usr/bin/time` lines, rc lines); tokens redacted |
| `probe.sh` | the exact staged probe script (reads tokens at runtime from the real config; mints nothing) |
| `binary.sha256` | sha256 of the HEAD-built CLI |

## Arms and outcomes (assertion lines, rc in arms.log)

1. Happy path: `bunker connect --name df-mvp http://100.115.67.116:18080 --token <fleet token>` → "Connected to bunker-mvp (0.2.1) / Agents: 4/50 / Server registered as df-mvp", `arm1-connect time=0.83 sec, rc=0`. Read-back `bunker status` (scratch HOME) prints the df-mvp server block (ONLINE). Config entry verified at `$SCRATCH/home/.config/bunker/config.yaml` (`df-mvp` present, `active_server: df-mvp`).
2. Negative control (wrong token): rc=1 "unauthenticated: invalid token", and `grep -c 'df-badtok'` in the scratch config = 0 — no registration on failure.
3. TLS TOFU pair against hermes-fleet-05 (https, self-signed): both arms (no `--tls`, and `--tls self-signed`) timed out on "dial tcp 100.74.27.22:10001: i/o timeout" (10.02s / 15.02s) — the target did not answer the TLS handshake at probe time. Disclosed as target-unavailability, NOT a product finding: the control pair is identical on both arms, so the refusal/pin behavior could not be exercised. Not re-probed on a substitute host this fire.

## Finding

DF-BUNKER-133 (P3): `connect --help` (internal/cli/connect.go:54, "saved to
~/.bunker/config.yaml") and README.md:639 ("The pin lives with the rest of the
server entry in ~/.bunker/config.yaml") name the legacy path, while the product
writes the registration to `${XDG_CONFIG_HOME:-~/.config}/bunker/config.yaml`
(internal/cli/paths.go GAP-181: XDG primary, legacy adopted read-alias), which
README.md:1641 and docs/backup-set.md:5,21 already document correctly.
