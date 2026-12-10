from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connection import Connection
from ...models.connection_request import ConnectionRequest
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    *,
    body: ConnectionRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/connections",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Connection | ErrorResponse | None:
    if response.status_code == 201:
        response_201 = Connection.from_dict(response.json())

        return response_201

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
) -> Response[Connection | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ConnectionRequest,
) -> Response[Connection | ErrorResponse]:
    """Create a connection

     Creates a pending connection to an account at a connector, with the latest revision of the
    connector. A connection of a user is for the user in the user_id claim of the token. To connect the
    account, start a consent (createAuthorization) or save the credentials (putConnectionCredentials).
    If the deployment has no connectors, the response is a 400. A client device cannot call it.

    Args:
        body (ConnectionRequest): A connection to create.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Connection | ErrorResponse]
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
    body: ConnectionRequest,
) -> Connection | ErrorResponse | None:
    """Create a connection

     Creates a pending connection to an account at a connector, with the latest revision of the
    connector. A connection of a user is for the user in the user_id claim of the token. To connect the
    account, start a consent (createAuthorization) or save the credentials (putConnectionCredentials).
    If the deployment has no connectors, the response is a 400. A client device cannot call it.

    Args:
        body (ConnectionRequest): A connection to create.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Connection | ErrorResponse
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ConnectionRequest,
) -> Response[Connection | ErrorResponse]:
    """Create a connection

     Creates a pending connection to an account at a connector, with the latest revision of the
    connector. A connection of a user is for the user in the user_id claim of the token. To connect the
    account, start a consent (createAuthorization) or save the credentials (putConnectionCredentials).
    If the deployment has no connectors, the response is a 400. A client device cannot call it.

    Args:
        body (ConnectionRequest): A connection to create.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Connection | ErrorResponse]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: ConnectionRequest,
) -> Connection | ErrorResponse | None:
    """Create a connection

     Creates a pending connection to an account at a connector, with the latest revision of the
    connector. A connection of a user is for the user in the user_id claim of the token. To connect the
    account, start a consent (createAuthorization) or save the credentials (putConnectionCredentials).
    If the deployment has no connectors, the response is a 400. A client device cannot call it.

    Args:
        body (ConnectionRequest): A connection to create.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Connection | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
