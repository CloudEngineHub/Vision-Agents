# internal/api/apierr

This package holds `APIError`, the failure the API answers a request with, and the `{"error": ...}` envelope it is sent in. It also holds the functions that build one (`InvalidRequest`, `NotFound`) and shared failures such as `ErrUnknownSession`. `Of` returns the `APIError` a value answers with. The value can be an `APIError` or a type that embeds one.

Every command below runs from `acceleration/`.

## Rules

- **Inside the repo, this package imports only `internal/api/schema`, `internal/api/validation/field` and `internal/errcode`.** `BodyFieldRefused` uses `field`, which imports only `internal/quote`, so no cycle can form. Check it with `go list -f '{{join .Imports "\n"}}' ./internal/api/apierr | grep Vision-Agents`, which must print those three packages and nothing else.
- **Code that must also find a type that embeds an `APIError` calls `Of`.** `errors.AsType[APIError]` finds a wrapped `APIError`, but not a type that embeds one. `Of` finds the embedding type, but not a wrapped error. Do not declare an interface with the method `apiError()` outside this package: it compiles, but no `APIError` implements it, because Go treats an unexported method as a different one in each package. Check it with `grep -rlE '\bapiError\(\)' --include='*.go' .`, which must print `./internal/api/apierr/apierr.go` and nothing else.
- **Add a code only for a failure that the caller handles in a different way.** Each code has one status. The rules are in "Messages for a caller" in `.claude/skills/go/errors.md`.
- **Declare each code in `internal/errcode`.** Give it a short alias name in `internal/api/apierror.go`. A 404 has only the code `not_found`, and `TestA404HasOnlyTheCodeNotFound` checks it. `TestACodeHasOneType` checks that each code has one status. `TestACodeIsDeclaredInErrcode` checks that each code of an `APIError` is in `internal/errcode`.
- **Give each code an entry in `internal/errcode/entries.go`.** If no user of the API gets a code, add the code to `ExcludedCodes`. The docs page of the error codes is made from the entries.

## Tests

`go test ./internal/api/apierr`. Testify suites, no mocks (`.claude/skills/go-testing/SKILL.md`).
