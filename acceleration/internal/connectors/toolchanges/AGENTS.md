# internal/connectors/toolchanges

This package holds the alert that tells Stream when a provider changed a tool of a built-in connector. A session or a validate calls `Count` with the tools the provider lists with another schema digest than the connection pinned. `Alert` turns the counter into the usage alert `connector_tool_changed`, which the router's metering loop runs (`startMeteringAlerts`, `cmd/router/metering.go`).

## What is counted

- `internal/session/connector_tools.go`: a session counts a tool that the connection pinned. A grant by name is counted when the session leaves the tool out and a second tools/list finds it at another digest than its pin. A grant by `tool_patterns` is counted when `patternGrants` finds a matched tool at another digest than its pin.
- `internal/api/connection_tools.go`: a validate's `changedTools`.

A server the app picks is never counted, because it names its own tools and the labels would have no bound. That is a custom connector, and a built-in whose tool source endpoint takes a value from the connection (an input, a vars entry or a captured value): Metabase's host, Salesforce's server and Shopify's shop today. `Count` reads this from the manifest's endpoint templates. A tool name outside MCP's rule (1 to 128 letters, digits, `_`, `-` and `.`) is not counted either.

A tool that an http source of the manifest defines (`http_tools`, such as Slack's `post_message_as_bot`) is never counted, because Stream wrote the tool and its schema. Its pin can differ from the digest a router computes, for example one from before `accepted` and `flags`, and no provider changed anything. A name that an MCP source lists as well is not counted either.

A digest that an agent config writes is never counted, because an app can write any digest there. Only a pin of a tool an MCP source lists holds a digest the provider listed.

A tool the provider does not list is not counted, and neither is a tool whose digest did not change. A tool whose new digest Stream approved in the connector's latest revision is not counted either, because the session offers it and validate does not report it (`approved_digests`, `core/AGENTS.md`). The digest is not a label, because Slack's digests differ for each signed-in user.

## The Sentry event

The router sends one Sentry event per connector and tool, at most once an hour. The event has Sentry level `error`, which the alert code calls warn. Its tags are `usage_alert=connector_tool_changed`, `item=<connector>/<tool>`, `source` (the router process) and `shard`. Its fingerprint is `usage_connector_tool_changed:<env>:<connector>/<tool>`. The router only sends the event. A Sentry rule outside this repository routes it to a person.

## Tests

From `acceleration/`: `go test ./internal/connectors/toolchanges`, `go test -run 'TestRefusalAlertsSuite/TestAChanged' ./cmd/router`, and with `-tags integration`: `-run 'TestAttachConnectorsSuite/.*Count' ./internal/session` and `-run 'TestConnectionToolsSuite/TestAValidateCounts' ./internal/api`.
