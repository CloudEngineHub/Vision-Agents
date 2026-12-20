# internal/egress

The one way connector traffic leaves the router. Tenants supply the URLs connectors call, so every outbound request has to stay off private networks, the router itself and the cloud metadata server (server-side request forgery).

## API

- `ValidatePublicHTTPSURL(ctx, raw)` checks a URL before it is stored: `https` only, no userinfo, query or fragment, a port in 1–65535, no numeric host that is not an IP address, and every address the host resolves to public.
- `ValidatePublicPageURL(ctx, raw)` checks a page a tenant asks the router to have read (a knowledge base's url), when it is stored and before each read: `http` or `https`, a query and fragment allowed, and otherwise the host checks above.
- `ValidBaseURL(raw)` accepts lowercase `http` or `https` URLs with an ASCII host, canonical port (1–65535), and clean path, and skips DNS lookups. It rejects userinfo, queries, fragments, backslashes, `%`, spaces, controls, empty DNS labels, dot segments, interior `//`, and invalid UTF-8. `ValidHTTPSBaseURL(raw)` applies the same checks for lowercase `https` only. `ValidPublicHTTPSBaseURL(raw)` also rejects `localhost`, `*.localhost` subdomains, numeric non-IP hosts, trailing-dot numeric hosts, and non-public IP literals.
- `NewClient(timeout, wrap)` is the client for connector traffic. `wrap` is `Scheme.Wrap` and may be nil. It sits between the redirect policy and the address checks, so it can remove neither.
- `NewUnpooledClient(timeout, wrap)` is `NewClient` for the sandbox egress proxy (`sandbox/egress/proxy.go`): the same checks, and a request Go cannot send twice goes out on a new HTTP/1.1 connection (see the rules).
- `UserAgent` is the User-Agent the router sends when it fetches a URL someone else gave it (a photo, a voice note, a video clip). Hosts such as Wikimedia refuse Go's default one.
- `IsPublic(ip)` is the address check `NewClient` makes at dial. It is for traffic that is not HTTP, such as the SIP bridge's calls to a customer's trunk; the caller must check every address it connects to, not a name.
- `MethodLabel(method)` is an HTTP method as a metric label: a standard one as it is, any other as `other`. The router's HTTP metrics (`api/metrics.go`) and the sandbox proxy's (`sandbox/egress/metrics.go`) share it.

## Rules

- **Build clients only with `NewClient` or `NewUnpooledClient`.** Replacing the returned client's `Transport` or adding a proxy bypasses the address checks.
- **Check the IP that is dialed, not the name.** `dialPublic` resolves the host, refuses if any address is not public, and connects to the address it checked. That is what stops DNS rebinding; `TestTheClientDialsTheCheckedAddressNotTheName` and `TestANameThatRebindsToLoopbackAfterValidationIsRefused` lock it.
- **Redirects stay in the origin.** Same scheme, host and port (an empty `https` port is 443), at most `maxRedirects`, and never one that changes the method.
- **Only `NewUnpooledClient` keeps a request Go cannot send twice off kept-alive HTTP/1.1 connections.** An origin may close one as the next request arrives (its keep-alive limit, such as Apache's 5 s, ends first). Go sends a GET again on a new connection, but not a POST, nor a request whose body it cannot rewind, such as a body over 1 MiB, or one past the budget of kept bodies, that the sandbox proxy forwards (`sandbox/egress/resend.go`: it gives a smaller body a `GetBody`). A client from `NewUnpooledClient` (the sandbox egress proxy's only; `checkedRoundTripper` finds `unpooled` set) sends those (`replayable` is false) through `unpooled`, which closes each HTTP/1.1 connection after one request and still shares HTTP/2 ones. `NewClient` stays pooled: every other caller would pay a handshake per POST for a race nobody measured. Never retry such a request instead: once its bytes left, the origin may have applied it. A POST with a `GetBody`, as the sandbox proxy gives a body it keeps (AI-3463), is still one Go does not send twice, so it still goes through `unpooled`. `TestAPostNeverRidesAConnectionTheOriginMayBeClosing`, `TestAPostTheOriginReadAndDroppedIsNotSentAgain`, `TestAPostWithAGetBodyStillRidesANewConnection` and `TestTheDefaultClientSendsPostsOnOneConnection` lock it.
- **A client that fetches a tenant-supplied URL caps the response headers it reads.** `MaxResponseHeaderBytes` (1 MiB, with its source in the code) is set on the transports of `NewClient` and `NewUnpooledClient`, and on the two hand-built ones, the file client (`api/server.go`) and the clip client (`video/video.go`); net/http's default is 10 MiB buffered on every call. A new hand-built transport for such URLs sets it too.
- **Every refused prefix names its source.** Each entry in `nonPublicPrefixes` carries its IANA registry name and RFC in a trailing comment. Add entries only from the IANA special-purpose registries, with that comment.
- **New IANA entries come in through the snapshots.** Refresh `testdata/iana-ipv4-special-registry.csv` and `testdata/iana-ipv6-special-registry.csv` from https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry-1.csv and https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry-1.csv, with LF line endings. `TestEveryBlockIANAMarksNotGloballyReachableIsRefused` then names any block the list misses.
- **Tests never reach the public internet.** Public addresses are IP literals, and the resolver and dialer are fields of the unexported `policy`, so tests inject their own.

## Tests

From `acceleration/`: `go test -race ./internal/egress/...`. Testify suites, no mocks (`.claude/skills/go-testing/SKILL.md`).
