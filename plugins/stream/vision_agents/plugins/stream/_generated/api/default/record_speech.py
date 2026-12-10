from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.speech import Speech
from ...models.speech_request import SpeechRequest
from ...types import Response


def _get_kwargs(
    *,
    body: SpeechRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/tts/recordings",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | Speech | None:
    if response.status_code == 202:
        response_202 = Speech.from_dict(response.json())

        return response_202

    if response.status_code == 400:
        response_400 = ErrorResponse.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ErrorResponse.from_dict(response.json())

        return response_401

    if response.status_code == 402:
        response_402 = ErrorResponse.from_dict(response.json())

        return response_402

    if response.status_code == 403:
        response_403 = ErrorResponse.from_dict(response.json())

        return response_403

    if response.status_code == 404:
        response_404 = ErrorResponse.from_dict(response.json())

        return response_404

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if response.status_code == 503:
        response_503 = ErrorResponse.from_dict(response.json())

        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ErrorResponse | Speech]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SpeechRequest,
) -> Response[ErrorResponse | Speech]:
    """Synthesize a text into an audio file

     Creates a job that converts a whole text into one audio file. The response has the ID of the job.
    Get the result with getSpeech, or set callback. If inline is true, the response has the audio. The
    router stores nothing. An inline request must have text of 16000 characters or fewer, and must not
    have callback. Otherwise, the response is a 400. An inline request has a limit of 90 seconds. If an
    inline synthesis fails, the response is a 202 with the status failed and the reason in error. If the
    router refuses an inline request for a billing reason, the response is a 402 or a 403. If the model
    can only stream, the response is a 400. The voice field of the result has the voice that the router
    used. A client device cannot call it.

    Args:
        body (SpeechRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Speech]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: SpeechRequest,
) -> ErrorResponse | Speech | None:
    """Synthesize a text into an audio file

     Creates a job that converts a whole text into one audio file. The response has the ID of the job.
    Get the result with getSpeech, or set callback. If inline is true, the response has the audio. The
    router stores nothing. An inline request must have text of 16000 characters or fewer, and must not
    have callback. Otherwise, the response is a 400. An inline request has a limit of 90 seconds. If an
    inline synthesis fails, the response is a 202 with the status failed and the reason in error. If the
    router refuses an inline request for a billing reason, the response is a 402 or a 403. If the model
    can only stream, the response is a 400. The voice field of the result has the voice that the router
    used. A client device cannot call it.

    Args:
        body (SpeechRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Speech
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SpeechRequest,
) -> Response[ErrorResponse | Speech]:
    """Synthesize a text into an audio file

     Creates a job that converts a whole text into one audio file. The response has the ID of the job.
    Get the result with getSpeech, or set callback. If inline is true, the response has the audio. The
    router stores nothing. An inline request must have text of 16000 characters or fewer, and must not
    have callback. Otherwise, the response is a 400. An inline request has a limit of 90 seconds. If an
    inline synthesis fails, the response is a 202 with the status failed and the reason in error. If the
    router refuses an inline request for a billing reason, the response is a 402 or a 403. If the model
    can only stream, the response is a 400. The voice field of the result has the voice that the router
    used. A client device cannot call it.

    Args:
        body (SpeechRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Speech]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: SpeechRequest,
) -> ErrorResponse | Speech | None:
    """Synthesize a text into an audio file

     Creates a job that converts a whole text into one audio file. The response has the ID of the job.
    Get the result with getSpeech, or set callback. If inline is true, the response has the audio. The
    router stores nothing. An inline request must have text of 16000 characters or fewer, and must not
    have callback. Otherwise, the response is a 400. An inline request has a limit of 90 seconds. If an
    inline synthesis fails, the response is a 202 with the status failed and the reason in error. If the
    router refuses an inline request for a billing reason, the response is a 402 or a 403. If the model
    can only stream, the response is a 400. The voice field of the result has the voice that the router
    used. A client device cannot call it.

    Args:
        body (SpeechRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Speech
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
