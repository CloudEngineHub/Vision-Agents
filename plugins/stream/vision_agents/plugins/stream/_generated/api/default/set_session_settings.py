from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.session import Session
from ...models.session_settings_request import SessionSettingsRequest
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: SessionSettingsRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/agents/sessions/{id}/settings".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | Session | None:
    if response.status_code == 200:
        response_200 = Session.from_dict(response.json())

        return response_200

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
) -> Response[ErrorResponse | Session]:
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
    body: SessionSettingsRequest,
) -> Response[ErrorResponse | Session]:
    """Change the models of a session

     Deprecated: use updateSession. Changes the models and the voice of a running session from the next
    turn. The agent config does not change. If a new model does not route, the request fails and nothing
    changes. A session with episode cards cannot change to a speech-to-speech model (400
    carded_session_to_native). With the prefix "custom:" in voice, the router refuses a name that is not
    one of your voices. Without the prefix, the router passes such a name to the voice library of the
    provider. A client device cannot call it.

    Args:
        id (str): The ID of the session.
        body (SessionSettingsRequest): The models and the voice to change in a running session. If
            you do not set a field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Session]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SessionSettingsRequest,
) -> ErrorResponse | Session | None:
    """Change the models of a session

     Deprecated: use updateSession. Changes the models and the voice of a running session from the next
    turn. The agent config does not change. If a new model does not route, the request fails and nothing
    changes. A session with episode cards cannot change to a speech-to-speech model (400
    carded_session_to_native). With the prefix "custom:" in voice, the router refuses a name that is not
    one of your voices. Without the prefix, the router passes such a name to the voice library of the
    provider. A client device cannot call it.

    Args:
        id (str): The ID of the session.
        body (SessionSettingsRequest): The models and the voice to change in a running session. If
            you do not set a field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Session
    """

    return sync_detailed(
        id=id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SessionSettingsRequest,
) -> Response[ErrorResponse | Session]:
    """Change the models of a session

     Deprecated: use updateSession. Changes the models and the voice of a running session from the next
    turn. The agent config does not change. If a new model does not route, the request fails and nothing
    changes. A session with episode cards cannot change to a speech-to-speech model (400
    carded_session_to_native). With the prefix "custom:" in voice, the router refuses a name that is not
    one of your voices. Without the prefix, the router passes such a name to the voice library of the
    provider. A client device cannot call it.

    Args:
        id (str): The ID of the session.
        body (SessionSettingsRequest): The models and the voice to change in a running session. If
            you do not set a field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Session]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: SessionSettingsRequest,
) -> ErrorResponse | Session | None:
    """Change the models of a session

     Deprecated: use updateSession. Changes the models and the voice of a running session from the next
    turn. The agent config does not change. If a new model does not route, the request fails and nothing
    changes. A session with episode cards cannot change to a speech-to-speech model (400
    carded_session_to_native). With the prefix "custom:" in voice, the router refuses a name that is not
    one of your voices. Without the prefix, the router passes such a name to the voice library of the
    provider. A client device cannot call it.

    Args:
        id (str): The ID of the session.
        body (SessionSettingsRequest): The models and the voice to change in a running session. If
            you do not set a field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Session
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
