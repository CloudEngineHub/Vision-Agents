#!/usr/bin/env python3
"""Locate the GetStream/Agents checkout for cross-checking.

Resolution order:
  1. $AGENTS_REPO if set
  2. Current repo root if it has acceleration/go.mod
  3. ~/workspace/Agents if it exists and has acceleration/go.mod
  4. Own clone at ~/agents-insights/Agents (kept on origin/main)
"""

import os
import subprocess
import sys
from pathlib import Path

OWN_CLONE = Path.home() / "agents-insights" / "Agents"
WORKSPACE_DEFAULT = Path.home() / "workspace" / "Agents"
REPO_SLUG = "GetStream/Agents"


def _is_agents_repo(p: Path) -> bool:
    return (p / "acceleration" / "go.mod").exists()


def path(update=True) -> Path:
    if env := os.environ.get("AGENTS_REPO"):
        return Path(env).expanduser()

    # Check if this script lives inside an Agents checkout.
    here_root = Path(__file__).resolve().parents[4]
    if _is_agents_repo(here_root):
        return here_root

    if _is_agents_repo(WORKSPACE_DEFAULT):
        return WORKSPACE_DEFAULT

    if not (OWN_CLONE / ".git").exists():
        OWN_CLONE.parent.mkdir(parents=True, exist_ok=True)
        subprocess.run(["gh", "repo", "clone", REPO_SLUG, str(OWN_CLONE)], check=True)
    elif update:
        subprocess.run(["git", "fetch", "-q", "origin", "main"], cwd=OWN_CLONE, check=False)
        subprocess.run(["git", "checkout", "-q", "main"], cwd=OWN_CLONE, check=False)
        subprocess.run(["git", "reset", "-q", "--hard", "origin/main"], cwd=OWN_CLONE, check=False)
    return OWN_CLONE


if __name__ == "__main__":
    print(path(update="--no-update" not in sys.argv))
