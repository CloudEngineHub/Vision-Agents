A backend can now create a connection with a chosen auth scheme and store its credentials, with no raw HTTP (AI-5093). Salesforce with `oauth2_client_credentials` is the case that needs it: its connector has two schemes and no default, and the connection signs in with a client id and secret, not a user's consent.

Go has it in GetStream/stream-agents-go#7:

- `client.ConnectionRequest` gains `AuthScheme` and `Inputs`. Left empty, `Create` sends the same body as before.
- `Connections.SetCredentials(ctx, connection, credentials)` calls `putConnectionCredentials` (`PUT /v1/agents/connections/{id}/credentials`). It takes the connection that `Create`, `Get` or `List` returned and reads its id, owner and revision from it. It acts for the connection's owner. The credentials are one type per scheme: `ClientCredentials` (`client_id`, `client_secret`), `BearerToken` (`token`) and `APIKeyCredentials` (`api_key`, `header`). Nil is the `none` scheme.
- A 409 means the connection changed since it was read: read it again and retry. The router also answers 409 when the connector no longer takes the connection's owner type, and a retry does not help there. A 400 is the router's refusal, and its message says the cause.
- The credential types hide their secret when printed or logged, and the secret field is left out of JSON.

The other server SDKs need the same: JavaScript, Python, Ruby, PHP, .NET and Rust. Each adds the scheme and inputs to its connection create call, and one typed call that stores credentials, named as the SDK names its other connection calls. Rust already has a generated `Client::put_connection_credentials`, but it does not act for the connection's owner (as `Connections::acting` does) and its values print with `Debug`, so it does not count. Each keeps the secret out of its string form and its logs in the way the language allows.

Answering a held tool call outside a live session already has a typed call in Go (`stream.Backend.AnswerApproval`) and Rust (`answer_conversation_tool_approval`). JavaScript, Python, Ruby, PHP and .NET still need one for `answerConversationToolApproval` (`POST /v1/agents/conversations/{cid}/tool_approvals`), so the docs never send a reader to that endpoint directly.
