from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.modality import Modality
from ...types import Response


def _get_kwargs(
    modality: Modality,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/{modality}/stream".format(
            modality=quote(str(modality), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 101:
        response_101 = cast(Any, None)
        return response_101

    if response.status_code == 400:
        response_400 = ErrorResponse.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ErrorResponse.from_dict(response.json())

        return response_401

    if response.status_code == 403:
        response_403 = ErrorResponse.from_dict(response.json())

        return response_403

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
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Route a model over a socket

     Opens a WebSocket for a caller that runs its own pipeline. The client sends audio or text and gets
    transcripts, audio or replies from a routed model. The router selects the model, fails over to the
    next model and bills the work as it does in a session. Frames are JSON objects with a `type`, or
    binary audio. A frame from the client must be 5 MiB or smaller.
    The first frame of the client must be `start`, in 30 seconds or less. A frame without `type` is also
    a start frame. It must set `target`, the `target` of the option block of the modality (for example
    `stt.target`) or `config_id`. `config_id` is the ID or the name of a stored router config. A value
    in the frame replaces the value of the config, field by field. The frame can have the option block
    of the modality: `stt` (`SttOptions`), `tts` (`TtsOptions`), `llm` (`LlmOptions`) or `sts`
    (`StsOptions`). It can also have `voice` (tts, sts), `languages` (stt, tts, sts), `keyterms` (stt),
    `sample_rate` (stt, sts), `tools` (sts), `agent_id`, `call_id` and `tags`. `keyterms` must have 100
    items or fewer. `agent_id` and `call_id` link the work to a conversation. `tags` are your own cost
    labels. Then the router sends `started` with `provider` and `model`.
    For stt, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. The router ignores text frames from the client. It sends `transcript` frames
    with `text`, `final`, `confidence`, `language`, `speaker`, `provider`, `model`, `processing_time_ms`
    and `audio_duration_ms`. If the model fails, the router can give the session to the next model. Then
    it sends `started` again with the `provider` and `model` of the next model.
    For tts, the client sends `speak` frames with `text` and optional `id`, `final`, `voice` and
    `language`. `id` must have 128 bytes or fewer. `final` defaults to true. To send an utterance in
    pieces, use the same `id` and set `final` to false on each piece before the last piece. An
    `interrupt` frame stops the speech. `started` also has `streaming`, and `voice` if the router knows
    the voice. The router sends the audio as binary frames. Each binary frame starts with an 8-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16 and 2 reserved
    bytes. PCM16 samples follow the header. After each utterance, the router sends `synthesis_complete`
    with `id`, `provider`, `model`, `characters`, `audio_duration_ms`, `time_to_first_byte_ms`,
    `synthesis_time_ms` and `interrupted`.
    For llm, the client sends `respond` frames. Each frame has an `id` and the fields of one response:
    `instructions`, `messages`, `tools`, `tool_choice`, `max_output_tokens`, `temperature`,
    `reasoning_effort`, `format`, `verbosity`, `store`, `previous_response_id`, `conversation`,
    `prompt_cache_key` and `metadata`. A frame for a Claude model may also have `anthropic_beta`,
    `thinking` and `context_management`, which the router sends to Anthropic as given, and a tool may
    have `defer_loading`. The router sends only the betas it supports and ignores the rest. A `system`
    message after the first turn stays a system turn on a Claude model that follows one. Sonnet 5.5
    follows one only when `anthropic_beta` has `per-turn-control-2026-07-01`; without it the router
    tells the message on the user's side. A field that the frame does not set gets the value of the llm
    block of the start frame or of the config. The format json_schema is not available on the socket:
    the router uses text. `started` also has `tool_history: true`. For each response, the router sends
    `delta` and `reasoning_delta` frames, and one `complete` frame at the end. `complete` has `status`
    (`completed`, `incomplete`, `failed` or `cancelled`), `incomplete_reason`, `text`, `tool_calls`, the
    token counts and `time_to_first_token_ms`. An `interrupt` frame with `response_ids` stops those
    responses. A stopped response ends with a `complete` frame with the status `cancelled`, and the
    router bills the part of the response that the model produced.
    `messages[].content` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has `image_url: {url, detail}`. `url` is an HTTP(S) URL or a data URI. Available values of `detail`:
    "auto", "low", "high". Use the target `vlm` to select a model that accepts images. If the model does
    not accept images, the router sends an `error` frame and does not bill the response. A message with
    the role `assistant` can have `tool_calls: [{id, name, arguments, signature}]`. `arguments` is a
    JSON string. A message with the role `tool` must have `tool_call_id`.
    A message with the role `assistant` can also have `reasoning: [{text, signature, redacted,
    after_tool_calls, after_text}]`. Send the list from the `complete` frame of that response without
    changes. Only the provider anthropic uses it. The other providers ignore it. `after_tool_calls` is
    the number of tool calls before the block. For a block before the first tool call, `after_text` is
    the number of bytes (UTF-8) of the text before the block. The router refuses a position that the
    message does not have, and blocks that are not in order. Also send the earlier part of the
    conversation without changes: the same instructions, tools and earlier messages, with new turns only
    at the end. If it changes, Claude can refuse the request or reply with old reasoning. A provider
    that signs its reasoning also sends a `reasoning` frame `{id, block}` when each block ends. Use
    these frames only to show the reasoning. For a replay, use only the blocks in `complete`. `complete`
    has only the blocks that the router can put back in the correct position, and no blocks for a failed
    response.
    For sts, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. `started` also has `sample_rate`, the sample rate of the audio of the model.
    The router sends the voice of the model as binary frames. Each binary frame starts with a 16-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16, the header version
    as a uint16, the generation of the reply as a uint32 and the chunk index as a uint32. PCM16 samples
    follow the header. Use the generation to drop the audio of a reply that `response_complete` reported
    as interrupted. The router also sends `speech_started` and `speech_stopped` when the model hears the
    caller start or stop speaking, with `segment_id` and the audio offsets if the model gives them. It
    sends `input_transcript` and `output_transcript` for what the model heard and said. Each has `mode`,
    `text` and `group_closed`, and `segment_id`, `event_id`, `revision`, `snapshot`,
    `provider_finality`, `capture_status`, `start_ms` and `end_ms` if the model gives them. For each
    reply, it sends `response_started` (`id`, `generation`) and `response_complete` (`id`, `generation`,
    `text`, `interrupted` and the token counts). It sends `tool_call` (`id`, `response`, `name`,
    `arguments`) when the model calls a function, `tool_cancel` (`ids`) when the model cancels calls,
    and `session_expiring` (`time_left_ms`) before the vendor ends the session.
    On sts, the client can send these JSON frames. To send a typed turn, send `text` with `text`. To
    change the session, if the model allows it, send `instructions` with `instructions`, or `tools` with
    `tools`. For a model that accepts images, send `frame` with `image_url`, an image as a data URI. To
    answer a call, send `tool_result` with `tool_call_id` and `output` or `error`. The output must be
    text. To give the progress of a running call, send `tool_update` with `tool_call_id`, `text` and
    optional `verbatim`. To hold a call that the model still waits for, send `tool_hold` with
    `tool_call_id`: the router answers `tool_held` (`id`), or `tool_cancel` if the model does not wait
    for the call. To stop the reply, send `interrupt` with optional `played_ms`. `played_ms` is the part
    of the reply that the listener heard, in milliseconds. If the model cannot do the action of a frame,
    the router sends an `error` frame. The router sends a WebSocket ping every 45 seconds. If the client
    does not answer for 90 seconds, the router ends the session.
    Every `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. An error of a model also has
    `context` and `fatal`. For tts, llm and sts, it also has `id`. A failed model has the code
    `model_failed` (`unavailable`). A failed database or network has the code `unavailable`
    (`unavailable`). Any other failure of the router has the code `internal_error` (`internal`). A
    response that the prompt injection screen refused has the code `prompt_injection`, and its
    `complete` frame has the status `failed`. A refusal about money has a code such as
    `account_suspended` (`permission`), or `insufficient_credits`, `system_limit_reached` or
    `spend_limit_reached` (`payment_required`). `account_suspended` applies to every model. The other
    codes apply only to a model that costs money.
    After the router reads the config and the tags of the start frame, the last frame is `closed`. Then
    the router closes the socket with 1000. After a failure, the close code is 1008 if the router
    refused the routing request, for example an unknown target, or if the refusal is about money. For
    other failures, the close code is 1011, also for a refused start frame and an unknown `config_id`.
    The close reason is the `code` of the failure.
    A settled `transcript`, a `synthesis_complete`, a `complete` and a `response_complete` have
    `cost_micros`: the cost of that turn, utterance or response, in millionths of a US dollar. A cost
    that the router records when the socket closes is on no frame, for example the last audio of a
    transcriber. When the balance of the organization goes down to `low` or `exhausted`, the router
    sends a `balance` frame with `balance_micros` and `warning`. These are the values of the X-Stream-
    Balance-Micros and X-Stream-Balance-Warning headers of an HTTP response. The router sends the frame
    one time for each change of state, and immediately after `started` if the balance is already in that
    state.
    The socket serves only stt, tts, llm and sts. For another modality, the response is a 400. Use
    `/v1/search` for search. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        modality=modality,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Route a model over a socket

     Opens a WebSocket for a caller that runs its own pipeline. The client sends audio or text and gets
    transcripts, audio or replies from a routed model. The router selects the model, fails over to the
    next model and bills the work as it does in a session. Frames are JSON objects with a `type`, or
    binary audio. A frame from the client must be 5 MiB or smaller.
    The first frame of the client must be `start`, in 30 seconds or less. A frame without `type` is also
    a start frame. It must set `target`, the `target` of the option block of the modality (for example
    `stt.target`) or `config_id`. `config_id` is the ID or the name of a stored router config. A value
    in the frame replaces the value of the config, field by field. The frame can have the option block
    of the modality: `stt` (`SttOptions`), `tts` (`TtsOptions`), `llm` (`LlmOptions`) or `sts`
    (`StsOptions`). It can also have `voice` (tts, sts), `languages` (stt, tts, sts), `keyterms` (stt),
    `sample_rate` (stt, sts), `tools` (sts), `agent_id`, `call_id` and `tags`. `keyterms` must have 100
    items or fewer. `agent_id` and `call_id` link the work to a conversation. `tags` are your own cost
    labels. Then the router sends `started` with `provider` and `model`.
    For stt, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. The router ignores text frames from the client. It sends `transcript` frames
    with `text`, `final`, `confidence`, `language`, `speaker`, `provider`, `model`, `processing_time_ms`
    and `audio_duration_ms`. If the model fails, the router can give the session to the next model. Then
    it sends `started` again with the `provider` and `model` of the next model.
    For tts, the client sends `speak` frames with `text` and optional `id`, `final`, `voice` and
    `language`. `id` must have 128 bytes or fewer. `final` defaults to true. To send an utterance in
    pieces, use the same `id` and set `final` to false on each piece before the last piece. An
    `interrupt` frame stops the speech. `started` also has `streaming`, and `voice` if the router knows
    the voice. The router sends the audio as binary frames. Each binary frame starts with an 8-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16 and 2 reserved
    bytes. PCM16 samples follow the header. After each utterance, the router sends `synthesis_complete`
    with `id`, `provider`, `model`, `characters`, `audio_duration_ms`, `time_to_first_byte_ms`,
    `synthesis_time_ms` and `interrupted`.
    For llm, the client sends `respond` frames. Each frame has an `id` and the fields of one response:
    `instructions`, `messages`, `tools`, `tool_choice`, `max_output_tokens`, `temperature`,
    `reasoning_effort`, `format`, `verbosity`, `store`, `previous_response_id`, `conversation`,
    `prompt_cache_key` and `metadata`. A frame for a Claude model may also have `anthropic_beta`,
    `thinking` and `context_management`, which the router sends to Anthropic as given, and a tool may
    have `defer_loading`. The router sends only the betas it supports and ignores the rest. A `system`
    message after the first turn stays a system turn on a Claude model that follows one. Sonnet 5.5
    follows one only when `anthropic_beta` has `per-turn-control-2026-07-01`; without it the router
    tells the message on the user's side. A field that the frame does not set gets the value of the llm
    block of the start frame or of the config. The format json_schema is not available on the socket:
    the router uses text. `started` also has `tool_history: true`. For each response, the router sends
    `delta` and `reasoning_delta` frames, and one `complete` frame at the end. `complete` has `status`
    (`completed`, `incomplete`, `failed` or `cancelled`), `incomplete_reason`, `text`, `tool_calls`, the
    token counts and `time_to_first_token_ms`. An `interrupt` frame with `response_ids` stops those
    responses. A stopped response ends with a `complete` frame with the status `cancelled`, and the
    router bills the part of the response that the model produced.
    `messages[].content` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has `image_url: {url, detail}`. `url` is an HTTP(S) URL or a data URI. Available values of `detail`:
    "auto", "low", "high". Use the target `vlm` to select a model that accepts images. If the model does
    not accept images, the router sends an `error` frame and does not bill the response. A message with
    the role `assistant` can have `tool_calls: [{id, name, arguments, signature}]`. `arguments` is a
    JSON string. A message with the role `tool` must have `tool_call_id`.
    A message with the role `assistant` can also have `reasoning: [{text, signature, redacted,
    after_tool_calls, after_text}]`. Send the list from the `complete` frame of that response without
    changes. Only the provider anthropic uses it. The other providers ignore it. `after_tool_calls` is
    the number of tool calls before the block. For a block before the first tool call, `after_text` is
    the number of bytes (UTF-8) of the text before the block. The router refuses a position that the
    message does not have, and blocks that are not in order. Also send the earlier part of the
    conversation without changes: the same instructions, tools and earlier messages, with new turns only
    at the end. If it changes, Claude can refuse the request or reply with old reasoning. A provider
    that signs its reasoning also sends a `reasoning` frame `{id, block}` when each block ends. Use
    these frames only to show the reasoning. For a replay, use only the blocks in `complete`. `complete`
    has only the blocks that the router can put back in the correct position, and no blocks for a failed
    response.
    For sts, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. `started` also has `sample_rate`, the sample rate of the audio of the model.
    The router sends the voice of the model as binary frames. Each binary frame starts with a 16-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16, the header version
    as a uint16, the generation of the reply as a uint32 and the chunk index as a uint32. PCM16 samples
    follow the header. Use the generation to drop the audio of a reply that `response_complete` reported
    as interrupted. The router also sends `speech_started` and `speech_stopped` when the model hears the
    caller start or stop speaking, with `segment_id` and the audio offsets if the model gives them. It
    sends `input_transcript` and `output_transcript` for what the model heard and said. Each has `mode`,
    `text` and `group_closed`, and `segment_id`, `event_id`, `revision`, `snapshot`,
    `provider_finality`, `capture_status`, `start_ms` and `end_ms` if the model gives them. For each
    reply, it sends `response_started` (`id`, `generation`) and `response_complete` (`id`, `generation`,
    `text`, `interrupted` and the token counts). It sends `tool_call` (`id`, `response`, `name`,
    `arguments`) when the model calls a function, `tool_cancel` (`ids`) when the model cancels calls,
    and `session_expiring` (`time_left_ms`) before the vendor ends the session.
    On sts, the client can send these JSON frames. To send a typed turn, send `text` with `text`. To
    change the session, if the model allows it, send `instructions` with `instructions`, or `tools` with
    `tools`. For a model that accepts images, send `frame` with `image_url`, an image as a data URI. To
    answer a call, send `tool_result` with `tool_call_id` and `output` or `error`. The output must be
    text. To give the progress of a running call, send `tool_update` with `tool_call_id`, `text` and
    optional `verbatim`. To hold a call that the model still waits for, send `tool_hold` with
    `tool_call_id`: the router answers `tool_held` (`id`), or `tool_cancel` if the model does not wait
    for the call. To stop the reply, send `interrupt` with optional `played_ms`. `played_ms` is the part
    of the reply that the listener heard, in milliseconds. If the model cannot do the action of a frame,
    the router sends an `error` frame. The router sends a WebSocket ping every 45 seconds. If the client
    does not answer for 90 seconds, the router ends the session.
    Every `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. An error of a model also has
    `context` and `fatal`. For tts, llm and sts, it also has `id`. A failed model has the code
    `model_failed` (`unavailable`). A failed database or network has the code `unavailable`
    (`unavailable`). Any other failure of the router has the code `internal_error` (`internal`). A
    response that the prompt injection screen refused has the code `prompt_injection`, and its
    `complete` frame has the status `failed`. A refusal about money has a code such as
    `account_suspended` (`permission`), or `insufficient_credits`, `system_limit_reached` or
    `spend_limit_reached` (`payment_required`). `account_suspended` applies to every model. The other
    codes apply only to a model that costs money.
    After the router reads the config and the tags of the start frame, the last frame is `closed`. Then
    the router closes the socket with 1000. After a failure, the close code is 1008 if the router
    refused the routing request, for example an unknown target, or if the refusal is about money. For
    other failures, the close code is 1011, also for a refused start frame and an unknown `config_id`.
    The close reason is the `code` of the failure.
    A settled `transcript`, a `synthesis_complete`, a `complete` and a `response_complete` have
    `cost_micros`: the cost of that turn, utterance or response, in millionths of a US dollar. A cost
    that the router records when the socket closes is on no frame, for example the last audio of a
    transcriber. When the balance of the organization goes down to `low` or `exhausted`, the router
    sends a `balance` frame with `balance_micros` and `warning`. These are the values of the X-Stream-
    Balance-Micros and X-Stream-Balance-Warning headers of an HTTP response. The router sends the frame
    one time for each change of state, and immediately after `started` if the balance is already in that
    state.
    The socket serves only stt, tts, llm and sts. For another modality, the response is a 400. Use
    `/v1/search` for search. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        modality=modality,
        client=client,
    ).parsed


async def asyncio_detailed(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Route a model over a socket

     Opens a WebSocket for a caller that runs its own pipeline. The client sends audio or text and gets
    transcripts, audio or replies from a routed model. The router selects the model, fails over to the
    next model and bills the work as it does in a session. Frames are JSON objects with a `type`, or
    binary audio. A frame from the client must be 5 MiB or smaller.
    The first frame of the client must be `start`, in 30 seconds or less. A frame without `type` is also
    a start frame. It must set `target`, the `target` of the option block of the modality (for example
    `stt.target`) or `config_id`. `config_id` is the ID or the name of a stored router config. A value
    in the frame replaces the value of the config, field by field. The frame can have the option block
    of the modality: `stt` (`SttOptions`), `tts` (`TtsOptions`), `llm` (`LlmOptions`) or `sts`
    (`StsOptions`). It can also have `voice` (tts, sts), `languages` (stt, tts, sts), `keyterms` (stt),
    `sample_rate` (stt, sts), `tools` (sts), `agent_id`, `call_id` and `tags`. `keyterms` must have 100
    items or fewer. `agent_id` and `call_id` link the work to a conversation. `tags` are your own cost
    labels. Then the router sends `started` with `provider` and `model`.
    For stt, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. The router ignores text frames from the client. It sends `transcript` frames
    with `text`, `final`, `confidence`, `language`, `speaker`, `provider`, `model`, `processing_time_ms`
    and `audio_duration_ms`. If the model fails, the router can give the session to the next model. Then
    it sends `started` again with the `provider` and `model` of the next model.
    For tts, the client sends `speak` frames with `text` and optional `id`, `final`, `voice` and
    `language`. `id` must have 128 bytes or fewer. `final` defaults to true. To send an utterance in
    pieces, use the same `id` and set `final` to false on each piece before the last piece. An
    `interrupt` frame stops the speech. `started` also has `streaming`, and `voice` if the router knows
    the voice. The router sends the audio as binary frames. Each binary frame starts with an 8-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16 and 2 reserved
    bytes. PCM16 samples follow the header. After each utterance, the router sends `synthesis_complete`
    with `id`, `provider`, `model`, `characters`, `audio_duration_ms`, `time_to_first_byte_ms`,
    `synthesis_time_ms` and `interrupted`.
    For llm, the client sends `respond` frames. Each frame has an `id` and the fields of one response:
    `instructions`, `messages`, `tools`, `tool_choice`, `max_output_tokens`, `temperature`,
    `reasoning_effort`, `format`, `verbosity`, `store`, `previous_response_id`, `conversation`,
    `prompt_cache_key` and `metadata`. A frame for a Claude model may also have `anthropic_beta`,
    `thinking` and `context_management`, which the router sends to Anthropic as given, and a tool may
    have `defer_loading`. The router sends only the betas it supports and ignores the rest. A `system`
    message after the first turn stays a system turn on a Claude model that follows one. Sonnet 5.5
    follows one only when `anthropic_beta` has `per-turn-control-2026-07-01`; without it the router
    tells the message on the user's side. A field that the frame does not set gets the value of the llm
    block of the start frame or of the config. The format json_schema is not available on the socket:
    the router uses text. `started` also has `tool_history: true`. For each response, the router sends
    `delta` and `reasoning_delta` frames, and one `complete` frame at the end. `complete` has `status`
    (`completed`, `incomplete`, `failed` or `cancelled`), `incomplete_reason`, `text`, `tool_calls`, the
    token counts and `time_to_first_token_ms`. An `interrupt` frame with `response_ids` stops those
    responses. A stopped response ends with a `complete` frame with the status `cancelled`, and the
    router bills the part of the response that the model produced.
    `messages[].content` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has `image_url: {url, detail}`. `url` is an HTTP(S) URL or a data URI. Available values of `detail`:
    "auto", "low", "high". Use the target `vlm` to select a model that accepts images. If the model does
    not accept images, the router sends an `error` frame and does not bill the response. A message with
    the role `assistant` can have `tool_calls: [{id, name, arguments, signature}]`. `arguments` is a
    JSON string. A message with the role `tool` must have `tool_call_id`.
    A message with the role `assistant` can also have `reasoning: [{text, signature, redacted,
    after_tool_calls, after_text}]`. Send the list from the `complete` frame of that response without
    changes. Only the provider anthropic uses it. The other providers ignore it. `after_tool_calls` is
    the number of tool calls before the block. For a block before the first tool call, `after_text` is
    the number of bytes (UTF-8) of the text before the block. The router refuses a position that the
    message does not have, and blocks that are not in order. Also send the earlier part of the
    conversation without changes: the same instructions, tools and earlier messages, with new turns only
    at the end. If it changes, Claude can refuse the request or reply with old reasoning. A provider
    that signs its reasoning also sends a `reasoning` frame `{id, block}` when each block ends. Use
    these frames only to show the reasoning. For a replay, use only the blocks in `complete`. `complete`
    has only the blocks that the router can put back in the correct position, and no blocks for a failed
    response.
    For sts, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. `started` also has `sample_rate`, the sample rate of the audio of the model.
    The router sends the voice of the model as binary frames. Each binary frame starts with a 16-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16, the header version
    as a uint16, the generation of the reply as a uint32 and the chunk index as a uint32. PCM16 samples
    follow the header. Use the generation to drop the audio of a reply that `response_complete` reported
    as interrupted. The router also sends `speech_started` and `speech_stopped` when the model hears the
    caller start or stop speaking, with `segment_id` and the audio offsets if the model gives them. It
    sends `input_transcript` and `output_transcript` for what the model heard and said. Each has `mode`,
    `text` and `group_closed`, and `segment_id`, `event_id`, `revision`, `snapshot`,
    `provider_finality`, `capture_status`, `start_ms` and `end_ms` if the model gives them. For each
    reply, it sends `response_started` (`id`, `generation`) and `response_complete` (`id`, `generation`,
    `text`, `interrupted` and the token counts). It sends `tool_call` (`id`, `response`, `name`,
    `arguments`) when the model calls a function, `tool_cancel` (`ids`) when the model cancels calls,
    and `session_expiring` (`time_left_ms`) before the vendor ends the session.
    On sts, the client can send these JSON frames. To send a typed turn, send `text` with `text`. To
    change the session, if the model allows it, send `instructions` with `instructions`, or `tools` with
    `tools`. For a model that accepts images, send `frame` with `image_url`, an image as a data URI. To
    answer a call, send `tool_result` with `tool_call_id` and `output` or `error`. The output must be
    text. To give the progress of a running call, send `tool_update` with `tool_call_id`, `text` and
    optional `verbatim`. To hold a call that the model still waits for, send `tool_hold` with
    `tool_call_id`: the router answers `tool_held` (`id`), or `tool_cancel` if the model does not wait
    for the call. To stop the reply, send `interrupt` with optional `played_ms`. `played_ms` is the part
    of the reply that the listener heard, in milliseconds. If the model cannot do the action of a frame,
    the router sends an `error` frame. The router sends a WebSocket ping every 45 seconds. If the client
    does not answer for 90 seconds, the router ends the session.
    Every `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. An error of a model also has
    `context` and `fatal`. For tts, llm and sts, it also has `id`. A failed model has the code
    `model_failed` (`unavailable`). A failed database or network has the code `unavailable`
    (`unavailable`). Any other failure of the router has the code `internal_error` (`internal`). A
    response that the prompt injection screen refused has the code `prompt_injection`, and its
    `complete` frame has the status `failed`. A refusal about money has a code such as
    `account_suspended` (`permission`), or `insufficient_credits`, `system_limit_reached` or
    `spend_limit_reached` (`payment_required`). `account_suspended` applies to every model. The other
    codes apply only to a model that costs money.
    After the router reads the config and the tags of the start frame, the last frame is `closed`. Then
    the router closes the socket with 1000. After a failure, the close code is 1008 if the router
    refused the routing request, for example an unknown target, or if the refusal is about money. For
    other failures, the close code is 1011, also for a refused start frame and an unknown `config_id`.
    The close reason is the `code` of the failure.
    A settled `transcript`, a `synthesis_complete`, a `complete` and a `response_complete` have
    `cost_micros`: the cost of that turn, utterance or response, in millionths of a US dollar. A cost
    that the router records when the socket closes is on no frame, for example the last audio of a
    transcriber. When the balance of the organization goes down to `low` or `exhausted`, the router
    sends a `balance` frame with `balance_micros` and `warning`. These are the values of the X-Stream-
    Balance-Micros and X-Stream-Balance-Warning headers of an HTTP response. The router sends the frame
    one time for each change of state, and immediately after `started` if the balance is already in that
    state.
    The socket serves only stt, tts, llm and sts. For another modality, the response is a 400. Use
    `/v1/search` for search. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        modality=modality,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Route a model over a socket

     Opens a WebSocket for a caller that runs its own pipeline. The client sends audio or text and gets
    transcripts, audio or replies from a routed model. The router selects the model, fails over to the
    next model and bills the work as it does in a session. Frames are JSON objects with a `type`, or
    binary audio. A frame from the client must be 5 MiB or smaller.
    The first frame of the client must be `start`, in 30 seconds or less. A frame without `type` is also
    a start frame. It must set `target`, the `target` of the option block of the modality (for example
    `stt.target`) or `config_id`. `config_id` is the ID or the name of a stored router config. A value
    in the frame replaces the value of the config, field by field. The frame can have the option block
    of the modality: `stt` (`SttOptions`), `tts` (`TtsOptions`), `llm` (`LlmOptions`) or `sts`
    (`StsOptions`). It can also have `voice` (tts, sts), `languages` (stt, tts, sts), `keyterms` (stt),
    `sample_rate` (stt, sts), `tools` (sts), `agent_id`, `call_id` and `tags`. `keyterms` must have 100
    items or fewer. `agent_id` and `call_id` link the work to a conversation. `tags` are your own cost
    labels. Then the router sends `started` with `provider` and `model`.
    For stt, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. The router ignores text frames from the client. It sends `transcript` frames
    with `text`, `final`, `confidence`, `language`, `speaker`, `provider`, `model`, `processing_time_ms`
    and `audio_duration_ms`. If the model fails, the router can give the session to the next model. Then
    it sends `started` again with the `provider` and `model` of the next model.
    For tts, the client sends `speak` frames with `text` and optional `id`, `final`, `voice` and
    `language`. `id` must have 128 bytes or fewer. `final` defaults to true. To send an utterance in
    pieces, use the same `id` and set `final` to false on each piece before the last piece. An
    `interrupt` frame stops the speech. `started` also has `streaming`, and `voice` if the router knows
    the voice. The router sends the audio as binary frames. Each binary frame starts with an 8-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16 and 2 reserved
    bytes. PCM16 samples follow the header. After each utterance, the router sends `synthesis_complete`
    with `id`, `provider`, `model`, `characters`, `audio_duration_ms`, `time_to_first_byte_ms`,
    `synthesis_time_ms` and `interrupted`.
    For llm, the client sends `respond` frames. Each frame has an `id` and the fields of one response:
    `instructions`, `messages`, `tools`, `tool_choice`, `max_output_tokens`, `temperature`,
    `reasoning_effort`, `format`, `verbosity`, `store`, `previous_response_id`, `conversation`,
    `prompt_cache_key` and `metadata`. A frame for a Claude model may also have `anthropic_beta`,
    `thinking` and `context_management`, which the router sends to Anthropic as given, and a tool may
    have `defer_loading`. The router sends only the betas it supports and ignores the rest. A `system`
    message after the first turn stays a system turn on a Claude model that follows one. Sonnet 5.5
    follows one only when `anthropic_beta` has `per-turn-control-2026-07-01`; without it the router
    tells the message on the user's side. A field that the frame does not set gets the value of the llm
    block of the start frame or of the config. The format json_schema is not available on the socket:
    the router uses text. `started` also has `tool_history: true`. For each response, the router sends
    `delta` and `reasoning_delta` frames, and one `complete` frame at the end. `complete` has `status`
    (`completed`, `incomplete`, `failed` or `cancelled`), `incomplete_reason`, `text`, `tool_calls`, the
    token counts and `time_to_first_token_ms`. An `interrupt` frame with `response_ids` stops those
    responses. A stopped response ends with a `complete` frame with the status `cancelled`, and the
    router bills the part of the response that the model produced.
    `messages[].content` is a string or a list of parts: `[{type: text|image_url, ...}]`. An image part
    has `image_url: {url, detail}`. `url` is an HTTP(S) URL or a data URI. Available values of `detail`:
    "auto", "low", "high". Use the target `vlm` to select a model that accepts images. If the model does
    not accept images, the router sends an `error` frame and does not bill the response. A message with
    the role `assistant` can have `tool_calls: [{id, name, arguments, signature}]`. `arguments` is a
    JSON string. A message with the role `tool` must have `tool_call_id`.
    A message with the role `assistant` can also have `reasoning: [{text, signature, redacted,
    after_tool_calls, after_text}]`. Send the list from the `complete` frame of that response without
    changes. Only the provider anthropic uses it. The other providers ignore it. `after_tool_calls` is
    the number of tool calls before the block. For a block before the first tool call, `after_text` is
    the number of bytes (UTF-8) of the text before the block. The router refuses a position that the
    message does not have, and blocks that are not in order. Also send the earlier part of the
    conversation without changes: the same instructions, tools and earlier messages, with new turns only
    at the end. If it changes, Claude can refuse the request or reply with old reasoning. A provider
    that signs its reasoning also sends a `reasoning` frame `{id, block}` when each block ends. Use
    these frames only to show the reasoning. For a replay, use only the blocks in `complete`. `complete`
    has only the blocks that the router can put back in the correct position, and no blocks for a failed
    response.
    For sts, the client sends binary frames of PCM16 mono audio at `sample_rate`. The default
    `sample_rate` is 16000. `started` also has `sample_rate`, the sample rate of the audio of the model.
    The router sends the voice of the model as binary frames. Each binary frame starts with a 16-byte
    little-endian header: the sample rate as a uint32, the channel count as a uint16, the header version
    as a uint16, the generation of the reply as a uint32 and the chunk index as a uint32. PCM16 samples
    follow the header. Use the generation to drop the audio of a reply that `response_complete` reported
    as interrupted. The router also sends `speech_started` and `speech_stopped` when the model hears the
    caller start or stop speaking, with `segment_id` and the audio offsets if the model gives them. It
    sends `input_transcript` and `output_transcript` for what the model heard and said. Each has `mode`,
    `text` and `group_closed`, and `segment_id`, `event_id`, `revision`, `snapshot`,
    `provider_finality`, `capture_status`, `start_ms` and `end_ms` if the model gives them. For each
    reply, it sends `response_started` (`id`, `generation`) and `response_complete` (`id`, `generation`,
    `text`, `interrupted` and the token counts). It sends `tool_call` (`id`, `response`, `name`,
    `arguments`) when the model calls a function, `tool_cancel` (`ids`) when the model cancels calls,
    and `session_expiring` (`time_left_ms`) before the vendor ends the session.
    On sts, the client can send these JSON frames. To send a typed turn, send `text` with `text`. To
    change the session, if the model allows it, send `instructions` with `instructions`, or `tools` with
    `tools`. For a model that accepts images, send `frame` with `image_url`, an image as a data URI. To
    answer a call, send `tool_result` with `tool_call_id` and `output` or `error`. The output must be
    text. To give the progress of a running call, send `tool_update` with `tool_call_id`, `text` and
    optional `verbatim`. To hold a call that the model still waits for, send `tool_hold` with
    `tool_call_id`: the router answers `tool_held` (`id`), or `tool_cancel` if the model does not wait
    for the call. To stop the reply, send `interrupt` with optional `played_ms`. `played_ms` is the part
    of the reply that the listener heard, in milliseconds. If the model cannot do the action of a frame,
    the router sends an `error` frame. The router sends a WebSocket ping every 45 seconds. If the client
    does not answer for 90 seconds, the router ends the session.
    Every `error` frame has `error` (the message), `code`, `error_type` and an empty `doc_url`
    (deprecated), with the values of the HTTP response to the same failure. An error of a model also has
    `context` and `fatal`. For tts, llm and sts, it also has `id`. A failed model has the code
    `model_failed` (`unavailable`). A failed database or network has the code `unavailable`
    (`unavailable`). Any other failure of the router has the code `internal_error` (`internal`). A
    response that the prompt injection screen refused has the code `prompt_injection`, and its
    `complete` frame has the status `failed`. A refusal about money has a code such as
    `account_suspended` (`permission`), or `insufficient_credits`, `system_limit_reached` or
    `spend_limit_reached` (`payment_required`). `account_suspended` applies to every model. The other
    codes apply only to a model that costs money.
    After the router reads the config and the tags of the start frame, the last frame is `closed`. Then
    the router closes the socket with 1000. After a failure, the close code is 1008 if the router
    refused the routing request, for example an unknown target, or if the refusal is about money. For
    other failures, the close code is 1011, also for a refused start frame and an unknown `config_id`.
    The close reason is the `code` of the failure.
    A settled `transcript`, a `synthesis_complete`, a `complete` and a `response_complete` have
    `cost_micros`: the cost of that turn, utterance or response, in millionths of a US dollar. A cost
    that the router records when the socket closes is on no frame, for example the last audio of a
    transcriber. When the balance of the organization goes down to `low` or `exhausted`, the router
    sends a `balance` frame with `balance_micros` and `warning`. These are the values of the X-Stream-
    Balance-Micros and X-Stream-Balance-Warning headers of an HTTP response. The router sends the frame
    one time for each change of state, and immediately after `started` if the balance is already in that
    state.
    The socket serves only stt, tts, llm and sts. For another modality, the response is a 400. Use
    `/v1/search` for search. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            modality=modality,
            client=client,
        )
    ).parsed
