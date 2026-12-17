# Subskill: Git analysis (LiveKit, Pipecat, Retell, Vapi, ElevenLabs)

Goal: surface meaningful releases, architecture shifts, and bug fixes across competing voice AI agent frameworks and SDKs.

## Inputs
- `$OUT/github.json`: releases and merged PRs (`fix`, `perf`, `feature`, `other`) per repo in `data/github-repos.txt`.
- `$OUT/agents.json`: our own capability map, providers, recent commits, and open PRs.

## What to look for per stack

- **LiveKit (`livekit/agents`, `livekit/agents-js`, `livekit/sip`, `livekit/livekit-wakeword`)**:
  - Turn detection / end-of-utterance models, barge-in, preemptive generation, background audio / ambient sound
  - SIP / telephony fixes (REFER warm transfers, DTMF, caller ID, ringback, trunk failover)
  - New LLM/STT/TTS/STS plugins, LiveKit Inference router changes, MCP / tool calling, evals / testing helpers
  - Open-source wake word releases or benchmarks
- **Pipecat (`pipecat-ai/pipecat`, `smart-turn`, `stt-benchmark`, `pipecat-client-web`)**:
  - Pipeline frame/transport changes (WebRTC, Daily, Twilio/Telnyx/Plivo WebSockets)
  - Smart Turn model releases & endpointing improvements
  - STT/TTS TTFB and WER benchmarks
  - Multi-agent / Pipecat Flows / function calling / context aggregation
- **Retell AI (`RetellAI/*`) & Vapi (`VapiAI/*`)**:
  - SDK schema additions reveal new platform features before blog posts (e.g., new webhook events, batch call options, conversation flow nodes, warm transfer options, AMD/voicemail flags, new STT/TTS/LLM model enums, HIPAA/data-residency flags)
- **ElevenLabs (`elevenlabs/cli`, SDKs)**:
  - ElevenLabs Agents CLI workflows (`sync`, `push`, evals, versioning), new Flash/Scribe models, tool & MCP integrations

## Deep dives
Pick the 5 to 10 most consequential PRs/releases and inspect them with `gh pr view <n> --repo <owner>/<repo>` or `gh release view <tag> --repo <owner>/<repo>` before writing verdicts.
