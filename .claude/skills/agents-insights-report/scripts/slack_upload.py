#!/usr/bin/env python3
"""Upload a file to Slack with a bot/user token, for environments without the Slack MCP.

Usage: slack_upload.py FILE --to <C… channel | D… DM | U… user> [--comment TEXT] [--title TEXT]
"""

import argparse
import json
import os
import sys
import urllib.parse
import urllib.request
from pathlib import Path

import envfile


def api(method, token, params):
    req = urllib.request.Request(
        f"https://slack.com/api/{method}",
        data=urllib.parse.urlencode(params).encode(),
        headers={"Authorization": f"Bearer {token}"},
    )
    with urllib.request.urlopen(req, timeout=60) as resp:
        data = json.loads(resp.read())
    if not data.get("ok"):
        sys.exit(f"{method} failed: {data.get('error')}")
    return data


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("file")
    ap.add_argument("--to", required=True)
    ap.add_argument("--comment", default="")
    ap.add_argument("--title")
    args = ap.parse_args()
    envfile.load()
    token = os.environ.get("SLACK_BOT_TOKEN") or os.environ.get("SLACK_USER_TOKEN")
    if not token:
        sys.exit("set SLACK_BOT_TOKEN (see README.md)")

    path = Path(args.file)
    data = path.read_bytes()
    channel = args.to
    if channel.startswith("U"):
        channel = api("conversations.open", token, {"users": channel})["channel"]["id"]

    up = api("files.getUploadURLExternal", token, {"filename": path.name, "length": len(data)})
    req = urllib.request.Request(up["upload_url"], data=data, headers={"Content-Type": "application/pdf"})
    urllib.request.urlopen(req, timeout=120).read()
    files = json.dumps([{"id": up["file_id"], "title": args.title or path.stem}])
    done = api(
        "files.completeUploadExternal",
        token,
        {"files": files, "channel_id": channel, "initial_comment": args.comment},
    )
    link = (done.get("files") or [{}])[0].get("permalink", "")
    print(f"uploaded {path.name} to {channel} {link}".strip())


if __name__ == "__main__":
    main()
