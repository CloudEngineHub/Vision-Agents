# Errors

Read alongside [SKILL.md](SKILL.md).

## Make and check

- Return `error` last and a literal `nil` on success. Never return a typed nil pointer as an `error`: it is not `nil` to the caller. Check errors before using results that require success. For an `io.Reader`, consume any returned bytes first and preserve a bare `io.EOF` at the end of input.
- An internal error, which only the log shows: use a lowercase message with the package and operation. Omit "failed to" and trailing punctuation. Write `store: save voice binding: connection refused`. A message that a caller sees follows "Messages for a caller" below.
- Export a sentinel when callers need to recognize a condition, or a type when they need fields. Match with `errors.Is(err, ErrX)` or `errors.AsType[*XError](err)` (Go 1.26+, otherwise `errors.As`). Never compare a wrapped error with `==`, and never branch on error text (`strings.Contains(err.Error(), ...)`).

## Wrap

- In `acceleration/`, call `stack.Wrap` once where the failure occurs or an external call returns it (`internal/stack/stack.go`). Capture a sentinel's stack at the return site: `stack.Wrap(ErrNoVoice)`. Wrapping again is a no-op, so pass the error up unchanged from there.
- Pass errors up unchanged unless you can add useful context. Use `fmt.Errorf("store: save voice binding: %w", err)` when callers may inspect the cause. Translate private causes at package boundaries, e.g. `sql.ErrNoRows` to `store.ErrNoVoice`.
- Use `errors.Join` when multiple failures matter. An `errors.Is` match on one member does not classify the others.

## Handle and log

- Preserve the operation's error. A later `ctx.Err()` can mask a database failure. Stop quietly on caller cancellation. Report dependency deadlines that expire while the request is active. Retry only when safe and time remains.
- Log once where the outcome is decided. Never log an error and also return it. Use structured `slog` fields (`"error", err`) and redact sensitive values. Use error level when an operator must act and warn for degraded service. Explain discarded errors (`_ =`) in a comment.
- Give each goroutine an owner that checks the result of `group.Wait()` or reads its error channel. A worker that handles its own failure owns the log.

## HTTP

At the HTTP layer an error is translated, never wrapped: the caller gets a message we wrote, and the original error goes only to the log. `APIError.Error()` is its `Message`, so wrapping an internal error into one sends its text to the caller.

- Map recognized failures to an `APIError` with a caller-safe message (`invalidRequest`, `notFound`, `conflict`, `unavailable`, ... in `internal/api/apierror.go`, which wraps the constructors in `internal/api/apierr`; `unknownOr(err, store.ErrNoX, errUnknownX)` for a missing row). Its type sets the status. Use 404 only for a confirmed missing resource and 503 `unavailable` for temporary outages. A database or network failure is never a 404 or a 400.
- Return unexpected errors unchanged. Huma hands them to `answerFailure` (`internal/api/requestid.go`), which logs them through `withRequestLog` with their stack under `X-Request-Id` and answers a generic 500 `internal_error`. A route served by hand answers its own refusals with `writeError(w, apiError)` and every other error with `writeFailure(w, r, err)`.
- Keep internal error text out of responses: no `invalidRequest(err.Error())`, no `fmt.Sprintf("...: %v", err)` into a message. [Security rule 7](../security/go.md#7-secrets-stay-secret) tells which error text a caller can get. A store, vendor or network error carries hosts, ports, SQL, constraint names, URLs and bodies. With `CGO_ENABLED=0` a DNS failure names the cluster's DNS server, a `*net.OpError` names local and remote addresses, and a `*url.Error` names the method and full URL.
- An error kept for a later read (a job's error, a binding's error, a turn's error) is the `error` field of a resource. It holds a message for a caller, never the text of an internal error, and an `error_code` field next to it holds the code. The full text goes to the log.
- If streaming has started, signal failure through the protocol or end the stream. An error frame carries `error`, `code`, `error_type` and `doc_url`, with the values that the HTTP answer to the same failure has. A socket that closes because of a failure sends the error frame first, and the close reason is a short fixed text.

## Messages for a caller

These rules apply to the message of an `APIError`, the `error` of a socket error frame and the `error` field of a resource.

- Write one clause in ASD-STE100. Start with a lowercase letter. Do not put a period at the end.
- Start with the object and its ID. Then give its state: `the voice with ID "v_123" does not exist`. Do not omit the verb: `does not exist`, not `not found`.
- Write the names of fields as they are in the JSON: `agent_id`, not "the agent ID".
- Do not give internal details or the reason for the rule. Do not put a package prefix in the message: not `llm: ...`.
- You can add one short clause that tells what to do, if one action fixes the problem: `the campaign with ID "c_1" is not a draft: stop it first`. Do not make the code more complex to give this clause.
- Put each value in quotation marks (`%q`). Cut a value that the caller sent with `quote.Value` (`internal/quote`), which keeps at most `quote.Limit` (200) bytes. Never put a secret in a message: an API key, a token or the phone number of an end user.

Codes:

- These code rules are for new errors. An existing error keeps its code and status, because a change breaks clients. Change them only when the task says so.
- Each error that a caller sees has a code. A code tells the caller what to do, not where the error occurred. Each code has one status in all locations.
- An incorrect field, or an ID in the request body that refers to nothing: a 400 `validation_failed`. Do not make a code for each field. Huma adds the location and the value of each field to the message (`validation failed: must be after start_at (body.end_at: ...)`). So the message of `field.Invalid("field", "message", value)` tells only what is wrong with the value, for example `must be after start_at`. The router also puts each field in `exception_fields`: its path (`end_at`, `entries.2.sku`, `query.limit`) and one text to show at the field.
- A refusal about one field that is not `validation_failed` (`name_taken`, a refused region) also sets `exception_fields` with `WithExceptionFields`, so that a form can show the error at the field.
- A resource in the path that does not exist: a 404 `not_found`, for each resource. The message gives the resource and its ID. A 404 has no other code.
- A function that this deployment does not have: a 400 `not_configured`. A wrong state: a 409 `conflict`, or a 409 code of its own when the caller must do a specific action first (`campaign_locked`, `import_running`).
- Declare each code in `internal/errcode`: the code of an `APIError`, of a socket error frame and of a stored `error_code`. `TestA404HasOnlyTheCodeNotFound`, `TestACodeHasOneType` and `TestACodeIsDeclaredInErrcode` check the rules above.
- Give a new code an `Entry` in `internal/errcode/entries.go`. If no error response contains the code, set the status to 0. The description tells only what this error is and, if the caller can fix it, how. Each sentence must change what the caller knows about this error or what the caller does to fix it. Delete each other sentence. For a situation that all APIs have, use the name of the HTTP status (`Not found.`, `Internal server error.`). If no user of the API gets the code, add it to `ExcludedCodes`.
- A value that is the same as the value of an existing object keeps its own 409 code (`name_taken`, `limit_exists`).
- A short failure of a dependency, after which the same request can succeed: `unavailable`. Use a different code only if the client must try again in a different way.
- The envelope is `{"error": {"message", "type", "code", "doc_url"}}`, with string codes. Do not change it to the shape of the error of Stream Chat (a flat object, numeric codes). Only `exception_fields` copies Chat. The envelope can also have `context`, which holds the context of one code: `limit` (`tier_limit_reached`), `feature` (`not_configured`) and `uses` (the 409 of a connector delete). A new context of one code is a new field of `ErrorContext`. The description of the field states the code.
- A `not_configured` sets its feature: `notConfigured("telephony", message)`. `TestEveryNotConfiguredSetsAFeature` checks it.

The model and the end user of an agent are not our readers. A tool failure sends its own text to the model only if the error is `harness.Correctable`. For all other failures the model gets "the tool failed". Do not send the text of each error to the model.

## Panic and cleanup

- Reserve `panic` for broken invariants. Recover only where the work can safely end. In a deferred function in the same goroutine, capture `debug.Stack()` and report failure to the owner.
- Close resources on every path. Check `Flush`, `Close`, and `Commit` when success depends on them. If both writing and closing fail, preserve both errors with `errors.Join`. Check `rows.Err()` after SQL iteration.

## Tests

- Test the answer, not the call: assert the status, the `code` and that the body holds none of the cause's text. `TestADatabaseFailureIsAnsweredAsInternalWithNothingOfTheDatabase` (`internal/api/requestid_test.go`) runs a real store against an unreachable Postgres through the `served` harness. In a `RouterSuite`, the `failQueries` hook makes a query fail; a local `httptest` server stands in for a vendor that answers 500 with a body.
- Pair each such test with one showing a refusal the caller can correct still answers its 400 with its text.
