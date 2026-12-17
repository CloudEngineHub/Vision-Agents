#!/usr/bin/env python3
"""Collect recent X posts from the curated voice AI handle list, plus a capped keyword search.

Usage: fetch_x.py [--since YYYY-MM-DD] [--per-account 10] [--handles FILE] [--out FILE]
                  [--backend x-api|treg|xai] [--search QUERY] [--search-max 50]

Backends:
  x-api (default)  X_BEARER_TOKEN. Each account's timeline since --since, newest first, capped at
                   --per-account posts, without replies and retweets. Then one recent-search call
                   (last 7 days, relevancy order) for --search, capped at --search-max posts.
  treg             Uses `~/.local/bin/treg` (`anyapi.x.user.posts`, ~$0.002/handle) when
                   X_BEARER_TOKEN is missing or out of credits (opt-in via --backend treg).
  xai (opt-in)     XAI_API_KEY. Grok with x_search (costly; use only when explicitly asked).

Exit code 3 when the selected backend has no key or fails outright so the caller can fall back.
"""

import argparse
import datetime as dt
import json
import os
import re
import shutil
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import envfile

envfile.load()
SKILL_DIR = Path(__file__).resolve().parent.parent
XAI_MODEL = os.environ.get("XAI_MODEL", "grok-4.7")
SEARCH_QUERY = (
    '("livekit agents" OR pipecat OR "retell ai" OR "voice ai agent" OR "voice agents" OR "smart-turn") '
    "-is:retweet -is:reply lang:en"
)


def load_handles(path):
    groups = defaultdict(list)
    for line in Path(path).read_text().splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        parts = line.split(None, 2)
        handle, group = parts[0].lstrip("@"), parts[1] if len(parts) > 1 else "other"
        groups[group].append((handle, parts[2] if len(parts) > 2 else ""))
    return groups


def x_get(path, params, token):
    url = f"https://api.x.com/2/{path}?" + urllib.parse.urlencode(params)
    req = urllib.request.Request(url, headers={"Authorization": f"Bearer {token}"})
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            return json.loads(resp.read())
    except urllib.error.HTTPError as exc:
        raise RuntimeError(f"HTTP {exc.code}: {exc.read().decode()[:300]}") from exc


def api_post(t, user, group):
    m = t.get("public_metrics", {})
    return {
        "handle": user,
        "group": group,
        "date": (t.get("created_at") or "")[:10],
        "url": f"https://x.com/{user}/status/{t['id']}",
        "text": (t.get("note_tweet") or {}).get("text") or t.get("text", ""),
        "links": [u.get("expanded_url") for u in (t.get("entities") or {}).get("urls", []) if u.get("expanded_url")],
        "engagement": m.get("like_count", 0) + 2 * m.get("retweet_count", 0) + m.get("quote_count", 0),
        "likes": m.get("like_count", 0),
        "retweets": m.get("retweet_count", 0),
        "cited": True,
    }


def via_x_api(groups, since, per_account):
    token = os.environ["X_BEARER_TOKEN"]
    start = dt.datetime.fromisoformat(since).replace(tzinfo=dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    group_of = {h.lower(): g for g, members in groups.items() for h, _ in members}
    handles = list(group_of)

    users, errors = {}, []
    for i in range(0, len(handles), 100):
        data = x_get("users/by", {"usernames": ",".join(handles[i:i + 100])}, token)
        users.update({u["id"]: u["username"] for u in data.get("data", [])})
        errors += [{"handle": e.get("value"), "error": e.get("title")} for e in data.get("errors", [])]

    def timeline(uid):
        params = {
            "max_results": max(5, min(per_account, 100)),
            "start_time": start,
            "exclude": "replies,retweets",
            "tweet.fields": "created_at,public_metrics,entities,note_tweet",
        }
        return uid, x_get(f"users/{uid}/tweets", params, token).get("data", [])[:per_account]

    posts = []
    with ThreadPoolExecutor(max_workers=8) as pool:
        futures = [pool.submit(timeline, uid) for uid in users]
        for fut in futures:
            try:
                uid, tweets = fut.result()
            except Exception as exc:
                errors.append({"error": str(exc)})
                continue
            user = users[uid]
            posts += [api_post(t, user, group_of.get(user.lower(), "?")) for t in tweets]
    posts.sort(key=lambda p: p["engagement"], reverse=True)
    if not posts and errors and len(errors) >= len(users):
        return [], errors
    return posts, errors


def via_x_search(query, since, limit, skip_handles):
    token = os.environ["X_BEARER_TOKEN"]
    earliest = dt.datetime.now(dt.timezone.utc) - dt.timedelta(days=7) + dt.timedelta(minutes=1)
    start = max(dt.datetime.fromisoformat(since).replace(tzinfo=dt.timezone.utc), earliest)
    params = {
        "query": query,
        "max_results": max(10, min(limit, 100)),
        "sort_order": "relevancy",
        "start_time": start.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "expansions": "author_id",
        "user.fields": "username",
        "tweet.fields": "created_at,public_metrics,entities,note_tweet",
    }
    data = x_get("tweets/search/recent", params, token)
    names = {u["id"]: u["username"] for u in data.get("includes", {}).get("users", [])}
    posts = [api_post(t, names.get(t.get("author_id"), "?"), "search") for t in data.get("data", [])[:limit]]
    return [p for p in posts if p["handle"].lower() not in skip_handles]


def _parse_treg_date(val):
    if not val:
        return ""
    s = str(val).strip()
    if re.match(r"^\d{4}-\d{2}-\d{2}", s):
        return s[:10]
    for fmt in ("%a %b %d %H:%M:%S %z %Y", "%Y-%m-%dT%H:%M:%S%z", "%Y-%m-%dT%H:%M:%S.%fZ"):
        try:
            return dt.datetime.strptime(s, fmt).date().isoformat()
        except ValueError:
            pass
    return ""


def via_treg(groups, since, per_account):
    treg_bin = shutil.which("treg") or os.path.expanduser("~/.local/bin/treg")
    if not Path(treg_bin).exists():
        raise RuntimeError("treg CLI not found")

    items = [(h, g) for g, members in groups.items() for h, _ in members]
    posts, errors = [], []

    def fetch_one(hg):
        handle, group = hg
        payload = json.dumps({"handle": handle, "limit": max(20, per_account * 2)})
        proc = subprocess.run(
            [treg_bin, "call", "anyapi.x.user.posts", "-d", payload, "--max-cost", "0.01"],
            capture_output=True,
            text=True,
            timeout=60,
        )
        if proc.returncode != 0:
            raise RuntimeError(proc.stderr.strip()[:200] or f"treg rc={proc.returncode}")
        raw = json.loads(proc.stdout)
        d = ((raw.get("result") or {}).get("output") or {}).get("data") or raw.get("data") or {}
        tweets = d.get("tweets") or d.get("posts") or []
        out = []
        for t in tweets:
            if t.get("isRetweet") or t.get("isReply") or str(t.get("text", "")).startswith("RT @"):
                continue
            dstr = _parse_treg_date(t.get("createdAt") or t.get("created_at"))
            if dstr and dstr < since:
                continue
            tid = t.get("id") or t.get("tweetId") or ""
            likes = int(t.get("likes") or t.get("likeCount") or 0)
            rts = int(t.get("retweets") or t.get("retweetCount") or 0)
            quotes = int(t.get("quotes") or t.get("quoteCount") or 0)
            out.append({
                "handle": handle,
                "group": group,
                "date": dstr,
                "url": t.get("url") or (f"https://x.com/{handle}/status/{tid}" if tid else ""),
                "text": t.get("text") or t.get("fullText") or "",
                "links": [u.get("expanded_url") or u.get("url") for u in (t.get("urls") or []) if isinstance(u, dict)],
                "engagement": likes + 2 * rts + quotes,
                "likes": likes,
                "retweets": rts,
                "cited": True,
            })
            if len(out) >= per_account:
                break
        return out

    with ThreadPoolExecutor(max_workers=6) as pool:
        futs = {pool.submit(fetch_one, hg): hg[0] for hg in items}
        for fut, handle in futs.items():
            try:
                posts.extend(fut.result())
            except Exception as exc:
                errors.append({"handle": handle, "error": str(exc)})
    posts.sort(key=lambda p: p["engagement"], reverse=True)
    return posts, errors


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--since", default=(dt.date.today() - dt.timedelta(days=7)).isoformat())
    ap.add_argument("--handles", default=str(SKILL_DIR / "data" / "x-handles.txt"))
    ap.add_argument("--per-account", type=int, default=10, help="max posts per account")
    ap.add_argument("--backend", choices=["x-api", "treg"], default="x-api")
    ap.add_argument("--search", default=SEARCH_QUERY, help="X recent-search query (x-api backend)")
    ap.add_argument("--search-max", type=int, default=40, help="max posts read by keyword search; 0 disables")
    ap.add_argument("--out")
    args = ap.parse_args()
    groups = load_handles(args.handles)

    if args.backend == "x-api" and not os.environ.get("X_BEARER_TOKEN"):
        print("X_BEARER_TOKEN not set: retry with --backend treg or fall back to web search.", file=sys.stderr)
        sys.exit(3)

    try:
        if args.backend == "treg":
            backend = f"treg:anyapi.x.user.posts (max {args.per_account}/account)"
            posts, errors = via_treg(groups, args.since, args.per_account)
        else:
            backend = f"x-api-v2 (max {args.per_account}/account)"
            posts, errors = via_x_api(groups, args.since, args.per_account)
            if args.search_max > 0 and posts:
                backend += f" + search (max {args.search_max})"
                known = {h.lower() for members in groups.values() for h, _ in members}
                try:
                    posts += via_x_search(args.search, args.since, args.search_max, known)
                except RuntimeError as exc:
                    errors.append({"group": "search", "error": str(exc)})
    except RuntimeError as exc:
        posts, errors = [], [{"error": str(exc)}]

    if not posts and errors:
        print(f"{backend}: {errors[0]['error'][:200]}", file=sys.stderr)
        sys.exit(3)

    result = {
        "since": args.since,
        "backend": backend,
        "generated_at": dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds"),
        "posts": posts,
        "errors": errors,
    }
    text = json.dumps(result, indent=1, ensure_ascii=False)
    if args.out:
        Path(args.out).write_text(text)
        print(f"{backend}: {len(posts)} posts, {len(errors)} errors -> {args.out}", file=sys.stderr)
    else:
        print(text)


if __name__ == "__main__":
    main()
