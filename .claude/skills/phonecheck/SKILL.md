---
name: phonecheck
description: Test inbound or outbound phone calls through a local or remote router. Asks what to test, sets up numbers, hooks and the person side, places the calls with phonecheck, reports where each hop ran (agent SFU, router address, Stream SIP host, SFUs used, person side) and how long it took, then puts everything back. Use when asked to test phone calls, run a phone call check, see which servers a call used, test call latency sites, or explain a phonecheck run.
---

# Test phone calls with phonecheck

`acceleration/cmd/phonecheck` places a test call and logs where each hop ran. It only logs; no
pass or fail. `acceleration/cmd/phonecheck/README.md` has the flags and setup details. This
skill asks what to test, sets it up, runs, reports and puts things back.

## Rules for every step

- **Main session only.** The wizard (every question and the Approve) runs in the main session
  with the human, never in a sub-agent. If this skill is invoked inside a sub-agent, stop and
  say the wizard must run in the main session. Sub-agents only read logs and write the
  per-call report.
- **Long processes run in the background.** Start the router, the tunnel and each phonecheck run
  with the Bash tool's `run_in_background`, as
  `bash -c 'set -o pipefail; … 2>&1 | tee -a <scratchpad>/<name>.log'`, so the output shows in
  the Claude Code shell panel and is kept in its own log in the scratchpad:
  `<scratchpad>/router.log`, `<scratchpad>/tunnel.log`, `<scratchpad>/phonecheck-<n>.log`.
  `pipefail` keeps the process's own exit status, not `tee`'s. The background task's process is
  the `bash -c` wrapper, not the process inside it: record and stop the inner one as each step
  says. Right after starting one, print
  its log's full path, so the human can `tail -f` it or ask questions while the call runs. The
  main session stays free to answer.
- **Shell.** The user's shell is fish. Run every snippet as `bash -c '…'`. Shell variables do not
  last between tool calls: write literal values (env file path, router address, customer id,
  numbers, ids) into each command.
- **Env.** No code here loads a `.env`. Ask for its path (default: the repository root's
  `.env`) and load it in every command: `bash -c 'set -a; . <env file>; set +a; <command>'`.
  `go run` commands run from `acceleration/`.
- **Never print secrets.** Check env by name only. Keep credentials out of process args: pass
  them to curl on stdin with `-K -`, for example
  `printf 'user = "%s:%s"\n' "$TWILIO_PERSON_ACCOUNT_SID" "$TWILIO_PERSON_AUTH_TOKEN" | curl -sS -K - …`
  or `printf 'header = "Authorization: Bearer %s"\n' "$TELNYX_PERSON_API_KEY" | curl -sS -K - …`.
  Pipe every reply through `jq` and keep only the fields named here.
- **Voice URLs: classify, never print.** A vendor's voice URL or connection setting can embed a
  password: the voice URL of a router number attached before the router's call webhook existed
  holds the Stream SIP trunk's. Never print a voice URL; keep one only after the credential check in "Voice URLs" below passes.
- **Encode numbers.** A `+` in a query must be encoded: `curl -G --data-urlencode 'PhoneNumber=+15550100002'`,
  and the same for Telnyx `filter[…]` keys. In a router path it stays as is.
- **Ask with AskUserQuestion,** one step at a time, defaults first. Accept several answers at once.
- **State file.** `<scratchpad>/phonecheck-state.md`. Write a line right after each change, and
  before a change write the values needed to undo it: vendor, number, vendor id, old voice URL
  and method (person numbers only, and only as "Voice URLs" allows), old `connection_id`,
  tunnel URL, hooks added, router, usage service and tunnel process ids. A section "bought this run" lists
  numbers the skill bought. No secrets in it. Cleanup reads it.
- **Never touch a number the skill did not buy.** It attaches and releases only numbers listed
  under "bought this run". An existing number is used as it is. The one exception is the
  standing test numbers A, B and C (see "Standing test numbers"): the changes listed there may be
  made, and each one is written to the state file before it is made, so cleanup undoes it, except
  A's voice URL.

## Voice URLs

Write `<scratchpad>/voice.jq` once:

```jq
def risky: (. // "") | ascii_downcase | test("sip(:|%3a)|dial|@|%40|\\?.*(token|key|secret|password|auth)");
def kind: (. // "") as $u | ($u | ascii_downcase) as $l
  | if $u == "" then "empty"
    elif ($l | test("sip(:|%3a)")) then "attached (points at Stream SIP)"
    elif ($l | test("twimlets\\.com/echo")) and ($u | risky | not)
      then "test script (echo twimlet without <Dial>)"
    else "other" end;
```

To look at a number, print only the class: `jq -L <scratchpad> 'include "voice"; … | (.voice_url | kind)'`.
Only before changing a person number, save its old value straight into the state file, never
to the screen. The check refuses a value with `sip:`, `<Dial>` or `@` in it, or a query string naming a
token, key, secret, password or auth:

```bash
… | jq -L <scratchpad> -r 'include "voice"; .incoming_phone_numbers[0] | if (.voice_url | risky) then error("holds SIP credentials or a <Dial>") else "twilio <n> sid=\(.sid) old_voice_url=\(.voice_url // "") old_method=\(.voice_method)" end' >> <scratchpad>/phonecheck-state.md
```

Telnyx: the same on `.data` of `GET /v2/texml_applications/<id>`. If the check fails, do not
change that number: tell the human why and skip its runs.

## Router numbers: the router's API

Every router number step goes through the router's HTTP API, the way a customer does it. Never
the `phone` CLI for numbers. Write `<scratchpad>/router-auth.py` once:

```python
import base64, hashlib, hmac, json, os, sys, time

b64 = lambda raw: base64.urlsafe_b64encode(raw).rstrip(b"=").decode()
if len(sys.argv) > 1:  # local router in noauth (DEVELOPMENT=true): unsigned JWT with alg unset
    head = b64(b'{"typ":"JWT"}')
    claims = b64(json.dumps({"kind": "server", "app_id": sys.argv[1], "organization_id": "local-org"}).encode())
    print(f'header = "Authorization: Bearer {head}.{claims}."')
    sys.exit()
now = int(time.time())
head = b64(b'{"alg":"HS256","typ":"JWT"}')
claims = b64(json.dumps({"kind": "server", "iat": now, "exp": now + 600}).encode())
key = os.environ["STREAM_API_SECRET"].encode()
sig = b64(hmac.new(key, f"{head}.{claims}".encode(), hashlib.sha256).digest())
print(f'header = "Authorization: Bearer {head}.{claims}.{sig}"')
```

It prints curl config, so nothing secret is in an arg. Local: pass the customer id. Remote
(pass `?api_key=$STREAM_API_KEY` on the URL): no argument; it signs a 10-minute HS256 server JWT
with `STREAM_API_SECRET`, and the customer is the app `STREAM_API_KEY` belongs to. Every call, with
`<auth>` the customer id or nothing:

```bash
bash -c 'set -a; . <env file>; set +a; python3 -I <scratchpad>/router-auth.py <auth> | curl -sS --fail-with-body -K - http://localhost:8080/v1/phone/numbers | jq "if (.error? // null) then .error | {code, message} else [.[] | {e164, vendor, stream_trunk_id}] end"'
```

| Step | Request | Keep |
|---|---|---|
| list | `GET /v1/phone/numbers` | `[].e164`, `.vendor`, `.stream_trunk_id` (present = attached) |
| search | `GET /v1/phone/numbers/available?vendor=<twilio\|telnyx>&country=US&features=voice&limit=3` | `.numbers[].e164`, `.vendor`, `.monthly_cost_micros`; `.skipped` |
| buy | `POST /v1/phone/numbers` with `-H 'Content-Type: application/json' -d '{"vendor":"<v>","e164":"<n>","country":"US","tags":{"purpose":"phonecheck"}}'` | `.e164`, `.vendor`, `.monthly_cost_micros` |
| attach | `-X POST /v1/phone/numbers/<n>/attach` with `-H 'Content-Type: application/json' -d '{}'` | `.trunk_id`, `.sip_uri` |
| release | `-X DELETE /v1/phone/numbers/<n>` with `-o /dev/null -w '%{http_code}\n'`, no `jq` | `204` |
| remove agent | `-X DELETE /v1/phone/numbers/<n>/agent` with `-o /dev/null -w '%{http_code}\n'`, no `jq`. Do not drop `/agent`: without it this is release | `204` |
| set agent | `-X PUT /v1/phone/numbers/<n>/agent` with `-H 'Content-Type: application/json' -d '{"agent":"<agent name>"}'` | `.e164` |

`monthly_cost_micros` is millionths of a dollar. An error is `{"error":{…}}`: keep
`.error.code`, `.error.message`, as above.

## Standing test numbers (dev Twilio account)

The dev Twilio account (`TWILIO_ACCOUNT_SID` in the repository root's `.env`) keeps three US
numbers for phone tests. Here, in commits and in reports, write a number as its last 4 digits
only, and never write a number's SID.

A and C are router numbers: they work only on the router whose database bought them. Ask the
human whether the router under test is that one. If it is not, a Twilio test buys its own agent
number for the run (section 1, step 6) and releases it at cleanup, as for any number "bought
this run". B is a plain Twilio number that no router knows, so it works as the person number on
any router. Beyond that agent number, buy a Twilio number only when the human asks for one,
through Approve.

**Account guard.** The test account's SID is `AC…adf24d`. Before any Twilio step, run this
command. It compares the last 6 characters of the `.env` value with that mask and prints only
the mask:

```bash
bash -c 'set -a; . <env file>; set +a; m="AC…${TWILIO_ACCOUNT_SID: -6}"; echo "$m"; [ "$m" = "AC…adf24d" ] || { echo "WARNING: TWILIO_ACCOUNT_SID is not the test account; stop"; exit 1; }'
```

If it differs, stop and warn the human: that `.env` is not the test account, and the numbers
below are not in it.

A test that uses B also needs phonecheck's Twilio person side in the test account, since B is
there. Run the same check on `TWILIO_PERSON_ACCOUNT_SID`, and stop the same way if it differs or
is not set:

```bash
bash -c 'set -a; . <env file>; set +a; m="AC…${TWILIO_PERSON_ACCOUNT_SID: -6}"; echo "$m"; [ "$m" = "AC…adf24d" ] && [ -n "$TWILIO_PERSON_AUTH_TOKEN" ] || { echo "WARNING: the Twilio person account is not the test account; set TWILIO_PERSON_ACCOUNT_SID and TWILIO_PERSON_AUTH_TOKEN to it; stop"; exit 1; }'
```

**Full number and SID.** After the guard passes, read them from the account: list its numbers
and match the last 4 digits. The command appends the match to the state file and prints only
how many numbers matched, so neither value reaches the screen. Run it once for each number,
with `<last 4>` its last 4 digits:

```bash
bash -c 'set -o pipefail; set -a; . <env file>; set +a; printf "user = \"%s:%s\"\n" "$TWILIO_ACCOUNT_SID" "$TWILIO_AUTH_TOKEN" | curl -sS --fail-with-body -K - "https://api.twilio.com/2010-04-01/Accounts/$TWILIO_ACCOUNT_SID/IncomingPhoneNumbers.json?PageSize=1000" | jq -r --arg l4 <last 4> ".incoming_phone_numbers[] | select(.phone_number | endswith(\$l4)) | \"standing \(\$l4): \(.phone_number) \(.sid)\"" | tee -a <scratchpad>/phonecheck-state.md | wc -l'
```

It prints `1`. Any other count means the account changed: stop and tell the human. A failed
request makes the command exit non-zero: that is an API error, not a missing number.

| Number | Role | Set up | What may change, and how to restore it |
|---|---|---|---|
| …3363 (A) | Agent number. Inbound and outbound tests, transfer to a SIP address, caller keys | Bought through one router for the test Stream app, and attached there: calls go to the agent `phonecheck`. Its voice URL is the router's `/v1/phone/hooks/twilio` on the public URL of the router that set it last | Never release it. To put the agent back: `getstream agents numbers connect <A> --agent phonecheck` |
| …6581 (B) | Person number. Outbound tests call it | Bought through a router, then removed from that router's database, so no router lists it and phonecheck accepts it. Its voice URL (GET) is the echo twimlet in the phonecheck README's section 4 (`acceleration/cmd/phonecheck/README.md`), "README §4" below: `<Say>` one line, `<Pause length="20">`, `<Hangup/>` | Its `Pause` length, to match `-talk` (README §4). Write the old voice URL in the state file first, as "Voice URLs" says; cleanup sets README §4's URL back with `VoiceMethod=GET` (`POST …/IncomingPhoneNumbers/<sid>.json`) |
| …4460 (C) | Own-trunk number. Inbound calls on the caller's own SIP trunk | Bought through the same router as A, not attached. Voice URL empty: reserved for a TwiML `<Dial><Sip>` with a password to a Stream SIP trunk | Set only by the own-trunk test. Keep the password out of the repository and out of reports. Restore: empty. In the "Standing SIP trunk" test, C is also added to a SIP trunk of a test app on an isolated router. There, restore by releasing C from that app only, as that section says |

Rules for these numbers:

- The skill does not know the test Stream app's id. Where a step needs it, ask the human, and
  write the answer in the state file for the run.
- They are not "bought this run". Never release them, and never attach C. One exception: at the
  cleanup of "Standing SIP trunk", C is released from the test app on the isolated router, only
  after `ListPhoneNumbers` there shows C with the vendor `sip_trunk`. That does not release C at
  Twilio.
- Never buy B through a router again, and never add it to a router's numbers: phonecheck refuses
  a person number that the router lists for the customer.
- The person side of a Twilio test is B. Its voice URL is already README §4's script with
  `Pause length="20"`, so with the default `-talk 20s` step 4 of "Do" changes nothing on it.
- The rules on A below hold only on the router whose database holds A. On any other router, A
  is unknown: calls to it are hung up, and `getstream agents call --from <A>` finds no number.
  There, buy an agent number for the run (section 1, step 6) and use it in place of A in the
  recipe and in the rules about attaching and disconnecting. Release it at cleanup, as for any
  number bought this run.
- A has an agent, and the router answers a number with an agent itself: it never sends that
  call to phonecheck's worker. So an inbound phonecheck test on A first removes A's agent with
  "remove agent" (see "Router numbers: the router's API"; A stays attached). Write that and the
  agent's name (`phonecheck`) in the state file before, and cleanup sets the agent back with
  "set agent".
- Only one number of the customer may be attached for an inbound test (see 1.5). A is that
  number; an inbound test on another number needs A's calls stopped first
  (`getstream agents numbers disconnect <A>`). Write that in the state file before, and cleanup
  connects A again (`getstream agents numbers connect <A> --agent phonecheck`).
- To take A's calls on your local router, start your own public tunnel to the router, set
  `ROUTER_PUBLIC_URL` to the tunnel URL, then set A's voice URL to
  `<tunnel URL>/v1/phone/hooks/twilio` with `VoiceMethod=POST`. Write A's old voice URL class in
  the state file first, as "Voice URLs" says. Cleanup does not restore it: it only shows the
  class in the report, and A's voice URL stays on your tunnel.
- Calls from A fail on a router that stores the Stream trunk without its password: Stream answers
  Twilio's `<Dial><Sip>` with a 401 and the call ends at once.
- No hosted router serves A. After a test, leave A's voice URL as it is: the next tester on the
  router that holds A points it at their own tunnel.

### Standing SIP trunk (dev Twilio account)

The dev Twilio account also keeps one Elastic SIP trunk. Use it to test calls out through a
customer's own SIP trunk. In that test, C is a number on a SIP trunk of the test app. The router
sends the call from C to the Twilio trunk, and Twilio sends it on to B. In reports, write only
the masked ids below.

| What | Value |
|---|---|
| Trunk | `TK…4895`. No number is on it. |
| Credential list | `CL…3305`. It is on the trunk's termination and has one credential. |
| Termination address | The trunk's `domain_name`, `<name>.pstn.twilio.com`. Read it from the Twilio API. |
| User name and password | Ask the human. They are not in the repository, and Twilio does not show the password again. |

The router that bought C lists C as a Twilio number of the test app. An app can hold a number
only once, so on that router `AddTrunkNumber` answers 409. A release of C on that router also
releases C at Twilio for good. So use a router that does not list C: a second, isolated local
stack with its own empty database and Redis (`docker compose -p <name>` with its own ports, as
DEVELOPMENT.md says), on the same Stream app. Set up the CLI for that router as "Twilio and the
CLI on a local router" says, with two changes: make the local key with `ROUTER_POSTGRES_DSN`
pointed at the isolated stack's Postgres port (`POSTGRES_PUBLISH_PORT`), not the default one,
and use the stack's router port in `agents_base`. A key in the default database gets a 401 from
the isolated router.

This places one billed call: Twilio's termination minutes, B's inbound leg and the session. It
also adds C to an app and stores the trunk's password in that app. Show both and wait for the
human's yes, as Approve says, before any step below. Write each change in the state file before
you make it, as "Rules for every step" says.

1. Ask the human for the trunk's user name and password. Write them to a file of mode 0600 in
   the scratchpad. Write the file's path in the state file first. Never print them, and never put
   the password in a URL or in an argument.
2. Start the isolated stack. Write its `-p <name>` in the state file first.
3. After the account guard passes, read the termination address, with the Twilio credentials
   from `.env` on stdin as in "Full number and SID":
   `bash -c 'set -o pipefail; set -a; . <env file>; set +a; printf "user = \"%s:%s\"\n" "$TWILIO_ACCOUNT_SID" "$TWILIO_AUTH_TOKEN" | curl -sS --fail-with-body -K - https://trunking.twilio.com/v1/Trunks | jq -r ".trunks[] | select(.sid | endswith(\"4895\")) | .domain_name"'`.
   If it prints nothing, stop and tell the human.
4. Create a SIP trunk in the test app. This is the app's own SIP trunk, not the Twilio one. Build
   the request body in a second 0600 file from the user name and password in the first file, and
   print neither: `{"name": "...", "host": "<domain_name>", "port": 5060, "transport": "tcp",
   "username": "...", "password": "..."}`. Write "app SIP trunk" in the state file, run
   `getstream agents api CreateSipTrunk --request @<file>`, then delete that file. Write the `id`
   of the reply in the state file: it is the `<trunk id>` of the next steps.
5. Write "C on the app's SIP trunk" in the state file, then add C to that trunk:
   `getstream agents api AddTrunkNumber --id <trunk id> --request '{"e164": "<C>", "country": "US"}'`.
   The reply must say `"vendor": "sip_trunk"`. If it is a 409, this router lists C already: stop
   and do not release C. Then do the cleanup below.
6. Place the call: `getstream agents call <B> --from <C> --agent <agent> --wait`. Twilio accepts
   C as the caller ID, because C is a number of the same account. Place one call only. If it
   fails, stop and do not call again.

Rules for the trunk:

- Never put C, or any other number, on the Twilio trunk. That changes where Twilio sends the
  calls to the number.
- Never change or delete the Twilio trunk `TK…4895` or its credential list `CL…3305`, also not at
  cleanup.
- At cleanup, on the isolated router, in this order:
  1. `getstream agents api ListPhoneNumbers`. Only if it shows C with the vendor `sip_trunk`,
     release C from the test app: `getstream agents api ReleasePhoneNumber --e164 <C>`. Releasing
     C from the app does not release it at Twilio: C stays a number of the account. If C shows
     any other vendor, do not release it, and tell the human.
  2. Delete the app's SIP trunk: `getstream agents api DeleteSipTrunk --id <trunk id>`. Do this
     after step 1: a trunk that still has numbers is refused with a 409.
  3. Only if steps 1 and 2 worked: stop the isolated stack and remove its data:
     `docker compose -p <name> down -v`, with the same `-p <name>`. Never run it without `-p`: the
     default project holds the local data. If step 1 or 2 failed, stop, keep the stack running and
     tell the human: the release also takes down C's Stream trunk and rule, and only this
     database knows them.
     The CLI's local key is in this database and goes with it: delete the key file, and do not
     run `keys revoke` for it.
  4. Delete the 0600 files.

### Recipe: end a running call with the CLI

This places one billed call, and its setup adds an app-wide hook. Show both and wait for the
human's yes, as Approve says, before any step below.

One call from A to B, ended with `getstream agents calls end`. A works only on the router whose
database holds it; on another router, use the agent number bought for the run (section 1, step 6)
in place of A. Run the router behind your own public tunnel with `ROUTER_PUBLIC_URL` set to it,
point the Stream app's call hook at the tunnel as "Do" step 1 does
(`go run ./cmd/phone hooks -url <tunnel URL>`, with the `.env`'s own `STREAM_API_KEY` and
`STREAM_API_SECRET`, not the local key the CLI uses), and set up the CLI as "Twilio and the CLI on a local router" says. A's voice URL plays no part:
an outbound call carries its own TwiML. The hook is app-wide: while it is up, the local router
also gets the app's other call events. Write it in the state file; cleanup step 2 removes it.

`getstream agents call` (with `--from` and `--wait`), `getstream agents calls`,
`getstream agents calls end`, `getstream agents numbers connect` and
`getstream agents numbers disconnect` are in the CLI from v1.29.0.

1. `getstream agents call <B> --from <A> --agent phonecheck`. It prints the session id.
2. Wait until Twilio shows B's inbound leg `in-progress`:
   `GET …/Calls.json` with `To=<B>` (keep `.calls[] | {direction, status, duration}`).
3. `getstream agents calls --running`: the session shows as running.
4. `getstream agents calls end <session>`.
5. Check: Twilio's legs for that call are `completed` with a short `duration`, and
   `getstream agents calls` no longer shows the session as running.

Place one call only. If a step fails, stop, keep the outputs, and do not call again.

## Twilio and the CLI on a local router

- When the router has a usage service (`ROUTER_USAGE_URL` set, as `compose.yaml` does), it
  sells a number only when that service runs and the organization has credit that is not trial
  credit. Trial credit cannot buy numbers. Without `ROUTER_USAGE_URL`, the router books nothing
  and the purchase goes ahead.
- Before you start the usage service, check that nothing listens on `:8070`:
  `lsof -nP -iTCP:8070 -sTCP:LISTEN`. If something does (for example the compose stack's own
  usage service), show it and ask; never record or stop that process. Otherwise start it in the
  background, as the router is started:
  `bash -c 'set -o pipefail; set -a; . <env file>; set +a; cd acceleration && go run ./cmd/usage 2>&1 | tee -a <scratchpad>/usage.log'`.
  Once it listens, write its process id (`lsof -tiTCP:8070 -sTCP:LISTEN`) to the state file;
  cleanup stops only that process. It listens on `:8070` and needs a `usage` database in the local Postgres. It reads `USAGE_POSTGRES_DSN` and
  `USAGE_INGEST_TOKEN` (the router's `ROUTER_USAGE_TOKEN` must match it), and its management
  API answers 404 unless `USAGE_MANAGE_KEY` is set.
- To add credit to a local organization, call the usage service's management API:
  `POST /v1/manage/accounts/<organization id>/credits`, with the headers `X-Manage-Key`,
  `X-Stream-Actor-Id` and `Idempotency-Key`, and the body `{"kind":"grant","amount_micros":…}`.
  The organization id is the first line `router keys create` prints (`organization  <id>`). Read
  only that line, after you make the local key (below): `sed -n 1p <scratchpad>/local-key.txt`,
  since the same file holds the secret. Grant a few times the
  `monthly_cost_micros` that the `search` request in "Router numbers: the router's API" returns
  (`getstream agents numbers search` shows it as PRICE): the router books more than that price when
  it buys.
- To drive a local router with the `getstream` CLI, run the router with
  `ROUTER_AUTH_MODE=api_key`.
- Make a local key for the app, with the app id the human gave (see the state file). The command
  prints the key and the secret once, so send its output straight to a file with mode 0600:
  `bash -c 'set -a; . <env file>; set +a; cd acceleration && umask 077 && go run ./cmd/router keys create --app-id <app id> > <scratchpad>/local-key.txt'`.
  Read the key and the secret from that file into the environment, and never print them. Write
  the file's path in the state file: cleanup deletes it.
- In this mode the wizard's own requests to the router use `router-auth.py` with no argument
  (an HS256 token) and `?api_key=$STREAM_API_KEY` on the URL, with `STREAM_API_KEY` and
  `STREAM_API_SECRET` set to the local key and secret. A noauth token is refused.
- Give the CLI its own config. Set `agents_base: http://appkey@localhost:8080` in its
  `.stream/config.yaml` (under a `HOME` of its own), and set `STREAM_API_KEY` and
  `STREAM_API_SECRET` in its environment.
- Today the CLI does not work with the router's local modes. It sends the key in an `api_key`
  header, and the router reads only `?api_key=`. The CLI's server token has `"server": true` and
  no `"kind": "server"`, so the router treats the CLI as a client and answers 403
  `server_side_only`. Until the CLI is fixed, build it from source with a local patch: send the
  key as the `api_key` query parameter as well, and add `"kind": "server"` to the claims of its
  server token. Never commit that patch.

## 1. Ask and look

Nothing here costs money or changes a vendor or Stream account. Starting a local router writes
to its database (migrations, and the router's own background work).

1. **Router.** Local (default) or remote. *Remote:* ask the URL. phonecheck checks it answers and
   keeps logs, and refuses it otherwise. It must already receive the Stream app's call webhook.
2. **Env names** (only the chosen vendors' matter):

   ```bash
   bash -c 'set -a; . <env file>; set +a; for k in STREAM_API_KEY STREAM_API_SECRET ROUTER_POSTGRES_DSN ROUTER_DEV_KEK TWILIO_PERSON_ACCOUNT_SID TWILIO_PERSON_AUTH_TOKEN TELNYX_PERSON_API_KEY TELNYX_PERSON_ACCOUNT_SID TELNYX_PERSON_CONNECTION_ID TWILIO_ACCOUNT_SID TWILIO_AUTH_TOKEN TELNYX_API_KEY TELNYX_CONNECTION_ID TELNYX_PUBLIC_KEY TWILIO_WEBHOOK_AUTH_TOKEN; do [ -n "${!k}" ] && echo "ok       $k" || echo "MISSING  $k"; done'
   ```

   Remote needs only the Stream keys and the person's. Local also needs `ROUTER_POSTGRES_DSN`
   (the `call_sites` row), the router's vendor keys, and `ROUTER_DEV_KEK` to attach a Telnyx
   or Twilio number. Attaching a Twilio number also needs `TWILIO_WEBHOOK_AUTH_TOKEN` and the
   router started with `ROUTER_PUBLIC_URL=<tunnel URL>`: the number's voice URL is the router's
   `/v1/phone/hooks/twilio` there. The `*_PERSON_*` account may be the router's (`TWILIO_PERSON_ACCOUNT_SID=$TWILIO_ACCOUNT_SID`
   in `.env`, after the router's lines). See README §3.
3. **Local router.** Check nothing listens: `lsof -nP -iTCP:8080 -sTCP:LISTEN`; if something
   does, show it and ask. Starting it runs migrations, binds :8080 and may start background
   work that writes rows or calls models; ask a yes. Start
   `bash -c 'set -o pipefail; set -a; . <env file>; set +a; cd acceleration && ROUTER_AUTH_MODE=noauth DEVELOPMENT=true go run ./cmd/router 2>&1 | tee -a <scratchpad>/router.log'`
   in the background;
   once it listens, write its process id (`lsof -tiTCP:8080 -sTCP:LISTEN`) to the state file. Wait for `listening`. If it never comes, show the last lines of
   the file and stop. Note the Stream app id from `stream_app=<id>` in
   `stream: the deployment acts in its own Stream app`, if that line appears.
4. **Customer.** Never assumed. *Local:* list numbers for `.env`'s
   `STREAM_ACCELERATION_CUSTOMER_ID`. If the app id is known and differs, list for it too: the
   local dashboard buys numbers under the app id. Show both lists and ask which customer to use
   (default: the one holding the numbers the human named). *Remote:* list; the key decides the
   customer, so ask the human for that app id. Use the literal id in every request and
   phonecheck command.
5. **What to test.** One combination, "pick one at random", or "all" = person vendor (Twilio,
   Telnyx) × router number vendor (Twilio, Telnyx, `sip_trunk`) × direction (inbound, outbound),
   minus what the rules forbid:
   - Inbound (person calls the router number): the router number must be attached, and no other
     number of the customer may be. No other dispatch worker of the customer may be connected;
     ask. phonecheck refuses a `sip_trunk` number.
   - Outbound (the router number calls the person): on Twilio, Telnyx and `sip_trunk`, an
     attached number may place calls. On Vonage, Plivo, Bird, Sinch and Bandwidth, use an
     unattached router number: a call placed from an attached number fails while the number's
     own trunk holds it.
   - A number the skill buys can do outbound first, then be attached for inbound. There is no
     detach: a second bought number for inbound needs the first one released mid-run. That
     release goes in the Approve summary.
   - `sip_trunk` numbers are not bought here. Use an existing one.
6. **Numbers.** Existing (default) or buy new, per side. For Twilio, use B for the person side,
   and A for the router side on the router that holds A (see "Standing test numbers"). On any
   other router, buy a Twilio agent number for the run and release it at cleanup. Beyond that agent number,
   buy a Twilio number only when the human asks for one, through Approve.
   - Existing router numbers: from the chosen customer's list (step 4). An existing number used
     for inbound must already be attached and be the only attached one; used for outbound on
     Vonage, Plivo, Bird, Sinch or Bandwidth it must be unattached. If not, show it and stop. Never attach or release it.
   - The person number must not be in that list.
   - New router number: search (see the table).
   - New person number: Twilio
     `GET https://api.twilio.com/2010-04-01/Accounts/<sid>/AvailablePhoneNumbers/US/Local.json`
     with `VoiceEnabled=true&PageSize=1` (keep `available_phone_numbers[].phone_number`); Telnyx
     `GET https://api.telnyx.com/v2/available_phone_numbers` with `filter[country_code]=US`,
     `filter[features][]=voice`, `filter[limit]=1` (keep `data[].phone_number`,
     `data[].cost_information.monthly_cost`).
7. **Talk and runs.** `-talk` (default `20s`), `-runs` (default 1), `-region` label (default
   empty; ask which region the person number is set to).
8. **Person setup.** Skill (default) or the human per README §4. Look at the current values now,
   classes only: Twilio `GET …/IncomingPhoneNumbers.json` with `PhoneNumber=<n>` (keep
   `incoming_phone_numbers[].sid`, `.voice_url | kind`, `.voice_method`); Telnyx
   `GET /v2/phone_numbers` with `filter[phone_number]=<n>` (keep `data[].id`,
   `data[].connection_id`), `GET /v2/texml_applications/<person app id>` (keep
   `data.voice_url | kind`, `data.voice_method`), and the numbers on that app,
   `GET /v2/phone_numbers` with `filter[connection_id]=<person app id>` (keep `data[].phone_number`).
9. **Local only: hooks.** Run the read-only `go run ./cmd/phone hooks` and show it. Note any
   stale tunnel URL to remove.
10. **Keep or release** the bought numbers: not asked now. Asked per number at cleanup.

## Approve

Show ONE summary and wait for an explicit yes:

- the calls, in order: each combination × runs, each about `-talk` plus 10 s plus 35 to 65 s for the `call_sites` row, so a minute or more, a few cents each;
- numbers to buy, vendor and monthly cost, and any mid-run release of a just-bought number;
- the router address and the customer id every request uses;
- account changes: hooks pointed at a tunnel URL (app-wide: while it is up the local router
  also gets the Stream app's other call events; it gets no new-message events, since the router
  writes no message hook and Stream Chat delivers messages to its shard's router); any stale hook URL
  to remove; numbers to attach; A's agent removed, or A disconnected; Twilio voice URLs to set; the Telnyx person app's voice URL,
  with the numbers on that app listed (it changes all of them);
- for each person number whose voice setting is `other` (it points at some other app or
  webhook), say plainly: while the test runs, real calls to that number reach the test script
  instead; it is put back afterwards. Recommend a number used only for tests. Never print the URL;
- cleanup: what goes back (hooks, voice URLs except A's, `connection_id`s, tunnel, router), what
  stays (the bought numbers, until you say otherwise; a kept Twilio router number points at the
  closed tunnel; A's voice URL stays on your tunnel, so calls to A fail until a tester points it
  at a running router again), and that release is asked per number afterwards.

No yes: nothing is bought or changed; stop the router this skill started and end.

## 2. Do (after the yes)

In this order, each change into the state file:

1. **Tunnel and hooks** (local only). `command -v cloudflared`; if missing, ask the human. Start
   `bash -c 'set -o pipefail; cloudflared tunnel --url http://localhost:8080 2>&1 | tee -a <scratchpad>/tunnel.log'`
   in the background (it needs no env file), write cloudflared's own process id
   (`pgrep -f 'cloudflared tunnel --url http://localhost:8080'`) to the state file, take its
   `https://<random>.trycloudflare.com` URL, then `go run ./cmd/phone hooks -url <tunnel URL>`
   (the call hook only: a text to the agent's channel is not answered by this local router)
   (`-remove <stale URL>` only if approved; `-app <id>` only for a router in app mode). A local
   Telnyx router's own TeXML app (`TELNYX_CONNECTION_ID`) needs its voice URL on the tunnel; the
   human sets that. Before any Twilio router number is attached, restart the local router with
   `ROUTER_PUBLIC_URL=<tunnel URL>` added to its start command (section 1, step 3), as the
   Twilio number's voice URL is built from it: `kill` the router's id from the state file, wait
   until nothing listens on :8080, start it again, and write the new process id to the state
   file. The env file's `ROUTER_PUBLIC_URL` is a local address Twilio cannot reach.
2. **Router numbers.** Buy (see the table); add to "bought this run". For inbound, after its
   outbound runs: attach.
3. **Person numbers.** Twilio `POST …/IncomingPhoneNumbers.json` with `PhoneNumber=<n>` (keep
   `sid`, `phone_number`). Telnyx `POST /v2/number_orders` with
   `{"phone_numbers":[{"phone_number":"<n>"}],"connection_id":"<person app id>"}` (keep
   `data.id`, `data.status`). Add to "bought this run".
4. **Person setup.** First save each old value as "Voice URLs" says. The echo URL is README §4's: `https`, `Say` first, `Pause length` matching
   `-talk`. Twilio, outbound: `POST …/IncomingPhoneNumbers/<sid>.json` with `VoiceUrl`,
   `VoiceMethod=GET`. Telnyx: put the number on the person app (`PATCH /v2/phone_numbers/<id>`
   `{"connection_id":"<person app id>"}`); outbound also `PATCH /v2/texml_applications/<id>`
   `{"voice_url":"<echo URL>","voice_method":"get"}`.

## Run

List the customer's numbers again and check the rules in 1.5. If another attached number
blocks an inbound run, stop and tell the human. Then, per combination `<n>` (1, 2, …), in the
background, one at a time:

```bash
bash -c 'set -o pipefail; set -a; . <env file>; set +a; cd acceleration/cmd/phonecheck && go run . outbound -provider twilio -router http://localhost:8080 -customer <customer> -agent-number +15550100001 -person-number +15550100002 -talk 20s -runs 1 -region us-east 2>&1 | tee -a <scratchpad>/phonecheck-<n>.log'
```

`-provider` is the person's vendor; `inbound` for the other direction. Print the log's path. The
tool waits up to 90 s for the `call_sites` row and logs `call_sites row after N s` when it comes. Start the next run once this one's exit is
reported. To stop a run early, interrupt the tool itself, so it still hangs up and closes the
session: `pkill -INT -x phonecheck` (`go run` names the binary after its folder). Then check
`pgrep -x phonecheck` finds nothing.

## Report

After each run, dispatch one sub-agent (Agent tool) to read `<scratchpad>/phonecheck-<n>.log`
and, locally, the lines of `<scratchpad>/router.log` with that run's `session_id` (logged in
`the agent is on the call`). It returns the block below, so the large logs stay out of the
main session. Per call, one short block:

- **Hops:** agent SFU, caller SFU (and where Stream placed each side), router address, Stream
  SIP host (on a trunk call, Stream's media address from its SDP answer, `observed`), the
  customer's trunk when there is one, SFUs used, person side and `region_label`, each with `observed`, `inferred` or
  `reported`.
- **Timings:** `connect_ms`, `session_ms` (from the agent on the call until its session and the person's call ended), `person_call_s` (the call itself), `total_ms`, and when the `call_sites`
  row came.
- **Gaps:** anything missing, plainly: `person call not observed` (Telnyx outbound), no
  `call_sites` row, a host that did not resolve, a run skipped and why.

## Clean up, always

On every exit: success, failure, or the human stopping. Read the state file and undo only what
it lists, in reverse:

1. Put back each voice URL, method and Telnyx `connection_id`. For the standing numbers, undo
   only what the state file lists: a disconnected A is connected again
   (`getstream agents numbers connect <A> --agent phonecheck`), an A whose agent was removed gets
   it back ("set agent"), and B's voice URL goes back to
   its test script. A's voice URL stays on your tunnel (see "Standing test numbers").
2. `go run ./cmd/phone hooks -remove <tunnel URL>`; check with `go run ./cmd/phone hooks` that it
   is gone.
3. For each number under "bought this run", ask separately (number, vendor, attached or not):
   release or keep. Releasing is irreversible and stops the monthly charge. Router number:
   release (see the table; it also unwires an attached one), while the router still runs.
   Person number: Twilio `DELETE …/IncomingPhoneNumbers/<sid>.json`, Telnyx
   `DELETE /v2/phone_numbers/<id>`. Say what is kept and what stays attached: an attached
   number blocks inbound tests on other numbers. A kept Twilio router number keeps its voice
   URL on the closed tunnel: its calls fail until the router is reachable there again, so say
   so.
4. If the state file lists the app's SIP trunk, C on it, the isolated stack or the 0600 files,
   undo them as the cleanup of "Standing SIP trunk" says, in its order. Never release C
   anywhere else, and never touch the Twilio trunk or its credential list.
5. Stop any phonecheck run left (`pkill -INT -x phonecheck`), then the tunnel, then the router,
   then the usage service if the state file lists it: `kill <id>` for each process id in the
   state file, then their background tasks. Check that nothing is left:
   `pgrep -x phonecheck`, `pgrep -f 'cloudflared tunnel --url http://localhost:8080'`,
   `lsof -tiTCP:8080 -sTCP:LISTEN` and, if this run started the usage service,
   `lsof -tiTCP:8070 -sTCP:LISTEN` each print nothing. If the state file lists a local key file,
   revoke the key, then delete the file, which holds its secret. A key made against an isolated
   stack whose data was removed is already gone: only delete its file.
   Lines 2 and 3 of the file are
   `app <id>` and `key <id>`:
   `bash -c 'set -a; . <env file>; set +a; set -- $(sed -n 2,3p <scratchpad>/local-key.txt); cd acceleration && go run ./cmd/router keys revoke --app "$2" --key "$4"' && rm <scratchpad>/local-key.txt`.

If a run was killed hard, a call may still be up and the state file says what is left to undo;
tell the human its path.
