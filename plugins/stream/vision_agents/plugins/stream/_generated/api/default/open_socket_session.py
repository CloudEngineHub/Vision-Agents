from http import HTTPStatus
from typing import Any, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs() -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/socket",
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
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Open a voice session over a socket

     Opens a voice session that sends its audio over this WebSocket. The session does not join a Stream
    call. OpenAPI cannot describe the frames after the upgrade. Each text frame is a JSON object with a
    `type`.
    The first frame of the client must be `start`, and it must arrive in 30 seconds. It has `session`, a
    `CreateSessionRequest`, and an optional `sample_rate`. The sample rate must be from 8000 to 192000.
    Defaults to 16000. The router checks `session` with the rules of `createSession`. You cannot set
    `call`. The session is always a voice session.
    The router answers with a `session` frame, which has the `Session` and the `sample_rate`. After it,
    the binary frames in the two directions are PCM16 mono audio at that rate: the audio of the person
    to the router, and the speech of the agent to the client, at the speed of a call. The router sends
    `cleared` when it discards speech that it sent before, because the person interrupted the agent.
    Tool calls and all other events go over the events socket of the session (`watchSession`).
    If the router refuses the start, it sends an `error` frame and closes the socket with 1008. The
    frame has `error` (the message), `code`, `error_type` and an empty `doc_url` (deprecated). `code`
    and `error_type` are the `code` and `type` of the `createSession` response for the same refusal.
    If the caller used all of the daily quota, the router refuses the upgrade with a 429 and `Retry-
    After`. A speech-to-speech session ends when the caller uses all of the daily quota. If the user
    cannot open a voice session, for example a guest, the router refuses the upgrade with a 403 and the
    code `permission_denied`.
    The session ends when the socket closes or when the client sends `stop`. When the session ends, the
    router closes the socket. A client device can call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs()

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Open a voice session over a socket

     Opens a voice session that sends its audio over this WebSocket. The session does not join a Stream
    call. OpenAPI cannot describe the frames after the upgrade. Each text frame is a JSON object with a
    `type`.
    The first frame of the client must be `start`, and it must arrive in 30 seconds. It has `session`, a
    `CreateSessionRequest`, and an optional `sample_rate`. The sample rate must be from 8000 to 192000.
    Defaults to 16000. The router checks `session` with the rules of `createSession`. You cannot set
    `call`. The session is always a voice session.
    The router answers with a `session` frame, which has the `Session` and the `sample_rate`. After it,
    the binary frames in the two directions are PCM16 mono audio at that rate: the audio of the person
    to the router, and the speech of the agent to the client, at the speed of a call. The router sends
    `cleared` when it discards speech that it sent before, because the person interrupted the agent.
    Tool calls and all other events go over the events socket of the session (`watchSession`).
    If the router refuses the start, it sends an `error` frame and closes the socket with 1008. The
    frame has `error` (the message), `code`, `error_type` and an empty `doc_url` (deprecated). `code`
    and `error_type` are the `code` and `type` of the `createSession` response for the same refusal.
    If the caller used all of the daily quota, the router refuses the upgrade with a 429 and `Retry-
    After`. A speech-to-speech session ends when the caller uses all of the daily quota. If the user
    cannot open a voice session, for example a guest, the router refuses the upgrade with a 403 and the
    code `permission_denied`.
    The session ends when the socket closes or when the client sends `stop`. When the session ends, the
    router closes the socket. A client device can call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        client=client,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Open a voice session over a socket

     Opens a voice session that sends its audio over this WebSocket. The session does not join a Stream
    call. OpenAPI cannot describe the frames after the upgrade. Each text frame is a JSON object with a
    `type`.
    The first frame of the client must be `start`, and it must arrive in 30 seconds. It has `session`, a
    `CreateSessionRequest`, and an optional `sample_rate`. The sample rate must be from 8000 to 192000.
    Defaults to 16000. The router checks `session` with the rules of `createSession`. You cannot set
    `call`. The session is always a voice session.
    The router answers with a `session` frame, which has the `Session` and the `sample_rate`. After it,
    the binary frames in the two directions are PCM16 mono audio at that rate: the audio of the person
    to the router, and the speech of the agent to the client, at the speed of a call. The router sends
    `cleared` when it discards speech that it sent before, because the person interrupted the agent.
    Tool calls and all other events go over the events socket of the session (`watchSession`).
    If the router refuses the start, it sends an `error` frame and closes the socket with 1008. The
    frame has `error` (the message), `code`, `error_type` and an empty `doc_url` (deprecated). `code`
    and `error_type` are the `code` and `type` of the `createSession` response for the same refusal.
    If the caller used all of the daily quota, the router refuses the upgrade with a 429 and `Retry-
    After`. A speech-to-speech session ends when the caller uses all of the daily quota. If the user
    cannot open a voice session, for example a guest, the router refuses the upgrade with a 403 and the
    code `permission_denied`.
    The session ends when the socket closes or when the client sends `stop`. When the session ends, the
    router closes the socket. A client device can call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs()

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Open a voice session over a socket

     Opens a voice session that sends its audio over this WebSocket. The session does not join a Stream
    call. OpenAPI cannot describe the frames after the upgrade. Each text frame is a JSON object with a
    `type`.
    The first frame of the client must be `start`, and it must arrive in 30 seconds. It has `session`, a
    `CreateSessionRequest`, and an optional `sample_rate`. The sample rate must be from 8000 to 192000.
    Defaults to 16000. The router checks `session` with the rules of `createSession`. You cannot set
    `call`. The session is always a voice session.
    The router answers with a `session` frame, which has the `Session` and the `sample_rate`. After it,
    the binary frames in the two directions are PCM16 mono audio at that rate: the audio of the person
    to the router, and the speech of the agent to the client, at the speed of a call. The router sends
    `cleared` when it discards speech that it sent before, because the person interrupted the agent.
    Tool calls and all other events go over the events socket of the session (`watchSession`).
    If the router refuses the start, it sends an `error` frame and closes the socket with 1008. The
    frame has `error` (the message), `code`, `error_type` and an empty `doc_url` (deprecated). `code`
    and `error_type` are the `code` and `type` of the `createSession` response for the same refusal.
    If the caller used all of the daily quota, the router refuses the upgrade with a 429 and `Retry-
    After`. A speech-to-speech session ends when the caller uses all of the daily quota. If the user
    cannot open a voice session, for example a guest, the router refuses the upgrade with a 403 and the
    code `permission_denied`.
    The session ends when the socket closes or when the client sends `stop`. When the session ends, the
    router closes the socket. A client device can call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
        )
    ).parsed
