# internal/connectors/schemes/oauth2cc

The `oauth2_client_credentials` scheme: the OAuth 2.0 client credentials grant (RFC 6749 §4.4), one implementation for every provider a manifest describes. A connection the app owns gets its tokens from a client id and secret, with no person to consent: Salesforce's connected app with a «Run As» user was the first (`providers/salesforce.yaml` revisions 3 and 4), whose grant goes to the org's My Domain (`my_domain`, `scheme_endpoints`). Revision 5 dropped the scheme, since Salesforce's MCP server refuses its token, so no built-in offers it now. Connections made on revision 4 keep it. T24 of AI-816 (AI-847). It is the second scheme added after the four the branch had.

## Flow

```
Begin(Manifest)              token endpoint set (in its scheme's set when it has one), client.auth_method basic
                             or post (or unset) -> Done
Complete(Manifest, Supplied) Supplied{client_id, client_secret}: any other key refused; both VSCHAR (RFC 6749
                             App. A.1, A.2), both required (§4.4: confidential clients only)
  mint                       POST the token endpoint (scheme_endpoints.oauth2_client_credentials replaces
                             endpoints whole when the manifest has it): grant_type=client_credentials, resource
                             (the same set's resource, RFC 8707, when it names one), no scope;
                             client_secret_basic unless the manifest says post
                             (oauth2code.TokenRequest, which holds the endpoint to Config.PublicEndpoint)
  lifetime                   expires_in, else refresh.access_ttl, else ErrNoLifetime (nothing connected)
  capture                    ResolvedManifest.Apply(no callback, token response): account id, metadata
  -> StoredCredentials{oauth2_client_credentials, v1, {client_id, client_secret, access_token, expires_at}},
     AccountInfo (scopes from the response's scope, if any)
Retrieve(stored, m, opts)
  due                        within refresh.margin (default 1 min) of its expiry, at or before
                             opts.ValidUntil, or stored with no expiry; otherwise -> the token, stored as is
  mint                       the same request with the stored client; no opts.Checkpoint (it spends nothing)
  -> AccessCredential, new StoredCredentials; or *core.OutcomeError and no StoredCredentials, with the old
     token beside it while that has not expired
  refusal                    oauth2code's Classify, then: invalid_client, unauthorized_client, invalid_client_id
                             or a 401 -> InvalidGrant (the client is the grant); RateLimited, InvalidGrant,
                             ScopeRequired stay; Uncertain, OK and the rest -> Transient
Wrap                         oauth2code.Bearer: Authorization: Bearer on a clone; a foreign credential fails
Classify                     oauth2code's Classify, for a resource's answer
Revoke(stored, m)            the revoke endpoint of the same set (else ErrNoRevocationEndpoint), RFC 7009 with
                             the access token; unsupported_token_type -> ErrTokenTypeNotRevocable; an HTTP 200
                             JSON body with a refusal (oauth2code.RevokeErrorCode) fails as a *core.OutcomeError
                             (code "ok_false" when error has no non-blank string); empty or non-JSON 200 -> nil. The client
                             lives on at the provider
```

## Rules

- **The client is the connection's, in its StoredCredentials.** The client id and secret are supplied at `Complete` and sealed with the token, not looked up in `connector_oauth_clients` (#758) or the operator's environment as `oauth2_code` does: a client credentials client acts as one tenant's «Run As» user, so it is one connection's credential, and deleting the connection forgets it. Check: `go test -run 'TestOAuth2CCSuite/TestCompleteGetsATokenWithTheSuppliedClient' ./internal/connectors/schemes/oauth2cc`.
- **Every token has a known lifetime.** `expires_in` (RFC 6749 §5.1 only RECOMMENDS it), else the manifest's `refresh.access_ttl`; with neither, `mint` returns `ErrNoLifetime`, because a token with no expiry would be handed out until the provider ends it and never renewed, while a new one costs one request. Salesforce sends no `expires_in`, so its manifest sets `access_ttl: 15m` (revision 4, `providers/testdata/salesforce_revision4.yaml`). Check: `go test -run 'TestOAuth2CCSuite/(TestATokenWithoutExpiresIn|TestATokenWithNoKnownLifetime|TestAStoredTokenWithoutAnExpiry|TestTheSalesforceManifest)' ./internal/connectors/schemes/oauth2cc`.
- **No checkpoint.** A client credentials request spends nothing: no refresh token goes out (RFC 6749 §4.4.3: none is issued), the secret stays valid whatever the answer, and a second request mints another token. Committing `needs_reauthorization` before it would turn a dropped connection into a reconnect. So a lost answer, a 5xx and a 2xx without a token are Transient here, where a refresh's are Uncertain. Check: `go test -run 'TestOAuth2CCSuite/(TestReplacingATokenNeverCheckpoints|TestEachAnswerThatGaveNoTokenAndSpentNothingIsTransient|TestALostAnswer)' ./internal/connectors/schemes/oauth2cc`, and with the resolver: `go test -tags integration -run TestResolverSuite/TestASalesforceTokenEndpointThatIsDown ./internal/connectors/resolver`.
- **A refused client is InvalidGrant.** `invalid_client` and `unauthorized_client` (RFC 6749 §5.2), Salesforce's `invalid_client_id` and a 401 mean the stored client no longer works: only new client credentials help. `oauth2_code` makes the same codes Transient, because there the client is not the grant. Only a refresh of a client that `oauth2_code` registered itself (dcr) is InvalidGrant, since that client lives only in the connection. Check: `go test -run TestOAuth2CCSuite/TestEachAnswerThatRefusesTheClientIsInvalidGrant ./internal/connectors/schemes/oauth2cc`.
- **The secret goes in the Authorization header only.** `client_secret_basic` by default (RFC 6749 §2.3.1, the method every server must support), `client_secret_post` in the body when the manifest says so; never in a URL or a log, and no error quotes it. Check: `go test -run 'TestOAuth2CCSuite/(TestTheSecretGoesInTheAuthorizationHeaderOnly|TestClientSecretPost)' ./internal/connectors/schemes/oauth2cc` and `TestOAuth2ClientCredentialsSchemeContract`.
- **Reuse oauth2code, add no OAuth plumbing here.** Token requests go through `oauth2code.TokenRequest`, bearer tokens through `oauth2code.Bearer`, revocation JSON refusals through `oauth2code.RevokeErrorCode`, and answers are read by an `oauth2code.Scheme`'s `Classify`. Check: `grep -n 'oauth2code\.' internal/connectors/schemes/oauth2cc/scheme.go`.
- **All outbound HTTP goes through `Config.HTTP`**, which the router builds with `egress.NewClient`, and every endpoint passes `Config.PublicEndpoint` first (nil is `egress.ValidatePublicHTTPSURL`). Check: `go test -run TestOAuth2CCSuite/TestATokenEndpointThatIsNotPublic ./internal/connectors/schemes/oauth2cc`.
- **No provider names in code.** What differs between providers is a `core.ResolvedManifest` field; the one vendor error code is cited beside it. Check: `go test ./internal/connectors/core -run TestGuardSuite/TestCoreNamesNoProvider` covers `core`; here, `grep -n -i 'salesforce' internal/connectors/schemes/oauth2cc/scheme.go` prints only comments.
- **Every hardcoded value cites its source** beside it: an RFC section, a vendor page with the date it was read, a live answer with its timestamp, or the prototype at `cf62af0d`.

## Tests

From `acceleration/`: `go test -race ./internal/connectors/schemes/oauth2cc`. `TestOAuth2ClientCredentialsSchemeContract` runs `core/contracttest.SchemeContract` against `fakeprovider` with `ClientCredentials`; `OAuth2CCSuite` covers what is this scheme's own, including Salesforce's revision 4 against the fake (`ClientCredentials`, `IdentityURL`). The resolver end to end, with Postgres: `go test -tags integration -run 'TestResolverSuite/(TestAnAppOwnedSalesforce|TestASalesforce)' ./internal/connectors/resolver`, which pins its connection to revision 4 under the latest revision. No mocks (`.claude/skills/go-testing/SKILL.md`).
