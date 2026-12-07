#!/usr/bin/env python3
"""Read-only dual-key acceptance census for the coding-hermes board.

Board rows carry two acceptance keys: `acceptance` (CANON — what boardctl
writes, foremen dispatch on, and the acceptance gate grades) and
`acceptance_criteria` (LEGACY dagger-era key, read only as fallback). This
census counts OPEN rows carrying both keys and how many of those have
DIVERGENT texts, so a tool reading the legacy key can be proven to reach the
same verdict as the canon-graded one.

Output: exactly one final line `open=<N> dual_key=<N> divergent=<N>`.
Exit 1 if divergent > 0, else 0. Stdlib only, read-only.
"""
from __future__ import annotations

import json
import sys
from pathlib import Path

OPEN_STATUSES = {"pending", "in_progress", "blocked", "ready"}


def normalize(value) -> str:
    """Normalize an acceptance value to comparable text.

    List values are newline-joined; surrounding whitespace is stripped.
    """
    if isinstance(value, list):
        value = "\n".join(str(item) for item in value)
    return str(value).strip()


def main() -> int:
    repo_root = Path(__file__).resolve().parents[1]
    board = repo_root / ".coding-hermes" / "board" / "tasks.jsonl"
    n_open = n_dual = n_divergent = 0
    with board.open(encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            if not line:
                continue
            row = json.loads(line)
            if str(row.get("status", "")).lower() not in OPEN_STATUSES:
                continue
            n_open += 1
            acceptance = row.get("acceptance")
            legacy = row.get("acceptance_criteria")
            if acceptance is None or legacy is None:
                continue
            n_dual += 1
            if normalize(acceptance) != normalize(legacy):
                n_divergent += 1
    print(f"open={n_open} dual_key={n_dual} divergent={n_divergent}")
    return 1 if n_divergent > 0 else 0


if __name__ == "__main__":
    sys.exit(main())
