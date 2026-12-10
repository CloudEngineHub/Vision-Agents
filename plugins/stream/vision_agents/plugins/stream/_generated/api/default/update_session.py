from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.session import Session
from ...models.update_session_request import UpdateSessionRequest
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: UpdateSessionRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/agents/sessions/{id}".format(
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
    body: UpdateSessionRequest,
) -> Response[ErrorResponse | Session]:
    """Update a session

     Changes the title, description, custom data, pinned state, models or voice of the session. The agent
    config does not change. For a session that ended, and for a client device, only title, description,
    custom and pinned can change. If a client device sets models or voice, the response is a 403. New
    models apply from the next turn. If a new model does not route, the request fails and nothing
    changes. If the session has episode cards and you set a speech-to-speech model, the response is a
    400 carded_session_to_native. If you set title or description, the router does not make a title for
    the conversation. With the prefix "custom:" in voice, the router refuses a name that is not one of
    your voices. Without the prefix, the router passes such a name to the voice library of the provider.
    A client device can call it.

    Args:
        id (str): The ID of the session.
        body (UpdateSessionRequest): The fields to change in a session. If you do not set a field,
            its stored value does not change.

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
    body: UpdateSessionRequest,
) -> ErrorResponse | Session | None:
    """Update a session

     Changes the title, description, custom data, pinned state, models or voice of the session. The agent
    config does not change. For a session that ended, and for a client device, only title, description,
    custom and pinned can change. If a client device sets models or voice, the response is a 403. New
    models apply from the next turn. If a new model does not route, the request fails and nothing
    changes. If the session has episode cards and you set a speech-to-speech model, the response is a
    400 carded_session_to_native. If you set title or description, the router does not make a title for
    the conversation. With the prefix "custom:" in voice, the router refuses a name that is not one of
    your voices. Without the prefix, the router passes such a name to the voice library of the provider.
    A client device can call it.

    Args:
        id (str): The ID of the session.
        body (UpdateSessionRequest): The fields to change in a session. If you do not set a field,
            its stored value does not change.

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
    body: UpdateSessionRequest,
) -> Response[ErrorResponse | Session]:
    """Update a session

     Changes the title, description, custom data, pinned state, models or voice of the session. The agent
    config does not change. For a session that ended, and for a client device, only title, description,
    custom and pinned can change. If a client device sets models or voice, the response is a 403. New
    models apply from the next turn. If a new model does not route, the request fails and nothing
    changes. If the session has episode cards and you set a speech-to-speech model, the response is a
    400 carded_session_to_native. If you set title or description, the router does not make a title for
    the conversation. With the prefix "custom:" in voice, the router refuses a name that is not one of
    your voices. Without the prefix, the router passes such a name to the voice library of the provider.
    A client device can call it.

    Args:
        id (str): The ID of the session.
        body (UpdateSessionRequest): The fields to change in a session. If you do not set a field,
            its stored value does not change.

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
    body: UpdateSessionRequest,
) -> ErrorResponse | Session | None:
    """Update a session

     Changes the title, description, custom data, pinned state, models or voice of the session. The agent
    config does not change. For a session that ended, and for a client device, only title, description,
    custom and pinned can change. If a client device sets models or voice, the response is a 403. New
    models apply from the next turn. If a new model does not route, the request fails and nothing
    changes. If the session has episode cards and you set a speech-to-speech model, the response is a
    400 carded_session_to_native. If you set title or description, the router does not make a title for
    the conversation. With the prefix "custom:" in voice, the router refuses a name that is not one of
    your voices. Without the prefix, the router passes such a name to the voice library of the provider.
    A client device can call it.

    Args:
        id (str): The ID of the session.
        body (UpdateSessionRequest): The fields to change in a session. If you do not set a field,
            its stored value does not change.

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
