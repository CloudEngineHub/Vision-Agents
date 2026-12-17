# Subskill: Reddit (Voice AI communities & competitor threads)

Goal: capture real practitioner pain points, production failure modes, switching reasons, and build-vs-buy sentiment.

## Inputs
- `$OUT/reddit.json` `items[]` from curated Voice AI subreddits (`r/AIVoice_Agents`, `r/voiceagents`, `r/VoiceAutomationAI`, `r/AI_Agents`, `r/livekit`, `r/pipecat`, `r/RetellAI`, `r/ElevenLabs`, `r/VapiAI`) plus competitor keyword searches.

## What to look for
- **Production failure modes**: barge-in breaking in noisy environments, silent STT/TTS/LLM provider failures, fragmented debugging across vendors, 2-4s dead air during warm handoffs, SIP/Twilio/Telnyx setup friction, audio echo/clipping.
- **Stack selection & switching**: why teams start on Retell/Vapi vs LiveKit/Pipecat, at what monthly minute volume they migrate (often 50k–100k min/mo), and what breaks when they self-host.
- **Missing operational primitives**: outbound campaigns, concurrency limits, voicemail/AMD, structured post-call extraction, call recording & replay, per-tenant isolation, predictable per-minute cost.
- **Filter out spam**: Voice AI subreddits have heavy agency self-promotion and "I built a wrapper" posts. Keep only posts with concrete technical lessons, real benchmarks, or substantive community discussion in comments.
