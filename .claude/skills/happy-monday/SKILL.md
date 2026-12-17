---
name: happy-monday
description: Weekly Monday kickoff workflow for a Stream product (defaults to agents). Runs the good_morning repo sync & Slack recap, reruns Firesheep AX evaluations and Growth Genie LLM visibility benchmarks for the selected product, runs the agents-insights-report research skill, combines Firesheep + Growth Genie + Insights into one large PDF, and posts it to the product's Slack channel (#agents by default). Use when the user says "happy monday", asks for the Monday packet/briefing, or wants to rerun Firesheep, Growth Genie, and insights together.
disable-model-invocation: true
---

# Happy Monday

Weekly product pulse combining repo sync, **Firesheep** (Agent Experience & docs), **Growth Genie** (LLM visibility & competitive flips), and **Ecosystem Insights** into **one large PDF** posted to the product's Slack channel.

## Arguments

- Optional product: `agents` (default), `video`, `chat`, `activity-feeds`, `moderation`.
- Optional flags: `no-slack` (generate the combined PDF without posting), `subset` (faster Growth Genie subset check instead of full 100-prompt rerun).

### Product routing table

| Product | Slug | Slack Channel | Channel ID | Growth Genie Suites (`~/workspace/growth_genie`) | Insights Skill |
|---|---|---|---|---|---|
| **Agents** (default) | `agents` | `#agents` | `C094V4M57NE` | `agents-vs-livekit` (100p), `agents-vs-retell`, `agents-vs-langchain`, `agents-vs-eve`, `agents-vs-sierra`, `agents-vs-decagon`, `tof_agents_200`, `tof_alternatives_60` | `agents-insights-report` |
| **Video** | `video` | `#video` | `C022N8JNQGZ` | `video-vs-agora`, `video-vs-aws-ivs`, `video-vs-mux`, `video-vs-vonage`, `video-tof-awareness`, `video-tof-alternatives` | `~/workspace/video-sfu/.claude/skills/new_insights/SKILL.md` (`new_insights`) |
| **Chat** | `chat` | `#chat` | `CE5N802GP` | `chat-vs-sendbird`, `chat-vs-cometchat`, `chat-tof-awareness`, `chat-tof-alternatives` | `agents-insights-report` (or chat ecosystem section) |
| **Activity Feeds** | `activity-feeds` | `#activity_feeds` | `CSY9KAEFM` | `activity-feeds-vs-circle-so`, `activity-feeds-vs-social-plus`, `activity-feeds-tof-awareness`, `activity-feeds-tof-alternatives` | `agents-insights-report` (or feeds ecosystem section) |
| **Moderation** | `moderation` | `#moderation` | `C03GHL4JBBJ` | `moderation-vs-hive`, `moderation-vs-cinder`, `moderation-vs-safetykit`, `moderation-vs-musubi`, `moderation-vs-checkstep`, `moderation-vs-sightengine`, `moderation-tof-awareness`, `moderation-tof-alternatives` | `agents-insights-report` (or moderation ecosystem section) |

```
Progress:
- [ ] 0. Resolve product (default: agents) and create $OUT
- [ ] 1. Run good_morning (sync repos + 12h Slack summary)
- [ ] 2. Rerun Firesheep for the selected product -> $OUT/firesheep.md
- [ ] 3. Rerun Growth Genie for the selected product -> $OUT/growth-genie.md
- [ ] 4. Run agents-insights-report (with no-slack) -> $OUT/insights.md
- [ ] 5. Build one combined PDF -> $OUT/happy-monday-<product>-<YYYY-MM-DD>.pdf
- [ ] 6. Verify PDF and post headline + PDF thread reply to #<product> Slack channel
```

## 0. Setup

```bash
PRODUCT="${PRODUCT:-agents}"
DATE=$(date +%F)
OUT=~/happy-monday/$DATE/$PRODUCT
mkdir -p "$OUT"
```

## 1. Run `good_morning`

Read and execute `.claude/skills/good_morning/SKILL.md` (pull and merge latest across workspace repos in parallel without rebasing or force-pushing, and summarize the last 12h of the team Slack channel).

Also pull `~/workspace/Agents` (if present alongside/instead of `Vision-Agents`), `~/workspace/firesheep`, `~/workspace/growth_genie`, and `~/workspace/agent-skills` so Firesheep and Growth Genie run against the latest docs, skills, and suites.

Keep the local workspace repo sync summary out of the shared PDF (it is local housekeeping, not relevant to team readers). Mention any sync issues only in the chat reply.

## 2. Rerun Firesheep for `<product>`

Workspace repo: `~/workspace/firesheep`.

### When `<product>` is `agents` (default)
1. Run deterministic pack hygiene & live CLI/docs check (`~15s`, `$0`):
   ```bash
   cd ~/workspace/firesheep
   node skill-bench/bench.mjs check --label "monday-$DATE"
   ```
2. Run live coding-agent evals for all Agents tasks (`agents-react-voice`, `agents-rn-voice`, `agents-swift-voice`, `agents-android-voice`, `agents-flutter-voice`, `agents-go-worker`, `agents-python-evals`):
   ```bash
   node skill-bench/bench.mjs run --task agents --concurrency 7 --label "monday-$DATE-agents"
   ```
3. Push skill sizes + Tier 1 + live scorecard results to FireSheep MCP (dry-run check, then `--submit` if `FIRESHEEP_MCP_URL` / `FIRESHEEP_MCP_API_KEY` are configured):
   ```bash
   node skill-bench/push-firesheep.mjs --skill-sizes \
     --pack "skill-bench/reports/tier1-monday-$DATE.json" \
     --cli-check "skill-bench/reports/tier1b-monday-$DATE.json" \
     --scorecard skill-bench/reports/run-monday-$DATE-agents-*/scorecard.json \
     --submit
   ```
4. Audit key changed Agents docs pages with `python3 ~/workspace/firesheep/scripts/audit_docs_page.py --url <url> --markdown <path>`.

### When `<product>` is `video`, `chat`, `activity-feeds`, or `moderation`
1. Sync docs & scenarios in `~/workspace/firesheep` if running locally (`go run . artisan firesheep:sync-docs --docs-dir ../getstream.io/content/docs`).
2. Fetch scenarios for `<product>` via Firesheep MCP (`list_scenarios` filtered by product) and evaluate priority quickstarts/tutorials/docs using `firesheep-docs` + `firesheep-<lang>` skills and `python3 ~/workspace/firesheep/scripts/audit_docs_page.py`.
3. Batch-submit results via Firesheep MCP (`submit_evaluation_results`).

### Write `$OUT/firesheep.md`
Include:
- **Overall AX Scorecard**: composite score, delta vs prior run, Tier 1 contract checks (pass/fail), Tier 2 pass rate by SDK.
- **Skill Context Sizes**: KB / token snapshot per SDK skill.
- **Docs SEO & AI-Content Audit**: page scores and any pages flagged for AI-writing patterns or missing runnable examples.
- **Top Friction & Action Items**: concrete failing cases, confusing docs sections, and fixes to prioritize this week.

## 3. Rerun Growth Genie for `<product>`

Workspace repo: `~/workspace/growth_genie`.
Production MCP: `https://growth-genie-production.up.railway.app/mcp` (auth via `GROWTH_GENIE_MCP_API_KEY`, or local `http://127.0.0.1:8095/mcp` with `gg_local_dev_key`).

**Cost note**: live `treg` DataForSEO ChatGPT web-search scraping costs `~$0.0028/prompt` (`~$0.28` per 100-prompt suite). Before starting a live multi-suite scrape loop, tell the user the expected total spend and confirm or proceed within the agreed budget.

### When `<product>` is `agents` (default)
Run the flagship 100-prompt **Stream Agents vs. LiveKit** suite live, score it, and submit to Growth Genie:

```bash
cd ~/workspace/growth_genie
RUN_ID="monday_${DATE//-/_}"
python3 scripts/stream_vs_livekit_rerun.py --run-id "$RUN_ID" --workers 60
python3 scripts/score_stream_vs_livekit.py --run-id "$RUN_ID" --workers 30 --model gpt-4.1-mini
python3 scripts/submit_livekit_run_mcp.py \
  --run-id "$RUN_ID" \
  --label "Happy Monday ($DATE)" \
  --change-note "Weekly Monday rerun" \
  --mcp-url "${GROWTH_GENIE_MCP_URL:-https://growth-genie-production.up.railway.app/mcp}" \
  --mcp-key "${GROWTH_GENIE_MCP_API_KEY:-gg_local_dev_key}"
```

*(If `OPENAI_API_KEY` is unavailable for scoring, run `python3 scripts/prepare_score_batches.py --run-id "$RUN_ID" --batches 10` and score batches with `skills/genie-comparison/SKILL.md`.)*
Optionally also rerun `agents-vs-retell` (`scripts/stream_vs_retell_100.py`) or `tof_agents_200` / `tof_alternatives_60` if the user asks for the full product sweep.

### When `<product>` is `video`, `chat`, `activity-feeds`, or `moderation`
Rerun the product's locked suites in `~/workspace/growth_genie` (`scripts/run_all_remaining_suites.py` or the expanded 100-prompt suite scripts for that product), score answers by `skills/genie-comparison/SKILL.md` and `skills/genie-awareness/SKILL.md`, and submit runs to Growth Genie via `submit_visibility_run`.

### Write `$OUT/growth-genie.md`
Keep this section concise and action-oriented:
- **How Our Score Has Changed**: compact run-over-run trend table (`Wins`, `Losses`, `Splits`, composite score, delta vs. prior run and baseline).
- **Top 7 Things We Can Do to Improve**: ranked 1–7 by share of remaining losses, naming concrete product/docs actions and why each moves the score.

## 4. Run the Insights Report (`no-slack`)

- For `agents` (and default): read and run `.claude/skills/agents-insights-report/SKILL.md` with `no-slack` (last 7 days). Distill the full report into a compact executive summary in `$OUT/insights.md` (key competitor launches, a 3-bullet condensed Reddit/X community takeaway, and top 5 product/engineering actions) so the final combined PDF stays **at most 3 pages**.
- For `video`: read and run `~/workspace/video-sfu/.claude/skills/new_insights/SKILL.md` with `no-slack`, and distill its highlights to `$OUT/insights.md`.
- For `chat`, `activity-feeds`, or `moderation`: run `agents-insights-report` with `no-slack` (or focus the ecosystem digest on that product's competitors) and distill to `$OUT/insights.md`.

## 5. Build ONE combined PDF (<= 3 pages)

**Length target:** The combined PDF MUST be **at most 3 pages**, ordered as: **Executive Summary -> Part 1: Growth Genie (score trend + top 7 improvements) -> Part 2: Ecosystem & Community -> Part 3: Firesheep**.

Write a short executive summary to `$OUT/summary.md` (3-pillar scorecard table + Top 3 Monday actions — do **not** include local workspace repo sync details).

Build the single combined PDF with the bundled script:

```bash
HM_SKILL=~/workspace/Agents/.claude/skills/happy-monday
python3 "$HM_SKILL/scripts/build_monday_pdf.py" \
  --product "$PRODUCT" \
  --date "$DATE" \
  --summary "$OUT/summary.md" \
  --firesheep "$OUT/firesheep.md" \
  --growth-genie "$OUT/growth-genie.md" \
  --insights "$OUT/insights.md" \
  --out "$OUT/happy-monday-$PRODUCT-$DATE.pdf"
```

Verify the generated PDF (page count, readability, tables, links) before posting.

## 6. Post to Slack (`#<product>`)

Skip if `no-slack` was requested.
Look up the product's channel ID from the routing table above (`C094V4M57NE` for `#agents`, `C022N8JNQGZ` for `#video`, `CE5N802GP` for `#chat`, `CSY9KAEFM` for `#activity_feeds`, `C03GHL4JBBJ` for `#moderation`).

1. Post one crisp executive headline with `slack_send_message`:
   - Title: `Happy Monday — Stream <Product> Weekly Packet (<YYYY-MM-DD>)`
   - 1-line **Firesheep** score + delta
   - 1-line **Growth Genie** win rate / SOV + delta
   - 1-line **Ecosystem Insights** headline
   - Top 3 prioritized Monday actions
2. Upload the single combined PDF into the headline's thread:
   - `slack_get_file_upload_url` (`filename="happy-monday-<product>-<date>.pdf"`, `content_length=$(stat -f%z <pdf>)`)
   - `URL='<upload_url>' && curl -sS -X POST "$URL" -H 'Content-Type: application/pdf' --data-binary @<pdf>`
   - `slack_complete_file_upload` with `file_id`, `channel_id`, `thread_ts=<headline ts>`, and `title="Happy Monday — <Product> Packet (<date>)"`

Without Slack MCP, fall back to:
`python3 ~/workspace/Agents/.claude/skills/agents-insights-report/scripts/slack_upload.py "$OUT/happy-monday-$PRODUCT-$DATE.pdf" --to <CHANNEL_ID> --comment "<headline>"`

Finish by sharing the Slack message permalink and the local combined PDF path.
