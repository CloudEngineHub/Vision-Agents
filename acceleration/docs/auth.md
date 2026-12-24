# Agents Router Authentication

Use this page to choose how callers prove who they are to the Agents router, and to set that mode up. It covers the four modes, the JWT every client sends, and how to put your own authenticating proxy in front of the router.

---

## Auth Types at a Glance

The router separates authentication by route group:

| Route Group | Paths / Listener | Authentication | Config |
|---|---|---|---|
| **Router API** | `/v1/agents/*`, `/v1/{modality}/*`, client & server WebSockets (`ROUTER_ADDR`, default `:8080`) | Pluggable backend: `api_key`, `proxy`, `noauth`, or `custom` | `ROUTER_AUTH_MODE` |
| **Management API** | `/v1/manage/*` (same `ROUTER_ADDR`) | HS256 JWT with required `kid`, `iat`, `exp`, and `scope` (`manage` or `activity:read`) | `ROUTER_AUTH_MANAGE_KEYS` |
| **Webhooks** | `/v1/chat/hooks/stream`, `/v1/phone/hooks/stream`, other telephony hooks, channels, MCP events | No Router/Manage JWT; verified per vendor signature, path capability token, or a hook token the proxy signs | Per-vendor keys / proxy |
| **OAuth Consent** | `/v1/agents/connectors/oauth/*`, `/.well-known/oauth-client-metadata` (same `ROUTER_ADDR`) | Unauthenticated browser flow protected by one-time attempt ID and `HttpOnly` state cookie | `ROUTER_ADDR` |
| **Peer (Node-to-Node)** | Peer traffic between router nodes, on `ROUTER_ADDR`, or on `ROUTER_NODE_LISTEN` when that is set | Internal cluster transport (no HTTP/JWT auth) | `ROUTER_NODE_LISTEN` |
| **Health & Observability** | `GET /health`, `GET /healthz`, `GET /metrics`, `GET /debug/pprof/*` | Unauthenticated | `ROUTER_ADDR`, `ROUTER_METRICS_ADDR`, `ROUTER_PPROF_ADDR` |

### Router API Auth Modes (`ROUTER_AUTH_MODE`)

| Mode | Intended Deployment | Credential Verification | Authoritative `organization_id` & `app_id` |
|---|---|---|---|
| `api_key` *(default)* | Self-hosted or direct-access router | Verifies HS256 JWT using the encrypted symmetric secret stored for `?api_key=` in Postgres (`api_keys`) | Global DB lookup by `?api_key=` |
| `proxy` | Hosted or custom gateway in front of router | Verifies HS256 JWT signed by the proxy with `ROUTER_AUTH_SIGNING_KEYS` | JWT claims (minted by proxy) |
| `noauth` | Local development only (`DEVELOPMENT=true` required) | None; parses unsigned JWT with `alg` unset | JWT claims (sent by SDK) |
| `custom` | Embedded or custom Go binary | Custom `auth.Authenticator` via `api.WithAuthenticator(...)` | Returned by custom authenticator |

### Caller Kinds and Route Access

Every Router API JWT declares a caller `kind`:

- `server` — trusted backend process (`ServerSide: true`). `user_id` is optional (set when acting on behalf of a user).
- `authenticated` — verified end user (`user_id` required).
- `guest` — temporary guest account (`user_id` required).
- `anonymous` — unauthenticated caller. The token may carry a `user_id`: a name nobody checks, which keeps one device's sessions apart from another's.

Routes without the `x-client-accessible: true` OpenAPI extension are **server-side only** and return `403 server_side_only` to any non-`server` caller. An end-user device must also have the permissions of the operation. Its kind decides which ones it has: a signed-in user has all of them, a guest or an anonymous user has fewer. A device without them gets `403 permission_denied`. `ROUTER_PERMISSIONS_MODE` (`shadow`, `enforce` or `off`) and `ROUTER_PERMISSIONS_ENFORCE_APPS` say when the router refuses: see `acceleration/README.md`. With `off` the router refuses nothing, also in the listed apps. The router reads both at start. Only `POST /v1/agents/guests` accepts unauthenticated requests (`AllowAnonymous`); if a request carries a token, the router validates it and never silently downgrades an invalid token to anonymous.

---

## Deployment Styles

### 1. Direct API Key (`ROUTER_AUTH_MODE=api_key`)

Clients sign HS256 JWTs with the app's API secret (`vas_...`) and pass the public key ID (`vak_...`) in `?api_key=`. Secrets are shown once at creation and stored encrypted at rest in `api_keys.secret_sealed`, using the router's key-encryption key (KEK).

```mermaid
sequenceDiagram
    participant C as Client / Server SDK
    participant R as Agents Router (api_key)
    participant DB as Global Postgres (api_keys)

    C->>R: HTTP: ?api_key=vak_... + Authorization: Bearer HS256-JWT<br/>WS: ?api_key=vak_... + Sec-WebSocket-Protocol: stream-agents.v1, stream-auth.JWT
    R->>DB: Look up key ID (check not revoked/expired)
    DB-->>R: organization_id, app_id, levels, secret_sealed
    R->>R: Unseal secret via KEK and verify HS256 + exp
    R->>R: Enforce app levels (NoAnonymous/NoGuest) and route access
    R-->>C: 200 OK / 101 Switching Protocols
```

### 2. Behind an Auth Proxy (`ROUTER_AUTH_MODE=proxy`)

An authenticating gateway (such as Stream's `stream-accelerate` or your own proxy) terminates external auth, resolves the tenant, and forwards a short-lived HS256 JWT signed with a shared key from `ROUTER_AUTH_SIGNING_KEYS`. In `proxy` mode, the router reads `Authorization: Bearer <jwt>` on **both** HTTP requests and WebSocket upgrades.

```mermaid
sequenceDiagram
    participant C as Client / Server SDK
    participant P as Auth Proxy (Public Edge)
    participant R as Agents Router (Private Network, proxy)

    C->>P: Client auth (cookie / IdP JWT / ?api_key= + SDK JWT)<br/>WS: Sec-WebSocket-Protocol: stream-agents.v1, stream-auth.CLIENT_JWT
    P->>P: Verify caller, strip untrusted headers, resolve org/app/kind/user
    P->>P: Mint short-lived HS256 JWT (kid from ROUTER_AUTH_SIGNING_KEYS)
    P->>R: HTTP or WS Upgrade: Authorization: Bearer PROXY_JWT<br/>(api_key signed in JWT claims, stream-auth.* stripped)
    R->>R: Verify HS256 + exp against ROUTER_AUTH_SIGNING_KEYS
    R-->>P: Response / WS stream
    P-->>C: Response / WS stream
```

### 3. Local Development (`ROUTER_AUTH_MODE=noauth`)

No secrets or database keys are required. The router refuses to boot in `noauth` mode unless `DEVELOPMENT=true` is also set. Callers send an unsigned JWT (`{"typ":"JWT"}`, `alg` omitted, empty signature segment).

```mermaid
flowchart LR
    SDK["Local SDK / curl<br/>Unsigned JWT (alg unset)<br/>{kind, app_id, organization_id, user_id}"] -->|"Bearer / Sec-WebSocket-Protocol"| Router["Local Router<br/>ROUTER_AUTH_MODE=noauth<br/>DEVELOPMENT=true"]
    Router -->|"Accepts claims as-is<br/>(rejects any non-empty alg)"| Handlers["Route Handlers"]
```

### 4. Custom Go Authenticator (`ROUTER_AUTH_MODE=custom`)

When embedding or extending the router in Go, supply your own `auth.Authenticator` with `api.WithAuthenticator(...)` to integrate an internal IdP, mTLS identity, or custom key store.

```mermaid
flowchart LR
    Caller["Caller"] --> Router["Agents Router<br/>ROUTER_AUTH_MODE=custom"]
    Router --> Auth["Custom auth.Authenticator<br/>via api.WithAuthenticator(...)"]
    Auth --> IdP["Internal IdP / Key Store / mTLS"]
    IdP --> Auth
    Auth -->|"auth.Principal"| Handlers["Route Handlers"]
```

### 5. Management API (`/v1/manage/*`)

Staff and control-plane automation call `/v1/manage/*` independently of `ROUTER_AUTH_MODE`. If `ROUTER_AUTH_MANAGE_KEYS` is empty, every management endpoint returns `400 not_configured`.

```mermaid
sequenceDiagram
    participant Op as Operator / Gateway / CI
    participant R as Agents Router (/v1/manage/*)

    Op->>R: Authorization: Bearer HS256-JWT<br/>Header: {alg: HS256, kid: k1}<br/>Claims: {scope: manage or activity:read, iat, exp, actor_id, actor_name}
    R->>R: Look up kid in ROUTER_AUTH_MANAGE_KEYS and verify HS256 + iat + exp
    R->>R: Check scope matches endpoint group
    R-->>Op: 200 OK (audit log records actor_id, actor_name, kid)
```

---

## Client Examples

### Go SDK

```go
package main

import (
	"context"

	"github.com/GetStream/stream-agents-go/client"
	"github.com/GetStream/stream-agents-go/stream"
)

func main() {
	ctx := context.Background()

	// 1. Server-side client (api_key or hosted proxy — reads STREAM_API_KEY / STREAM_API_SECRET)
	serverAPI, err := client.New(stream.Backend{
		URL:       "https://router.example.com",
		APIKey:    "vak_live_...",
		APISecret: "vas_live_...",
	})
	if err != nil {
		panic(err)
	}

	// 2. User-scoped client using a token minted by your backend
	userAPI, err := serverAPI.SetUser("user-42", mintedUserJWT)
	if err != nil {
		panic(err)
	}

	// 3. Local noauth router (ROUTER_AUTH_MODE=noauth, DEVELOPMENT=true)
	localAPI, err := client.New(stream.Backend{
		URL:            "http://localhost:8080",
		AppID:          "local-app",
		OrganizationID: "local-org",
	})
	if err != nil {
		panic(err)
	}

	_, _, _ = ctx, userAPI, localAPI
}
```

### JavaScript / TypeScript SDK (`@stream-io/stream-agents`)

```ts
import { Client } from "@stream-io/stream-agents";

// 1. Server-side (Node): mint a short-lived user token for a browser client
const serverClient = new Client({
  url: "https://router.example.com",
  apiKey: process.env.STREAM_API_KEY,
  apiSecret: process.env.STREAM_API_SECRET,
});

const userToken = await serverClient.createUserToken("user-42", {
  team: "finance",
  usageCategories: ["project:onboarding"],
  validitySeconds: 3600,
});

// 2. Browser client: never ships apiSecret; uses ?api_key= + user token on HTTP and WS
const browserClient = new Client({
  url: "https://router.example.com",
  apiKey: "vak_live_...",
});
await browserClient.setUser({ id: "user-42", name: "Ada" }, userToken);

// 3. Local noauth development (ROUTER_AUTH_MODE=noauth, DEVELOPMENT=true)
const localClient = new Client({
  url: "http://localhost:8080",
  appId: "local-app",
  organizationId: "local-org",
});
```

### Python SDK (`vision-agents-plugins-stream`)

```python
from vision_agents.plugins import stream

# 1. Server-side client (api_key or hosted proxy)
server = stream.Client(
    url="https://router.example.com",
    api_key="vak_live_...",
    api_secret="vas_live_...",
)
user_token = server.create_user_token("user-42", team="finance")

# 2. User-scoped client using a minted token
user_client = stream.Client(
    url="https://router.example.com",
    api_key="vak_live_...",
    user_id="user-42",
    token=user_token,
)

# 3. Local noauth router (ROUTER_AUTH_MODE=noauth, DEVELOPMENT=true)
local = stream.Client(
    backend=stream.Backend(
        url="http://localhost:8080",
        app_id="local-app",
        organization_id="local-org",
    )
)
```

### Raw HTTP and WebSocket

```bash
# HTTP request in api_key mode (or through a proxy accepting SDK credentials)
curl -sS "https://router.example.com/v1/agents/configs?api_key=${STREAM_API_KEY}" \
  -H "Authorization: Bearer ${JWT}" \
  -H "X-Stream-Client: my-service-v1.0.0"

# WebSocket upgrade in api_key mode (browsers send the token in Sec-WebSocket-Protocol)
websocat "wss://router.example.com/v1/agents/socket?api_key=${STREAM_API_KEY}" \
  --protocol "stream-agents.v1, stream-auth.${JWT}"

# Local noauth request (unsigned JWT: header {"typ":"JWT"}, alg unset, trailing dot)
HDR=$(printf '{"typ":"JWT"}' | base64 | tr '+/' '-_' | tr -d '=')
PAY=$(printf '{"kind":"server","app_id":"local-app","organization_id":"local-org"}' | base64 | tr '+/' '-_' | tr -d '=')
curl -sS "http://localhost:8080/v1/agents/configs" \
  -H "Authorization: Bearer ${HDR}.${PAY}."
```

---

## Wire Format

### 1. HTTP Transport

1. For `api_key` mode, the client sends the public key ID in the `api_key` query parameter (`?api_key=<key_id>`).
2. For `proxy` mode, the router reads `api_key` only from the signed JWT `api_key` claim (the unsigned `?api_key=` query parameter is ignored).
3. For `noauth` mode, the `api_key` query parameter is optional. When absent, the router records `noauth`.
4. The client sends the JWT in the `Authorization` header with the `Bearer` scheme:
   ```http
   Authorization: Bearer <jwt>
   ```
5. The client may send `X-Stream-Client: <client-id>` (for example, `stream-agents-go-v0.5.1`, `cli`, or `dashboard`) to identify the SDK or tool in audit logs.
6. Do not send legacy headers (`Stream-Auth-Type`, `X-Stream-User-Id`, `X-Customer-Id`, `X-Stream-Server-Token`, `X-Stream-Server-Token-Key` or `X-Stream-User-Email`). The router ignores them (and strips them before forwarding calls to third-party providers). The webhook routes are the one exception: they still read `X-Api-Key` to pick the secret that checks the signature of a Stream webhook. For OAuth authorization start (`POST /v1/agents/connections/{id}/authorizations`), send `email` in the JSON request body, or as an `email` claim in the server token. The router reads that claim only from a server token.

### 2. WebSocket Transport

1. The router detects a WebSocket upgrade when the `Upgrade` header equals `websocket` (case-insensitive).
2. In `api_key` and `noauth` modes, the client sends the JWT in the `Sec-WebSocket-Protocol` header alongside the application subprotocol `stream-agents.v1`:
   ```http
   Sec-WebSocket-Protocol: stream-agents.v1, stream-auth.<jwt>
   ```
   The router negotiates `stream-agents.v1` and extracts `<jwt>` after the `stream-auth.` prefix.
3. In `proxy` mode, the router reads the JWT from the `Authorization: Bearer <jwt>` header on **both** HTTP requests and WebSocket upgrades. It does **not** read `stream-auth.<jwt>` from `Sec-WebSocket-Protocol`.
4. Browser WebSockets cannot set custom HTTP headers. On a WebSocket URL, a browser client may pass `X-Stream-Client` as a query parameter (`?X-Stream-Client=...`).

### 3. Router API JWT Structure

Every Router API JWT is a compact JWS (`<base64url-header>.<base64url-payload>.<base64url-signature>`).

#### Header Rules by Mode

| Mode | `alg` | `kid` | Signature Segment |
|---|---|---|---|
| `api_key` | Must be `"HS256"` | Ignored | Required (HMAC-SHA256 with the app key secret) |
| `proxy` | Must be `"HS256"` | Optional. If set, must match a key in `ROUTER_AUTH_SIGNING_KEYS`. If omitted, the router tries every key in `ROUTER_AUTH_SIGNING_KEYS`. | Required (HMAC-SHA256) |
| `noauth` | Must be absent or empty (`""`). Any non-empty value—including `"none"`, `"HS256"`, or `"ES256"`—fails authentication. | Ignored | Must be empty (token ends with a trailing `.`) |

#### Payload Claims

| Claim | Type | Required | Rules |
|---|---|---|---|
| `kind` | string | Yes in `proxy` and `noauth`. In `api_key` mode it may be left out, see below. | Must be `"server"`, `"authenticated"`, `"guest"`, or `"anonymous"`. The proxy also signs a token of kind `"hook"` for a Stream hook it checked, and only the Stream hook routes accept it. |
| `user_id` | string | Conditional | Required for `"authenticated"` and `"guest"`. Optional for `"anonymous"` (a name nobody checks, which keeps one device's sessions apart from another's) and for `"server"` (set when a backend acts on behalf of a user). |
| `app_id` | string | Conditional | Required in `proxy` and `noauth` modes. Ignored in `api_key` mode (the DB lookup for `?api_key=` is authoritative). |
| `organization_id` | string | Conditional | Read from claims in `proxy` and `noauth` modes (recommended on every proxied request). Ignored in `api_key` mode (the DB lookup is authoritative). |
| `organization_kyc` | string | In `proxy` mode, for phone number purchases | `"verified"` or `"not-verified"`. Required in `proxy` mode for phone number purchases: without it the router reads `"not-verified"` and refuses the purchase with `403 verification_required`. Ignored in `api_key` and `noauth` modes. |
| `organization_tier` | string | No | Billing tier for the organization, read in `proxy` mode only. A valid value is 1 to 64 characters matching `[A-Za-z0-9_.:-]`. When omitted, invalid, or sent without an `organization_id`, the router uses the stored tier, or `"default"` if none is stored. Ignored in `api_key` and `noauth` modes. |
| `organization_name`, `app_name` | string | No | The organization's and the app's display names, read in `proxy` mode only. `POST /v1/agents/sync` saves them to `organizations` and `apps` when they changed, and the Slack notices name the organization and the app from there. |
| `api_key` | string | No | Optional in `proxy` mode. Carried inside the proxy-signed JWT for usage attribution, logs, and token minting; unsigned `?api_key=` query parameters are ignored in `proxy` mode. |
| `exp` | number (Unix seconds) | Conditional | Required in `api_key` and `proxy` modes. Optional in `noauth` mode. |
| `iat` | number (Unix seconds) | No | Recommended on all tokens. |
| `team` | string | No | 1 to 59 characters matching `[A-Za-z0-9_.-]` (no `:`). The router normalizes it to `team:<name>` inside usage categories. |
| `usage_categories` | array of strings | No | At most 10 total entries (including `team`). Each entry is 1 to 64 characters matching `[A-Za-z0-9_.:-]`. In `api_key` mode, entries starting with `team:` are refused (use the `team` claim instead). |

#### A token with no `kind` (`api_key` mode only)

Tokens minted before `kind` existed, such as the tokens of Stream's own SDKs, say no `kind`. In `api_key` mode the router reads them as the weakest caller they could be. In `proxy` and `noauth` the token comes from a component of ours and must say its `kind`, or the router answers 401.

| `kind` | `user_id` | `role` | Read as |
|---|---|---|---|
| one of the four | any (the rules above apply) | any | that kind |
| absent or `null` | none | any | `anonymous` |
| absent or `null` | set | `guest` | `guest` |
| absent or `null` | set | anything else | `authenticated` |
| empty, not a string, or not one of the four | any | any | 401 |

A token is never read as `server` without `kind: "server"`. A customer backend that acts as a server must add `kind: "server"`. A Stream server token (`{server: true}` with no `kind`) is read as `anonymous`.

### 4. API Key Format (`api_key` Mode)

1. A public key ID has the format `vak_<env>_<16-hex-id><8-hex-crc32>`, where `<env>` is `live` or `test`. The trailing 8 hex characters are the IEEE CRC-32 checksum of the 16-hex ID.
2. The corresponding symmetric signing secret has the format `vas_<env>_<base64url-32-bytes>`.
3. The router stores only the KEK-encrypted secret (`secret_sealed`), key version (`kek_version`), and trailing 4 characters (`last4`) in `api_keys`.

### 5. Anonymous Requests (`POST /v1/agents/guests`)

1. `POST /v1/agents/guests` accepts requests with no `Authorization` header in `api_key` mode when `?api_key=<key_id>` is present. The router checks that the app admits anonymous and guest callers.
2. If the caller sends an `Authorization` header or WebSocket auth token that fails verification, the router returns `401`. It does not fall back to anonymous.
3. In `proxy` mode, the router never takes `app_id` or `organization_id` from the request body. To forward an unauthenticated guest mint, the proxy signs a short-lived HS256 JWT with `kind: "anonymous"` and the resolved `app_id` and `organization_id`.

### 6. Management API JWT Structure (`/v1/manage/*`)

1. Send the token in `Authorization: Bearer <jwt>`.
2. Set header `alg` to `"HS256"` and `kid` to a non-empty key ID listed in `ROUTER_AUTH_MANAGE_KEYS`.
3. Include these payload claims:
   - `scope` (required): `"manage"` (all `/v1/manage/*` routes) or `"activity:read"` (only `GET /v1/manage/activity`, `GET /v1/manage/orgs/{org_id}/activity`, `GET /v1/manage/usage` and `GET /v1/manage/credits`).
   - `actor_id` (required): Operator or service identifier for audit logs (1 to 256 characters of valid UTF-8, no control characters).
   - `actor_name` (optional): Display name for audit logs.
   - `iat` (required): Unix timestamp in seconds.
   - `exp` (required): Unix timestamp in seconds. The lifetime (`exp - iat`) must not exceed 15 minutes (plus 1 minute of clock skew).
4. When `ROUTER_AUTH_MANAGE_KEYS` is empty, the router returns `400 not_configured` for every `/v1/manage/*` request.

### 7. Authentication Error Responses

| HTTP Status | Error `code` | Meaning |
|---|---|---|
| `400` | `invalid_usage_categories` | `team` or `usage_categories` claim breaks length, character, count, or `team:` rules. |
| `400` | `not_configured` | Management API called while `ROUTER_AUTH_MANAGE_KEYS` is empty. |
| `401` | `missing_customer` | Router API: a missing, malformed, expired or invalid JWT, or an unknown or revoked `?api_key=`. |
| `401` | `unauthenticated` | Management API only: a missing, invalid or expired JWT, an unknown or missing `kid`, a missing `actor_id`, or a lifetime over 15 minutes. |
| `403` | `forbidden` | Valid caller, but the app refuses that caller `kind` (anonymous/guest) or the Management JWT lacks the required `scope`. |
| `403` | `server_side_only` | Valid non-`server` caller requested a server-side-only route. |

---

## Blueprint: Build Your Own Auth Proxy

Follow these steps to put your own authenticating proxy in front of the Agents router.

### 1. Isolate the Router and Configure Keys

1. Run the Agents router on a private network. Do not expose `ROUTER_ADDR` (`:8080`) or, when you set it, `ROUTER_NODE_LISTEN` to the public internet.
2. Start the router with proxy mode and at least one shared HMAC signing key:
   ```bash
   ROUTER_AUTH_MODE=proxy
   ROUTER_AUTH_SIGNING_KEYS="k2026-01:<32-byte-random-secret>"
   # Optional: enable /v1/manage/* for org/app sync and operator tools
   ROUTER_AUTH_MANAGE_KEYS="m2026-01:<32-byte-random-secret>"
   ```
3. Format each key set as a comma-separated list of `kid:secret` pairs (`kid1:secret1,kid2:secret2`). Each secret must be at least 32 bytes; the router refuses shorter keys at startup.
4. Use separate secrets for `ROUTER_AUTH_SIGNING_KEYS` and `ROUTER_AUTH_MANAGE_KEYS`. The router refuses to start if any secret appears in both key sets.
5. To rotate a signing key with zero downtime:
   1. Add the new entry (`k2026-02:<new-secret>`) to `ROUTER_AUTH_SIGNING_KEYS` on the router alongside the old entry.
   2. Restart or roll the router.
   3. Switch the proxy to sign new JWTs with `kid: "k2026-02"`.
   4. Wait until all tokens signed by `k2026-01` expire, then remove `k2026-01` from `ROUTER_AUTH_SIGNING_KEYS`.

### 2. Classify Inbound Routes at the Proxy

| Path | Proxy Responsibility |
|---|---|
| `/v1/agents/*`, `/v1/{modality}/*`, `/v1/settings/*`, `/v1/policies/*`, `/v1/spend/*`, etc. (HTTP and WS) | Authenticate the caller, strip untrusted headers, mint a short-lived proxy JWT, and forward to `ROUTER_ADDR`. |
| `POST /v1/agents/guests` | Authenticate the caller and forward a proxy JWT (`server`, `authenticated`, `guest`, or `anonymous` carrying the resolved `app_id` and `organization_id`). |
| `/v1/chat/hooks/stream`, `/v1/phone/hooks/stream` | Bound body size (e.g., 1 MiB) and timeout. Verify the Stream webhook signature with the app's secret. Replace `Authorization` with `Bearer <hook_jwt>`. The hook JWT is signed like the proxy JWT (`kid` set, `exp` 60 seconds after `iat`) and carries `kind: "hook"` and the app's `app_id`. For a hook the proxy vouched for, the router takes the app only from this token. Keep sending the header `X-Stream-Hook-App: <app_id>` beside it until every router runs this release: an older router reads only the header, and this one reads only the token. Every router must hold the `kid` of each proxy that sends it hooks in `ROUTER_AUTH_SIGNING_KEYS`, because a hook handed to another router is checked again there. |
| Telephony / channel / MCP webhooks (`/v1/phone/hooks/twilio*`, `/v1/phone/hooks/telnyx*`, `/v1/phone/hooks/10dlc`, `/v1/phone/answer/*`, `/v1/phone/status/*`, `/v1/phone/machine/*`, `/v1/agents/channels/hooks/*`, `/v1/connectors/mcp-events/*`) | Bound body size and timeout. Strip `Authorization` and `X-Stream-Hook-App`. Forward to the router, which verifies each vendor signature or path token. |
| `/v1/manage/*` | **Block on the public edge.** Expose only on an internal admin network, or mint a Management API JWT only after verifying internal staff identity. |
| `/v1/agents/connectors/oauth/*`, `/.well-known/oauth-client-metadata` | Forward to `ROUTER_ADDR` without adding auth headers. The router serves them on the same port as the rest of the API. |
| `GET /health` | Expose only to your load balancer health checks. |

### 3. Handle Each Router API Request (HTTP and WebSocket)

Execute these steps in order for every Router API request:

1. **Strip untrusted headers.** Delete incoming `Authorization` and `X-Stream-Hook-App` headers from the outbound request before you inspect or forward anything.
2. **Read the client credential.**
   - Use your own authentication mechanism (session cookie, OIDC/OAuth2 access token, mTLS certificate, or your own API key + JWT).
   - If you accept Stream Agents SDKs directly on WebSockets, read the client token from `Sec-WebSocket-Protocol` (`stream-auth.<token>`) and remove every `stream-auth.*` entry from `Sec-WebSocket-Protocol` before forwarding. Keep `stream-agents.v1` in `Sec-WebSocket-Protocol`.
3. **Verify the caller and resolve tenant identity.** Determine the authoritative values from your identity store:
   - `organization_id`
   - `app_id`
   - `kind` (`"server"`, `"authenticated"`, `"guest"`, or `"anonymous"`)
   - `user_id` (required for `"authenticated"` and `"guest"`; optional for `"anonymous"`, a name nobody checks; optional for `"server"`)
   - Optional `team`, `usage_categories`, and `organization_tier` (1 to 64 characters matching `[A-Za-z0-9_.:-]`)
   - Never copy `organization_id`, `app_id`, `kind`, or `organization_tier` directly from an untrusted client token.
4. **Enforce app policy.** If the resolved app disables guests or anonymous callers, return `403` before forwarding.
5. **Mint a short-lived HS256 JWT.**
   - Set JWT header `alg: "HS256"` and `kid: "<active-kid>"`.
   - Set `iat` to now and `exp` to `now + 60s` (keep TTL short, 30–120 seconds).
   - Sign with the active secret from `ROUTER_AUTH_SIGNING_KEYS`.
6. **Attach upstream headers and forward.**
   - Set `Authorization: Bearer <proxy_jwt>` on the upstream request. This applies to **both** HTTP requests and WebSocket upgrade requests.
   - Include `api_key` in the signed JWT claims (if the caller authenticated with an API key) and forward `X-Stream-Client` so router usage attribution and audit logs remain accurate.
   - Forward the request to the router over your private network and relay the HTTP response or WebSocket frames back to the client.

### 4. Sync Organizations and Apps to the Router

The router stores organization tiers and app records in Postgres for billing, limits, and tenancy. In `proxy` mode, the `organization_tier` JWT claim updates the stored tier automatically and overwrites any tier set earlier through the Management API. Call the Management API in `api_key` mode, to sync organization or app names, or to set a tier outside a proxied request:

1. Mint a short-lived Management API HS256 JWT signed with `ROUTER_AUTH_MANAGE_KEYS` (`kid`, `scope: "manage"`, `actor_id`, `iat`, and `exp` with lifetime at most 15 minutes).
2. Upsert the organization:
   ```http
   PUT /v1/manage/organizations/{organization_id}
   Authorization: Bearer <manage_jwt>
   Content-Type: application/json

   {"name": "Acme Corp", "tier": "pro"}
   ```
3. Upsert the app under that organization:
   ```http
   PUT /v1/manage/apps/{app_id}
   Authorization: Bearer <manage_jwt>
   Content-Type: application/json

   {"organization_id": "org_123", "name": "Support Bot"}
   ```

### 5. Minimal Reference Proxy (Go)

This example shows the core auth-translation middleware in front of `httputil.ReverseProxy` (which also proxies WebSocket upgrades in Go 1.20+):

```go
package main

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type proxyTokenKey struct{}

type Identity struct {
	OrganizationID  string
	AppID           string
	Kind            string // "server", "authenticated", "guest", or "anonymous"
	UserID          string
	Team            string
	UsageCategories []string
}

type AuthProxy struct {
	RouterURL     *url.URL
	SigningKeyID  string
	SigningSecret []byte
	// VerifyCaller authenticates the incoming HTTP or WebSocket request using your
	// own IdP, session cookie, or API key store and returns the authoritative Identity.
	VerifyCaller func(r *http.Request) (Identity, error)
}

func (p *AuthProxy) Handler() http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(p.RouterURL)
			pr.SetXForwarded()

			// Strip untrusted headers and attach the proxy JWT for both HTTP and WS.
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-Stream-Hook-App")
			if signed, ok := pr.In.Context().Value(proxyTokenKey{}).(string); ok {
				pr.Out.Header.Set("Authorization", "Bearer "+signed)
			}

			// For WebSocket upgrades, keep stream-agents.v1 and remove stream-auth.*.
			if strings.EqualFold(pr.Out.Header.Get("Upgrade"), "websocket") {
				cleanWSProtocols(pr.Out)
			}
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Block /v1/manage/* on the public proxy.
		if strings.HasPrefix(r.URL.Path, "/v1/manage/") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		// 2. Authenticate the caller with your own auth system.
		id, err := p.VerifyCaller(r)
		if err != nil {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}

		// 3. Mint a short-lived HS256 JWT for the router.
		now := time.Now().UTC()
		claims := jwt.MapClaims{
			"kind":            id.Kind,
			"organization_id": id.OrganizationID,
			"app_id":          id.AppID,
			"iat":             now.Unix(),
			"exp":             now.Add(60 * time.Second).Unix(),
		}
		if id.UserID != "" {
			claims["user_id"] = id.UserID
		}
		if id.Team != "" {
			claims["team"] = id.Team
		}
		if len(id.UsageCategories) > 0 {
			claims["usage_categories"] = id.UsageCategories
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		tok.Header["kid"] = p.SigningKeyID
		signed, err := tok.SignedString(p.SigningSecret)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}

		// 4. Forward the request with the signed proxy token attached via context.
		ctx := context.WithValue(r.Context(), proxyTokenKey{}, signed)
		rp.ServeHTTP(w, r.WithContext(ctx))
	})
}

func cleanWSProtocols(r *http.Request) {
	var kept []string
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, proto := range strings.Split(h, ",") {
			proto = strings.TrimSpace(proto)
			if proto != "" && !strings.HasPrefix(proto, "stream-auth.") {
				kept = append(kept, proto)
			}
		}
	}
	if len(kept) == 0 {
		r.Header.Del("Sec-WebSocket-Protocol")
		return
	}
	r.Header.Set("Sec-WebSocket-Protocol", strings.Join(kept, ", "))
}
```

### 6. Security Checklist

- **Network isolation:** Verify that clients cannot reach `ROUTER_ADDR` directly; only the proxy has network access.
- **Header sanitization:** Always strip `Authorization` and `X-Stream-Hook-App` on every inbound request before attaching proxy-minted values.
- **No client-asserted tenancy:** Never trust `organization_id`, `app_id`, `kind`, or `organization_tier` supplied by the caller.
- **Short token lifetime:** Set `exp` on proxy-minted JWTs to 60 seconds (or less) to limit replay impact.
- **WebSocket subprotocol scrub:** Remove `stream-auth.*` from `Sec-WebSocket-Protocol` before forwarding so client tokens do not leak into upstream logs or headers.
- **Separate management keys:** Block `/v1/manage/*` on the public edge and keep `ROUTER_AUTH_MANAGE_KEYS` distinct from `ROUTER_AUTH_SIGNING_KEYS`.
