# Agents & Voice AI insights: <Mon D> to <Mon D, YYYY>

<N> GitHub repos, <N> X posts, <N> Reddit threads, and <N> web sources reviewed against `GetStream/Agents` (`<short sha>`).

## TL;DR

> 3 to 6 bullets, most important first. Each bullet says what happened in the ecosystem (LiveKit, Pipecat, Retell, Reddit, X, or speech models) and what it means for Stream Agents.

## Recommended actions

| # | Action | Target area | Why | Effort |
|---|---|---|---|---|
| 1 | Example action | `acceleration/internal/phone/` | Concrete user/competitive impact | S |

Effort: S (< 1 day), M (days), L (weeks). Keep to 3 to 8 defensible actions backed by findings below.

## Since the last two reports (<date>, <date>)

*(Omit on the very first run, or note "First recorded run — baseline established.")*

### Resolved or improved
- **<Change>**: one sentence with PR/commit link.

### Still open
| Action | Open since | Status now |
|---|---|---|
| ... | ... | ... |

## Competitor releases & engineering updates

### LiveKit (`livekit/agents`, `livekit/agents-js`, `livekit/sip`, `livekit/livekit-wakeword`)

For each notable release or PR: [Title](url), one or two sentences on what changed, then **Us:** verdict with evidence (`acceleration/internal/...:line`).

### Pipecat & Daily (`pipecat-ai/pipecat`, `smart-turn`, `stt-benchmark`)

### Retell AI (changelog, SDKs, launches)

### Vapi, ElevenLabs & speech/model providers (OpenAI, Gemini, Deepgram, Cartesia)

## On X this week

- **@handle** ([post](https://x.com/...), <Mon D>): what was announced or debated and the "so what" for Stream Agents.

Highlight activity from **LiveKit** (`@livekit`, `@dsa`, `@davidzh`, `@shayneparlo`, `@theomonnom`), **Pipecat/Daily** (`@pipecat_ai`, `@trydaily`, `@kwindla`, `@JonPTaylor`), **Retell AI** (`@retellai`), and broader Voice AI builders. Always present; if X collection was partial, say so here.

## Community pulse: Voice AI Reddit

### Recurring practitioner pain points & build-vs-buy debates

- **<Thread or theme>** ([r/subreddit](https://www.reddit.com/...)): what builders report hitting in production, which stacks they pick (LiveKit vs Pipecat vs Retell vs Vapi), and **Us:** whether `GetStream/Agents` solves it (`path:line`).

### Competitor-specific threads (LiveKit, Pipecat, Retell)

## Emerging Voice AI best practices: how Stream Agents compares

| Practice | Who is leading | Us | Evidence | Recommendation |
|---|---|---|---|---|
| Semantic turn detection | LiveKit, Pipecat Smart Turn, Retell | ... | `acceleration/internal/audiofloor/...` | ... |

Verdicts: **Ahead**, **On par**, **Partial**, **Gap**, **In flight**, **N/A**. Follow the table with a short paragraph explaining the highest-leverage **Gap** or **Partial** items.

## Signals to watch

Pricing shifts, new speech-to-speech or low-latency STT/TTS models, acquisitions, and early developer sentiment worth monitoring (not yet actionable).

## Method and coverage

Window, collector backends used (GitHub via `gh`, X backend + post count, Reddit backend + subreddit/thread count, web sources fetched), collector errors, and anything not checked.
