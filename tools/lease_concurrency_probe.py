#!/usr/bin/env python3
"""SURF-003 lease-concurrency probe: the CHT-007 invariant over the socket path.

Proves, against a REAL agent-socket-shaped surface on this machine, that two
CONCURRENT connections to one socket produce exactly ONE lease grant and ONE
refusal naming the holder — the invariant docs/prd/SPEC-toolsd-agent-surfaces.md
requires (CHT-007, row SURF-003).

How it runs the proven recipe locally (docs/prd/RECIPE-toolsd-socket-service.md):

  client ──▶ /run/user/<uid>/surf3-lease-probe-<pid>.sock ──▶ systemd --user ──▶ toolsd mcp

The two unit files are generated in a temp dir and LINKED into the user manager
for the duration of the probe; they mirror the canonical in-tree units
(systemd/user/toolsd.socket + toolsd@.service: SocketMode=0600, Accept=yes,
StandardInput/Output=socket) with the only differences being the probe-only
socket name (never %t/toolsd.sock, so the shared surface is untouched) and an
absolute ExecStart for the locally resolved toolsd. The canonical unit files are
never modified.

Every failure is named: exit 0 = proven, exit 2 = DEFECT (two grants — the
lost-update class resurfacing), exit 3 = environment prerequisite missing,
exit 1 = probe could not complete (with the exact step and error).

Success prints exactly:
  ONE LEASE GRANTED, ONE REFUSAL NAMED THE HOLDER (CHT-007)
"""

import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time


def die(msg, code=1):
    print(f"PROBE ERROR ({code}): {msg}", flush=True)
    sys.exit(code)


def run(cmd, timeout=90, check=False):
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    if check and p.returncode != 0:
        die(f"command failed ({' '.join(cmd)}): rc={p.returncode} "
            f"stdout={p.stdout.strip()[:300]} stderr={p.stderr.strip()[:300]}")
    return p


def manager_ok():
    """The systemd --user manager must be running for socket activation."""
    st = run(["systemctl", "--user", "is-system-running"], timeout=30)
    state = st.stdout.strip()
    if st.returncode != 0 and state not in ("degraded",):
        die(f"systemd --user manager not available (state={state!r}, "
            f"rc={st.returncode}); socket activation cannot be demonstrated "
            f"locally on this box", code=3)


class Rpc:
    """JSON-RPC over one accepted unix-socket connection (newline-delimited)."""

    def __init__(self, path):
        self.s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.s.settimeout(60)
        self.s.connect(path)
        self.buf = b""
        self.n = 0

    def rpc(self, method, params=None):
        self.n += 1
        oid = self.n
        line = json.dumps({"jsonrpc": "2.0", "id": oid,
                           "method": method, "params": params or {}}) + "\n"
        self.s.sendall(line.encode())
        while b"\n" not in self.buf:
            chunk = self.s.recv(65536)
            if not chunk:
                raise RuntimeError("connection closed while awaiting a reply "
                                   f"(id={oid})")
            self.buf += chunk
        first, _, rest = self.buf.partition(b"\n")
        self.buf = rest
        msg = json.loads(first.decode())
        if "error" in msg:
            raise RuntimeError(f"jsonrpc error for id={oid}: {msg['error']}")
        return msg.get("result", {})

    def text(self, result):
        return "".join(c.get("text", "") for c in result.get("content", [])).strip()

    def close(self):
        try:
            self.s.close()
        except OSError:
            pass


def main():
    # 1. prerequisites (named, not silent)
    toolsd = shutil.which("toolsd")
    if not toolsd:
        die("toolsd not found on PATH; the lease verbs live in the toolsd "
            "toolkit binary and the probe refuses to fake them", code=3)
    manager_ok()
    uid = os.getuid()

    # 2. a scratch git tree: the lease registry lives in .git of the mounted tree
    tree = tempfile.mkdtemp(prefix="surf3-lease-tree-")
    run(["git", "init", "-q", tree], check=True)
    run(["git", "-C", tree, "config", "user.email", "probe@local"], check=True)
    run(["git", "-C", tree, "config", "user.name", "surf3-probe"], check=True)
    with open(os.path.join(tree, "README.md"), "w") as f:
        f.write("surf3 lease probe tree\n")
    run(["git", "-C", tree, "add", "README.md"], check=True)
    run(["git", "-C", tree, "commit", "-q", "-m", "probe seed"], check=True)

    # 3. probe-local units (canonical SHAPE, probe-only socket name)
    work = tempfile.mkdtemp(prefix="surf3-lease-units-")
    sockname = f"surf3-lease-probe-{os.getpid()}.socket"
    svcname = f"surf3-lease-probe-{os.getpid()}@.service"
    sockpath = f"/run/user/{uid}/surf3-lease-probe-{os.getpid()}.sock"
    with open(os.path.join(work, sockname), "w") as f:
        f.write("[Unit]\nDescription=toolsd socket (per-connection activation) — SURF-003 probe\n"
                "[Socket]\n"
                f"ListenStream=%t/surf3-lease-probe-{os.getpid()}.sock\n"
                "SocketMode=0600\n"
                "Accept=yes\n"
                "[Install]\nWantedBy=sockets.target\n")
    with open(os.path.join(work, svcname), "w") as f:
        f.write("[Unit]\nDescription=toolsd MCP (one process per connection) — SURF-003 probe\n"
                "[Service]\n"
                f"ExecStart={toolsd} mcp\n"
                "StandardInput=socket\n"
                "StandardOutput=socket\n")
    run(["systemctl", "--user", "link", os.path.join(work, sockname),
         os.path.join(work, svcname)], check=True)
    try:
        run(["systemctl", "--user", "daemon-reload"], check=True)

        # 4. activation: 0 processes BEFORE any connect (connection-activated)
        before = run(["systemctl", "--user", "list-units",
                      f"surf3-lease-probe-{os.getpid()}@*.service", "--no-legend",
                      "--no-pager"], timeout=30).stdout.strip().splitlines()
        print(f"pre-connect service instances: {len([l for l in before if l.strip()])}",
              flush=True)
        run(["systemctl", "--user", "start", sockname], check=True)
        deadline = time.time() + 30
        while not os.path.exists(sockpath):
            if time.time() > deadline:
                die(f"socket {sockpath} never appeared after starting {sockname}")
            time.sleep(0.2)
        mode = os.stat(sockpath).st_mode & 0o777
        print(f"socket live: {sockpath} mode={oct(mode)} (expected 600)", flush=True)

        # 5. TWO concurrent connections, then two concurrent acquire attempts
        conns = {}
        barrier = threading.Barrier(2)
        outcomes = {}

        def session(name, holder, ttl):
            c = Rpc(sockpath)
            conns[name] = c
            init = c.rpc("initialize", {
                "protocolVersion": "2024-11-05", "capabilities": {},
                "clientInfo": {"name": "surf3-lease-probe", "version": "1"}})
            names_ok = bool(init.get("serverInfo"))
            barrier.wait(timeout=60)
            call = c.rpc("tools/call", {
                "name": "toolsd_lease",
                "arguments": {"args": ["acquire", "--holder", holder,
                                       "--ttl", ttl, "--root", tree,
                                       "README.md"]}})
            outcomes[name] = (holder, call.get("isError", False),
                              c.text(call))
            c.close()

        # each thread owns its OWN connection (two real connections, not two shells)
        tA = threading.Thread(target=session,
                              args=("conn-A", "surf3-probe-holder-A", "45m"))
        tB = threading.Thread(target=session,
                              args=("conn-B", "surf3-probe-holder-B", "45m"))
        threads_started = []
        for t in (tA, tB):
            t.start()
            threads_started.append(t)
        # connect B only a sliver behind A so the two acquires contend for real
        for t in threads_started:
            t.join(timeout=120)
        for name in ("conn-A", "conn-B"):
            if name not in outcomes:
                die(f"connection {name} did not complete its lease call within "
                    f"the wait window (outcomes={list(outcomes)})")

        granted = [n for n, (holder, is_err, txt) in outcomes.items()
                   if not is_err and holder in txt
                   and "is held by" not in txt]
        refused = [n for n, (_, _, txt) in outcomes.items()
                   if n not in granted]

        # 6. the invariant itself
        winner = next((n for n in granted if outcomes[n][2]), None)
        winner_holder = {"conn-A": "surf3-probe-holder-A",
                         "conn-B": "surf3-probe-holder-B"}
        wtxt = outcomes[winner][2] if winner else ""
        refuse_texts = {n: outcomes[n][2] for n in refused}

        if len(granted) != 1:
            for n, (_, _, txt) in sorted(outcomes.items()):
                print(f"  {n}: {txt[:400]}", flush=True)
            die(f"DEFECT: expected exactly one lease grant across two concurrent "
                f"connections, observed {len(granted)} (holders surfaced above). "
                f"This is the lost-update class SURF-003 exists to prevent.",
                code=2)
        for n, txt in refuse_texts.items():
            if winner_holder[winner] not in txt:
                for k, (_, _, t) in sorted(outcomes.items()):
                    print(f"  {k}: {t[:400]}", flush=True)
                die(f"DEFECT: the second acquire was refused but its refusal "
                    f"does not name the holder ({winner_holder[winner]!r}). "
                    f"A refusal must be attributable (CHT-007).", code=2)

        print(f"GRANT  ({winner}): {wtxt[:300]}", flush=True)
        for n, txt in sorted(refuse_texts.items()):
            print(f"REFUSAL ({n}): {txt[:300]}", flush=True)
        after = run(["systemctl", "--user", "list-units",
                     f"surf3-lease-probe-{os.getpid()}@*.service", "--no-legend",
                     "--no-pager"], timeout=30).stdout.strip().splitlines()
        print(f"during-probe service instances: "
              f"{len([l for l in after if l.strip()])} (per-connection activation)",
              flush=True)
        print("ONE LEASE GRANTED, ONE REFUSAL NAMED THE HOLDER (CHT-007)",
              flush=True)

    finally:
        # 7. teardown: stop, unlink, and prove NOTHING is left on the user manager
        run(["systemctl", "--user", "stop", sockname], timeout=45)
        run(["systemctl", "--user", "unlink", os.path.join(work, sockname)],
            timeout=30)
        run(["systemctl", "--user", "unlink", os.path.join(work, svcname)],
            timeout=30)
        run(["systemctl", "--user", "daemon-reload"], timeout=30)
        if os.path.exists(sockpath):
            try:
                os.unlink(sockpath)
            except OSError:
                pass
        shutil.rmtree(tree, ignore_errors=True)
        shutil.rmtree(work, ignore_errors=True)
        residual = subprocess.run(
            ["systemctl", "--user", "list-units",
             f"surf3-lease-probe-{os.getpid()}@*.service",
             "--no-legend", "--no-pager"], capture_output=True, text=True,
            timeout=30).stdout.strip().splitlines()
        residual_clean = not any(l.strip() for l in residual)
        print(f"teardown clean: {residual_clean}", flush=True)


if __name__ == "__main__":
    main()
