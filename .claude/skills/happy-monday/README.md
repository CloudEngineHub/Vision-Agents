# happy-monday

Weekly Monday orchestration skill for any Stream product (defaults to `agents`).

Runs in sequence:
1. `good_morning` — syncs workspace repos and summarizes the last 12h of team Slack.
2. **Firesheep** — reruns AX evaluations, skill benchmarks, and docs audits for the selected product.
3. **Growth Genie** — reruns LLM visibility suites for the selected product and pushes scored runs to Growth Genie MCP.
4. **Insights Report** — runs `agents-insights-report` (or `new_insights` for `video`).
5. **Combined PDF** — builds one unified A4 PDF (`scripts/build_monday_pdf.py`) containing all sections with a cover banner, TOC, and clean page breaks.
6. **Slack delivery** — posts the executive headline to `#agents` (or the selected product's channel) with the combined PDF in its thread.

## Usage

- `/happy-monday` (defaults to `agents` -> `#agents`)
- `/happy-monday video` (`#video`)
- `/happy-monday chat` (`#chat`)
- `/happy-monday activity-feeds` (`#activity_feeds`)
- `/happy-monday moderation` (`#moderation`)
- `/happy-monday agents no-slack` (PDF only)
