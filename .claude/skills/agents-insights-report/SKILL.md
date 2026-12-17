---
name: agents-insights-report
description: Produces a PDF insights report on the Voice AI and real-time AI agents ecosystem (LiveKit, Pipecat, Retell AI, Vapi, ElevenLabs, Voice AI Reddit communities, and X activity) cross-checked against GetStream/Agents (`acceleration/`), and optionally posts it to Slack (#agents). Use when asked for an agents insights report, voice AI competitive digest, what LiveKit/Pipecat/Retell shipped recently, or voice AI Reddit and X trends.
---

# Agents insights report

Stream Agents (`GetStream/Agents`) powers **real-time voice, video, text, and telephony AI agents** through our Go model router (`acceleration/`). Judge every finding against those workloads. The deliverable is a report: don't implement code changes.

The report answers three questions for the Agents team:
1. What did LiveKit, Pipecat, Retell AI, Vapi, ElevenLabs, and model providers ship or fix recently, and how do we compare?
2. What are practitioners struggling with and debating on Voice AI Reddit (`r/AIVoice_Agents`, `r/voiceagents`, `r/VoiceAutomationAI`, `r/AI_Agents`, `r/livekit`, `r/pipecat`, `r/RetellAI`) and on X?
3. Which emerging Voice AI best practices (turn detection, barge-in, telephony/SIP, evals, multi-agent handoffs, omnichannel) matter most, and where are our gaps?

Arguments (optional): a look-back window like `14d` or `30d`, or `no-slack` to skip Slack posting (e.g. when invoked by `happy-monday`).

Defaults (override from the user's request):
- Window: the **last 7 days**, every run
- Agents repo: `$AGENTS_REPO` if set, else the current `Agents` checkout (`~/workspace/Agents`)
- Output: `~/agents-insights/<YYYY-MM-DD>/`
- Slack: **#agents** (`C094V4M57NE`). "Send it to me" means a DM to the requesting user instead

```
Progress:
- [ ] 0. Open run history, pull the last two reports, set the window
- [ ] 1. Collect (GitHub, X, Reddit, Agents repo probe in parallel)
- [ ] 2. X / Reddit fallback if any collector returned 0 items
- [ ] 3. Web sources (LiveKit, Daily/Pipecat, Retell, Vapi, ElevenLabs changelogs & blogs)
- [ ] 4. Triage and split news vs carry-over
- [ ] 5. Cross-check against GetStream/Agents (`acceleration/`)
- [ ] 6. Write report.md
- [ ] 7. Render PDF and verify it
- [ ] 8. Post to Slack (unless `no-slack` or invoked by `happy-monday`)
- [ ] 9. Record the run in history
```

## 0. Open run history and set the window

```bash
SKILL=~/workspace/Agents/.claude/skills/agents-insights-report
REPO=$(python3 "$SKILL/scripts/agentsrepo.py" --no-update)
STATE=~/agents-insights/history
OUT=~/agents-insights/$(date +%F); mkdir -p "$OUT"
python3 "$SKILL/scripts/ledger.py" open --dir "$STATE"
SINCE=$(python3 "$SKILL/scripts/ledger.py" window --dir "$STATE" --days 7)
python3 "$SKILL/scripts/ledger.py" recent --dir "$STATE" --out "$OUT"
```

If the user asked for a custom window (`14d`, `30d`), pass `--days N` to `ledger.py window`.
Read the paths in `$OUT/recent.json` (if any previous reports exist) so you carry open actions and changed findings forward.

## 1. Collect

The scripts load tokens from `$SKILL/.env` (falling back to `~/workspace/video-sfu/.claude/skills/new_insights/.env`). If neither exists and `rocky` is available:

```bash
source ~/.config/rocky/gcp.env 2>/dev/null || true
rocky secrets bundle create_env video-insights-report -f "$SKILL/.env"
```

Run all four collectors in parallel:

| Command | Takes | Needs |
|---|---|---|
| `python3 "$SKILL/scripts/fetch_github.py" --since "$SINCE" --out "$OUT/github.json"` | 1-2 min | `gh` logged in |
| `python3 "$SKILL/scripts/fetch_x.py" --since "$SINCE" --out "$OUT/x.json"` | < 1 min | `X_BEARER_TOKEN` (or `--backend treg`) |
| `python3 "$SKILL/scripts/fetch_reddit.py" --since "$SINCE" --allow-treg --out "$OUT/reddit.json"` | < 1 min | Reddit OAuth, RSS, or `treg` (~$0.02/run) |
| `python3 "$SKILL/scripts/agents_probe.py" --repo "$REPO" --out "$OUT/agents.json"` | < 1 min | `rg`, `gh` |

Note on `treg` spend: `fetch_reddit.py --allow-treg` makes ~13 ScrapeCreators calls (~$0.024 total) only if Reddit RSS is HTTP-429 rate-limited and OAuth is unset. `fetch_x.py --backend treg` makes ~30 calls (~$0.06) only if `X_BEARER_TOKEN` fails. Tell the user before invoking paid `treg` batch loops if total cost exceeds $0.01.

## 2. X and Reddit fallbacks

X and Reddit are required sections.
- If `fetch_x.py` exits with code 3 (missing `X_BEARER_TOKEN` or HTTP 402): retry once; then use `--backend treg` (if approved) or the web searches in [sources.md](sources.md) and state clearly in the TL;DR and Method section if X coverage is partial.
- If `fetch_reddit.py` returns 0 items (RSS 429 and no OAuth/treg): run the Reddit web searches in [sources.md](sources.md) and note partial coverage in Method.

## 3. Web sources

Fetch changelogs and blogs in [sources.md](sources.md) (keep to ~8-10 fetches). Keep only items dated inside the window (or latest major releases from the last 14 days when a changelog lacks exact day stamps).

## 4. Triage

Read the JSON files with `jq` rather than dumping full files into context:

```bash
jq '.repos[] | {repo, rel: [.releases[].tag], feat: [.prs.feature[].title], fix: [.prs.fix[].title]}' "$OUT/github.json"
jq '.posts[:40] | .[] | {handle, group, date, engagement, url, text: (.text[:220])}' "$OUT/x.json"
jq '.items[:40] | .[] | {source, date, score, comments, title, url}' "$OUT/reddit.json"
```

Keep items that change competitive posture or engineering priorities:
- Releases, pricing moves, or architectural launches from **LiveKit**, **Pipecat/Daily**, **Retell AI**, **Vapi**, **ElevenLabs**, **OpenAI Realtime**, **Gemini Live**, **Deepgram**, **Cartesia**
- Fixes to voice latency, turn detection / endpointing, barge-in, SIP/telephony, warm transfers, tool calling, streaming STT/TTS/STS, memory, or evaluation harnesses
- Recurring practitioner pain points, migration stories, and build-vs-buy debates on Voice AI Reddit
- High-signal X threads from founders, core maintainers, and production voice AI builders

Drop pure marketing fluff, hiring posts, typos, and dependency bumps. Use [subskills/git-analysis.md](subskills/git-analysis.md), [subskills/x.md](subskills/x.md), and [subskills/reddit.md](subskills/reddit.md) for per-source heuristics.

Split new vs carry-over:

```bash
python3 "$SKILL/scripts/ledger.py" seen --dir "$STATE" --out "$OUT"
```

## 5. Cross-check against GetStream/Agents

Follow the cross-check playbook in [sources.md](sources.md). Every kept finding gets a verdict (**Ahead**, **On par**, **Partial**, **Gap**, **In flight**, **N/A**) backed by real evidence from `$REPO/acceleration/` (`path:line` or PR). Never claim parity from grep counts alone — open the file.

Key areas in `acceleration/internal/`:
- Voice loop, turn detection, barge-in, echo cancel: `agent/`, `audiofloor/`, `echocancel/`, `audio/`
- Telephony, SIP, SMS, campaigns: `phone/`, `campaign/`, `channelbridge/`, `telnyxsig/`, `twiliosig/`
- Model routers & failover: `llmrouter/`, `sttrouter/`, `ttsrouter/`, `stsrouter/`, `providerfailure/`, `keypool/`
- Tools, MCP, UI, workflows: `connectors/`, `mcpevents/`, `scheduling/`, `tasks/`, `omnichannel/`
- Context, safety, evals, ops: `memory/`, `knowledge/`, `guardrail/`, `policy/`, `simulation/`, `tracing/`, `egress/`, `usage/`

## 6. Write report.md

Copy the structure of [report-template.md](report-template.md) to `$OUT/report.md`.
- Lead with TL;DR and Recommended Actions (3 to 8 concrete actions naming the target package/docs area).
- Link every item to its source URL (PR, release, X post, Reddit thread, changelog).
- Cite `path:line` or PRs for every claim about `GetStream/Agents`.
- Omit empty sections. Target 4 to 10 PDF pages.

## 7. Render the PDF and check it

```bash
python3 "$SKILL/scripts/render_pdf.py" "$OUT/report.md" "$OUT/agents-insights-$(date +%F).pdf"
```

Read the PDF back (or verify page count and text with `pypdf` / Read tool) to confirm tables, links, and headings rendered cleanly with no cutoffs.

## 8. Post to Slack

Skip this step if the user said `no-slack` / "don't post" or when called inside `happy-monday` (which posts one combined PDF).
Default channel: **#agents** (`C094V4M57NE`). Confirm destination before posting to a public channel unless the user explicitly instructed posting there.

Headline: `Agents insights <period>` + TL;DR bullets + top 3 actions. Upload the PDF into the headline's thread:
1. `slack_send_message` -> get `ts`
2. `slack_get_file_upload_url` with `filename` and `content_length` (`stat -f%z <pdf>`)
3. `URL='<upload_url>' && curl -sS -X POST "$URL" -H 'Content-Type: application/pdf' --data-binary @<pdf>`
4. `slack_complete_file_upload` with `file_id`, `channel_id`, `thread_ts`, and `title`

Without Slack MCP: `python3 "$SKILL/scripts/slack_upload.py" <pdf> --to C094V4M57NE --comment "<headline>"`.

## 9. Record the run in history

Write `$OUT/update.json` (`slack`, `actions`, `practices`) and run:

```bash
python3 "$SKILL/scripts/ledger.py" record --dir "$STATE" --out "$OUT" --update "$OUT/update.json"
```

Finish by returning the local PDF path, the Slack message link (if posted), and a crisp summary of the top takeaways.
