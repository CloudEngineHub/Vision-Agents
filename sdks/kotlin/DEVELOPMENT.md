# Working on the Kotlin SDK

How the package is built, tested and released, and what it depends on. Using it is in the [README](README.md).

## What is deliberately not here

The router is server-side only by default: a handful of operations are marked
`x-client-accessible` in the spec and everything else answers a device 403. This SDK uses twenty-four
of them plus the event socket, and `generate.py` fails if the list names anything the spec does
not open.

| Not here | Ask your backend for |
| --- | --- |
| Writing a config, syncing a folder, dispatching agents | The agent's name, which is all the app needs |
| A token for the user | The token `setUser` is given, which the router, Chat and Video all take |
| Moving a guest's history onto the account they signed up with | Nothing: the backend that authenticated them does it |
| Changing a session's models or voice | Your backend, which has the Go or Node SDK's `update` |
| Interrupting over HTTP | Nothing: `interrupt()` goes over the socket |
| Making a scheduled task, changing its instructions, or running one by hand | Your backend, acting for the user |

Every HTTP request sends `Authorization: Bearer <jwt>` (with `?api_key=` in `api_key` mode), and
every session socket handshake also offers `Sec-WebSocket-Protocol: stream-agents.v1,
stream-auth.<jwt>`. The token is the user's own JWT, or—against a local router running
`ROUTER_AUTH_MODE=noauth` with `DEVELOPMENT=true`—an unsigned token (`{"typ":"JWT"}`, `alg` unset,
empty signature) naming `app_id`, optional `organization_id`, and the user (`kind` `authenticated`
with `user_id`, or `anonymous` with no user). Credentials never go in the socket's query string.

## Regenerating the models

The spec at [`acceleration/api/openapi.yaml`](../../acceleration/api/openapi.yaml) is the source
of truth. The generated models are committed and `internal`; every public type is hand-written
in `core`, so a field the spec adds is invisible until it is wrapped.

```bash
uv run sdks/kotlin/generate.py --check   # does the list still agree with the spec?
uv run sdks/kotlin/generate.py           # regenerate, with openapi-generator in Docker
```

## Building and testing

Everything runs in Docker; nothing is installed on the host. The Gradle cache is a host
directory rather than a volume, so a second run starts warm.

```bash
cd <repo>

# unit tests against a real loopback router, no mocks, and the release builds
docker run --rm --platform linux/amd64 -u root -v "$PWD":/repo \
  -v ~/.cache/stream-agents-kotlin/gradle-android:/gradle-home -e GRADLE_USER_HOME=/gradle-home \
  -w /repo/sdks/kotlin cimg/android:2026.08.1 \
  ./gradlew :core:testDebugUnitTest :core:apiCheck :core:assembleRelease :ui:testDebugUnitTest :ui:assembleRelease :voice:testDebugUnitTest :voice:assembleRelease

# the same, plus the live tests against a running router
docker run --rm --platform linux/amd64 -u root -v "$PWD":/repo \
  -v ~/.cache/stream-agents-kotlin/gradle-android:/gradle-home -e GRADLE_USER_HOME=/gradle-home \
  -e VISION_AGENTS_URL=http://host.docker.internal:8091 -e VISION_AGENTS_CUSTOMER_ID=examples \
  -w /repo/sdks/kotlin cimg/android:2026.08.1 ./gradlew :core:testDebugUnitTest

# the same, plus a device token's 403s against a router in api_key mode
docker run --rm --platform linux/amd64 -u root -v "$PWD":/repo \
  -v ~/.cache/stream-agents-kotlin/gradle-android:/gradle-home -e GRADLE_USER_HOME=/gradle-home \
  -e INTEGRATION_ROUTER_URL=http://host.docker.internal:8099 \
  -e INTEGRATION_ROUTER_KEY=vak_live_… -e INTEGRATION_ROUTER_SECRET=vas_live_… \
  -w /repo/sdks/kotlin cimg/android:2026.08.1 ./gradlew :core:testDebugUnitTest
```

`StreamClientsTest` is what keeps a second Stream connection from being opened: sessions asking
at once share one client, the app's own is used and left connected, and `disconnect` closes only
what was built. `PostureTest` drives every operation the SDK has against the loopback router and
fails if any is one the spec does not mark `x-client-accessible`. `KeyedRouterPostureTest` runs
only with `INTEGRATION_ROUTER_KEY` set; the router it needs is set up as in the
[JavaScript README](../js/README.md#working-on-this-package).

The unit tests are plain JVM tests, run by the Android Gradle plugin with no emulator.
`cimg/android` publishes no arm64 image, hence `--platform linux/amd64`.

## Releasing

The SDK is not released from this repository. It lives in
[GetStream/stream-agents-android](https://github.com/GetStream/stream-agents-android), which
releases it.
