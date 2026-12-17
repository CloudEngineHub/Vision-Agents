# Sources and cross-check playbook

## Web sources (WebFetch / WebSearch; ~8-10 fetches per run)

| Source | Where | What to look for |
|---|---|---|
| LiveKit | `https://blog.livekit.io`, `https://docs.livekit.io/agents/` | LiveKit Agents releases, Inference/Cloud pricing, telephony/SIP, turn detector, wake word, visual builder |
| Pipecat / Daily | `https://www.daily.co/blog/`, `https://docs.pipecat.ai/` | Pipecat releases, Smart Turn, STT/TTS benchmarks, Daily Bots / Pipecat Cloud, WebRTC/SIP transports |
| Retell AI | `https://www.retellai.com/changelog`, `https://www.retellai.com/blog`, `https://docs.retellai.com` | Retell voice pipeline updates, latency/barge-in, warm transfers, Conversation Flow, batch calling, pricing, HIPAA/SOC2 |
| Vapi | `https://docs.vapi.ai/changelog`, `https://vapi.ai/blog` | Workflow engine, voice/STT/LLM defaults, pricing, evals, telephony |
| ElevenLabs | `https://elevenlabs.io/blog`, `https://elevenlabs.io/docs/changelog` | ElevenLabs Agents platform, Flash/Turbo TTS, Scribe STT, CLI, pricing |
| Realtime models | OpenAI Developers blog/changelog, Google AI / Gemini Live notes, Deepgram blog, Cartesia blog | New STS models, lower TTFB/TTFA, turn-taking models (Flux, Sonic, Nova, GPT Realtime, Gemini Live) |

## X fallback (when X_BEARER_TOKEN is missing or out of credits)

1. If approved, run `python3 $SKILL/scripts/fetch_x.py --since $SINCE --backend treg --out $OUT/x.json` (~$0.06 for ~30 handles).
2. Otherwise run targeted web searches with the current month and year:
   - `site:x.com (livekit OR dsa OR davidzh OR shayneparlo) <Month YYYY>`
   - `site:x.com (pipecat_ai OR trydaily OR kwindla OR JonPTaylor) <Month YYYY>`
   - `site:x.com (retellai OR Vapi_AI OR ElevenLabsDevs) <Month YYYY>`
   - `site:x.com ("voice ai" OR "voice agents" OR "livekit agents" OR pipecat OR "retell ai") (launch OR shipped OR release OR benchmark) <Month YYYY>`

Keep only posts whose date falls inside the window, and note partial X coverage in the report's Method section.

## Reddit fallback (when RSS returns HTTP 429 and OAuth/treg are unavailable)

Run web searches covering the core Voice AI communities and competitors:
- `site:reddit.com/r/AIVoice_Agents OR site:reddit.com/r/voiceagents OR site:reddit.com/r/VoiceAutomationAI <Month YYYY>`
- `site:reddit.com (livekit OR pipecat OR "retell ai") "voice" <Month YYYY>`
- `site:reddit.com/r/livekit OR site:reddit.com/r/RetellAI OR site:reddit.com/r/pipecat <Month YYYY>`

## Cross-check playbook against `GetStream/Agents`

Assign each finding a verdict: **Ahead**, **On par**, **Partial**, **Gap**, **In flight** (open PR or recent commit), or **N/A**.

### LiveKit Agents & Pipecat features / fixes
1. Read the PR diff or release note (`gh pr view <n> --repo livekit/agents` or `pipecat-ai/pipecat`).
2. Locate our counterpart in `acceleration/internal/` using `$OUT/agents.json` (`capabilities` and `providers`) plus `rg`.
3. Open the actual Go file and check whether our router already handles that failure mode or feature (e.g., barge-in cutoff, SIP REFER warm transfer, STT/TTS reconnects, tool-call streaming, semantic turn detection, wake word).
4. Record `path:line` evidence.

### Retell AI & managed platform launches (Vapi, ElevenLabs)
Retell and Vapi compete on turnkey developer speed (visual workflows, built-in telephony, warm transfers, voicemail detection, post-call extraction, simulation/evals, per-minute pricing clarity). Check:
- Does `acceleration/` support the capability directly (`phone/`, `campaign/`, `simulation/`, `guardrail/`, `connectors/`, `scheduling/`, `omnichannel/`)?
- Is it exposed cleanly in our OpenAPI spec, CLI (`getstream`), and docs (`../getstream.io/content/docs/agents/`)?

### Practitioner pain points (Reddit & X)
Map every recurring Reddit pain point (silent provider failures, fragmented STT/LLM/TTS logs, barge-in with background noise, 3-second silence during warm handoff, SIP/Twilio ops burden, cost unpredictability) directly to our code:
- Do we solve it? Cite the exact package (`providerfailure/`, `tracing/`, `audiofloor/`, `echocancel/`, `phone/`, `usage/`).
- If we solve it in code but developers don't know it, flag it as a **docs / positioning action**.
