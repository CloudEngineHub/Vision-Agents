---
name: sdk-kotlin
description: How to build and extend the Kotlin/Android SDK in sdks/kotlin. Read this before changing stream-agents-android-core, or before adding a Kotlin client for a new endpoint.
---

# Kotlin SDK conventions

The per-language half of [sdk](../sdk/SKILL.md). It records the decisions the modules in
[`sdks/kotlin`](../../../sdks/kotlin) already follow, so a change lands consistently rather than
re-litigating them. It mirrors [sdk-swift](https://github.com/GetStream/stream-agents-swift/blob/main/.claude/skills/sdk-swift/SKILL.md): the two SDKs are the same
API in two languages, and a feature added to one belongs in the other.

Assume Kotlin 2.4, JVM 17 bytecode, AGP 9, Gradle with the version catalogue in
`gradle/libs.versions.toml`. Client side only: no folder sync, no dispatch, no config writing.

## The modules, and what they are called

```
core   io.getstream:stream-agents-android-core   io.getstream.agents.android.core   Headless Android library: HTTP, socket, state, Stream Chat (no Compose, no WebRTC)
ui     io.getstream:stream-agents-android-ui     io.getstream.agents.android.ui     Jetpack Compose chat UI & AgentSessionState (depends on :core; no WebRTC)
voice  io.getstream:stream-agents-android-voice  io.getstream.agents.android.voice  WebRTC voice (`VoiceSession`, Stream Video) + Compose voice UI (`VoiceState`, `VoiceScreen`, `VoiceGlow`, `VoiceWave`) (depends on :core, stream-video-android-core; declares RECORD_AUDIO)
```

Three Android library modules, mirroring Swift's split between `StreamAgents` and `StreamAgentsVoice`
so text-only apps never pull in Stream Video / WebRTC (`libjingle_peerconnection_so.so`) or
`RECORD_AUDIO`. The artifacts follow Stream's Android names: group `io.getstream`, kebab-case
artifact IDs, reverse-DNS lower-case Kotlin packages.

- `core` is a headless `com.android.library`. It holds sessions, responses, the event socket,
  `Conversation` state, tools, guests, scheduled tasks, router search, `session.chat(context)`,
  `session.channelState(context, scope)`, `LiveReasoning`, `LiveUI`, and `TurnMessage`. It depends
  on `stream-chat-android-client`, **never** on `stream-video-android-core`, Jetpack Compose, or
  `stream-chat-android-ai-compose`. Internal cross-module hooks needed by `:voice`
  (`Backend.shared`, `Backend.give`, `Backend.refreshedStreamToken`, `Backend.checkConnectedAs`,
  `AgentSession.cameraFrames`, `AgentSession.awaitStop`, `CameraFrames`, `AgentsException.reporting`)
  are annotated `@InternalAgentsApi`.
- `ui` depends on `:core` + Compose + Markdown and ships `AgentSessionState`, `SessionScreen`,
  `MessageList`, `MessageInput`, `MarkdownLatex`, `ToolCalls`, `Suggestions`, and `StreamAITheme`.
  It has **no** dependency on `:voice`, WebRTC, or `RECORD_AUDIO`.
- `voice` depends on `:core` + `stream-video-android-core` + Compose UI (without `:ui` or
  `stream-chat-android-ai-compose`) and ships `VoiceSession`, `VoiceAgentState`, `VoiceState`,
  `VoiceScreen`, `VoiceGlow`, `VoiceWave`, `VoiceIndicator`, `VoiceCaptions`, `VoiceControls`,
  `rememberVoiceState`, and `VoiceMeter`. It is the only module that depends on Stream Video or
  declares `RECORD_AUDIO`. Pass `AgentSessionState.session` to `rememberVoiceState(session = ...)`
  or `VoiceState.forSession(...)` to upgrade a chat session onto a voice call.
- Stream Chat 7.15.0+ comes from `https://stream-io-repo.com`, not Maven Central;
  `settings.gradle.kts` lists it for `io.getstream` only.
- AGP 9 compiles Kotlin itself: apply `com.android.library`, never
  `org.jetbrains.kotlin.android`.
- compileSdk 37 is Stream Video 1.34's floor; minSdk 24 is Stream's.

## HTTP and the socket

Ktor's client on the OkHttp engine. OkHttp because it is what Android apps already carry and
what Stream's SDKs use, so a host can hand in its own `OkHttpClient` (interceptors, pinning, a
proxy) and have it apply to requests and the socket alike. Ktor on top because its WebSocket
session and its request builders are coroutine-native; bare OkHttp is callbacks.

- `expectSuccess = false`: a status is read and mapped, never thrown by Ktor.
- Path segments go through `appendPathSegments(..., encodeSlash = true)`. A session id is data,
  and a `/` in it must not become a path.
- One read loop per socket. Answering a tool call happens in that loop, never in a collector of
  `events()`, so nobody collecting cannot stall a tool.
- **Every session's socket is resumed** (`AgentSession.reconnect`), as the [sdk](../sdk/SKILL.md)
  skill's paragraph on resuming `watchSession` describes, a call's too. Whether a session is on
  a call is decided as its socket first opens (`start()`'s `call`). A call's socket closed with
  1012 (`ROUTER_RESTARTING`) is not reopened: the router going down took the agent off the call,
  and a watch on the next router would carry the conversation on in writing, so it stops with
  `SocketClosed` in `failure`. Before each attempt a call looks itself up
  (`GET /v1/agents/sessions/{id}`): ended stops with no failure, a 4xx but 429 or a
  `Configuration` (signed out) stops with it, anything else waits for the next attempt. A text
  session never looks itself up. `start()` opens every socket with `resumable=true` and `healthcheck=true`; `read` keeps the last `cursor` a frame carried (not
  every frame has one, and a reconnected socket's `resumed` names the newest frame before the
  missed ones follow, so its cursor is taken only when `complete` is false) and skips the
  `resumed` a first socket starts with. On any close but 1000 or 1005, a connection lost
  without one (`SocketClosed` 1006), or a socket let go of here (`SessionSocket.drop`, which
  closes it with 1001 and ends its flow with `SocketClosed` 0, so it reads as a drop), it reopens with the cursor and the `request_id` of the last
  question asked through `responses`, until it opens, a 4xx refuses it (`SessionSocket.open`
  tries a 401 once more with a fresh token; a 429 is not a refusal), or the session is closed or
  detached. No time limit. The waits are the SDK's own: at once, then 1 s doubling to 25 s, kept
  from one drop to the next (`retryWait`) and started over only after a socket stayed open
  `STEADY_AFTER`, 10 s (one healthcheck interval), so a router that takes the socket and closes
  it at once is asked less and less often; each wait cut to a random point in its second half (jitter). With a `Context` (`StreamAgents(..., context)`, kept
  as `Backend.appContext`), `start()` makes a `DeviceWatch` before the socket opens, which
  registers `ConnectivityManager.registerDefaultNetworkCallback`, observes
  `ProcessLifecycleOwner` (added and removed on the main thread), and hands what they say to
  `Recovery`, a pure class with the decisions (`RecoveryTest` checks them on the JVM). The
  network going lets a socket carrying the conversation go (`SessionSocket.drop`, for the opening
  recorded as `opening`); no attempt is made while it is gone (`untilMayTry`), and it coming back
  wakes the wait, so the first attempt after is at once. Only a change counts: a first reading of
  no network is not believed. The signals carry the `Network`, so a default network changing to a
  different one (a handover, which often comes as `onAvailable` for the new one with no `onLost`
  for the old) lets the socket go too and reopens it at once, and an `onLost` for a network the
  default already moved away from is ignored. The app going to the background (`ON_STOP`) keeps the socket for
  `BACKGROUND_GRACE`, 10 s: Stream Chat lets its socket go at `ON_STOP` itself (which
  `ProcessLifecycleOwner` sends 700 ms after the last activity stops), and a reply in flight or a
  tool running is given a little longer, short of the cached-app freezer. Then it is let go, no
  attempt is made until `ON_START`, which wakes the wait. A socket that opens in the background
  with the grace over is let go at once (`letGoIfAway`). A session moved onto a call
  (`session.callId` not empty) keeps its socket and may reopen it in the background; the network
  going still lets it go. That reads only what this device last heard from a request: whether the
  agent is on the call is `Conversation.isOnCall` (`AgentSession.isOnCall`), seeded from
  `session.callId` and then following `joined`'s `on_call`, sent each time voice starts or stops
  on any device. An answer to `startVoice`, `stopVoice` or `update` sent before a `joined` the
  socket read since does not undo it (`onCallReports`, counted per `joined` that says). A process already in the background when the watch starts (the
  observer is added while `ProcessLifecycleOwner` is below `STARTED`, so no `ON_STOP` comes) is
  taken as away: `Recovery.Signal.Watching(appStarted = false)` decides `TimeGrace`, as `ON_STOP`
  does, and the grace timer starts. The watch stops on `close()`, `detach()`, the socket stopping, and
  a `start()` that failed; one stopped before it started never registers. Without a `Context`
  only the healthchecks notice a drop, and only the waits pace the attempts. Meanwhile `isConnected` is false, `events()` collectors
  collect on, approvals wait and tools run. Every `tool_result` (`deliver`, a declined call's
  included) is kept in `kept`, by call id, until `tool_call.finished` or `tool_ran` names the call
  or `tool_cancel` cancels it, and all kept are sent again on the socket that carries on: `send`
  returns once a frame is queued, so one written into a socket that was dropping is lost with it,
  and the router never resends a call from before the cursor. A second result for a settled call
  is answered with `tool_result_ignored` and changes nothing (`resolveTool` in the router's
  `sessionws.go`). Not on `tool_result_ignored`: every watcher is sent that for any watcher's
  result. `kept` holds at most `EVENT_BUFFER` calls, oldest dropped first, and is emptied on a
  `resumed` with `complete` false and when the session is closed, detached or stops. A
  reconnected socket's `resumed` reaches `events()`; when `complete` is false,
  `approvals` is emptied (a restarted router asks again about the calls it still waits on),
  `Conversation` finishes the reply in flight when the receipt is settled or absent, and one
  `interrupted` question is asked once more under a new request id (`Responses.ask`) if it was
  asked within five minutes; it is launched holding `lifecycle`, and not at all once `close()`
  has set `closing`, so `close()` waits for any that started, and for the read loop, before it
  stops the session. Missed turns are not read back into `conversation`.
- **A silent socket is a dropped one.** OkHttp answers the router's pings but a connection that
  went away without a close reads as open until TCP gives up. `SessionSocket`'s read loop
  `select`s on the next frame with a timeout of three of the last healthcheck's `interval_ms`
  (30 s at the router's 10 s), restarted by every frame read; when it fires the socket is let go
  as above. Nothing is timed before a socket's first `healthcheck` (a router without them sends
  none), and the timeout is kept per opening, so a socket reopened onto such a router is not
  timed by the last one's. Healthchecks are consumed there: they never reach `events()` or
  `Conversation`, and carry no cursor.
- Credentials travel as `Authorization: Bearer <jwt>` (with `?api_key=` in `api_key` mode) on HTTP
  and `Sec-WebSocket-Protocol: stream-agents.v1, stream-auth.<jwt>` (plus `Authorization`) on the
  session socket, never in the query string, where they end up in logs. Local `noauth` mode
  (`ROUTER_AUTH_MODE=noauth`, `DEVELOPMENT=true`) uses `appId` (or `customerId` alias) and
  optional `organizationId` to emit an unsigned JWT (`{"typ":"JWT"}`, `alg` unset, empty signature).
- A tool that throws is answered with `error`, never dropped. What it says is `toolFailure`:
  `StreamAgents.onToolError` (held on `Backend`, so every session of the client reads it when
  the call fails), else the error's message, cut to 1,024 characters with an ellipsis either way,
  as JavaScript's `Tools.failure`. A hook that throws is answered with only "`<name>` failed".
  The camera's "nothing recent" is the SDK's own words and goes out as the output, not as a failure.
- `interrupt` is a socket command. The REST `interruptSession` is not client-accessible.
- There is no `say` (AND-2111): the router refuses it from an end user's device with
  `server_side_only`, and this SDK runs only on one, so it could never work. Do not add it back;
  a backend sends `say`.

## State

`AgentSession` exposes `StateFlow`s: `conversation`, `isConnected`, `failure`. One immutable
`Conversation` holds the turns and what the agent is doing, so a screen never sees a transcript
and a state that disagree. It is a value with `reduce(event)`, tested on verbatim router
frames with no network; most new event handling belongs there.

- `events()` gives each collector its own `Channel` of `EVENT_BUFFER` (256), registered in
  `readers` when it starts collecting, with no replay. One that falls behind reads what it holds,
  in order, then throws `AgentsException.FellBehind` and is dropped; the socket never waits for
  it, and other collectors lose nothing. `finishReaders()` completes them all, and any started
  after, once the session stops being followed here (`stopped`, `release`). `on()` handlers read
  a `SharedFlow` of their own.
- The session owns a `CoroutineScope(SupervisorJob())` and `close()` cancels it. It is not tied
  to a screen; a `ViewModel` holding it is the usual home.
- `CancellationException` is never caught and mapped. A screen going away is not a failure.
- A reply's interactive UI (`ai_ui`) reaches the session's socket first, as `ui_delta` and
  `ui_completed`, which `Conversation` folds onto the turn as `Turn.ui` (`TurnUI`), merging an
  `openui` patch onto the turn before's card. While OpenUI streams, `TurnUI.content` holds only
  its finished statements, so a card grows a part at a time, and a turn has no `Turn.ui` until
  one is finished. A turn that ends with no `ui_completed` (an interrupted reply) settles on
  `responded` or `interrupted`: its UI is complete, with the last statement shown when it closed.
  `LiveUI` shows it on the reply while Chat is writing it and its own `ai_ui` isn't complete, by
  the rules in the `generative-ui` skill: `observe` each conversation (it says whether what shows
  changed), and read each message's custom data from `overlay(messages)`, by message id, into
  `AIUIDocument.from`. A call screen shows no channel; show the newest `Turn.ui` there through
  its `customData`, with an `AIUIHost` of its own.
- A written reply's thinking and tool calls reach the socket as `reasoning_delta` and each
  call's `tool_call.*` state (an `AgentEvent.ToolCallState`, the one type a call's progress is
  kept in), which `Conversation` folds into `Turn.steps` in order, leaving the `tool_started`,
  `tool_updated` and `tool_ran` the router sends beside them alone so no call shows twice: a round of thinking `r1`, `r2`... opens on a delta after anything else
  and completes when the turn writes text or UI, calls a tool, answers or is cut off, and is timed
  from when the turn was asked or went on (a private `resumedAt`, counted in equality as
  `uiWritten` is); a `TurnStep.ToolCall` holds its call's latest state as `call`. A turn is
  `isDone` on `responded` with no `pending_work`, or `interrupted`. A `responded` with
  `pending_work` keeps its reply open (a private `owed` set) and the state `Responding` (unless
  skills are working), so an indicator stays on while its tools run or a call waits for the
  person. The reply ends when the turn that carries it on begins, once a call of it was stopped
  (cancelled without `rejected_at`; a declined call is answered by the model) and none is still
  running or waiting, or when the model fails writing it; one in that state at its `responded`
  is never owed. A `responding` for a turn an early delta or tool call already started adds no
  turn but still ends the owed replies; one that came again for a turn already done ends nothing. An `error` in `llm`, or naming no part, ends every open reply and
  leaves somebody talking `Listening`; one in `sts`, `stt`, `tts` or a tool ends nothing.
  `left` ends the conversation and owes nothing more. A `joined` with `on_call` false ends
  every owed reply with no call running or waiting: on a call each `responded` is owed while it
  is spoken, and nothing carries it on once the call ends. A reported `failure` lasts until the person
  asks again or a `responding` begins. An incognito session has no
  channel, so `chat()` throws: `AgentSession.turnMessages` (`TurnMessage.messages`) is the
  conversation in the channel's shape, one reply per question, steps as `type to fields` for
  `AIMessagePart.parts`, rounds numbered across the reply, a call in `approvals` as
  `awaiting_approval` for the user `setUser` named. `AgentTransport` shows one from it.

## The generated models

`generate.py` prunes the spec to the allowlisted operations and the components they reach,
then runs `openapitools/openapi-generator-cli` in Docker for **models only**, with
kotlinx.serialization. The request layer is hand-written: twelve calls do not need a generated
client, and a generated one would be public API we did not design.

- Generated code is `internal` (`nonPublicApi`). Every public type is hand-written in `core`
  and mapped with `of(schema)` / `.schema`. Never return a generated type.
- `generate.py` fails if an allowlisted operation is not `x-client-accessible`. Adding an
  endpoint means adding it to `OPERATIONS` and rerunning.
- Schema **defaults are stripped** before generating. A default is the router's to apply; in
  the model it is the value a field starts as, and a caller's `false` equal to it would be
  dropped while the config it was overriding kept its `true`. Every field starts null, the
  JSON is `explicitNulls = false`, and null means "omit and let the config decide".
- Open-ended objects are `JsonElement`/`JsonObject`, never `Map<String, Any>`.
- Enums map to ours with an `Unknown` case, or fold to the nearest meaning the way Swift does
  (`Session.State` is `Live` or `Ended`). A value the server adds is never an exception.
- Dates are `kotlin.time.Instant`. A date that does not parse is `Unreadable`, not a crash.

## Errors

One sealed `AgentsException`: `Http` (status, the router's reason, `Retry-After`), `Transport`,
`SocketClosed` (code, reason), `Unreadable`, `Configuration`, `Reported` (code, context). Keep
transport failure, an HTTP status, a decoded body and a close code distinct; never classify by
parsing a message. Every `failure` the SDK publishes is one: `AgentSession.failure`,
`VoiceSession.failure` (Stream Video's and the device's errors as `Transport`, with them as the
cause) and `Conversation.failure`, the router's `error` frame as `Reported`.
`AgentsException.reporting` is how an error becomes one, and a cancellation becomes none. A 401
with a `TokenProvider` refreshes once and retries once, single-flighted behind a `Mutex`, and
only while the user set is the one it was sent for (`expireToken(refused, sentFor)`): a body
written for one user is never sent again as the next. The `Identity` is read once (`acting`) and
both attempts' `headers(who)` are built from it (the retry from the same user set again with a new
token, `againAs`), as are `SessionSocket.open`'s two dials, so a `setUser` between the check and
the retry cannot send it as the new user. `againAs` is null once another user, or none, is set,
and the first 401 (or socket refusal) stands: no provider of a user signed out is asked, which
for a guest with a store would renew the guest who left. The token held
(`cached`) is kept with whom it was fetched for, and another user's is never used.

A log line names no host or URL. `warn` takes no throwable, since logcat would print its stack
trace and OkHttp's messages in it name the router's host and port; what failed goes in as
`described(e)`: an `Http`'s status and request id; the type alone for a `Transport`, an
`IOException` or anything either caused, whose message can name the host; otherwise the type and
its message, so an app's own handler or `TokenProvider` failure says what it was. An anonymous
class is named by the nearest type it extends that has a name.

`Http` is read by one function, `refusal` in `Requests.kt`, for a request and a refused socket
handshake alike: `reason` is the envelope's `message`, beside `type`, `code` and `docUrl` as
strings (the router adds values), and `requestId` is `X-Request-Id`, what a 500 is quoted by. A
body that is not the envelope (a proxy's page, an empty one, an older `{"error": "..."}`) keeps
its trimmed text, or the status phrase, as `reason` with those three null. Ktor drops a refused
upgrade's response, so `Backend` opens sockets through `Handshakes`, which reads it in OkHttp's
`onFailure`.

## Stream clients: chat and video

Stream is set up once: the key, and the user and token `setUser` is given, are the one identity
for the router, Stream Chat and Stream Video. There is no call token and no credentials object.

- `Backend.shared(kind, open, disconnect)` builds one client per kind, key and user however many
  sessions ask, keyed before any token is asked for, and forgets one that failed to open.
  `give(kind, client)` records the app's own, handed over with `agents.use(...)`. Both are
  `internal`.
- `agents.disconnect()` closes only what was built. Leaving a call or closing a session
  disconnects nothing; the next session reuses the client.
- `ChatClient` and `StreamVideo` are one per process, and building another replaces the app's.
  One the app built without handing it over is adopted if it is connected as the same user and
  refused with `Configuration` otherwise. `Chat.kt` and `VoiceSession.kt` each remember the
  last client they built, so they can tell their own instance from the app's.
- A hand-written type that holds a token (`StreamCredentials`, `Guest`) overrides `toString()` to
  show it as `[redacted]` (`REDACTED`), since a data class prints every field. The generated
  models are internal and cannot be masked by the generator: never log one.
- A token provider that asks `backend.streamCredentials(refresh = true)` again, never one fixed
  token: a token expires an hour in, and two clients refreshing at once fetch one.
- Camera direction and state are set before joining, so no front-facing frame is published.
  Speakerphone on after joining, since a hands-free agent wants the speaker.
- The camera is sampled for the agent through `call.videoFilter`, the call's one filter slot.
  Whatever filter is there stays underneath and runs first (moderation's blur is a
  `BitmapVideoFilter`, so the one over it is too), and `CameraFilter` puts itself back on top
  when something replaces it. Never clear the slot or replace a filter you did not set.
- `RECORD_AUDIO` and `CAMERA` are the host's to request. The emulator does not test echo
  cancellation, Bluetooth or routing; release RTC changes after device testing.

## Tests

JUnit 5 through `kotlin-test`. Never mock; assert on state and outputs, never on a call.

1. **The state machine and the wire.** `ConversationTest` and `WireTest` run real frames through
   `reduce` and the codecs, in milliseconds.
2. **A real loopback router.** `TestRouter` is a Ktor CIO server on `127.0.0.1:0` that records
   what arrived and answers what the test scripted, sockets included. That is how headers,
   bodies, error statuses, close codes and tool round trips are tested without a mock.
3. **Sharing and posture.** `StreamClientsTest` proves a second Stream client is never built:
   sessions asking at once share one, the app's own is used and left connected, `disconnect`
   closes only what was built. `PostureTest` drives every operation the SDK has against
   `TestRouter` and fails if one is not `x-client-accessible` in the spec. Add to both when a
   new operation or a new Stream client appears.
4. **Live.** `LiveTest` is gated on `VISION_AGENTS_URL` (`@EnabledIfEnvironmentVariable`), the
   Kotlin answer to `@pytest.mark.integration`. `KeyedRouterPostureTest` is gated on
   `INTEGRATION_ROUTER_KEY` and checks a device token's 403s against a router in `api_key` mode.
5. **An Activity and a composition.** What only a real Activity shows (where a `remember*`
   holder is kept, a configuration change) runs under Robolectric with the Compose test rule
   (`junit4.v2.createAndroidComposeRule<ComponentActivity>()`): JUnit 4 on the vintage engine,
   `@Config(sdk = [36])`, as `RememberAgentSessionStateTest` and `RememberVoiceStateTest` do.
   Wait with `waitForIdle()` in a loop with a deadline, since `waitUntil` does not run the main
   looper the holders' coroutines resume on.

The tests are JVM unit tests run by AGP (`:core:testDebugUnitTest`), with no emulator.

CI is [`client-sdks.yml`](../../../.github/workflows/client-sdks.yml), on any change under
`sdks/kotlin` or to the spec: `:core:testDebugUnitTest`, `:core:apiCheck` and
`:core:assembleRelease`, then `generate.py` again, failing if the generated models differ from
what is committed.

The public API is dumped to `core/api/core.api`, and `apiCheck` fails when the release classes
and the dump differ. A change to the public API regenerates the dump in the same PR, with the
Docker command in `sdks/kotlin/DEVELOPMENT.md` running `./gradlew :core:apiDump`, and the reviewer reads its diff as the
API change. The validator's own wiring needs the `kotlin-android` plugin, which AGP 9 replaces, so
`core/build.gradle.kts` registers its tasks by hand.

Wait on a condition with a deadline (`until { ... }`), never a fixed delay. A collector that
must see an event has to be subscribed before the frame is sent: start it with
`CoroutineStart.UNDISPATCHED`, or it races the socket.

Docker only; the commands are in `sdks/kotlin/DEVELOPMENT.md`. Build output stays under `build/` and `.gradle/`,
which `sdks/kotlin/.gitignore` covers.

## Reviewing a change

Reject it if it:

- exposes a generated type, or a Stream type anywhere in `:core` except `chat()` and `channelState()` (or in `:voice` except `VoiceSession` and `StreamVideo` helpers);
- pulls `stream-video-android-core`, WebRTC, Compose, or `RECORD_AUDIO` into `:core`, or WebRTC / `RECORD_AUDIO` into `:ui`;
- sends a schema default the caller did not set;
- answers tools from a collector, starts a second read loop, or replays `respond`/`tool_result`;
- treats an unknown frame or enum value as fatal;
- catches `CancellationException`, or reports an HTTP status as a transport failure;
- hand-edits generated code, or adds a method for an operation that is not client-accessible;
- adds views to `:core` (Compose views belong in `:ui` or `:voice`);
- builds a second Stream client, replaces the app's process-wide one, or disconnects one the
  app gave;
- mocks, or asserts that a method was called.
