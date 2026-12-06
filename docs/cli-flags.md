# CLI flag reference

These are the Cobra-declared local flags for the five commands below. Defaults
are the values registered with Cobra, before any later fallback described in a
usage string. `""` means an empty string, `[]` an empty string array, and `—`
means no shorthand. Cobra also provides `-h, --help` (default `false`, usage
`help for <command>`) for each command. The inherited root flags are listed
separately at the end.

## mount

| Flag | Short | Default | Usage |
| --- | --- | --- | --- |
| `--server` | — | `""` | Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default) |
| `--ssh-key` | — | `""` | SSH private key path (default: ~/.bunker/keys/\<agent-id\>) |
| `--path` | — | `""` | Remote path inside the agent to mount (default: the agent's home) |
| `--expect-workspace` | — | `""` | Refuse to mount unless the resolved workspace matches this git remote (e.g. deployBunker/bunker) |
| `--sshfs-require-patched` | — | `false` | Refuse to mount (before any mount attempt) when the local sshfs is older than 3.7.6 or its version cannot be verified — CVE-2026-47187 / CVE-2026-48711. Default: warn and proceed |
| `--driver` | — | `auto` | FUSE transport for this mount: auto (use the io_uring transport when this host supports it, otherwise mount exactly as before), fuse (always the plain FUSE transport — the pre-MOUNT-008 behaviour, never probes the host), or fuse-iouring (require the io_uring transport; refuse with a named error when this host cannot provide it). This selects the FUSE TRANSPORT only — not the sshfs-vs-rclone mount driver, which comes from the agent's MountSpec |

## destroy

| Flag | Short | Default | Usage |
| --- | --- | --- | --- |
| `--server` | — | `""` | Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default) |
| `--force` | — | `false` | Kill the agent user's live processes (SIGTERM, then SIGKILL escalation) and destroy anyway — the kill-first exit hatch for a live_processes refusal; the home is still archived first |
| `--keep-key` | — | `false` | Keep the local SSH key (~/.bunker/keys/\<id\>) after destroy (key rotation) |
| `--archive` | — | `true` | Archive the agent home to the daemon's destroy_archive_dir before deletion (default). --archive=false deletes the home with NO copy — the per-destroy equivalent of destroy_home_policy: purge (see also --purge) |
| `--purge` | — | `false` | Shorthand for --archive=false: delete the home with NO archive and NO copy kept |
| `--timeout` | — | `0s` | Explicit client deadline for the destroy RPC (e.g. 45m). Default 0 derives it from the agent home's measured size (DF-BUNKER-81) so the client always outlives the daemon's archive; an explicit value replaces that derivation and skips the size probe. A deadline shorter than the daemon's archive budget cancels the archive and the daemon then refuses the destroy with the home retained |

## exec

| Flag | Short | Default | Usage |
| --- | --- | --- | --- |
| `--server` | — | `""` | Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default) |
| `--timeout` | — | `1800` | Command timeout in seconds |
| `--raw` | — | `false` | Bypass shell interpretation and pass command directly to execve |
| `--script` | — | `""` | Upload and execute a local script file |
| `--stdin` | — | `""` | Send this local file to the command's stdin ('-' reads bunker's own stdin) |
| `--base64` | — | `false` | Base64-encode the response so binary bytes survive text-only transports |
| `--exec-cap` | — | `0` | Max response bytes per direction (server default 512MiB; may only lower, never raise) |
| `--persistent` | — | `false` | Reuse a long-lived container per agent so caches, toolchains and installed packages survive between execs (image-backed agents only) |
| `--list-persistent` | — | `false` | List the agent's persistent containers and exit |
| `--cleanup-persistent` | — | `false` | Destroy the agent's persistent containers and exit |

## run

| Flag | Short | Default | Usage |
| --- | --- | --- | --- |
| `--server` | — | `""` | Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default) |
| `--timeout` | — | `1800` | Command timeout in seconds |
| `--detach` | — | `false` | Run as a persistent systemd transient unit |
| `--name` | — | `""` | Optional name suffix for the run unit |
| `--env` | — | `[]` | Environment variable in KEY=VALUE form (repeatable) |

## spawn

| Flag | Short | Default | Usage |
| --- | --- | --- | --- |
| `--server` | — | `""` | Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default) |
| `--agent-id` | — | `""` | Agent ID (auto-generated if empty; positional [agent-id] is an alias) |
| `--cpu` | — | `0` | CPU quota in cores (e.g. 2.0) |
| `--memory` | — | `0` | Memory limit in bytes |
| `--disk` | — | `0` | Per-file size cap in bytes (LimitFSIZE/RLIMIT_FSIZE — not a total-disk quota; 0 = no cap) |
| `--ttl` | — | `""` | Time-to-live (6h, 24h, 7d) |
| `--persist` | — | `false` | Spawn a PERSISTENT dev box (SURF-010 AC3): the TTL reaper never expires or destroys this agent — it survives daemon restarts and runs until you destroy it explicitly. Mutually exclusive with --ttl (refused) |
| `--network` | — | `""` | Network mode: cloudflare, tailscale, direct |
| `--trycloudflare` | — | `false` | Use anonymous TryCloudflare tunnel |
| `--domain` | — | `""` | Custom domain for Cloudflare tunnel |
| `--ssh-host` | — | `""` | SSH host shown in the bundle (default: hostname from server config URL) |
| `--image-spec` | — | `""` | JSON file with an image customization spec (base + apt/go/npm package adds) |
| `--tools-at-spawn` | — | `false` | Deliver the verb tools (toolsd, rg, gopls) onto the agent as part of spawn: the registry tools ride the image-spec carrier (the canonical delivered set is attached to the request when no --image-spec is given; a custom spec must BE the delivered set), toolsd is copied from a local static artifact when one exists, and every still-missing tool is pulled through its registry stage. The result is verified by re-probing the agent; a failed delivery FAILS the spawn loudly — the agent is reported as existing but NOT provisioned. Repair in place with 'bunker agent-tools \<agent-id\> --install' |
| `--preset` | — | `""` | Safety preset for this agent: open, standard, hardened (default: BUNKERD_SAFETY_PRESET, then the server's config, then the built-in default standard (GAP-117)) |
| `--mount-driver` | — | `""` | Mount driver for this agent (default: sshfs; an unknown name is refused by the server) |
| `--network-mode` | — | `""` | Network isolation mode for this agent: shared, systemd, procvis (default: BUNKERD_NETWORK_MODE, then the server's config, then shared). systemd = private network namespace (loopback only; NO outbound — image pulls fail in this mode). procvis = private /proc in the unit's mount namespace (hidepid=2 semantics; unit processes see only their own user's processes; does NOT cover SSH/exec sessions) |
| `--egress-mode` | — | `""` | Egress policy for this agent (GAP-134): open (unrestricted outbound; the default), allowlist (default-deny chain; only loopback, established connections and the server's agent.egress.allowlist destinations are accepted), none (deny-all except the control channel). Default: the server's agent.egress.mode config, then open. A failed rule installation fails the spawn — the agent is never left unenforced |
| `--toolchains` | — | `""` | Provision a build-toolchain CLASS onto the agent right after creation (SURF-009). Classes: minimal (python3 only — what an agent without the flag is), go (go + make), full (go + gcc + make + node + cargo). Bare --toolchains means full. Downloads are checksum-pinned into the agent's HOME (no root); a failed delivery is a warning, not a spawn failure. Check anytime with 'bunker toolchain-check \<agent-id\> --class \<class\>' |

## Inherited root flags

These flags are available on all five commands; they are not included in the
local-flag tables above.

| Flag | Short | Default | Usage |
| --- | --- | --- | --- |
| `--config` | — | `""` | CLI config file. Precedence: --config > $BUNKER_HOME/config.yaml > $HOME/.bunker/config.yaml. NOTE: 'bunker systemd install --config' means the DAEMON config and shadows this flag |
| `--daemon-config` | — | `""` | DAEMON config file for the local-file command defaults (audit --path, registry compact --path). Precedence: --daemon-config > $BUNKERD_CONFIG > /etc/bunkerd/config.yaml. An explicit --path on those commands always wins |
