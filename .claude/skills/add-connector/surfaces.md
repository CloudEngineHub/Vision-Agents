# The CLI, the dashboard and the docs

A person sets up a connector through the CLI or the dashboard, not the API. Both draw a
connector from the catalog (`GET /v1/agents/connectors`), so most manifest changes need no UI
code. These do.

## The CLI (GetStream/cli)

- **A new built-in: one small PR that adds its id** to `builtins` in
  `internal/agents/connectorrc/builtin.go`. Without it, `connectors add <id>` treats the id as
  the custom connector `custom_<id>`. The CLI's CI checks the list against this repository's
  manifests (`TestBuiltin_ListsEveryManifest`), so a missing id fails the next CLI PR.
- **A changed router error message.** The CLI turns some router messages into hints by
  matching their text. Before you change the text of a connector or connection error,
  `git grep` the CLI for it, and change the hint and its test in the same pass.
- **A new value a person must enter** (an input, a client field): check that
  `connections create --input` or `connectors client set` takes it, and that the CLI prints
  every URL the person must give the provider (redirect URI, the OAuth client's `events_url`). If the connector
  uses `provider_app` events URLs, `scopes.narrowable`, or in-place OAuth reconnect, check
  whether the CLI supports each feature natively or still requires `getstream agents api`.
  File a follow-up ticket when a gap affects the new connector.
- Follow the `cli` skill. CLI PRs go to `main`.

## The dashboard (GetStream/volt-dashboard)

- **A new built-in: its logo.** Add the file to `public/connectors/` and the id to
  `src/components/dashboard/agents/connectors/logos.ts`. Without it the card shows the
  connector's first letter.
- **A new manifest field that changes what a person does** (who may own a connection, whether
  the app must bring its own client): the dashboard must decide from the same catalog field
  as the router, not from the connector's id or another field.
- **The setup, dialogs and banners:** check that `setup` steps, `inputs` labels and
  descriptions, `provider_app` callback URLs (if used), `owners` restrictions in Connect and
  Binding dialogs, `sensitive` binding behaviour, and `outdated`/`broken` banners all render
  and match the router's rules. When the app has no OAuth client of its own, check that
  Connect asks for one and says where to get it.
- Follow the `dashboard` skill.

## The same operations in both

Each operation a person needs works in the CLI and in the dashboard: set the client, create a
connection, consent, list tools, bind, reconnect or replace, delete. A connection made in one
must be inspectable, bindable and removable in the other. If the connector adds new binding
options, check `agent.yaml` sync parity too. When one interface cannot do an operation, write
it in the PR with the reason and file a follow-up ticket if it is a bug rather than an
intended difference.

## The docs (getstream.io)

Follow the `docs` skill, and check against `origin/main` of `getstream.io`. Check every
connector page the change touches under `content/docs/agents/connectors/`: `catalog.md`,
`sign-in.md` (auth mode, scopes, `inputs`, `sensitive`, CIMD/DCR), `choosing-tools.md`
(`agent.yaml` keys), and the channel page for a channel. Write the scopes it asks for, what
it can and cannot do, and what to check when it fails. Show only CLI commands and server SDK
calls, never raw HTTP. Run the documented CLI commands against staging or prod, write only
what the live check (`verification.md`) showed, and merge the docs after it.
