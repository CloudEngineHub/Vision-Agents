# agents-insights-report

An agent skill for Cursor and Claude Code that produces a PDF insights report on the Voice AI & real-time AI agents ecosystem — covering **LiveKit**, **Pipecat/Daily**, **Retell AI**, **Vapi**, **ElevenLabs**, **Voice AI Reddit communities**, and **X activity** — cross-checked against `GetStream/Agents` (`acceleration/`), and optionally posts it to Slack (`#agents`).

Modeled on `video-sfu/.claude/skills/new_insights` (`video-insights-report`).

## Usage

In this repo (or symlinked into `~/.cursor/skills/agents-insights-report` and `~/.claude/skills/agents-insights-report`):

| Prompt | Result |
|---|---|
| `Run agents-insights-report` | Last 7 days, PDF saved to `~/agents-insights/<date>/`, ready to post to `#agents` |
| `Run agents-insights-report 14d` | Last 14 days |
| `Run agents-insights-report no-slack` | Generate PDF only (also used by `happy-monday`) |

## Credentials

Scripts read `.env` in this skill directory (gitignored) and fall back to `~/workspace/video-sfu/.claude/skills/new_insights/.env`. To populate from GCP Secret Manager via `rocky`:

```bash
source ~/.config/rocky/gcp.env
rocky secrets bundle create_env video-insights-report -f .claude/skills/agents-insights-report/.env
```

| Variable | Needed for | Required? |
|---|---|---|
| `X_BEARER_TOKEN` | X API v2 timelines + keyword search | Recommended (else `--backend treg` or web fallback) |
| `SLACK_BOT_TOKEN` | Uploading PDF when Slack MCP is unavailable | Optional |
| `GITHUB_TOKEN` | GitHub API when `gh auth login` isn't active | Optional |
| `REDDIT_CLIENT_ID` / `REDDIT_CLIENT_SECRET` | Reddit OAuth API (scores + comments) | Optional (else RSS or `treg`) |

## PDF Rendering

`scripts/render_pdf.py` converts Markdown to a styled A4 PDF using Python stdlib + headless Google Chrome (`report.css`), with no `pandoc` dependency.
