from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    user_id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/agents/users/{user_id}/connections".format(
            user_id=quote(str(user_id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 204:
        response_204 = cast(Any, None)
        return response_204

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
) -> Response[Any | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Delete all connections of a user

     Deletes all connections of a user permanently, for example for an erasure request. The delete
    includes connections that were deleted before, their credentials, their pending consents and their
    tool call records. If the connector sets revoke_on_delete, the router also asks the provider to
    revoke the grant. For each connection with a grant, the router adds a grant_revoked event to the
    audit. The audit events of these connections lose their request, session and attempt IDs. The
    operation does not delete sessions. The tool calls and audit events of the connections of the app
    still contain the IDs of the sessions of the user. If the user has no connections, the response is a
    204. A client device cannot call it.

    Args:
        user_id (str): The ID of the user, as in owner.user_id of the connections.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        user_id=user_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Delete all connections of a user

     Deletes all connections of a user permanently, for example for an erasure request. The delete
    includes connections that were deleted before, their credentials, their pending consents and their
    tool call records. If the connector sets revoke_on_delete, the router also asks the provider to
    revoke the grant. For each connection with a grant, the router adds a grant_revoked event to the
    audit. The audit events of these connections lose their request, session and attempt IDs. The
    operation does not delete sessions. The tool calls and audit events of the connections of the app
    still contain the IDs of the sessions of the user. If the user has no connections, the response is a
    204. A client device cannot call it.

    Args:
        user_id (str): The ID of the user, as in owner.user_id of the connections.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        user_id=user_id,
        client=client,
    ).parsed


async def asyncio_detailed(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Delete all connections of a user

     Deletes all connections of a user permanently, for example for an erasure request. The delete
    includes connections that were deleted before, their credentials, their pending consents and their
    tool call records. If the connector sets revoke_on_delete, the router also asks the provider to
    revoke the grant. For each connection with a grant, the router adds a grant_revoked event to the
    audit. The audit events of these connections lose their request, session and attempt IDs. The
    operation does not delete sessions. The tool calls and audit events of the connections of the app
    still contain the IDs of the sessions of the user. If the user has no connections, the response is a
    204. A client device cannot call it.

    Args:
        user_id (str): The ID of the user, as in owner.user_id of the connections.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        user_id=user_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Delete all connections of a user

     Deletes all connections of a user permanently, for example for an erasure request. The delete
    includes connections that were deleted before, their credentials, their pending consents and their
    tool call records. If the connector sets revoke_on_delete, the router also asks the provider to
    revoke the grant. For each connection with a grant, the router adds a grant_revoked event to the
    audit. The audit events of these connections lose their request, session and attempt IDs. The
    operation does not delete sessions. The tool calls and audit events of the connections of the app
    still contain the IDs of the sessions of the user. If the user has no connections, the response is a
    204. A client device cannot call it.

    Args:
        user_id (str): The ID of the user, as in owner.user_id of the connections.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            user_id=user_id,
            client=client,
        )
    ).parsed
