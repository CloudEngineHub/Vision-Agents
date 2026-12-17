#!/usr/bin/env python3
"""Collect releases and merged PRs from the curated voice AI & agents repos.

Usage: fetch_github.py [--since YYYY-MM-DD] [--repos FILE] [--out FILE]

Uses the `gh` CLI for auth. Merged PRs are classified as fix / perf / feature;
dependency bumps, CI, docs and bot PRs are counted but not listed.
"""

import argparse
import datetime as dt
import json
import re
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import envfile

envfile.load()
SKILL_DIR = Path(__file__).resolve().parent.parent

BOTS = re.compile(r"dependabot|renovate|github-actions|pre-commit-ci|mergify|changeset-bot|fern-api|speakeasy", re.I)
NOISE = re.compile(
    r"^(chore|ci|docs?|test|tests|build|style|refactor)(\(.+?\))?!?:|"
    r"\b(bump|update|upgrade) (dependency|deps|module|github\.com/|golang\.org/|actions/)|"
    r"\bupdate (module|dependency)\b|\bchangeset\b|version packages|release v?\d",
    re.I,
)
FIX = re.compile(
    r"\bfix|bug|crash|panic|leak|race|deadlock|regression|overflow|nil|null pointer|"
    r"segfault|hang|stuck|broken|incorrect|wrong|prevent|avoid|handle\b|cve|security|timeout|reconnect",
    re.I,
)
PERF = re.compile(r"perf|optimi[sz]|faster|speed ?up|alloc|latency|ttfb|ttfa|throughput|cpu|memory|zero.?copy|pool|stream", re.I)
FEATURE = re.compile(r"^feat|\badd(s|ed)?\b|\bsupport|\bimplement|\bintroduce|\bnew\b|\benable", re.I)


def gh_json(path):
    out = subprocess.run(["gh", "api", path], capture_output=True, text=True, timeout=60)
    if out.returncode != 0:
        raise RuntimeError(f"gh api {path}: {out.stderr.strip()[:200]}")
    return json.loads(out.stdout)


def classify(title, labels):
    text = f"{title} {' '.join(labels)}"
    if NOISE.search(title) and not re.search(r"bug|fix", " ".join(labels), re.I):
        return "noise"
    if FIX.search(text):
        return "fix"
    if PERF.search(text):
        return "perf"
    if FEATURE.search(text):
        return "feature"
    return "other"


def trim(text, n):
    text = re.sub(r"<!--.*?-->", "", text or "", flags=re.S).strip()
    return text if len(text) <= n else text[:n] + " …"


def collect(repo, category, since):
    entry = {
        "repo": repo,
        "category": category,
        "releases": [],
        "prs": {"fix": [], "perf": [], "feature": [], "other": []},
        "counts": {},
    }
    since_iso = since.isoformat()

    for rel in gh_json(f"repos/{repo}/releases?per_page=20"):
        if (rel.get("published_at") or "") >= since_iso and not rel.get("draft"):
            entry["releases"].append({
                "tag": rel["tag_name"],
                "name": rel.get("name") or rel["tag_name"],
                "published_at": rel["published_at"][:10],
                "prerelease": rel.get("prerelease", False),
                "url": rel["html_url"],
                "notes": trim(rel.get("body"), 2500),
            })

    counts = {"fix": 0, "perf": 0, "feature": 0, "other": 0, "noise": 0}
    for page in range(1, 5):
        prs = gh_json(f"repos/{repo}/pulls?state=closed&sort=updated&direction=desc&per_page=100&page={page}")
        for pr in prs:
            merged = pr.get("merged_at")
            if not merged or merged < since_iso:
                continue
            author = (pr.get("user") or {}).get("login", "")
            labels = [lb["name"] for lb in pr.get("labels", [])]
            kind = "noise" if BOTS.search(author) else classify(pr["title"], labels)
            counts[kind] += 1
            if kind == "noise":
                continue
            item = {
                "number": pr["number"],
                "title": pr["title"],
                "url": pr["html_url"],
                "merged_at": merged[:10],
                "author": author,
                "labels": labels,
            }
            if kind in ("fix", "perf", "feature"):
                item["body"] = trim(pr.get("body"), 600)
            entry["prs"][kind].append(item)
        if len(prs) < 100 or (prs and prs[-1]["updated_at"] < since_iso):
            break

    for kind, cap in (("fix", 40), ("perf", 20), ("feature", 30), ("other", 15)):
        entry["prs"][kind] = entry["prs"][kind][:cap]
    entry["releases"] = entry["releases"][:10]
    entry["counts"] = counts
    return entry


def load_repos(path):
    repos = []
    for line in Path(path).read_text().splitlines():
        line = line.split("#", 1)[0].strip()
        if line:
            parts = line.split()
            repos.append((parts[0], parts[1] if len(parts) > 1 else "other"))
    return repos


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--since", default=(dt.date.today() - dt.timedelta(days=7)).isoformat())
    ap.add_argument("--repos", default=str(SKILL_DIR / "data" / "github-repos.txt"))
    ap.add_argument("--out")
    args = ap.parse_args()
    since = dt.date.fromisoformat(args.since)

    result = {
        "since": args.since,
        "generated_at": dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds"),
        "repos": [],
        "errors": [],
    }

    def run(rc):
        try:
            return collect(rc[0], rc[1], since)
        except Exception as exc:
            result["errors"].append({"repo": rc[0], "error": str(exc)})
            return None

    with ThreadPoolExecutor(max_workers=8) as pool:
        for entry in pool.map(run, load_repos(args.repos)):
            if entry and (entry["releases"] or any(entry["prs"].values())):
                result["repos"].append(entry)

    text = json.dumps(result, indent=1, ensure_ascii=False)
    if args.out:
        Path(args.out).write_text(text)
        n_rel = sum(len(r["releases"]) for r in result["repos"])
        n_fix = sum(len(r["prs"]["fix"]) for r in result["repos"])
        n_feat = sum(len(r["prs"]["feature"]) for r in result["repos"])
        print(
            f"{len(result['repos'])} active repos, {n_rel} releases, {n_feat} feat PRs, "
            f"{n_fix} fix PRs, {len(result['errors'])} errors -> {args.out}",
            file=sys.stderr,
        )
    else:
        print(text)


if __name__ == "__main__":
    main()
