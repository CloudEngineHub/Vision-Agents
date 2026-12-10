from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    interim: bool | Unset = False,
    decisions: bool | Unset = True,
    replay_pending_tools: bool | Unset = False,
    tools: str | Unset = UNSET,
    resumable: bool | Unset = False,
    cursor: str | Unset = UNSET,
    request_id: str | Unset = UNSET,
    healthcheck: bool | Unset = False,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["interim"] = interim

    params["decisions"] = decisions

    params["replay_pending_tools"] = replay_pending_tools

    params["tools"] = tools

    params["resumable"] = resumable

    params["cursor"] = cursor

    params["request_id"] = request_id

    params["healthcheck"] = healthcheck

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/sessions/{id}/events".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 101:
        response_101 = cast(Any, None)
        return response_101

    if response.status_code == 401:
        response_401 = ErrorResponse.from_dict(response.json())

        return response_401

    if response.status_code == 403:
        response_403 = ErrorResponse.from_dict(response.json())

        return response_403

    if response.status_code == 404:
        response_404 = ErrorResponse.from_dict(response.json())

        return response_404

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[Any | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    interim: bool | Unset = False,
    decisions: bool | Unset = True,
    replay_pending_tools: bool | Unset = False,
    tools: str | Unset = UNSET,
    resumable: bool | Unset = False,
    cursor: str | Unset = UNSET,
    request_id: str | Unset = UNSET,
    healthcheck: bool | Unset = False,
) -> Response[Any | ErrorResponse]:
    """Watch a session and answer its tool calls

     Opens a WebSocket for the events of a session. The client also answers the tool calls of the session
    on it. OpenAPI cannot describe the frames after the upgrade. Each frame is a JSON object with a
    `type` and the fields of that event.
    The router sends these frames: `joined`, `participant_joined`, `participant_left`, `speech_started`,
    `speech_stopped`, `hearing`, `heard`, `responding`, `response_delta`, `reasoning_delta`, `ui_delta`,
    `ui_completed`, `responded`, `blocked`, `said`, `speaking`, `spoke`, `turn`, `model_call`,
    `decision`, `delegated`, `task_settled`, `task_cancelled`, `tool_call`, `tool_cancel`, `tool_held`,
    `tool_updated`, `tool_started`, `tool_ran`, `tool_call.started`, `tool_call.progress`,
    `tool_call.finished`, `tool_approval_ignored`, `tool_result_ignored`, `transferred`, `pressed`,
    `looked_up`, `backchannel`, `interrupted`, `overlap_decided`, `conversation_compacted`,
    `models_changed`, `connector_unavailable`, `connector_scope_required`, `conversation_updated`,
    `command_accepted`, `command_stopped`, `error` and `left`. A resumable socket also gets `resumed`. A
    socket with `healthcheck=true` also gets `healthcheck`.
    `joined` has `on_call`: true if the agent is on the call of the session, false if the conversation
    is in text. The router sends it again each time voice starts or stops. `speech_started` and
    `speech_stopped` have `participant`, `line_id` and `at`. Use `at` to put an utterance of a person
    before a reply that overlaps it. `heard` has `line_id`, and optional `revision`, `provider_finality`
    and `capture_status`. `responding` has an optional `in_reply_to`: the `line_id` of the person.
    `response_delta` has an optional `replace`, true if its text replaces the earlier text, and an
    optional `revision`. `reasoning_delta` has `turn_id` and `text`: the next part of the thinking of
    the model on a written reply. The agent does not speak it. `responded` has `pending_work`, true
    while tools or delegated work are not finished. `said` is a line that the agent says as written,
    without the model, for example its greeting. It can have `purpose`.
    The router sends `speaking` when a person starts to hear an utterance. It has `turn_id`,
    `synthesis_id`, `text` (the text that the router sent to the voice for the utterance until then),
    `at` and `delay_ms`. `at` is the time of the first audible frame on the track of the call. If the
    router reports the utterance before the track plays it, `delay_ms` is the expected time from `at`
    until the person hears it. The router sends `spoke` when the synthesis of an utterance ends. It has
    `turn_id`, `synthesis_id`, `characters`, `audio_duration_ms` and `time_to_first_byte_ms`. It comes
    after the `speaking` of the utterance. `interrupted` has `turn_id`. If the person heard part of the
    utterance, it also has `synthesis_id` and `heard_ms`, the milliseconds of the utterance that the
    person heard. All character counts on this socket are in Unicode code points.
    `speaking`, `spoke` and `interrupted` can have `message_start` and `message_end`: the start and end
    of the text of the utterance in the Chat message of the reply, in Unicode code points. The Chat
    message is the message whose `turn_id` is the turn. Its text is not the same as the text of the
    voice: for example, directions for the voice and held sentences can be in one text and not in the
    other. The text of a streaming voice grows while the router sends it more text. The frames do not
    have the offsets if the router does not know them.
    `task_settled` has `files`: the files that the code of the work returned, each with `name`,
    `mime_type`, `url` and `size`. In a persistent conversation, the router uploads them to the channel
    and attaches them to the reply. `tool_started` has `tool_call_id`, `tool`, `turn_id` and
    `started_at`, and `pre_speech` if the connector binding of the tool sets it in its policy.
    `tool_ran` has `tool_call_id`, and `files` for `run_code`, as on `task_settled`. A `decision` frame
    is one decision of the conversation, with the fields of a CallEvent. The decisions show why the call
    went as it did. The router also stores them: for a call that ended, get them from
    `/v1/agents/calls/{id}/events`.
    Each `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. Most `error` frames also
    have `context`, for example `tool` or `command`. A failed model has the code `model_failed`. A
    failed database or network has the code `unavailable`. Any other failure of the router has the code
    `internal_error`. If the prompt injection screen refuses a turn, the `error` frame has the code
    `prompt_injection`, and the `responded` of the turn has empty text: the text that the router
    streamed before the decision is not the answer.
    The router sends `connector_unavailable` when the session opens without an optional connector
    binding. It has `name` (the alias of the binding), `connector_id` and `reason`. Available reasons:
    "no_selection", "shared_session", "caller_unverified", "connection_unavailable",
    "provider_mismatch", "needs_reauthorization", "credential_rejected", "not_connected", "open_failed",
    "tool_unavailable", "selection_dropped". With credential_rejected, the provider rejected the token
    or key of a bearer or api_key connection, or the connection uses a connector revision that is marked
    broken. Only new credentials for the connection fix it, so the router offers no login. With
    selection_dropped, a fork or a reopened chat has a selection for an alias that its config does not
    declare now. Each watcher gets these frames when it attaches.
    The router sends `connector_scope_required` when it refuses a connector tool call and starts a step-
    up consent. The connection of the caller does not have the access that the provider asked for
    (insufficient_scope or a claims challenge). The frame has `name` (the alias of the binding),
    `connector_id`, `connection_id`, `scopes` (the access that the provider asked for, empty for a
    claims challenge), `authorization_id`, `launch_url`, `handoff_token` and `expires_at`. A page with
    the origin of the `return_url` of the session opens `launch_url` in a popup and posts
    `handoff_token` to it, as for `createAuthorization` with that `return_url`. For a session with no
    `return_url`, the dashboard does this. The launch page accepts the handoff only from that origin.
    After the consent, the browser goes to the `return_url` of the session, or to the dashboard. The old
    grant works until the step-up succeeds. After it, the same call works in the same session. While the
    step-up is open, the router sends no second frame for calls that it refuses for the same access.
    A persistent text session also sends `conversation_updated`, with `conversation_id` and the full
    `message`, for example `id`, `request_id`, `question_id`, `role`, `text`, `state`,
    `response_started_at`, `state_started_at`, `finished_at`, `duration_ms`, `saved`,
    `persistence_error`, `refused` (true on a reply that the prompt injection screen refused), `blocked`
    (on a reply that is the refusal of a guardrail: the `kind` of the guardrail) and `attachments`.
    Available states: "thinking", "queued", "tools", "writing", "completed", "failed", "cancelled",
    "interrupted". Each tool_calling attachment has `tool_call_id`, `name`, `title`, `status`, `phase`,
    `summary`, `started_at` (it does not change), `execution_started_at`, `finished_at` and
    `duration_ms`.
    A connector_authorization attachment shows that the person must connect a connector binding that the
    reply needs, with their own account. It has `name` (the alias of the binding), `connector_id`,
    `connection_id`, `authorization_id`, `title`, `launch_url`, `handoff_token` and `expires_at`. A page
    opens `launch_url` as for `connector_scope_required`. After the person logs in, the router sends the
    message again with the status connected and no `handoff_token`, and the agent continues. The call
    that needs the login waits on its own ai_tool_call step in `parts`: the status is
    awaiting_authorization, `target_user_id` is the caller, and `authorization` has the type oauth, with
    `provider` (the connector ID), `provider_name`, `title`, `message`, `url` (the launch page),
    `handoff_token` and `expires_at`. A page with the origin of the `return_url` opens `url` and posts
    `handoff_token` to it. A native app opens `url#handoff_token=<handoff_token>` in its web
    authentication sheet. After the connection, the step runs again with `authorization.status`
    connected and no `handoff_token`, and the call runs in the same reply. The login is declined if the
    client sends a `tool_approval` with the `tool_call_id` and `allowed` false, or if the person refuses
    at the provider. A consent that ends without a connection for another reason, for example with
    another account, is failed. A consent that does not end before `expires_at` is expired. In each of
    these cases, the step is cancelled, `authorization.status` has the reason, and the call does
    nothing.
    `tool_call.started`, `tool_call.progress` and `tool_call.finished` (`ToolCallState`) give the state
    of a call for a client to show, for each call, also for a call that another watcher runs. Each frame
    has the full state of the call: store only the last frame for each `tool_call_id`.
    The client sends `tool_result`, `tool_hold`, `tool_update` and `tool_approval` about tool calls, and
    `say`, `respond`, `interrupt` and `close` to act on the session. Only a server-side caller can send
    `say`. If a client device sends it, the router sends an `error` frame with the `context` `command`,
    does not say the text, and does not close the socket. A client device needs the permissions of
    `createResponse` to send `respond` or `interrupt`, the permissions of `stopSession` to send `close`,
    and the permissions of `answerConversationToolApproval` to send `tool_approval`. If the user does
    not have the permissions for a frame, the router sends an `error` frame with the code
    `permission_denied` only to the socket that sent the frame, and does not close the socket. If the
    user cannot read sessions, the router refuses the upgrade with a 403 and the code
    `permission_denied`. One socket message must be 5 MiB or smaller.
    In a session in Stream Chat, a `respond` command with `request_id` gets a `command_accepted` frame
    with a `command` receipt: `request_id`, `user_message_id`, `assistant_message_id`, `state` and
    `duplicate`. A personal persistent text session needs `request_id`. A retry with the same
    `request_id`, text and images gets the same IDs, and the model does not run again. If the content is
    different, the router sends an `error` frame. `respond` can have `images: [{url, detail}]`, as the
    `images` of `createResponse`. In a session in Stream Chat, the images of a command with `request_id`
    or with no text must be data URIs. The list must have 8 items or fewer. The router uploads them to
    the channel of the conversation and shows them on the message of the person. On a session that a
    dispatch worker opened for a message from a channel, the message is in the channel. The router
    writes and uploads nothing, and `user_message_id` is empty. A reused `request_id` gets a duplicate
    receipt, also with different text or images. After a restart, the router reports an interrupted
    command and does not run it again. For video, the router sends `get_video_frames` tool calls, and
    the client answers them with `tool_result`. The router does not add video frames to a turn
    automatically.
    An `interrupt` command with `request_id` stops that command and sends `command_stopped` with its
    last receipt. If the command ended before, the router sends its receipt again and does not stop the
    current command. For an unknown command, the router sends an `error` frame. Without `request_id`,
    `interrupt` stops the current reply.
    A `tool_call` is the only frame that the client must answer. It has `id`, `name`, `arguments`,
    `request_id`, `turn_id`, `session_id`, `run`, `user` and `conversation`. `user` has the `id` and
    `name` of the person whose turn started the call, if the router knows them. `conversation` has the
    `cid` if the router stores the conversation, and the `custom` of the session. Every watcher gets
    every `tool_call`. `run` is true if this watcher runs the call. Only the watcher that runs the call
    answers it. The router drops a result from another watcher while the call waits. A watcher sets the
    tools that it runs with the `tools` query parameter. If it does not set it, the watcher runs the
    tools of the session if it is on the side that created the session. For a session that a backend
    created, this side is a backend. For a session that a device created, it is the same person. Only a
    backend runs a tool that a backend declared. If no attached watcher runs the tool, the call fails
    immediately. The router sends `tool_cancel` (`id`, `request_id`, `turn_id`) when the call is not
    necessary now: its timeout ended, or the caller interrupted a call to an `interruptible` tool.
    The tool calls of a durable personal command have `request_id` and `turn_id`. The result must have
    the same two values, so that another command or turn cannot take the result. A `tool_result`,
    `tool_hold`, `tool_update` or `tool_approval` identifies its call with `tool_call_id`, or with `id`
    as in the `tool_call`. If both are set, the router uses `tool_call_id`. An `id` that is not a string
    identifies no call. If a `tool_result` has no call ID, the router sends an `error` frame with the
    `context` `tool`. If no call waits for a `tool_result`, the router sends `tool_result_ignored`. For
    example, the call has a result already, was cancelled or timed out, or it is a call of a durable
    command and the result does not have its `request_id` and `turn_id`. The frame has `reason` and the
    `tool_call_id`, `request_id` and `turn_id` of the result, each only if the result had it. Each ID
    has its first 128 bytes only, but the `tool_call_id` of a call that the session waits for is
    complete. The router does not close the socket. Every watcher gets these frames. A result that
    arrives at the same time as the timeout of its call can be lost with no frame. The router drops,
    with no frame, a result from a watcher that does not run a call that still waits. After the call
    stops waiting, a result from any watcher gets `tool_result_ignored`.
    `tool_result.output` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has an `image_url` object with `url` (an HTTP(S) URL or a data URI) and an optional `detail`.
    Available values of `detail`: "auto", "low", "high".
    While a watcher runs a call, it can send `tool_hold` (`tool_call_id`). Then the call continues if
    the caller talks over the agent. Without a hold, the caller talking over the agent cancels a call to
    an `interruptible` tool. Every watcher gets `tool_held` (`id`) if the hold succeeded, or
    `tool_cancel` if the call stopped before. Its `id` is the full ID of the call, or the first 128
    bytes of the sent ID if the session has no such call. An `interrupt` command cancels a held call
    too.
    The watcher that runs a call can also send `tool_update` (`tool_call_id`, `text`, `verbatim`,
    `custom`) about the progress of the call. On a voice call, the agent tells the caller in its own
    words when nobody talks. A persistent conversation shows `text` as the summary of the step of the
    call until the call ends. On speech-to-speech, OpenAI Realtime gets the update while the call is
    open. Gemini 3.1 Flash Live, Gemini 3.8 Live and Gemini 4 Live also get it, at the default or
    minimal thinking level. Other speech-to-speech models do not get it. With `verbatim` true, the agent
    says or posts `text` as it is. The router ignores `verbatim` from a client device. A newer update
    replaces an update that the agent did not say yet, and the result of the call replaces both.
    `custom` is an object. It replaces the `custom` of the call in its `ToolCallState`. An update with
    `custom` and no `text` changes only `custom`, and the agent does not say it. Every watcher gets
    `tool_updated` (`id`, `turn_id`, `tool`, `text`, `verbatim`, `custom`) for each update with text.
    The router drops an update or a hold from a watcher that does not run the call.
    On a voice call, the agent asks the caller about a call to a tool with an `approval`. The router
    sends the call only after the caller agrees, with `approved` true. A watcher does not ask again. In
    text, a call to a tool with an `approval` waits for a person. The client sends the answer of the
    person with `tool_approval` (`tool_call_id`, `request_id`, `turn_id`, `allowed`, and an optional
    `summary` that a declined call shows), before it sends the `tool_result` of the call. To decline a
    connector call that waits for the person to log in (`awaiting_authorization`), send `tool_approval`
    with only its `tool_call_id` and `allowed` false. The router answers that call itself. A connector
    call whose binding sets `require_approval` waits on its step (`awaiting_approval`) for the user of
    the session. The router sends the call only after that user or their backend allows it with a
    `tool_approval` that has the `tool_call_id`, the `request_id` of the command and `allowed`.
    `turn_id` is optional. If the user declines the call, or does not answer in 10 minutes, the router
    does not send the call and tells the model. Such a call needs no `tool_result`.
    If no call waits for a `tool_approval`, the router sends `tool_approval_ignored`, with the same
    fields as `tool_result_ignored`. For example, the call has an answer already, stopped, or has a
    different `request_id` or `turn_id`. The router does not close the socket, and every watcher gets
    the frame. The router also sends it for the call of a durable command if the approval has
    `request_id` and no `turn_id`. The `reason` is that `turn_id` is missing. A call outside a durable
    command waits for its `tool_result`, so an approval before the result with no `request_id` gets no
    answer.
    A watcher that can lose its connection, for example when the router restarts, sets `resumable=true`.
    Then the first frame is `resumed`, and each later frame has a `cursor`, except `hearing`,
    `healthcheck` and an `error` frame that refuses a client frame for a missing permission. The router
    does not send that `error` frame again when the socket resumes. To connect again, open the socket
    again with the same credentials and with `cursor` set to the last cursor that the client got. The
    router sends again the frames after it, then the live frames. A session stores its last 256 frames
    for this while the router runs the session: a persistent text session until 5 minutes after its last
    watcher left, and a call until it ends. `resumed` has `cursor`, the position where the stream
    continues, and `complete`. `complete` is false if some frames after the cursor are not available,
    because the router restarted, the conversation opened again, or the watcher missed more than 256
    frames. Then read the missed part from the conversation. If the client sets `request_id`,
    `resumed.command` is the receipt of that command. If the router stopped a reply because the router
    shut down, its command is `interrupted`. The router does not run it again: to get the answer, send
    the question again with a new request ID.
    If the router stops a session because it shuts down, it closes a resumable socket with 1012 (service
    restart): connect again. A socket that the router relays from another node closes with 1011 in two
    cases: that node gives the watcher back while the session continues, or that node does not answer
    for 90 seconds. The router sends a ping to the node every 30 seconds, so the socket closes in 2
    minutes or less after the node stops. A resumable socket can then connect again. A socket that is
    not resumable gets no `resumed` and no `cursor`. If the router stops its session because the router
    shuts down, it closes with 1000. A relayed socket that is not resumable also closes with 1011, as
    above.
    A browser answers the WebSocket pings of the router. The page cannot see the pings. So if the
    network stops without a close, the page cannot find that its socket is dead until TCP stops, some
    minutes later. A watcher that sets `healthcheck=true` gets `{"type": "healthcheck", "interval_ms":
    10000}` every `interval_ms`, from when the socket opens, together with the other frames. A
    healthcheck has no `cursor`, and the router does not send it again to a socket that resumes. Start
    to count intervals only after the first healthcheck arrives. After that, if the client gets no frame
    for two or three intervals, close the socket and open it again, with `cursor` if it is resumable. A
    client device can call it.

    Args:
        id (str):
        interim (bool | Unset):  Default: False.
        decisions (bool | Unset):  Default: True.
        replay_pending_tools (bool | Unset):  Default: False.
        tools (str | Unset):
        resumable (bool | Unset):  Default: False.
        cursor (str | Unset):
        request_id (str | Unset):
        healthcheck (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        interim=interim,
        decisions=decisions,
        replay_pending_tools=replay_pending_tools,
        tools=tools,
        resumable=resumable,
        cursor=cursor,
        request_id=request_id,
        healthcheck=healthcheck,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    interim: bool | Unset = False,
    decisions: bool | Unset = True,
    replay_pending_tools: bool | Unset = False,
    tools: str | Unset = UNSET,
    resumable: bool | Unset = False,
    cursor: str | Unset = UNSET,
    request_id: str | Unset = UNSET,
    healthcheck: bool | Unset = False,
) -> Any | ErrorResponse | None:
    """Watch a session and answer its tool calls

     Opens a WebSocket for the events of a session. The client also answers the tool calls of the session
    on it. OpenAPI cannot describe the frames after the upgrade. Each frame is a JSON object with a
    `type` and the fields of that event.
    The router sends these frames: `joined`, `participant_joined`, `participant_left`, `speech_started`,
    `speech_stopped`, `hearing`, `heard`, `responding`, `response_delta`, `reasoning_delta`, `ui_delta`,
    `ui_completed`, `responded`, `blocked`, `said`, `speaking`, `spoke`, `turn`, `model_call`,
    `decision`, `delegated`, `task_settled`, `task_cancelled`, `tool_call`, `tool_cancel`, `tool_held`,
    `tool_updated`, `tool_started`, `tool_ran`, `tool_call.started`, `tool_call.progress`,
    `tool_call.finished`, `tool_approval_ignored`, `tool_result_ignored`, `transferred`, `pressed`,
    `looked_up`, `backchannel`, `interrupted`, `overlap_decided`, `conversation_compacted`,
    `models_changed`, `connector_unavailable`, `connector_scope_required`, `conversation_updated`,
    `command_accepted`, `command_stopped`, `error` and `left`. A resumable socket also gets `resumed`. A
    socket with `healthcheck=true` also gets `healthcheck`.
    `joined` has `on_call`: true if the agent is on the call of the session, false if the conversation
    is in text. The router sends it again each time voice starts or stops. `speech_started` and
    `speech_stopped` have `participant`, `line_id` and `at`. Use `at` to put an utterance of a person
    before a reply that overlaps it. `heard` has `line_id`, and optional `revision`, `provider_finality`
    and `capture_status`. `responding` has an optional `in_reply_to`: the `line_id` of the person.
    `response_delta` has an optional `replace`, true if its text replaces the earlier text, and an
    optional `revision`. `reasoning_delta` has `turn_id` and `text`: the next part of the thinking of
    the model on a written reply. The agent does not speak it. `responded` has `pending_work`, true
    while tools or delegated work are not finished. `said` is a line that the agent says as written,
    without the model, for example its greeting. It can have `purpose`.
    The router sends `speaking` when a person starts to hear an utterance. It has `turn_id`,
    `synthesis_id`, `text` (the text that the router sent to the voice for the utterance until then),
    `at` and `delay_ms`. `at` is the time of the first audible frame on the track of the call. If the
    router reports the utterance before the track plays it, `delay_ms` is the expected time from `at`
    until the person hears it. The router sends `spoke` when the synthesis of an utterance ends. It has
    `turn_id`, `synthesis_id`, `characters`, `audio_duration_ms` and `time_to_first_byte_ms`. It comes
    after the `speaking` of the utterance. `interrupted` has `turn_id`. If the person heard part of the
    utterance, it also has `synthesis_id` and `heard_ms`, the milliseconds of the utterance that the
    person heard. All character counts on this socket are in Unicode code points.
    `speaking`, `spoke` and `interrupted` can have `message_start` and `message_end`: the start and end
    of the text of the utterance in the Chat message of the reply, in Unicode code points. The Chat
    message is the message whose `turn_id` is the turn. Its text is not the same as the text of the
    voice: for example, directions for the voice and held sentences can be in one text and not in the
    other. The text of a streaming voice grows while the router sends it more text. The frames do not
    have the offsets if the router does not know them.
    `task_settled` has `files`: the files that the code of the work returned, each with `name`,
    `mime_type`, `url` and `size`. In a persistent conversation, the router uploads them to the channel
    and attaches them to the reply. `tool_started` has `tool_call_id`, `tool`, `turn_id` and
    `started_at`, and `pre_speech` if the connector binding of the tool sets it in its policy.
    `tool_ran` has `tool_call_id`, and `files` for `run_code`, as on `task_settled`. A `decision` frame
    is one decision of the conversation, with the fields of a CallEvent. The decisions show why the call
    went as it did. The router also stores them: for a call that ended, get them from
    `/v1/agents/calls/{id}/events`.
    Each `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. Most `error` frames also
    have `context`, for example `tool` or `command`. A failed model has the code `model_failed`. A
    failed database or network has the code `unavailable`. Any other failure of the router has the code
    `internal_error`. If the prompt injection screen refuses a turn, the `error` frame has the code
    `prompt_injection`, and the `responded` of the turn has empty text: the text that the router
    streamed before the decision is not the answer.
    The router sends `connector_unavailable` when the session opens without an optional connector
    binding. It has `name` (the alias of the binding), `connector_id` and `reason`. Available reasons:
    "no_selection", "shared_session", "caller_unverified", "connection_unavailable",
    "provider_mismatch", "needs_reauthorization", "credential_rejected", "not_connected", "open_failed",
    "tool_unavailable", "selection_dropped". With credential_rejected, the provider rejected the token
    or key of a bearer or api_key connection, or the connection uses a connector revision that is marked
    broken. Only new credentials for the connection fix it, so the router offers no login. With
    selection_dropped, a fork or a reopened chat has a selection for an alias that its config does not
    declare now. Each watcher gets these frames when it attaches.
    The router sends `connector_scope_required` when it refuses a connector tool call and starts a step-
    up consent. The connection of the caller does not have the access that the provider asked for
    (insufficient_scope or a claims challenge). The frame has `name` (the alias of the binding),
    `connector_id`, `connection_id`, `scopes` (the access that the provider asked for, empty for a
    claims challenge), `authorization_id`, `launch_url`, `handoff_token` and `expires_at`. A page with
    the origin of the `return_url` of the session opens `launch_url` in a popup and posts
    `handoff_token` to it, as for `createAuthorization` with that `return_url`. For a session with no
    `return_url`, the dashboard does this. The launch page accepts the handoff only from that origin.
    After the consent, the browser goes to the `return_url` of the session, or to the dashboard. The old
    grant works until the step-up succeeds. After it, the same call works in the same session. While the
    step-up is open, the router sends no second frame for calls that it refuses for the same access.
    A persistent text session also sends `conversation_updated`, with `conversation_id` and the full
    `message`, for example `id`, `request_id`, `question_id`, `role`, `text`, `state`,
    `response_started_at`, `state_started_at`, `finished_at`, `duration_ms`, `saved`,
    `persistence_error`, `refused` (true on a reply that the prompt injection screen refused), `blocked`
    (on a reply that is the refusal of a guardrail: the `kind` of the guardrail) and `attachments`.
    Available states: "thinking", "queued", "tools", "writing", "completed", "failed", "cancelled",
    "interrupted". Each tool_calling attachment has `tool_call_id`, `name`, `title`, `status`, `phase`,
    `summary`, `started_at` (it does not change), `execution_started_at`, `finished_at` and
    `duration_ms`.
    A connector_authorization attachment shows that the person must connect a connector binding that the
    reply needs, with their own account. It has `name` (the alias of the binding), `connector_id`,
    `connection_id`, `authorization_id`, `title`, `launch_url`, `handoff_token` and `expires_at`. A page
    opens `launch_url` as for `connector_scope_required`. After the person logs in, the router sends the
    message again with the status connected and no `handoff_token`, and the agent continues. The call
    that needs the login waits on its own ai_tool_call step in `parts`: the status is
    awaiting_authorization, `target_user_id` is the caller, and `authorization` has the type oauth, with
    `provider` (the connector ID), `provider_name`, `title`, `message`, `url` (the launch page),
    `handoff_token` and `expires_at`. A page with the origin of the `return_url` opens `url` and posts
    `handoff_token` to it. A native app opens `url#handoff_token=<handoff_token>` in its web
    authentication sheet. After the connection, the step runs again with `authorization.status`
    connected and no `handoff_token`, and the call runs in the same reply. The login is declined if the
    client sends a `tool_approval` with the `tool_call_id` and `allowed` false, or if the person refuses
    at the provider. A consent that ends without a connection for another reason, for example with
    another account, is failed. A consent that does not end before `expires_at` is expired. In each of
    these cases, the step is cancelled, `authorization.status` has the reason, and the call does
    nothing.
    `tool_call.started`, `tool_call.progress` and `tool_call.finished` (`ToolCallState`) give the state
    of a call for a client to show, for each call, also for a call that another watcher runs. Each frame
    has the full state of the call: store only the last frame for each `tool_call_id`.
    The client sends `tool_result`, `tool_hold`, `tool_update` and `tool_approval` about tool calls, and
    `say`, `respond`, `interrupt` and `close` to act on the session. Only a server-side caller can send
    `say`. If a client device sends it, the router sends an `error` frame with the `context` `command`,
    does not say the text, and does not close the socket. A client device needs the permissions of
    `createResponse` to send `respond` or `interrupt`, the permissions of `stopSession` to send `close`,
    and the permissions of `answerConversationToolApproval` to send `tool_approval`. If the user does
    not have the permissions for a frame, the router sends an `error` frame with the code
    `permission_denied` only to the socket that sent the frame, and does not close the socket. If the
    user cannot read sessions, the router refuses the upgrade with a 403 and the code
    `permission_denied`. One socket message must be 5 MiB or smaller.
    In a session in Stream Chat, a `respond` command with `request_id` gets a `command_accepted` frame
    with a `command` receipt: `request_id`, `user_message_id`, `assistant_message_id`, `state` and
    `duplicate`. A personal persistent text session needs `request_id`. A retry with the same
    `request_id`, text and images gets the same IDs, and the model does not run again. If the content is
    different, the router sends an `error` frame. `respond` can have `images: [{url, detail}]`, as the
    `images` of `createResponse`. In a session in Stream Chat, the images of a command with `request_id`
    or with no text must be data URIs. The list must have 8 items or fewer. The router uploads them to
    the channel of the conversation and shows them on the message of the person. On a session that a
    dispatch worker opened for a message from a channel, the message is in the channel. The router
    writes and uploads nothing, and `user_message_id` is empty. A reused `request_id` gets a duplicate
    receipt, also with different text or images. After a restart, the router reports an interrupted
    command and does not run it again. For video, the router sends `get_video_frames` tool calls, and
    the client answers them with `tool_result`. The router does not add video frames to a turn
    automatically.
    An `interrupt` command with `request_id` stops that command and sends `command_stopped` with its
    last receipt. If the command ended before, the router sends its receipt again and does not stop the
    current command. For an unknown command, the router sends an `error` frame. Without `request_id`,
    `interrupt` stops the current reply.
    A `tool_call` is the only frame that the client must answer. It has `id`, `name`, `arguments`,
    `request_id`, `turn_id`, `session_id`, `run`, `user` and `conversation`. `user` has the `id` and
    `name` of the person whose turn started the call, if the router knows them. `conversation` has the
    `cid` if the router stores the conversation, and the `custom` of the session. Every watcher gets
    every `tool_call`. `run` is true if this watcher runs the call. Only the watcher that runs the call
    answers it. The router drops a result from another watcher while the call waits. A watcher sets the
    tools that it runs with the `tools` query parameter. If it does not set it, the watcher runs the
    tools of the session if it is on the side that created the session. For a session that a backend
    created, this side is a backend. For a session that a device created, it is the same person. Only a
    backend runs a tool that a backend declared. If no attached watcher runs the tool, the call fails
    immediately. The router sends `tool_cancel` (`id`, `request_id`, `turn_id`) when the call is not
    necessary now: its timeout ended, or the caller interrupted a call to an `interruptible` tool.
    The tool calls of a durable personal command have `request_id` and `turn_id`. The result must have
    the same two values, so that another command or turn cannot take the result. A `tool_result`,
    `tool_hold`, `tool_update` or `tool_approval` identifies its call with `tool_call_id`, or with `id`
    as in the `tool_call`. If both are set, the router uses `tool_call_id`. An `id` that is not a string
    identifies no call. If a `tool_result` has no call ID, the router sends an `error` frame with the
    `context` `tool`. If no call waits for a `tool_result`, the router sends `tool_result_ignored`. For
    example, the call has a result already, was cancelled or timed out, or it is a call of a durable
    command and the result does not have its `request_id` and `turn_id`. The frame has `reason` and the
    `tool_call_id`, `request_id` and `turn_id` of the result, each only if the result had it. Each ID
    has its first 128 bytes only, but the `tool_call_id` of a call that the session waits for is
    complete. The router does not close the socket. Every watcher gets these frames. A result that
    arrives at the same time as the timeout of its call can be lost with no frame. The router drops,
    with no frame, a result from a watcher that does not run a call that still waits. After the call
    stops waiting, a result from any watcher gets `tool_result_ignored`.
    `tool_result.output` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has an `image_url` object with `url` (an HTTP(S) URL or a data URI) and an optional `detail`.
    Available values of `detail`: "auto", "low", "high".
    While a watcher runs a call, it can send `tool_hold` (`tool_call_id`). Then the call continues if
    the caller talks over the agent. Without a hold, the caller talking over the agent cancels a call to
    an `interruptible` tool. Every watcher gets `tool_held` (`id`) if the hold succeeded, or
    `tool_cancel` if the call stopped before. Its `id` is the full ID of the call, or the first 128
    bytes of the sent ID if the session has no such call. An `interrupt` command cancels a held call
    too.
    The watcher that runs a call can also send `tool_update` (`tool_call_id`, `text`, `verbatim`,
    `custom`) about the progress of the call. On a voice call, the agent tells the caller in its own
    words when nobody talks. A persistent conversation shows `text` as the summary of the step of the
    call until the call ends. On speech-to-speech, OpenAI Realtime gets the update while the call is
    open. Gemini 3.1 Flash Live, Gemini 3.8 Live and Gemini 4 Live also get it, at the default or
    minimal thinking level. Other speech-to-speech models do not get it. With `verbatim` true, the agent
    says or posts `text` as it is. The router ignores `verbatim` from a client device. A newer update
    replaces an update that the agent did not say yet, and the result of the call replaces both.
    `custom` is an object. It replaces the `custom` of the call in its `ToolCallState`. An update with
    `custom` and no `text` changes only `custom`, and the agent does not say it. Every watcher gets
    `tool_updated` (`id`, `turn_id`, `tool`, `text`, `verbatim`, `custom`) for each update with text.
    The router drops an update or a hold from a watcher that does not run the call.
    On a voice call, the agent asks the caller about a call to a tool with an `approval`. The router
    sends the call only after the caller agrees, with `approved` true. A watcher does not ask again. In
    text, a call to a tool with an `approval` waits for a person. The client sends the answer of the
    person with `tool_approval` (`tool_call_id`, `request_id`, `turn_id`, `allowed`, and an optional
    `summary` that a declined call shows), before it sends the `tool_result` of the call. To decline a
    connector call that waits for the person to log in (`awaiting_authorization`), send `tool_approval`
    with only its `tool_call_id` and `allowed` false. The router answers that call itself. A connector
    call whose binding sets `require_approval` waits on its step (`awaiting_approval`) for the user of
    the session. The router sends the call only after that user or their backend allows it with a
    `tool_approval` that has the `tool_call_id`, the `request_id` of the command and `allowed`.
    `turn_id` is optional. If the user declines the call, or does not answer in 10 minutes, the router
    does not send the call and tells the model. Such a call needs no `tool_result`.
    If no call waits for a `tool_approval`, the router sends `tool_approval_ignored`, with the same
    fields as `tool_result_ignored`. For example, the call has an answer already, stopped, or has a
    different `request_id` or `turn_id`. The router does not close the socket, and every watcher gets
    the frame. The router also sends it for the call of a durable command if the approval has
    `request_id` and no `turn_id`. The `reason` is that `turn_id` is missing. A call outside a durable
    command waits for its `tool_result`, so an approval before the result with no `request_id` gets no
    answer.
    A watcher that can lose its connection, for example when the router restarts, sets `resumable=true`.
    Then the first frame is `resumed`, and each later frame has a `cursor`, except `hearing`,
    `healthcheck` and an `error` frame that refuses a client frame for a missing permission. The router
    does not send that `error` frame again when the socket resumes. To connect again, open the socket
    again with the same credentials and with `cursor` set to the last cursor that the client got. The
    router sends again the frames after it, then the live frames. A session stores its last 256 frames
    for this while the router runs the session: a persistent text session until 5 minutes after its last
    watcher left, and a call until it ends. `resumed` has `cursor`, the position where the stream
    continues, and `complete`. `complete` is false if some frames after the cursor are not available,
    because the router restarted, the conversation opened again, or the watcher missed more than 256
    frames. Then read the missed part from the conversation. If the client sets `request_id`,
    `resumed.command` is the receipt of that command. If the router stopped a reply because the router
    shut down, its command is `interrupted`. The router does not run it again: to get the answer, send
    the question again with a new request ID.
    If the router stops a session because it shuts down, it closes a resumable socket with 1012 (service
    restart): connect again. A socket that the router relays from another node closes with 1011 in two
    cases: that node gives the watcher back while the session continues, or that node does not answer
    for 90 seconds. The router sends a ping to the node every 30 seconds, so the socket closes in 2
    minutes or less after the node stops. A resumable socket can then connect again. A socket that is
    not resumable gets no `resumed` and no `cursor`. If the router stops its session because the router
    shuts down, it closes with 1000. A relayed socket that is not resumable also closes with 1011, as
    above.
    A browser answers the WebSocket pings of the router. The page cannot see the pings. So if the
    network stops without a close, the page cannot find that its socket is dead until TCP stops, some
    minutes later. A watcher that sets `healthcheck=true` gets `{"type": "healthcheck", "interval_ms":
    10000}` every `interval_ms`, from when the socket opens, together with the other frames. A
    healthcheck has no `cursor`, and the router does not send it again to a socket that resumes. Start
    to count intervals only after the first healthcheck arrives. After that, if the client gets no frame
    for two or three intervals, close the socket and open it again, with `cursor` if it is resumable. A
    client device can call it.

    Args:
        id (str):
        interim (bool | Unset):  Default: False.
        decisions (bool | Unset):  Default: True.
        replay_pending_tools (bool | Unset):  Default: False.
        tools (str | Unset):
        resumable (bool | Unset):  Default: False.
        cursor (str | Unset):
        request_id (str | Unset):
        healthcheck (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        id=id,
        client=client,
        interim=interim,
        decisions=decisions,
        replay_pending_tools=replay_pending_tools,
        tools=tools,
        resumable=resumable,
        cursor=cursor,
        request_id=request_id,
        healthcheck=healthcheck,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    interim: bool | Unset = False,
    decisions: bool | Unset = True,
    replay_pending_tools: bool | Unset = False,
    tools: str | Unset = UNSET,
    resumable: bool | Unset = False,
    cursor: str | Unset = UNSET,
    request_id: str | Unset = UNSET,
    healthcheck: bool | Unset = False,
) -> Response[Any | ErrorResponse]:
    """Watch a session and answer its tool calls

     Opens a WebSocket for the events of a session. The client also answers the tool calls of the session
    on it. OpenAPI cannot describe the frames after the upgrade. Each frame is a JSON object with a
    `type` and the fields of that event.
    The router sends these frames: `joined`, `participant_joined`, `participant_left`, `speech_started`,
    `speech_stopped`, `hearing`, `heard`, `responding`, `response_delta`, `reasoning_delta`, `ui_delta`,
    `ui_completed`, `responded`, `blocked`, `said`, `speaking`, `spoke`, `turn`, `model_call`,
    `decision`, `delegated`, `task_settled`, `task_cancelled`, `tool_call`, `tool_cancel`, `tool_held`,
    `tool_updated`, `tool_started`, `tool_ran`, `tool_call.started`, `tool_call.progress`,
    `tool_call.finished`, `tool_approval_ignored`, `tool_result_ignored`, `transferred`, `pressed`,
    `looked_up`, `backchannel`, `interrupted`, `overlap_decided`, `conversation_compacted`,
    `models_changed`, `connector_unavailable`, `connector_scope_required`, `conversation_updated`,
    `command_accepted`, `command_stopped`, `error` and `left`. A resumable socket also gets `resumed`. A
    socket with `healthcheck=true` also gets `healthcheck`.
    `joined` has `on_call`: true if the agent is on the call of the session, false if the conversation
    is in text. The router sends it again each time voice starts or stops. `speech_started` and
    `speech_stopped` have `participant`, `line_id` and `at`. Use `at` to put an utterance of a person
    before a reply that overlaps it. `heard` has `line_id`, and optional `revision`, `provider_finality`
    and `capture_status`. `responding` has an optional `in_reply_to`: the `line_id` of the person.
    `response_delta` has an optional `replace`, true if its text replaces the earlier text, and an
    optional `revision`. `reasoning_delta` has `turn_id` and `text`: the next part of the thinking of
    the model on a written reply. The agent does not speak it. `responded` has `pending_work`, true
    while tools or delegated work are not finished. `said` is a line that the agent says as written,
    without the model, for example its greeting. It can have `purpose`.
    The router sends `speaking` when a person starts to hear an utterance. It has `turn_id`,
    `synthesis_id`, `text` (the text that the router sent to the voice for the utterance until then),
    `at` and `delay_ms`. `at` is the time of the first audible frame on the track of the call. If the
    router reports the utterance before the track plays it, `delay_ms` is the expected time from `at`
    until the person hears it. The router sends `spoke` when the synthesis of an utterance ends. It has
    `turn_id`, `synthesis_id`, `characters`, `audio_duration_ms` and `time_to_first_byte_ms`. It comes
    after the `speaking` of the utterance. `interrupted` has `turn_id`. If the person heard part of the
    utterance, it also has `synthesis_id` and `heard_ms`, the milliseconds of the utterance that the
    person heard. All character counts on this socket are in Unicode code points.
    `speaking`, `spoke` and `interrupted` can have `message_start` and `message_end`: the start and end
    of the text of the utterance in the Chat message of the reply, in Unicode code points. The Chat
    message is the message whose `turn_id` is the turn. Its text is not the same as the text of the
    voice: for example, directions for the voice and held sentences can be in one text and not in the
    other. The text of a streaming voice grows while the router sends it more text. The frames do not
    have the offsets if the router does not know them.
    `task_settled` has `files`: the files that the code of the work returned, each with `name`,
    `mime_type`, `url` and `size`. In a persistent conversation, the router uploads them to the channel
    and attaches them to the reply. `tool_started` has `tool_call_id`, `tool`, `turn_id` and
    `started_at`, and `pre_speech` if the connector binding of the tool sets it in its policy.
    `tool_ran` has `tool_call_id`, and `files` for `run_code`, as on `task_settled`. A `decision` frame
    is one decision of the conversation, with the fields of a CallEvent. The decisions show why the call
    went as it did. The router also stores them: for a call that ended, get them from
    `/v1/agents/calls/{id}/events`.
    Each `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. Most `error` frames also
    have `context`, for example `tool` or `command`. A failed model has the code `model_failed`. A
    failed database or network has the code `unavailable`. Any other failure of the router has the code
    `internal_error`. If the prompt injection screen refuses a turn, the `error` frame has the code
    `prompt_injection`, and the `responded` of the turn has empty text: the text that the router
    streamed before the decision is not the answer.
    The router sends `connector_unavailable` when the session opens without an optional connector
    binding. It has `name` (the alias of the binding), `connector_id` and `reason`. Available reasons:
    "no_selection", "shared_session", "caller_unverified", "connection_unavailable",
    "provider_mismatch", "needs_reauthorization", "credential_rejected", "not_connected", "open_failed",
    "tool_unavailable", "selection_dropped". With credential_rejected, the provider rejected the token
    or key of a bearer or api_key connection, or the connection uses a connector revision that is marked
    broken. Only new credentials for the connection fix it, so the router offers no login. With
    selection_dropped, a fork or a reopened chat has a selection for an alias that its config does not
    declare now. Each watcher gets these frames when it attaches.
    The router sends `connector_scope_required` when it refuses a connector tool call and starts a step-
    up consent. The connection of the caller does not have the access that the provider asked for
    (insufficient_scope or a claims challenge). The frame has `name` (the alias of the binding),
    `connector_id`, `connection_id`, `scopes` (the access that the provider asked for, empty for a
    claims challenge), `authorization_id`, `launch_url`, `handoff_token` and `expires_at`. A page with
    the origin of the `return_url` of the session opens `launch_url` in a popup and posts
    `handoff_token` to it, as for `createAuthorization` with that `return_url`. For a session with no
    `return_url`, the dashboard does this. The launch page accepts the handoff only from that origin.
    After the consent, the browser goes to the `return_url` of the session, or to the dashboard. The old
    grant works until the step-up succeeds. After it, the same call works in the same session. While the
    step-up is open, the router sends no second frame for calls that it refuses for the same access.
    A persistent text session also sends `conversation_updated`, with `conversation_id` and the full
    `message`, for example `id`, `request_id`, `question_id`, `role`, `text`, `state`,
    `response_started_at`, `state_started_at`, `finished_at`, `duration_ms`, `saved`,
    `persistence_error`, `refused` (true on a reply that the prompt injection screen refused), `blocked`
    (on a reply that is the refusal of a guardrail: the `kind` of the guardrail) and `attachments`.
    Available states: "thinking", "queued", "tools", "writing", "completed", "failed", "cancelled",
    "interrupted". Each tool_calling attachment has `tool_call_id`, `name`, `title`, `status`, `phase`,
    `summary`, `started_at` (it does not change), `execution_started_at`, `finished_at` and
    `duration_ms`.
    A connector_authorization attachment shows that the person must connect a connector binding that the
    reply needs, with their own account. It has `name` (the alias of the binding), `connector_id`,
    `connection_id`, `authorization_id`, `title`, `launch_url`, `handoff_token` and `expires_at`. A page
    opens `launch_url` as for `connector_scope_required`. After the person logs in, the router sends the
    message again with the status connected and no `handoff_token`, and the agent continues. The call
    that needs the login waits on its own ai_tool_call step in `parts`: the status is
    awaiting_authorization, `target_user_id` is the caller, and `authorization` has the type oauth, with
    `provider` (the connector ID), `provider_name`, `title`, `message`, `url` (the launch page),
    `handoff_token` and `expires_at`. A page with the origin of the `return_url` opens `url` and posts
    `handoff_token` to it. A native app opens `url#handoff_token=<handoff_token>` in its web
    authentication sheet. After the connection, the step runs again with `authorization.status`
    connected and no `handoff_token`, and the call runs in the same reply. The login is declined if the
    client sends a `tool_approval` with the `tool_call_id` and `allowed` false, or if the person refuses
    at the provider. A consent that ends without a connection for another reason, for example with
    another account, is failed. A consent that does not end before `expires_at` is expired. In each of
    these cases, the step is cancelled, `authorization.status` has the reason, and the call does
    nothing.
    `tool_call.started`, `tool_call.progress` and `tool_call.finished` (`ToolCallState`) give the state
    of a call for a client to show, for each call, also for a call that another watcher runs. Each frame
    has the full state of the call: store only the last frame for each `tool_call_id`.
    The client sends `tool_result`, `tool_hold`, `tool_update` and `tool_approval` about tool calls, and
    `say`, `respond`, `interrupt` and `close` to act on the session. Only a server-side caller can send
    `say`. If a client device sends it, the router sends an `error` frame with the `context` `command`,
    does not say the text, and does not close the socket. A client device needs the permissions of
    `createResponse` to send `respond` or `interrupt`, the permissions of `stopSession` to send `close`,
    and the permissions of `answerConversationToolApproval` to send `tool_approval`. If the user does
    not have the permissions for a frame, the router sends an `error` frame with the code
    `permission_denied` only to the socket that sent the frame, and does not close the socket. If the
    user cannot read sessions, the router refuses the upgrade with a 403 and the code
    `permission_denied`. One socket message must be 5 MiB or smaller.
    In a session in Stream Chat, a `respond` command with `request_id` gets a `command_accepted` frame
    with a `command` receipt: `request_id`, `user_message_id`, `assistant_message_id`, `state` and
    `duplicate`. A personal persistent text session needs `request_id`. A retry with the same
    `request_id`, text and images gets the same IDs, and the model does not run again. If the content is
    different, the router sends an `error` frame. `respond` can have `images: [{url, detail}]`, as the
    `images` of `createResponse`. In a session in Stream Chat, the images of a command with `request_id`
    or with no text must be data URIs. The list must have 8 items or fewer. The router uploads them to
    the channel of the conversation and shows them on the message of the person. On a session that a
    dispatch worker opened for a message from a channel, the message is in the channel. The router
    writes and uploads nothing, and `user_message_id` is empty. A reused `request_id` gets a duplicate
    receipt, also with different text or images. After a restart, the router reports an interrupted
    command and does not run it again. For video, the router sends `get_video_frames` tool calls, and
    the client answers them with `tool_result`. The router does not add video frames to a turn
    automatically.
    An `interrupt` command with `request_id` stops that command and sends `command_stopped` with its
    last receipt. If the command ended before, the router sends its receipt again and does not stop the
    current command. For an unknown command, the router sends an `error` frame. Without `request_id`,
    `interrupt` stops the current reply.
    A `tool_call` is the only frame that the client must answer. It has `id`, `name`, `arguments`,
    `request_id`, `turn_id`, `session_id`, `run`, `user` and `conversation`. `user` has the `id` and
    `name` of the person whose turn started the call, if the router knows them. `conversation` has the
    `cid` if the router stores the conversation, and the `custom` of the session. Every watcher gets
    every `tool_call`. `run` is true if this watcher runs the call. Only the watcher that runs the call
    answers it. The router drops a result from another watcher while the call waits. A watcher sets the
    tools that it runs with the `tools` query parameter. If it does not set it, the watcher runs the
    tools of the session if it is on the side that created the session. For a session that a backend
    created, this side is a backend. For a session that a device created, it is the same person. Only a
    backend runs a tool that a backend declared. If no attached watcher runs the tool, the call fails
    immediately. The router sends `tool_cancel` (`id`, `request_id`, `turn_id`) when the call is not
    necessary now: its timeout ended, or the caller interrupted a call to an `interruptible` tool.
    The tool calls of a durable personal command have `request_id` and `turn_id`. The result must have
    the same two values, so that another command or turn cannot take the result. A `tool_result`,
    `tool_hold`, `tool_update` or `tool_approval` identifies its call with `tool_call_id`, or with `id`
    as in the `tool_call`. If both are set, the router uses `tool_call_id`. An `id` that is not a string
    identifies no call. If a `tool_result` has no call ID, the router sends an `error` frame with the
    `context` `tool`. If no call waits for a `tool_result`, the router sends `tool_result_ignored`. For
    example, the call has a result already, was cancelled or timed out, or it is a call of a durable
    command and the result does not have its `request_id` and `turn_id`. The frame has `reason` and the
    `tool_call_id`, `request_id` and `turn_id` of the result, each only if the result had it. Each ID
    has its first 128 bytes only, but the `tool_call_id` of a call that the session waits for is
    complete. The router does not close the socket. Every watcher gets these frames. A result that
    arrives at the same time as the timeout of its call can be lost with no frame. The router drops,
    with no frame, a result from a watcher that does not run a call that still waits. After the call
    stops waiting, a result from any watcher gets `tool_result_ignored`.
    `tool_result.output` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has an `image_url` object with `url` (an HTTP(S) URL or a data URI) and an optional `detail`.
    Available values of `detail`: "auto", "low", "high".
    While a watcher runs a call, it can send `tool_hold` (`tool_call_id`). Then the call continues if
    the caller talks over the agent. Without a hold, the caller talking over the agent cancels a call to
    an `interruptible` tool. Every watcher gets `tool_held` (`id`) if the hold succeeded, or
    `tool_cancel` if the call stopped before. Its `id` is the full ID of the call, or the first 128
    bytes of the sent ID if the session has no such call. An `interrupt` command cancels a held call
    too.
    The watcher that runs a call can also send `tool_update` (`tool_call_id`, `text`, `verbatim`,
    `custom`) about the progress of the call. On a voice call, the agent tells the caller in its own
    words when nobody talks. A persistent conversation shows `text` as the summary of the step of the
    call until the call ends. On speech-to-speech, OpenAI Realtime gets the update while the call is
    open. Gemini 3.1 Flash Live, Gemini 3.8 Live and Gemini 4 Live also get it, at the default or
    minimal thinking level. Other speech-to-speech models do not get it. With `verbatim` true, the agent
    says or posts `text` as it is. The router ignores `verbatim` from a client device. A newer update
    replaces an update that the agent did not say yet, and the result of the call replaces both.
    `custom` is an object. It replaces the `custom` of the call in its `ToolCallState`. An update with
    `custom` and no `text` changes only `custom`, and the agent does not say it. Every watcher gets
    `tool_updated` (`id`, `turn_id`, `tool`, `text`, `verbatim`, `custom`) for each update with text.
    The router drops an update or a hold from a watcher that does not run the call.
    On a voice call, the agent asks the caller about a call to a tool with an `approval`. The router
    sends the call only after the caller agrees, with `approved` true. A watcher does not ask again. In
    text, a call to a tool with an `approval` waits for a person. The client sends the answer of the
    person with `tool_approval` (`tool_call_id`, `request_id`, `turn_id`, `allowed`, and an optional
    `summary` that a declined call shows), before it sends the `tool_result` of the call. To decline a
    connector call that waits for the person to log in (`awaiting_authorization`), send `tool_approval`
    with only its `tool_call_id` and `allowed` false. The router answers that call itself. A connector
    call whose binding sets `require_approval` waits on its step (`awaiting_approval`) for the user of
    the session. The router sends the call only after that user or their backend allows it with a
    `tool_approval` that has the `tool_call_id`, the `request_id` of the command and `allowed`.
    `turn_id` is optional. If the user declines the call, or does not answer in 10 minutes, the router
    does not send the call and tells the model. Such a call needs no `tool_result`.
    If no call waits for a `tool_approval`, the router sends `tool_approval_ignored`, with the same
    fields as `tool_result_ignored`. For example, the call has an answer already, stopped, or has a
    different `request_id` or `turn_id`. The router does not close the socket, and every watcher gets
    the frame. The router also sends it for the call of a durable command if the approval has
    `request_id` and no `turn_id`. The `reason` is that `turn_id` is missing. A call outside a durable
    command waits for its `tool_result`, so an approval before the result with no `request_id` gets no
    answer.
    A watcher that can lose its connection, for example when the router restarts, sets `resumable=true`.
    Then the first frame is `resumed`, and each later frame has a `cursor`, except `hearing`,
    `healthcheck` and an `error` frame that refuses a client frame for a missing permission. The router
    does not send that `error` frame again when the socket resumes. To connect again, open the socket
    again with the same credentials and with `cursor` set to the last cursor that the client got. The
    router sends again the frames after it, then the live frames. A session stores its last 256 frames
    for this while the router runs the session: a persistent text session until 5 minutes after its last
    watcher left, and a call until it ends. `resumed` has `cursor`, the position where the stream
    continues, and `complete`. `complete` is false if some frames after the cursor are not available,
    because the router restarted, the conversation opened again, or the watcher missed more than 256
    frames. Then read the missed part from the conversation. If the client sets `request_id`,
    `resumed.command` is the receipt of that command. If the router stopped a reply because the router
    shut down, its command is `interrupted`. The router does not run it again: to get the answer, send
    the question again with a new request ID.
    If the router stops a session because it shuts down, it closes a resumable socket with 1012 (service
    restart): connect again. A socket that the router relays from another node closes with 1011 in two
    cases: that node gives the watcher back while the session continues, or that node does not answer
    for 90 seconds. The router sends a ping to the node every 30 seconds, so the socket closes in 2
    minutes or less after the node stops. A resumable socket can then connect again. A socket that is
    not resumable gets no `resumed` and no `cursor`. If the router stops its session because the router
    shuts down, it closes with 1000. A relayed socket that is not resumable also closes with 1011, as
    above.
    A browser answers the WebSocket pings of the router. The page cannot see the pings. So if the
    network stops without a close, the page cannot find that its socket is dead until TCP stops, some
    minutes later. A watcher that sets `healthcheck=true` gets `{"type": "healthcheck", "interval_ms":
    10000}` every `interval_ms`, from when the socket opens, together with the other frames. A
    healthcheck has no `cursor`, and the router does not send it again to a socket that resumes. Start
    to count intervals only after the first healthcheck arrives. After that, if the client gets no frame
    for two or three intervals, close the socket and open it again, with `cursor` if it is resumable. A
    client device can call it.

    Args:
        id (str):
        interim (bool | Unset):  Default: False.
        decisions (bool | Unset):  Default: True.
        replay_pending_tools (bool | Unset):  Default: False.
        tools (str | Unset):
        resumable (bool | Unset):  Default: False.
        cursor (str | Unset):
        request_id (str | Unset):
        healthcheck (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        interim=interim,
        decisions=decisions,
        replay_pending_tools=replay_pending_tools,
        tools=tools,
        resumable=resumable,
        cursor=cursor,
        request_id=request_id,
        healthcheck=healthcheck,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    interim: bool | Unset = False,
    decisions: bool | Unset = True,
    replay_pending_tools: bool | Unset = False,
    tools: str | Unset = UNSET,
    resumable: bool | Unset = False,
    cursor: str | Unset = UNSET,
    request_id: str | Unset = UNSET,
    healthcheck: bool | Unset = False,
) -> Any | ErrorResponse | None:
    """Watch a session and answer its tool calls

     Opens a WebSocket for the events of a session. The client also answers the tool calls of the session
    on it. OpenAPI cannot describe the frames after the upgrade. Each frame is a JSON object with a
    `type` and the fields of that event.
    The router sends these frames: `joined`, `participant_joined`, `participant_left`, `speech_started`,
    `speech_stopped`, `hearing`, `heard`, `responding`, `response_delta`, `reasoning_delta`, `ui_delta`,
    `ui_completed`, `responded`, `blocked`, `said`, `speaking`, `spoke`, `turn`, `model_call`,
    `decision`, `delegated`, `task_settled`, `task_cancelled`, `tool_call`, `tool_cancel`, `tool_held`,
    `tool_updated`, `tool_started`, `tool_ran`, `tool_call.started`, `tool_call.progress`,
    `tool_call.finished`, `tool_approval_ignored`, `tool_result_ignored`, `transferred`, `pressed`,
    `looked_up`, `backchannel`, `interrupted`, `overlap_decided`, `conversation_compacted`,
    `models_changed`, `connector_unavailable`, `connector_scope_required`, `conversation_updated`,
    `command_accepted`, `command_stopped`, `error` and `left`. A resumable socket also gets `resumed`. A
    socket with `healthcheck=true` also gets `healthcheck`.
    `joined` has `on_call`: true if the agent is on the call of the session, false if the conversation
    is in text. The router sends it again each time voice starts or stops. `speech_started` and
    `speech_stopped` have `participant`, `line_id` and `at`. Use `at` to put an utterance of a person
    before a reply that overlaps it. `heard` has `line_id`, and optional `revision`, `provider_finality`
    and `capture_status`. `responding` has an optional `in_reply_to`: the `line_id` of the person.
    `response_delta` has an optional `replace`, true if its text replaces the earlier text, and an
    optional `revision`. `reasoning_delta` has `turn_id` and `text`: the next part of the thinking of
    the model on a written reply. The agent does not speak it. `responded` has `pending_work`, true
    while tools or delegated work are not finished. `said` is a line that the agent says as written,
    without the model, for example its greeting. It can have `purpose`.
    The router sends `speaking` when a person starts to hear an utterance. It has `turn_id`,
    `synthesis_id`, `text` (the text that the router sent to the voice for the utterance until then),
    `at` and `delay_ms`. `at` is the time of the first audible frame on the track of the call. If the
    router reports the utterance before the track plays it, `delay_ms` is the expected time from `at`
    until the person hears it. The router sends `spoke` when the synthesis of an utterance ends. It has
    `turn_id`, `synthesis_id`, `characters`, `audio_duration_ms` and `time_to_first_byte_ms`. It comes
    after the `speaking` of the utterance. `interrupted` has `turn_id`. If the person heard part of the
    utterance, it also has `synthesis_id` and `heard_ms`, the milliseconds of the utterance that the
    person heard. All character counts on this socket are in Unicode code points.
    `speaking`, `spoke` and `interrupted` can have `message_start` and `message_end`: the start and end
    of the text of the utterance in the Chat message of the reply, in Unicode code points. The Chat
    message is the message whose `turn_id` is the turn. Its text is not the same as the text of the
    voice: for example, directions for the voice and held sentences can be in one text and not in the
    other. The text of a streaming voice grows while the router sends it more text. The frames do not
    have the offsets if the router does not know them.
    `task_settled` has `files`: the files that the code of the work returned, each with `name`,
    `mime_type`, `url` and `size`. In a persistent conversation, the router uploads them to the channel
    and attaches them to the reply. `tool_started` has `tool_call_id`, `tool`, `turn_id` and
    `started_at`, and `pre_speech` if the connector binding of the tool sets it in its policy.
    `tool_ran` has `tool_call_id`, and `files` for `run_code`, as on `task_settled`. A `decision` frame
    is one decision of the conversation, with the fields of a CallEvent. The decisions show why the call
    went as it did. The router also stores them: for a call that ended, get them from
    `/v1/agents/calls/{id}/events`.
    Each `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. Most `error` frames also
    have `context`, for example `tool` or `command`. A failed model has the code `model_failed`. A
    failed database or network has the code `unavailable`. Any other failure of the router has the code
    `internal_error`. If the prompt injection screen refuses a turn, the `error` frame has the code
    `prompt_injection`, and the `responded` of the turn has empty text: the text that the router
    streamed before the decision is not the answer.
    The router sends `connector_unavailable` when the session opens without an optional connector
    binding. It has `name` (the alias of the binding), `connector_id` and `reason`. Available reasons:
    "no_selection", "shared_session", "caller_unverified", "connection_unavailable",
    "provider_mismatch", "needs_reauthorization", "credential_rejected", "not_connected", "open_failed",
    "tool_unavailable", "selection_dropped". With credential_rejected, the provider rejected the token
    or key of a bearer or api_key connection, or the connection uses a connector revision that is marked
    broken. Only new credentials for the connection fix it, so the router offers no login. With
    selection_dropped, a fork or a reopened chat has a selection for an alias that its config does not
    declare now. Each watcher gets these frames when it attaches.
    The router sends `connector_scope_required` when it refuses a connector tool call and starts a step-
    up consent. The connection of the caller does not have the access that the provider asked for
    (insufficient_scope or a claims challenge). The frame has `name` (the alias of the binding),
    `connector_id`, `connection_id`, `scopes` (the access that the provider asked for, empty for a
    claims challenge), `authorization_id`, `launch_url`, `handoff_token` and `expires_at`. A page with
    the origin of the `return_url` of the session opens `launch_url` in a popup and posts
    `handoff_token` to it, as for `createAuthorization` with that `return_url`. For a session with no
    `return_url`, the dashboard does this. The launch page accepts the handoff only from that origin.
    After the consent, the browser goes to the `return_url` of the session, or to the dashboard. The old
    grant works until the step-up succeeds. After it, the same call works in the same session. While the
    step-up is open, the router sends no second frame for calls that it refuses for the same access.
    A persistent text session also sends `conversation_updated`, with `conversation_id` and the full
    `message`, for example `id`, `request_id`, `question_id`, `role`, `text`, `state`,
    `response_started_at`, `state_started_at`, `finished_at`, `duration_ms`, `saved`,
    `persistence_error`, `refused` (true on a reply that the prompt injection screen refused), `blocked`
    (on a reply that is the refusal of a guardrail: the `kind` of the guardrail) and `attachments`.
    Available states: "thinking", "queued", "tools", "writing", "completed", "failed", "cancelled",
    "interrupted". Each tool_calling attachment has `tool_call_id`, `name`, `title`, `status`, `phase`,
    `summary`, `started_at` (it does not change), `execution_started_at`, `finished_at` and
    `duration_ms`.
    A connector_authorization attachment shows that the person must connect a connector binding that the
    reply needs, with their own account. It has `name` (the alias of the binding), `connector_id`,
    `connection_id`, `authorization_id`, `title`, `launch_url`, `handoff_token` and `expires_at`. A page
    opens `launch_url` as for `connector_scope_required`. After the person logs in, the router sends the
    message again with the status connected and no `handoff_token`, and the agent continues. The call
    that needs the login waits on its own ai_tool_call step in `parts`: the status is
    awaiting_authorization, `target_user_id` is the caller, and `authorization` has the type oauth, with
    `provider` (the connector ID), `provider_name`, `title`, `message`, `url` (the launch page),
    `handoff_token` and `expires_at`. A page with the origin of the `return_url` opens `url` and posts
    `handoff_token` to it. A native app opens `url#handoff_token=<handoff_token>` in its web
    authentication sheet. After the connection, the step runs again with `authorization.status`
    connected and no `handoff_token`, and the call runs in the same reply. The login is declined if the
    client sends a `tool_approval` with the `tool_call_id` and `allowed` false, or if the person refuses
    at the provider. A consent that ends without a connection for another reason, for example with
    another account, is failed. A consent that does not end before `expires_at` is expired. In each of
    these cases, the step is cancelled, `authorization.status` has the reason, and the call does
    nothing.
    `tool_call.started`, `tool_call.progress` and `tool_call.finished` (`ToolCallState`) give the state
    of a call for a client to show, for each call, also for a call that another watcher runs. Each frame
    has the full state of the call: store only the last frame for each `tool_call_id`.
    The client sends `tool_result`, `tool_hold`, `tool_update` and `tool_approval` about tool calls, and
    `say`, `respond`, `interrupt` and `close` to act on the session. Only a server-side caller can send
    `say`. If a client device sends it, the router sends an `error` frame with the `context` `command`,
    does not say the text, and does not close the socket. A client device needs the permissions of
    `createResponse` to send `respond` or `interrupt`, the permissions of `stopSession` to send `close`,
    and the permissions of `answerConversationToolApproval` to send `tool_approval`. If the user does
    not have the permissions for a frame, the router sends an `error` frame with the code
    `permission_denied` only to the socket that sent the frame, and does not close the socket. If the
    user cannot read sessions, the router refuses the upgrade with a 403 and the code
    `permission_denied`. One socket message must be 5 MiB or smaller.
    In a session in Stream Chat, a `respond` command with `request_id` gets a `command_accepted` frame
    with a `command` receipt: `request_id`, `user_message_id`, `assistant_message_id`, `state` and
    `duplicate`. A personal persistent text session needs `request_id`. A retry with the same
    `request_id`, text and images gets the same IDs, and the model does not run again. If the content is
    different, the router sends an `error` frame. `respond` can have `images: [{url, detail}]`, as the
    `images` of `createResponse`. In a session in Stream Chat, the images of a command with `request_id`
    or with no text must be data URIs. The list must have 8 items or fewer. The router uploads them to
    the channel of the conversation and shows them on the message of the person. On a session that a
    dispatch worker opened for a message from a channel, the message is in the channel. The router
    writes and uploads nothing, and `user_message_id` is empty. A reused `request_id` gets a duplicate
    receipt, also with different text or images. After a restart, the router reports an interrupted
    command and does not run it again. For video, the router sends `get_video_frames` tool calls, and
    the client answers them with `tool_result`. The router does not add video frames to a turn
    automatically.
    An `interrupt` command with `request_id` stops that command and sends `command_stopped` with its
    last receipt. If the command ended before, the router sends its receipt again and does not stop the
    current command. For an unknown command, the router sends an `error` frame. Without `request_id`,
    `interrupt` stops the current reply.
    A `tool_call` is the only frame that the client must answer. It has `id`, `name`, `arguments`,
    `request_id`, `turn_id`, `session_id`, `run`, `user` and `conversation`. `user` has the `id` and
    `name` of the person whose turn started the call, if the router knows them. `conversation` has the
    `cid` if the router stores the conversation, and the `custom` of the session. Every watcher gets
    every `tool_call`. `run` is true if this watcher runs the call. Only the watcher that runs the call
    answers it. The router drops a result from another watcher while the call waits. A watcher sets the
    tools that it runs with the `tools` query parameter. If it does not set it, the watcher runs the
    tools of the session if it is on the side that created the session. For a session that a backend
    created, this side is a backend. For a session that a device created, it is the same person. Only a
    backend runs a tool that a backend declared. If no attached watcher runs the tool, the call fails
    immediately. The router sends `tool_cancel` (`id`, `request_id`, `turn_id`) when the call is not
    necessary now: its timeout ended, or the caller interrupted a call to an `interruptible` tool.
    The tool calls of a durable personal command have `request_id` and `turn_id`. The result must have
    the same two values, so that another command or turn cannot take the result. A `tool_result`,
    `tool_hold`, `tool_update` or `tool_approval` identifies its call with `tool_call_id`, or with `id`
    as in the `tool_call`. If both are set, the router uses `tool_call_id`. An `id` that is not a string
    identifies no call. If a `tool_result` has no call ID, the router sends an `error` frame with the
    `context` `tool`. If no call waits for a `tool_result`, the router sends `tool_result_ignored`. For
    example, the call has a result already, was cancelled or timed out, or it is a call of a durable
    command and the result does not have its `request_id` and `turn_id`. The frame has `reason` and the
    `tool_call_id`, `request_id` and `turn_id` of the result, each only if the result had it. Each ID
    has its first 128 bytes only, but the `tool_call_id` of a call that the session waits for is
    complete. The router does not close the socket. Every watcher gets these frames. A result that
    arrives at the same time as the timeout of its call can be lost with no frame. The router drops,
    with no frame, a result from a watcher that does not run a call that still waits. After the call
    stops waiting, a result from any watcher gets `tool_result_ignored`.
    `tool_result.output` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has an `image_url` object with `url` (an HTTP(S) URL or a data URI) and an optional `detail`.
    Available values of `detail`: "auto", "low", "high".
    While a watcher runs a call, it can send `tool_hold` (`tool_call_id`). Then the call continues if
    the caller talks over the agent. Without a hold, the caller talking over the agent cancels a call to
    an `interruptible` tool. Every watcher gets `tool_held` (`id`) if the hold succeeded, or
    `tool_cancel` if the call stopped before. Its `id` is the full ID of the call, or the first 128
    bytes of the sent ID if the session has no such call. An `interrupt` command cancels a held call
    too.
    The watcher that runs a call can also send `tool_update` (`tool_call_id`, `text`, `verbatim`,
    `custom`) about the progress of the call. On a voice call, the agent tells the caller in its own
    words when nobody talks. A persistent conversation shows `text` as the summary of the step of the
    call until the call ends. On speech-to-speech, OpenAI Realtime gets the update while the call is
    open. Gemini 3.1 Flash Live, Gemini 3.8 Live and Gemini 4 Live also get it, at the default or
    minimal thinking level. Other speech-to-speech models do not get it. With `verbatim` true, the agent
    says or posts `text` as it is. The router ignores `verbatim` from a client device. A newer update
    replaces an update that the agent did not say yet, and the result of the call replaces both.
    `custom` is an object. It replaces the `custom` of the call in its `ToolCallState`. An update with
    `custom` and no `text` changes only `custom`, and the agent does not say it. Every watcher gets
    `tool_updated` (`id`, `turn_id`, `tool`, `text`, `verbatim`, `custom`) for each update with text.
    The router drops an update or a hold from a watcher that does not run the call.
    On a voice call, the agent asks the caller about a call to a tool with an `approval`. The router
    sends the call only after the caller agrees, with `approved` true. A watcher does not ask again. In
    text, a call to a tool with an `approval` waits for a person. The client sends the answer of the
    person with `tool_approval` (`tool_call_id`, `request_id`, `turn_id`, `allowed`, and an optional
    `summary` that a declined call shows), before it sends the `tool_result` of the call. To decline a
    connector call that waits for the person to log in (`awaiting_authorization`), send `tool_approval`
    with only its `tool_call_id` and `allowed` false. The router answers that call itself. A connector
    call whose binding sets `require_approval` waits on its step (`awaiting_approval`) for the user of
    the session. The router sends the call only after that user or their backend allows it with a
    `tool_approval` that has the `tool_call_id`, the `request_id` of the command and `allowed`.
    `turn_id` is optional. If the user declines the call, or does not answer in 10 minutes, the router
    does not send the call and tells the model. Such a call needs no `tool_result`.
    If no call waits for a `tool_approval`, the router sends `tool_approval_ignored`, with the same
    fields as `tool_result_ignored`. For example, the call has an answer already, stopped, or has a
    different `request_id` or `turn_id`. The router does not close the socket, and every watcher gets
    the frame. The router also sends it for the call of a durable command if the approval has
    `request_id` and no `turn_id`. The `reason` is that `turn_id` is missing. A call outside a durable
    command waits for its `tool_result`, so an approval before the result with no `request_id` gets no
    answer.
    A watcher that can lose its connection, for example when the router restarts, sets `resumable=true`.
    Then the first frame is `resumed`, and each later frame has a `cursor`, except `hearing`,
    `healthcheck` and an `error` frame that refuses a client frame for a missing permission. The router
    does not send that `error` frame again when the socket resumes. To connect again, open the socket
    again with the same credentials and with `cursor` set to the last cursor that the client got. The
    router sends again the frames after it, then the live frames. A session stores its last 256 frames
    for this while the router runs the session: a persistent text session until 5 minutes after its last
    watcher left, and a call until it ends. `resumed` has `cursor`, the position where the stream
    continues, and `complete`. `complete` is false if some frames after the cursor are not available,
    because the router restarted, the conversation opened again, or the watcher missed more than 256
    frames. Then read the missed part from the conversation. If the client sets `request_id`,
    `resumed.command` is the receipt of that command. If the router stopped a reply because the router
    shut down, its command is `interrupted`. The router does not run it again: to get the answer, send
    the question again with a new request ID.
    If the router stops a session because it shuts down, it closes a resumable socket with 1012 (service
    restart): connect again. A socket that the router relays from another node closes with 1011 in two
    cases: that node gives the watcher back while the session continues, or that node does not answer
    for 90 seconds. The router sends a ping to the node every 30 seconds, so the socket closes in 2
    minutes or less after the node stops. A resumable socket can then connect again. A socket that is
    not resumable gets no `resumed` and no `cursor`. If the router stops its session because the router
    shuts down, it closes with 1000. A relayed socket that is not resumable also closes with 1011, as
    above.
    A browser answers the WebSocket pings of the router. The page cannot see the pings. So if the
    network stops without a close, the page cannot find that its socket is dead until TCP stops, some
    minutes later. A watcher that sets `healthcheck=true` gets `{"type": "healthcheck", "interval_ms":
    10000}` every `interval_ms`, from when the socket opens, together with the other frames. A
    healthcheck has no `cursor`, and the router does not send it again to a socket that resumes. Start
    to count intervals only after the first healthcheck arrives. After that, if the client gets no frame
    for two or three intervals, close the socket and open it again, with `cursor` if it is resumable. A
    client device can call it.

    Args:
        id (str):
        interim (bool | Unset):  Default: False.
        decisions (bool | Unset):  Default: True.
        replay_pending_tools (bool | Unset):  Default: False.
        tools (str | Unset):
        resumable (bool | Unset):  Default: False.
        cursor (str | Unset):
        request_id (str | Unset):
        healthcheck (bool | Unset):  Default: False.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            interim=interim,
            decisions=decisions,
            replay_pending_tools=replay_pending_tools,
            tools=tools,
            resumable=resumable,
            cursor=cursor,
            request_id=request_id,
            healthcheck=healthcheck,
        )
    ).parsed
