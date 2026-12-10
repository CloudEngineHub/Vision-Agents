from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connection_validation import ConnectionValidation
from ...models.connection_validation_request import ConnectionValidationRequest
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: ConnectionValidationRequest | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/connections/{id}/validate".format(
            id=quote(str(id), safe=""),
        ),
    }

    if not isinstance(body, Unset):
        _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ConnectionValidation | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = ConnectionValidation.from_dict(response.json())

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
) -> Response[ConnectionValidation | ErrorResponse]:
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
    body: ConnectionValidationRequest | Unset = UNSET,
) -> Response[ConnectionValidation | ErrorResponse]:
    """Validate a connection

     Gets the credential of the connection and asks the provider for the tools of the connection. The
    router renews the credential if necessary. GET .../tools then shows the tools. If the connection is
    not connected, the router does not ask the provider. The router compares the granted scopes with the
    scopes that the tools need: all tools, or the tools in the body. If scopes are missing, the status
    is needs_scopes. The router also compares the pinned tools with the list. If a tool has a different
    schema, the status is needs_reapproval, and sessions do not use the tool. If both occur, the status
    is needs_scopes. A pinned tool that the provider does not list now is not in changed_tools. If the
    instructions of the MCP server changed, sessions do not add them to the prompt of the agent. A
    validate does not pin tools again: use POST .../tools/approve. After the approval, or after an OAuth
    connection connects again, sessions use the changed tools and instructions. If the caller cannot
    read the connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionValidationRequest | Unset): The tools for which a validate checks the
            granted scopes.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ConnectionValidation | ErrorResponse]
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
    body: ConnectionValidationRequest | Unset = UNSET,
) -> ConnectionValidation | ErrorResponse | None:
    """Validate a connection

     Gets the credential of the connection and asks the provider for the tools of the connection. The
    router renews the credential if necessary. GET .../tools then shows the tools. If the connection is
    not connected, the router does not ask the provider. The router compares the granted scopes with the
    scopes that the tools need: all tools, or the tools in the body. If scopes are missing, the status
    is needs_scopes. The router also compares the pinned tools with the list. If a tool has a different
    schema, the status is needs_reapproval, and sessions do not use the tool. If both occur, the status
    is needs_scopes. A pinned tool that the provider does not list now is not in changed_tools. If the
    instructions of the MCP server changed, sessions do not add them to the prompt of the agent. A
    validate does not pin tools again: use POST .../tools/approve. After the approval, or after an OAuth
    connection connects again, sessions use the changed tools and instructions. If the caller cannot
    read the connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionValidationRequest | Unset): The tools for which a validate checks the
            granted scopes.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ConnectionValidation | ErrorResponse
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
    body: ConnectionValidationRequest | Unset = UNSET,
) -> Response[ConnectionValidation | ErrorResponse]:
    """Validate a connection

     Gets the credential of the connection and asks the provider for the tools of the connection. The
    router renews the credential if necessary. GET .../tools then shows the tools. If the connection is
    not connected, the router does not ask the provider. The router compares the granted scopes with the
    scopes that the tools need: all tools, or the tools in the body. If scopes are missing, the status
    is needs_scopes. The router also compares the pinned tools with the list. If a tool has a different
    schema, the status is needs_reapproval, and sessions do not use the tool. If both occur, the status
    is needs_scopes. A pinned tool that the provider does not list now is not in changed_tools. If the
    instructions of the MCP server changed, sessions do not add them to the prompt of the agent. A
    validate does not pin tools again: use POST .../tools/approve. After the approval, or after an OAuth
    connection connects again, sessions use the changed tools and instructions. If the caller cannot
    read the connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionValidationRequest | Unset): The tools for which a validate checks the
            granted scopes.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ConnectionValidation | ErrorResponse]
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
    body: ConnectionValidationRequest | Unset = UNSET,
) -> ConnectionValidation | ErrorResponse | None:
    """Validate a connection

     Gets the credential of the connection and asks the provider for the tools of the connection. The
    router renews the credential if necessary. GET .../tools then shows the tools. If the connection is
    not connected, the router does not ask the provider. The router compares the granted scopes with the
    scopes that the tools need: all tools, or the tools in the body. If scopes are missing, the status
    is needs_scopes. The router also compares the pinned tools with the list. If a tool has a different
    schema, the status is needs_reapproval, and sessions do not use the tool. If both occur, the status
    is needs_scopes. A pinned tool that the provider does not list now is not in changed_tools. If the
    instructions of the MCP server changed, sessions do not add them to the prompt of the agent. A
    validate does not pin tools again: use POST .../tools/approve. After the approval, or after an OAuth
    connection connects again, sessions use the changed tools and instructions. If the caller cannot
    read the connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionValidationRequest | Unset): The tools for which a validate checks the
            granted scopes.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ConnectionValidation | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
