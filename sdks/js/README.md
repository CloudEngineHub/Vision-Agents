# Stream Agents for JavaScript

`@stream-io/stream-agents` is the JavaScript client for the Stream acceleration backend. One package for both ends: a
Node process that runs agents, and a browser that holds a conversation with one.

Nothing here does inference or touches media. The backend joins the call, hears the caller,
answers and speaks. What arrives here are the events saying so, and what stays here is
function calling — because the functions are here.

```bash
npm install @stream-io/stream-agents
```

Node 22 or newer, or any browser. Two runtime dependencies, `@stream-io/state-store`, the store
Stream Chat keeps its state in, and `@stream-io/logger`, the logging Stream Chat and Video share:
`fetch`, `WebSocket` and Web Crypto are all taken from the runtime. `session.chat()` works with `stream-chat` 9 or 10
(10 needs Node 22.18 or newer), once `import "@stream-io/stream-agents/chat"` has run, which
loads stream-chat; an app that hands its own `StreamChat` to `client.use({ chat })` needs no
such import.

`Message`, `User`, `Call` and `RequestOptions` share their names with types in `stream-chat` and
`@stream-io/video-client`, so an app importing both renames ours on import:
`import { type Message as AgentMessage } from "@stream-io/stream-agents"`.

## The three ways to say who is calling

Which one a deployment uses is a property of the deployment rather than a choice.

| Credential | Who it is | Reaches |
| --- | --- | --- |
| `customerId` | A router with nothing in front of it, which is a laptop | everything |
| `customerId` + `setUser` | A page on that laptop | the conversations that user owns |
| `apiKey` + `apiSecret` | A process you run | everything |
| `apiKey` + `token` | A browser | the conversations that user owns |

```ts
import { Client } from "@stream-io/stream-agents";

// On your own server, with STREAM_API_KEY and STREAM_API_SECRET in the environment.
const api = new Client();

// In a browser, with a token your backend minted for this user.
const api = new Client({ apiKey: "vak_live_…", token: () => fetch("/api/token").then((r) => r.text()) });
```

A token function is asked once and its answer kept. It is asked again when the router answers
401, and the request is sent once more; when a socket is refused, and the socket dialled once
more; when the token it holds expires within a minute, read from the JWT's `exp`; and after
`setUser` or `clearUser`. Requests that need a token while one is being fetched wait for that
fetch, and requests refused together ask for one new token between them. A token passed as a
string is the only one there is, so a 401 with it is final.

Search is the one routed modality a page may reach: `api.router({ config: "healthcare" }).search("what changed in the pricing page")`.

`url` falls back to `STREAM_ACCELERATION_URL`, then Stream's hosted router, so it is only
passed for a self-hosted or local one. The hosted router routes to the nearest healthy region; to pin one region,
pass `region: "europe-west4"` or set `STREAM_ACCELERATION_REGION` instead. `customerId`, `apiKey` and `apiSecret` fall back to
`STREAM_ACCELERATION_CUSTOMER_ID`, `STREAM_API_KEY` and `STREAM_API_SECRET`. So a client made
with only an `apiKey` where `STREAM_API_SECRET` is set, as in server-side rendering, holds the
app's secret until `setUser` names a user: pass `apiSecret: ""` to a client meant to act for a
user rather than for the app.

The hosted router is reached with the app's key and a signed token; that is on by default for
it. A self-hosted deployment in `api_key` mode, or behind Stream's proxy, passes
`authenticate: true`, or sets `STREAM_ACCELERATION_AUTHENTICATE`:

```ts
const api = new Client({ url: "https://agents.example.com", authenticate: true });
```

A router running locally with nothing in front of it is reached by customer id:

```ts
const api = new Client({ url: "http://localhost:8080", customerId: "examples" });
```

A page there names its user with `setUser`, and is then that user rather than the app's
backend: it lists only their conversations, and `serverSide` is false. A server that passes
`userId` instead stays the backend, acting for that user.

`authenticate` is a switch rather than something the presence of a credential decides,
because a Stream key and secret are in the environment for plenty of reasons that have nothing
to do with this router. Off, a router reached by customer id is told the app in an unsigned
token. On, every request carries `?api_key=` and a token signed with the secret, or the user's
own token.

A page that signs somebody out calls `api.clearUser()`, and a guest from `api.guestUser()` is
acted as with `api.setUser(guest)`, which takes the token it was minted with. The router stops
taking that token a day later, so a guest from a store (the page's own, or one passed to
`guestUser`) is renewed through it once a request is refused or the token is about to expire:
with their refresh secret, anonymously, once per secret, and the request sent again as them. A
renewal answered with another guest, or one finishing after `forgetGuest`, fails with a
`ConfigurationError` rather than go on as somebody else. A guest minted on the app's backend
comes from no store and keeps its token. `api.state` holds
who that is, as `user`, for whatever must change with them. Signing out, or signing in as
somebody else, lets go of the sessions opened as the last person: a guest who becomes an account
is another person here, so carry their conversation on with `sessions.attach(id)`, which
`AgentChat` does on the next question. A page with only the app's key asks for its guest anonymously; a router that admits no anonymous
callers, Stream's hosted one for now, throws a `ConfigurationError`, and your backend mints the
guest with `guestUser` and hands it to the page instead. A page remembers
its guest in localStorage, one per app (router, key and customer), so two apps served from one
site are two guests, and its tabs renew it once between them rather than each spending its
refresh secret. Before claiming a guest for the account that signed in, a backend checks the
token the page sent: `await api.verifyUserToken(token)` is its claims, `user_id` among them,
when this app signed it and it has not expired, and undefined otherwise. A guest id on its own
proves nothing.

Signing out also disconnects the Stream Chat and Video clients `session.chat()` and
`session.video()` connected as that user, so the page stops receiving their messages and calls,
and `setUser` with somebody else does the same for the last user's. The next user's open once
those have gone, so two are never connected at once, waiting no longer than `timeoutMs` for one
that is still opening. A session asked for `chat()` or `video()` again opens them on the new
clients. A new token for the same user keeps them, and the clients handed over with `api.use()`
are the app's, so they stay connected. Once the user signed out and nobody else signed in, a
handed-over client still connected as them is refused rather than used: disconnect it on
sign-out, or call `setUser` first.

A secret belongs on a server. A browser holding one could rewrite every agent in the app,
which is why the browser passes a token instead — and why the operations that configure an
agent answer a browser with a 403 rather than trusting it.

## Resources, typed from the spec

The API is grouped by resource, with the request and response types generated from
`acceleration/api/openapi.yaml`:

```ts
const simulation = await api.simulations.create({ name, config_id, scenario, assertion });
let run = await api.simulations.run(simulation.id);
run = await api.simulations.runs.get(run.id);
await api.memories.truncate("user-123");
```

Every error the package throws extends `StreamAgentsError`, whose `retryable` says whether
the same call is safe to make again as it is and could work: a POST that got no answer is not,
since it may already have done its work. A failure raises `RouterError`, carrying the
status, the operation and what the router said went wrong. Branch on `code` (`not_configured`, `validation_failed`, ...) or `type`, not on the
message, and expect codes you do not know; quote `requestId` to support, since a 500 says only
"something went wrong". `retryAfterMs` is how long the router asked to be left, from its
`Retry-After`, such as the most of an hour a 429 for too many guests from one address names.

A request that never got an answer is a `RouterError` with status 0, its network error as
`cause`; one the caller aborted rejects with the signal's own `AbortError`, and a call missing a
path parameter with a `ConfigurationError`, so neither looks like something worth retrying.
A request that is safe to send twice (GET, PUT, DELETE, and `responses.create`, which the router
answers once per request id) is sent again after a network failure or a 429, 502, 503 or 504,
up to `maxRetries` times (2 unless the client says), waiting longer each time and as long as
`Retry-After` asks. A router that has not started answering within `timeoutMs` (60 seconds unless
the client says, 0 for no limit) is given up on the same way, as a request that never got an
answer; once the answer has begun it is not timed, so an event stream runs on. To ask again yourself after a failure that may have reached the router,
pass the same `requestId` to `responses.create`, which the router answers once per request id.
When the router took the question and only its answer was lost, it answers the retry with no
id. A retry the SDK made itself looks the turn up by what was asked, so the response it returns
still names that turn; a retry of your own comes back without one, and the turn is found in
`session.responses.items`. A question that fails is taken back out of `session.state`'s turns
only when the router never took it: it refused it (a 4xx), or it never left the device, as when
the token function threw or the connection never opened. One that may have started a turn, after
a 5xx or a connection lost before the answer, stays, since its reply may still come. A turn left with no id (an incognito session, a speech-to-speech
session, or a retry like that) has no items of its own: its `items` reject with `UnnamedTurnError`, so follow it on
`session.events()`, or read the whole session with `session.responses.items`.

A connection lost while reading a response body follows the same retry policy. Invalid JSON
is reported with the operation and request id and is not retried. Text responses remain
strings; event-stream responses return a `ReadableStream<Uint8Array>` for the caller to read.

### What a modality routes to

`api.router().routes(modality)` lists the capability shortcuts a modality offers as a choice,
default first, each with the models it resolves to now, best first. For `"image"` they are
`image-fast` and `image-quality`, either of which an agent config's `image` accepts in place of a
`provider/model`. It is server side only.

```ts
const routes = await api.router().routes("image");
for (const route of routes) {
  console.log(route.id, route.candidates.map((c) => `${c.provider}/${c.model}`));
}
```

## Spend limits and teams

A backend caps what the organization, its apps, keys, end users, teams and usage categories may
spend in each day, week, two weeks or month. Amounts are `USD`, held exactly as the millionths
of a dollar the router counts in, and never built from a fractional number: `USD.dollars(20)`,
`USD.cents(1250)`, or `USD.parse("12.50")` (a string of dollars is taken anywhere an amount is).

```ts
import { Client, USD } from "@stream-io/stream-agents";

const api = new Client(); // STREAM_API_KEY and STREAM_API_SECRET: server side only
await api.spendLimits.create({ subject: "organization", interval: "monthly", amount: USD.dollars(20_000) });

// Every key of app 1234 may spend $50 a day, and the CI key $10.
await api.spendLimits.create({ subject: "api_key", appId: "1234", interval: "daily", amount: USD.dollars(50) });
await api.spendLimits.create({
  subject: "api_key", appId: "1234", apiKey: "mz7kq2xa9b", interval: "daily", amount: USD.dollars(10), note: "CI key",
});
const [ci] = await api.spendLimits.list({ subject: "api_key", appId: "1234", apiKey: "mz7kq2xa9b" });
await api.spendLimits.setAmount(ci!.id, USD.dollars(25));
await api.spendLimits.delete(ci!.id);

// Every user of app 1234 may spend $20 a day, and user-42 $50.
await api.spendLimits.create({ subject: "user", appId: "1234", interval: "daily", amount: USD.dollars(20) });
await api.spendLimits.create({ subject: "user", appId: "1234", userId: "user-42", interval: "daily", amount: USD.dollars(50) });

// Created or changed, whichever the team needs.
await api.teams.setLimit("finance", { interval: "monthly", amount: USD.dollars(8_000) });

// Work counted under the team: one session, or everything a client does.
const session = await api.agent("docs").sessions.create({ team: "finance" });
const finance = new Client({ team: "finance" });

// Count user-42's week from now. Nothing is refunded.
await api.spendLimits.reset({
  subject: "user", appId: "1234", userId: "user-42", intervals: ["weekly"], reason: "refunded a duplicate run",
});
```

An agent whose `agent.yaml` has `tags: team: finance` counts its sessions under that team when
neither the caller's token nor the session names one.

A client built with `team` (and `usageCategories`) signs them into every token it mints, and
the router reads them from the token. A device's
token carries its own, from `api.createUserToken("user-42", { team: "finance" })`, so neither can
be passed beside a token; a session naming a team other than its token's is refused with a 400,
and a device naming one at all with a 403. What the router answers is in micros too:
`USD.fromMicros(limit.limit_micros)` prints as `$20000.00`. Work a limit refuses is a
`RouterError` of 402 `spend_limit_reached`, or 429 `user_limit_reached` for one end user's.

## A user's own accounts

A connection is one account at a connector, such as a user's Linear, that an agent's tools act
through. A backend creates one for a user, sends the user's browser to the provider's consent,
and reads whether it connected. Server side only:

```ts
const connection = await api.connections.create("linear", { userId: "alice" });
const consent = await api.connections.authorize(connection.id, {
  returnUrl: "https://app.example.com/settings",
  userId: "alice",
});
// Open consent.launch_url in a popup from a page of the return URL's origin, and post it
// consent.handoff_token. The attempt ends at consent.expires_at.

await api.connections.get(connection.id, { userId: "alice" }); // status is pending until alice consents
await api.connections.list({ userId: "alice" }); // or one connector's: { connectorId: "linear", userId }
await api.connections.delete(connection.id, { userId: "alice" });
```

`userId` is named on each call, and the SDK sends it as the owner and signs it into the token
as the user the call acts for, so the two never differ. Without it a call is about the app's own connections, which any of its
agents may be bound to. Another user's connection is not found, the same as one that does not
exist; the app's are reached whatever `userId` a call names, but `list({ userId })` lists only
that user's. Only a server holding the API secret may name a user: a device or page gets a
`ConfigurationError` before anything is sent.

`backend.actingFor(userId)` still works and is deprecated: name the user on the call instead. A
client built on it sends no user on a call that names none.

## A conversation somebody comes back to

A text conversation is kept in Stream Chat, so what was said outlives the session that
heard it.

```ts
const support = api.agent("support");
const session = await support.sessions.create({ agent_id: "ana-support" });
// Keep session.id. It is the way back to what was said.
await session.responses.create("Where is my order?");

// Later: the conversations of two projects, the one the agent answered last first.
const recent = await support.sessions.query({
  filter: { $or: [{ project_id: "orders" }, { project_id: "returns" }] },
  limit: 50,
});
// The page after it: the same filter and sort, with the cursor the page before gave.
if (recent.next_cursor) {
  const older = await support.sessions.query({
    filter: { $or: [{ project_id: "orders" }, { project_id: "returns" }] },
    limit: 50,
    cursor: recent.next_cursor,
  });
}

// The pinned ones first, then the rest by when the agent last answered.
const pinnedFirst = await support.sessions.query({
  sort: [{ field: "pinned" }, { field: "last_message_at" }],
});

// By what it was called, best match first, in one project.
const found = await support.sessions.search("order 1042", { filter: { project_id: "orders" } });

// Pin the one being held, or any by its id. The session answered carries pinned_at.
const pinned = await session.pin();
await support.sessions.unpin(session.id);
await support.sessions.update(session.id, { title: "Order 1042", pinned: true });

// On a server only: one user's conversations the review scored 2 or less, worst first.
const poor = await support.sessions.query({
  filter: { user_id: "ana", review_score: { $lte: 2 } },
  sort: [{ field: "review_score", direction: 1 }],
});

// Carry one on, running or ended, by the id of the session it was held in.
const again = await support.sessions.attach(session.id);
```

Watching a conversation that ended carries it on, which takes the router a few seconds before
the socket opens. `sessions.attach(id, { start: false })` returns the session as soon as it is
read, so a page can show the channel meanwhile, and `session.start()` opens the socket, first
declaring the `tools` and `tool_timeout_ms` given to `attach`, which carries the conversation on. A
socket that cannot be opened rejects `start()` and leaves `state.connection` `disconnected`
with the reason `unwatched` and the error as its `cause`; calling `start()` again tries again.

A filter is written with the router's own keys, typed as `SessionFilter`: `project_id` (a
string, `{ $eq }` or `{ $in: [...] }` of up to 50), `agent`, `text` (`{ $q }`, which `search`
sets), and for a server-side caller `user_id` and `review_score` (a number from 1 to 5, or
`$eq`, `$gt`, `$gte`, `$lt`, `$lte`). The keys of one object are ANDed; `$and` and `$or` take 1
to 10 filters and nest up to 3 deep; `text` and `user_id` stay at the top level or in a
top-level `$and`. Anything else is refused with a 400. A query through `agent.sessions` is
always narrowed to that agent. `sort` is a list of `{ field, direction }`, -1 (the default)
for descending and 1 for ascending: `last_message_at`; `pinned`, alone or followed by
`last_message_at`; `review_score`, server side only; or `relevance`, for a text search only.
A cursor is only good with the sort it came from. Pinning a session sets its `pinned_at` and
does not move it in `last_message_at` order; a person may pin their own conversations.

The channel is the backend's to name, so a conversation is carried on by its session id
rather than by its channel. A session id may also be one the caller picks, up to 64 of
`A-Za-z0-9_-`, passed as `id` when it is created.

`timezone` is the person's IANA zone, such as `Europe/Lisbon`, which the agent tells the date
and the hour in. Opened from a page and left out, it is the zone the browser reports for the
device, when that reads as a zone name; anywhere else nothing is read from the machine, and
`timezone: ""` sends none anywhere, leaving the user's stored zone to decide.

With `memory: { enabled: true }` the session recalls what the agent learned about the user in earlier
sessions, and keeps what it learns in this one. `filter` and `app_id` narrow what is recalled. From a page,
the memories belong to the user `setUser` signed in, and the page sends no `user_id`, because the router
refuses one from a device. From a backend, they belong to `user_id`; if you leave it out, the SDK uses the user the backend acts for, or its own user.

`session.close()` ends a conversation for everyone watching it, other pages and devices
included, and keeps everything it recorded and remembered. `session.detach()` lets go of it
without ending it, which is what a page leaving a conversation does: it goes on for whoever
else is in it, and one kept in Stream Chat that nobody watches is ended by the router a few
minutes later (a call, though, is kept going while voice is on), still keeping what it recorded, so a conversation in writing is usually let go
of rather than closed. `session.delete()`, or
`sessions.delete(id)` without a handle, deletes it with its turns and what it taught
memory. A conversation this process is not holding is renamed with `sessions.update(id, …)`,
put on its call and taken off with `sessions.startVoice(id)` and `sessions.stopVoice(id)`,
stopped with `sessions.close(id)` and forked with `sessions.fork(id, …)`.

### What the agent holds for later

`api.scheduledTasks` is the reminders and later work agents hold for the user `setUser` named:
what a person does with a reminder they already have. The agent makes one in a conversation,
and the app's backend can make one in their name; a device cannot.

```ts
const page = await api.scheduledTasks.list({ state: "active" });
const task = page.items[0];
if (task.next_run_at) {
  // Snooze: 15 minutes past the run still to come.
  const seconds = Math.ceil((Date.parse(task.next_run_at) - Date.now()) / 1000) + 15 * 60;
  await api.scheduledTasks.update(task.id, { next: { in: `PT${seconds}S` } });
}
await api.scheduledTasks.pause(task.id);
await api.scheduledTasks.resume(task.id);
const runs = await api.scheduledTasks.runs(task.id);
await api.scheduledTasks.delete(task.id);
```

A device moves a run only later: `next`, or a new `schedule`, that lands before the run still to
come is refused with a 400 whose code is `interval_too_short`, and so is `next` on a task with no
run to come. So a snooze is counted from when the run is due, not from now.

## An agent

```ts
import { Agent } from "@stream-io/stream-agents";

const agent = new Agent({
  name: "John",
  instructions: "You are a friendly assistant. Keep replies short.",
  pipeline: { llm: "llm-fast", stt: "en-low-latency", tts: "sonic_36" },
});

agent.tools.register<{ city: string }>({
  name: "get_weather",
  description: "Get the current weather for a city",
  parameters: { type: "object", properties: { city: { type: "string" } }, required: ["city"] },
  run: async ({ city }) => fetchWeather(city),
});

await agent.sync();
const session = await agent.join();
console.log(await agent.monitorURL(session));

for await (const event of session.events()) {
  console.log(event.kind, event.text);
}
```

A loop that falls 256 events behind throws an `EventsOverrunError` once it has read what it
holds, rather than going on with a hole or ending as though the conversation had. The session
answers its tool calls whether anybody reads or not, and `session.state` still holds what was
said.

`join` opens a session with voice on, and the backend joins the session's own call,
`agent:<session id>`. `chat` holds the same conversation in writing instead — the same
instructions, the same skills, the same knowledge, with nothing transcribed and nothing
spoken. `session.voice.stop()` carries a conversation on in writing and
`session.voice.start()` puts the agent back on the call. Instructions reach the backend
with `agent.sync()`: a session runs on the stored config's. Without `pipeline.config`,
`chat` and `join` select that config by the agent's name, so an agent that was never synced
under its name is refused with a 404 `there is no agent called <name>`: sync it first.

`new Agent({ timezone: "Europe/Lisbon" })` is the zone the agent's sessions are in, and `join`,
`chat`, `answer`, `reply`, `startCall` and `waitForCall` each take a `timezone` for the person on
that call, over the agent's. Neither set sends none.

The model asks for a tool over the session socket, this process runs it, and the answer
goes back the same way. A tool that throws is reported to the model, because the model is
mid-sentence waiting for it and can only say something useful if it is told. What it is told is
the error's message, cut to 1,024 characters, so a tool may throw words meant for it. The model
may repeat them to the person and the conversation keeps them, and an error from a library a tool
calls can name an internal host, a table or a value from a record. To pass on only the words you
wrote, throw those as an error of your own and say something plain for anything else:

```ts
class ToolError extends Error {} // thrown with words meant for the model

client.tools.setOnError((error, call) => (error instanceof ToolError ? error.message : `${call.name} failed`));
// or, for a Tools of your own: new Tools({ onError: ... })
```

`parameters` can also be a Zod 4 schema, or any schema that implements
[Standard JSON Schema](https://standardschema.dev), such as ArkType's or Valibot's:

```ts
import { z } from "zod";

agent.tools.register({
  name: "book_flight",
  description: "Book a flight for the caller",
  parameters: z.object({
    flight_id: z.string().regex(/^[A-Z]{2}\d{1,4}$/).describe("e.g. LH400"),
    seats: z.number().int().min(1).max(9),
    cabin: z.enum(["economy", "business", "first"]).default("economy"),
  }),
  run: async ({ flight_id, seats, cabin }) => bookings.book(flight_id, seats, cabin),
});
```

The model is told the JSON Schema the Zod schema describes, and each call's arguments are
parsed by it before `run`, which is handed what it parsed, typed from the schema. Arguments it
refuses fail the call with what was wrong, such as `seats: Too big: expected number to be
<=9`, and the model can try again. A rule JSON Schema cannot say, such as a `refine`, still
holds; the model is just not told it. A JSON Schema written out is told to the model as it is,
and its arguments reach `run` unchecked. The package does not depend on Zod.

A tool can say how the backend treats its calls. `run` is handed the arguments, then the call it
is running for, which a tool that does not need it leaves out:

```ts
agent.tools.register<{ flight_id: string }>({
  name: "book_flight",
  description: "Book a flight for the caller",
  parameters: { type: "object", properties: { flight_id: { type: "string" } }, required: ["flight_id"] },
  approval: { title: "Book flight {flight_id}?" },
  timeoutMs: 20_000,
  run: async ({ flight_id }, toolCallContext) => {
    await toolCallContext.disallowInterruptions();
    return bookings.book(flight_id, {
      user: toolCallContext.user.id,
      key: `${toolCallContext.sessionId}/${toolCallContext.id}`,
      signal: toolCallContext.signal,
    });
  },
});
```

- `interruptible: true` lets the caller talking over the agent cancel a call in flight. By
  default it keeps running and the model is told it is still going.
- `timeoutMs` is how long one call may take, in place of the session's. A call that takes
  longer fails.
- `concurrency` caps how many calls to the tool run at once. A call over the cap waits its
  turn, and its timeout keeps counting while it waits. Every tool's calls together are capped
  at 16 at once, which `agent.tools.setConcurrency(n)` changes. A `Dispatch` shares the client's
  `tools` across every session it hosts, so the cap is the worker's.
- `approval` is asked before each call runs. In writing the call waits in the `approvals` of
  `session.state` until `session.decide(id, { allowed })` answers it; a page following that
  field is told when it changes, a cancel by the model included.
  On a voice call the agent asks the caller out loud, with each `{name}` in the title filled in
  from the call's arguments, and runs the call on a yes within 15 seconds, with
  `toolCallContext.approved` set. A `{name}` that is not in `parameters` is refused when the
  tool is registered.

`toolCallContext` is the call being answered: its `id`, `sessionId`, `turnId`, the `user` whose
turn asked, and the `conversation`. A call the router sends again keeps its `id`, but the id is
the model's, unique only within a session, and a turn written again calls with new ones: make a
side effect happen once with `sessionId` and `id` together. `user.id` and `conversation.custom`
are what the router was told, not proof: a device with an anonymous token names its own user,
and whoever created the session wrote its custom, so check anything a call authorizes against
your own records. A call cancelled, as when the caller talks over the agent, fails at once and
its result is no longer waited on; `signal` aborts then, and when the call times out or its
session ends, so pass it to whatever the tool waits on. `update(text)` says how the call is
going: a voice agent tells the caller in its own words once nobody is talking.
`disallowInterruptions()` keeps the call
going from then on, for a write that must not stop halfway, and rejects with a
`CallNotHeldError` when the call had already been stopped, so the write never starts. A call the router addresses to another
watcher of the session (`run: false`) is left for whoever runs it.

A function shows the model a picture by returning a `ToolOutput`: its `text`, and `images`
as URLs or data URIs, which the model sees with that call's result.

```ts
run: async () => new ToolOutput({ text: "The desk, just now.", images: [{ url: dataUri }] }),
```

A running session can be given more functions, such as the ones a card shown in it brings, and
have them taken back:

```ts
await session.addTools(new Tools().register({ name: "reserve_table", description: "Reserve a table", run: reserve }));
await session.removeTool("reserve_table");
```

They are that session's alone and run here, as the ones it opened with do. The router waits for
the reply in progress and every call in flight before either answers, and the model is offered
the change from its next turn, so neither is awaited from inside one of the session's functions.
A name the session already has is refused with a 409: to change a function, remove it, then add
it again. Only the kind of caller that opened the session may change its tools (403 otherwise),
and an add or a removal whose answer was lost, or was a failure other than a 4xx refusal, keeps
the function running until the name is added or removed again. `session.fork()` runs the
functions the session runs when it forks, which are the tools the router copies to the fork.

In React, `useTool` from `@stream-io/stream-agents/react` offers a component's own function
while it is mounted, and withdraws it when it unmounts or the session or name changes:

```tsx
import { useTool } from "@stream-io/stream-agents/react";

function CheckoutPage({ session }: { session: Session | undefined }) {
  const [cart] = useCart();
  const failure = useTool(session, {
    name: "read_cart",
    description: "What is in the person's cart right now",
    parameters: z.object({}),
    run: async () => JSON.stringify(cart),
  });
  // ...
}
```

What the model is told of the tool is sent once per session and name; each call runs the latest
`run`, so a re-render with new state sends nothing. A removal waits for the add before it, and
an add that was refused, such as the 409 for a name the session already has, is not followed by
one. The hook answers the last add or removal that failed, or undefined.

## Agent dispatch

A caller reached a Stream call over SIP, or somebody wrote in a channel, and the router
found out by webhook. The agent, though, runs in your process. So the worker connects out
and waits, and the router pushes work down the connection as it arrives — nothing you run
has to be publicly reachable.

```ts
import { Agent, Dispatch } from "@stream-io/stream-agents";

const dispatch = new Dispatch({ capacity: 4 });

dispatch.onCall(async (call) => {
  const agent = new Agent({ name: "John", pipeline: { config: "support" } });
  const session = await agent.answer(call);
  await session.wait();
});

dispatch.onMessage(async (message) => {
  if (message.sessionId) {
    await dispatch.answer(message);
    return;
  }
  const session = await dispatch.sessionFor(message, () => new Agent({
    name: "John", pipeline: { config: "support" },
  }));
  const images = (message.images ?? []).map(({ url }) => ({ url }));
  await session.responses.create(message.text, { images });
});

await dispatch.run();
```

`capacity` is a promise about what this process can answer: the router passes over a full
worker rather than queueing behind it. Several workers can wait at once, and the work is
shared between them. Each call and message is reported `done` to the router when its handler
returns, with the error when it throws, which is what frees the room it took.

A connection that drops, as one does when the network blinks or the router is redeployed, is
dialled again with a growing wait, while the calls already being handled carry on. After
`maxReconnects` tries in a row (10 unless the worker says) `run` rejects with the error, so a
supervisor can restart the process; a router closing the connection on purpose ends `run`
normally.

A message usually arrives here only when no agent is running on its channel — one written to
an agent that is already running is answered by the router from that session, because that
agent is the one that knows what has been said. `sessionFor` keeps one conversation per
channel for the same reason. The exception is an agent whose agent.yaml says
`dispatch: {text: enabled}`: what its end users write comes here with the `sessionId` it was
written to and a `requestId`, unanswered, and `dispatch.answer(message)` has the model answer
it, with this worker's credential acting for the user who wrote it. The photos sent with a
message come in `images`, by URL, and `dispatch.answer` shows them to the model.

A worker can also host the app's tools, registered once on the client for every agent, so they
run for any session, including one a browser opened, where the session's own process cannot
reach what the tool needs:

```ts
const client = new Client();
client.tools.register({ name: "lookup", description: "Look up an order", timeoutMs: 60_000, run: lookup });
await client.runDispatch();
```

The router offers a tool to a session only where a tool group of its agent's agent.yaml names
it, and sends every call here. A hosted tool takes the same `interruptible`, `timeoutMs` and
`approval` (asked only on a voice call), is handed its `toolCallContext`, and fails when the
router gives up on it. `runDispatch` rejects with `HostingRefusedError` if the router refuses
them. A worker that also answers calls or messages hosts them with `dispatch.host(client)`
before `run`.

The worker logs the tools it runs as it starts, a tool that throws, and every minute that saw
calls, how many it has handled, their average and p99 time, and how many failed, under the
`agents:dispatch` scope: [Logging](#logging) says how to quiet it or send it elsewhere.

Tool names must be unique across the clients hosted by one worker. `stop` also cancels a
socket upgrade still in progress; work already running is drained. A hosted call still running
keeps the connection open until it has answered, or for `stop({ graceMs })` (10 seconds), since
its result can only reach the model over it; until then the worker serves as before, and what
is left after is cancelled. Aborting the `signal` given to `run` stops at once.

Server side only. A worker is offered other people's callers, so anything that can open
that socket could answer for the whole app.

Placing a call outward is the other direction of the same thing:

```ts
const session = await agent.startCall("+15551234567", "+15557654321");
```

The agent is told it is navigating, so recordings are let finish and menus are answered
rather than talked over. Every caller to an attached number gets a session of their own:
`agent.answer(call)` joins the one the router names, and `agent.waitForCall(number)` waits
for the next one without a worker of your own.

## An agent written down as a directory

```
agents/jean/
  agent.yaml            required: the name and what it runs on (llm, stt, tts, greeting, harness, tags, ...)
  instructions.md
  guardrail.md
  skills/think.md
  skills/pdf/SKILL.md   a skill as a folder: SKILL.md plus the text files it brings
  skills/pdf/scripts/fill.py
  knowledge/pricing.md
  knowledge/urls.yaml   pages to read, each optionally with refresh_hours
  simulations/lunch.yaml
  .agent_sync           written by sync: the fingerprint last synced and when
```

Hidden files and folders (`.env`, `.git`, `.github`), `node_modules` and `__pycache__` in
`skills/` and `knowledge/` are left behind, since knowledge is what the agent quotes. A symbolic
link there is followed only to a file inside the agent directory; one that leads out of it is
refused, so a link left pointing at a credentials file is never synced.

```ts
import { Agent } from "@stream-io/stream-agents";
import { loadFolder } from "@stream-io/stream-agents/node";

const agent = new Agent({ folder: await loadFolder("agents/jean") });
await agent.sync();
```

`sync` stores it as a config a session can then be created from by name, in one request
carrying the files, the pages and what `agent.yaml` declares. A key `agent.yaml` does not
know is refused. The request carries a fingerprint of everything in it and `.agent_sync`
records it, so syncing on every startup only reads the config back when nothing has changed.
A setting left out leaves whatever is stored — a model chosen in the dashboard survives a
sync that says nothing about it. The harness (`harness`, subagent, sandbox and skills) is
stored on the config this way too, never on a session: a session runs its config's.

`prompt_cache_ttl: 1h` keeps the agent's tools and instructions cached by the model for an hour
between requests, rather than the provider's default (`5m`). Left out, the stored one stays.

`region: eu` (or `us`) is where the agent's work is done: every model it runs, its knowledge
base and its sandbox are there and nowhere else. Left out, the stored region stays, and a new
agent is in `us`. The router refuses a sync naming a model with no instance in the region,
naming each, and one whose knowledge base is already kept in another region.

`floor_control` is the model that controls the agent's floor, and how long a caller may wait
once they stop, sent as written:

```yaml
floor_control:
  model: stream/chorus-asr
  max_wait_ms: 800      # optional; left out, the server's default point
```

Left out or null, the stored choice stays; `floor_control: {}` is no choice, which follows the
router's default (the flow controller, or `stream/chorus-asr` where the router defaults every
agent to it); `{model: flow-controller}` keeps the flow controller whatever that default. The router refuses
`stream/chorus-asr` without a chorus-asr server, and a `max_wait_ms` shorter than every point
the server has measured.

Each file in `simulations/` is a list of `name`, `scenario` and `assertion`, with `mode`,
`variations`, `max_turns`, `caller_*`, `judge_target` and `tags` optional. With a
`simulations/` directory the config's simulations become exactly what it declares, so an
empty one deletes them; without one, the stored ones are left alone.

What is written in code wins over what the directory says, so a directory is a starting
point rather than an override.

`loadFolder` needs a filesystem, which is why it is the one thing in the `/node` entry
point rather than the main one. It hands `sync` the stamp to read and write, so `sync`
itself touches no filesystem.

## Talking to an agent from a browser

`VoiceSession` puts the agent on a call and this page on the same call. It lives in the
`/video` entry point, which is what brings `@stream-io/video-client` in:

```ts
import { VoiceSession } from "@stream-io/stream-agents/video";

const voice = await VoiceSession.start(api.agent("my-agent"));
await voice.join(); // the microphone on; { camera: true } for the back lens

const { call, client, isMuted, status } = voice.state.getLatestValue();
voice.state.subscribeWithSelector(
  ({ call, isMuted, status }) => ({ call, isMuted, status }),
  (shown) => render(shown),
);

await voice.setMuted(true);
await voice.leave(); // and closes the session start() made; end() always does
```

`start` opens a session with voice on, so the agent is on the call before this page joins.
`join` creates the call rather than only joining it, since which of the two gets there first
is a race, and rejects when it fails, for example when the person denies the microphone.
Asking twice joins once. `VoiceSession.of(session)` joins a session that already has voice
on, one switched over with `session.voice.start()`; leaving it leaves the session running.
`VoiceSession.attach(api, sessionId)` does the same from the session's id alone, with a watcher
of its own that runs no tools, as the phones do.

`status` is what the agent is doing in the states `VoiceGlow` and `VoiceWave` in
`@stream-io/stream-agents-react/voice` take: `connecting` until joined, `speaking` while the agent
is heard on the call, `listening`, `thinking` and `idle`. A join that failed shows `idle`,
with why kept as `failure`, until it is tried again. Speaking comes from the call
because a reply is written before it is spoken. Playing the agent is the page's:
`<ParticipantsAudio />` from `@stream-io/video-react-sdk`, or `call.bindAudioElement` per
remote participant. Start from a click, since a browser plays audio and asks for the
microphone only after one. In React, `useStateStore(voice.state, selector)` from the `/react`
entry reads it. On the call, `isMuted` and `isCameraEnabled` are what the call says, so a control of
the Video SDK's own moves them too.

With the camera on, the agent can look through it: the page keeps a frame twice a second, and
the session answers the router's `get_video_frames` with the ones taken when the question was
put. A session with no camera on leaves that request to whoever else on the call owns it.

### A conversation carried on over its call

`VoiceState` is a call as a screen of your own shows it, the counterpart of the Swift and Kotlin
SDKs' `VoiceState`: where the call is and what the agent is doing on it (`phase`), a caption of
what is being said, a tool's question waiting for the person, and what went wrong.
`VoiceState.forSession(state)` carries an `AgentSessionState`'s own conversation on over the
session's call, the same one each time for one state:

```ts
import { VoiceState } from "@stream-io/stream-agents/video";

const voice = VoiceState.forSession(state);
talkButton.onclick = () => voice.start(); // opens the session if need be, puts the agent on its call, joins it
voice.state.subscribeWithSelector(
  ({ phase, caption, pendingApproval, error }) => ({ phase, caption, pendingApproval, error }),
  (shown) => render(shown),
);
requestAnimationFrame(function draw() {
  glow.level = voice.audioLevel(); // 0 to 1 while somebody talks, from the call's audio
  requestAnimationFrame(draw);
});

voice.decideTool(id, true);
voice.hangUp(); // the agent goes back to writing; closing the state does this too
```

`phase` is `idle`, `connecting`, `ready`, `listening`, `thinking`, `working` (with the skills),
`speaking` or `failed`. It follows the call's audio as well as the session, and settles a moment
before it shows, so it does not flicker between words. `error` is a `VoiceTrouble`: `call` when
joining, the microphone or the session failed, and `agent` while a part of the agent (`stt`,
`llm`, `tts`) fails and the call stays up. The call hangs up by itself when voice stops on another
device or the agent leaves the call. `VoiceState.create(() => VoiceSession.start(agent))` makes
one over a voice session of your own, and `VoiceState.preview(...)` one with no call behind it,
for a story or a test.

## State

Every object keeps what a page shows in one store, `state`, a `StateStore` from
[`@stream-io/state-store`](https://www.npmjs.com/package/@stream-io/state-store), the one
`stream-chat` and Stream's AI components use:

| Store | What it holds |
| --- | --- |
| `session.state` | `session`, `connection`, `turns`, `toolCalls`, `approvals`, `activity`, `failure`, `isOnCall`, `speech`, `isAwaitingSpeech` |
| `chat.state` | `session`, `messages`, `hasOlderMessages`, `isLoaded`, `activity`, `reasoning`, `isUsed`, `failure` |
| `voice.state` of a `VoiceSession` | `call`, `client`, `status`, `isMuted`, `isCameraEnabled`, `failure` |
| `voice.state` of a `VoiceState` | `phase`, `isActive`, `isMuted`, `isCallJoined`, `isCameraEnabled`, `call`, `caption`, `pendingApproval`, `toolCalls`, `error` |
| `dispatch.state` | `connection`, `workerId`, `activeCount`, `refusal` |
| `client.state` | `user` |

Read it with `state.getLatestValue()`, and follow the part you show with a selector, which is
told at once and then only when one of the values it picks changed:

```ts
const stop = session.state.subscribeWithSelector(
  ({ turns, activity }) => ({ turns, activity }),
  ({ turns, activity }) => render(turns, activity),
);
```

```tsx
import { useStateStore } from "@stream-io/stream-agents/react";

const shown = ({ turns, approvals, failure }: SessionState) => ({ turns, approvals, failure });

function Transcript({ session }: { session: Session }) {
  const { turns, approvals, failure } = useStateStore(session.state, shown);
}
```

Have a selector return the state's own fields: each field is the same object until it changes,
so a selector that returns them as they are stays quiet. Declare it outside the component, or
memoise it: `useStateStore` is the hook of `@stream-io/state-store/react-bindings`, which
subscribes again when it is handed another selector. It needs `use-sync-external-store`
installed, and reads the store in the browser only: a server render of a component using it
throws.
It reads `chat.state`, `voice.state` and `dispatch.state` the same way. Without a selector,
`useStateStore(session.state)` is the whole state, shown again on every change. From the same entry,
`useAgentChatSessionState` reads the session an `AgentChat` is held in,
and `useToolCall(session, id)` and `useTurnToolCalls(session, turnId)` read one call or one
turn's. Outside React, `turnToolCalls(state, turn)` is a turn's calls in the order it called
them, each as last reported.

A session's state is fed from its socket beside `events()`, so it takes nothing from a loop
reading them. One frame is one new value: a reply beginning is its turn and the agent
responding together, never one without the other, and an event from `events()` or `on()` is
told after the state holds what its frame changed.

- `activity` is what the agent is doing, on every session, voice or not: `idle`, `listening`,
  `responding` or `working`, with the `skills` thinking. It is not whether the conversation is
  still going, which `connection` says: `isLive(state)` reads that.
- `turns` are what this device typed, what was transcribed on the call and the agent's replies
  as they were written, its greeting on a call among them. A question typed on a call shows once,
  however late the call hears it back. Each agent turn has its `steps`, every round of the model's thinking on
  a written reply and every tool it called, and is `done` once nothing more of it is to come. A
  tool step says only which call, `{ kind: "tool_call", id }`.
- `toolCalls` has each call by that id, as the session last reported it, whichever process runs
  it: its `tool`, `status` (`in_progress`, `waiting`, `success`, `failed`, `cancelled`),
  `display_title`, `progress`, timings, and `summary`, what whoever runs it last said.
  `toolCallTitle(call)` is what to call it.
- `failure` is what the agent last reported going wrong, such as speech recognition on a call:
  its `message`, the `code` a program branches on (`prompt_injection`, `invalid_image`, or empty),
  the `context` naming the part (`stt`, `llm`, `sts`, `tts`) and `at`, until the agent next
  hears, answers or speaks.
- `approvals` are the calls waiting for the person.
- `connection` is where the socket is (see "Staying connected"). Once `disconnected`, its
  `cause` says why when it did not end normally.
- `session` is the session as the router last described it: as it was opened, then as each
  `update`, `pin` and voice change answered. `isOnCall` follows its `call_id`.
- `speech` is where the agent's voice last was, and `isAwaitingSpeech` whether a reply is
  written that the voice has still to say.

A kind, a reason or a status can gain a value in a minor release, so a `switch` over one needs
a `default`.

A failed join, mute or camera rejects and is kept as `failure` in `voice.state` too, always a
`StreamAgentsError`: what Stream Video or the browser threw is a `CallFailedError`, with its
message and the original as `cause`.

<details><summary>Coming from 0.8: where each read moved</summary>

| Before | Now |
| --- | --- |
| `session.state.get().kind`, `.skills` | `session.state` → `activity.kind`, `activity.skills` |
| `session.state.get().kind === "ended"` | `session.state` → `connection.kind === "disconnected"` |
| `session.conversation.get().turns` | `session.state` → `turns` |
| A turn's tool step: `name`, `status`, `summary`, `at`, `durationMs` | `session.state` → `toolCalls.get(step.id)` |
| `conversation.failure`, `failureContext`, `failureAt` | `session.state` → `failure.message`, `.context`, `.at`, and now `.code` |
| `conversation.approvals`, `session.approvals` | `session.state` → `approvals` |
| `conversation.connected`, `conversation.socketError`, `session.failure` | `session.state` → `connection`, whose `cause` is the error |
| `session.live` | `isLive(session.state.getLatestValue())` |
| `session.toolCalls.get()`, `session.toolCall(id)` | `session.state` → `toolCalls` |
| `session.toolCalls.forTurn(id)` | `useTurnToolCalls`, or filter `toolCalls` by `turn_id` |
| `session.connection.get()` | `session.state` → `connection` |
| `session.speech.get()`, `session.speech.awaiting` | `session.state` → `speech`, `isAwaitingSpeech` |
| `session.speech.heard(message, now)`, `session.speech.subscribe` | unchanged |
| `session.created` | `session.state` → `session` |
| `session.voice.started` | `session.state` → `isOnCall` |
| `session.cameraFrames = frames` | `session.provideCameraFrames(frames)`, which returns what lets go |
| `session.events()`, `session.on(kind)`, `session.wait()` | unchanged |
| `chat.state.connection` | `useAgentChatSessionState(chat, selector)`, or `chat.subscribeToSession(selector, handler)` outside React: both follow the session the conversation moves to |
| `chat.state.usedSessionId` | `chat.state` → `isUsed`, with `chat.id` |
| `chat.state.reasoningVersion`, `reasoningMessageId` | `chat.state` → `reasoning`, by message id and step id |
| `chat.reasoning.get(messageId, stepId)` | `chat.reasoningText(messageId, stepId)` |
| `chat.liveUI` | gone: what it laid over the messages is in `chat.state` → `messages` |
| `chat.state.failure`, an `Error` | the same, with `kind`: `open` or `load`. The error itself is its `cause` |
| `AgentChatStore` | `StateStore` from `@stream-io/state-store` |
| `voice.get()`, `voice.subscribe()`, `voice.call` | `voice.state` |
| `voice.get().muted`, `.cameraEnabled` | `voice.state` → `isMuted`, `isCameraEnabled` |
| `dispatch.connection.get()`, `dispatch.active`, `dispatch.workerId` | `dispatch.state` → `connection`, `activeCount`, `workerId` |
| `client.backend.userId` | `client.state` → `user` |
| `useSyncExternalStore(store.subscribe, store.get)` | `useStateStore(session.state, selector)` from the `/react` entry, for any `state` |
| `useConnection(session)`, `useToolCalls` | `useStateStore(session.state, selector)` |
| `useConnection(dispatch)` | `useStateStore(dispatch.state, selector)` |
| `useSessionState`, `useAgentChatState`, `useVoiceState`, `useDispatchState` | `useStateStore(session.state, selector)`, and so for `chat`, `voice` and `dispatch` |
| `SocketConnection`, `ConversationState`, `Conversation`, `ToolCalls` | gone: each is a field of a state |

What reads differently, not only elsewhere:

- `activity` is never `ended`: a session that is over says so in `connection`, and is `idle`.
- The agent leaving the call (`left`) ends nothing. A reply whose tools are still to come stays
  `responding`, and `heard` ends `listening`.
- After a socket came back, what it missed is published as one value, not a frame at a time.
- On a call, `isMuted` and `isCameraEnabled` are what the call says.
- A worker's `workerId` is undefined, not the empty string, until the router gave it one.
- `clearUser()`, and `setUser()` naming somebody else, let go of every session the client opened
  as the last person, as `detach` does: its `connection` is `disconnected` with `signed_out`,
  and `session.chat()` and `video()` reject for it. Before, such a session kept its socket and
  opened its channel and call again on the next person's Stream clients. The same person with a
  new token keeps their sessions.

</details>

When a call of one of the agent's connectors waits for the person to sign in, its step in the
Chat channel is `awaiting_authorization`, with the router's sign-in page and a handoff token.
A page opens it in a popup from a page of the session's `return_url` origin and posts it the
token; Not now is `session.declineLogin(toolCallId)`, and the router ends the call and tells
the agent. A `connector_scope_required` event, the step-up a call needs, reads as
`connectorScopeRequiredOf(event)`. A page finishes it as a sign-in, with its `launchUrl` and
`handoffToken`; a React Native app whose session was opened with a `return_url` in its own scheme
opens `authorizationUrl` (the launch page with the token in its fragment) in its web
authentication session instead.

## A written conversation in Stream's AI components

`AgentChat`, in the `/chat` entry point, is a conversation held in writing as Stream's AI
components want it: the messages of the channel the router keeps it in, each reply's whole
thinking, what the agent is doing, and asking. `agentChatTransport` hands it to an
`AIConversationController` from `stream-chat-react` or `stream-chat-react-native`, which keeps
the rest: the question on its way, status, errors and retry.

```ts
import { AgentChat, agentChatTransport } from "@stream-io/stream-agents/chat";

const sessions = api.agent("my-agent").sessions;
const chat = new AgentChat({
  sessionId, // undefined for a new conversation
  open: (id) => (id ? sessions.attach(id, { tools }) : sessions.create({ tools })),
});
const conversation = new AIConversationController({
  transport: agentChatTransport(chat, {
    adapt: (message, reasoningText) => fromStreamMessage(message, { reasoningText }),
  }),
});
```

The session opens only once something needs it: `send`, `prepare` (call it while the person
writes the first question, since opening takes seconds) or `stop`. A new conversation that was
only looked at is never created, and one whose session opened but was never asked anything is
deleted on `close`. A conversation used some other way, such as talked to in voice mode, says so
with `use()`, which hands back the session and keeps the conversation as asking does. Each
question goes out under the controller's message id as its
`requestId`, which the router stores the person's message under, so its copy replaces the
question on its way. A reply the model couldn't write shows as the AI indicator's error state,
with no text of the router's, so the components show their own. `chat.state` is a `StateStore`
from `@stream-io/state-store`, so the components' `useStateStore(chat.state, selector)` reads it.
It reads the channel with stream-chat 9 or 10, whichever `session.chat()` opens it on.

An incognito session (`sessions.create({ incognito: true, tools })`) keeps no channel, and
`AgentChat` shows it all the same: its messages are made from the turns of `session.state`, in the
shape of the channel's, so the same `adapt` and `fromStreamMessage` read them. The agent's turns
between two of the person's messages are one reply, with each round of thinking and each tool
call as its steps, its whole thinking through `reasoningText`, and a call waiting in `approvals`
asking the session's user, whom the approver answers for. Nothing is kept, so it can't be carried
on, loaded again or branched: offer neither regenerate nor edit.

**Regenerate, edit and ‹ i/n ›.** The transport has `switchBranch`, so the controller offers
regenerate on every reply and edit on every message of the person's, and shows ‹ i/n › from each
message's `branch`, which `adapt` reads from the router's `support_branch` mark. A regenerate
calls `responses.regenerate` and an edit `responses.edit` on the response the message belongs to
(see "Regenerate and edit" below), and what they hid leaves the conversation as soon as the
router answers, before the new reply arrives. `switchBranch` shows another version: it reads it
with `responses.branch` and shows it in place of the channel's messages from where the two part,
writing nothing to Chat and telling the model nothing. Going back to the version the
conversation is on shows the channel's own messages again, and so does a `channel.rewound`, or
the message the versions part at leaving the channel. New messages in the channel keep the
version shown on screen. Asking anything while another version is shown, or regenerating or
editing one of its messages, first brings it back with `responses.activate`, so the agent
answers from what the person sees. Bringing it back sends its messages again as copies carrying
`resent_from`, which the controller never takes for the new reply; the transport resolves only
once they are in the conversation (or after a few seconds and a fresh read of the channel), so
keep `resent_from` in what `adapt` makes of a message. `fromStreamMessage` maps it to
`resentFrom`. A switch the controller aborts, because the person sent something first, shows
nothing.

A refusal is an `AgentBranchError` whose message is for the person and whose `code` says which:

- `not_branchable`: a turn from before branches, or typed while the agent was on a call, carries
  no mark, and neither regenerates, edits nor pages. Nothing is sent.
- `branch_limit_reached`: the conversation used its 100 edit and regenerate points. Asking and
  paging still work.
- `branch_too_long`: the version shown has more than 100 messages to send again, so it can be
  looked at but not continued; it stays on screen.
- `branch_unavailable`: a memory truncate deleted the router's copy of that version.
- `branch_switched`: the page came to show another version than the one a question, regenerate
  or edit was asked on before it went, because the person switched after asking. The later
  switch wins: nothing is asked, nor brought back for it once the switch has landed, and it can
  be sent again on the version shown. Once a version is brought back, the conversation's own
  messages are that version, so a switch back to them refuses nothing; neither does a switch
  that fails or is abandoned, and one still reading when what was asked goes shows nothing.

A version brought back is sent again as new messages, with new ids, and memories made on a
version the person left are kept: the rest of what to tell the person is under "Regenerate and
edit".

Make one per conversation and close it when the person leaves it. `chat.close()` deletes a new
conversation nothing was asked in, so it is not listed; lets go of one kept in Stream Chat
(`session.detach()`), so it goes on for the person's other pages and devices until the router
ends it a few minutes after nobody watches; and ends an incognito one, which nothing can come
back to, and one on a call, which the router keeps going while voice is on. In React, make the chat and
the controller in an effect and let them go in its cleanup, so StrictMode's second mount makes
fresh ones rather than reusing closed ones:

```ts
useEffect(() => {
  const chat = new AgentChat({ sessionId, open });
  const conversation = new AIConversationController({
    transport: agentChatTransport(chat, { adapt }),
  });
  setScreen({ chat, conversation });
  return () => {
    conversation.dispose();
    void chat.close();
  };
}, [sessionId]);
```

`useAgentConversation`, from the `/react` entry, is that effect. It takes the kit's
`fromStreamMessage` and a function that makes its controller, so this package still depends on
neither kit, and answers the chat and the controller once they are made. Name the message type,
`fromStreamMessage<LocalMessage>`: TypeScript reads none off a generic function, and it is the
type of the chat's messages. stream-chat-react 14's `fromStreamMessage` is not generic: passed as
it is, the messages are its `StreamMessage`, and
`(message: LocalMessage, options) => fromStreamMessage(message, options)` makes them
`LocalMessage`. Only the agent's name and `sessionId` make another conversation, so
the options need not be memoised, and a new conversation keeps going when the app passes back the
id its session was given. The hook closes the chat and disposes of the controller: end a
conversation by passing another `sessionId`, or by unmounting the component, as with a React
`key`. A chat the app closes itself is not made again. With `approver`, the controller is
handed one that answers through `chat.decide`. The `/chat` entry still has to be imported once,
since it is what reads the channel:

```tsx
import "@stream-io/stream-agents/chat";
import { useAgentConversation } from "@stream-io/stream-agents/react";
import type { LocalMessage } from "stream-chat";
import { AIClientIdentity, AIConversationController, fromStreamMessage } from "stream-chat-react/ai-components";

const agent = useAgentConversation(api.agent("my-agent"), {
  sessionId, // undefined for a new conversation
  tools,
  adapt: fromStreamMessage<LocalMessage>,
  controller: (options) => new AIConversationController(options),
  approver: { userId: "jlahey", clientId: AIClientIdentity.installId() },
});
```

A function that takes what the hook answers names it `AgentConversation<LocalMessage>`, which
leaves the controller's type open.

The rest of what the chat and the transport take goes through too:
- **`session`:** what a new session is created with beside `tools`, such as `{ incognito: true }`
  or a connector's `returnUrl`.
- **`open`:** replaces the agent's `sessions.attach` and `sessions.create`, for an app that does
  something first.
- **`pageSize`:** how many messages are read at a time.
- **`transport`:** the rest of `agentChatTransport`'s options: `images`, `reasoningEffort`,
  `workingText` and `failedText`.

`controller` is handed the chat as well, for what the app adds to the controller's options, such
as an approver's `authorizer`:

```tsx
const agent = useAgentConversation(api.agent("my-agent"), {
  session: { incognito: true },
  transport: { reasoningEffort: (option) => (option?.id === "think_harder" ? "high" : undefined) },
  adapt: fromStreamMessage<LocalMessage>,
  controller: ({ transport, approver }, chat) =>
    new AIConversationController({
      transport,
      approver: approver && {
        ...approver,
        authorizer: createPopupAuthorizer({ decline: async (call) => (await chat.session()).declineLogin(call.id) }),
      },
      // Nothing of an incognito conversation is kept to write again or edit.
      actions: { edit: false, regenerate: false },
    }),
  approver: { userId: "jlahey", clientId: AIClientIdentity.installId() },
});
```

## A conversation as a screen shows it

`AgentSessionState`, in the `/chat` entry point, is the whole of a conversation with an agent as
a screen shows it, the counterpart of Swift's and Kotlin's `AgentSessionState`: its messages,
what the agent is doing, whether the session is open and the device online, and the tool calls
of the answer under way. It opens the session itself and follows it. Stream Agents' React
components read it, and so can an app's own views, with no kit and no adapter.

```ts
import { AgentSessionState } from "@stream-io/stream-agents/chat";

const conversation = AgentSessionState.create(api.agent("support"), { tools });
const { connection, messages, status, activeToolCalls } = conversation.state.getLatestValue();
conversation.createResponse("Where is my order?");
await conversation.close();
```

`state` is its one store, a `StateStore` from `@stream-io/state-store`, so
`useStateStore(conversation.state, selector)` reads it. Every value it publishes is frozen,
and a message that did not change is the same object, so a list keyed by `id` renders only
what moved.

- **`messages`** are `AIMessage`s, oldest first. A reply's `parts` are its rounds of thinking,
  its tool calls and any step this SDK does not know (an `OtherPart` with its fields), in the
  order the agent took them, then its text, its UI (`ai_ui`) and the web pages it cites, each
  once. A round of thinking is whole once its live updates arrived, the reply's own excerpt
  before that. `responseId` and `branch` come from the router's version mark, and `resentFrom`
  says a version brought back copied the message.
- **The question on its way** shows at once, last, under the id `__pending_user_message__` with
  `isPending`, until the conversation shows it. One that could not be sent stays, with the
  error; `clearError()` takes it back, and `retry()` sends it again under the same request id,
  so the agent answers it once.
- **`status`** is `idle`, `thinking` (with a `label` such as "Working on web search"),
  `streaming` or `error`. A model that failed, or a reply that did not start within
  `replyTimeoutMs` (five minutes; null waits as long as it takes), is "The agent couldn't
  answer."; `retry()` asks the question again as a new one, under a new request id, with its
  photos, voice note, UI action and effort.
- **`connection`** is `idle` (with `startsImmediately: false`, until the first question or
  `open()`), `connecting`, `ready` or `failed` with a message for the person. `isOffline` says
  the device lost its network, as its browser's `offline` event, or the source given to
  `setNetworkSource`, says (a first reading of none is not believed), or that the router could
  not be reached; `retry()` opens the session again.
- **`activeToolCalls`** are the calls of the answer the agent is working on, every one since the
  person last spoke: all of them until the agent starts to talk; then only those running, waiting
  on the person, or failed; none once the answer is done.
- **Actions** answer at once and report a failure through `status`, `connection` or the call's
  card, never by throwing: `createResponse(text, { images, audio, reasoningEffort, uiAction })`,
  `interrupt()`, `retry()`, `clearError()`, `loadOlderMessages()`, `regenerate`, `edit` and
  `switchBranch` (offered by `canRegenerate` and `canEdit`, as the kit offers them), `rate` and
  `close()`.

Made with an agent, the session is attached to `sessionId` or created with `session` and
`tools`, as `useAgentConversation` opens it. Made with a function, the function opens it, and is
called again whenever the session has to be opened again, as when it could not be or its socket
stopped for good. It is given the conversation's session id once there is one: attach to it
there, or the conversation shown starts over.

```ts
const conversation = AgentSessionState.create((sessionId) => agent.sessions.attach(sessionId ?? id, { tools }), {
  closeOnDispose: false,
  signIn: (url) => openPopup(url),
});
```

A session the function hands back unstarted (`attach(id, { tools, start: false })`) is started by
the state. Its channel shows while the router carries the conversation on, which for one that
ended takes seconds; `connection` is `connecting` until its socket is open, and a question asked
meanwhile shows at once and is sent once it is, so the conversation has the tools the start
declares. A socket that would not start shows as `failed`, and `retry()` starts it again.

`close()` ends the session, or with `closeOnDispose: false` detaches it, leaving it running for
the person's other devices; it never deletes it. `AgentSessionState.fromSession(session)` follows
a session the app opened, and detaches it on `close()` unless told otherwise.

**Tool calls ask only the person they wait for.** A call's `approval` and `authorization` are
set only on a reply the agent wrote, or a turn of an incognito session's own socket, and only
when the step names the signed-in person or nobody: anybody in the channel can post a step
under a real call's id. `decideTool` answers through `AgentChat.decide`, and the card shows
`isSending` until the call carries on, or `failed` so the person can answer again; an answer
the router ignored is taken back. `connectTool(id)` opens only the page the agent's own reply
names, with its handoff token in the fragment, through `signIn`: without `signIn`, or when it
throws, the card shows `failed`, and when it answers false the answer is taken back.
`declineToolAuthorization` declines the agent's own sign-in step only.

`AgentSessionState.preview({ messages, status, reply })` has no session behind it, for a story,
a test or a design review.

**Views of your own.** The views `@stream-io/stream-agents-react` and
`@stream-io/stream-agents-react-native` draw are built on what the `/react` entry has besides its
hooks: the rows of a conversation (`useMessageListRows`), what its list offers a reply
(`replyActionsOf`, `branchSwitchOf`), a reply typed out as it streams (`useStreamingMessage`), its
reasoning, tool calls and sign-ins, the composer's state and send (`MessageComposerState`,
`useComposerSend`), the generated UI's host (`AIUIHost`) and the default strings
(`coreAgentStrings`). A view of your own, on the web or on React Native, can take the same and
draw it its own way. `/react/a2ui` is the A2UI runtime both packages draw with, over the optional
peer `@a2ui/web_core`, and `/react/a2ui-engine` its engine and renderer core without it, for a
view that loads `@a2ui/web_core` only once a reply shows A2UI.

## A reply as it is heard

The Chat channel has the agent's reply as fast as the model writes it, seconds ahead of the
voice. `session.speech` says how much of each reply has been heard on the call, so a page can
show a message as it is said:

```ts
import type { LocalMessage } from "stream-chat";

function shownText(message: LocalMessage, now = performance.now()) {
  const text = message.text ?? "";
  const heard = session.speech.heard(message, now);
  // Characters are Unicode code points, as the session socket counts them.
  return heard ? Array.from(text).slice(0, heard.chars).join("") : text;
}

// Told when a reply's voice starts, is measured or cut off, or a reply is held or let go of.
session.speech.subscribe(() => requestAnimationFrame(render));
```

Every message the agent said carries the `turn_id` the session socket's `speaking`, `spoke`
and `interrupted` name (on `message.turn_id` in stream-chat 9, `message.custom.turn_id` in
10). `heard` takes the message and reads either, or the turn id itself, and with `now` is
`{ chars, done }`: the code points of the message heard so far, exact once the playing
utterance's `spoke` has said how long it is and estimated from the voice's measured rate
(about 15 a second until then), and `done` once the turn's last known utterance has played out
or the caller talked over it. The voice is not sent the message's own words (a direction it
acts, "last four digits, 1234" for "last four 1234", a sentence held back), so the router says
where each utterance is in the message (`message_start` and `message_end` on `speaking`,
`spoke` and `interrupted`), and each is revealed across its own place there; a router that
does not say is counted in the voice's characters. A cut freezes the turn at what the router says was heard of the utterance it cut
(`heard_ms` on `interrupted`), or at the estimate when it does not say. An utterance reported
before the track got to it, behind speech still queued, starts when that has played
(`delay_ms` on `speaking`). A voice that takes a sentence at a time can still start another
after a pause, so show a reply in full once `done` is true and its message is no longer
`generating` (`message.generating` in stream-chat 9, `message.custom.generating` in 10).

A reply's message usually arrives before its audio starts, and Chat can even be faster than the
session socket. While the agent is on the call, a turn is `{ chars: 0, done: false }` until its
`speaking` once it is known to be coming: its text has begun on the socket (`said`,
`response_delta`, or a `responded` with words), or `heard` was asked about a message of the
agent's (`source: "agent"` or `ai_generated`) that is still `generating`. It is let go of, and
`undefined` from then on, once it turns out to say nothing (an empty `responded`, or a `turn`
that published no audio) or when 5 seconds pass without a `speaking`; speech that
comes later does not take it back, since the page has shown it in full. The agent leaving the
call (`left`), `voice.stop()` and the session ending stop anything being held, so a reply in
writing afterwards shows at once. A turn let go of, a message with no turn and a router too
old to send `speaking` are all `undefined`: show those as they are. A reply cut off before any
of it was heard stays at `{ chars: 0, done: true }`.

`now` is on the clock of `performance.now()`, which `requestAnimationFrame` hands its callback
too, and `heard` is cheap enough to call on every frame. `subscribe` is told whenever what
`heard` says of a turn changes other than with the clock; `get` says where the voice last was.
The store is fed from the frames the session reads, beside `events()` rather than through it,
so it needs no loop and takes nothing from yours. It keeps the last 20 turns.

## Going back, and branching off

```ts
const items = await session.responses.items.all();
await session.responses.rewind(items[2]); // carry on as though nothing after it was said
const branch = await session.fork({ response_id: items[2].response_id, title: "asked again" });
```

`rewind` takes a response, a response's id, or any item of one. The model forgets the later
turns, and they drop out of what `responses` reads back. A conversation kept in Stream Chat
is rewound there too: the later turns are hidden in its channel, kept as a branch that can be
brought back, and a session watching it drops them from what it shows. To keep the later turns
in view, regenerate or edit instead (below), or fork at the response, which starts a new
session carrying the history only that far. All of these work from a browser as well as a
server.

## Regenerate and edit

In a conversation kept in Stream Chat, a reply can be answered again and a question asked
differently without leaving the conversation. The earlier versions are kept as branches the
person can page through, ‹ 1/2 › the way ChatGPT does it, all in the same session and channel.

```ts
const again = await session.responses.regenerate(reply);           // the same question, answered again
const edited = await session.responses.edit(reply, "Rome instead"); // a new question in its place
again.created.branch; // { of: "reply", index: 2, count: 2 }
```

Both take a response, its id, or any item of one, and `maxOutputTokens`, `reasoningEffort` and
`requestId`; images and a UI action cannot go with them. Like `create` they go under a request
id, a fresh one unless you name it, and return once the agent has started answering: the answer
arrives as any other does, in the channel and through `session.events()`.

The router hides the conversation from that point on in Chat, with Chat's rewind, and keeps
what it hid. A regenerate hides the reply and everything after it; an edit hides the question
too. The channel only ever shows the branch the person is on:

```ts
const page = await session.responses.siblings(reply, { of: "reply" }); // or "question" for edits
for await (const sibling of session.responses.unwindSiblings(reply)) {
  sibling.index; sibling.active; // the i of ‹ i/n ›, and whether the channel shows it
}
const other = page.items.find((sibling) => !sibling.active);
if (other) {
  const hidden = await session.responses.branch(other.id); // its messages, shaped as Chat's
  await session.responses.activate(other.id);              // before asking anything on it
}
```

`branch` only reads: show its messages in place of the channel's from where the two part, and
nothing is written to Chat or told to the model. A response the channel already shows answers
`active: true` and no items. To carry on from a branch that is not shown, `activate` it first:
the router hides the shown one and sends the chosen one's messages again, and the model answers
from it from then on. Activating what is already shown changes nothing, so it is safe to retry.

Each message the router writes carries its place, `support_branch`, which `supportBranchOf`
reads from a stream-chat 9 or 10 message, or from one `branch` read back, for a page drawing
‹ i/n › without the React components:

```ts
import { supportBranchOf } from "@stream-io/stream-agents";

const place = supportBranchOf(message); // { of, index, count, responseId, ... } or undefined
```

**The channel follows along.** Once `session.chat()` has opened the channel, the session drops
what a regenerate, an edit or an activation hid from it as soon as the call returns, from the
answer's `rewound_to`, so the device that asked never shows the old and the new answer
together. Another device hears Chat's `channel.rewound` (or `notification.channel_rewound`, when
it is a member not watching), and the session drops the hidden messages from the channel's state
at once and then reads the channel again. Dropping comes first because stream-chat does not
handle the event, and its `channel.query` adds what it reads to what the channel holds rather
than replacing it, so reading again alone would never take anything away. This stops when the
session is closed. An app showing the channel without this package needs its own handler.

**What to tell the person.**

- **At most 100 edit and regenerate points per conversation.** Chat keeps 100 separate hidden
  stretches per channel. Regenerating the same reply again reuses its stretch, and editing an
  earlier turn swallows the ones after it, so a normal conversation stays in single digits.
  Past it, a regenerate or an edit is a `RouterError` with code `branch_limit_reached` (409):
  continue in a new chat. Asking and reading still work, and paging through ‹ i/n › never counts.
- **A branch of more than 100 messages cannot be brought back.** `activate` sends them again,
  and past 100 it is refused with `branch_too_long` (409): continue in a new chat.
- **A deleted branch is gone.** A memory truncate deletes the router's copies of hidden
  branches; reading or activating one is then `branch_unavailable` (410). Deleting a message
  through Chat's delete-message call (soft or hard) deletes the router's copies of it too, with
  the copies it was sent again from or as, and a deleted question leaves its version's ‹ i/n ›
  entry without its text. Chat's bulk deletes (deleting a user and their messages, truncating
  or deleting a channel, a ban that deletes messages, a moderation action) send no
  `message.deleted` per message, so they do not reach the router; nor does a delete the router
  could not take for 30 minutes, past which Chat stops delivering it.
- **Brought-back messages are new messages.** They have new ids and times, fire `message.new`
  again, and reach webhooks, the firehose and moderation as new. They are sent with `skip_push`
  and carry `custom.resent_from`, the id of the message each copies, for a backend to dedupe on.
- **An edit forgets what the turns it takes back taught memory; a regenerate and a switch forget
  nothing.** Every answer to the edited question, its regenerations included, and every turn
  after any of them, shown or hidden, are forgotten. They are forgotten again about 12 minutes
  later for what the memory store extracted late, or when the session closes if that is sooner.
  What the store extracts after that is kept: nothing forgets it once the session has closed.
  A branch brought back does not bring its memories back. `session.deleteMemories()` takes back
  the rest.
- **Some turns cannot be branched.** A turn answered before branches existed, or typed while the
  agent was on a call, carries no mark and is refused. So are shared conversations, threads,
  conversations a dispatch worker answers, a session while it is on a call, a speech-to-speech
  model, and incognito sessions (nothing is kept to branch).
- **Chat still counts what is hidden.** Hidden messages stay in a channel export and in
  `message_count`, and for a moment after a rewind a read can still return what it hid.

`branchErrorOf(error)` answers which of the three codes a failure is, or undefined.

## Staying connected

A session's socket that drops, as one does when the network blinks, a laptop sleeps or the router
is redeployed, is dialled again by itself, and the router sends what it missed, which the state
shows as one change. Meanwhile `events()`, the state and the calls waiting for approval all carry
on.

A session on a call comes back from a network drop the same way: the call's audio goes over Stream
Video and never stops. A router going down takes the agent off its calls, though, and a call
dialled again on the next router would be reopened in writing, without the agent. So a call the
router ended (closed with 1012, or found ended when it is looked up before each dial) ends here
too, with `disconnected` and `ended` and no `cause`, rather than come back as something else, and a
`VoiceSession` on it leaves the call. A 1012 ends only a call the session opened on: a chat moved
onto a call with `startVoice()` is carried on in writing after it, as on Swift and Kotlin.

The `connection` of `session.state` says where the socket is, to show a banner by:

| `kind` | What it means |
| --- | --- |
| `connected` | Carrying the conversation. `resumed` is set once it came back after a drop. |
| `reconnecting` | It dropped and is being dialled again: `attempt`, `retryAt`, `since`, `cause`. |
| `offline` | The device has no network. Nothing is dialled until it does. |
| `disconnected` | It will not come back by itself. `reason` is `closed`, `detached`, `signed_out`, `ended`, `refused`, `gave_up` or `unwatched`. |

```tsx
import { useStateStore } from "@stream-io/stream-agents/react";

const connected = ({ connection }: SessionState) => ({ connection });

function ConnectionBanner({ session }: { session: Session }) {
  const { connection } = useStateStore(session.state, connected);
  switch (connection.kind) {
    case "reconnecting":
      return <Banner>Reconnecting… <button onClick={() => session.reconnect()}>Retry now</button></Banner>;
    case "offline":
      return <Banner>You're offline</Banner>;
    case "disconnected":
      return connection.reason === "gave_up" ? <Banner>Connection lost</Banner> : null;
    default:
      return null;
  }
}
```

Outside React, `session.state.subscribeWithSelector(connected, handler)` does the same. An
`AgentChat` can move to another session, after a drop the first did not come back from, so follow
its session's through it: `useAgentChatSessionState(chat, connected)` in React, which is undefined
until a session opens, and `chat.subscribeToSession(connected, handler)` outside it.

While the socket is away:

- `responses.create`, `interrupt()` and `say()` go over HTTP, so a stop button works through a drop.
  `say()` is server side only: from a page it throws a `ConfigurationError`, since the router
  lets only a backend put words in the agent's mouth.
- A tool that finishes, or an approval given, is sent once the socket is back.
- The waits between dials double from half a second to 30 seconds, half of each random. A browser
  that comes back online, or a tab shown again, dials at once.
- Where there is no browser to say whether the device has a network, as in React Native, nothing
  is ever `offline` until something says so: `setNetworkSource` names what does, for every
  session and conversation, the open ones included. `@stream-io/stream-agents-react-native` sets one from
  `@react-native-community/netinfo` when the app has it. Say none only when the device knows: a
  session dials nothing while it is told there is no network.

  ```ts
  import { setNetworkSource } from "@stream-io/stream-agents";

  setNetworkSource({
    offline: () => !connected,
    subscribe: (changed) => onConnectivityChange(changed), // returns what stops it
  });
  ```
- After five minutes it gives up: `disconnected` with `gave_up`, and the session ends. Carry the
  conversation on with `sessions.attach(session.id)`. `AgentChat` does that by itself on the next
  question.
- A browser is never told why a socket was refused, so after each failed dial the session is
  looked up over HTTP. One the router has ended, or one this caller may no longer watch, stops
  the dialling at once.

A network can also go away without closing anything, as when a laptop sleeps or the wifi changes,
and a browser is never shown the WebSocket pings that would say so: the socket looks open until
TCP gives up, minutes later. So the session asks the router for a `healthcheck` frame every 10
seconds, and a socket that reads nothing at all for two and a half of them is taken for dropped
and dialled again, with `cause` a `SocketSilentError`. Each socket is watched from its first
healthcheck: a router older than healthchecks sends none, and its quiet sockets are left alone.
Healthchecks are not events. A dial that nothing answers fails after `dialTimeoutMs`, the first
one included, and `close()`, `interrupt()` and `say()` on a socket that has been quiet for an
interval go over HTTP, where a frame written into the socket might never arrive.

The router keeps a session's last 256 frames. A socket away longer than that, or across a router
restart that lost them, comes back with `resumed.complete` false. Read what was missed back from
`responses.items`; `AgentChat` reads the channel again by itself. A question the router stopped
on its way down is `interrupted`, and the router never answers it, so the session asks the last
question from `responses.create` once more itself, under a new request id and with what it went
with, if it was asked in the last five minutes: one interrupted while the laptop slept is not
answered hours later. `close()` waits for that request before it ends the session. A conversation
kept in Stream Chat most likely shows the question twice in the channel, since each ask writes
the person's message.

`reconnect` in the session options tunes it (`windowMs`, `baseDelayMs`, `maxDelayMs`,
`steadyMs`, and `dialTimeoutMs`, how long one dial may hang before it counts as failed), and `reconnect: false` ends the session with its socket, as before.
The window is counted from the first of drops in a row: a link that takes the socket and drops it
at once, again and again, gives up once it is out, rather than be given the whole window on each.
The `connection` of `dispatch.state` says the same of a dispatch worker's own socket, for a
health check, beside its `workerId` and `activeCount`. Its `refusal` is the router's last word
that it dropped a frame the worker sent, such as one over 5 MiB (`payload_too_large`): the
connection stays open, and a dropped tool result fails that call.

## Sockets

`Socket` is the hand-written half of this SDK. OpenAPI stops at the upgrade, so the session
events socket, the dispatch socket and the four modality sockets are written rather than
generated.

```ts
import { Socket } from "@stream-io/stream-agents";

const socket = await Socket.open(api.backend, await api.backend.socketURL("/v1/stt/stream"));
socket.send({ type: "start", options: { language: "en" } });
socket.sendAudio(pcm);

for await (const message of socket.messages()) {
  if (message instanceof Uint8Array) {
    play(message);
  } else {
    console.log(message.type);
  }
}
```

A socket carries its token in `Sec-WebSocket-Protocol`, as `stream-auth.<jwt>` beside
`stream-agents.v1`, because a browser WebSocket carries no other header. Only the public key is in
the query, as `api_key`, so no token is written into an access log with the URL. A backend
holding the secret also sends it as an `Authorization` upgrade header where its WebSocket takes
headers, as Node's own does. `Socket.open` adds them.

## Logging

The SDK logs through `@stream-io/logger`, as Stream Chat 10 and Stream Video do: at `info` and
above, to the console, until it is told otherwise. Each line names the scope it came from, and a
session's lines its id:

```
[agents:dispatch]: running tool dispatch for tools: [weather_lookup]
[agents:session](sess_1): socket dropped: the router closed the socket (1012: restarting)
[agents:session](sess_1): resumed, complete=true
```

| Scope | What it logs |
| --- | --- |
| `agents:dispatch` | the tools a worker runs, a tool that throws, and every minute that saw calls, how they went |
| `agents:session` | a socket dropping, each attempt to dial it again (`debug`), resuming and giving up; a socket let go of; a listener of the app's that threw (`error`) |
| `agents:stream` | a token the Stream Chat or Video client could not be given, and a client that could not be disconnected |

A level and a sink can be set for every scope at once, through `default`, or for one scope:

```ts
import { Client, agentsLoggerSystem } from "@stream-io/stream-agents";

new Client({ logOptions: { default: { level: "warn" }, "agents:dispatch": { level: "info" } } });
// or, for a client built from a Backend:
agentsLoggerSystem.configureLoggers({ default: { level: "warn" } });
```

The configuration belongs to the SDK, not to one client: every client logs the same way, and a
client given no `logOptions` leaves it as it is. There is no level that turns logging off; a sink
that does nothing does. A sink is a function of the level, the line and what came with it, such as
the error a tool threw, so the one an app hands Stream Chat and Video takes this SDK's lines too:

```ts
import { chatLoggerSystem } from "stream-chat";
import { videoLoggerSystem } from "@stream-io/video-client";
import { agentsLoggerSystem, type Sink } from "@stream-io/stream-agents";

const sink: Sink = (level, message, ...data) => myLogger[level](message, ...data);
for (const system of [chatLoggerSystem, videoLoggerSystem, agentsLoggerSystem]) {
  system.configureLoggers({ default: { level: "info", sink } });
}
```

Stream Chat 9 has no `chatLoggerSystem`: it takes a `logger` function of its own. A line never
carries a token, a URL or what was said: a request that got no answer is named, not described,
since what the network says of it names the router's host.

A listener of the app's that throws, on a session or its speech, is logged at `error` and also
reported through `reportError` as a browser reports a DOM event listener's error, or, where there
is no `reportError` (Node, React Native), printed with `console.error`. A sink that keeps the SDK
quiet does not hide the app's own bug, and with the default sink the console can show it twice.

## Working on this package

The package is a workspace of the repository's Yarn workspace, with the example apps that use
it (`package.json` and `yarn.lock` at the repository root). Install from anywhere in the
repository with `yarn install`; the `yarn` you already have runs the release committed under
`.yarn/releases`, so Corepack is not needed. Then, here:

```bash
yarn types                          # regenerate src/generated/api.ts from the spec
yarn test                           # typecheck, then the suite
yarn test:local                     # against a router running on this machine
yarn test:qa                        # against the hosted deployments
yarn test:integration               # device posture and one Stream connection, see below
yarn build                          # dist/, what gets published
yarn dev                            # build, then rebuild dist/ and its types on every change
yarn example build/examples/voice.js
```

The example apps depend on this package as `workspace:*`, so they run its `dist/`, not a
release: `yarn dev` here (or `yarn sdk:dev` from the root) next to an app's own dev server is
the loop for a change that spans both. Yarn does not install a package version published less
than two days ago (`npmMinimalAgeGate` in `.yarnrc.yml`).

The generated types are committed, so installing the package needs no code generation, and
`yarn types --check` is what CI uses to catch a spec that has moved without them.
`acceleration/api/openapi.yaml` is the source of truth: after editing it, regenerate every
client — see [acceleration/README.md](../../acceleration/README.md).

The tests run against a real HTTP server and a real WebSocket upgrade rather than a stubbed
`fetch`, so what they exercise is the request this SDK actually puts on the wire.

`yarn test` is hermetic and is what CI runs, once with the `stream-chat` 10 the lockfile has,
once with the newest 9 and once with the newest 10. To run it against 9 here:
`yarn add -D 'stream-chat@^9'`, then `yarn test`, then `git checkout package.json ../../yarn.lock`
and `yarn install` to go back. The two
live suites are not part of it and are not in CI: they talk to a deployment, and they skip
rather than fail when there is none to
talk to — a laptop with no router up, or a checkout with no credentials, is not a broken
build. `test:local` wants a router on `LOCAL_ACCELERATION_URL`, default
`http://127.0.0.1:8098`. `test:qa` wants `STREAM_API_KEY` and `STREAM_API_SECRET`, and
reaches `QA_ACCELERATION_URL`, which it skips without, and `QA_DOCS_SEARCH_URL`. They are the only place
the claims above are checked against a real backend rather than against a test one, which
is worth running before trusting any of them: three of them are `todo` there today, each
naming what the deployment does instead.

`test:integration` checks the two promises a client SDK makes. A device holding a user's token
is refused every server-side operation (minting a call or chat token, claiming a guest,
configs, sync, simulations, memories, the dispatch socket) with a 403 `server_side_only`. And
however many sessions ask, there is one Stream Chat and one Stream Video socket for the user,
none at all beside a `StreamChat` the app handed over with `client.use`, nobody left online
after `client.disconnect()`, and no push device but the app's own. Sockets are counted off
Node's diagnostics channels, so they are the connections that actually left the process.

The posture half needs a router that verifies credentials, which the Docker one in proxy mode
does not. Mint a key against its Postgres and run a second router in `api_key` mode beside it:

```bash
cd acceleration && set -a && source ../.env && set +a
export ROUTER_POSTGRES_DSN='postgres://postgres:postgres@localhost:55432/model_router?sslmode=disable' ROUTER_REDIS_ADDR=localhost:56379
go run ./cmd/router keys create --app-name sdk-suite      # prints the key and secret once
ROUTER_ADDR=:8099 ROUTER_AUTH_MODE=api_key ROUTER_PUBLIC_URL=http://localhost:8099 go run ./cmd/router
```

Then `INTEGRATION_ROUTER_KEY=vak_live_… INTEGRATION_ROUTER_SECRET=vas_live_… yarn
test:integration` (`INTEGRATION_ROUTER_URL` defaults to `http://localhost:8099`). The Stream
half wants the Docker router on `STREAM_ACCELERATION_URL` with `STREAM_ACCELERATION_CUSTOMER_ID`,
`STREAM_API_KEY` and `STREAM_API_SECRET`, all read from `.env`. Each half skips without its own.
Run it from a shell without `.env` sourced, or `yarn test` reads the same variables and fails.

They hold real conversations, so they spend the app's daily token allowance, and run often
enough they will spend all of it. A test that finds it gone skips saying so rather than
reporting the deployment broken — worth recognising in the output, because everything else
still passes and only the one test that needed an answer steps aside.

### Releasing

The **Release JS SDK** workflow publishes to npm, run by hand from the `main` branch.
semantic-release (`release.config.mjs`) reads the commits since the last `sdk-js-v*` tag and counts
those that changed what the package ships (`src` or `package.json`), whatever their scope, and those
scoped `sdk-js`, whatever they changed (`release-commits.mjs`). A pull request counts once, by its
title, whether it was squashed or merged. Of those, `feat`, `fix` and `perf` move the patch, and
only a breaking change moves the minor. The package is released only as 0.x.y, and
`release-zero-major.mjs` fails a run, dry runs included, that works out any other version. A commit
whose title is not a conventional commit (`AI-1234: …`) and that changed what the package ships is a
patch, listed under Other Changes; its body is not read, so a `BREAKING CHANGE:` footer under it is
not a break. The workflow runs as a dry run unless that box is unticked, printing the version and
notes it would publish. semantic-release, its preset, its commit analyzer and its notes generator
are devDependencies of the workspace root, locked in `yarn.lock`, and the workflow runs them as
`yarn release:sdk-js`.

It publishes with npm trusted publishing, so there is no token: npmjs.com trusts GitHub Actions
for `GetStream/Agents`, workflow `release-sdk-js.yml`, which was set up once the first version
had been published by hand. The version in
`package.json` is not maintained: semantic-release writes the next one into the package it
publishes and nothing is committed back, so the committed one is the placeholder
`0.0.0-development`. The release is the newest `sdk-js-v*` tag, and npm.

`prepublishOnly` runs `npm run build`: Vite (`vite.config.ts`) builds `dist/`, one module per
source file, and `tsc` writes the declarations beside them. The build writes the version in
`package.json`, which semantic-release has just set, into `VERSION`, the release every request
from Node names in its `User-Agent`. The source names it `__SDK_VERSION__`; run through `tsc`
alone, as the tests and examples are, `VERSION` is `0.0.0-development`.
