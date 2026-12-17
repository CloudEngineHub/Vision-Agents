#!/usr/bin/env python3
"""Run history for the agents insights report, kept in ~/agents-insights/history.

Mirrors video-sfu's new_insights ledger: tracks reported URLs, open/done actions, and best-practice
verdicts across runs so every report carries the last two reports forward without repeating noise.

Usage:
  ledger.py open    --dir STATE
  ledger.py window  --dir STATE [--days 7]
  ledger.py recent  --dir STATE --out OUT [--n 2]
  ledger.py seen    --dir STATE --out OUT [--n 2]
  ledger.py record  --dir STATE --out OUT --update UPDATE.json
"""

import argparse
import datetime as dt
import gzip
import json
import re
import shutil
import subprocess
import sys
from pathlib import Path

COLLECTORS = ("github", "x", "reddit", "agents")
WINDOW_DAYS = 7
RECENT_RUNS = 2
REFRESH_DAYS = 28
MAX_REFRESH = 5
URL_RE = re.compile(r"https?://[^\s)\]>\"'`]+")
GITHUB_RE = re.compile(r"https://github\.com/(GetStream/[\w.-]+)/(pull|issues)/(\d+)$")


def today():
    return dt.date.today()


def load(state):
    path = Path(state) / "ledger.json"
    if path.exists():
        return json.loads(path.read_text())
    return {"last_run": None, "runs": [], "items": {}, "actions": {}, "practices": {}}


def norm(url):
    return url.rstrip("/.,)").split("#")[0]


def collector_items(out):
    items = {}
    out = Path(out)

    def add(url, title, kind, status=None):
        if url:
            items[norm(url)] = {"title": (title or "")[:160], "kind": kind, "status": status}

    if (out / "github.json").exists():
        for repo in json.loads((out / "github.json").read_text()).get("repos", []):
            for r in repo.get("releases", []):
                add(r.get("url"), f"{repo['repo']} {r.get('tag')}", "release", "released")
            for kind, prs in repo.get("prs", {}).items():
                for p in prs:
                    add(p.get("url"), f"{repo['repo']}#{p.get('number')} {p.get('title')}", f"pr-{kind}", "merged")
    if (out / "x.json").exists():
        for p in json.loads((out / "x.json").read_text()).get("posts", []):
            add(p.get("url"), f"@{p.get('handle')} {p.get('summary') or p.get('text', '')}", "x-post", "posted")
    if (out / "reddit.json").exists():
        for it in json.loads((out / "reddit.json").read_text()).get("items", []):
            add(it.get("url"), f"{it.get('source', '')}: {it.get('title', '')}", "reddit-post", "posted")
    return items


def cmd_open(args):
    state = Path(args.dir).expanduser()
    state.mkdir(parents=True, exist_ok=True)
    if not (state / "ledger.json").exists():
        (state / "ledger.json").write_text(json.dumps(load(state), indent=1) + "\n")
    print(state)


def cmd_window(args):
    print((today() - dt.timedelta(days=args.days)).isoformat())


def recent_runs(state, ledger, n):
    runs = [(r["date"], Path(state) / "runs" / r.get("id", r["date"]) / "report.md") for r in reversed(ledger["runs"])]
    return [(d, p) for d, p in runs if p.exists()][:n]


def recent_urls(runs):
    return {norm(u) for _, path in runs for u in URL_RE.findall(path.read_text())}


def gh_status(repo, kind, number):
    path = f"repos/{repo}/{'pulls' if kind == 'pull' else 'issues'}/{number}"
    res = subprocess.run(["gh", "api", path, "--jq", "[.state, (.merged // false)] | @tsv"], capture_output=True, text=True)
    if res.returncode:
        return None
    parts = res.stdout.strip().split("\t")
    if len(parts) < 2:
        return None
    return "merged" if parts[1] == "true" else parts[0]


def cmd_recent(args):
    state = Path(args.dir).expanduser()
    ledger = load(state)
    runs = recent_runs(state, ledger, args.n)
    dates = {d for d, _ in runs}
    urls = recent_urls(runs)
    rechecked = []
    for url in sorted(urls):
        m = GITHUB_RE.match(url)
        if not m:
            continue
        now = gh_status(*m.groups())
        old = ledger["items"].get(url, {})
        rechecked.append({
            "url": url,
            "title": old.get("title", ""),
            "then": old.get("status"),
            "now": now,
            "changed": old.get("status") is not None and now is not None and old.get("status") != now,
        })

    def age(v):
        return (today() - dt.date.fromisoformat(v["first_reported"])).days

    cutoff = (today() - dt.timedelta(days=REFRESH_DAYS)).isoformat()
    stale = sorted(((v.get("last_reported") or "", k, v) for k, v in ledger["practices"].items()
                    if (v.get("last_reported") or "") <= cutoff))
    result = {
        "reports": [{"date": d, "id": p.parent.name, "path": str(p)} for d, p in runs],
        "rechecked": rechecked,
        "open_actions": sorted(
            ({"id": k, **v, "age_days": age(v)} for k, v in ledger["actions"].items() if v.get("status") == "open"),
            key=lambda a: a["first_reported"],
        ),
        "closed_in_recent_reports": [
            {"id": k, **v} for k, v in ledger["actions"].items()
            if v.get("status") != "open" and v.get("last_reported") in dates
        ],
        "practices_in_recent_reports": [
            {"key": k, **v} for k, v in ledger["practices"].items() if v.get("last_reported") in dates
        ],
        "practices_due_for_refresher": [{"key": k, **v} for _, k, v in stale[:MAX_REFRESH]],
        "practices_known": sorted(ledger["practices"]),
    }
    Path(args.out, "recent.json").write_text(json.dumps(result, indent=1, ensure_ascii=False))
    print(
        f"last {len(runs)} reports: {', '.join(sorted(dates)) or 'none'}; "
        f"{len(result['open_actions'])} open actions -> {Path(args.out, 'recent.json')}",
        file=sys.stderr,
    )


def cmd_seen(args):
    state = Path(args.dir).expanduser()
    ledger = load(state)
    recent = recent_urls(recent_runs(state, ledger, args.n))
    result = {"in_recent_reports": [], "older": [], "status_changed": []}
    for url, cur in collector_items(args.out).items():
        old = ledger["items"].get(url)
        if not old:
            continue
        entry = {
            "url": url,
            "title": cur["title"],
            "reported": old["last_reported"],
            "was": old.get("status"),
            "now": cur.get("status"),
        }
        if old.get("status") != cur.get("status"):
            result["status_changed"].append(entry)
        else:
            result["in_recent_reports" if url in recent else "older"].append(entry)
    Path(args.out, "seen.json").write_text(json.dumps(result, indent=1, ensure_ascii=False))
    print(
        f"already reported: {len(result['in_recent_reports'])} recent, {len(result['older'])} older, "
        f"{len(result['status_changed'])} status_changed -> {Path(args.out, 'seen.json')}",
        file=sys.stderr,
    )


def cmd_record(args):
    state, out, date = Path(args.dir).expanduser(), Path(args.out), today().isoformat()
    ledger = load(state)
    update = json.loads(Path(args.update).read_text())
    known = collector_items(out)

    report = (out / "report.md").read_text()
    for url in {norm(u) for u in URL_RE.findall(report)}:
        cur = known.get(url) or {"title": ledger["items"].get(url, {}).get("title", ""), "kind": "web", "status": None}
        old = ledger["items"].get(url, {"first_reported": date})
        ledger["items"][url] = {**cur, "first_reported": old["first_reported"], "last_reported": date}

    for a in update.get("actions", []):
        old = ledger["actions"].get(a["id"], {"first_reported": date})
        ledger["actions"][a["id"]] = {
            "title": a.get("title", old.get("title", "")),
            "status": a.get("status", "open"),
            "evidence": a.get("evidence", ""),
            "first_reported": old["first_reported"],
            "last_reported": date,
        }
    for p in update.get("practices", []):
        ledger["practices"][p["key"]] = {
            "title": p.get("title", ""),
            "verdict": p.get("verdict", ""),
            "last_reported": date,
        }

    run_id, n = date, 1
    while (state / "runs" / run_id).exists():
        n += 1
        run_id = f"{date}-{n}"
    ledger["runs"].append({"id": run_id, "date": date, "slack": update.get("slack")})
    ledger["last_run"] = date
    (state / "ledger.json").write_text(json.dumps(ledger, indent=1, ensure_ascii=False, sort_keys=True) + "\n")

    run_dir = state / "runs" / run_id
    run_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy(out / "report.md", run_dir / "report.md")
    for name in COLLECTORS:
        src = out / f"{name}.json"
        if src.exists():
            with open(src, "rb") as f, gzip.open(run_dir / f"{name}.json.gz", "wb") as g:
                shutil.copyfileobj(f, g)
    print(f"recorded run {run_id}: {len(ledger['items'])} items, {len(ledger['actions'])} actions", file=sys.stderr)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("command", choices=["open", "window", "recent", "seen", "record"])
    ap.add_argument("--dir", required=True)
    ap.add_argument("--out")
    ap.add_argument("--days", type=int, default=WINDOW_DAYS)
    ap.add_argument("--n", type=int, default=RECENT_RUNS)
    ap.add_argument("--update")
    args = ap.parse_args()
    if args.command in ("recent", "seen", "record") and not args.out:
        ap.error(f"{args.command} needs --out")
    if args.command == "record" and not args.update:
        ap.error("record needs --update")
    {"open": cmd_open, "window": cmd_window, "recent": cmd_recent, "seen": cmd_seen, "record": cmd_record}[args.command](args)


if __name__ == "__main__":
    main()
