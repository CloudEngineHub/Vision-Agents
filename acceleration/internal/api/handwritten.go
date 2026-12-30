package api

import (
	"net/http"
	"reflect"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/danielgtaylor/huma/v2"
)

// documentHandWritten declares the hand-written routes. Huma does not serve them. They are:
//   - the four sockets, which an operation cannot express past the upgrade
//   - the logs, exports and imports, which stream
//   - the consent flow's browser routes, which a browser arrives at
//
// The spec lists them, so a reader and a client generator know they exist.
//
// The x-client-accessible mark of these routes decides nothing. A hand-written route is
// server-side only when routes/api.go mounts it in the auth.ServerOnly group. PostureSuite
// walks the spec and asks every route that takes an app credential as a device. A route that
// answers a device differently from its mark fails there. PostureSuite does not ask a route
// that this file does not declare.
//
// Handler registers what serves them.
func documentHandWritten(api huma.API) {
	document := api.OpenAPI()
	registry := document.Components.Schemas
	document.AddOperation(&huma.Operation{
		OperationID: permission.WatchSession,
		// The frames a client sends, which an upgrade gives OpenAPI no body to name them in.
		Extensions: map[string]any{
			clientAccessibleExtension: true,
			"x-client-frames": []*huma.Schema{
				registry.Schema(reflect.TypeFor[SessionRespondCommand](), true, ""),
				registry.Schema(reflect.TypeFor[ToolResultCommand](), true, ""),
				registry.Schema(reflect.TypeFor[ToolApprovalCommand](), true, ""),
				registry.Schema(reflect.TypeFor[ConfirmConsentCommand](), true, ""),
			},
			// The frames the server sends that a client keeps state from.
			"x-server-frames": []*huma.Schema{
				registry.Schema(reflect.TypeFor[ToolCallState](), true, ""),
			},
		},
		Method:  http.MethodGet,
		Path:    "/v1/agents/sessions/{id}/events",
		Summary: "Watch a session and answer its tool calls",
		Description: "Opens a WebSocket for the events of a session. The client also answers the tool calls of the " +
			"session on it. OpenAPI cannot describe the frames after the upgrade. Each frame is a JSON object with a " +
			"`type` and the fields of that event.\n" +
			"The router sends these frames: `joined`, `participant_joined`, `participant_left`, `speech_started`, " +
			"`speech_stopped`, `hearing`, `heard`, `responding`, `response_delta`, `reasoning_delta`, `ui_delta`, " +
			"`ui_completed`, `responded`, `blocked`, `said`, `speaking`, `spoke`, `turn`, `model_call`, `decision`, " +
			"`delegated`, `task_settled`, `task_cancelled`, `tool_call`, `tool_cancel`, `tool_held`, `tool_updated`, " +
			"`tool_started`, `tool_ran`, `tool_call.started`, `tool_call.progress`, `tool_call.finished`, " +
			"`tool_approval_ignored`, `tool_result_ignored`, `transferred`, `pressed`, `looked_up`, `backchannel`, " +
			"`interrupted`, `overlap_decided`, `conversation_compacted`, `models_changed`, `connector_unavailable`, " +
			"`connector_scope_required`, `consent_confirmed`, `conversation_updated`, `moderation_blocked`, `command_accepted`, `command_stopped`, `error` and " +
			"`left`. A resumable socket also gets `resumed`. A socket with `healthcheck=true` also gets `healthcheck`.\n" +
			"`joined` has `on_call`: true if the agent is on the call of the session, false if the conversation is in " +
			"text. The router sends it again each time voice starts or stops. `speech_started` and `speech_stopped` " +
			"have `participant`, `line_id` and `at`. Use `at` to put an utterance of a person before a reply that " +
			"overlaps it. `heard` has `line_id`, and optional `revision`, `provider_finality` and `capture_status`. " +
			"`responding` has an optional `in_reply_to`: the `line_id` of the person. `response_delta` has an optional " +
			"`replace`, true if its text replaces the earlier text, and an optional `revision`. `reasoning_delta` has " +
			"`turn_id` and `text`: the next part of the thinking of the model on a written reply. The agent does not " +
			"speak it. `responded` has `pending_work`, true while tools or delegated work are not finished. If the " +
			"model stopped before it finished the reply, `responded` also has `incomplete_reason`, for example " +
			"`max_output_tokens` or `content_filter`. `said` is " +
			"a line that the agent says as written, without the model, for example its greeting. It can have " +
			"`purpose`.\n" +
			"The router sends `speaking` when a person starts to hear an utterance. It has `turn_id`, `synthesis_id`, `text` " +
			"(the text that the router sent to the voice for the utterance until then), `at` and `delay_ms`. `at` is " +
			"the time of the first audible frame on the track of the call. If the router reports the utterance " +
			"before the track plays it, `delay_ms` is the expected time from `at` until the person hears it. " +
			"The router sends `spoke` when the synthesis of an utterance ends. It has `turn_id`, `synthesis_id`, `characters`, " +
			"`audio_duration_ms` and `time_to_first_byte_ms`. It comes after the `speaking` of the utterance. " +
			"`interrupted` has `turn_id`. If the person heard part of the utterance, it also has `synthesis_id` and " +
			"`heard_ms`, the milliseconds of the utterance that the person heard. All character counts on this " +
			"socket are in Unicode code points.\n" +
			"`speaking`, `spoke` and `interrupted` can have `message_start` and `message_end`: the start and end " +
			"of the text of the utterance in the Chat message of the reply, in Unicode code points. The Chat message " +
			"is the message whose `turn_id` is the turn. Its text is not the same as the text of the voice: for " +
			"example, directions for the voice and held sentences can be in one text and not in the other. The text " +
			"of a streaming voice grows while the router sends it more text. The frames do not have the offsets if " +
			"the router does not know them.\n" +
			"`task_settled` has `files`: the files that the code of the work returned, each with `name`, " +
			"`mime_type`, `url` and `size`. In a persistent conversation, the router uploads them to the channel " +
			"and attaches them to the reply. `tool_started` has `tool_call_id`, `tool`, `turn_id` and `started_at`, " +
			"and `pre_speech` if the connector binding of the tool sets it in its policy. `tool_ran` has " +
			"`tool_call_id`, and `files` for `run_code`, as on `task_settled`. For a call that an inline subagent " +
			"made, both have `parent_tool_call_id`: the `tool_call_id` of the call to the subagent. A `decision` frame is one decision " +
			"of the conversation, with the fields of a CallEvent. The decisions show why the call went as it did. " +
			"The router also stores them: for a call that ended, get them from `/v1/agents/calls/{id}/events`.\n" +
			"Each `error` frame has the fields `error` (the message), `code`, `error_type` and `doc_url`. Each field " +
			"except `error` has the value of the matching field in the HTTP response to the same failure. The `error` of a failed model can say more than the HTTP response, as below. Most `error` frames also have `context`, for example `tool` or " +
			"`command`. A failed model has the code `model_failed`. If the model provider answered with a status " +
			"that says why, the message says what kind of failure it was: that the provider rate limits the " +
			"requests, is unavailable or did not answer in time, or, for a request on the app's own key or model, " +
			"that its account is out of quota or credit or that its key was refused. " +
			"A failed database or network has the code " +
			"`unavailable`. Any other failure of the router has the code `internal_error`. If the prompt injection " +
			"screen refuses a turn, the `error` frame has the code `prompt_injection`, and the `responded` of the " +
			"turn has empty text: the text that the router streamed before the decision is not the answer.\n" +
			"The router sends `connector_unavailable` when the session opens without an optional connector binding. It has " +
			"`name` (the alias of the binding), `connector_id` and `reason`. Available reasons: \"no_selection\", " +
			"\"shared_session\", \"caller_unverified\", \"connection_unavailable\", \"provider_mismatch\", " +
			"\"needs_reauthorization\", \"credential_rejected\", \"not_connected\", \"open_failed\", " +
			"\"tool_unavailable\", \"selection_dropped\". With credential_rejected, the provider rejected the token " +
			"or key of a bearer or api_key connection, or the connection uses a connector revision that is marked " +
			"broken. Only new credentials for the connection fix it, so the router offers no login. With " +
			"selection_dropped, a fork or a reopened chat has a selection for an alias that its config does not " +
			"declare now. Each watcher gets these frames when it attaches.\n" +
			"The router sends `connector_scope_required` when it refuses a connector tool call and starts a step-up " +
			"consent. The connection of the caller does not have the access that the provider asked for " +
			"(insufficient_scope or a claims challenge). The frame has `name` (the alias of the binding), " +
			"`connector_id`, `connection_id`, `scopes` (the access that the provider asked for, empty for a claims " +
			"challenge), `authorization_id`, `launch_url`, `handoff_token` and `expires_at`. A page with the origin " +
			"of the `return_url` of the session opens `launch_url` in a popup and posts `handoff_token` to it, as for " +
			"`createAuthorization` with that `return_url`. For a session with no `return_url`, the dashboard does " +
			"this. The launch page accepts the handoff from that origin, or, for a native app or a loopback http `return_url`, " +
			"from the fragment of `launch_url`. After the consent, the browser goes to " +
			"the `return_url` of the session, or to the dashboard. The old grant works until the step-up succeeds. " +
			"After it, the same call works in the same session. While the step-up is open, the router sends no " +
			"second frame for calls that it refuses for the same access.\n" +
			"A persistent text session also sends `conversation_updated`, with `conversation_id` and the full " +
			"`message`, for example `id`, `request_id`, `question_id`, `role`, `text`, `state`, " +
			"`response_started_at`, `state_started_at`, `finished_at`, `duration_ms`, `saved`, " +
			"`persistence_error`, `refused` (true on a reply that the prompt injection screen refused), `blocked` " +
			"(on a reply that is the refusal of a guardrail: the `kind` of the guardrail) and " +
			"`attachments`. Available states: \"thinking\", \"queued\", \"tools\", \"writing\", \"completed\", " +
			"\"failed\", \"cancelled\", \"interrupted\". Each tool_calling attachment has `tool_call_id`, `name`, `title`, `status`, " +
			"`phase`, `summary`, `started_at` (it does not change), `execution_started_at`, `finished_at` and " +
			"`duration_ms`.\n" +
			"A persistent text session also sends `moderation_blocked` when Stream Moderation blocks a message " +
			"written for the conversation (either the user's message or the agent's final reply). It has " +
			"`conversation_id`, `message_id`, `role` (\"user\" or \"assistant\"), and optional `request_id`, " +
			"`action` (for example \"bounce\" or \"remove\"), and `labels` (triggered harm or blocklist labels).\n" +
			"A connector_authorization attachment shows that the person must connect a connector binding that the " +
			"reply needs, with their own account. It has `name` (the alias of the binding), `connector_id`, " +
			"`connection_id`, `authorization_id`, `title`, `launch_url`, `handoff_token` and `expires_at`. A page " +
			"opens `launch_url` as for `connector_scope_required`. After the person logs in, the router sends the " +
			"message again with the status connected and no `handoff_token`, and the agent continues. The call that " +
			"needs the login waits on its own ai_tool_call step in `parts`: the status is awaiting_authorization, " +
			"`target_user_id` is the caller, and `authorization` has the type oauth, with `provider` (the connector " +
			"ID), `provider_name`, `title`, `message`, `url` (the launch page), `handoff_token` and `expires_at`. A " +
			"page with the origin of the `return_url` opens `url` and posts `handoff_token` to it. A native app opens " +
			"`url#handoff_token=<handoff_token>` in its web authentication sheet. A CLI's local page, on a loopback " +
			"http `return_url` (localhost, 127.0.0.0/8 or [::1]), opens `url#handoff_token=<handoff_token>` in the " +
			"browser. After the connection, the step runs " +
			"again with `authorization.status` connected and no `handoff_token`, and the call runs in the same reply. " +
			"The login is declined if the client sends a `tool_approval` with the `tool_call_id` and `allowed` false, " +
			"or if the person refuses at the provider. A consent that ends without a connection for another reason, " +
			"for example with another account, is failed. A consent that does not end before `expires_at` is " +
			"expired. In each of these cases, the step is cancelled, `authorization.status` has the reason, and " +
			"the call does nothing.\n" +
			"If the app policy sets `require_consent_confirmation`, a login or a step-up with a `return_url` of a native " +
			"app scheme or a loopback http URL does not connect when the person signs in. The browser goes back to the " +
			"`return_url` with the status `awaiting_confirmation`, and with `authorization_id` and `confirmation_code` in " +
			"the query. The client of the session sends these two values in a `confirm_consent` frame. Only the user of " +
			"the session can confirm, on a socket of that session. The router then stores the grant, and the session continues as after any login. " +
			"Every watcher gets `consent_confirmed` with `authorization_id`, `connection_id` and `status`: \"connected\", " +
			"\"account_mismatch\" or \"failed\". If the code is wrong or used, or the consent expired, only the socket that " +
			"sent the frame gets an `error` frame with the `context` `consent`. A consent that nobody confirms before " +
			"`expires_at` is expired.\n" +
			"`tool_call.started`, `tool_call.progress` and `tool_call.finished` (`ToolCallState`) give the state of " +
			"a call for a client to show, for each call, also for a call that another watcher runs. Each frame has " +
			"the full state of the call: store only the last frame for each `tool_call_id`.\n" +
			"The client sends `tool_result`, `tool_hold`, `tool_update` and `tool_approval` about tool calls, " +
			"`confirm_consent` about a consent, and `say`, `respond`, `interrupt` and `close` to act on the session. Only a server-side caller can send " +
			"`say`. If a client device sends it, the router sends an `error` frame with the `context` `command`, " +
			"does not say the text, and does not close the socket. A client device needs the permissions of " +
			"`createResponse` to send `respond` or `interrupt`, the permissions of `stopSession` to send `close`, " +
			"and the permissions of `answerConversationToolApproval` to send `tool_approval`. If the user does not " +
			"have the permissions for a frame, the router sends an `error` frame with the code `permission_denied` only to the socket that " +
			"sent the frame, and does not close the socket. If the user cannot read sessions, the router refuses the " +
			"upgrade with a 403 and the code `permission_denied`. One socket message must be 5 MiB or smaller.\n" +
			"In a session in Stream Chat, a `respond` command with `request_id` gets a `command_accepted` frame with " +
			"a `command` receipt: " +
			"`request_id`, `user_message_id`, `assistant_message_id`, `state` and `duplicate`. A personal " +
			"persistent text session needs `request_id`. A retry with the same `request_id`, text and images gets " +
			"the same IDs, and the model does not run again. If the content is different, the router sends an " +
			"`error` frame. `respond` can have `images: [{url, detail}]`, as the `images` of `createResponse`. In a " +
			"session in Stream Chat, the images of a command with `request_id` or with no text must be data URIs. " +
			"The list must have 8 items or fewer. The router uploads them to the channel of the conversation and shows them on the message of the person. On " +
			"a session that a dispatch worker opened for a message from a channel, the message is in the " +
			"channel. The router writes and uploads nothing, and `user_message_id` is empty. A reused `request_id` " +
			"gets a duplicate receipt, also with different text or images. After a restart, the router reports an " +
			"interrupted command and does not run it again. For video, the router sends `get_video_frames` tool " +
			"calls, and the client answers them with `tool_result`. The router does not add video frames to a turn " +
			"automatically.\n" +
			"An `interrupt` command with `request_id` stops that command and sends `command_stopped` with its last " +
			"receipt. If the command ended before, the router sends its receipt again and does not stop the current " +
			"command. For an unknown command, the router sends an `error` frame. Without `request_id`, `interrupt` " +
			"stops the current reply.\n" +
			"A `tool_call` is the only frame that the client must answer. It has `id`, `name`, `arguments`, " +
			"`request_id`, `turn_id`, `session_id`, `run`, `user` and `conversation`. `user` has the `id` and `name` " +
			"of the person whose turn started the call, if the router knows them. `conversation` has the `cid` if " +
			"the router stores the conversation, and the `custom` of the session. Every watcher gets every " +
			"`tool_call`. `run` is true if this watcher runs the call. Only the watcher that runs the call answers it. " +
			"The router drops a result from another watcher while the call waits. A watcher sets the tools that it " +
			"runs with the `tools` query parameter. If it does not set it, the watcher runs the tools of the session " +
			"if it is on the side that created the session. For a session that a backend created, this side is a " +
			"backend. For a session that a device created, it is the same person. Only a backend runs a tool that a backend declared. " +
			"If no attached watcher runs the tool, the call fails immediately. The router sends `tool_cancel` (`id`, " +
			"`request_id`, `turn_id`) when the call is not necessary now: its timeout ended, or the caller interrupted a " +
			"call to an `interruptible` tool.\n" +
			"The tool calls of a durable personal command have `request_id` and `turn_id`. The result must have the " +
			"same two values, so that another command or turn cannot take the result. A `tool_result`, " +
			"`tool_hold`, `tool_update` or `tool_approval` identifies its call with `tool_call_id`, or with `id` as " +
			"in the `tool_call`. If both are set, the router uses `tool_call_id`. An `id` that is not a string " +
			"identifies no call. If a `tool_result` has no call ID, the router sends an `error` frame with the " +
			"`context` `tool`. If no call waits for a `tool_result`, the router sends `tool_result_ignored`. For " +
			"example, the call has a result already, was cancelled or timed out, or it is a call of a durable " +
			"command and the result does not have its `request_id` and `turn_id`. The frame has `reason` and the " +
			"`tool_call_id`, `request_id` and `turn_id` of the result, each only if the result had it. Each ID has " +
			"its first 128 bytes only, but the `tool_call_id` of a call that the session waits for is complete. The " +
			"router does not close the socket. Every watcher gets these frames. A result that arrives at the same time as the " +
			"timeout of its call can be lost with no frame. The router drops, with no frame, a result from a " +
			"watcher that does not run a call that still waits. After the call stops waiting, a result from any " +
			"watcher gets `tool_result_ignored`.\n" +
			"`tool_result.output` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part " +
			"has an `image_url` object with `url` (an HTTP(S) URL or a data URI) and an optional `detail`. Available " +
			"values of `detail`: \"auto\", \"low\", \"high\".\n" +
			"While a watcher runs a call, it can send `tool_hold` (`tool_call_id`). Then the call continues if the " +
			"caller talks over the agent. Without a hold, the caller talking over the agent cancels a call to an " +
			"`interruptible` tool. Every " +
			"watcher gets `tool_held` (`id`) if the hold succeeded, or `tool_cancel` if the call stopped before. Its " +
			"`id` is the full ID of the call, or the first 128 bytes of the sent ID if the session has no such call. " +
			"An `interrupt` command cancels a held call too.\n" +
			"The watcher that runs a call can also send `tool_update` (`tool_call_id`, `text`, `verbatim`, `custom`) " +
			"about the progress of the call. On a voice call, the agent tells the caller in its own words when nobody " +
			"talks. A persistent conversation shows `text` as the summary of the step of the call until the call " +
			"ends. On speech-to-speech, OpenAI Realtime gets the update while the call is open. Gemini 3.1 Flash " +
			"Live, Gemini 3.8 Live and Gemini 4 Live also get it, at the default or minimal thinking level. Other " +
			"speech-to-speech models do not get it. With `verbatim` true, the agent says or posts `text` as it is. " +
			"The router ignores `verbatim` from a client device. A newer update replaces an update that the agent " +
			"did not say yet, and the result of the call replaces both. `custom` is an object. It replaces the " +
			"`custom` of the call in its `ToolCallState`. An update with `custom` and no `text` changes only " +
			"`custom`, and the agent does not say it. Every watcher gets `tool_updated` (`id`, `turn_id`, `tool`, " +
			"`text`, `verbatim`, `custom`) for each update with text. The router drops an update or a hold from a " +
			"watcher that does not run the call.\n" +
			"On a voice call, the agent asks the caller about a call to a tool with an `approval`. The router sends " +
			"the call only after the caller agrees, with `approved` true. A watcher does not ask again. In text, a " +
			"call to a tool with an `approval` waits for a person. The client sends the answer of the person with " +
			"`tool_approval` (`tool_call_id`, `request_id`, `turn_id`, `allowed`, and an optional `summary` that a " +
			"declined call shows), before it sends the `tool_result` of the call. To decline a connector call that " +
			"waits for the person to log in (`awaiting_authorization`), send `tool_approval` with only its " +
			"`tool_call_id` and `allowed` false. The router answers that call itself. A connector call whose binding " +
			"sets `require_approval` waits on its step (`awaiting_approval`) for the user of the session. The router " +
			"sends the call only after that user or their backend allows it with a `tool_approval` that has the " +
			"`tool_call_id`, the `request_id` of the command and `allowed`. `turn_id` is optional. If the user " +
			"declines the call, or does not answer in 10 minutes, the router does not send the call and tells the " +
			"model. Such a call needs no `tool_result`.\n" +
			"If no call waits for a `tool_approval`, the router sends `tool_approval_ignored`, with the same fields " +
			"as `tool_result_ignored`. For example, the call has an answer already, stopped, or has a different " +
			"`request_id` or `turn_id`. The router does not close the socket, and every watcher gets the frame. The router also " +
			"sends it for the call of a durable command if the approval has `request_id` and no `turn_id`. The " +
			"`reason` is that `turn_id` is missing. A call outside a durable command waits for its " +
			"`tool_result`, so an approval before the result with no `request_id` gets no answer.\n" +
			"A watcher that can lose its connection, for example when the router restarts, sets `resumable=true`. " +
			"Then the first frame is `resumed`, and each later frame has a `cursor`, except `hearing`, " +
			"`healthcheck` and an `error` frame that refuses a client frame for a missing permission. The router " +
			"does not send that `error` frame again when the socket resumes. To connect again, open the socket " +
			"again with the same credentials and with `cursor` set " +
			"to the last cursor that the client got. The router sends again the frames after it, then the live " +
			"frames. A session stores its last 256 frames for this while the router runs the session: a persistent " +
			"text session until 5 minutes after its last watcher left, and a call until it ends. `resumed` has " +
			"`cursor`, the position where the stream continues, and `complete`. `complete` is false if some frames " +
			"after the cursor are not available, because the router restarted, the conversation opened again, or " +
			"the watcher missed more than 256 frames. Then read the missed part from the conversation. If the client " +
			"sets `request_id`, `resumed.command` is the receipt of that command. If the router stopped a reply " +
			"because the router shut down, its command is `interrupted`. The router does not run it again: to get " +
			"the answer, send the question again with a new request ID.\n" +
			"If the router stops a session because it shuts down, it closes a resumable socket with 1012 (service " +
			"restart): connect again. A socket that the router relays from another node closes with 1011 in two cases: that " +
			"node gives the watcher back while the session continues, or that node does not answer for 90 " +
			"seconds. The router sends a ping to the node every 30 seconds, so the socket closes in 2 minutes or less after the " +
			"node stops. A resumable socket can then connect again. A socket that is not resumable gets no " +
			"`resumed` and no `cursor`. If the router stops its session because the router shuts down, it closes " +
			"with 1000. A relayed socket that is not resumable also closes with 1011, as above.\n" +
			"A browser answers the WebSocket pings of the router. The page cannot see the pings. So if the network " +
			"stops without a close, the page cannot find that its socket is dead until TCP stops, some minutes " +
			"later. A watcher that sets `healthcheck=true` gets `{\"type\": \"healthcheck\", \"interval_ms\": 10000}` " +
			"every `interval_ms`, from when the socket opens, together with the other frames. A healthcheck has no " +
			"`cursor`, and the router does not send it again to a socket that resumes. Start to count intervals only " +
			"after the first healthcheck arrives. After that, if the client gets no frame for two or three intervals, " +
			"close the socket and open it again, with `cursor` if it is resumable. A client device can call it.",
		Parameters: []*huma.Param{
			{Name: "id", In: "path", Description: "The ID of the session.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "interim", In: "query", Description: "If true, the router also sends `hearing` frames: the transcript of a person while it changes.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
			{Name: "decisions", In: "query", Description: "If true, the router sends `decision` frames. Defaults to true.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: true}},
			{Name: "replay_pending_tools", In: "query", Description: "If true, the router sends again the tool calls of a voice session that still wait for a result, when the watcher attaches. A replayed call has the same tool and turn IDs, and the watcher can also get it live. So set it only for a durable tool host that stores a receipt for each run and does not repeat a write with an unknown result.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
			{Name: "tools", In: "query", Description: "The tools of the session that this watcher runs, separated by commas. A watcher that sets it also runs the tools that its side adds later with addSessionTools. By default, the watcher runs the tools of the session if it is on the side that created the session.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "resumable", In: "query", Description: "If true, the first frame is `resumed`, and the later frames have a `cursor`, so the client can resume the socket. `hearing`, `healthcheck` and an `error` frame that refuses a client frame for a missing permission have no `cursor`.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
			{Name: "cursor", In: "query", Description: "The `cursor` of the last frame that the client got. The router sends again the frames after it. If you set it, the socket is resumable.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "request_id", In: "query", Description: "The ID of a command that the watcher waits for. The `resumed` frame has the receipt of this command.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "healthcheck", In: "query", Description: "If true, the router sends a `healthcheck` frame every `interval_ms`. A client that cannot see the WebSocket pings, for example a browser, uses it to find a dead socket.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
		},
		Responses: map[string]*huma.Response{
			"101": {Description: "The socket is open"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"404": {Ref: "#/components/responses/NotFound"},
			"410": errorResponse("The conversation expired and its transcript is no longer available"),
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: permission.OpenSocketSession,
		// A device holds a voice conversation over this socket when there is no call, as it
		// creates one with POST /v1/agents/sessions, which is client-accessible too.
		Extensions: map[string]any{clientAccessibleExtension: true},
		Method:     http.MethodGet,
		Path:       "/v1/agents/socket",
		Summary:    "Open a voice session over a socket",
		Description: "Opens a voice session that sends its audio over this WebSocket. The session does not " +
			"join a Stream call. OpenAPI cannot describe the frames after the upgrade. Each text frame is a " +
			"JSON object with a `type`.\n" +
			"The first frame of the client must be `start`, and it must arrive in 30 seconds. It has " +
			"`session`, a `CreateSessionRequest`, and an optional `sample_rate`. The sample rate must be " +
			"from 8000 to 192000. Defaults to 16000. The router checks `session` with the rules of " +
			"`createSession`. A `return_url` from a client device must match an entry in `allowed_return_urls` of the " +
			"app policy. You cannot set `call`. The session is always a voice session.\n" +
			"The router answers with a `session` frame, which has the `Session` and the `sample_rate`. After " +
			"it, the binary frames in the two directions are PCM16 mono audio at that rate: the audio of the " +
			"person to the router, and the speech of the agent to the client, at the speed of a call. The router " +
			"sends `cleared` when it discards speech that it sent before, because the person interrupted the " +
			"agent. Tool calls and all other events go over the events socket of the session " +
			"(`watchSession`).\n" +
			"If the router refuses the start, it sends an `error` frame and closes the socket with 1008. The " +
			"frame has the fields `error` (the message), `code`, `error_type` and `doc_url`. The `code` field has the " +
			"value of `code` in the `createSession` response for the same refusal. The `error_type` field has the " +
			"value of `type` in that response. The `doc_url` field has the value of `doc_url` in that response.\n" +
			"If the caller used all of the daily quota, the router refuses the upgrade with a 429 and " +
			"`Retry-After`. A speech-to-speech session ends when the caller uses all of the daily quota. " +
			"If the user cannot open a voice session, the router refuses the upgrade " +
			"with a 403 and the code `permission_denied`.\n" +
			"The session ends when the socket closes or when the client sends `stop`. When the session " +
			"ends, the router closes the socket. A client device can call it.",
		Responses: map[string]*huma.Response{
			"101": {Description: "The socket is open"},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "streamModality",
		Method:      http.MethodGet,
		Path:        "/v1/{modality}/stream",
		Summary:     "Route a model over a socket",
		Description: "Opens a WebSocket for a caller that runs its own pipeline. The client sends audio or text and " +
			"gets transcripts, audio or replies from a routed model. The router selects the model, fails over to the " +
			"next model and bills the work as it does in a session. Frames are JSON objects with a `type`, or binary audio. " +
			"A frame from the client must be 5 MiB or smaller.\n" +
			"The first frame of the client must be `start`, in 30 seconds or less. A frame without `type` is also a " +
			"start frame. It must set `target`, the `target` of the option block of the modality (for example " +
			"`stt.target`) or `config_id`. `config_id` is the ID or the name of a stored router config. A value in the " +
			"frame replaces the value of the config, field by field. The frame can have the option block of the " +
			"modality: `stt` (`SttOptions`), `tts` (`TtsOptions`), `llm` (`LlmOptions`) or `sts` (`StsOptions`). It " +
			"can also have `voice` (tts, sts), `languages` (stt, tts, sts), `keyterms` (stt), `sample_rate` (stt, sts), " +
			"`tools` (sts), `agent_id`, `call_id` and `tags`. `keyterms` must have 100 items or fewer. `agent_id` and `call_id` link the work to a conversation. `tags` are your own cost labels. Then the " +
			"router sends `started` with `provider` and `model`.\n" +
			"For stt, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default `sample_rate` is " +
			"16000. The router ignores text frames from the client. It sends `transcript` frames with `text`, `final`, " +
			"`confidence`, `language`, `speaker`, `provider`, `model`, `processing_time_ms` and `audio_duration_ms`. If " +
			"the model fails, the router can give the session to the next model. Then it sends `started` again with the " +
			"`provider` and `model` of the next model.\n" +
			"For tts, the client sends `speak` frames with `text` and optional `id`, `final`, `voice` and `language`. " +
			"`id` must have 128 bytes or fewer. `final` defaults to true. To send an utterance in pieces, use the same " +
			"`id` and set `final` to false on each piece before the last piece. An `interrupt` frame stops the speech. " +
			"`started` also has `streaming`, and `voice` if the router knows the voice. The router sends the audio as " +
			"binary frames. Each binary frame starts with an 8-byte little-endian header: the sample rate as a uint32, " +
			"the channel count as a uint16 and 2 reserved bytes. PCM16 samples follow the header. After each utterance, " +
			"the router sends `synthesis_complete` with `id`, `provider`, `model`, `characters`, `audio_duration_ms`, " +
			"`time_to_first_byte_ms`, `synthesis_time_ms` and `interrupted`.\n" +
			"For llm, the client sends `respond` frames. Each frame has an `id` and the fields of one response: " +
			"`instructions`, `messages`, `tools`, `tool_choice`, `max_output_tokens`, `temperature`, `reasoning_effort`, " +
			"`format`, `verbosity`, `store`, `previous_response_id`, `conversation`, `prompt_cache_key` and `metadata`. " +
			"A frame for a Claude model may also have `anthropic_beta`, `thinking` and `context_management`, which the " +
			"router sends to Anthropic as given, and a tool may have `defer_loading`. The router sends only the betas it " +
			"supports and ignores the rest. A `system` message after the first turn stays a system turn on a Claude model " +
			"that follows one. Sonnet 5.5 follows one only when `anthropic_beta` has `per-turn-control-2026-07-01`; " +
			"without it the router tells the message on the user's side. " +
			"When a DeepSeek model, or a Kimi or GLM model on Baseten, thinks, `complete` has its reasoning as a block with " +
			"the signature `plain`, and the router sends such blocks back to that model. When a frame for an OpenAI model has a " +
			"`reasoning_effort` other than `none`, `complete` has each of its reasoning items as a block with no text whose " +
			"signature starts with `openai:`, and the router sends such blocks back to OpenAI. With `thinking` of the type `enabled`, `budget_tokens` " +
			"limits the reasoning tokens of a DeepSeek model that thinks. " +
			"A field that the frame does not set gets the value of the llm block of the start frame or of the config. The format " +
			"json_schema is not available on the socket: the router uses text. `started` also has `tool_history: true`. " +
			"For each response, the router sends `delta` and `reasoning_delta` frames, and one `complete` frame at the " +
			"end. `complete` has `status` (`completed`, `incomplete`, `failed` or `cancelled`), `incomplete_reason`, " +
			"`text`, `tool_calls`, the token counts and `time_to_first_token_ms`. An `interrupt` frame with " +
			"`response_ids` stops those responses. A stopped response ends with a `complete` frame with the status " +
			"`cancelled`, and the router bills the part of the response that the model produced.\n" +
			"`messages[].content` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part has " +
			"`image_url: {url, detail}`. `url` is an HTTP(S) URL or a data URI. Available values of `detail`: \"auto\", " +
			"\"low\", \"high\". Use the target `vlm` to select a model that accepts images. If the model does not accept " +
			"images, the router sends an `error` frame and does not bill the response. A message with the role " +
			"`assistant` can have `tool_calls: [{id, name, arguments, signature}]`. `arguments` is a JSON string. A " +
			"message with the role `tool` must have `tool_call_id`.\n" +
			"A message with the role `assistant` can also have `reasoning: [{text, signature, redacted, " +
			"after_tool_calls, after_text}]`. Send the list from the `complete` frame of that response without changes. " +
			"Only the provider anthropic uses it, deepseek and baseten (Kimi and GLM) their `plain` blocks, and openai its `openai:` blocks. The other providers ignore it. `after_tool_calls` is the number of " +
			"tool calls before the block. For a block before the first tool call, `after_text` is the number of bytes " +
			"(UTF-8) of the text before the block. The router refuses a position that the message does not have, and " +
			"blocks that are not in order. Also send the earlier part of the conversation without changes: the same " +
			"instructions, tools and earlier messages, with new turns only at the end. If it changes, Claude can refuse " +
			"the request or reply with old reasoning. A provider that signs its reasoning also sends a `reasoning` " +
			"frame `{id, block}` when each block ends. Use these frames only to show the reasoning. For a replay, use " +
			"only the blocks in `complete`. `complete` has only the blocks that the router can put back in the correct " +
			"position, and no blocks for a failed response.\n" +
			"For sts, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default `sample_rate` is " +
			"16000. `started` also has `sample_rate`, the sample rate of the audio of the model. The router sends the " +
			"voice of the model as binary frames. Each binary frame starts with a 16-byte little-endian header: the " +
			"sample rate as a uint32, the channel count as a uint16, the header version as a uint16, the generation of " +
			"the reply as a uint32 and the chunk index as a uint32. PCM16 samples follow the header. Use the generation " +
			"to drop the audio of a reply that `response_complete` reported as interrupted. The router also sends " +
			"`speech_started` and `speech_stopped` when the model hears the caller start or stop speaking, with " +
			"`segment_id` and the audio offsets if the model gives them. It sends `input_transcript` and " +
			"`output_transcript` for what the model heard and said. Each has `mode`, `text` and `group_closed`, and " +
			"`segment_id`, `event_id`, `revision`, `snapshot`, `provider_finality`, `capture_status`, `start_ms` and " +
			"`end_ms` if the model gives them. For each reply, it sends `response_started` (`id`, `generation`) and " +
			"`response_complete` (`id`, `generation`, `text`, `interrupted` and the token counts). It sends `tool_call` " +
			"(`id`, `response`, `name`, `arguments`) when the model calls a function, `tool_cancel` (`ids`) when the " +
			"model cancels calls, and `session_expiring` (`time_left_ms`) before the vendor ends the session.\n" +
			"On sts, the client can send these JSON frames. To send a typed turn, send `text` with `text`. To change " +
			"the session, if the model allows it, send `instructions` with `instructions`, or `tools` with `tools`. " +
			"For a model that accepts images, send `frame` with `image_url`, an image as a data URI. To answer a " +
			"call, send `tool_result` with `tool_call_id` and `output` or `error`. The output must be text. To give " +
			"the progress of a running call, send `tool_update` with `tool_call_id`, `text` and optional `verbatim`. " +
			"To hold a call that the model still waits for, send `tool_hold` with `tool_call_id`: the router answers " +
			"`tool_held` (`id`), or `tool_cancel` if the model does not wait for the call. To stop the reply, send " +
			"`interrupt` with optional `played_ms`. `played_ms` is the part of " +
			"the reply that the listener heard, in milliseconds. If the model cannot do the action of a frame, the router " +
			"sends an `error` frame. The router sends a WebSocket ping every 45 seconds. If the client does not answer " +
			"for 90 seconds, the router ends the session.\n" +
			"Every `error` frame has the fields `error` (the message), `code`, `error_type` and `doc_url`. Each field " +
			"except `error` has the value of the matching field in the HTTP response to the same failure. The `error` of a failed model can say what kind of failure it was. An error of a model also has `context` and `fatal`. For tts, llm and " +
			"sts, it also has `id`. A failed model has the code `model_failed` (`unavailable`). A failed database or " +
			"network has the code `unavailable` (`unavailable`). Any other failure of the router has the code " +
			"`internal_error` (`internal`). A response that the prompt injection screen refused has the code " +
			"`prompt_injection`, and its `complete` frame has the status `failed`. A refusal about money has a code " +
			"such as `account_suspended` (`permission`), or `insufficient_credits`, `system_limit_reached` or " +
			"`spend_limit_reached` (`payment_required`). `account_suspended` applies to every model. The other codes " +
			"apply only to a model that costs money.\n" +
			"After the router reads the config and the tags of the start frame, the last frame is `closed`. Then the " +
			"router closes the socket with 1000. After a failure, the close code is 1008 if the router refused the " +
			"routing request, for example an unknown target, or if the refusal is about money. For other failures, " +
			"the close code is 1011, also for a refused start frame and an unknown `config_id`. The close reason is the `code` of the failure.\n" +
			"A settled `transcript`, a `synthesis_complete`, a `complete` and a `response_complete` have " +
			"`cost_micros`: the cost of that turn, utterance or response, in millionths of a US dollar. A cost that " +
			"the router records when the socket closes is on no frame, for example the last audio of a transcriber. " +
			"When the balance of the organization goes down to `low` or `exhausted`, the router sends a `balance` " +
			"frame with `balance_micros` and `warning`. These are the values of the X-Stream-Balance-Micros and " +
			"X-Stream-Balance-Warning headers of an HTTP response. The router sends the frame one time for each change " +
			"of state, and immediately after `started` if the balance is already in that state.\n" +
			"The socket serves only stt, tts, llm and sts. For another modality, the response is a 400. Use " +
			"`/v1/search` for search. A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "modality", In: "path", Description: "The kind of model to route. The socket serves \"stt\", \"tts\", \"llm\" and \"sts\".", Required: true, Schema: registry.Schema(reflect.TypeFor[Modality](), true, "")},
		},
		Responses: map[string]*huma.Response{
			"101": {Description: "The socket is open"},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "dispatchCalls",
		Method:      http.MethodGet,
		Path:        "/v1/dispatch",
		Summary:     "Connect a dispatch worker",
		Description: "Opens a WebSocket for a worker that answers the calls and messages of the app. OpenAPI cannot " +
			"describe the socket after the upgrade. The worker connects to the router, because the agent runs " +
			"in the process of the customer.\n" +
			"The first frame from the router is `ready`, with the `worker_id`. For each piece of work, the router " +
			"sends a `call` or a `message` frame with a `work_id`. When the work ends, the worker sends `done` " +
			"with that `work_id`. If the work failed, `done` also has `error`. If the worker sets active, even to 0, " +
			"it must send `done` for each piece of work. The router then limits the work of the worker to its capacity. " +
			"It frees capacity for the next piece of work after each `done`.\n" +
			"The router gives each piece of work to the worker that uses the smallest part of its capacity. The " +
			"worker can send `load` with `active_agents`, `cpu_percent`, `memory_percent` and `latency_ms`. If " +
			"the last load report of a worker is from the last 45 seconds and shows a CPU or memory use of 90 percent " +
			"or higher, the worker gets work only if no other worker can take it. The worker can send `ping` with `at`, and the router answers `pong` with " +
			"the same `at`.\n" +
			"When a client device writes to a running session whose agent sets `dispatch.text`, the `message` " +
			"frame has the `session_id`, and the `request_id` if the message is a durable command. The model does " +
			"not answer this message. The worker answers it: it creates a response on that session with a " +
			"server-side credential, the same `request_id` and the same text.\n" +
			"Only a server-side caller can open the socket, because a worker gets the callers of the whole app. " +
			"A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "capacity", In: "query", Description: "The number of calls and messages that the worker takes at the same time.", Schema: &huma.Schema{Type: huma.TypeInteger, Minimum: bound(1), Maximum: bound(maxCapacity), Default: defaultCapacity}},
			{Name: "active", In: "query", Description: "The number of pieces of work that the worker started before it connected again and still runs. " +
				"The router counts them against capacity until the worker sends `done` for each. " +
				"By default, the router gives the worker work until its queue is full.", Schema: &huma.Schema{Type: huma.TypeInteger, Minimum: bound(0)}},
			{Name: "handles", In: "query", Description: "The kinds of work that the worker accepts, separated by commas. Available kinds: \"call\", \"message\". " +
				"By default, the worker accepts both. With an empty value, the worker accepts no work.", Schema: &huma.Schema{Type: huma.TypeString, Examples: []any{"call,message"}}},
		},
		Responses: map[string]*huma.Response{
			"101": {Description: "The socket is open"},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
		},
	})
	// The consent flow's browser routes (authorizations.go). Unauthenticated: a browser
	// carries no credential of this API's, and what each one checks
	// instead is in its description.
	document.AddOperation(&huma.Operation{
		OperationID: "getConnectorLaunchPage",
		Method:      http.MethodGet,
		Path:        connectorLaunchPath + "{id}",
		Summary:     "Get the launch page of a consent",
		Description: "Returns the page at the launch_url of an authorization. A page of the origin of the return_url " +
			"opens it in a popup. If the consent has no return_url, the dashboard opens it. If the return_url uses " +
			"the scheme of a native app, the app opens launch_url#handoff_token=<handoff_token>. If the return_url uses " +
			"http on a loopback host, the page also takes the token from launch_url#handoff_token=<handoff_token>. " +
			"That URL holds a one-time secret. Do not print or log it. Open it from your local page. " +
			"The page waits for the handoff token from that origin, sends it to the router, and opens the authorize " +
			"URL of the provider. If the authorization does not exist, or if it expired or ended, the page is the " +
			"dashboard page. It has no authentication. The browser of the person opens it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "id", In: "path", Description: "The ID of the authorization.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The launch page", Content: map[string]*huma.MediaType{"text/html": {Schema: &huma.Schema{Type: huma.TypeString}}}},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "handOffConnectorLaunch",
		Method:      http.MethodPost,
		Path:        connectorLaunchPath + "{id}",
		Summary:     "Bind a consent to the browser",
		Description: "The launch page sends `{\"handoff_token\": ...}` to this operation. The request must come from " +
			"the origin of the router. The router sets an HttpOnly cookie that the callback needs, so only this " +
			"browser can finish the consent. The response is `{\"authorization_url\": ...}`, the authorize URL of " +
			"the provider. The router accepts a handoff token one time: a second handoff for the same consent gets " +
			"a 400. It has no authentication. The handoff token is the secret.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "id", In: "path", Description: "The ID of the authorization.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The cookie is set, and the body has the authorize URL"},
			"400": {Ref: "#/components/responses/BadRequest"},
			"403": {Description: "The request does not come from the origin of the router, or the handoff token is not the token of this consent"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "finishConnectorConsent",
		Method:      http.MethodGet,
		Path:        ConnectorCallbackPath,
		Summary:     "Finish a consent",
		Description: "The redirect URI of the router, where the provider sends the browser back. The state must " +
			"identify an open consent, and the browser must have the cookie from the handoff. The router uses each " +
			"consent one time. Then the router exchanges the code and sends the browser to the return_url of the " +
			"consent, or to the dashboard if the consent has no return_url. The router adds connection_id and " +
			"status to the query. Available statuses: \"connected\", \"denied\", \"failed\", \"account_mismatch\", " +
			"\"awaiting_confirmation\". With awaiting_confirmation, the router has not stored the grant yet: the query " +
			"also has authorization_id and confirmation_code, which the client of the session sends in a confirm_consent " +
			"frame (require_consent_confirmation in the app policy). " +
			"With account_mismatch, the provider account is not the account of the connection, and the router " +
			"stores no new credential. For a connector that checks the email of the owner, the first consent of a " +
			"user-owned connection also ends with account_mismatch if the email of the provider account is not the " +
			"email of the user who owns the connection, or if the provider did not verify it. It has no authentication. The provider sends the browser to it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "state", In: "query", Description: "The state from the authorize URL.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "code", In: "query", Description: "The authorization code from the provider.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "iss", In: "query", Description: "The issuer that the provider sends (RFC 9207).", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "error", In: "query", Description: "The error code from the provider, for example access_denied.", Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"302": {Description: "The browser goes to the return_url of the consent, or to the dashboard"},
			"400": {Ref: "#/components/responses/BadRequest"},
			"403": {Description: "The consent started in another browser"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "getConnectorClientMetadata",
		Method:      http.MethodGet,
		Path:        ConnectorClientMetadataPath,
		Summary:     "Get the OAuth client metadata of the router",
		Description: "Returns the OAuth Client ID Metadata Document of the router. The URL of this document is the " +
			"client_id of the router. An authorization server that supports these documents gets it. If the public " +
			"URL of the router does not use https, the response is a 404. It has no authentication. Only the " +
			"provider calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"200": {Description: "The document", Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}}},
			"404": {Ref: "#/components/responses/NotFound"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveConnectorEvent",
		Method:      http.MethodPost,
		Path:        connectorEventsPath + "{connector_id}",
		Summary:     "Receive an event of a built-in connector",
		Description: "Receives the events that a provider sends for a built-in connector, for example the " +
			"tokens_revoked and app_uninstalled events that Slack sends to the Request URL of the Slack app of " +
			"the operator. The router checks each request with the verifier of the connector manifest " +
			"(channel.verifier) and the secret of the operator. A request without a valid signature changes " +
			"nothing. The router answers a URL verification with its challenge as text/plain. If an event ends " +
			"a grant, the connections of that provider account that the app of the operator connected go to " +
			"needs_reauthorization, except connections that connected after the event. The router writes each message that an agent answers into the thread " +
			"channel of its external thread in Stream Chat, and drops a message that the provider sends again. The " +
			"body must be 256 KiB or smaller. It has no authentication. Only the provider calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "connector_id", In: "path", Description: "The ID of a built-in connector, for example slack.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The router accepted the event, or the body is the challenge of a URL verification", Content: map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"401": {Description: "The request is not signed by the provider, or its signed timestamp is more than the max_age of the manifest from the time of the router"},
			"404": {Description: "This connector does not accept events at this URL"},
			"413": {Description: "The event is larger than 256 KiB"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveProviderAppEvent",
		Method:      http.MethodPost,
		Path:        providerAppEventsPath + "{connector_id}/{provider_app_id}",
		Summary:     "Receive an event of a provider app",
		Description: "Receives the events that a provider sends for the provider app of one customer, for example " +
			"to the Request URL of the Slack app of a customer. The router checks each request with the verifier " +
			"of the connector manifest (channel.verifier) and the signing secret of that app. An event that is " +
			"signed for another app gets a 401 and changes nothing. If the provider app does not exist, the " +
			"response is the same 401. The router answers a URL verification with " +
			"its challenge as text/plain. If an event ends a grant, the connections of the customer to that " +
			"provider account go to needs_reauthorization, except connections that connected after the event. " +
			"The router writes each message that an agent answers into the thread channel of its external thread " +
			"in Stream Chat, and drops a message that the provider sends again. The router also forwards each event to the event " +
			"destinations of the customer. The body must be 256 KiB or smaller. It has no authentication. Only " +
			"the provider calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "connector_id", In: "path", Description: "The ID of the connector of the provider app, for example slack_bot.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "provider_app_id", In: "path", Description: "The ID at the end of the events URL. It is the record's events ID. For a record that has no events ID, it is the ID of the app at the provider, for example a Slack app ID.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The router accepted the event, or the body is the challenge of a URL verification", Content: map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"401": {Description: "The request is not signed with the signing secret of the app, or its signed timestamp is more than the max_age of the manifest from the time of the router. The response is the same if the provider app does not exist or its connector does not accept events at this URL."},
			"404": {Description: "This deployment has no connectors, so it does not accept events at this URL"},
			"413": {Description: "The event is larger than 256 KiB"},
		},
	})
	// The direct-call proxy is one route for every method a provider's API takes, so it is one
	// operation per method. Its path runs on past {path}, which a Huma operation cannot route.
	errorBody := map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}
	for _, method := range proxyMethods {
		var body *huma.RequestBody
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch {
			// Any body of any media type, forwarded as it came with its Content-Type.
			body = &huma.RequestBody{
				Description: "The body for the provider, of any media type. It must be 1 MiB or smaller.",
				Content:     map[string]*huma.MediaType{"*/*": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}},
			}
		}
		document.AddOperation(&huma.Operation{
			OperationID: "proxyConnection" + method[:1] + strings.ToLower(method[1:]),
			Method:      method,
			Path:        connectionProxyPath + "{path}",
			Summary:     "Call the provider of a connection (" + method + ")",
			Description: "Sends the request to the api_base of the connector, with path added after it. The response " +
				"is the response of the provider: its status, headers and body. " +
				"The router removes its own headers and query parameters before it sends the request: the headers Authorization, " +
				"Sec-WebSocket-Protocol, X-Api-Key, Stream-Auth-Type, X-Customer-Id, X-Stream-Server-Token, X-Stream-Server-Token-Key, " +
				"X-Stream-User-Id, X-Stream-User-Email, X-Stream-Organization-Id, X-Stream-App-Id and X-Stream-Hook-App, and the " +
				"query parameters api_key, token, customer_id and user_id. It also removes the hop-by-hop and forwarding headers. Then it adds the " +
				"credential of the connection. If the provider answers 401 and the auth scheme can renew the " +
				"credential, the router renews it and sends the request again one time. In a Link header of the " +
				"response, each URL under api_base changes to the same URL under this operation. If the router has no " +
				"public URL, the response has no Link header.\n\n" +
				"If the provider answers 429 and the connector has a rate limit, the router sends no call under that " +
				"rate limit to the provider until the Retry-After time passes. It answers each such call with a 429. By default, " +
				"the router allows 60 direct calls a minute from one app to one connector. A deployment can change " +
				"this limit. A call above the limit gets a 429 with Retry-After, and the router does not send it. " +
				"The path must not have a dot segment (also escaped), an escaped slash (%2F) or a backslash (also " +
				"escaped as %5C). A generated client escapes a slash in path to %2F, so it can call only a path with one " +
				"segment, for example chat.postMessage. For a longer path, use the SDK of the provider or an HTTP client. " +
				"The body must be 1 MiB or smaller.\n\n" +
				"To use the SDK of the provider, set this URL as its base URL. Set a server-side JWT as its bearer " +
				"token. Add the public API key of the app as the api_key query parameter. The backend of the app can " +
				"call a connection that the app owns. For a connection that a user owns, only a backend that acts " +
				"for that user (the user_id claim of the JWT) can call it. Each call that the router sends adds a " +
				"proxy_call event to the audit log of the connector (listConnectorAudit). A client device cannot call it.",
			Parameters: []*huma.Param{
				{Name: "id", In: "path", Description: "The ID of the connection.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
				{Name: "path", In: "path", Description: "The path at the provider under api_base, escaped as in the URL. It can contain slashes, for example chat.postMessage or repos/octo/hello/issues.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			},
			RequestBody: body,
			Responses: map[string]*huma.Response{
				"200": {Description: "The response of the provider, unchanged. Its status can be any status, including 401 and 429."},
				"400": {Ref: "#/components/responses/BadRequest"},
				"401": {Ref: "#/components/responses/Unauthorized"},
				"403": {Ref: "#/components/responses/Forbidden"},
				"404": {Ref: "#/components/responses/NotFound"},
				"409": {Description: "The connection is not connected, or the connector no longer takes the owner.type of the connection", Content: errorBody},
				"413": {Description: "The body is larger than 1 MiB", Content: errorBody},
				"429": {Description: "The provider told the router to wait, or the calls of the app to this connector are above the limit for one minute. Send the call again after the number of seconds in Retry-After.", Content: errorBody},
				"503": {Description: "The call did not reach the provider, or the response of the provider did not come back", Content: errorBody},
			},
		})
	}
	document.AddOperation(&huma.Operation{
		OperationID: "answerProviderAppHandshake",
		Method:      http.MethodGet,
		Path:        providerAppEventsPath + "{connector_id}/{provider_app_id}",
		Summary:     "Answer the handshake of a provider app",
		Description: "Answers the check that a provider does on the events URL of a provider app before it sends " +
			"events, for example the Verify Token check of Meta for the WhatsApp webhook of a customer. Only a " +
			"connector whose manifest declares channel.handshake answers it. The verify token is the ID of the " +
			"app at the provider, also when the URL ends in an events ID. The router still checks each event with the secret of the app. If hub.mode " +
			"is subscribe, hub.verify_token is the ID of the provider app, and hub.challenge has only digits, the " +
			"response is the challenge as text/plain. In every other case, for example a query that does not " +
			"match or a provider app that does not exist, the response is a 405. It has no authentication. Only the provider calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "connector_id", In: "path", Description: "The ID of the connector of the provider app, for example whatsapp.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "provider_app_id", In: "path", Description: "The ID at the end of the events URL. It is the record's events ID. For a record that has no events ID, it is the ID of the app at the provider, for example a Meta app ID.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "hub.mode", In: "query", Description: "The mode of the check. It must be \"subscribe\".", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "hub.verify_token", In: "query", Description: "The verify token. It must be the ID of the provider app.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "hub.challenge", In: "query", Description: "The challenge to return. It must have only digits.", Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The challenge", Content: map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"405": {Description: "This URL does not answer the query: the query does not match the handshake, the provider app does not exist, its connector has no handshake, or the deployment has no connectors."},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveConnectionEvent",
		Method:      http.MethodPost,
		Path:        mcpevents.Path + "{token}",
		Summary:     "Receive an MCP event of a connection",
		Description: "Receives the events that the MCP server of a connection sends for the subscriptions of the " +
			"connector bindings of an agent config. The server signs each delivery with Standard Webhooks (MCP " +
			"Events, a draft). The token in the path identifies the subscription. The router checks each delivery " +
			"with the secret of that subscription. The router answers a verification with its challenge. For each " +
			"new event, the router opens a text conversation from the agent config. For an event that the router " +
			"already received, it opens no second conversation. The body must be 256 KiB or smaller. It has no " +
			"authentication. Only the MCP server calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "token", In: "path", Description: "The token of the subscription.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The challenge of a verification, an event that the router already received, or a notification that the router ignores"},
			"202": {Description: "The router accepted the event and opens a conversation for it"},
			"400": {Description: "The delivery is not JSON, or it is not an event of this subscription"},
			"401": {Description: "The delivery is not signed with the secret of the subscription"},
			"410": {Description: "The subscription does not exist, its connection is disconnected or deleted, or the agent no longer subscribes to the event. Stop the deliveries to this URL."},
			"413": {Description: "The delivery is larger than 256 KiB"},
			"503": {Description: "The router cannot accept the delivery now, for example because the connection waits for a renewal. Send the delivery again later."},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "verifyChannelHook",
		Method:      http.MethodGet,
		Path:        channels.HookPath + "{token}",
		Summary:     "Answer the webhook check of a channel",
		Description: "Answers the check that WhatsApp does before it sends messages to a line. The token in the path " +
			"identifies the line. If hub.verify_token is the verify token of the line, the response is hub.challenge " +
			"as text. It has no authentication. Only the provider calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "token", In: "path", Description: "The webhook token of the line.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "hub.mode", In: "query", Description: "The mode of the check. It must be \"subscribe\".", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "hub.verify_token", In: "query", Description: "The verify token. It must be the verify token of the line.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "hub.challenge", In: "query", Description: "The challenge to return. It must have only digits.", Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The challenge", Content: map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"403": {Description: "The query does not match the check of this line: another mode or verify token, a challenge that does not have only digits, or a line that is not a WhatsApp line"},
			"410": {Description: "No line is connected at this URL"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveChannelMessage",
		Method:      http.MethodPost,
		Path:        channels.HookPath + "{token}",
		Summary:     "Receive a message on a channel",
		Description: "Receives the messages that people send to a line of the app, from WhatsApp, Telnyx or Linq. " +
			"The token in the path identifies the line. The router checks each delivery with the signing secret of " +
			"the line. For each new message with text, the agent config that has the number under `channels` " +
			"answers, and the answer goes back over the channel. The agent does not answer a message in a group " +
			"chat. The router drops a message that the provider sends again. The body must be 256 KiB or smaller. " +
			"It has no authentication. Only the provider calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "token", In: "path", Description: "The webhook token of the line.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"202": {Description: "The router accepted the delivery"},
			"400": {Description: "The body is not a delivery of this provider"},
			"401": {Description: "The delivery is not signed with the secret of this line"},
			"410": {Description: "No line is connected at this URL. Stop the deliveries to this URL."},
			"413": {Description: "The delivery is larger than 256 KiB"},
			"503": {Description: "The router cannot queue the message now. Send the delivery again later."},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveDLCReport",
		Method:      http.MethodPost,
		Path:        dlc.HookPath,
		Summary:     "Receive a 10DLC registration report",
		Description: "Receives a report from Telnyx about a 10DLC brand or campaign that this router registered. " +
			"The operation has no authentication. The router checks the Ed25519 signature of Telnyx on each report. " +
			"The signed timestamp must be within 5 minutes of the current time. " +
			"The router reads only the campaign ID or the brand ID from the report. " +
			"It gets the current state of the campaign from Telnyx. " +
			"Only Telnyx calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"204": {Description: "The router accepted the report"},
			"400": {Description: "This deployment has no 10DLC registration"},
			"401": {Description: "The report has no valid Telnyx signature, or this deployment cannot check it"},
			"413": {Description: "The report is larger than 64 KiB"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveTelnyxCall",
		Method:      http.MethodPost,
		Path:        telnyxCallHookPath,
		Summary:     "Receive a Telnyx call",
		Description: "Receives each call to a number on the TeXML application of this router, and answers with " +
			"the TeXML for the call. The operation has no authentication. The router checks the Ed25519 signature " +
			"of Telnyx on each call. The signed timestamp must be within 5 minutes of the current time.\n\n" +
			"The TeXML contains an instruction to dial the Stream SIP trunk of the number, to reject the call, or to hang up. " +
			"The router rejects the call if the telephony of the app is suspended or if the organization cannot " +
			"pay for the call. In other cases where the router cannot dial the trunk, it hangs up. Examples: a call " +
			"that is not inbound, a call for another TeXML application, a call to an unknown number, and a copy of " +
			"a call that the router already answered. The router sends the trunk credentials only in the answer " +
			"to a signed call. Only Telnyx calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"200": {Description: "TeXML with an instruction to dial the trunk of the number, to reject the call, or to hang up", Content: map[string]*huma.MediaType{"application/xml": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"400": {Description: "This deployment cannot check Telnyx signatures"},
			"401": {Description: "The call has no valid Telnyx signature"},
			"413": {Description: "The call is larger than 64 KiB"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveTelnyxEvent",
		Method:      http.MethodPost,
		Path:        telnyxEventsHookPath,
		Summary:     "Receive a Telnyx account event",
		Description: "Receives the events of the Telnyx account from its notification channel, for example a " +
			"port-out or a number order. The operation has no authentication. The router checks the Ed25519 " +
			"signature of Telnyx on each event. The signed timestamp must be within 5 minutes of the current " +
			"time. The router logs and counts each event. Only Telnyx calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"204": {Description: "The router counted the event"},
			"400": {Description: "This deployment cannot check Telnyx signatures, or the signed body is not a Telnyx event"},
			"401": {Description: "The event has no valid Telnyx signature"},
			"413": {Description: "The event is larger than 64 KiB"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveTwilioCall",
		Method:      http.MethodPost,
		Path:        twilioCallHookPath,
		Summary:     "Receive a Twilio call",
		Description: "Receives each call to a Twilio number of this router, and answers with the TwiML for the " +
			"call. The operation has no authentication. The router checks the X-Twilio-Signature header on each " +
			"call. Twilio makes this signature with the Auth Token of the account, over the full URL and the " +
			"form fields.\n\n" +
			"The TwiML contains an instruction to dial the Stream SIP trunk of the number, to reject the call, or to hang up. " +
			"The router rejects the call if the telephony of the app is suspended or if the organization cannot " +
			"pay for the call. In other cases where the router cannot dial the trunk, it hangs up. Examples: a call " +
			"for another Twilio account, a call that is not inbound, a call to an unknown number, and a copy of a " +
			"call that the router already answered. The router sends the trunk credentials only in the answer to " +
			"a signed call. Only Twilio calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"200": {Description: "TwiML with an instruction to dial the trunk of the number, to reject the call, or to hang up", Content: map[string]*huma.MediaType{"application/xml": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"400": {Description: "This deployment cannot check Twilio signatures, or the body is not a form"},
			"401": {Description: "The call has no valid Twilio signature"},
			"413": {Description: "The call is larger than 64 KiB"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveTwilioEvent",
		Method:      http.MethodPost,
		Path:        twilioEventsHookPath,
		Summary:     "Receive a Twilio account event",
		Description: "Receives the Monitor alerts (the Debugger webhook) and the usage trigger callbacks of the " +
			"Twilio account, as form posts. The operation has no authentication. The router checks the " +
			"X-Twilio-Signature header on each event, as for a Twilio call.\n\n" +
			"The router logs and counts each event. If the router counted an alert with the same Sid in the last " +
			"hour, it does not count the alert again. Only Twilio calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"204": {Description: "The router counted the event, or it counted an alert with the same Sid in the last hour"},
			"400": {Description: "This deployment cannot check Twilio signatures, the body is not a form, or the signed form is not a Monitor alert or a usage trigger callback"},
			"401": {Description: "The event has no valid Twilio signature"},
			"413": {Description: "The event is larger than 1 MiB"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveChatDelivery",
		Method:      http.MethodPost,
		Path:        chatInboundPath,
		Summary:     "Receive a Stream Chat delivery",
		Description: "Receives each new message that a person writes in an agent channel. Stream Chat sends it. The " +
			"body is a message.new event with the app_id of the app of the message. The router puts the message in a " +
			"queue and answers 200. Then a worker answers the message, as for the message webhook. If the webhook or " +
			"an earlier delivery brought the same message, the router does not queue it again.\n\n" +
			"For a message.deleted event, the router deletes its copies of the message, also in hidden branches, and " +
			"answers 200. If it cannot delete them, the response is a 503, and Stream sends the event again. The " +
			"router answers 200 to other events and does nothing.\n\n" +
			"The operation has no authentication. Stream signs each delivery with " +
			"a private key, as in the Standard Webhooks specification. The router checks the signature with the " +
			"public key. The headers are webhook-id, webhook-timestamp and webhook-signature. The timestamp must be " +
			"5 minutes or less from the time of the router. The signature is a v1a Ed25519 signature of " +
			"id.timestamp.body. Only Stream has the private key: the API secret, a token or the API key of an app " +
			"cannot sign a delivery. On a deployment without a delivery key, the response is a 400. Only Stream " +
			"calls it.",
		Security: []map[string][]string{},
		Responses: map[string]*huma.Response{
			"200": {Description: "The message is in the queue or was already delivered, its copies are deleted, or the router does not act on the event"},
			"400": {Description: "This deployment has no delivery key or does not serve the app, the body is not JSON with app_id, or the new message has no id"},
			"401": {Description: "The delivery does not have a valid Stream signature, or its timestamp is more than 5 minutes from the time of the router"},
			"413": {Description: "The delivery is larger than 1 MiB"},
			"503": {Description: "The router does not know its Stream app yet, or cannot queue the message or delete its copies. Stream sends the delivery again"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveCallStatus",
		Method:      http.MethodPost,
		Path:        "/v1/phone/status/{token}",
		Summary:     "Receive the status of a placed call",
		Description: "Receives the status of a call that the router placed, from the vendor that placed it. " +
			"The operation has no authentication. The token in the path is the only proof. The router makes the " +
			"token when it places the call, and the token is valid only for that call. If the status means that " +
			"nobody answered, the router ends the session of the call. Only the vendor of the call calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "token", In: "path", Description: "The token of the placed call, from the URL that the router gave the vendor.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"204": {Description: "The router recorded the status"},
			"400": {Description: "This deployment has no telephony, or the router cannot read the status"},
			"409": {Description: "No placed call waits for a status with this token"},
			"413": {Description: "The status is larger than 64 KiB"},
			"503": {Description: "The router cannot reach the region of the call", Content: errorBody},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "receiveCallMachine",
		Method:      http.MethodPost,
		Path:        "/v1/phone/machine/{token}",
		Summary:     "Receive the answering machine result of a placed call",
		Description: "Receives from the vendor that placed a call whether a person or an answering machine " +
			"answered. The vendor gets this URL only if the call request set detect_voicemail to true. " +
			"The operation has no authentication. The token in the path is the only proof. The router makes the " +
			"token when it places the call, and the token is valid only for that call. " +
			"Only the vendor of the call calls it.",
		Security: []map[string][]string{},
		Parameters: []*huma.Param{
			{Name: "token", In: "path", Description: "The token of the placed call, from the URL that the router gave the vendor.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"204": {Description: "The router accepted the result"},
			"400": {Description: "This deployment has no telephony, or the router cannot read the result"},
			"409": {Description: "No placed call has this token, or its vendor does not detect answering machines"},
			"413": {Description: "The result is larger than 64 KiB"},
			"503": {Description: "The router cannot reach the region of the call", Content: errorBody},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "listAgentLogs",
		Method:      http.MethodGet,
		Path:        "/v1/agents/logs",
		Summary:     "List the agent logs",
		Description: "Lists the logs of your agents, newest first. The logs in the list have no details: use getAgentLog " +
			"to get them. To get the logs that the router records after this list, open streamAgentLogs with " +
			"resume_cursor. A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "config_id", In: "query", Description: "The ID of an agent config. The list has only the logs of this agent config.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "session_id", In: "query", Description: "The ID of a session. The list has only the logs of this session.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "user_id", In: "query", Description: "The ID of a user. The list has only the logs of this user.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "severity", In: "query", Description: "The lowest severity in the list. With info, the list has all logs. With warn, the list has warnings and errors. With error, the list has only errors.", Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"info", "warn", "error"}}},
			{Name: "source", In: "query", Description: "The sources of the logs, separated by commas. Available sources: \"user\", \"agent\", \"tool\", \"system\".", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "q", In: "query", Description: "Text to find in the log messages. The search ignores case.", Schema: &huma.Schema{Type: huma.TypeString, MaxLength: itemLimit(256)}},
			{Name: "from", In: "query", Description: "The start of the time range. The list has only the logs from this time or later.", Schema: &huma.Schema{Type: huma.TypeString, Format: "date-time"}},
			{Name: "to", In: "query", Description: "The end of the time range. The list has only the logs from before this time. It must be after from.", Schema: &huma.Schema{Type: huma.TypeString, Format: "date-time"}},
			{Name: "region", In: "query", Description: "The region of the logs. Each region stores the logs of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region. If you set session_id, the router uses the region of the session.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "cursor", In: "query", Description: "The next_cursor of the previous page.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "limit", In: "query", Schema: &huma.Schema{Type: huma.TypeInteger, Minimum: bound(1), Maximum: bound(250), Default: 250}},
		},
		Responses: map[string]*huma.Response{
			"200": {Headers: map[string]*huma.Param{shardHeader: {Description: "The region of the router that answered. It is absent on a deployment without regions.", Schema: &huma.Schema{Type: huma.TypeString}}}, Description: "A page of logs, newest first", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[AgentLogPage](), true, "")}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"503": {Description: "The log storage is not available, or the router cannot reach the region of the request or of the session (shard_unavailable).", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "getAgentLog",
		Method:      http.MethodGet,
		Path:        "/v1/agents/logs/{id}",
		Summary:     "Get an agent log",
		Description: "Returns one log of your agents, with its details. A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "id", In: "path", Description: "The ID of the log.", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "region", In: "query", Description: "The region of the log. Each region stores the logs of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region.", Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Headers: map[string]*huma.Param{shardHeader: {Description: "The region of the router that answered. It is absent on a deployment without regions.", Schema: &huma.Schema{Type: huma.TypeString}}}, Description: "The log, with its details", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[AgentLog](), true, "")}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"503": {Description: "The log storage is not available, or the router cannot reach the region of the request (shard_unavailable).", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"404": {Ref: "#/components/responses/NotFound"},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "streamAgentLogs",
		Method:      http.MethodGet,
		Path:        "/v1/agents/logs/stream",
		Summary:     "Stream the agent logs",
		Description: "Sends the logs of your agents that come after the cursor, oldest first, as server-sent events. " +
			"Then it sends new logs when the router records them. The filters are the same as in listAgentLogs. " +
			"A logs event has a list of logs. A checkpoint event has dropped_logs. With a checkpoint event, the " +
			"cursor moves forward. " +
			"A reset event means that the log history changed. After a reset event, the stream ends: get the list " +
			"again and open a new stream with its resume_cursor. " +
			"Each event has an id. To continue after a lost connection, set the last id in the Last-Event-ID header. " +
			"You must set cursor or the Last-Event-ID header. Otherwise, the response is a 400. A client device " +
			"cannot call it.",
		Parameters: []*huma.Param{
			{Name: "config_id", In: "query", Description: "The ID of an agent config. The stream has only the logs of this agent config.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "session_id", In: "query", Description: "The ID of a session. The stream has only the logs of this session.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "user_id", In: "query", Description: "The ID of a user. The stream has only the logs of this user.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "severity", In: "query", Description: "The lowest severity in the stream. With info, the stream has all logs. With warn, the stream has warnings and errors. With error, the stream has only errors.", Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"info", "warn", "error"}}},
			{Name: "source", In: "query", Description: "The sources of the logs, separated by commas. Available sources: \"user\", \"agent\", \"tool\", \"system\".", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "q", In: "query", Description: "Text to find in the log messages. The search ignores case.", Schema: &huma.Schema{Type: huma.TypeString, MaxLength: itemLimit(256)}},
			{Name: "from", In: "query", Description: "The start of the time range. The stream has only the logs from this time or later.", Schema: &huma.Schema{Type: huma.TypeString, Format: "date-time"}},
			{Name: "to", In: "query", Description: "The end of the time range. The stream has only the logs from before this time. It must be after from.", Schema: &huma.Schema{Type: huma.TypeString, Format: "date-time"}},
			{Name: "region", In: "query", Description: "The region of the logs. Each region stores the logs of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region. If you set session_id, the router uses the region of the session.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "cursor", In: "query", Description: "The resume_cursor from listAgentLogs. The Last-Event-ID header replaces it.", Schema: &huma.Schema{Type: huma.TypeString}},
			{Name: "Last-Event-ID", In: "header", Description: "The id of the last event that you received. It replaces cursor.", Schema: &huma.Schema{Type: huma.TypeString}},
		},
		Responses: map[string]*huma.Response{
			"200": {Headers: map[string]*huma.Param{shardHeader: {Description: "The region of the router that answered. It is absent on a deployment without regions.", Schema: &huma.Schema{Type: huma.TypeString}}}, Description: "Server-sent events: logs, checkpoint and reset", Content: map[string]*huma.MediaType{"text/event-stream": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"503": {Description: "The log storage is not available, or the router cannot reach the region of the request or of the session (shard_unavailable).", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "exportData",
		Method:      http.MethodGet,
		Path:        "/v1/data/export",
		Summary:     "Export the data of an app",
		Description: "Exports the data of the calling app as newline-delimited JSON. Each line is one row: " +
			"`{\"table\": ..., \"row\": {...}}`. The last line is `{\"cursor\": ..., \"customer\": ..., \"at\": ...}`. " +
			"If the export has no cursor line, it is not complete: run it again.\n" +
			"The rows are a snapshot of one moment. The export starts to record the changes of the app, so " +
			"listDataChanges can continue from the cursor.\n" +
			"The export does not contain API keys, provider keys, custom models, OAuth clients or other secrets: " +
			"add them again on the new deployment. After an import, each connection must be authorized again. " +
			"The export does not contain audio files, for example call recordings. A voice has no recording " +
			"after an import: add a recording and prepare the voice again.\n" +
			"An app can run one export at a time on a router. A router runs four exports or fewer at a time. " +
			"An export stops after one hour, or when the client does not read a line for one minute. " +
			"On a deployment with regions, the response is a 400 not_configured. If the router runs without " +
			"authentication, the response is a 403. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The export, as a stream", Content: map[string]*huma.MediaType{"text/plain": {Schema: &huma.Schema{Type: huma.TypeString}}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"409": {Description: "An export of this app runs on this router now: wait for it to end.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"503": {Description: "The deployment has no database, or the export cannot run now: try again. For example, the router runs four exports, or a write that started before the export did not end in 30 seconds.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "importData",
		Method:      http.MethodPost,
		Path:        "/v1/data/import",
		Summary:     "Import data",
		Description: "Writes an export, or the changes from listDataChanges, into this deployment. The body is " +
			"newline-delimited JSON. Each line must be 64 MiB or smaller. A line of changes has the field change " +
			"and no field row. The router writes each row under the calling app, for any app in the file. If a row " +
			"refers to a row that the file and the app do not have here, the response is a 400.\n" +
			"If the app already has data in this deployment, the router refuses the rows of an export with a " +
			"409 conflict, before it writes them. With full=true, the router writes the rows over the stored data. " +
			"With full=true, an import of the same export two times gives the same result as one import. To " +
			"continue an import that stopped, run it again with full=true. The router applies changes with any data " +
			"that the app has.\n" +
			"If another app on this deployment already has a number of the SIP trunk of this app, the router does " +
			"not write the number. The import continues. The number is not in rows. Add it to a trunk with addTrunkNumber after the move.\n" +
			"An app can run one import at a time on a router. A router runs four imports or fewer at a time. " +
			"If the router runs without authentication, the response is a 403. A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "full", In: "query", Description: "If true, the router writes the rows of an export over the stored data of the app.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
		},
		RequestBody: &huma.RequestBody{
			Required: true,
			Content: map[string]*huma.MediaType{
				"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
			},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The result of the import", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[DataImport](), true, "")}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"409": {Description: "With import_running, an import of this app runs on this router now. With conflict, the file has the rows of an export, the app already has data here, and full is not true.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"413": {Description: "A line of the file is larger than 64 MiB.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"503": {Description: "The deployment has no database, or the router runs four imports now: try again.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"504": {Description: "A line of the file did not arrive in one minute. The router can have written the lines before it.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "uploadKnowledgeFile",
		Method:      http.MethodPost,
		Path:        knowledgeFilesPath,
		Summary:     "Upload a knowledge file",
		Description: "Uploads a file to a knowledge base. Send the file as multipart/form-data, in a part named file. " +
			"Available formats: PDF, DOCX, DOC, XLSX, RTF, ODT, Markdown and plain text. The router finds the " +
			"format from the first bytes of the file. If these bytes show another format, for example an image, " +
			"the response is a 400. If the account cannot pay for the reading, the router refuses the upload " +
			"before it receives the file.\n" +
			"The response is a 202 with the document in the pending state. The router reads the file in the " +
			"background, and reads scanned pages, figures and pictures with an OCR model. The router bills this " +
			"work. Get the document with getKnowledgeDocument until its state is indexed or failed. A failed " +
			"document has an error with the reason.\n" +
			"The source identifies the document. An upload with the same source replaces the document. Until the " +
			"router reads the new file, the old passages are still available. The router deletes the file after it " +
			"reads it. A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "namespace", In: "query", Required: true, Description: "The knowledge base of the file.", Schema: &huma.Schema{Type: huma.TypeString, MinLength: itemLimit(1)}},
			{Name: "source", In: "query", Description: "The name of the document. The router stores the passages under this name. Defaults to the filename of the file part. If the file part has no filename, you must set it.", Schema: &huma.Schema{Type: huma.TypeString, MaxLength: itemLimit(maxKnowledgeSource)}},
		},
		RequestBody: &huma.RequestBody{
			Required: true,
			Content: map[string]*huma.MediaType{
				"multipart/form-data": {Schema: &huma.Schema{
					Type:     huma.TypeObject,
					Required: []string{"file"},
					Properties: map[string]*huma.Schema{
						"file": {Type: huma.TypeString, Format: "binary", Description: "The file. It must be 50 MiB or smaller."},
					},
				}},
			},
		},
		Responses: map[string]*huma.Response{
			"202": {Description: "The document, in the pending state until the router reads the file", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[IndexedKnowledgeDocument](), true, "")}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"413": {Description: "The file is larger than 50 MiB.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"503": {Description: "The router cannot accept or store the file now: try again.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
		},
	})
	document.AddOperation(&huma.Operation{
		OperationID: "listDataChanges",
		Method:      http.MethodGet,
		Path:        "/v1/data/changes",
		Summary:     "List the data changes",
		Description: "Lists the changes to the data of the calling app after a cursor, oldest first. Apply them on the " +
			"deployment that imported the export. A change has the full row as it is now, so a change that you " +
			"apply two times gives the same result as one time. The list has a change only after all older " +
			"transactions end, so the cursor does not skip a change.\n" +
			"The router records the changes of an app after an export or a call of this operation, for 7 days by " +
			"default. Each call extends this time. The router deletes changes that are older than this time. " +
			"If the changes after the cursor are not stored, the response is a 410: export again.\n" +
			"On a deployment with regions, the response is a 400 not_configured. If the router runs without " +
			"authentication, the response is a 403. A client device cannot call it.",
		Parameters: []*huma.Param{
			{Name: "after", In: "query", Description: "The cursor of the previous page, or the cursor of the export. Defaults to 0.", Schema: &huma.Schema{Type: huma.TypeInteger, Format: "int64"}},
			{Name: "limit", In: "query", Schema: &huma.Schema{Type: huma.TypeInteger, Minimum: bound(1), Maximum: bound(1000), Default: 500}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The changes after the cursor", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[DataChangePage](), true, "")}}},
			"400": {Ref: "#/components/responses/BadRequest"},
			"401": {Ref: "#/components/responses/Unauthorized"},
			"403": {Ref: "#/components/responses/Forbidden"},
			"410": {Description: "The changes after the cursor are not stored now: export again.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
			"503": {Description: "The deployment has no database, or a write that started before the recording did not end in 30 seconds: try again.", Content: map[string]*huma.MediaType{"application/json": {Schema: registry.Schema(reflect.TypeFor[ErrorResponse](), true, "")}}},
		},
	})
}

// bound is a numeric limit on a parameter.
func bound(value float64) *float64 {
	return &value
}

// AgentLogPage is the AgentLogPage schema.
type AgentLogPage struct {
	Coverage     string     `json:"coverage" doc:"A note about the time range that the logs cover."`
	DroppedLogs  int64      `json:"dropped_logs" doc:"The number of log entries, of all apps, that this router dropped since it started. If it is more than 0, some logs can be missing."`
	HasMore      bool       `json:"has_more" doc:"If true, more logs exist. To get the next page, set cursor to next_cursor."`
	Items        []AgentLog `json:"items" nullable:"false" doc:"The logs, newest first. They have no details: use getAgentLog to get them."`
	NextCursor   string     `json:"next_cursor" doc:"The cursor of the next page. It is empty if has_more is false."`
	ResumeCursor string     `json:"resume_cursor" doc:"The cursor for streamAgentLogs. The stream sends the logs that the router records after this list."`
}

// DataChangePage is the DataChangePage schema.
type DataChangePage struct {
	CaughtUp *bool        `json:"caught_up,omitempty" doc:"If true, the page has fewer changes than limit, and no more changes exist now. To switch to the new deployment, point your SDKs to it. Then read the changes until caught_up is true again, and stop."`
	Changes  []DataChange `json:"changes" nullable:"false"`
	Cursor   int64        `json:"cursor" doc:"The value of after for the next request."`
}

// DataImport is the DataImport schema.
type DataImport struct {
	Cursor      *int64            `json:"cursor,omitempty" doc:"The cursor from the last line of the export. Use it as after in listDataChanges on the source deployment. It is null if the file has no cursor line, for example a batch of changes."`
	Rows        int64             `json:"rows" doc:"The number of rows and changes that the import wrote."`
	Skipped     []string          `json:"skipped,omitempty" nullable:"false" doc:"The rows that the import did not write, as table and primary key, for example connector_definitions:{\"id\":\"custom_crm\",\"revision\":1}. Each skipped row is a custom connector definition with the scheme oauth2_client_credentials. No connection can use such a definition. The list has 100 items or fewer."`
	SkippedMore int64             `json:"skipped_more,omitempty" doc:"The number of rows that the import did not write and that are not in skipped."`
	Tables      *map[string]int64 `json:"tables,omitempty" doc:"The number of rows and changes that the import wrote to each table."`
}
