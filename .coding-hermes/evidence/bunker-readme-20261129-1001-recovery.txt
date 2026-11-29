PROBE_START 2026-11-29T10:40:07Z
ENV_TMPDIR=/mnt/ssd/tmp
ENV_HOME=/home/kara

### CMD: printf go_version=%s\n go version go1.26.11 linux/amd64
go_version=go version go1.26.11 linux/amd64
### RC: 0

### CMD: git rev-parse HEAD
f6202e3244cba925e41408f1edfb67eadc5abc03
### RC: 0

### CMD: git rev-parse origin/main
f6202e3244cba925e41408f1edfb67eadc5abc03
### RC: 0

### CMD: git status --porcelain
?? acceptance-README-025.txt
?? reasoning-README-025.txt
?? validate-baseline.txt
### RC: 0

### CMD: sha256sum README.md
0ff354ff41b776a9919c87a40acb1eab0bf3b9a4f1dea169fc3a7faa4f8af812  README.md
### RC: 0

### CMD: git cat-file -p origin/main:README.md
# Bunker — Multi-Agent Coding Platform

> Spin up isolated, resource-limited Linux environments with rootless Docker — each controlled through a single CLI or API call.

![Bunker](bunker-hero.png)

[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)
[![gRPC](https://img.shields.io/badge/gRPC-connect--go-4285F4)](https://connectrpc.com/)
[![Docker](https://img.shields.io/badge/Docker-rootless-2496ED?logo=docker)](https://docs.docker.com/engine/security/rootless/)

---

## What is Bunker?

Bunker is a **multi-agent hosting platform** — a daemon (`bunkerd`) that runs on a Linux host and a CLI (`bunker`) that controls it remotely. Each agent is a fully isolated Linux user with its own rootless Docker daemon, SSH access, resource limits, and optional public networking.

```
┌─────────────────────────────────────────────────────┐
│                    bunkerd                          │
│  ┌──────────┐  ┌──────────┐  ┌──────────┐         │
│  │ agent-a  │  │ agent-b  │  │ agent-c  │  ...50   │
│  │ user     │  │ user     │  │ user     │         │
│  │ dockerd  │  │ dockerd  │  │ dockerd  │         │
│  │ ports    │  │ ports    │  │ ports    │         │
│  └──────────┘  └──────────┘  └──────────┘         │
│         ↑ SSHFS mount / Docker tunnel              │
└─────────────────────────────────────────────────────┘
         │                      │
    ┌────┴────┐            ┌────┴────┐
    │ bunker  │            │ bunker  │
    │ CLI     │            │ CLI     │
    └─────────┘            └─────────┘
```

## Features

- **Isolated agents** — Each agent is a dedicated Linux user with its own home directory, SSH keypair, and rootless Docker daemon
- **Resource limits** — CPU, memory, process count, and open file limits enforced via cgroups (systemd user slice); an agent per-file size cap (`--disk`) is enforced via `RLIMIT_FSIZE`
- **SSHFS native mount** — Mount any agent's filesystem locally: `bunker mount <id> /mnt/agent`. What caps its throughput on a high-latency link — the socket-buffer ceiling, and why HTTP/2 walks straight into it — is in [docs/performance.md](docs/performance.md)

  > **The opt-in `bunker fs mount` (bunker-fs / WebDAV) publishes WHOLE FILES only**
  > **— and git cannot run on it (DF-BUNKER-100).** `cp FILE <mount>/path`,
  > `tee <mount>/path` and an editor save all land with a byte-identical
  > read-back; shell redirection onto a path that already exists (`>`, `>>`)
  > and any in-place edit are refused `EOPNOTSUPP` ("Operation not supported"),
  > and git — which chmods and renames lockfiles into place — dies with
  > `chmod on .git/config.lock failed: Operation not supported`, so a repo
  > cannot be worked in under the mount. Remedy: run git in the agent
  > (`bunker exec`) or clone there, and publish results as whole files; for a
  > git *question* with no working copy, use the mount's delegated verbs
  > (`bunker fs op`). The full contract is in the mount's own help and
  > [docs/mount-drivers.md](docs/mount-drivers.md) §4. The sshfs mount above
  > (`bunker mount`) is unaffected: it supports in-place writes.
- **Docker tunnel** — Forward the agent's Docker socket locally: `bunker tunnel <id>` → `docker -H localhost:2376 ps`
- **Multi-server** — One CLI, many `bunkerd` instances. Switch with `--server`
- **Scoped API keys** — Master tokens for admin, agent-scoped sub-keys for CI/CD
- **TTL expiry** — Agents auto-destroy after their time-to-live. Heartbeat to extend
- **Private /tmp per agent (requires host provisioning)** — on a fresh,
  unprovisioned host, agent SSH sessions still share the host `/tmp`.
  After the [required host setup](#provision-host-isolation-before-spawning),
  a matching current daemon provides private temporary directories
  (per-session `pam_namespace` instance; `PrivateTmp=yes` on the rootless
  dockerd and detached-run units), so no agent can read or collide with
  another agent's or root's temporary files. Cross-agent file exchange is
  strictly opt-in through one bounded directory (`/srv/bunker-share`, setgid to
  the agent group and NOT writable by it — mode 2750 — with a kernel-enforced
  per-agent size cap). Install the host half with
  `bunker host-provision --apply` (part of the released CLI); see
  [specs/agent-tmp-isolation.md](specs/agent-tmp-isolation.md).
  `bunker status` reports the /tmp policy a daemon ACTUALLY enforces
  (`private`, `HOST-SHARED` with a warning, or `not reported` for a daemon
  that predates capability reporting). The feature is VERSION-GATED: a
  daemon built from a tagged release before the isolation work reports
  `HOST-SHARED`/`not reported` even though these docs describe isolation —
  build and run a daemon from the same commit as the CLI.
  **Can one agent see another?** Start with the one-screen
  [security model](#can-one-agent-see-another-security-model).
- **Durable registry** — Agent lifecycle state (spawn/heartbeat/destroy) is an
  append-only JSONL log replayed at startup, so agents survive a `bunkerd`
  restart. Size-capped (5 MiB × 3 rotation), compactable offline with
  `bunker registry compact`, and reconciled against system users on boot
  (orphans destroyed or adopted). See [specs/agent-lifecycle.md](specs/agent-lifecycle.md)
- **Egress policy (safe default: open)** — Per-agent outbound network control (`allowlist`/`none` modes install a default-deny nftables/iptables chain keyed on the agent's uid; a failed install fails the spawn). See [docs/egress-policy.md](docs/egress-policy.md)
- **Networking** — Cloudflare tunnels (named or TryCloudflare), Tailscale mesh, or direct port ranges
- **gRPC + REST** — Dual protocol via connect-go, single binary
- **TLS/mTLS** — Self-signed, Let's Encrypt (certmagic), or mutual TLS
- **Container mode (planned)** — an opt-in spawn mode that runs the workload
  as a container on the agent's own rootless daemon; design in
  [specs/container-mode.md](specs/container-mode.md) (not implemented yet)

## Quick Start

### Run it locally (recommended first path)

Your own daemon on `localhost` is the shortest path to a working Bunker, and the
only path where **you** issue the token — nothing here depends on a token from
the maintainers or on the demo host being reachable. **The daemon must run as
root** — agent spawn creates Linux users (`useradd`) and systemd user slices
(`systemd-run`), which need root; running `bunkerd` as a non-root user fails
later at spawn time with `useradd: exit 1`. The steps are
self-contained; the sections below ([Prerequisites](#prerequisites), Install,
Configure, Run the daemon, Use the CLI) carry the full detail.

```bash
# 1. Get the source and build both binaries (see Install: make, or the
#    make-free go build pair if this host has no make)
git clone https://github.com/deployBunker/bunker.git
cd bunker
make build

# 2. Configure. The daemon's default config path is /etc/bunkerd/config.yaml
#    (cmd/bunkerd); set auth.token to a value you choose, and pass the same
#    value to the CLI. Extra keys fall back to the daemon defaults
#    (config.example.yaml / Configure below). For a token-free local daemon
#    set auth.enabled: false instead — the daemon then logs a loud
#    WARNING: AUTH DISABLED line and accepts unauthenticated requests.
#
#    tls.self_signed: true below makes the daemon generate its own certificate
#    on first start, so the CLI never has to disable verification.
sudo mkdir -p /etc/bunkerd
sudo tee /etc/bunkerd/config.yaml >/dev/null << 'EOF'
server:
  grpc_addr: "127.0.0.1:9090"
  rest_addr: "100.64.0.1:8080"   # the host's TAILNET address (tailscale ip -4) — what clients dial
auth:
  enabled: true
  token: "your-master-token-here"
tls:
  enabled: true
  self_signed: true
  cert_file: "/etc/bunkerd/tls/cert.pem"   # generated on first start if absent
  key_file: "/etc/bunkerd/tls/key.pem"
  hosts: ["localhost", "127.0.0.1", "100.64.0.1"]  # add the host/IP you connect to
EOF

# 3. Start the daemon as root (spawn needs root). Default ports: REST :8080,
#    gRPC :9090 — see the non-default-ports note below if they are taken.
sudo ./bunkerd --config /etc/bunkerd/config.yaml

# 4. In another terminal, point the CLI at it and check it is up. The first
#    connect PRINTS the certificate fingerprint and pins it; every later
#    command verifies against that pin (see TLS (trust on first use) below).
./bunker connect --tls self-signed https://100.64.0.1:8080 --token your-master-token-here --name bunker-host
./bunker status

# 5. First agent: spawn, run a command inside it, tear it down
#    (--server is required on mutating commands — see the binding note below)
./bunker spawn --server bunker-host --ttl 1h demo-agent
./bunker exec demo-agent --server bunker-host -- uname -a
./bunker destroy demo-agent --server bunker-host

# 6. REST probe (optional): the daemon also speaks JSON over HTTPS. /healthz is
#    unauthenticated by design; everything else needs the bearer token.
#    The -k flag is needed because the daemon uses a self-signed certificate
#    (tls.self_signed: true above); for production, use --cacert with your CA.
curl -skf https://100.64.0.1:8080/healthz
curl -sk https://100.64.0.1:8080/bunker.v1.Bunkerd/ServerInfo \
    -H 'Content-Type: application/json' -H 'Authorization: Bearer your-m...here' \
    -d '{}'
# Auth ordering on an RPC path is fixed, and it matters to a probe: a non-POST
# method returns 405, a POST whose Content-Type is neither application/json nor
# application/proto returns 415, and only then does auth run — an
# unauthenticated POST receives 401. The 405 and 415 legs stop before the auth
# interceptor, so they leave no audit record and no deny-sink entry: a probe
# rejected on method or media type is invisible in the audit trail.
```

The sample binds above keep `grpc_addr` on loopback while `rest_addr` is
the host's reachable tailnet address (the documentation placeholder
`100.64.0.1`; substitute your own `tailscale ip -4`), matching
`config.example.yaml`. `rest_addr` is what client registry entries
(`bunker connect http://<rest_addr>`) dial — a loopback-only REST bind is
the silent-unreachable class QA-BUNKER-74 swept. Neither bind is the bare
wildcard; on a host with a public interface choose the control-plane bind
deliberately — see [docs/threat-model.md](docs/threat-model.md) §9
(SEC-BUNKER-001) and the bind-discipline commentary in
`config.example.yaml` before widening it.

> **Server binding note:** mutating commands (`spawn`, `exec`, `destroy`,
> `cp`, `mount`, `deploy`, `tunnel`, `ssh`, `renew`, `run`, `start`, `stop`,
> `restart`, `keys`, `heartbeat`, `env`, `surface`) never fall back to the
> shared `bunker use` active default — pass `--server <alias>` or export
> `BUNKER_SESSION_TARGET=<alias>`. Read-only commands (`status`, `list`) do
> fall back to the active default and print which target they used.

What to expect on a fresh host:

- **Spawning needs a root daemon** — `bunker spawn` creates a Linux user
  (`useradd`) and a systemd user slice (`systemd-run`). A non-root daemon starts
  and answers the read-only RPCs (`status`, `list`, `info`), but spawn fails. The
  `bunker` CLI itself runs as any user.
- **The first spawn on a host is slow** — it installs rootless Docker into the
  agent's home (a ~93 MB download, 60-90s+) before dockerd is ready; later
  spawns take ~10s. See [Use the CLI](#use-the-cli).
- **Private `/tmp` is host provisioning, not a build step.** Building and
  starting the daemon do not install the host-side isolation; run
  [Provision host isolation before spawning](#provision-host-isolation-before-spawning)
  before putting isolation-sensitive workloads on the host.
- **A build from a tagged release predates some documented features.** Build CLI
  and daemon from the same checkout — see the freshness note under Install.

**Troubleshooting:** `useradd: exit 1` on a first spawn — the daemon is running
as a non-root user. Kill it and restart `bunkerd` under `sudo` (or as root):
spawn creates system users and needs root privileges to succeed.

### Or use the hosted demo (optional)

> **⚠️ Request-access only — no self-serve signup.** Demo tokens are
> provisioned on request by the [deployBunker](https://github.com/deployBunker)
> maintainers (GitHub issue or email; a human replies, so expect latency).
> There is no token endpoint, no signup form and no API key page in this repo —
> if you need a token today, use [Run it locally](#run-it-locally-recommended-first-path)
> above instead.

A public demo instance runs on **bunker-mvp** (`78.46.173.180`, gRPC :19090 / REST :18080) with auth enforced. Once a maintainer has issued you a token, try the platform without standing up your own root daemon:

```bash
# Install the CLI — one command, prebuilt (see Install):
#   curl -fsSL https://github.com/deployBunker/bunker/releases/latest/download/install.sh | sh
# …or, with a Go toolchain:
#   go install github.com/deployBunker/bunker/cmd/bunker@latest

# 1. Request a demo token from the maintainers (request-access only, see above)
# 2. Connect with your provisioned token:
bunker connect --name bunker-mvp http://78.46.173.180:18080 --token <your-demo-token>
bunker status
bunker spawn --server bunker-mvp --ttl 1h demo-agent
```

The demo is a shared, resource-limited sandbox (max 50 agents; per-agent CPU/memory caps and a per-file size cap, default 1h TTL) — **do not run production workloads on it**. Auth is enforced: every request needs a bearer token (`bunker connect --token`). Auth ordering on the REST surface is fixed — **405** for a non-POST method, then **415** for a POST whose `Content-Type` is neither `application/json` nor `application/proto`, and only then **401** for a POST carrying no valid credentials. The 405 and 415 legs never reach the auth interceptor, so they leave no audit record and no deny-sink entry: a malformed probe does not appear in the audit trail, only a well-formed unauthenticated POST does. See [docs/integration.md](docs/integration.md) for the full client-server protocol.

### Prerequisites

- Linux host (Ubuntu 24.04+ recommended). Prebuilt binaries are published for
  **linux/amd64** and **linux/arm64**; on anything else, build from source.
- **Root access on the host** — `bunkerd` must run as root. Agent spawn creates Linux users (`useradd`) and systemd user slices (`systemd-run`) for cgroup resource limits; both require root privileges. A non-root daemon starts and serves read-only endpoints (list, version, health), but `bunker spawn` fails with `useradd: Permission denied`. The `bunker` CLI itself can run as any user — it talks to the daemon over gRPC/REST.
- **A Go toolchain — source builds only.** The one-command install below
  downloads prebuilt binaries and needs no Go. `make build` and
  `make release-binaries` compile Go source, so they need Go 1.26.5+ (see
  `go.mod`) and refuse with instructions when it is missing instead of dying on
  `sh: 1: go: not found` (exit 127). How to get it:
  [Installing Go on a stock Debian/Ubuntu host](#installing-go-on-a-stock-debianubuntu-host).
- `make` — needed by the source path (`make build`). On a minimal host with only
  Go installed it fails immediately with `sh: 1: make: not found` (exit 127); use
  `./scripts/install.sh --build` or the bare `go build` pair in Install instead.
- Docker CE (for rootless support)
- `sshfs` (for mount command). Older sshfs (< 3.7.6) is vulnerable to
  CVE-2026-47187 / CVE-2026-48711; `bunker mount` warns and offers
  `--sshfs-require-patched`, and the installer can harden it opt-in via
  `sh install.sh --sshfs=source` (never touched by default).
- `cloudflared` (optional, for tunnels)

### Install

**Option 1 — one command (prebuilt release binaries; no Go, no `make`).** Every
release tag publishes `bunker` and `bunkerd` for linux/amd64 and linux/arm64,
plus a `SHA256SUMS` and this installer as release assets:

```bash
curl -fsSL https://github.com/deployBunker/bunker/releases/latest/download/install.sh | sh
```

The installer downloads both binaries for this platform, verifies each one
against the release's `SHA256SUMS` **before anything is written**, installs them
into `/usr/local/bin` (falling back to `$HOME/.local/bin` when that directory is
not writable — on such a host add the reported prefix to `PATH` before first
use: `export PATH="$HOME/.local/bin:$PATH"`), and finishes by
running `bunker --version`. It never runs `sudo` on its own: an unwritable
prefix is a message telling you what to do, not a silent escalation.

```bash
# Installer flags — `sh install.sh --help` prints the full text
sh install.sh --version v0.3.0           # pin a release tag instead of the latest
sh install.sh --from-dir ./dist          # install local binaries (offline/air-gapped)
sh install.sh --build                    # build from this checkout with go build
sh install.sh --dir "$HOME/.local/bin"   # choose the install prefix
sh install.sh --dry-run                  # print the plan, change nothing
sh install.sh --sshfs=source             # opt-in: build+install patched sshfs (default: sshfs untouched)
```

**Option 2 — build from source** (needs the Go toolchain and `make`):

```bash
git clone https://github.com/deployBunker/bunker.git
cd bunker
# Builds ./bunkerd and ./bunker with version info baked in (ldflags)
make build
```

#### Installing Go on a stock Debian/Ubuntu host

A stock Debian/Ubuntu cloud image ships `make` and `docker` but no Go, which is
why `make build` used to stop at `sh: 1: go: not found` (exit 127). Install the
official tarball into `/usr/local/go` — **not into `$HOME`**:

```bash
# 1. The tarball for this host: linux-amd64 (use linux-arm64 on arm64).
curl -fsSL https://go.dev/dl/go1.26.5.linux-amd64.tar.gz -o "$HOME/go-install.tgz"

# 2. Extract under /usr/local, NOT under $HOME: a tarball unpacked into $HOME
#    makes GOPATH == GOROOT and every go command then prints
#    "warning: both GOPATH and GOROOT are the same directory".
sudo rm -rf /usr/local/go
sudo tar -C /usr/local -xzf "$HOME/go-install.tgz"

# 3. Put it on PATH for this shell and for future logins.
export PATH=/usr/local/go/bin:$PATH
echo 'export PATH=/usr/local/go/bin:$PATH' >> ~/.profile

go version   # go1.26.5 linux/amd64
```

Then build — `make build`, or `./scripts/install.sh --build` on a host without
`make` (it applies the same ldflags version stamping and installs for you):

```bash
make build          # or: ./scripts/install.sh --build
./bunker --version
```

**Installing the built binaries:** `make install` places both binaries into
`$(PREFIX)/bin`, with `PREFIX` defaulting to `/usr/local` — that location needs
root, so run it under `sudo` yourself if that is where you want them, or pick a
prefix you can write to: `make install PREFIX="$HOME/.local"`. `DESTDIR` is
honored for staged packaging installs (`make install DESTDIR=/tmp/pkg`). On a
host where you have no root at all, `./scripts/install.sh` is the non-root
alternative: it installs prebuilt release binaries (or freshly built ones with
`--build`) and falls back to `$HOME/.local/bin` automatically when
`/usr/local/bin` is not writable.

> **Cold host: the first build downloads every Go module.** Expect several
> minutes on a fresh machine or an empty module cache; later builds take
> seconds. `./scripts/install.sh --build` is a complete substitute for
> `make build`: it stamps the same version/commit/build-date metadata and needs
> no `make`.

> **Prebuilt binaries come from GitHub Releases, not from git.** `bunker`,
> `bunkerd`, and `bin/` stay gitignored (GAP-036) so no checkout can carry a
> stale binary — and every release tag publishes the four cross-compiled
> binaries plus `SHA256SUMS` and `install.sh` as release assets, which is exactly
> what the one-command install above consumes. A clone has no `./bunker` until you
> build it (`make build`, or `./scripts/install.sh --build`); check either one
> with `./bunker --version` (cobra auto-flag, GAP-035) — `bunker version` prints
> the full commit/build metadata.

> **Freshness check — what the release assets and `@latest` both carry.** The
> newest release tag (`git describe --tags --abbrev=0`) is **v0.3.0**:
> `go install ...@latest`, the release binaries the installer downloads, and a
> build of that tag all carry that tag's surface — including the lifecycle
> commands (`stop`, `start`, `restart`) and the host-maintenance commands
> (`homes`, `linger`, `host-provision`). Commands that land after a release are
> listed under *Unreleased* in the [CHANGELOG](CHANGELOG.md) and need a build
> from this checkout (`make build`) until the next tag.
> A release asset or a tag build reports the tagged commit in `commit:` by
> design, so only a HEAD build's `commit:` equals the repo's
> `git rev-parse HEAD` — a `commit:` that does not match HEAD means you are
> running a release build.

### Configure

A ready-made example lives at `config.example.yaml` in the repo root:

```bash
cp config.example.yaml /etc/bunkerd/config.yaml
# edit /etc/bunkerd/config.yaml — set auth.token before first start
```

Or write the file directly:

```bash
cat > /etc/bunkerd/config.yaml << EOF
server:
  grpc_addr: "127.0.0.1:9090"
  rest_addr: "100.64.0.1:8080"   # the host's TAILNET address (tailscale ip -4) — what clients dial

agent:
  ssh_dir: /etc/bunkerd/ssh
  max_agents: 100
  default_cpu_quota: 2.0           # 2 CPU cores
  default_memory_bytes: 4294967296  # 4 GB
  default_disk_bytes: 21474836480   # 20 GiB PER-FILE cap (LimitFSIZE) — not a total-disk quota
  default_max_processes: 4096
  default_max_open_files: 65536
  default_max_docker_containers: 10  # spawn-time admission control only (see Resource Limits)
  port_range_start: 10000
  port_range_end: 19999
  port_range_per_agent: 100
  # Rootless installer cache (GAP-091): host-level cache of the rootless
  # Docker SETUP SCRIPT only — one ~9 KB file from get.docker.com/rootless,
  # named for its host + supply-chain pin. The ~90 MB docker-ce-rootless-extras
  # payload that script downloads is NOT cached here: the installer fetches it
  # inside each agent's home, so a fresh-agent spawn still pays that download.
  # What a cache hit saves is the script fetch, not the payload. Empty string
  # disables the cache (legacy uncached path). Env override:
  # BUNKER_ROOTLESS_INSTALLER_CACHE_DIR.
  rootless_installer_cache_dir: /var/cache/bunker/rootless-installer

auth:
  enabled: true
  token: "your-master-token-here"
EOF
```

As in `config.example.yaml`, `rest_addr` above is the host's reachable
tailnet address — shown as the documentation placeholder `100.64.0.1`
(substitute your own `tailscale ip -4`; that address is what client
registry entries dial, so a loopback REST bind is the silent-unreachable
class QA-BUNKER-74 swept). Neither bind is the bare wildcard; on a host
with a public interface choose the control-plane bind deliberately — see
[docs/threat-model.md](docs/threat-model.md) §9 (SEC-BUNKER-001) and the
bind-discipline commentary in `config.example.yaml` before widening it.

#### Control-plane secrets (GAP-129 / SEC-14)

Keeping `auth.token` / `auth.jwt_secret` inline in the YAML means every copy,
backup and reader of that file carries the credential. Both credentials can be
kept out of the config file instead, and each has three sources resolved in
this precedence order (highest last):

| Precedence | `auth.token` | `auth.jwt_secret` | Source |
|---|---|---|---|
| 1 (lowest) | `token:` inline | `jwt_secret:` inline | config file (legacy — warned at startup) |
| 2 | `token_file:` | `jwt_secret_file:` | a file path named in the config file |
| 3 (highest) | `BUNKER_AUTH_TOKEN_FILE` | `BUNKER_AUTH_JWT_SECRET_FILE` | a file path named in the environment |

```bash
# Root-only secrets location (dir 0700, file 0600). This default is the
# one the daemon uses for generated secrets; override with BUNKER_SECRETS_DIR.
sudo install -d -m 0700 -o "$USER" -g "$USER" ~/.config/bunkerd/secrets
printf '%s\n' "$(openssl rand -hex 32)" | sudo tee ~/.config/bunkerd/secrets/token >/dev/null
sudo chmod 600 ~/.config/bunkerd/secrets/token

# Point the daemon at it — nothing secret is written to the config file.
sudo systemctl edit --user bunkerd   # or an EnvironmentFile
#   Environment="BUNKER_AUTH_TOKEN_FILE=/home/you/.config/bunkerd/secrets/token"
```

Rules the daemon enforces:

- **A path that is set but unreadable is a hard startup error** (before any
  listener binds) — never a silent fallback to an inline value. An empty
  secret file is refused too, so a truncated file can never yield an empty
  credential.
- **The secrets directory is `0700` and each secret file `0600`.** Existing
  directories are tightened on write.
- **Legacy inline secrets still work and print a warning** naming the field
  and the file-based alternative.
- **`jwt_secret` is auto-generated on first boot** when auth is enabled, a
  static token exists, and no secret is configured: 32 crypto-random bytes
  (hex) persisted to `$BUNKER_SECRETS_DIR/jwt_secret` (default
  `~/.config/bunkerd/secrets/jwt_secret`) with mode 0600. It is **never
  rotated on restart** — an existing file (or a configured secret) is always
  reused, because agent API keys and issued JWTs are derived from it.
  Zero-downtime rotation of this secret at runtime is the `bunker key
  rotate` command (see [CLI Commands](#cli-commands)) with the RPC
  contract in [specs/api.md](specs/api.md) (RotateJWTSecret).

#### Safety presets (GAP-116/117)

Every agent spawn resolves one **safety preset** — a named bundle of containment
settings applied to the agent's user slice and its rootless-dockerd unit. The
resolved preset and the systemd knob set actually applied are shown by
`bunker info <agent-id>` (`Safety Preset:` / `Safety Knobs:`).

Precedence, first match wins: the per-spawn `--preset` flag (or
`SpawnAgentRequest.safety_preset` over REST/gRPC) beats `BUNKERD_SAFETY_PRESET`
in the environment, which beats the `safety.preset` config key, which beats the
built-in default `standard`.

```bash
# Per spawn (highest precedence)
bunker spawn build-1 --ttl 2h --preset hardened

# Daemon-wide, via the environment
#   Environment=BUNKERD_SAFETY_PRESET=hardened   (systemd unit)

# Daemon-wide, via the config file
#   safety:
#     preset: hardened
```

Tier names are `open`, `standard` (the shipped, built-in default: today's
five-knob baseline) and `hardened`; `open` and `hardened` are accepted names that
currently resolve to the same knob set as `standard`. An unknown name is a hard
error — the daemon refuses to start on a bad `safety.preset`, and a bad flag or
env name refuses the spawn. No source ever silently falls back. The full operator
guide, including the measured per-tier knob table and the override envelope, is
in [docs/presets/README.md](docs/presets/README.md); the config surface is in
[specs/configuration.md](specs/configuration.md).

#### Operators and RBAC (GAP-130)

Before GAP-130 every human and every automation shared the master token: one
all-powerful secret, no way to say who did what. An **operator identity** is a
named credential with an explicit role, so people and CI stop sharing the master
token and the audit trail names the actor (`op:<name>`) instead of `master`.

```bash
# All `bunker operator` verbs are part of the released CLI.

# An operator for a teammate: agent lifecycle, nothing else.
bunker operator create kelly --role operator
#   operator kelly created (role=operator)
#   <token>
#   # The token above is shown EXACTLY ONCE — the daemon stores only its SHA-256 hash.

# A machine identity for one agent: name IS the agent id.
bunker operator create agent-77 --role agent:self --ttl-seconds 2592000

# List and remove.
bunker operator list
bunker operator list --agent-id agent-77
bunker operator delete kelly
```

Roles, and what each may call on the Bunkerd RPC surface:

| Role | May do |
|---|---|
| *(no role — master token, master JWT, agent sub-key)* | Everything, exactly as before GAP-130. Full backward compatibility. |
| `admin` | Everything the master token can do, **including** creating/deleting operators and rotating the JWT secret. Provision sparingly. |
| `operator` | Agent lifecycle only: spawn, destroy, exec, run, list, get, metrics, stop/start/restart, renewal drift, agent-key retrieval. Operator management (`OperatorCreate/List/Delete`), key/secret lifecycle (`RotateJWTSecret/RevokeKey/KeyList`), audit query, and host-level `ServerInfo/ServerMetrics` are **denied** with `permission_denied`. The allow-list is closed: any future unclassified RPC is admin-only by default. |
| `agent:self` | One agent only — its own. The identity's name IS the agent id; the token carries that `agent_id`, so it is rejected by the master-only interceptor on the Bunkerd surface and admitted on the Agent service (`GetInfo`/`Metrics`/`Heartbeat`), where the existing ownership guards (claims agent id must equal the target agent) are the enforcement. |

The enforcement runs as a second interceptor **after** authentication and
**after** the audit interceptor, so an RBAC denial is itself authenticated and
hash-chained into the audit trail naming the operator who was denied. Operator
credentials ride the same validation path as every other credential (static
token → JWT → sub-key → operator registry, last), so they can never shadow a
legacy credential class; the registry is a durable `operators.jsonl` (0600,
under `<base_data_dir>/operators/`), so identities and deletions survive daemon
restarts. Tokens default to a 30-day TTL (`--ttl-seconds` to set another) and
expired identities stop validating but stay listed until deleted.

#### TLS: the secure path is the easy path (GAP-127)

A self-signed daemon is the normal way to run Bunker on a host you control: you
own the box, so you do not need a public CA — but you also must not turn
verification off. The CLI therefore **pins the certificate** instead, exactly
like SSH host keys:

```bash
# First connect: the certificate is observed over a REAL TLS handshake, its
# sha256 fingerprint is printed loudly, and it is stored on the server entry.
bunker connect --tls self-signed https://bunker-host:9090 --token <token>
#   ================= TRUST ON FIRST USE ================
#   You are about to trust the certificate presented by https://bunker-host:9090 …
#     fingerprint      sha256:1f9c…a3
#   …
#
# Every later command — status, list, spawn, exec, destroy — verifies the leaf
# against that pin. No command ever needs --tls-insecure again.
```

| What you are connecting to | Command |
|---|---|
| Self-signed daemon (default for a host you own) | `bunker connect --tls self-signed https://host:9090` |
| CA-signed certificate | `bunker connect --tls system https://host:9090` |
| Plain-HTTP loopback dev daemon | `bunker connect http://127.0.0.1:8080` |

The rules the CLI enforces:

- **A changed certificate is a loud refusal.** If the daemon is re-keyed (or
  something else answers on that address), the next command fails naming BOTH
  fingerprints and how to re-pin deliberately:
  `bunker connect --tls self-signed --accept-cert https://host:9090`. An
  unexpected certificate change is what a man-in-the-middle looks like, so it is
  never accepted silently.
- **No silent fallback to skipping verification.** A self-signed server with no
  pin, and no first-use mode, is refused with instructions — the CLI will not
  quietly turn `InsecureSkipVerify` on for you.
- **`cert_pin` + `tls_insecure` on one entry is refused as contradictory**, as
  is `--tls self-signed --tls-insecure` on one command line. **The pin always
  wins**: no flag, environment variable or acknowledgement unlocks skipping
  verification for a server that carries a pinned certificate.
- **`--tls-insecure` requires an explicit acknowledgement** and is never chosen
  for you. It is refused outright unless `BUNKER_ALLOW_TLS_INSECURE=1` is set
  in the environment for that invocation; when honored it prints a loud
  `INSECURE TLS SESSION` warning on stderr, and **the session declares itself
  unverified to the daemon**, which stamps every audit record it writes with
  `[TLS-UNVERIFIED]`. See [the risk below](#the-tls-insecure-knob-2026-09).
- **A pinned certificate must be inside its validity window.** An expired pin
  fails with the expiry date and the regeneration steps.

#### The `tls_insecure` knob (GAP-141)

`tls_insecure: true` (or `--tls-insecure`) turns off certificate verification
for the whole control plane: every RPC — spawn, exec, destroy, key retrieval —
is then sent to whoever answers on that address. An on-path attacker who can
answer there impersonates the daemon, harvests the master token, and issues
commands that the daemon will faithfully execute. It is the single most
dangerous setting in the CLI config, and it is now a two-key act:

```bash
# Refused: the knob alone is not a decision.
bunker connect --tls-insecure https://throwaway:9090
#  Error: refusing to skip TLS verification for "…": tls_insecure requires an
#  explicit acknowledgement.

# Honored: acknowledged in the environment, warned about on stderr, marked in
# the daemon's audit trail.
BUNKER_ALLOW_TLS_INSECURE=1 bunker connect --tls-insecure https://throwaway:9090
#  ============== INSECURE TLS SESSION ==============
#  Certificate verification is DISABLED for …
#  every RPC in this session is marked [TLS-UNVERIFIED] in the daemon's audit trail.
```

The rules:

- **No acknowledgement, no insecure session.** `BUNKER_ALLOW_TLS_INSECURE=1`
  (also accepts `true`/`yes`/`on`) is required on *every* invocation that would
  dial an insecure entry — `connect` and every later command — so a leftover
  `tls_insecure: true` in the config cannot silently downgrade a session in a
  script that never asked for one. This is an acknowledgement, not a grant: it
  proves the operator meant it, it does not make it safe.
- **A pinned certificate is never overridden.** If the entry has a `cert_pin`,
  an insecure dial is refused outright and the refusal says the pin wins. The
  remedy is to remove `tls_insecure` (keeping verification) or re-pin
  deliberately with `--tls self-signed --accept-cert`.
- **The session is marked in the audit trail.** The CLI sends the declaration
  header `X-Bunker-TLS-Unverified: 1` on every request of an insecure session;
  `bunkerd` stamps those records with `[TLS-UNVERIFIED]` in the record
  `summary` — the RPC record *and* the correlated `/command` exec record — so a
  reader of the trail can tell a session that checked its server from one that
  did not. (`X-Bunker-TLS-Unverified` is a client *claim*, not a proof: what is
  provable is that the record is hash-chained and cannot be rewritten after the
  fact. See [`docs/audit.md`](docs/audit.md#tls-verification-markers).)
- **Prefer pinning.** An insecure session is for a throwaway test host on a
  network you already control. Everything else is
  `bunker connect --tls self-signed https://host:9090`.

Verify the fingerprint out of band before trusting it (on the daemon host):

```bash
openssl x509 -in /etc/bunkerd/tls/cert.pem -noout -fingerprint -sha256
```

The pin lives with the rest of the server entry in `~/.bunker/config.yaml`:

```yaml
servers:
  bunker-host:
    name: bunker-host
    url: https://bunker-host:9090
    token: …
    tls_mode: self-signed
    cert_pin: "1f9c…a3"          # sha256 hex of the leaf certificate
    cert_pin_set_at: "2026-09-20T15:04:05Z"
    connected_at: "2026-09-20T15:04:05Z"
```

`--tls` / `cert_pin` / `tls_mode` / `cert_pin_set_at` are all optional: configs
written before this feature load unchanged, and an entry with none of them uses
the historical behavior. One recorded value now needs an extra step: an entry
with `tls_insecure: true` is refused until `BUNKER_ALLOW_TLS_INSECURE=1` is set
for the invocation (see [the `tls_insecure` knob](#the-tls_insecure-knob-2026-09)).

**Non-default ports** — `bunkerd` listens on `:9090` (gRPC) and `:8080` (REST)
by default. If those are already occupied on the host (a common scratch-host
collision), change `server.grpc_addr` / `server.rest_addr` in
`/etc/bunkerd/config.yaml` before starting the daemon:

```yaml
server:
  grpc_addr: ":19090"
  rest_addr: ":18080"
```

Then point the CLI at the new REST port when connecting — e.g.
`bunker connect http://bunker-host:18080 --token ...` (the public demo above
uses exactly these alternate ports).

**Multiple daemons on one host** — a second `bunkerd` on the same machine
shares the host's `bunker-*` user namespace and the durable registry
(`agent.registry.path`). At startup, reconciliation leaves agents whose
persisted ports fall outside that daemon's own pool untouched (logged as a
loud `skipping foreign orphan agent` warning) instead of destroying them —
but two daemons with OVERLAPPING port pools remain unsupported. Give each
instance its own `port_range_start`/`port_range_end` slice, its own
`agent.registry.path`, and destroy an agent from the daemon that owns it.

**Audit trail** — `bunkerd` writes an append-only JSONL audit log of every
authenticated RPC (one record per request; file mode `0600`; token values are
never written). It is on by default; configure it under `audit` in
`config.yaml` — `audit.enabled` (default `true`) and `audit.path` (default
`/var/log/bunkerd/audit.log`) — or via the `BUNKERD_AUDIT_ENABLED` /
`BUNKERD_AUDIT_PATH` env overrides. The log file is `0600` and **root-owned**,
so `bunker audit list` / `export` / `verify` / `status` against the local
log must run as root (e.g. via `sudo`); non-root users can instead query the
daemon remotely with `bunker audit list --server <alias>` /
`bunker audit export --server <alias>` (`status` is local-only, like
`verify`).

**Containment disclosure (optional, hidden by default)** — an operator can
make managed agents honestly disclose their sandbox. When
`containment.disclosure: true` (or `BUNKERD_CONTAINMENT_DISCLOSURE=true`,
which overrides the config file):

- every agent session (exec, exec --raw, exec --script, run --detach) gets
  the environment variable `BUNKER_SANDBOX=1`; and
- a strict allowlist of system-info probes (`uname`, `hostname`, `uptime`,
  `free`, `df`, `id`, `whoami`, `lsb_release`, and
  `cat /etc/os-release`) gets one self-describing marker line appended to
  its stdout:

  ```
  [bunker: managed sandbox environment — containment active]
  ```

Command exit codes are preserved exactly (including non-zero). Non-probe
commands are never modified, and with the flag off (the default) daemon
behavior is byte-identical to a build without the feature. Machine parsers
should tolerate the bracketed final marker line on disclosing servers.
See `specs/containment-disclosure.md` for the full semantics, allowlist
rules, and safety boundaries.

### Provision host isolation before spawning

**Required for private `/tmp`:** building or starting `bunkerd` does not install
its host-side SSH/PAM configuration. A fresh unprovisioned host leaves agent SSH
sessions sharing the host `/tmp`. Run these commands on the **daemon host**, as
root, from the checkout where `make build` produced both binaries. This is local
host administration, not an RPC to the server selected by `bunker connect`.

```bash
# Inspect the plan first; no host changes without --apply.
sudo ./bunker host-provision --daemon-binary "$(pwd)/bunkerd"
# After reviewing the plan, install the host-side boundary.
sudo ./bunker host-provision --daemon-binary "$(pwd)/bunkerd" --apply
# Inspect the resulting host configuration (add --json for automation).
sudo ./bunker host-provision --daemon-binary "$(pwd)/bunkerd" --status
```

Use the **same daemon binary** when starting the service below. For an installed
service, substitute its actual executable path in `--daemon-binary` (the default
is `/usr/local/bin/bunkerd`). Upgrade/restart an existing service before applying
new host isolation rules: an older daemon can create agents without the required
`bunker-agents` membership, and the fail-closed PAM rules then deny their SSH
sessions (including exec, cp and mount).

The current installer requires the daemon to prove the spawn-side isolation
grant by **reporting the `isolation-grant` capability** in its own version block
(printed by both `bunkerd --version` and `bunkerd version`):

```text
$ ./bunkerd --version
bunkerd 0.1.4
  commit:     923c4be
  built:      2026-09-18T23:46:15Z
  caps:       isolation-grant
  go version: go1.26.5
  platform:   linux/amd64
```

A daemon that does not report `caps: isolation-grant` is refused at **any**
version, because a version number cannot prove a capability: the newest release
tag predates the isolation implementation, and a plain `go build` reports the
package version whatever the tree contains — a binary built from a tagged
release self-reports that release's version (e.g. `0.1.4`) while carrying no
grant. The **0.1.4** version floor is a legacy minimum kept as a
secondary check (it still applies when the capability *is* reported) and is not a
capability guarantee. Build CLI and daemon from the same current checkout.
An absent, unreadable, timed-out or unparseable daemon version produces an
**UNKNOWN warning**, not proof of compatibility. Resolve that warning rather
than bypassing it with `--allow-daemon-skew`.

`host-provision --status` inspects static host configuration; it is not an
end-to-end SSH-session test. After starting/restarting the matching daemon and
connecting, run `bunker status` **before spawning**. Require the `/tmp:` line to
report `private`; `HOST-SHARED`, `unknown`, or `not reported` is not evidence of isolation.
Do not put isolation-sensitive workloads on that host until the setup and
running daemon agree. See [Agent isolation](#agent-isolation-tmp-and-cross-agent-exchange)
for the mechanisms and teardown precautions.

### Run the daemon

> **⚠️ `bunkerd` must run as root** — agent spawn calls `useradd`/`systemd-run` and fails with `useradd: Permission denied` under a non-root user. Run it directly as root (or via `sudo`, or as a systemd service under `User=root`):

```bash
sudo ./bunkerd --config /etc/bunkerd/config.yaml
```

**Running a non-root `bunkerd` alongside (or instead of) the root daemon.** A
daemon started as an ordinary user still boots and serves the read-only
endpoints (`status`, `list`, `info` — spawn fails: it needs `useradd`), but it
must NOT share the root daemon's state. The first thing it hits is the
jwt_secret: the defaults resolve secrets under
`agent.base_data_dir: /var/lib/bunkerd`, where the root daemon has persisted a
root-owned mode-0600 `secrets/jwt_secret`. Reading it fails, and startup
refuses fail-closed by design — a daemon must never generate a replacement
over a signing key it cannot read, since that would silently invalidate every
issued agent API key. `chmod`-ing the root daemon's secret is the one thing
NOT to do (it weakens the root deployment and still isn't yours to touch);
instead, give the non-root daemon a config of its own that repoints every
state key into a directory that user owns:

```yaml
agent:
  base_data_dir: /home/alice/bunkerd-state   # secrets/, instance id, API-key store
  registry:
    path: /home/alice/bunkerd-state/agents.jsonl   # defaults INDEPENDENTLY to /var/lib/bunkerd/agents.jsonl
audit:
  enabled: false                             # or set audit.path inside your own tree
```

Two details that bite if skipped: `agent.registry.path` does not follow
`agent.base_data_dir`, and an unwritable registry is a hard fail-before-listen
error (`agent registry unavailable`) — set both. And with TLS enabled, any
`tls.cert_file`/`key_file` paths from the example config must live in your own
tree too (or use `tls.self_signed: true` with your own paths). For the secrets
directory alone, `BUNKER_SECRETS_DIR=<dir>` is the narrow override (it wins
over every config key). The audit-log warning you may still see on such an
install is harmless: `audit.enabled` defaults to true with
`audit.path: /var/log/bunkerd/audit.log`, which a non-root user cannot write —
the daemon logs `audit logging disabled` once and keeps serving without a
local audit trail. Set `audit.enabled: false` to silence it deliberately, or
`audit.path` to route the trail into your own tree.

**Leaving `agent.registry.path` unset borrows another daemon's registry — refused at boot (DF-BUNKER-102).**
The independent default above cuts both ways: a daemon that sets its own
`agent.base_data_dir` but skips the `agent.registry.path` line still reads
`/var/lib/bunkerd/agents.jsonl` — the production daemon's registry. Such a
daemon replays every foreign agent and then reconciles them as its own (the
observed incident restored one agent and began destroying a live one within a
minute of boot). HEAD now refuses that boot: when `agent.base_data_dir` is NOT
the default, the registry still resolves inside `/var/lib/bunkerd`, and that
default tree already holds a registry file AND its `instance` identity file,
`bunkerd` exits before opening any state with
`refusing to start: ... Fix: set agent.registry.path to a path inside your own
agent.base_data_dir (e.g. <base>/agents.jsonl)`. The REQUIRED isolation set
for a scratch/second daemon on a shared host is therefore all four of:
`agent.base_data_dir` (its own state tree), `agent.registry.path` (inside that
tree), `audit.path` (default `/var/log/bunkerd/audit.log` — two daemons on one
audit chain corrupt it; or `audit.enabled: false`), and distinct listen ports.

To run `bunkerd` as a managed systemd service instead (auto-start on boot, logrotate, status via systemd), use the built-in helper:

```bash
bunker systemd install --binary /usr/local/bin/bunkerd --config /etc/bunkerd/config.yaml --user root
bunker systemd status
# teardown: bunker systemd uninstall
```

#### Daemon process contract

`bunkerd` reads `/etc/bunkerd/config.yaml` by default. Set `BUNKERD_CONFIG` to
use a different config file when starting the daemon; the environment override is
used when the config flag is left at its default. The equivalent flags are
`--config <path>` (or `-c <path>`), `--help` (or `-h`) for usage, and
`--version` (or `-v`) to print the daemon version. The positional `help` and
`version` commands provide the same help and version output without starting the
server.

The daemon handles `SIGINT` and `SIGTERM` by cancelling its run context, allowing
the server to shut down gracefully instead of being terminated immediately. For
boot-managed operation, install the systemd unit with `bunker systemd install`
as shown above.

<!-- ch:trace row=DOC-39 spec=none:board-row wave=bunker-foreman-2026-11-11-14-12-38#DOC-39 test=grep-docs-source doc=README.md evidence=local-acceptance witness=none:docs-only verdict=none:foreman-binds commit=none:worker memory=none:foreman-closeout -->

### Use the CLI

```bash
# Connect to a server. First connect to a self-signed daemon: the certificate
# fingerprint is printed and pinned, and every later command verifies against it.
bunker connect --tls self-signed https://bunker-host:9090 --token your-master-token-here

# (Plain-HTTP loopback is still the dev case, and needs no trust decision.)
#   bunker connect http://127.0.0.1:8080 --token your-master-token-here

# Create an agent with 2 CPUs and 4 GB RAM
# (mutating commands need --server <alias> or BUNKER_SESSION_TARGET — see the
# binding note under Run it locally; the same alias you registered with connect)
bunker spawn --server bunker-host --cpu 2.0 --memory 4294967296 --ttl 6h
# NOTE: the FIRST spawn on a host is slow. It installs rootless Docker into the
# agent's home (a ~93 MB download) and takes 60-90s+ before dockerd is ready.
# The CLI prints "Creating agent..." and waits under a 300s deadline, so a
# multi-minute first spawn is expected, not a hang. Later spawns reuse the
# server's cached tooling and return in ~10s.

# Create an agent with a customized image (GAP-064): package-add spec
cat > spec.json <<'EOF'
{
  "packages": [
    {"manager": "apt", "packages": ["jq", "curl"]},
    {"manager": "npm", "packages": ["typescript@5.6.3"]}
  ]
}
EOF
bunker spawn --server bunker-host --image-spec spec.json --ttl 6h
# Rejected specs (curl|sh, base-image swaps, unknown fields, ...) fail fast
# with invalid_argument and build nothing. Identical specs share one cached
# build per agent.
#
# A spec is a package-ADD, never an image replacement: the built image keeps
# the stock agent userland (git, the docker client, python3, make, jq,
# ca-certificates, and the Go toolchain since DF-BUNKER-52) — installed from
# the same apt archive as the base — and adds the spec's packages on top
# (DF-BUNKER-80).
#
# Delivered tool set for the remote-editing verbs (TOOLS-B2): a fresh stock
# agent has git and jq but NOT rg or a language server (GAP-092 measurement),
# so search has no working mode and `toolsd lsp check` has nothing to serve.
# The canonical remediation spec below delivers both through their package
# managers (apt pins + verifies ripgrep; go installs gopls onto the agent's
# PATH) — it is what `bunker agent-tools` prints when a probe finds them
# missing:
#   {"packages":[{"manager":"apt","packages":["ripgrep"]},{"manager":"go","packages":["golang.org/x/tools/gopls@latest"]}]}
#
# What an agent ends up with, per delivery path:
#   - plain spawn (no flags):     whatever the HOST's agent userland has.
#                                 Measured on bunker-las-03 (2026-11-12) inside
#                                 a plain-spawned agent: git, node, npm, python3,
#                                 pip3, docker present; rg, toolsd, go, make,
#                                 gcc and jq ABSENT. spawn installs nothing, so
#                                 this inventory is host-dependent — check it
#                                 with `bunker info <id>` ("Spawn Tools") or
#                                 probe it with `bunker agent-tools <id>`.
#   - --tools-at-spawn:           toolsd, rg, gopls (rg/gopls via an image that
#                                 keeps the stock layer + adds them, toolsd from
#                                 a local artifact or its registry stage); the
#                                 delivery is verified by re-probing, and a
#                                 failed delivery fails the spawn loudly.
#   - vendored copy on install:   toolsd            (bunker agent-tools --install)
#   - registry via install:       rg (apt archive), gopls (Go module proxy)
#                                 — same command, runtime delivery (DF-BUNKER-57)
#   - package-add (this spec):    rg (ripgrep), gopls (Go language server)
#                                 inside a built image. The IMAGE's stock apt
#                                 layer is git, docker.io, python3, make, jq,
#                                 ca-certificates and golang-go (DF-BUNKER-52/
#                                 80) — it is not what a plain spawn has.
#   - build toolchains (SURF-009): OPT-IN per spawn — `bunker spawn --toolchains[=CLASS]`
#                                 (minimal | go | full) or `bunker toolchain-check
#                                 <agent> --deliver --class <class>`. Classes require
#                                 python3 (minimal); + go, make (go); + gcc, node, cargo
#                                 (full). go/gcc/make come from the userland the host
#                                 already has; node and cargo are delivered into the
#                                 agent's own $HOME from their publishers' checksummed
#                                 artifacts (no root), ~750 MB per agent for the Rust
#                                 half. Check any agent with `bunker toolchain-check
#                                 <agent> --class <class>` (exit 1 names what is
#                                 missing) — see docs/provisioning.md

# List agents
bunker list

# Run a command inside the agent (including Docker)
bunker exec abc12345 --server bunker-host -- docker run --rm alpine echo hello

# Mount the agent's filesystem locally
bunker mount abc12345 --server bunker-host /mnt/my-agent

# Forward the agent's Docker socket
bunker tunnel abc12345 --server bunker-host
# In another terminal: DOCKER_HOST=tcp://localhost:2376 docker ps

# See agent details
bunker info abc12345

# Set / read agent environment variables (KEY=VALUE as one argument)
bunker env set abc12345 --server bunker-host KEY=VALUE
bunker env get abc12345 --server bunker-host KEY

# Extend TTL
bunker heartbeat abc12345 --server bunker-host

# Tear down (also deletes the client-local SSH key ~/.bunker/keys/abc12345)
bunker destroy abc12345 --server bunker-host
# Keep the local key for a spawn/destroy/spawn key-reuse cycle:
bunker destroy abc12345 --server bunker-host --keep-key
# Skip the home archive for this one destroy (the home is deleted with NO copy)
bunker destroy abc12345 --server bunker-host --archive=false
```

Pause, resume and recover an agent (see the freshness note under
Install):

```bash
# These are mutating commands: --server required (binding note above).
# Pause an agent without destroying it (frees CPU, keeps user/home/container/ports)
bunker stop abc12345 --server bunker-host

# Resume a stopped agent
bunker start abc12345 --server bunker-host

# Recover a wedged session: stop + start in one call, heartbeat TTL reset
bunker restart abc12345 --server bunker-host
```

> **`bunker heartbeat` extends the TTL, it never shortens it — and there is no
> duration flag.** The heartbeat request carries only the agent ID, so the
> daemon always applies its own default TTL (6h unless the daemon config sets
> `agent.default_ttl`). Every acknowledged heartbeat prints the resulting
> expiry plus the semantics:
>
> ```
> Heartbeat acknowledged for agent abc12345
> Expires at: 2026-09-17T21:00:00-05:00
> TTL: the agent's expiry was extended to the daemon's default TTL (6h unless the daemon config sets agent.default_ttl); an existing longer expiry is never shortened
> ```
>
> A 7d agent heartbeated here stays at its long expiry (a heartbeat must not
> reset it to 6h — a shorter expiry would destroy the agent on TTL expiry).

> **`bunker destroy` removes your local key.** Spawn saves the agent's private
> key to `~/.bunker/keys/<agent-id>` (fetched from the daemon via the
> master-gated `GetAgentKey` RPC — the spawn response itself no longer
> carries key material, GAP-128); destroy deletes it after a successful
> teardown (including the `not_found` path) unless `--keep-key` is passed. If
> you reuse keys across spawn/destroy cycles, pass `--keep-key`.

> **`bunker destroy` sizes its deadline from the home, and prints it.** Under
> the default policy the daemon archives the whole home before `userdel`, and
> that archive is the slow part of a destroy on a large home — so both the
> daemon's archive budget and the client deadline are derived from the home's
> measured size, and destroy prints `home <size>; archiving before delete,
> deadline <d>` before it sends the request (DF-BUNKER-81). The agent's own
> rootless docker data-root (`<home>/.local/share/docker`, i.e. container and
> overlay layers) is **excluded from every archive**: it is runtime state the
> daemon rebuilds on demand, not user data. `--archive=false` (or its
> shorthand `--purge`) **skips the archive for THIS destroy only** — the home
> is then deleted with NO copy anywhere, so use it when the archive is the
> blocker and the home's contents are expendable. It is a per-destroy choice:
> every other destroy, and the TTL reaper, still run under the configured
> `destroy_home_policy`.

> **A client deadline is not the daemon's verdict (DF-BUNKER-61).** When the
> CLI's own deadline expires, the daemon's teardown keeps running — so destroy
> re-lists the daemon's agents before it says anything: if the agent is gone it
> prints `Agent <id> destroyed — the daemon finished the teardown after the
> client's <d> deadline` and exits 0; if the agent is still listed it prints
> `Agent <id> NOT confirmed destroyed` with the re-check and `--timeout`
> instructions and exits non-zero. It never resends the destroy while one may be
> in flight (a second archive+`userdel` on the same home is the opposite of
> idempotent). If the size derivation is wrong for a home — or a failed size
> probe left the floor deadline — raise it explicitly:
> `bunker destroy abc12345 --timeout 45m`. `--timeout` replaces the derived
> deadline and skips the size probe; a deadline **shorter** than the daemon's
> archive budget cancels the archive, and the daemon then refuses the destroy
> with the home retained, so raise it rather than lower it.

> **`bunker stop` pauses an agent, it does not destroy it.** Stop returns the
> CPU (the agent's units and processes are stopped) while keeping everything
> that makes the agent itself: the Linux user, the home directory, the agent
> container and the allocated port range all survive, and the agent is listed
> with status `stopped`. `bunker start` re-arms it, and `bunker restart` stops
> and starts in one call to recover a wedged session — restarting also
> **resets the heartbeat expiry** to `now + agent.default_ttl` (6h unless
> configured) and prints the refreshed expiry. Stopping an already-stopped
> agent is a no-op, and stopping or starting an unknown agent exits non-zero
> with the server's `not found` message.
>
> While an agent is stopped, `bunker exec`, `bunker run` and `bunker heartbeat`
> against it fail with `CodeFailedPrecondition` and the message token
> `agent_stopped` (not `not_found`) — the agent exists, so start or restart it
> instead. A stopped agent still expires on its TTL like a running one, so a
> pause longer than its remaining TTL ends in TTL destruction.

> **Expiry timestamps are daemon-local, TTL math is UTC.** The `Expires:` line
> in the spawn bundle (and `bunker info` / `bunker heartbeat` output) is
> printed in the **daemon host's local timezone** with its offset, e.g.
> `2026-09-14T15:00:00-05:00`, while TTL durations (`--ttl`) are computed in
> UTC. A correct 6h TTL therefore shows as a local-time timestamp exactly 6h
> ahead of the daemon host's current local time — it is not a UTC clock
> reading, even though the wall-clock hour may differ from UTC by the offset.

## Architecture

```
                   gRPC + REST (connect-go)
  ┌──────────┐ ◄──────────────────────────► ┌──────────┐
  │  bunker   │                              │ bunkerd  │
  │   CLI     │    HTTP/2, JSON + Proto      │  daemon  │
  │  (cobra)  │                              │          │
  └──────────┘                              └────┬─────┘
                                                  │
                    ┌─────────────────────────────┼──────────────────┐
                    │                             │                  │
               ┌────▼─────┐              ┌───────▼───────┐   ┌──────▼──────┐
               │  Agent    │              │    Agent      │   │   Agent     │
               │  Manager  │              │   (Linux user) │   │  (Linux     │
               │           │              │   dockerd     │   │   user)     │
               └───────────┘              └───────────────┘   └─────────────┘
                    │
          ┌─────────┼─────────┐
          │         │         │
     user.slice   TTL       Port
     cgroups     reaper    allocator
```

### Services

| Service | Protocol | RPCs |
|---------|----------|------|
| `Bunkerd` | gRPC + REST | `ServerInfo`, `ServerMetrics`, `SpawnAgent`, `RenewalDriftReport`, `DestroyAgent`, `StopAgent`, `StartAgent`, `RestartAgent`, `ListAgents`, `GetAgent`, `GetAgentKey`, `AgentMetrics`, `ExecAgent`, `RunAgent`, `HeartbeatAgent`, `QueryAudit`, `RotateJWTSecret`, `RevokeKey`, `KeyList` |
| `Agent` | gRPC + REST (scoped) | `GetInfo`, `Metrics`, `Heartbeat` |

The REST surface is **POST-only** (connect-go, mounted without `WithHTTPGet`):
every method is `POST /bunker.v1.Bunkerd/<Rpc>` (or `/bunker.v1.Agent/<Rpc>`).
Auth ordering is fixed and every leg is observable from the status code alone:

1. **405** — any HTTP method other than POST never reaches the handler
   (the response carries `Allow: POST`).
2. **415** — a POST whose `Content-Type` is neither `application/json` nor
   `application/proto` is refused during content negotiation, before the
   request is decoded.
3. **401** — a well-formed POST with no valid credentials. The auth
   interceptor runs on this path only, so `401` is the *last* gate, not the
   first: a `GET` is `405`, and a `POST` with a `text/plain` body is `415`,
   whatever the `Authorization` header says. (A source that keeps failing at
   this leg is throttled and answers `503 unavailable` — same leg, SEC-15.)

A POST that clears both earlier legs but whose body does not decode (bad JSON,
invalid proto wire bytes, zero-length JSON) answers `400 invalid_argument` from
the decode step — measured with and without a token, the decode error wins, so
it too precedes the auth interceptor.

Only the third leg reaches the auth interceptor. The 405, 415 and 400 decode
legs stop before it, so they leave **no audit record and no deny-sink entry** —
a probe rejected on method, media type or body shape is invisible in the audit
trail, and only a well-formed unauthenticated POST appears there. Request
fields use proto snake_case names (`agent_id`, not `id`). Full request/response
shapes are in [specs/api.md](specs/api.md).

## Resource Limits

All limits except the container count are enforced at **two levels** (the
container count is spawn-time admission control — see below):

| Level | Mechanism | Scope |
|-------|-----------|-------|
| User slice | systemd drop-in (`user-<UID>.slice.d/50-bunker.conf`) | All processes running as the agent user |
| Docker unit | `systemd-run --system --property=CPUQuota=...` | The dockerd process and its containers |

| Limit | Config key | CLI flag | Default |
|-------|-----------|----------|---------|
| CPU | `agent.default_cpu_quota` | `--cpu` | 2.0 cores |
| Memory | `agent.default_memory_bytes` | `--memory` | 4 GB |
| Per-file size | `agent.default_disk_bytes` | `--disk` | 20 GiB |
| Processes | `agent.default_max_processes` | — | 4096 |
| Open files | `agent.default_max_open_files` | — | 65536 |
| Docker containers (spawn-time admission only) | `agent.default_max_docker_containers` | — | 10 |

`agent.default_disk_bytes` is a **per-file size cap, not a total-disk quota**
(DF-BUNKER-54). It reaches the host as systemd `LimitFSIZE` (i.e. `RLIMIT_FSIZE`),
which bounds the size of any **single file** the agent writes — nothing counts
the agent's aggregate on-disk usage, so an agent can occupy far more than the
configured number in total as long as no individual file exceeds it. Real
total-disk enforcement (per-user filesystem quotas) is **not implemented**
(GAP-161). `bunker list` / `bunker info` therefore label this number
`Max File Size` and never print a used-vs-cap percentage. A finite value also
makes .NET apps that `ftruncate` a large sparse file at first boot crash-loop
(`EFBIG` → `SIGXFSZ`), so `0` (off) is the documented-good configuration — see
[specs/safety-presets.md](specs/safety-presets.md) and
[internal/agent/SKILL.md](internal/agent/SKILL.md).

`agent.default_max_docker_containers` is **spawn-time admission control, not a
runtime cap** (REV-BUNKER-009). When an agent is spawned, bunkerd counts the
*running* containers already hosted by the agent's rootless dockerd
(`docker ps -q`) and refuses the spawn when that count is at or above the
limit. Nothing else enforces a container count — systemd exposes no per-user
container property and docker's daemon has no such setting — so this check is
the only enforcement point (see the container-cap stage in
`internal/agent/manager_spawn.go`). Two consequences: **post-spawn container
creation is not enforced** — a running agent owns its rootless dockerd and can
start unlimited additional containers — and **stopped containers are not
counted** even at spawn time. Setting the value to `0` disables the check.

`bunker metrics <id>` reads the agent's own cgroup slice; when that slice is
unreadable (e.g. a dead agent user) it falls back to **host-level** values and
prints an explicit `NOTE: host-level fallback` line, and the wire response sets
`host_level_fallback` (proto field 10). Treat those numbers as host figures, not
the agent's.

### Did the agent hit its ceiling? (resource events)

Usage is not the same question as *"did it hit the limit?"*. The kernel answers
the second one in the agent's cgroup — `memory.events` and `pids.events` — and
the `resource-events` verb surfaces it, together
with the observed peaks:

```bash
bunker resource-events abc12345            # memory.events + pids.events + peaks
```

Every counter is **cumulative since the agent's cgroup was created** (an event
count, not a rate): `max` counts the times usage reached `memory.max`, `oom`
the times the cgroup entered OOM, `oom_kill` the times the kernel killed a
process inside it, and `pids.max` the times a fork was refused. A non-zero
`oom_kill` means the agent's workload was shot, which `bunker metrics` alone
cannot tell you. `bunker metrics <id>` now prints a one-line
`Ceiling events:` summary too.

Two honesty rules are built into the surface, because a zero here is easy to
misread:

* **Unavailable is not clean.** When the counters cannot be read (a destroyed
  agent, a deleted agent user, a pre-GAP-121 daemon) the output says
  `UNAVAILABLE`/`NOT REPORTED` and states that nothing was measured — it never
  renders an unmeasured zero as "no ceiling was ever hit". A **stopped** agent
  is not in that list: stop keeps the agent's user and its user slice, so its
  counters stay readable while paused.
* **The peak carries its source.** Peaks come from the kernel
  (`memory.peak`, kernel ≥ 5.19; `pids.peak`, kernel ≥ 6.1) when it exposes
  them. Otherwise the daemon samples usage itself and the value is labelled
  `daemon-observed, a LOWER BOUND` — usage between two samples is invisible,
  and the daemon's peak is lost across a restart.

Full reference: [docs/resource-events.md](docs/resource-events.md).

## Can one agent see another? (security model)

**Short answer: no — not by default.** Each Bunker agent is a separate thing
from every other agent on the same host:

| Guarantee | What separates two agents | Proof pointer |
|-----------|---------------------------|---------------|
| Per-user Linux account | Each agent is its own OS user (`bunker-<id>`) with its own home, SSH keypair, and uid — file ownership stops cross-agent reads | [specs/agent-lifecycle.md](specs/agent-lifecycle.md) |
| Rootless dockerd | Each agent runs its own unprivileged Docker daemon (userns-mapped, no root) — no shared container engine, no root containers | [specs/agent-lifecycle.md](specs/agent-lifecycle.md) |
| cgroup caps | CPU / memory / process / fd limits enforced per agent via its systemd slice; a runaway agent cannot exhaust the host for the others | [specs/agent-lifecycle.md](specs/agent-lifecycle.md), [README → Resource Limits](#resource-limits) |
| Private `/tmp` (needs host provisioning) | `pam_namespace` gives each agent SSH session its own `/tmp` (rootless dockerd units: `PrivateTmp=yes`); the scope is **per-session**, and only after `bunker host-provision --apply` + `isolation-grant` daemon + `bunker status` reports `private` | [specs/agent-tmp-isolation.md](specs/agent-tmp-isolation.md) |
| No cross-agent exchange outside one directory | Agents share nothing by default; the only sanctioned exchange point is the root-owned, setgid, per-agent-capped `/srv/bunker-share` (mode 2750) — always opt-in | [specs/agent-tmp-isolation.md](specs/agent-tmp-isolation.md) |
| TTL auto-destroy | Agents are destroyed at their TTL (heartbeat extends); no agent outlives its window | [specs/agent-lifecycle.md](specs/agent-lifecycle.md) |

**Honest limits:** private `/tmp` is host-provisioned and per-session (an
unprovisioned host shares the host `/tmp`), the daemon needs root, and the
kernel is shared — userns/rootless is defence-in-depth, not a hypervisor.
Details: [Agent isolation](#agent-isolation-tmp-and-cross-agent-exchange),
[docs/threat-model.md](docs/threat-model.md).

## Agent isolation (`/tmp` and cross-agent exchange)

After [host provisioning](#provision-host-isolation-before-spawning) and starting
a matching current daemon, agent execution paths have an **enforced private
`/tmp`**. This is not automatic on a fresh host: unprovisioned SSH sessions
share the host `/tmp`.

| Execution path | Mechanism | Scope of the private `/tmp` |
|----------------|-----------|-----------------------------|
| `bunker exec`, `bunker ssh`, scp (`cp`/`deploy`), sshfs (`mount`), docker SSH transport | `pam_namespace` per SSH session | the session, persistent per agent |
| rootless dockerd, `bunker run --detach` | `PrivateTmp=yes` on the transient unit | the unit (and its containers) |

The sshd half is **scoped to agent-named sessions** (the reserved `bunker-*`
username pattern) and **fails closed**, so it is an agent boundary and not a
host-wide policy. Bunker installs this marked session block:

```
session    [success=2 auth_err=ignore default=die]    pam_succeed_if.so quiet user !~ bunker-*
session    [success=ignore default=die]               pam_exec.so quiet /usr/lib/bunker/pam-tmp-guard verify bunker-agents
session    required                                   pam_namespace.so
```

The classifier keys on the NAME (not on group state, so a deleted group cannot
turn an agent session into an operator session); a non-agent session jumps over
all three modules and keeps the host's own `/tmp`. An agent session must then
pass the root-owned `pam_exec` precondition — the exact Bunker `/tmp` rule, the
agent group **and** the membership, the instance parent, and its whole trust
chain (root-owned, non-writable helper directory → root-owned sha256 manifest →
the helper's own bytes) — before `pam_namespace` runs. Any failure (missing
helper, missing or wrong or malformed drop-in, missing group, lost membership,
writable helper directory or manifest) **denies** the session instead of
silently continuing with the shared `/tmp`; the module line also carries no
`ignore_config_error`, which would make it skip a broken config. `--status`
(`--json`) inspects the static host properties used by the helper. It does not
execute a live agent session or prove each agent's membership; use it together
with the connected daemon's status and live session verification.

`bunker status` shows the /tmp policy the connected daemon enforces, per
server: `private` when the per-session `pam_namespace` instance is provisioned
and enforced, `HOST-SHARED` (with a prominent warning) when agent sessions see
the host `/tmp`, `unknown` when the state cannot be verified (e.g. the daemon
is not root), and `not reported` when the daemon predates capability
reporting. The isolation feature is **capability-gated**: the daemon must
report the `isolation-grant` capability — do not infer isolation from a
version number alone. Daemons that predate capability reporting never report
it, so build and run a daemon from the same current
checkout as the CLI.

`bunker status` also reports the daemon's **residue inventory**: orphan users,
orphan homes, orphan keys and stale `systemd` linger entries — host state left
behind by agents the daemon no longer knows about (a spawn cancelled past the
request deadline, a rollback that could not finish, a crashed daemon). The
counts are probed from the host itself, never from a bookkeeping counter, and
the line reads `not reported` for a daemon that predates the probe — a missing
line is never a clean host. `Residue:` showing counts while `Agents: 0/N` shows
nothing registered is the leak fingerprint: check the daemon's
`/var/lib/bunkerd/spawn-failures.jsonl` breadcrumb journal, remove the leftover
state, and only then spawn again. Two of those planes have a local-only
maintenance command — run them on the daemon host, as root: `bunker homes`
reports every `/home/bunker-*` entry as STALE (its user no longer exists) or
KEPT (its user still exists) with the stale set's on-disk size, and
`bunker homes prune` removes exactly the stale ones — never a home whose user
still exists, never an entry that does not match `bunker-*`, and nothing at all
after an inconclusive user lookup (fail-closed); `bunker linger prune` does the
same for the stale `systemd` linger entries. Take `--dry-run` first.
`bunker reap` is the
one-pass form of all of them: it scans the rootlesskit
AppArmor profiles (`/etc/apparmor.d/home.bunker-*.bin.rootlesskit`), the agent
homes, the linger entries AND the per-agent runtime directories
(`/run/bunker/<id>`, which no destroy ever revisits when the destroy itself
never ran), reports per class how many entries it would remove, and with
`--apply` deletes exactly the entries whose user no longer exists — a live
user's state and any entry outside the managed naming pattern are never
touched. `Probe: partial` line means at least one plane could not be read
(usually a daemon that is not root), so the counts are a lower bound rather
than zero.

Follow the [Quick Start provisioning sequence](#provision-host-isolation-before-spawning)
on the daemon host. The installer is idempotent and does not touch `/etc/fstab`.
It changes host SSH/PAM configuration, so review its plan before applying it.

**Teardown only — do not run this as part of installation:**

```bash
sudo ./bunker host-provision --daemon-binary "$(pwd)/bunkerd" --uninstall --apply
```

Uninstall removes the Bunker-managed host configuration and returns agent SSH
sessions to shared `/tmp`. Do not hand-delete only the namespace drop-in: the
remaining fail-closed PAM precondition can deny all `bunker-*` SSH sessions.

Cross-agent file exchange is **opt-in and explicitly bounded**: the only
sanctioned shared location is `/srv/bunker-share`, whose root is root-owned,
setgid to the agent group `bunker-agents` and NOT writable by it or by the world
(mode `2750` — so an agent cannot create a plain, uncapped entry beside the
capped directories), and where the daemon creates one directory per agent with
the setgid bit set to the agent group and a kernel-enforced per-agent size cap
(a tmpfs — writes past the cap fail with `ENOSPC` instead of filling the host).
If the bounded filesystem cannot be mounted, the directory is not created at
all; there is no unbounded fallback.
Agent-group membership itself is granted to every agent at spawn regardless of
that toggle — the membership is what the fail-closed precondition verifies, not
a feature of the exchange directory.

```bash
# agent A hands a file to agent B
bunker exec a -- sh -c 'cp build.tar /srv/bunker-share/a/build.tar'
bunker exec b -- cp /srv/bunker-share/a/build.tar ./build.tar
```

Defaults, limits and the exact verification steps are in
[specs/agent-tmp-isolation.md](specs/agent-tmp-isolation.md).

## CLI Commands

Commands in the newest release tag (`git describe --tags --abbrev=0` → **v0.3.0**)
— these are what `go install github.com/deployBunker/bunker/cmd/bunker@latest`
gives you:

```
bunker connect     Register a bunkerd server (--tls self-signed pins the daemon's
                   certificate on first use; --accept-cert re-pins deliberately)
bunker use         Select the active server
bunker status      Show server status (CPU/memory/disk/uptime)
bunker spawn       Create a new agent (--image-spec <file> for package-add image customization)
bunker list        List agents
bunker info        Show agent details
bunker env         Manage agent environment variables
bunker exec        Run a command inside an agent
bunker run         Run a command in an agent's environment (with --detach for background)
bunker mount       Mount agent filesystem via SSHFS
bunker tunnel      Forward agent Docker socket
bunker ssh         Open an interactive SSH session into an agent
bunker cp          Copy a file into an agent's environment (push-only; see
                   "Pulling files" below)
bunker deploy      Deploy a directory into an agent's environment
bunker systemd     Manage the bunkerd systemd service (install/uninstall/status)
bunker metrics     Show resource usage
bunker heartbeat   Extend agent TTL
bunker destroy     Tear down an agent (removes the local key unless --keep-key)
bunker audit       Inspect the audit trail (verify / list / export / status — see docs/audit.md)
bunker registry    Maintain the durable agent registry (compact)
bunker version     Print version/commit/build metadata (also --version)
bunker stop        Pause an agent without destroying it (start/restart resume it)
bunker start       Resume a stopped agent
bunker restart     Stop + start in one call and reset the heartbeat TTL
bunker resource-events  Show an agent's resource-ceiling events and observed peaks
                   (memory.events / pids.events — see docs/resource-events.md)
                   Usage: resource-events <agent-id>   Flag: --server
bunker renew       Renew an agent under its STABLE identity (destroy + re-spawn the
                   same id; refuses without --agent-id — see docs/renewal.md)
bunker homes       Inspect orphaned agent home directories (prune removes the stale ones)
bunker linger      Inspect the systemd linger directory (prune removes the stale entries)
bunker reap        One-pass residue scan: orphan AppArmor profiles, agent homes,
                   linger entries AND /run/bunker/<id> runtime dirs — dry run by
                   default, --apply removes (owner decision; never a live user's state)
bunker umount      Unmount a mountpoint (idempotent, clears stranded mounts)
bunker pull        Copy a file FROM an agent's environment (cp is push-only);
                   Usage: pull <agent-id> <remote-path> [local-dir]
                   Flags: --server, --ssh-port, --ssh-key, --ssh-host, --recursive
bunker guard       Do-not-build guard for SSHFS mounts (check/install — see docs/both-ways.md)
bunker host-provision  Provision the per-agent isolation boundary on this host
                   (dry run by default; --apply installs, --status reports,
                   --uninstall removes)
bunker key         Manage API keys and the JWT signing secret (master only):
                   key rotate (zero-downtime; overlap window; the new secret
                   is printed exactly once), key list, key revoke. Rotation
                   is the runtime twin of the jwt_secret handling described
                   in "Control-plane secrets (GAP-129 / SEC-14)" above; the
                   RPC contract lives in specs/api.md (RotateJWTSecret)
bunker operator    Manage operator identities and their RBAC roles (admin
                   only; GAP-130): operator create (role admin | operator |
                   agent:self; the bearer token is printed exactly once),
                   operator list, operator delete. See "Operators and RBAC
                   (GAP-130)" above
bunker agent-tools  Probe the agent (not the client) for the executables the
                   remote editing verbs need; --install delivers them onto
                   the agent's own PATH and prints the delivered versions
                   (toolsd copied from a static build; rg and gopls pulled
                   from their own registries — the apt archive and the Go
                   module proxy — so pinning and signatures survive; a
                   local/remote version difference on toolsd is a named
                   warning); --uninstall removes the delivered tools and
                   re-probes to prove absence (see
                   docs/prd/SPEC-agent-tool-delivery.md). The same set can be
                   baked into an image at spawn instead via the image-spec
                   directive the command prints (ripgrep via apt, gopls via
                   go — specs/image-spec.md)
bunker toolchain-check  Report a DECLARED build-toolchain CLASS present or
                   absent BY NAME on an agent (SURF-009). --class selects
                   the set: minimal (python3 only), go (go + make), full
                   (go + gcc + make + node + cargo — the default). EXIT
                   CODE IS THE GATE: 0 when every toolchain the class
                   requires is present, 1 when any is missing (the names
                   are printed and carried in the JSON `missing` array);
                   --report-only makes it a pure report (always exit 0).
                   --deliver installs the class's missing toolchains in
                   place without root (checksum-pinned go/node tarballs and
                   rustup, the apt archive for gcc/make; every stage cached
                   under ~/.bunker/toolchains so re-runs are no-ops; the
                   verdict is a re-probe, never the installer's word).
                   `bunker spawn --toolchains[=CLASS]` provisions a class
                   right after creation (bare = full; absent = minimal, no
                   provisioning); agents with the image-spec surface can
                   instead bake the C/Make half in at spawn with the
                   directive the command prints (docs/provisioning.md)
bunker surface     Manage the agent's toolsd socket surface (systemd user
                   units; install/remove) and attach to it from this machine
                   (connect: forwards the agent's socket over SSH with the
                   agent's own key; --check runs the live surface checks)
bunker subid-migrate  Rewrite overlapping subordinate-id (subuid/subgid)
                   ranges for managed agents (dry run by default; --apply
                   rewrites)
bunker paths       Print every resolved secret/state path (locations and
                   modes only — never contents) for the CLI and daemon,
                   including which flag/env var overrides each one
bunker iobattery   Run the I/O measurement battery (BFS-057) and emit a JSON
                   report (see docs/iobattery.md)
```

### Pulling files

`bunker cp` and `bunker deploy` are push-only: they copy a LOCAL source into an
agent, so `<agent-id>:/path` is the *destination* form and a pull-shaped
invocation — `<agent-id>:<path>` as the first argument, a local path as the
second — is refused. The refusal names the three remedies below rather than
only the destination format.

The reverse direction is `bunker pull <agent-id> <remote-path> [local-dir]`
(`--recursive` copies a directory tree). The equivalent over scp uses the key
spawn saved for the agent at `~/.config/bunker/keys/<agent-id>`:
`scp -i ~/.config/bunker/keys/<agent-id> bunker-<agent-id>@<host>:<remote-path> <local-dir>`.
The other read path is the sshfs mount (`bunker mount <agent-id>`), compared
against the verb layer in [docs/both-ways.md](docs/both-ways.md).

### Exit codes

The CLI has no per-command exit codes of its own: `0` on success, `1` on any
error (printed as `bunker: <error>` on stderr), plus the two ssh-style
exceptions below — a propagated remote exit code from `exec`/`run`, and a
reported not-found outcome from `destroy`.

| Situation | Exit code | Traceable to |
| --- | --- | --- |
| Any command succeeds | `0` | `cmd/bunker/main.go:22` (nil error ⇒ no explicit exit) |
| Any command fails (`spawn`, `list`, `info`, `heartbeat`, `cp`, `mount`, `audit`, `registry`, …) | `1`, with `bunker: <error>` on stderr | `cmd/bunker/main.go:28-29` |
| `bunker exec <id> <cmd>` — the remote command exits non-zero | the remote code verbatim (e.g. `bunker exec … -- sh -c 'exit 7'` ⇒ `7`), printed silently ssh-style | `internal/cli/exec.go:280-281` → `cmd/bunker/main.go:25-27` |
| `bunker run <id> <cmd>` — the remote command exits non-zero | same as `exec` (verbatim remote code) | `internal/cli/run.go:231-232` → `cmd/bunker/main.go:25-27` |
| `bunker destroy <id>` — agent destroyed | `0` | `internal/cli/destroy.go:94` |
| `bunker destroy <id>` — agent **not found** (never spawned, or already destroyed): a REPORTED outcome, not an error | `0` (prints `Agent <id> not found.`) | `internal/cli/destroy.go:80-82` (RPC `CodeNotFound`) and `internal/cli/destroy.go:90-92` (in-band `not_found`) |
| `bunker destroy <id>` — real RPC failure (agent may still exist; local key kept) | `1` | `internal/cli/destroy.go:86` |
| Invalid arguments/flags rejected locally (missing positional args, bad agent id, invalid `--ttl`, unknown exec flag) | `1`, with no RPC attempted | `internal/cli/spawn.go:79` (agent id), `internal/cli/spawn.go:107` (`--ttl`), `internal/cli/exec.go:137` (exec flag grammar) |

`bunker exec` and `bunker run` are the only commands that propagate a remote
exit code; a `not_found` destroy is the only failure-shaped outcome that exits
`0` on purpose. Both exceptions are deliberate and documented in
`internal/cli/SKILL.md`.

## CLI config & path overrides (DF-BUNKER-16)

The CLI stores its state (registered servers, active server) and the
agent SSH keys client-locally. Every path below is explicit and
overridable — no `~` or root defaults are baked into your invocations:

**CLI config file** (server registry + active server):

```
--config /path/to/config.yaml     # highest precedence (persistent root flag)
BUNKER_HOME=/path/to/state        # config at $BUNKER_HOME/config.yaml
$HOME/.bunker/config.yaml         # default (unchanged)
```

`BUNKER_HOME` relocates the whole CLI state directory — the config file
*and* the agent keys directory (`$BUNKER_HOME/keys/`). An explicit
`--config` moves the key directory with it (`keys/` next to the config
file). Empty or whitespace-only values are treated as unset.

**Local-file command defaults** (`audit list/verify/export/status --path`,
`registry compact --path`): the default is read from the **daemon config**
so the CLI inspects the same files the daemon writes:

```
--daemon-config /path/to/config.yaml   # highest precedence (persistent root flag)
BUNKERD_CONFIG=/path/to/config.yaml    # env tier
/etc/bunkerd/config.yaml               # default
```

The daemon config's `audit.path` / `agent.registry.path` become the
`--path` defaults. A missing, unreadable, or invalid daemon config is
never an error — the documented constants (`/var/log/bunkerd/audit.log`,
`/var/lib/bunkerd/agents.jsonl`) apply. An explicit `--path` on the
command always wins.

> **Note:** `bunker systemd install --config <path>` means the **daemon**
> config file (it always did). Its local flag shadows the new root
> `--config`, which targets the CLI config.

## Tech Stack

| Layer | Technology |
|-------|-----------|
| Language | Go (1.26+, per [go.mod](go.mod)) |
| RPC | [connect-go](https://connectrpc.com/) (gRPC + REST, single binary) |
| HTTP router | [chi](https://github.com/go-chi/chi) |
| CLI | [cobra](https://github.com/spf13/cobra) + [viper](https://github.com/spf13/viper) |
| Auth | [golang-jwt](https://github.com/golang-jwt/jwt) v5, opaque sub-keys |
| TLS | [certmagic](https://github.com/caddyserver/certmagic) (self-signed, Let's Encrypt, mTLS) |
| Docker | Rootless via `dockerd-rootless-setuptool.sh` |
| Isolation | Linux user namespaces, systemd cgroups v2 |
| Networking | Cloudflare tunnels, Tailscale mesh, SSH tunneling |
| CI | GitHub Actions |

## Development

```bash
# Build the CLI + daemon binaries (produces ./bunker and ./bunkerd in the repo root)
go build -o bunker ./cmd/bunker
go build -o bunkerd ./cmd/bunkerd

# Or use make build — same binaries with Version/Commit/BuildDate baked in
make build

# Run tests
go test ./... -short

# Verify README/CHANGELOG against the newest release tag — documented CLI
# commands must exist in that tag or be marked "requires a build from HEAD"
make docs-check

# Run E2E battery (requires a running bunkerd)
bash e2e-full-battery.sh

# Preview exactly what the battery would use — binaries + certification
# verdict, endpoints, token source, state dirs, which sections run. No root,
# nothing is changed:
bash e2e-full-battery.sh --show-plan

# The E2E battery requires root: it creates Linux users via useradd and
# writes a root-owned daemon log under /var/log, so run it with sudo. The
# harness prints a clear refusal (exit 42) instead of dying silently, and
# any failure names the offending line and command. Verify the harness's
# own diagnostics as a normal user — no root, no side effects:
bash e2e-full-battery.sh --self-test

# Run regression suite (standalone: takes over only daemons nothing else
# manages; a systemd-managed bunkerd is detected and left running, and the
# operator's own CLI config is never read, written or removed)
bash regression-tests.sh
```

### E2E battery inputs

`e2e-full-battery.sh` takes the daemon address and the token from the
environment. Every input is optional, and an explicitly exported value always
wins over the default:

| Variable | Meaning | Default |
|----------|---------|---------|
| `BUNKER_BIN` | CLI binary under test (what the run certifies) | `/usr/local/bin/bunker` |
| `BUNKERD_BIN` | daemon binary the battery starts in coexist mode | `/usr/local/bin/bunkerd` |
| `BUNKER_TOKEN` | auth token for the daemon | `test-regression-token` |
| `BUNKER_DAEMON_URL` | address the battery's `connect` targets | `http://localhost:$REST_PORT` |
| `BUNKERD_REST_ADDR` | REST address: the port input and the port sections 1-13 check | `:18080` standalone, `:28081` coexist |
| `BUNKERD_GRPC_ADDR` | gRPC address: the port input and the port sections 1-13 check | `:19090` standalone, `:29091` coexist |
| `BUNKERD_COEXIST` | non-empty: start the battery's own daemon on its own ports and never sweep production users | unset (standalone: use the host's daemon, take over only daemons nothing manages) |
| `BUNKER_STRICT_BIN` | `1`: a binary certification MISMATCH is fatal before any host mutation | unset (MISMATCH is a loud note) |

`--show-plan` prints the resolved values for all of these without root, and
never prints the token — only whether it came from the environment or the
default, plus a masked fingerprint.

### Who owns the daemon (standalone vs coexist)

Standalone mode never starts, stops, or sweeps a daemon it does not own — the
battery talks to the daemon the host already runs on the production ports
(`:18080`/`:19090` by default):

- **Section 12** runs `regression-tests.sh` with its own throwaway CLI state dir
  and its **own ports** (`:29092`/`:28082`) in both modes, so the nested suite
  can never bind or compete for the ports the battery is testing. The nested
  suite detects a systemd-managed `bunkerd` (`systemctl is-active bunkerd` / the
  unit's `MainPID`) and leaves it alone: it neither stops it nor sweeps its agent
  state (`/run/bunker/*`, `/etc/bunkerd/ssh/*`), and it only stops the daemon
  *it* started. On a host with no systemd daemon (or a container) the historical
  take-over applies.
- **Section 12's verdict is real.** It is the nested suite's own tally
  (`PASS: N / FAIL: M`) plus that suite's exit status: a non-zero exit, a
  non-zero FAIL count, or no tally at all fails the battery. The nested
  transcript is not counted with a grep for the words "PASS"/"FAIL".
- **Sections 13 and 14 probe first.** Both call a cheap reachability probe
  (`bunker list`) before spawning or destroying anything, so an unreachable
  daemon produces ONE actionable cell naming the endpoint and how to bring it
  back (`systemctl restart bunkerd`) instead of cascading into "not found" cells.
- **Coexist mode** (`BUNKERD_COEXIST=1`) is unchanged: the battery starts its own
  daemon on its own ports (`:28081`/`:29091`) and never touches production users.

The production daemon must therefore stay up for the whole standalone run: its
uptime and `NRestarts` should be unchanged afterwards, and its own agents are
only disturbed to the extent the documented standalone take-over already does
(the battery's CLI state and `/root/.bunker` are never touched — see below).

### CLI-state isolation

The battery never reads or writes your CLI config — and neither does the nested
regression suite it runs (both pin `BUNKER_HOME` **and** `HOME` to their own
throwaway dirs, and the nested suite removes only the dir it created itself;
a removal helper refuses any path that is not this harness's own scratch).
Every `bunker` invocation it makes runs with `BUNKER_HOME` **and** `HOME` pointed
at a throwaway state dir under `/tmp` (printed at the start of the run), so
`connect` registers into that dir instead of `~/.bunker/config.yaml`. `HOME` is
relocated as well because a
CLI build older than `BUNKER_HOME` resolves `~/.bunker` only. The operator's
config file is fingerprinted before the first CLI call and re-checked at the end
of the run: if it changed, the run fails loudly instead of reporting green.

### Running against a deployed daemon

Standalone mode talks to the daemon on the production ports and owns nothing:
the host's `bunkerd` must stay up for the whole run (the battery never starts or
stops a daemon in standalone mode), while the nested regression suite in section
12 runs on its own ports (`:29092`/`:28082`) with its own CLI state dir, and
neither the nested suite nor the battery touches the operator's CLI config
(`~/.bunker/config.yaml`). Pass the real token and address explicitly — the
battery does not force the test token when you supply one:

```bash
export PROD_TOKEN='<the daemon auth token from /etc/bunkerd/config.yaml>'
sudo BUNKER_TOKEN="$PROD_TOKEN" \
     BUNKER_DAEMON_URL=http://localhost:18080 \
     BUNKERD_REST_ADDR=:18080 \
     BUNKERD_GRPC_ADDR=:19090 \
     bash e2e-full-battery.sh
```

On a host that already runs the production daemon and you must not disturb it,
use coexist mode with dedicated ports (this is what CI does):

```bash
sudo BUNKERD_COEXIST=1 BUNKERD_REST_ADDR=:28081 BUNKERD_GRPC_ADDR=:29091 \
     bash e2e-full-battery.sh
```

### Deploying a build for the E2E gate

The battery certifies whatever `BUNKER_BIN` resolves to, so a `VERIFY-PASS`
transcript is only meaningful for the build you deployed. Install **both**
binaries from the same build, then confirm the certification reads `MATCH`
instead of a standing `MISMATCH`:

```bash
make build                                  # ./bunker and ./bunkerd from this checkout
sudo install -m 0755 bunker  /usr/local/bin/bunker
sudo install -m 0755 bunkerd /usr/local/bin/bunkerd
sudo systemctl restart bunkerd              # the running daemon must match the install

bash e2e-full-battery.sh --bin-report       # expect: verdict MATCH, exit 0
```

`--bin-report` prints the certification banner (binary path, the commit the
binary reports, repo HEAD, verdict) with no side effects and exits non-zero on
`MISMATCH`, so it doubles as the post-deploy check.

### Quality Gates

- **GitReins Tier 1**: secrets scan, build, lint, tests — enforced on every commit
- **GitReins Tier 2**: LLM-based code review against task criteria
- **Hilo**: dependency graph + blast radius analysis on file changes

## License

Apache 2.0 — see [LICENSE](LICENSE).

Third-party attributions in [NOTICE](NOTICE).

Contributions welcome under the [Contributor License Agreement](CLA.md).

---

Built by the [deployBunker](https://github.com/deployBunker) team. Powered by coding-hermes autonomous foremen.
### RC: 0

### CMD: make build
make: host disk space OK (110 GiB minimum free; 6% threshold).
go build -ldflags "-X github.com/deployBunker/bunker/internal/version.Version=0.4.0 -X github.com/deployBunker/bunker/internal/version.Commit=f6202e32 -X github.com/deployBunker/bunker/internal/version.BuildDate=2026-11-29T10:40:07Z" -o ./bunkerd ./cmd/bunkerd
go build -ldflags "-X github.com/deployBunker/bunker/internal/version.Version=0.4.0 -X github.com/deployBunker/bunker/internal/version.Commit=f6202e32 -X github.com/deployBunker/bunker/internal/version.BuildDate=2026-11-29T10:40:07Z" -o ./bunker ./cmd/bunker
### RC: 0

### CMD: ./bunker --version
bunker 0.4.0
  commit:     f6202e32
  built:      2026-11-29T10:40:07Z
  go version: go1.26.11
  platform:   linux/amd64
### RC: 0

### CMD: ./bunkerd --version
bunkerd 0.4.0
  commit:     f6202e32
  built:      2026-11-29T10:40:07Z
  caps:       isolation-grant
  go version: go1.26.11
  platform:   linux/amd64
### RC: 0

### CMD: mkdir -p /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1
### RC: 0

### CMD: ./scripts/install.sh --build --dir /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1
install.sh: installing bunker built from source for linux/amd64
install.sh: target directory: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1
install.sh: building /home/kara/.hermes/stand-in/readme/bunker/board-write-20261129-1001 with go build (version 0.3.0, commit f6202e32)
install.sh: installed /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1/bunker
install.sh: installed /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1/bunkerd
bunker 0.3.0
  commit:     f6202e32
  built:      2026-11-29T10:40:11Z
  go version: go1.26.11
  platform:   linux/amd64
install.sh: smoke check OK: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1/bunker --version -> 0.3.0
install.sh: warning: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1 is not on your PATH — add it, e.g. export PATH="/home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1:$PATH"
install.sh: done: bunker and bunkerd are installed in /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1
### RC: 0

### CMD: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1/bunker --version
bunker 0.3.0
  commit:     f6202e32
  built:      2026-11-29T10:40:11Z
  go version: go1.26.11
  platform:   linux/amd64
### RC: 0

### CMD: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-installbuild-f1/bunkerd --version
bunkerd 0.3.0
  commit:     f6202e32
  built:      2026-11-29T10:40:11Z
  caps:       isolation-grant
  go version: go1.26.11
  platform:   linux/amd64
### RC: 0

### CMD: mkdir -p /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1
### RC: 0

### CMD: ./scripts/install.sh --version v0.3.0 --dir /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1
install.sh: installing bunker v0.3.0 for linux/amd64
install.sh: target directory: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1
install.sh: downloaded https://github.com/deployBunker/bunker/releases/download/v0.3.0/SHA256SUMS
install.sh: downloaded https://github.com/deployBunker/bunker/releases/download/v0.3.0/bunker-linux-amd64
install.sh: downloaded https://github.com/deployBunker/bunker/releases/download/v0.3.0/bunkerd-linux-amd64
install.sh: verified bunker-linux-amd64 (sha256 8f7d19184838309af119846f011476f582dfd9c9c42429267dd2e9385b6cc2a7)
install.sh: verified bunkerd-linux-amd64 (sha256 2bc9cdc3cfda5e78aa22f325fe1046a3b858c7f41d8db394aa45c0dfa45d7e20)
install.sh: installed /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1/bunker
install.sh: installed /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1/bunkerd
bunker 0.3.0
  commit:     de286fdc
  built:      2026-11-09T05:16:34Z
  go version: go1.26.10
  platform:   linux/amd64
install.sh: smoke check OK: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1/bunker --version -> 0.3.0
install.sh: warning: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1 is not on your PATH — add it, e.g. export PATH="/home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1:$PATH"
install.sh: done: bunker and bunkerd are installed in /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1
### RC: 0

### CMD: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1/bunker --version
bunker 0.3.0
  commit:     de286fdc
  built:      2026-11-09T05:16:34Z
  go version: go1.26.10
  platform:   linux/amd64
### RC: 0

### CMD: /home/kara/.hermes/stand-in/readme/bunker/audit-20261129-1001/prefix-release-v0.3.0-f1/bunkerd --version
bunkerd 0.3.0
  commit:     de286fdc
  built:      2026-11-09T05:16:34Z
  caps:       isolation-grant
  go version: go1.26.10
  platform:   linux/amd64
### RC: 0

PROBE_END 2026-11-29T10:40:19Z
