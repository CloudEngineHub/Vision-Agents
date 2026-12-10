---
name: sdk-swift
description: How to build and extend the Swift SDK in sdks/swift. Read this before changing StreamAgentsCore, StreamAgentsVoice or StreamAgentsUI, the Swift demos' use of Stream's AI components, or before adding a Swift client for a new endpoint.
---

# Swift SDK conventions

The per-language half of [sdk](../sdk/SKILL.md). It records the decisions the package in
[`sdks/swift`](../../../sdks/swift) already follow, so a change lands consistently rather than
re-litigating them. Where a rule has an exception, the exception is written down.

Assume Swift 6 language mode with complete strict concurrency, iOS 15, SPM only.

## The package

One package, published from this repository, with these products:

- `StreamAgentsCore` (`sdks/swift/core`): the generated client, the socket, the conversation
  state, `session.chat()` (the Stream Chat channel a text session is kept in) and
  `AIAppearance`, the colors, fonts, icons and strings the views of ui and voice share. It
  depends on StreamCore's `StreamCore` and `StreamCoreUI` only: never on `stream-chat-swift`,
  which it reads the channel without (see [Stream Chat](#stream-chat)), Stream Video or
  `StreamChatAI`. The module is not named after its
  client, `StreamAgents`, so `StreamAgentsCore.Session` picks the SDK's type over an app's.
- `StreamAgentsVoice` (`sdks/swift/voice`): `VoiceSession` (joining the agent's call over Stream
  Video), `agents.voice`, `agents.use(_: StreamVideo)` and the views that show a voice agent
  (`AIVoiceGlowView`, `AIVoiceWaveView`). It depends on `StreamAgentsCore` and
  `stream-video-swift` (`StreamVideo` only), never on `StreamAgentsUI`, so only an app that
  takes it compiles and links Stream Video and its `StreamWebRTC` binary (an app taking only
  `StreamAgentsUI` does not, checked by building that scheme alone on 2026-12-07). Every app
  still resolves and downloads both, since
  the package declares them (checked on 2026-12-07 with an app depending on it by path):
  only a manifest of its own, which SwiftPM reads at a repository's root alone, would spare that.
- `StreamAgentsUI` (`sdks/swift/ui`): the views, Stream Chat's AI components ported onto this
  SDK's own types; see [Views](#views). `StreamAgentsOpenUI` and `StreamAgentsA2UI` beside it
  draw a reply's generated UI, one product per format.

Anything that imports `StreamVideo` or `StreamWebRTC` goes in voice. What voice needs of core
that an app must not see (`Backend.shared`, `AgentSession.backend`, `CameraFrames`) is
`package`, not `public`. `CameraFrames` stays in core, since `AgentSession` answers
`get_video_frames` from it; only its video filter is voice's. Voice imports `StreamAgentsCore`
without re-exporting it, so an app on a call imports both.

- **No views in core.** The views are `StreamAgentsUI`, which shows core's `AgentSessionState`
  as it is: no transport, no message protocol, no mapping between message types; see
  [Views](#views). Core and voice never import it. What a view is drawn with is core's
  `AIAppearance`, with the strings of every view in core's `Localizable.strings`, read through
  `AIAppearance.localizationProvider`: that is how voice's views share it without the UI. What
  only voice reads of it is `package` (`voiceVisualizationPalette`).
- Stream's types cross the public API only where an app uses Stream's own SDK: the app's
  `StreamVideo` in `use` and `VoiceSession.call`. The exception is StreamCore, which Chat and
  Video both stand on: its `User` is who `setUser` acts for, its `UserTokenProvider` and
  `UserToken` are how `setUser` asks for a token (the closure an app hands `StreamVideo`), and its
  `RawJSON` is every open-ended value, and core `@_exported import`s it as they do. Do not
  write a second `User` or JSON enum beside them. Nothing generated crosses.
- iOS only, because Stream Video is.
- Core builds with Xcode 27. `stream-video-swift` is required
  from 1.54.0, since 1.51.0's `StreamVideoSwiftUI` does not compile under Xcode 27.
- Declare `platforms:`. An unspecified platform makes consumers discover availability
  failures inside generated code.

**Published from this repository.** SwiftPM reads a manifest and version tags only at a
repository's root, so the manifest is the root `Package.swift`, its targets reaching into
`sdks/swift/core` and `sdks/swift/voice` with `path:`, and the examples reference the root by
path. A release is a `v`
tag, shared with the Python packages: there is nothing to upload, and SwiftPM has no tag prefix
that would give Swift versions of its own. Never move or delete a released tag. `Backend.version`
is the tag's version, a literal the release PR sets (step 2 of the `release` skill), since a
package cannot read its own tag; it is the release `X-Stream-Client` names. An app clones
the whole repository once (`git clone --mirror`, about 300 MB); that is the price of one
repository. Do not make `Package.swift` branch on an environment variable between `path:` and
`url:` — resolution stops being reproducible and development paths leak into releases.

A library's `Package.resolved` is not a promise to consumers; it is gitignored for the package
and committed for the demo apps.

## Concurrency

The conversation state is a `@MainActor` `ObservableObject`; the socket is an `actor`. Not an actor
holding the state with a main-actor projection beside it: that is two truths and a window in
which they disagree.

The state machine itself is a **value type** (`Conversation`) with `mutating func apply(_:)`.
That is what makes it testable without a network, and it is where new event handling goes.

One read loop per connection, weakly capturing its owner *inside* the loop:

```swift
pump = Task { [weak self] in
    for try await event in stream {
        guard let self else { return }   // inside, so each iteration is the only strong hold
        self.apply(event)                // inherits @MainActor: no Task { @MainActor in }
    }
}
```

`guard let self` *outside* an infinite loop is the same retain cycle written differently: the
task owns the object that owns the task, and `deinit` never runs to cancel it.

Where `AgentSession` stands is one private enum, `Lifecycle` (unwatched, waiting, connecting,
connected, reconnecting, dropped, closed), never flags beside each other. Each change is one assignment made
before the next `await`, `isConnected` and `failure` are written from it alone, and an attempt to
connect carries an id it checks after every `await`, since `close()` can run during any of them.
`close()` stops the session over the socket only while it is connected, and over HTTP
(`stopSession`) otherwise: before `start()`, while it starts or reconnects, once the socket
stopped. An attempt still connecting or reconnecting is over before that request, since the router
carries an ended text conversation on when it is watched again. A socket the
router refused never reads as connected. `detach()` closes the socket and leaves the session
running, for a screen following a conversation something else holds; `VoiceSession.leave()` on an
attached voice session does that. A `VoiceSession` holds its `AgentSession` one of three ways
(`VoiceSession.Holding`), and `leave()` follows it: owned (`start`) closes it, watching
(`attach`) detaches it, handed (`VoiceSession(_:)`, a chat moved onto its call) leaves it
followed, since the chat goes on. `end()` closes it in every case, and `deinit` leaves the call
only.

- Exactly one `receive()` in flight per connection. Concurrent receives reorder frames.
- Never `Task { @MainActor in }` per frame. It loses ordering and cancellation.
- Never a callback the socket invokes to mutate state. One sequential pump.
- Tool handlers are `@Sendable ... async throws`, so their bodies run off the main actor even
  though they are called from it.
- Do not mark a type `@unchecked Sendable` to silence the compiler. Map a non-`Sendable`
  generated value into one of ours instead.
- Answering a tool call must not depend on anybody consuming a public event stream. It happens
  inside `AgentSession`.
- A tool added while the session runs (`add(tools:)`) answers calls before the router says it
  is added: the next turn can call it while that answer is on its way. An add refused with a 4xx
  takes the handler back; any other failure (a 5xx, no answer, cancellation) leaves it and marks
  the name unsettled, since the router may have added it. Changes go one at a time.
  `remove(toolNamed:)` drops the handler once the router answers, which waits until no call of
  the tool can still arrive; a removal that gets no answer or a 5xx leaves it unsettled too, and
  the name's next add or remove withdraws it first, a 404 counting as done.
- A tool with an `approval` is not run when its call arrives. The call waits in
  `AgentSession.approvals` until `decide` sends `tool_approval`; then the tool runs (allowed) or
  the call is answered with an error (declined), since the router wants a `tool_result` either
  way. A `tool_cancel` drops a waiting call, stops a running one (its task is cancelled, and
nothing is sent for it), and keeps an answer on its way from running it. A failed send puts the call back, so the person can
  answer again, unless the session closed or ended. A close or detach can cut an answer off:
  `decide` then throws `.transport`, or `.socketClosed` if the close reached the socket first, and
  the call stays out of `approvals`. A tool of the session does not run then, but a call the
  router runs, such as a connector's, may run if the answer reached the router. A call the
  conversation shows waiting that the socket never asked, one the router
  holds itself (a connector's `require_approval`, the agent's scheduling tools for a repeating
  task) or one shown from
  the channel after a restart, is answered with `decide(_: ShownToolCall, ...)`, which sends
  `tool_approval` with the reply's `support_runtime` request and turn and runs an allowed call
  only if it is one of the session's tools. A call answered or run here, either way, is neither
  asked about nor run again when the router sends it again, and one the router cancelled is not
  answered.

## Observation

`ObservableObject` with `@Published`, which is why the floor can be iOS 15: `@Observable` is
iOS 17. Do not add an `@Observable` path beside it; two state systems in one SDK diverge.
`VoiceSession` passes its `AgentSession`'s `objectWillChange` on as its own, so a view
observing the voice session follows `voice.session` too, as nested reads did under
`@Observable`. An app holding a session it does not have yet keeps it in an `ObservableObject`
of its own, the shape of StreamVideo's `CallViewModel`; the demos' `CurrentVoice` is one.

`AgentSessionState` (core) and `VoiceState` (voice) are that object, made for a screen: Kotlin
compose's state layer (#3041) in Swift, with `preview` factories for SwiftUI previews. What they
decide is in value types tested without a network (`SessionChat`, `VoicePhases`,
`VoiceCaptions`); the chat follows the session through `MessageFeed`, so there is one reading of
the channel. Their message is our own `AIMessage`, the name Kotlin gives it. Core never names
`VoiceState`: `state.voice` is voice's extension (`AgentSessionState+Voice.swift`), kept in core's
`package` `voiceSlot`, which `close()` closes, and it reaches the session through the `package`
`sessionOnCall()` and `callLeft()`.

The public stream of events is `AgentSession.events()`, handing each caller its own bounded
continuation — never one stored `AsyncThrowingStream` property. A single stream is not a broadcast:
two iterators compete for elements. It uses `.bufferingOldest(256)`, checks the `yield` result, and
ends a subscriber that falls behind with `AgentsError.fellBehind` once it has read the 256 it holds,
in order, rather than dropping an unknown number of events silently or finishing it as though the
session had ended (as JavaScript's `EventsOverrunError`); every subscriber finishes when the socket
stops for good or the session closes, not
when an attempt that never got a socket fails, so a reader waits for `start()` to try again, nor
while a dropped socket is being reconnected.
`.unbounded` turns a stalled
consumer into a leak.

## The socket

`URLSessionWebSocketTask`. Not a third-party library, which adds TLS, proxy and threading risk
for nothing; not `NWConnection`, which means implementing the upgrade, framing, masking and
control frames yourself.

- The task answers the router's pings itself. Do not decode ping frames as application
  messages, and do not send JSON `"ping"`.
- The task never says when a ping came, and never notices a connection that went away without a
  close (out of a network's range, a node lost): `receive()` waits on, and the request timeout
  does not apply once the socket is open. So every session's socket asks for the router's
  healthchecks (`healthcheck=true`), a call's too, and once one has come, three of its intervals going by with
  nothing read is a lost connection (`SessionSocket.watch`). Nothing is timed before the first
  healthcheck: a router from before them sends none, and its quiet socket is not a dead one. A
  healthcheck never reaches `events()`.
- A socket the session lets go while it still looks open (no healthchecks, the network gone, the
  background task over) goes through `SessionSocket.drop`, which ends its stream with
  `socketClosed` itself and then cancels the task, for the opening it was decided for only. Never
  `close()`: a cancelled read finishes quietly, which reads as the session ending.
- Set `maximumMessageSize`. A socket gone wrong at the far end otherwise buffers without bound.
- Closing is idempotent: cancel the reader, then `cancel(with: .normalClosure, reason:)`. Never
  a bare `cancel()` for a close the user asked for.
- A cancelled read is a close we asked for, not a failure. Finish the stream, do not throw.
- A 1000 close (or 1005, no code) is the router saying the session ended, not a failure: finish
  the stream, so `failure` stays nil. Any other close throws `socketClosed` with the router's
  `closeReason`, never URLSession's description of the connection going.
- URLSession names only the close codes in `CloseCode`. One it does not know, such as the 1012
  the router closes a resumable socket with on its way down, comes back as 1005 with the whole
  close payload as `closeReason`, its first two bytes the code. `SessionSocket.closing` reads it
  back; without that, a router restart reads as the session ending.

**Every session's socket is resumed** (`AgentSession.reconnect`), as the [sdk](../sdk/SKILL.md)
skill's paragraph on resuming `watchSession` describes, a call's too: its audio is Stream Video's,
which a dropped socket never touches, as JavaScript's does (`2026-11-30-session-socket-resume.md`).
But a router going down takes a call with it (the agent leaves it, and a watch on the next router
reopens the conversation in writing), so a call's socket the router closes with 1012 is the call's
end, and a call's socket looks its session up (`sessions.get`) before each attempt and stops once
it ended. That is decided when the socket first opens: a text session moved onto a call
(`startVoice()`) is still a text one, as its conversation outlives the call. It opens with `resumable=true`, keeps the last `cursor` a frame carried (not every
frame carries one, and a reconnected socket's `resumed` names the newest frame before the missed
ones follow, so its cursor is taken only when `complete` is false), and skips the `resumed` its
first socket starts with. On any close but 1000
or 1005, a connection lost without one, or a socket let go here (no healthchecks, the network gone,
the background task over), it opens again with the cursor and the `request_id` of
the last question asked through `responses`, until it opens, a 4xx refuses it (a 401 is tried once
more with a fresh token, a 429 is not a refusal), or the session is closed. Nothing is resent:
a command is not idempotent, and what the router missed it resends itself. Meanwhile readers of
`events()` read on, approvals wait and tools keep running; a result that could not be sent waits
for the socket that carries on. A reconnected socket's `resumed` reaches `events()`. When
`complete` is false the router may have restarted and lost the calls waiting for approval, so
`approvals` is emptied and the ones it still waits on are asked again after it; the reply in
flight is finished in `Conversation` when the receipt says the question is settled, or there is
none, rather than left streaming; and one `interrupted` is asked once more under a new request id,
if it was asked within `Reconnection.askAgainWithin`, and closing waits for that request before
stopping the session. Missed turns are not read back into `turns`.

The waits are StreamCore's, the ones Stream Chat and Video reconnect with: `DefaultRetryStrategy`
for the backoff, one for the session, whose failures are counted across reconnects and started
over (`resetConsecutiveFailures`) only after a socket that stayed open `Reconnection.steadyAfter`
(10 s, one healthcheck interval), as Chat starts over once a socket is connected. Started over on
every accepted upgrade, a router that takes the socket and closes it at once would be asked again
with no wait, for good. Its count lives in a class every copy shares, so reset it rather than
trust a copy to start from none.
`Recovery` (`Reconnection.swift`) watches `InternetConnection` and `IOSBackgroundTaskScheduler`
for as long as a session is followed, as StreamCore's `DefaultConnectionRecoveryHandler` does
for Stream Chat: the network going lets the socket go at once; no attempt is made while the
network is gone or the app is in the background, and the first after either comes back is at once.
Only a change to no network counts, to let the socket go or to hold an attempt back: a first
reading of none is not believed, as when a router on the device can still be reached, and a
monitor that never changes it would stop every reconnect.
Background state comes from the app's notifications, never `isAppActive`, which is false where
there is no `UIApplication` (an app extension, a test) and would stop every reconnect there. StreamCore's `WebSocketClient` is not
used: it counts a socket connected only after Stream's own health-check event, which the router
never sends, and then drops it unless another comes every 25 seconds; it retries a refused upgrade
forever; and it reopens with a fixed request, where a reconnect needs a new cursor and token. A Combine
closure handed one of them is built in a nonisolated function: one formed on the main actor is
isolated to it, and the monitor calls it on a queue of its own, which traps.

Backgrounding will break the socket; that is iOS, not a bug. Do not promise uninterrupted
background streaming, and do not hold a chat socket open with repeated background tasks. A text
session's socket is kept for one background task, as Stream Chat keeps its own
(`staysConnectedInBackground`), so a reply in flight or a tool running can finish, and let go when
its time runs out, or at once when iOS gives none; it is resumed when the app comes back. One that
opens while the app is in the background with no time left, as when the app went while it was
opening, is let go at once, so `Recovery` is made before the first socket opens. Letting go when
the time runs out is best effort: StreamCore ends the task before it calls the expiration handler,
so iOS may suspend the app first, and the socket is let go when the app comes back. A session on a call, opened on one or moved onto one (`startVoice()`), keeps it: the call
keeps the app running and its tools are still called, as Video exempts a call in progress. The
background task is ended on every way out (foreground, `close()`, `detach()`, the socket stopping,
the session released): one left running past its time gets the app killed.

## Stream Chat

A text session's conversation is a Stream Chat channel (`session.conversationID`, `type:id`;
the router's channels are `agent`). Core reads it with a client of its own, not
`stream-chat-swift`: the views need the channel's messages and their changes, nothing of Chat's
local database, offline queue, sending, reads or reactions. It is read only: a question goes
through `responses.create`, and the router writes both sides. `chat()` is internal; only
`MessageFeed` reads it.

- `ChatConnection` (`@MainActor`) is the user's one connection, built by `Backend.shared("chat")`
  as Video's client is, so every session shares it and signing out or another user disconnects
  it. It opens `wss://chat.stream-io-api.com/api/v2/connect?api_key=…&stream-auth-type=jwt` and
  sends the token in the first frame (`WSAuthMessageRequest`, products `chat`, the user's id,
  name and image), never in the address. Stream answers `connection.ok` with the connection id,
  or `connection.error` and a close.
- `ChatSocket` (an `actor`) is one socket: one read loop, the handshake, and health. Stream
  drops a client it has not heard from in 35 s and answers each frame with `health.check`, but
  answers a WebSocket ping with no pong, so every 25 s the socket sends
  `[{"type":"health.check","client_id":ID}]` and lets go of one with no answer 10 s later, as
  `SessionSocket.drop` does. Health checks never reach the channel.
- Reconnects follow `AgentSession`'s: `Reconnection`, `Recovery` (the network and the app's
  background), `DefaultRetryStrategy`, started over after `steadyAfter`. The token is read from
  the backend (`streamCredentials`) for every attempt and request, never kept: one `setUser`
  handed over since is what goes, and a token Stream refused with a 401 is let go
  (`identity.expire`), so it is never sent again. Stream's code 40 (an expired token) over the
  socket or a query is tried once more with the next token; any other refusal (41–43 a bad
  token, 2 a bad key, any other 4xx but 429) fails the connection rather than asking again,
  and every channel following it hears why (`Signal.failed`) until a channel next asks for it.
  Each `await` of an attempt can end it (`disconnect()`), so it is checked after the token and
  after the socket opens, and a socket opened for an attempt that is over is closed.
  `ChatSocket.close()` counts as a new opening, so an `open` still waiting throws.
- `ChatChannel` (`@MainActor`) watches one channel:
  `POST /api/v2/chat/channels/{type}/{id}/query` with `watch`, the newest 25 and the socket's
  `connection_id`. It subscribes before it asks, and reads the connection's events in one
  sequential pump after the answer is applied, so an event that came meanwhile is not undone
  by an older snapshot. A watch is its socket's: each time the socket opens again the channel
  is watched again and its newest page read again. One Stream fails is asked again after a
  wait that runs beside the pump, not in it (`ChatConnection.remind`), so events still apply
  and a socket that opens meanwhile is watched at once; one Stream refuses (a 4xx) is the
  channel's `failure`. The pump holds the channel only while it handles a signal, so a
  channel nobody holds goes even while Stream fails it. The connection counts the channels
  following each channel, and the last to go sends `stop-watching` with the socket's
  `connection_id`, once and at best; a watch of the same channel waits for a stop on its way,
  since Stream taking the stop after the watch would leave it unwatched. An older page is the
  same query with `id_lt` and no watch.
- `MessageFeed.failure` is the channel's, and `AgentSessionState` shows it as
  `connection = .failed`; `retry()` makes the feed again, which opens a failed connection again.
- What the frames and answers mean is `ChannelState`, a value tested without a network:
  `message.new` (a thread reply that is not `show_in_channel` is left out), `message.updated`
  (also the reply's `reasoning` window, into `LiveReasoning`), `message.deleted` (a
  `hard_delete` removes it, otherwise it is kept marked deleted and `MessageFeed` leaves it out:
  the router hard-deletes its placeholders), `channel.truncated`. A message older than the one
  held (`ChannelMessage.changedAt`: `updated_at`, or `deleted_at` once deleted, since a delete
  does not move `updated_at`) does not replace it. A message Stream marks
  `shadowed` (its author is shadow banned) is left out as one deleted is, as Stream Chat's own
  client hides it. A page read again keeps what
  was loaded before its first message and replaces the rest; a full page with no message held
  starts over.
- Stream's v2 API nests a message's custom data under `custom`, and each attachment's too;
  `ChannelMessage` flattens an attachment as Stream Chat's own client does (its fields with
  `custom` merged in, its own fields winning), which is what the router's steps and
  `AgentMessage`'s images and files read. Timestamps are integer nanoseconds, which a `Double`
  holds to within a few hundred, so they are compared strictly. Any member of a channel writes its messages' fields, so a number read from one
  never traps (`Int64(exactly:)`, not `Int64(_:)`).
- Errors are Stream's body (`code` a number, `StatusCode`, `message`, `more_info`) as an
  `HTTPFailure`, `code` its number as a string.

## Frames

Distinct types per direction: `AgentEvent` in, `Command` out. Never one bidirectional type
with invalid combinations.

Decoding is forward compatible by keeping the whole frame as `RawJSON` and exposing `type`
plus a `kind`, a `RawRepresentable` struct with a constant for every frame the router's
`frameOf` writes (`WireTests` reads `sessionws.go` and fails on one it does not name). An event
added to the router after this SDK shipped still reaches the caller whole, its `kind` carrying
its name. A frame that cannot be decoded at all is skipped rather
than closing the socket, which is what the router does with a command it cannot read.

Never `[String: Any]`: not `Codable`, not `Sendable`, and it loses the type guarantees.

Tool-call `arguments` stay an opaque JSON string, because that is the wire contract. Decoding
them is a convenience on top (`argumentValues`), not a requirement.

Quote frames **verbatim from `frameOf`** in
[`sessionws.go`](../../../acceleration/internal/api/sessionws.go) in tests, so a rename on the
Go side fails here rather than in somebody's app.

## The generated client

Committed, generated by `sdks/swift/generate.py`, never hand-edited. Committed rather than a
build-tool plugin because an SDK's generated source should be reviewable and diffable, needs no
generator on a consumer's machine, and needs no plugin trusted in Xcode.

The generator is Stream's own, the one Stream Chat and Stream Video use: `tools/openapi` in the
`chat` repository, checked out beside this one and run with `go run`. Its `DefaultAPI` and
models run on StreamCore (`Request`, `DefaultAPITransport`, `DefaultAPIClientMiddleware`,
`APIHelper`, `RawJSON`), so `Backend.swift` supplies a transport and two middlewares rather
than a client of its own. It is run with Stream Chat's options: internal, immutable models,
enums as `RawRepresentable` classes that keep a value the router added, shared coding keys.
`generate.py` hands it a copy of the spec in terms it reads: an integer enum is a plain
integer, a reference to a string-or-object union (`Equals`) is its string shorthand, since the
generator would drop the field, a required field that may be null is not required, since the
generator ignores `nullable` and the null would fail to decode, and a model whose name a
hand-written type has is renamed (`RENAMED`: `Session` is `SessionPayload`). A collision `RENAMED` misses fails the build.
`DefaultEndpoints.swift` is discarded: it is Stream Chat's request path, written against its
internals.
Each run writes `sdks/swift/core/generated.json`: the sha256 of the spec copy it handed the
generator, the options and the generator's `chat` commit. `--check` fails ("Swift client is
stale") when the spec's client part (without `info` and `servers`) no longer hashes to it, or when
the files under `Generated/` are not the ones the last run wrote, so commit that file with the
client.

**A spec change to the client part needs a regeneration by someone with access to the private
`GetStream/chat` repository**, because the generator is in it and CI does not check it out: an
outside contributor's PR cannot pass the `swift` job. Check out `chat` beside this repository
at the commit in `generated.json`'s `generator` (`git -C ../chat checkout <sha>`), run
`uv run sdks/swift/generate.py`, and commit the result. Move to another `chat` commit only on
purpose: `chat`'s master changes generated enum files for every author. The rules of the check
are tested in `sdks/swift/test_generate.py`; CI runs it before `--check`.

**Generated code is `internal`.** Every type crossing the public API is hand-written in
`Models.swift`. Leaking one generated type couples the SDK's semantic version to the schema and
to the generator. Never return a generated model or `DefaultAPI`.

Rewrap deliberately:

- **Enums** the router sends become a `RawRepresentable` struct with static constants, as
  `ToolCallState.Status` is: a value the router added keeps its `rawValue` and equals none of the
  known ones, and a constant added later breaks no app's `switch`. Never a closed enum, an
  `.unknown` that drops the value, a fallback to a known case, or `fatalError`.
- **Dates** go through `RouterDates`, which `JSONDecoder.default`, the decoder `DefaultAPI` is
  built with, reads every timestamp with. It exists because Go writes as many fractional digits
  as a value needs and none when it needs none. Before iOS 26, a format style that includes
  fractional seconds refuses a timestamp without them, so `RouterDates` reads twice. Test
  fractional seconds, no fractional seconds, offsets and malformed input, on the oldest
  simulator runtime there is as well as the newest: Foundation parses differently across them.
- **Open-ended objects** are StreamCore's `RawJSON`, which the generator already emits.

`generate.py` carries an explicit allowlist of operation ids and **fails if any of them is
marked `x-server-side-only`**. That is how the server-side/client-side split is enforced at the
SDK boundary: marking an operation server-side only in the spec is the whole of removing it
from iOS. Adding an endpoint to the Swift SDK means adding it to `OPERATIONS` and rerunning.

The filter is an API-surface tool, not a security boundary — the router still enforces it based on
the JWT `kind` claim (`authenticated`, `guest`, or `anonymous`).

## Errors

One `AgentsError`, deliberately: it has seven cohesive cases over one service, not a dumping
ground. If it starts collecting unrelated cases, split it per domain (REST, socket, session)
rather than letting it grow. Every `failure` the SDK publishes is one: `AgentSession.failure`,
`VoiceSession.failure` (Stream Video's own errors as `.transport`, with them inside) and
`Conversation.failure`, the router's `error` frame as `.reported(code:context:message:)`.
`AgentsError(reporting:)` is how an error becomes one, and a cancellation becomes none. It is not
built on StreamCore's `ClientError`, whose `APIError` is Stream Chat and Video's error body, not
the router's (`type`, `code` as strings, `doc_url`), and whose subclasses cannot be switched
over exhaustively.

`CancellationError` is never wrapped and never mapped. A view that goes away mid-request is not
a failure. It must never be confused with a timeout, a lost connection, an HTTP 408, a normal
socket close, or a session ending.

Distinguish, and keep distinguishing: transport failure before any response; an HTTP status;
a decoded error body; a socket close code. Never classify by parsing `localizedDescription`.
The one exception is a voice session's `failure`: what Stream Video, the microphone or the
camera failed with is `.transport` too, with their error inside to tell it apart.

`http` carries an `HTTPFailure`: the status, the envelope's `type`, `code`, `message` and
`docURL`, and `requestID` from `X-Request-Id`, which is what a user quotes for a 500. `type` and
`code` are strings, so a value the router adds later still reads, and a body that is not the
envelope keeps its trimmed text as `message` with the rest empty. `FailureMiddleware` throws every
non-2xx, documented or not, before the generated client decodes it, which is why `generate.py`
hands the generator the spec with only each operation's 2xx responses. It also hands a 204 on as
`{}`, since `DefaultAPI` decodes `EmptyResponse` from every success. `Backend.call` reports a
`DecodingError` as `unreadable` and anything else the transport threw as `transport`.
A refused socket upgrade is an `http` too, with only the status and request id: URLSession never
hands over its body.

## Public API

`StreamAgents(apiKey:)`, defaulting to Stream's hosted router, then `setUser` with a token
provider: the shape [sdk](../sdk/SKILL.md) gives every client SDK. `ID` and `URL` are
capitalised as Swift does. The initialiser does no I/O. `StreamAgents(url:customerID:)` is
only for a router running locally with nothing in front of it; an `apiKey:` beside it is
Stream's alone, for chat and video, and the router is still reached by customer id.

```swift
let agents = StreamAgents(apiKey: "your_api_key")
agents.setUser(User(id: "jlahey")) { completion in   // StreamCore's UserTokenProvider
    Task {
        do { completion(.success(UserToken(rawValue: try await yourBackend.agentToken()))) }
        catch { completion(.failure(error)) }
    }
}
let session = try await agents.agent("myagent").sessions.create()
let turn = try await session.responses.create("Where is order 1042?")
```

`sessions.create` returns once the session's socket is open, so the tools in its options are
answered from the first turn, as in JS. `watch = false` opens it with no socket. `agents.chat`
and `agents.voice` open as it does, the one held in writing and the other a `VoiceSession`, the
same as `VoiceSession.start`, which takes `SessionOptions` too. `VoiceSession(session)` joins
the call of a session already on one (`startVoice()`) with no second socket, and throws
`.configuration` for one held in writing, as JavaScript's `VoiceSession.of` does. `sessions.attach(_:)` returns
once the socket is open too, and throws if it cannot; `sessions.attach(_:start: false)` returns
before, since watching an ended conversation waits seconds while the router carries it on, and
a screen shows the conversation's channel meanwhile (`swift_assistant`'s `AgentChat`).

and the advanced form is a request value, not thirty initialiser parameters:

```swift
var options = SessionOptions(agent: "myagent")
options.title = "Order 1042"
let session = try await agents.sessions.create(options)
```

The key is public and goes in the query, where Stream's proxy and the router both read it;
the token goes in `Authorization` and never in a URL.

`nil` means "omit the field and let the config or the router decide", never "send a copy of the
server's default". A schema default copied into the client is how a caller silently loses the
model their config named.

`@discardableResult` goes on a call made for what it does that also hands back the result:
an update or a change of state (`update`, `pin`, `unpin`, `startVoice`, `stopVoice`, `pause`,
`resume`) and asking (`responses.create`). Never on one made for what it returns: a read, a
list, opening, attaching or forking a session, minting a guest.

Async/await only. No completion handlers, no `.shared` singleton, no configuration read from
`Info.plist` or the environment.

**A token provider, not a token,** for anything with credentials. `Backend` takes StreamCore's
`UserTokenProvider` in `setUser`, asks it through `Backend.ask` (on the main queue, as Stream's
SDKs do; the first answer heard, a second ignored rather than resuming a continuation twice, and a
completion released uncalled failing the fetch rather than hanging it) and threads the result
through requests, the socket handshake and a single 401 retry, single-flighted. The retry goes
only to the user the refused request was sent for (`expireToken(_:sentFor:)`, the user id read
before the token): a body written for one user is never sent again as the next. Inside, a token
is the async `FetchToken`, which the string form of `setUser` and guest renewal hand over
directly. There is no public `TokenProvider` of our own: one beside Stream Chat's is ambiguous
wherever an app importing both names it, and StreamCore's is what Stream Video takes too.
It is the one completion handler in the public API, so that an app writes its provider once.

**Stream is set up once.** The key, the user and the token from `setUser` are the one identity
for the router, Stream Chat and Stream Video. `VoiceSession.join()` and `session.chat()` take
no credentials: `Backend.shared` builds one client per kind, key and user, single-flighted and
shared by every session, and hands Stream a provider that asks `streamCredentials(refresh:
true)`, so an hour-long call outlives its token and two clients refreshing at once fetch one.
The chat's is a `ChatConnection` of core's own (see [Stream Chat](#stream-chat)), never one an
app hands over. `agents.use(_:)` hands over the app's own `StreamVideo`, which is used first,
kept across `setUser` and never disconnected here; one connected as another user, or still
connected once no user is set (after signing out it can only be the last user's), is a
`.configuration` error (`Backend.check(_:connectedAs:opening:)`). `agents.disconnect()` closes only what was built, and closing a session
closes nothing. Signing out (`clearUser`, `forgetGuest`) and `setUser` with another user
disconnect what was built for the last user, since it would go on receiving what was theirs, and
a client built next waits for that, so two of a kind are never connected at once; the same user
with a new token keeps them. They also detach every `AgentSession` opened as the last user
(`Identity.opened`, held weakly), leaving it running on the router: its socket was opened with
their token and would go on carrying their conversation and running their tools here. A client
is built only when a session first asks for one.

**Guests.** `agents.guestUser(_:store:)` mints a guest (`createGuestUser`), or hands back the
one a `GuestStore` remembers; one whose token has expired is asked for again with its id and
the `refresh_secret` the store keeps beside it, which the router answers with the same guest, a
fresh token and the next secret. A secret works once, so whatever comes back replaces what was
stored; one lost or spent gets a new guest. The secret stays in the store, never on `Guest`.
`setUser(_ guest:)` acts as them, and `forgetGuest(store:)` clears the store and the user.
A guest from a store is renewed through it once the router refuses their token (a day after it
was minted): `Backend.guests` remembers each guest's store, a renewal goes anonymously, since the
expired token proves nothing and the secret does, and one secret is spent on one renewal, which
two at once share. A renewal answered with another guest is an error, never acted on. A
renewal that `forgetGuest` or a fresh guest overtook writes nothing back and throws: `Guests`
counts a generation, up before and after `forgetGuest` clears the store (taken back if the clear
fails) and when somebody new is minted, and a renewal checks it against the count it began at
(or the guest was set at, for one behind a refused request) in the same lock as its write.
`forgetGuest` also forgets the guests handed out, so one set again keeps their token. The count
is one per backend, not per store: a store need not be an object. `GuestStore` is three methods so an app
keeps the guest wherever it keeps things, the keychain included; `FileGuestStore(url:)` is the
one provided, and a store holding something unreadable means a new guest, not an error.
`GuestOptions(fresh: true)` is a "not me" button. Claiming a guest's history for an account is
server-side only and not here.

## Views

Core has none. `StreamAgentsUI` (`sdks/swift/ui`) is Stream Chat's AI components ported onto
this SDK's own types, without the glue that let them show any backend: no transport, no message
protocol, no mapping. Its views take `AgentSessionState` and core's `AIMessage`, `MessagePart`
and `ToolCall` directly, and `AIConversationView(state:)` with `AIComposerView(state:)` is what
an app writes. The view factories (`AIConversationViewFactory`, `AIComposerViewFactory`) are the
one kind of protocol it keeps, so an app puts views of its own in their slots. Reading the
channel lives in core's `MessageFeed`, over core's own `ChatChannel`, and is tested there.
`swift_assistant` uses it; `swift_demo`'s voice screen uses `StreamAgentsVoice`'s views and
`StreamAgentsUI`'s approval card. What the router writes is what it renders:

- A text session's reply is a message marked `ai_generated`, with `generating` true until done:
  `StreamingMessageView(content:isGenerating:)`.
- Its steps are `ai_reasoning` and `ai_tool_call` attachments, in order, which core reads into
  the message's parts (`ReplySteps`) for `AIMessagePartsView`.
- A reasoning step stores only its opening. The whole of it comes a window at a time on the
  live updates' `reasoning` field; `ChannelState` reassembles it with `LiveReasoning`, fed from
  every `message.updated` the socket brings (a page read again can fold updates together), so
  the reasoning part holds all of it for `StreamingReasoningView`. Look a step up by its reply and its
  id: every reply numbers its steps from `r1`.
- A call that asks first is `awaiting_approval` with an `approval`: `AIToolApprovalView(call:state:)`,
  answered by `state.decideTool`, which is `session.decide` with a `ShownToolCall` read from the
  reply that shows the call waiting, with the reply's
  author as `writtenBy` and the step's `targetUserID`: a call on a message the agent did not
  write, or one waiting for somebody else, is refused, since anybody in the channel can post a
  step. The person a step waits for is the user `Backend.setUser` named; never compare it with
  `Session.userID`, which is the user the agent joins the call as (`vision-agent` when a device
  opens a session and the config names none). The state shows a call's question, and its sign-in, only on such a reply: elsewhere the
  call has no `approval` or `authorization`, whatever its step says. On a call there is no
  channel; show `state.voice.pendingApproval` with `AIToolApprovalCard`.
- A connector call that waits for the person to sign in is `awaiting_authorization` with an
  `authorization`, which `AIToolAuthorizationView(call:state:)` shows. Connect is the `signIn`
  the state was made with, such as `AIWebAuthentication.signIn(callbackURLScheme:)` with the scheme
  of the session's `SessionOptions.returnURL` (the app's own, in reverse domain form), and Not
  now is `session.declineLogin` (`state.declineToolAuthorization`). The sheet opens `authorization.launchURL`, the page with the handoff
  token in its fragment, in a web authentication sheet. `connectTool` opens only the page the
  agent's own reply shows the person (`MessageFeed.signIn`), and both refuse a call no such
  reply shows waiting for them to sign in. The router updates the step once the
  provider has answered, and the call runs in the same reply. A session made without a
  `returnURL` sends the sign-in back to the dashboard, and the sheet never comes back.
- A reply's interactive UI (`ai_ui`) reaches the session's socket first, as `ui_delta` and
  `ui_completed`, which `Conversation` folds onto the turn as `Turn.ui` (`TurnUI`), merging an
  `openui` patch onto the router's base: the latest card before the turn that is complete and was
  not interrupted, in any format (one that is not OpenUI leaves the turn no UI), as Kotlin and Dart
  merge it. While OpenUI streams, `TurnUI.content` holds only
  its finished statements, so a card grows a part at a time. `MessageFeed` lays it on the reply
  with `LiveUI` while Chat is writing it and its own `ai_ui` isn't complete, by the rules in the
  `generative-ui` skill, so the message's `MessagePart.UI` grows as it streams, and
  `AIConversationView(state:ui:)` draws it with an `AIUIHost`. On a call there is no channel;
  show the newest `Turn.ui` with an `AIUIHost` of its own.
- What the agent is doing before the answer starts is `state.status` (`ThinkingStatus`), from
  the session's own state (`SessionChat.status`), not the channel's `ai_indicator` events:
  `AITypingIndicatorView`.
- `AIComposerView(state:)`'s stop button is `state.interrupt()`, `session.interrupt()`, which
  cancels the reply in flight. The router does not listen for `ai_indicator.stop`.
- An incognito session has no channel, and `chat()` throws. `Conversation` folds the socket's
  `reasoning_delta` and each call's `tool_call.*` state (a `ToolCallState`, the one type a call's
  progress is kept in) into `Turn.steps`, whose calls alone are `Turn.toolCalls`, leaving the `tool_started`, `tool_updated` and
  `tool_ran` the router sends beside them alone so no call shows twice, and
  `TurnMessage` is the conversation in the channel's shape: one reply
  per question, its steps the `ReplyStep`s a kept reply's attachments are read into (built
  directly, not written as JSON to be read back), rounds
  numbered across the reply, the whole thinking in `reasoning`, and a call in `approvals` as
  `awaiting_approval` for `Session.userID`. `AgentMessage` wraps either source, and
  `MessageFeed` follows whichever the session has. Build from the value the `$conversation` sink hands over:
  `@Published` sends it before the session holds it.

A spoken session has no channel. The apps show the agent as `AIVoiceGlowView` (voice's), whose
state (`VoiceState.phase`, a `CallConnectionState`) comes from the call and the session together: connecting until
`VoiceSession.call` is joined, speaking while a remote participant `isSpeaking`, and otherwise
`session.state` (listening, thinking while responding or working, idle). Speaking is the call's
to say because a reply is written before it is spoken, and `responded` arrives before the agent
stops talking. An app that wants the words too renders `session.turns` with
`StreamingMessageView`.

What `Conversation` says of the agent follows JavaScript's state fold (#2824), in Swift's own
observable object rather than a store. A `responded` with `pending_work` leaves
its reply open (`Turn.isDone` false) and `state` `responding`, so an indicator stays on while
its tools run or a call waits for the person. The reply ends when the turn that carries it on
begins, or once every one of its calls was stopped (cancelled without `rejected_at`; a declined
call is answered by the model). It also ends when the model fails writing it (an `error` in
`llm`), since nothing more of it comes. `left` still ends the conversation: the router sends
only the `left` of the agent the session is on, never that of one a switch of voice moved off
(`session.go`, `consume`). A `joined` with `on_call` false ends every owed reply with no call
running or waiting: on a call each `responded` is owed while it is spoken, and nothing carries it
on once the call ends. Whether the agent is on the call is `isOnCall`. It starts from
the session's `callID` and then follows `joined`'s `on_call`, sent each time voice starts or
stops on any device, which an answer to a request sent before that `joined` does not undo.
`session.callID` is only what this device last heard, and the socket's own decisions (a
call's reconnects, staying open in the background) still read it.

## Tests

Swift Testing, not XCTest. Never mock; assert on state and outputs, never on a call happening.

Three layers, in order of how much they cost to run:

1. **The state machine.** `Conversation` is a value type, so what a stream of real router
   frames means for a transcript is tested in milliseconds with no network. Most new behaviour
   belongs here.
2. **Live tests.** `LiveTests` is gated on `VISION_AGENTS_URL`, which is the Swift answer to
   `@pytest.mark.integration`. It creates a real session, asks the model something and waits
   for a real tool call. Mark the suite `@MainActor`, because `AgentSession` is.
   `PostureTests` fails offline if the generated client holds an operation the spec does not
   mark `x-client-accessible`, and with `INTEGRATION_ROUTER_KEY` and `_SECRET` checks a
   device token's 403s against a router in `api_key` mode (see the JS README for that router).
3. **Builds.** `VoiceSession` is a wrapper over Stream Video, and the demos are views; build
   them for the simulator. What it shares with the chat is in `Backend` and tested there
   (`StreamCredentialsTests`). The chat is core's own, so it is tested like the session: what
   its frames mean on `ChannelState`, and the socket and queries against `ChatServer`, a fake
   Stream Chat on `127.0.0.1` (`ChatTests.swift`), with frames captured from Stream's API
   (`ChatFixtures.swift`).

One test target, `StreamAgentsTests`, covers both products: the voice tests stand on the fake
router and fixtures the core tests define, and `@testable import StreamAgentsVoice` beside
`StreamAgentsCore`. Build the `StreamAgentsCore` scheme alone to check that core still compiles
without Stream Video, and the `StreamAgentsUI` and `StreamAgentsVoice` schemes alone to check
that neither needs the other; the shared test target would hide a stray import.

The package is iOS only, so the tests run on a simulator, from the root of the repository. With
two products, Xcode's scheme for the whole package is `stream-agents-Package`:
`xcodebuild test -scheme stream-agents-Package -destination 'platform=iOS Simulator,name=iPhone
18 Pro'`, with `TEST_RUNNER_VISION_AGENTS_URL` for the live tests and
`TEST_RUNNER_INTEGRATION_ROUTER_KEY` and `_SECRET` for the keyed posture checks.

CI is [`client-sdks.yml`](../../../.github/workflows/client-sdks.yml), on the `xcode-27` runner,
on any change under `sdks/swift`, the demo's app or the spec. It runs `generate.py --check`
(the generator is in the `chat` repository, which CI does not check out, so it cannot
regenerate, and compares the spec against `generated.json` instead), runs the core tests on
the first iPhone simulator the runner has, and builds `swift_demo`. Regenerate locally after a spec change.

Wait on a condition with a deadline, never `Task.sleep` for a fixed guess:

```swift
try await until(20) { session.state == .idle && session.turns.count >= 2 }
```

If a loopback server is ever needed for close codes, malformed bodies or reconnect timing,
write a real one on `127.0.0.1:0` rather than a `URLProtocol` subclass — `URLProtocol` cannot
test a genuine WebSocket upgrade. Do not spend tests re-testing the generated client's
forwarding; it is machine-produced.

## Audio and permissions, for `VoiceSession`

- **One owner of `AVAudioSession`.** A WebRTC SDK and the app both setting category, mode or
  active state gives dropped Bluetooth, wrong routing and activation failures. Use Stream's
  supported hooks; do not set audio policy at initialisation, and do not "save the category at
  startup and restore it later" — something else may have legitimately changed it in between.
- Remote audio plays through the audio session once joined. There is no view to add for it;
  `enableSpeakerPhone()` is what makes it hands-free instead of the earpiece.
- `NSMicrophoneUsageDescription` is the **host app's**, and a package cannot supply it. Missing
  it terminates the app — not a recoverable permission denial. Check authorisation before
  joining, and distinguish not-determined, denied, restricted and granted.
- The simulator does not test echo cancellation, Bluetooth routing, receiver versus speaker,
  interruption by a call, or route changes. Release RTC changes only after device testing.

## Logging

Transcripts, prompts, tool arguments and tokens are the most sensitive data here. Do not log
frames or bodies by default. Never put a token in a query string.

## Reviewing a change

Reject it if it:

- mutates conversation state off the main actor, or hops per frame;
- exposes a generated type publicly, or a Stream type outside `use(_: StreamVideo)` and
  `VoiceSession.call` (StreamCore's `User`, `RawJSON`, `UserToken` and `UserTokenProvider` aside);
- makes core depend on `stream-chat-swift` again, or teaches its chat client what the views do
  not read (sending, reactions, reads, offline storage);
- runs a tool that has an `approval` before `decide` allows it;
- builds a second Stream client for a user who already has one, or disconnects one the app
  handed over;
- uses `[String: Any]`, or `@unchecked Sendable` to quiet a warning;
- starts more than one receive per connection, or replays `respond`/`tool_result`;
- treats an unknown frame as fatal, or discards its payload;
- wraps `CancellationError`, or reports an HTTP status as a transport failure;
- hand-edits generated code, or adds a client method for an `x-server-side-only` operation;
- adds a view to core, or a second package beside it;
- imports `StreamVideo` or `StreamWebRTC` into `StreamAgentsCore` or `StreamAgentsUI` rather
  than `StreamAgentsVoice`, or makes voice and the UI depend on each other;
- asserts that a method was called.
