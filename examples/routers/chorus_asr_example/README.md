# chorus-asr example

chorus-asr is a floor-control speech model that hears the caller's audio and decides when they
have finished and how to handle speech over the agent, while your chosen STT transcriber writes
the words. What it does and what the router needs is in
[acceleration/deploy/chorus-asr](../../../acceleration/deploy/chorus-asr/README.md).

| Program | Pick it when | Router | What it names |
| --- | --- | --- | --- |
| [`decide_only`](decide_only/main.go) | You keep your transcriber, and take floor control from the audio | `ROUTER_CHORUS_ASR_URL` | [`agents/clinic-front-desk`](agents/clinic-front-desk/agent.yaml): `floor_control: {model: stream/chorus-asr}`, `stt: deepgram/flux-general-en`, the server's default point |

## Run

A router with a chorus-asr server (see [acceleration/README.md](../../../acceleration/README.md)),
which makes chorus-asr available to every agent on it and rules none of their floors itself:

```bash
ROUTER_CHORUS_ASR_URL=http://floor:8080
```

Each agent opts in to chorus-asr's floor control in its own `agent.yaml`, so one router serves
agents with it and without it at once:

```yaml
floor_control:            # leave it out for the router's default; {model: flow-controller} keeps the flow controller
  model: stream/chorus-asr
  max_wait_ms: 1100       # optional: how long a caller may wait once they stop
```

A router without `ROUTER_CHORUS_ASR_URL` refuses the sync of an agent that names it, saying so.

Then point the SDK at the router and run the example:

```bash
export STREAM_ACCELERATION_URL=http://localhost:<port> STREAM_ACCELERATION_CUSTOMER_ID=acme
cd decide_only && go run .
```

The program syncs `agents/clinic-front-desk`, joins a Stream call and prints a link to talk on
it, then the conversation.

## Choosing how long a caller waits

`floor_control.max_wait_ms` is the one knob: the most a caller who has finished may wait for
the answer. It chooses the measured point with the fewest cut-ins that answers within it at
p90; naming none (as `clinic-front-desk` does) takes the server's default point. A wait under
the quickest point's p90 is refused, and one whose point fails the dictation guard is kept with
a warning saying what it does to callers reading out numbers. The trade-off each point makes is in
[acceleration/deploy/chorus-asr](../../../acceleration/deploy/chorus-asr/README.md#how-long-a-caller-waits-max_wait_ms).
