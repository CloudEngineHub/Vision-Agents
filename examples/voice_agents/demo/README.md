# Demo

One agent, configured by Go and talked to by an Android app in [the Android demo sample](https://github.com/GetStream/stream-agents-android/tree/develop/stream-agents-android-demo-sample)
or a Flutter app in [the Flutter demo sample](https://github.com/GetStream/stream-agents-flutter/tree/main/examples/flutter_demo). It is the whole split the SDKs assume: a
backend decides what an agent is, and a phone only holds conversations with it.

```
agent.yaml           what the agent is called
instructions.md      what the agent is told
skills/              what it can go away and think about
knowledge/           what it can look things up in
configure/main.go    the backend half: pushes all of the above, then exits
backend/main.go      the backend half that stays up: signs the Stream token the phone is its user with
```

## Run it

Start the router and its Postgres and Redis, from the repo root, with `ROUTER_AUTH_MODE=proxy`
in the repo `.env` so it trusts the customer and user ids it is given. Not `noauth`, which takes
every caller for the backend: the phone's user would never join its own chat channel.
In proxy mode the router starts without `ROUTER_DEV_KEK`, but connectors, channels and SIP
trunks need it, and the default `api_key` mode refuses to start without it. So make one if
`.env` has none, and only once: running it again leaves the secrets already stored unreadable.

```bash
grep -q '^ROUTER_DEV_KEK=.' .env || echo "ROUTER_DEV_KEK=$(openssl rand -hex 32)" >> .env
docker compose up --build
```

Store the agent. This is the Go SDK doing the things a phone is not allowed to do:

```bash
cd examples/voice_agents/demo
STREAM_ACCELERATION_URL=http://localhost:8080 \
STREAM_ACCELERATION_CUSTOMER_ID=examples \
go run ./configure
```

A config belongs to one customer. The Volt dashboard (see the `dashboard` skill) shows the
configs of a numeric app id rather than `examples`, so store the agent under that id to see it
there. The apps' customer id has to match whatever you use here.

```
agent      demo (config 581427bbd7a40e71d6c049e225a59ca0)
skill      refund_decision (20s)
knowledge  policy.md (774 characters)
```

The apps already name the agent `demo`, the name in `agent.yaml`. An app is told which agent it
talks to rather than looking it up, because reading the configs is server-side only.

Leave the other backend running, which signs the Stream token the phone is its user with. It
takes the secret of the Stream app the router runs in, and the apps take that app's
`STREAM_API_KEY`:

```bash
STREAM_API_SECRET=<the router's STREAM_API_SECRET> go run ./backend
```

Then run one of the apps, as its README says, and ask about an order in the chat or start a
call.

A chat runs on the agent's own model, as a call does: which model a session runs on is the
backend's to choose, and the router refuses a device that names one.

Knowledge needs `TURBOPUFFER_API_KEY` on the router. Without it the sync says so and carries on:
the agent keeps its instructions and its skill and loses the returns policy, and the refund
skill then cannot say a refund is owed.

## What each half is allowed to do

`configure` sends only `X-Customer-Id`, which a router with no proxy in front of it reads as a
backend, so it may write configs, define skills and ingest knowledge. The app sends
`Stream-Auth-Type: jwt` as well, which declares it a device, and the router answers 403 for all
three. `backend` never talks to the router: it holds the Stream secret, which is all signing a
user's token takes.

The router is server-side only by default, and opens five operations: search, and opening,
listing, closing and watching a session. That is everything the apps do. Nothing in the client
SDKs can even ask for the rest: their generators refuse to generate a method for an operation
the spec does not mark `x-client-accessible`.

Two calls do the configuring, and the order matters:

- `DefineAgent` says what *runs* the agent — which models transcribe, answer, speak and think.
- `SyncAgent` pushes what the agent *knows* — the three things in this directory. It keeps the
  models it finds, which is why it goes second: storing a config replaces it, so doing these
  the other way round would wipe the instructions.

`SyncAgent` also fingerprints the directory, so running it twice with nothing changed does
nothing.

## The tools

- **`lookup_order`** is a tool the model calls that runs on the phone. Its data never leaves
  the phone; the agent asks, and only sees the answer. Ask about order `A-1042` or `A-1043`.
  `configure` names it in `visible_tools`, which is what shows its call on the reply.
- **`issue_refund`** asks first. Ask for a refund on `A-1042`: once the refund skill says it is
  owed, the agent calls it, and the call waits for you, on the reply in a chat and on the call's
  screen in a call. Refund and the tool runs; Not now and the agent is told you declined.

## No auth

A few constants in each app: the router's URL, this backend's URL, the customer id, the Stream
key and the agent's name. That is the whole configuration, because the router is running in the
mode where it trusts the customer and user ids it is given, and the key is Stream Chat's and
Stream Video's alone. In front of a real deployment the router is reached by the key and the
same token, and nothing else in the app would change.

The app is the user `demo-caller`, and a session belongs to whoever opened it, so it reaches
its own sessions and nothing else. A deployment verifying tokens draws the same boundary around
the `user_id` its token names, which is what stops one person reading another's conversation.

On a device, point the app at your computer's address on the network, and start the router with
`ROUTER_PUBLISH_ADDRESS=0.0.0.0` so compose publishes it beyond localhost.
