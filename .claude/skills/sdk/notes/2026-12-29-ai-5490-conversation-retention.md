# Conversation retention policy (90d default)

`Policy` (`getAppPolicy`, `updateAppPolicy`, `getOrganizationPolicy`, `updateOrganizationPolicy`,
`getCustomerPolicy`, `updateCustomerPolicy`) has a new optional string field,
`conversation_retention`.

It controls how long the router keeps inactive conversations, turns, documents, calls, recordings,
requests, closed episodes, and inactive channel threads before deleting them in the background.
When neither the organization policy nor the app policy sets it, the uniform 90-day (`90d` /
`2160h`) default applies. Accepted values are `"none"` (disables automatic pruning) or a duration
in hours/days from `24h` to `1825d` (`3650d` in an enterprise organization policy). The shortest
finite value of the organization policy and the app policy applies; an app cannot weaken a finite
organization ceiling with `"none"`. User policies refuse it with a 400.

- Server SDKs (Go, Python, JavaScript, .NET, Ruby, Rust, PHP): regenerate from `openapi.yaml` so
  `Policy` includes `conversation_retention`. No new operation.
- Client SDKs (Swift, Kotlin, Dart): no change (policy endpoints are server-side only).
