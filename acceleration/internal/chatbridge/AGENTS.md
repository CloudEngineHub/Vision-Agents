# internal/chatbridge

ChatBridge (protocol's `bridge/v1`): the gRPC service Chat shards call to hand the router staff activity on bridged thread channels. It accepts and queues events; `internal/channelbridge` sends them to WhatsApp.

## Flow

```
Chat shard -> Google load balancer (checks Chat's client certificate, sets x-stream-client-spiffe-id)
  -> h2c on chat.bridge_addr                          Server (chatbridge.go)
    allowed     the connection must come from chat.bridge_peers (the load balancer), else
                PERMISSION_DENIED; then the SPIFFE id must be one of chat.bridge_callers, else
                PERMISSION_DENIED; none at all is UNAUTHENTICATED; the health service needs neither
    validDelivery  idempotency_key, app_id > 0 and channel_cid, else INVALID_ARGUMENT
    Apps        an app this router does not serve is IGNORED
    bridged     a channel that is not a thread channel of that app is IGNORED
    onChannel   freeze, unfreeze and delete are recorded on the thread and ACCEPTED here;
                any other event of a closed channel is IGNORED; a delete is remembered 3 days
    dedupe      deliveryKey (app, channel, event type, key): seen in 3 days is DUPLICATE
    queue       chatbridge:deliver task under that key, then the key is recorded: ACCEPTED
  -> Worker (worker.go), on the async runtime
    sends each event through channelbridge.Bridge; UserDeleted erases the user's bridge rows
```

## Rules

- The config refuses `chat.bridge_addr` without `chat.bridge_callers` or `chat.bridge_peers`, and a Server with no callers or no peers refuses every call, so a missing setting fails closed.
- The header is trusted only on a connection from `chat.bridge_peers`: a pod that reached the port directly could send a listed id and act for any app. Deploy gate: list the load balancer's ranges there before any deployment sets `chat.bridge_addr`. A range proves only that a call came through a Google proxy of that range, not through this load balancer: every global external Application Load Balancer shares Google's front-end ranges, and every regional or internal one in a region and VPC shares the proxy-only subnet. So no other load balancer, ingress or Service may route to the `chat.bridge_addr` port, and the load balancer must reach the pods directly (container-native endpoints), not through a node port that rewrites the source to a node address.
- In an overlap deploy the new router starts while the old one still drains. The new router tries to bind `chat.bridge_addr` again every 5 s until the old one lets go (`serveChatBridge`).
- Errors returned to Chat are fixed texts. Logs carry ids, never message text or the caller's id when it is refused.
- A handler that panics answers INTERNAL (`recovered`); the router keeps serving.
- UNAVAILABLE means Chat retries; ACCEPTED, DUPLICATE and IGNORED end Chat's retries.

## Test

- `go test ./internal/chatbridge` (ServerSuite: identity, validation, health).
- `go test -tags integration ./internal/chatbridge` (DeliverSuite, needs Postgres and Redis: see `internal/testenv`).
- `go test -tags integration -run 'TestWhatsAppChannelSuite/(TestAStaff|TestStaff)' ./internal/api` for the send path.
