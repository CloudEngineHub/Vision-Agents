![StreamAgents](assets/stream_agents.png)

Stream Agents is a Go backend for building text, voice and video agents, with server SDKs for Python, Node, Go, Ruby, PHP, .NET and Rust.

You can build AI/agentic apps like Muse, Decagon and Harvey in a day.

Built for speed & sovereign AI.

#### It's faster to build agents:

1. Agents are defined in a folder structure + YAML
2. SDKs handle chat/audio client and state
3. All the components you need are integrated with sensible defaults. (Guardrails, Knowledge, Routing, Connectors, Sandboxes, skills, telephony)

#### Performance is excellent:

1. Go runs with high concurrency and great performance
2. The edge acceleration offloads your backend and lowers latency
3. Audio forwarding is optimized with WARP similar to OpenAI

#### Sovereign AI

1. The combination of routing, persistence and memory makes it easy to switch the underlying models.
2. Stay in control of how costs scale.
3. Start with the frontier models and run your own when it makes sense.

## Skill

The skill enables you to build complex AI apps in hours:

* Ask Claude/Cursor/Lovable to setup Stream, with getstream.io/SKILL.md

## Quickstart

The heavy lifting is done in Go. But you can use the agents in any environment:

Pick your backend language:

* [Python](https://getstream.io/agents/docs/quickstart/?server=python)
* [Go](https://getstream.io/agents/docs/quickstart/?server=go-golang)
* [Node](https://getstream.io/agents/docs/quickstart/?server=javascript)
* [Ruby](https://getstream.io/agents/docs/quickstart/?server=ruby)
* [PHP](https://getstream.io/agents/docs/quickstart/?server=php)
* [.NET](https://getstream.io/agents/docs/quickstart/?server=dotnet-csharp)
* [Rust](https://getstream.io/agents/docs/quickstart/?server=rust)

Then add chat, voice and video to your app with a client SDK:

* [Swift](https://getstream.io/agents/docs/quickstart/?client=swift)
* [Kotlin](https://getstream.io/agents/docs/quickstart/?client=kotlin)
* [React](https://getstream.io/agents/docs/quickstart/?client=react)
* [Flutter](https://getstream.io/agents/docs/quickstart/?client=flutter)
* [React Native](https://getstream.io/agents/docs/quickstart/?client=react-native)

## Agent Folders and CLI

The fastest way to define an agent is using the folder structure

You can quickly create a folder using the CLI

```bash
curl -fsSL https://getstream.io/cli.sh | bash
getstream agents init my-agent --template text
```

The structure looks something like this:

```text
agents/my-agent/
  knowledge/       ← indexed markdown and URLs
    faq.md
    urls.yaml
  skills/          ← skills loaded as needed
    research.md
  simulations/
  agent.yaml       ← config for the agent
  routing.yaml     ← routing
  instructions.md  ← system prompt
  guardrail.md     ← prevent abuse
```

After you create an agent you can quickly test it

```bash
getstream agents test my-agent
```

Note that you can also configure agents through the SDKs or dashboard.




## Client Side/ Browser & App

You can create a session for persistence.
After the session is created, you can uses responses.create across all supported LLMs.

```ts
import { Client } from "@stream-io/stream-agents";

const api = new Client({ apiKey: "your_api_key" });
await api.setUser("jlahey", userToken); // a token your backend minted for this user

const session = await api.agent("support").sessions.create();
await session.responses.create("Do I have any open support cases?");

for await (const event of session.events()) {
  if (event.kind === "response_delta") console.log(event.text);
  if (event.kind === "responded") break;
}
```

Also note how the agent is referenced by use case. IE "support" and not the name of the model.
The design here is that it should be trivial to switch from a frontier model to open or your own.

Full apps with chat, voice and tools, one per client SDK:

* [Kotlin](https://github.com/GetStream/stream-agents-android/tree/develop/stream-agents-android-sample)
* [Swift](https://github.com/GetStream/stream-agents-swift/tree/main/DemoApp)
* [Flutter](https://github.com/GetStream/stream-agents-flutter/tree/main/examples/flutter_assistant)

## Tool Calling

Any backend SDK can provide tools to the agent. Tools are registered once for the app, and each agent's `agent.yaml` names the ones it uses in a tool group. Here's a Python based example:

```python
import asyncio

from vision_agents.core.llm import ToolCallContext
from vision_agents.plugins import stream

client = stream.Client()


@client.tools.register()
async def customer_case_lookup(tool_call_context: ToolCallContext) -> list:
    """Look up the user's open support cases."""
    user = tool_call_context.user
    if not user.id:
        raise ValueError("unknown user")
    # pretend this calls your CRM
    return await crm.open_cases(user.id)


asyncio.run(client.run_dispatch())
```


## Examples / What can you build

Stream's [ask AI](https://getstream.io/) feature runs on this framework. It uses knowledge, skills, connectors and sandbox.
The sandbox allows it to answer questions about the SDKs code. It replaces Inkeep and Zendesk for us:

https://github.com/user-attachments/assets/c931c5ff-f7fc-4f72-8b18-89f181ddb08a

[Nora is our moderation support agent](https://getstream.io/moderation/). Simple LLM, decision models and traditional classifier models spot abuse.
Nora then reviews the context of a user's profile, past abuse etc to make a moderation decision.



* Public and more advanced demos/tutorials coming soon

## Simple Examples

* Go examples: [`GetStream/stream-agents-go/examples`](https://github.com/GetStream/stream-agents-go/tree/main/examples) (`quickstart`, `text`, `voice`, `dispatch`, `caregiving`)
* Flutter examples: moved to [GetStream/stream-agents-flutter](https://github.com/GetStream/stream-agents-flutter)
* Python examples: moved to [GetStream/stream-agents-python](https://github.com/GetStream/stream-agents-python)

## Features included

* [Acceleration](https://getstream.io/agents/docs/): Go + Edge servers means amazingly fast agents
* [Voice](https://getstream.io/agents/docs/quickstart/) & [Video](https://getstream.io/agents/docs/video/)
* [Routing](https://getstream.io/agents/docs/router-intro/) for [LLM](https://getstream.io/agents/docs/llm/) and [STT](https://getstream.io/agents/docs/stt/)
* [Connectors](https://getstream.io/agents/docs/connectors/) for [Slack](https://getstream.io/agents/docs/connectors/slack/)/[WhatsApp](https://getstream.io/agents/docs/connectors/whatsapp/)/Linear etc
* [Tools](https://getstream.io/agents/docs/tool-calling-and-dispatch/) & [MCP](https://getstream.io/agents/docs/connectors/mcp/)
* Telephony: [accepting calls](https://getstream.io/agents/docs/telephony/accepting-calls/) and [making calls](https://getstream.io/agents/docs/telephony/making-calls/)
* [Cost controls](https://getstream.io/agents/docs/spend-limits/)
* [Memory](https://getstream.io/agents/docs/memory-and-persistence/) & [knowledge](https://getstream.io/agents/docs/knowledge-and-skills/)
* Chat/agent persistence, see [sessions](https://getstream.io/agents/docs/sessions/)
* [Sandbox/VM](https://getstream.io/agents/docs/harness-and-sandbox/)
* [Search](https://getstream.io/agents/docs/creating-an-agent/)

## Simulations & Monitoring

Agent [simulations](https://getstream.io/agents/docs/simulations-and-evals/) and [monitoring](https://getstream.io/agents/docs/agent-monitoring/) are built-in.


Simulations play scripted callers against your agent so you can catch regressions before you ship.

https://github.com/user-attachments/assets/8b294cc6-e7cf-45c0-a2c9-122d91e131b5


## Cost Transparency

It's very easy for AI costs to spiral out of control. We aim to give you the tools you need to keep costs under control

* It's extremely easy to switch model
* Session monitoring shows you stats about token usage. So you can optimize tools/skills etc to reduce token usage
* Aggregated stats show token usage for skills, tools across all your tools
* [Tags](https://getstream.io/agents/docs/sessions/#models-cost-tags-and-incognito) allow you to track specific customers, products etc
* Spending limits

Set daily, weekly and monthly spend limits in
USD on the organization, API keys, users, apps and teams.
See [spend limits](https://getstream.io/agents/docs/spend-limits/).


https://github.com/user-attachments/assets/7f4a028b-7cf3-4194-a894-fdbb72aa2109


## Connectors

Connectors give an agent a provider's tools, or let people talk to it on a messaging channel.
Add one in `agent.yaml` or the dashboard, with no code. Any other MCP server can be added as a
custom connector. See the [connectors docs](https://getstream.io/agents/docs/connectors/).

* Messaging channels: Slack bot, WhatsApp, SMS (Telnyx), iMessage (Linq)
* Communication: Slack, Gmail
* Documents: Notion, Google Docs, Google Drive
* Scheduling: Google Calendar, Calendly, Cal.com
* Project management and engineering: Linear, GitHub, Sentry
* Customers and revenue: Salesforce, HubSpot, Gong
* Commerce: Shopify, Instacart
* Analytics: BigQuery, Metabase

## Benchmarks

The open-source [agents-benchmark](https://github.com/GetStream/agents-benchmark) repo tracks voice
and chat latency, RTC audio/video latency, concurrency, SDK size, and agentic build speed (how fast
you can build an app with Claude Code, Cursor, etc.).

Latest voice & RTC run (Dec 8, 2026, `us-east4` server, 96 voice calls & 420 RTC probes across
US-East, US-West, and EU, 0 errors, identical Deepgram Flux + GPT-6 Luna + Inworld TTS stack):

* **Voice agent TTFA p50:** Stream Agents was **281–481 ms faster than LiveKit** across all three
  regions (`1638–1778 ms` vs `1919–2139 ms`), and faster on TTFA average (`1770–2053 ms` vs
  `2060–2134 ms`) and total turn time p50 (`6380–6619 ms` vs `6837–7439 ms`).
* **Audio RTC latency:** Stream Video Edge was faster than LiveKit Cloud in all three regions
  (`3.4–10.4 ms` vs `5.2–11.7 ms` RTT avg) with tighter p95 jitter; 640x360 VP8 video RTC was
  closely matched (`10.5–16.9 ms` vs `9.7–16.9 ms` RTT avg).
* **Mobile SDK binary size (`arm64` download delta):** Closely matched between Stream Video RTC
  and LiveKit on Android (+8.24 MB vs +7.51 MB), iOS (+9.04 MB vs +8.49 MB), Flutter (+8.21 MB vs
  +8.17 MB), and React Native (+7.05 MB vs +6.32 MB).

See the [Stream Agents benchmarks guide](https://getstream.io/agents/docs/benchmarks/) and full
reproducible reports in
[github.com/GetStream/agents-benchmark](https://github.com/GetStream/agents-benchmark).

## Alternatives

How Stream Agents compares to the alternatives, see
[Stream vs alternatives](https://getstream.io/agents/docs/alternatives/):

* OpenAI or Anthropic directly
* Agent frameworks: Eve, AI SDK, LangChain
* Routers: OpenRouter, Bifrost, LiteLLM
* Voice AI frameworks: LiveKit, Pipecat, Retell, Agora, Vapi
* Support SaaS: Sierra, Decagon, Serval

## Free tier

You can [run it yourself](https://getstream.io/agents/docs/self-hosting/), or use the hosted
version. Its free tier has generous limits:

* $25 of inference and other costs included
* 50k agent hosting minutes / month
* 150k AI infra text messages
* 500 concurrent agents
* 10k monthly active agent users
* 1M API calls
* 1M records storage
* Custom voices
* Team collaboration

Past those limits, usage costs:

| What | Price |
| --- | --- |
| AI voice infra | $0.002 / min |
| AI infra text | $0.0001 / message |
| Audio RTC | $0.30 / 1k participant min |
| SD video RTC | $0.75 / 1k participant min |
| Stored records | $1.50 / 1M after first 1M |
| Bandwidth | $0.10 / GB |
| Tokens, telephony, knowledge, search & other forwarded costs | cost + 5% + payment fees |

See [agent pricing](https://getstream.io/agents/pricing/).

## FAQ

### Is Stream Agents HIPAA compliant?

Yes. Stream is HIPAA compliant with a Business Associate Agreement (BAA), alongside SOC 2 Type II,
ISO 27001, and GDPR compliance, encryption in transit and at rest, audit logs, and dedicated
single-tenant shards. Because Stream Agents is built around Sovereign AI, you also control which
providers touch PHI: route only to HIPAA-eligible model and telephony vendors, use zero-retention
sessions, or self-host the source-available Go stack and open-weight models on your own infrastructure.
See [Stream security](https://getstream.io/security/) and
[healthcare solutions](https://getstream.io/chat/solutions/healthcare/).

## License

The source code in this repository is licensed under the [Elastic License 2.0](LICENSE) (ELv2),
from Stream.io, Inc. You may use, copy, distribute, modify, and self-host it. You may not provide
it to third parties as a hosted or managed service that gives them access to a substantial set of
its features, or alter, remove, or obscure its licensing, copyright, or other notices.

Versions released before the move to ELv2, up to and including `accelerate-v0.6.<LAST_APACHE_TAG>`,
were released under the Apache License 2.0 and remain available under it.

The client and server SDKs live in their own `stream-agents-*` repositories and stay under the
Apache License 2.0.

"Stream" and "Stream Agents" are trademarks of Stream.io, Inc. The license does not grant any
rights to them.
