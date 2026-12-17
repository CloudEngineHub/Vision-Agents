"""Load the skill's .env (written by `rocky secrets bundle create_env`) into os.environ.

Variables already set in the environment win over the file. Also falls back to the
video-sfu new_insights .env if present locally and this skill has no .env yet.
"""

import os
import re
from pathlib import Path

ENV_FILE = Path(__file__).resolve().parent.parent / ".env"
FALLBACK_ENV = Path.home() / "workspace/video-sfu/.claude/skills/new_insights/.env"
ESCAPES = {"\\": "\\", '"': '"', "n": "\n", "r": "\r"}


def _gh_logged_in() -> bool:
    import subprocess

    try:
        return subprocess.run(
            ["gh", "auth", "status"],
            env={k: v for k, v in os.environ.items() if k not in ("GITHUB_TOKEN", "GH_TOKEN")},
            capture_output=True,
            timeout=5,
        ).returncode == 0
    except Exception:
        return False


def _load_one(path: Path, skip_github: bool = False):
    if not path.exists():
        return
    for line in path.read_text().splitlines():
        if not line.strip() or line.lstrip().startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        key = key.strip()
        if skip_github and key in ("GITHUB_TOKEN", "GH_TOKEN"):
            continue
        if len(value) >= 2 and value[0] == value[-1] == '"':
            value = re.sub(r'\\(.)', lambda m: ESCAPES.get(m[1], m[0]), value[1:-1])
        os.environ.setdefault(key, value)


def load(path=ENV_FILE):
    skip_gh = _gh_logged_in()
    _load_one(Path(path), skip_github=skip_gh)
    if Path(path) == ENV_FILE and not ENV_FILE.exists():
        _load_one(FALLBACK_ENV, skip_github=skip_gh)
