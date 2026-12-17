#!/usr/bin/env python3
"""Snapshot what GetStream/Agents (`acceleration/`) does today, for cross-checking findings.

Usage: agents_probe.py [--repo PATH] [--days 30] [--out FILE]

Outputs JSON with:
  capabilities  per data/capabilities.tsv row: code hit count, top files, doc hits
  providers     provider packages under acceleration/internal/{llm,stt,tts,sts}
  recent        commits in the last --days days and open PRs (in-flight work)
"""

import argparse
import json
import re
import subprocess
import sys
from pathlib import Path

import agentsrepo
import envfile

envfile.load()
SKILL_DIR = Path(__file__).resolve().parent.parent
RG_EXCLUDES = [
    "-g", "!vendor",
    "-g", "!*_test.go",
    "-g", "!*.pb.go",
    "-g", "!**/mock/**",
    "-g", "!**/mocks/**",
]


def sh(cmd, cwd=None):
    out = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=120)
    return out.stdout if out.returncode in (0, 1) else ""


def capabilities(repo: Path):
    accel = repo / "acceleration"
    rows = []
    for line in (SKILL_DIR / "data" / "capabilities.tsv").read_text().splitlines():
        if not line.strip() or line.startswith("#"):
            continue
        key, area, desc, regex = line.split("\t")
        files = sh(["rg", "-l", "-i", "--type", "go", *RG_EXCLUDES, regex, "."], cwd=accel).split()
        docs = sh(["rg", "-l", "-i", "-g", "*.md", "-g", "!vendor", regex, "."], cwd=repo).split()
        rows.append({
            "key": key,
            "area": area,
            "description": desc,
            "code_files": len(files),
            "top_files": [f"acceleration/{f}" for f in sorted(files, key=len)[:6]],
            "doc_files": sorted(docs, key=len)[:5],
        })
    return rows


def providers(repo: Path):
    base = repo / "acceleration" / "internal"
    summary = {}
    for mod in ("llm", "stt", "tts", "sts", "search", "detection", "imagegen", "ocr"):
        d = base / mod
        if not d.exists():
            continue
        subdirs = sorted(p.name for p in d.iterdir() if p.is_dir() and not p.name.startswith("."))
        go_files = sorted(
            p.stem for p in d.glob("*.go")
            if not p.name.endswith("_test.go") and p.stem not in ("doc", "types", "router", "registry", "common", "client", "errors", "helpers")
        )
        summary[mod] = {"subdirs": subdirs, "files": go_files}
    return summary


def recent(repo: Path, days: int):
    log = sh(
        ["git", "log", f"--since={days} days ago", "--no-merges", "--date=short", "--pretty=%h\t%ad\t%s", "-n", "200"],
        cwd=repo,
    )
    commits = [dict(zip(("sha", "date", "subject"), l.split("\t", 2))) for l in log.splitlines() if l.count("\t") >= 2]
    remote = sh(["git", "remote", "get-url", "origin"], cwd=repo).strip()
    m = re.search(r"github\.com[:/](.+?)(\.git)?$", remote)
    prs = []
    if m:
        out = sh([
            "gh", "pr", "list", "--repo", m.group(1), "--state", "open", "--limit", "50",
            "--json", "number,title,url,updatedAt,isDraft",
        ])
        prs = json.loads(out) if out.strip() else []
    return {"commits": commits, "open_prs": prs}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--repo", help="GetStream/Agents checkout")
    ap.add_argument("--days", type=int, default=30)
    ap.add_argument("--out")
    args = ap.parse_args()
    repo = Path(args.repo).expanduser() if args.repo else agentsrepo.path(update=False)
    if not (repo / "acceleration" / "go.mod").exists():
        sys.exit(f"{repo} does not look like GetStream/Agents (no acceleration/go.mod)")

    result = {
        "repo": str(repo),
        "head": sh(["git", "rev-parse", "--short", "HEAD"], cwd=repo).strip(),
        "capabilities": capabilities(repo),
        "providers": providers(repo),
        "recent": recent(repo, args.days),
    }
    text = json.dumps(result, indent=1, ensure_ascii=False)
    if args.out:
        Path(args.out).write_text(text)
        absent = [c["key"] for c in result["capabilities"] if c["code_files"] == 0]
        print(
            f"head={result['head']}, {len(result['capabilities'])} capabilities "
            f"(0 hits: {absent or 'none'}), {len(result['recent']['commits'])} commits -> {args.out}",
            file=sys.stderr,
        )
    else:
        print(text)


if __name__ == "__main__":
    main()
