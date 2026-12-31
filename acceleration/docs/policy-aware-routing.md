# Policy-Aware Provider Routing & Private Cost Cards

This runbook documents how to configure, validate, roll out, reconcile, and roll back policy-aware provider account routing (`provider-accounts.yaml`) and private operator Cost Cards (`provider_cost_card_entries`).

## Concepts

- **Public capability catalog (`router.yaml`)**: declares models, shortcuts, and capabilities. Models may bind to a serving profile via `profiles: <name>` instead of hardcoding one account/key per vendor.
- **Private deployment overlay (`provider-accounts.yaml`)**: declares non-secret provider account metadata (credential env var references, workload-identity `project_env`, `allowed_uses`, `handling`, `evidence_expires_at`, `revoked`, `invoice_account_ref`, `cost_card`) and reusable `profiles`. Supplied via `ROUTER_PROVIDER_ACCOUNTS_FILE` or `ROUTER_PROVIDER_ACCOUNTS_YAML` (mutually exclusive).
- **Compiled bindings (`bnd_<hash12>`)**: opaque per-route targets compiled at startup. Every outbound attempt, retry, hedge, and fallback pins its exact `BindingID` and enforces single-binding policy conjunction (`EvaluateBinding`).
- **Private Cost Cards (`provider_cost_card_entries`)**: separate from customer sell prices (`price_list_entries`). Changing vendor cost rates never regenerates customer sell prices or SKUs.
- **Privacy-policy pricing (`price_attributes`)**: when a vendor charges more for a privacy or regional-residency tier on the same `(modality, provider, model, region)` (for example OpenAI US regional data residency on `us.api.openai.com` at +10%, or Anthropic US-only inference `inference_geo=us` at +10%), declare customer-safe `price_attributes` on the profile, region, route, or mode (e.g., `price_attributes: {data_residency: us}`). Those attributes flow into `Quote`, `Reserve`, customer `SKU`, `requests.attributes`, and private `CostItem` lookups. Private keys (`account_id`, `binding_id`, `cost_card`, `invoice_account_ref`, etc.) are rejected at load time.

## Safe Rollout Sequence

1. **Provision Rocky secrets first (primary env vars)**
   - Dedicated HIPAA accounts (e.g., `OPENAI_API_KEY_HIPAA_US`) **never** declare `legacy_api_key_env` and fail closed if unset or malformed.
   - General accounts may declare `legacy_api_key_env` during migration. Once the primary env var (or numbered `NAME_<n>`) is present, it wins exclusively without merging legacy keys; setting a primary var to blank/whitespace fails closed (`ErrEmptyPrimaryPool`).

2. **Lint and validate before deploying**
   ```bash
   router accounts check --file /path/to/provider-accounts.yaml --routing /path/to/router.yaml [--prices /path/to/prices.json] [--cost-cards /path/to/cost-cards.yaml]
   ```
   - Prints redacted status (`ACCOUNT`, `PROVIDER`, `AUTH`, `SOURCE_ENV`, `KEYS`, `LEGACY_ALIAS`, `READY`, `ISSUE`). Never prints secret values.
   - Exits non-zero on missing credentials, expired authorization evidence, revoked accounts referenced by active routes, unpriced bindings, missing private cost cards, or **negative margin** where a binding's vendor cost exceeds its matched customer sell price.

3. **Run in `shadow` mode**
   - Set `ROUTER_PROVIDER_ACCOUNTS_MODE=shadow`.
   - Compares legacy selection vs policy-routed selection on metadata only (zero extra upstream calls, zero extra usage rows).
   - Watch Prometheus metrics:
     - `router_policy_routing_decisions_total{modality, mode, outcome, reason}`
     - `router_policy_routing_shadow_divergence_total{modality, purpose}`
     - `router_policy_routing_legacy_alias_bindings{modality, provider}`
     - `router_policy_routing_cost_card_events_total{modality, status}`

4. **Canary `enforce` by app, region, or operation**
   - Keep `ROUTER_PROVIDER_ACCOUNTS_MODE=shadow` (or `enforce`) and narrow with:
     - `ROUTER_PROVIDER_ACCOUNTS_ENFORCE_APPS=app-canary-1,app-canary-2`
     - `ROUTER_PROVIDER_ACCOUNTS_ENFORCE_REGIONS=us`
     - `ROUTER_PROVIDER_ACCOUNTS_ENFORCE_OPERATIONS=llm.generate`

5. **Full `enforce` & finance reconciliation**
   - Set `ROUTER_PROVIDER_ACCOUNTS_MODE=enforce` and clear scope filters once canary metrics and logs are clean.
   - Reconcile operator vendor costs and absorbed retries via the manage-only usage report:
     ```bash
     curl -H "X-Manage-Key: $USAGE_MANAGE_KEY" \
          -H "X-Stream-Actor-Id: finance-reconcile" \
          "$USAGE_URL/v1/reports/cost-days?from=2026-12-01&to=2026-12-31"
     ```
   - `/v1/reports/usage-days` remains unchanged for customer billing views.

## Rollback

- **Immediate runtime rollback**: set `ROUTER_PROVIDER_ACCOUNTS_MODE=legacy` (or unset `ROUTER_PROVIDER_ACCOUNTS_FILE` / `ROUTER_PROVIDER_ACCOUNTS_YAML` for models still on legacy config).
- **Schema & event compatibility**: all Postgres migrations (`provider_cost_card_entries`, `requests`, `usage_events`) are strictly expand-only with `NOT NULL DEFAULT ''`, and all new `usage.Event` JSON fields use `omitempty`, so older router and usage-service binaries remain compatible during rollback.
