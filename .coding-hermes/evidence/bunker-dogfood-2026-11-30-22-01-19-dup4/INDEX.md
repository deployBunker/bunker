# Evidence: delivery 4 of tick bunker-dogfood-2026-11-30-22-01-19 — TLS TOFU clause

Delivery 4 re-verified delivery 3's one unverified clause: the TLS TOFU pair on
`bunker connect` against a self-signed endpoint. Product tree at HEAD `dbd55e0a`
is byte-identical to delivery 3's record tree, so this is a records-only fire
plus this one clause.

## Why the target was corrected

Delivery 3's target hermes-fleet-05 (`https://100.74.27.22:10001`) answered no
TLS handshake at 23:33Z (its arms died on dial timeout) and was still
unreachable at this fire's 23:38Z probe (`curl -sk -m 5` → rc=28, http_code
000). The clause failure is host availability, not product behavior. The
corrected target is `bunker-md-01` (`https://100.79.98.66:10001`), verified
answering TLS by `curl -sk -m 5` → `404`, `ssl_verify_result=18` (self-signed,
X509 depth-zero). Its saved pin in the real config dated 2026-11-12.

## What the arms prove

- Arm 3a (bare connect, no `--tls`): **loud refusal, rc=1, 0.16s** — x509
  self-signed/no-IP-SANs error + remediation naming the pin command and the
  `--tls-insecure` warning; no registration written (no `df-md01a` entry
  anywhere).
- Arm 3b (`connect --tls self-signed`): **full TOFU flow, rc=0, 0.39s** —
  fingerprint disclosed as `cert_pin`, SSH-host-key trust model, out-of-band
  verification instructions, connect succeeded and the pin was stored in the
  scratch XDG config. The banner names `.config/bunker/config.yaml`, which
  corroborates pending row `DF-BUNKER-133` (help/README still promise the
  legacy `~/.bunker` path).

## Rig disclosure

The first attempt of `probe.sh` omitted `export HOME="$SCRATCH/home"`, so the
3b registration + pin were written to the REAL `/home/kara/.config/bunker/
config.yaml` (`df-md01b` block). The block was removed and the file restored
before the clean rerun. The contaminating run independently re-confirmed that
connect writes the HOME-rooted XDG path (third corroboration of DF-BUNKER-133).
Script defect, not a product finding.

## File index

| file | bytes | sha256 |
|---|---|---|
| probe.sh | 2466 | ad5259f5da0adbcceefeddf9b70d3bbf2a7d16fd2239ce887967478d6c331de3 |
| arms4.log | 2828 | ca08e30c56ed70005054644392a6e45f6df5a4f369386d70c822cd5e91a360dc |
| binary.sha256 | sha256 of the HEAD-built CLI | (below) |

Binary: `bunker 0.4.0 / commit dbd55e0 / go1.26.11`, scratch
`/home/kara/.hermes/cache/scratch/df-connect-dup4/bunker`, sha256
`c88f6bf35e375dfc9a7f24f2786c06cb322267d5ef66b9edb383385cae01c6bd` — see
`binary.sha256` for the authoritative value.

## Observation kept, not filed

`bunker-md-01`'s daemon self-identifies as `bunker-drs-01` (connect output +
uptime 1,193,8xx s class consistent with drs-01's reported uptime in prior
entries). Likely a deployment naming mismatch (daemon hostname config vs lane
name). No user-facing contract is violated in these arms; recorded here for a
later fire to disambiguate.

No rows filed, no agent spawned, no board writes, no credential minted, no
visibility or permission change. Timing 0.16s / 0.39s — no PERF row.
