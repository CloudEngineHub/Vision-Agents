#!/usr/bin/env python3
"""Collect voice AI Reddit discussions across curated subreddits and competitor searches.

Usage: fetch_reddit.py [--since YYYY-MM-DD] [--config FILE] [--backend auto|oauth|treg|rss] [--out FILE]

Backends:
  oauth  Reddit OAuth API (REDDIT_CLIENT_ID / REDDIT_CLIENT_SECRET) — free, scores + comments.
  treg   ScrapeCreators via `~/.local/bin/treg` (~$0.00188/call) — scores + selftext, avoids IP 429.
  rss    Public Reddit Atom RSS feed — free, no scores/comments; may HTTP 429 from some IPs.
  auto   Uses oauth if configured, else rss (falling back to treg only if --allow-treg is passed).
"""

import argparse
import base64
import datetime as dt
import html
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import envfile

envfile.load()
SKILL_DIR = Path(__file__).resolve().parent.parent
UA = "macos:stream-agents-insights:v1.0 (by /u/getstream_dev)"


def load_config(path):
    subs, searches = [], []
    for line in Path(path).read_text().splitlines():
        line = line.split("#", 1)[0].strip()
        if not line:
            continue
        parts = line.split(None, 2)
        if parts[0] == "sub":
            subs.append((parts[1], parts[2] if len(parts) > 2 else f"r/{parts[1]}"))
        elif parts[0] == "search":
            # Last whitespace-separated token is the label.
            rest = line[len("search"):].strip()
            toks = rest.rsplit(None, 1)
            searches.append((toks[0], toks[1] if len(toks) > 1 else toks[0]))
    return subs, searches


def timeframe_for(days: int) -> str:
    if days <= 1:
        return "day"
    if days <= 7:
        return "week"
    if days <= 31:
        return "month"
    return "year"


def strip_html(s: str) -> str:
    s = re.sub(r"<[^>]+>", " ", s or "")
    s = html.unescape(s)
    return re.sub(r"\s+", " ", s).strip()


def trim(s: str, n: int = 1200) -> str:
    s = (s or "").strip()
    return s if len(s) <= n else s[:n] + " …"


def reddit_oauth_token():
    cid, sec = os.environ.get("REDDIT_CLIENT_ID"), os.environ.get("REDDIT_CLIENT_SECRET")
    if not (cid and sec):
        return None
    auth = base64.b64encode(f"{cid}:{sec}".encode()).decode()
    req = urllib.request.Request(
        "https://www.reddit.com/api/v1/access_token",
        data=b"grant_type=client_credentials",
        headers={"Authorization": f"Basic {auth}", "User-Agent": UA, "Content-Type": "application/x-www-form-urlencoded"},
    )
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.loads(r.read()).get("access_token")


def collect_oauth(subs, searches, since_ts, tf, token):
    items, errors = [], []
    headers = {"Authorization": f"Bearer {token}", "User-Agent": UA}

    def get(url):
        req = urllib.request.Request(url, headers=headers)
        with urllib.request.urlopen(req, timeout=30) as r:
            return json.loads(r.read())

    for sub, _ in subs:
        try:
            data = get(f"https://oauth.reddit.com/r/{sub}/top?t={tf}&limit=30&raw_json=1")
            for c in data.get("data", {}).get("children", []):
                d = c.get("data", {})
                if (d.get("created_utc") or 0) < since_ts:
                    continue
                items.append({
                    "source": f"r/{sub}",
                    "subreddit": d.get("subreddit") or sub,
                    "title": d.get("title", ""),
                    "body": trim(d.get("selftext") or ""),
                    "url": "https://www.reddit.com" + d.get("permalink", ""),
                    "author": "u/" + (d.get("author") or "unknown"),
                    "date": dt.datetime.fromtimestamp(d["created_utc"], dt.timezone.utc).date().isoformat(),
                    "score": d.get("score", 0),
                    "comments": d.get("num_comments", 0),
                })
        except Exception as exc:
            errors.append({"source": f"r/{sub}", "error": str(exc)})

    for q, label in searches:
        try:
            qs = urllib.parse.urlencode({"q": q, "sort": "relevance", "t": tf, "limit": 20, "raw_json": 1})
            data = get(f"https://oauth.reddit.com/search?{qs}")
            for c in data.get("data", {}).get("children", []):
                d = c.get("data", {})
                if (d.get("created_utc") or 0) < since_ts:
                    continue
                items.append({
                    "source": f"search:{label}",
                    "subreddit": d.get("subreddit", ""),
                    "title": d.get("title", ""),
                    "body": trim(d.get("selftext") or ""),
                    "url": "https://www.reddit.com" + d.get("permalink", ""),
                    "author": "u/" + (d.get("author") or "unknown"),
                    "date": dt.datetime.fromtimestamp(d["created_utc"], dt.timezone.utc).date().isoformat(),
                    "score": d.get("score", 0),
                    "comments": d.get("num_comments", 0),
                })
        except Exception as exc:
            errors.append({"source": f"search:{label}", "error": str(exc)})
    return items, errors


def collect_rss(subs, since_iso, tf):
    items, errors = [], []
    ns = {"a": "http://www.w3.org/2005/Atom"}
    for sub, _ in subs:
        url = f"https://www.reddit.com/r/{sub}/top/.rss?t={tf}&limit=30"
        req = urllib.request.Request(url, headers={"User-Agent": UA})
        try:
            with urllib.request.urlopen(req, timeout=20) as r:
                xml_bytes = r.read()
            root = ET.fromstring(xml_bytes)
            for e in root.findall("a:entry", ns):
                ts = (e.findtext("a:published", "", ns) or e.findtext("a:updated", "", ns))[:10]
                if ts and ts < since_iso:
                    continue
                link_el = e.find("a:link", ns)
                body = strip_html(e.findtext("a:content", "", ns))
                if "submitted by" in body:
                    body = body[: body.rfind("submitted by")].strip()
                items.append({
                    "source": f"r/{sub}",
                    "subreddit": sub,
                    "title": strip_html(e.findtext("a:title", "", ns)),
                    "body": trim(body),
                    "url": link_el.attrib.get("href", "") if link_el is not None else "",
                    "author": (e.findtext("a:author/a:name", "", ns) or "").lstrip("/"),
                    "date": ts,
                    "score": None,
                    "comments": None,
                })
        except Exception as exc:
            errors.append({"source": f"r/{sub}", "error": str(exc)})
        time.sleep(1.2)
    return items, errors


def _treg_call(treg_bin, endpoint, params):
    cmd = [treg_bin, "call", endpoint, "--max-cost", "0.01"]
    for k, v in params.items():
        cmd += ["-q", f"{k}={v}"]
    proc = subprocess.run(cmd, capture_output=True, text=True, timeout=60)
    if proc.returncode != 0:
        raise RuntimeError(proc.stderr.strip()[:200] or f"treg rc={proc.returncode}")
    return json.loads(proc.stdout)


def _norm_sc_post(p, source, since_ts):
    ts = float(p.get("created_utc") or p.get("created") or 0)
    if ts and ts < since_ts:
        return None
    date_str = (p.get("created_at_iso") or "")[:10]
    if not date_str and ts:
        date_str = dt.datetime.fromtimestamp(ts, dt.timezone.utc).date().isoformat()
    perm = p.get("permalink") or ""
    url = f"https://www.reddit.com{perm}" if perm.startswith("/") else (p.get("url") or "")
    return {
        "source": source,
        "subreddit": p.get("subreddit") or "",
        "title": p.get("title") or "",
        "body": trim(p.get("selftext") or ""),
        "url": url,
        "author": "u/" + (p.get("author") or "unknown"),
        "date": date_str,
        "score": int(p.get("score") or p.get("ups") or 0),
        "comments": int(p.get("num_comments") or 0),
    }


def collect_treg(subs, searches, since_ts, tf):
    treg_bin = shutil.which("treg") or os.path.expanduser("~/.local/bin/treg")
    if not Path(treg_bin).exists():
        raise RuntimeError("treg CLI not found")

    items, errors = [], []
    jobs = [("sub", s, f"r/{s}") for s, _ in subs] + [("search", q, f"search:{lbl}") for q, lbl in searches]

    def run_job(job):
        kind, val, label = job
        if kind == "sub":
            raw = _treg_call(treg_bin, "scrapecreators.reddit.subreddit.posts", {"subreddit": val, "sort": "top", "timeframe": tf})
        else:
            raw = _treg_call(treg_bin, "scrapecreators.reddit.search.posts", {"query": val, "sort": "relevance", "timeframe": tf})
        res = raw.get("result") or raw
        posts = res.get("posts") or []
        out = []
        for p in posts:
            item = _norm_sc_post(p, label, since_ts)
            if item:
                out.append(item)
        return out

    with ThreadPoolExecutor(max_workers=6) as pool:
        futs = {pool.submit(run_job, j): j[2] for j in jobs}
        for fut, label in futs.items():
            try:
                items.extend(fut.result())
            except Exception as exc:
                errors.append({"source": label, "error": str(exc)})
    return items, errors


def dedupe(items):
    seen, out = set(), []
    for it in sorted(items, key=lambda x: (x.get("score") or 0, x.get("comments") or 0), reverse=True):
        u = (it.get("url") or "").rstrip("/")
        if u and u in seen:
            continue
        if u:
            seen.add(u)
        out.append(it)
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--since", default=(dt.date.today() - dt.timedelta(days=7)).isoformat())
    ap.add_argument("--config", default=str(SKILL_DIR / "data" / "subreddits.txt"))
    ap.add_argument("--backend", choices=["auto", "oauth", "treg", "rss"], default="auto")
    ap.add_argument("--allow-treg", action="store_true", help="allow treg fallback in auto mode (~$0.00188/call)")
    ap.add_argument("--out")
    args = ap.parse_args()

    since_dt = dt.datetime.fromisoformat(args.since).replace(tzinfo=dt.timezone.utc)
    days = max(1, (dt.date.today() - since_dt.date()).days)
    tf = timeframe_for(days)
    subs, searches = load_config(args.config)

    backend = args.backend
    items, errors = [], []

    if backend in ("auto", "oauth"):
        tok = reddit_oauth_token()
        if tok:
            backend = "reddit-oauth"
            items, errors = collect_oauth(subs, searches, since_dt.timestamp(), tf, tok)
        elif backend == "oauth":
            sys.exit("REDDIT_CLIENT_ID / REDDIT_CLIENT_SECRET not set")

    if not items and backend in ("auto", "rss"):
        backend = "reddit-rss"
        items, errors = collect_rss(subs, args.since, tf)
        if not items and args.backend == "auto" and args.allow_treg:
            backend = "treg:scrapecreators"
            items, errors = collect_treg(subs, searches, since_dt.timestamp(), tf)

    if backend == "treg":
        backend = "treg:scrapecreators"
        items, errors = collect_treg(subs, searches, since_dt.timestamp(), tf)

    items = dedupe(items)
    result = {
        "since": args.since,
        "timeframe": tf,
        "backend": backend,
        "generated_at": dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds"),
        "items": items,
        "errors": errors,
    }
    text = json.dumps(result, indent=1, ensure_ascii=False)
    if args.out:
        Path(args.out).write_text(text)
        print(f"{backend}: {len(items)} posts, {len(errors)} errors -> {args.out}", file=sys.stderr)
    else:
        print(text)


if __name__ == "__main__":
    main()
