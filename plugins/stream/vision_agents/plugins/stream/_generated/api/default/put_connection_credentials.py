from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connection import Connection
from ...models.connection_credentials import ConnectionCredentials
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: ConnectionCredentials,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/agents/connections/{id}/credentials".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Connection | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = Connection.from_dict(response.json())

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

    if response.status_code == 409:
        response_409 = ErrorResponse.from_dict(response.json())

        return response_409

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
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: ConnectionCredentials,
) -> Response[Connection | ErrorResponse]:
    """Set the credentials of a connection

     Stores the credentials for the auth_scheme of the connection and connects it. expected_revision must
    be the current revision of the connection. Otherwise, the response is a 409. For
    oauth2_client_credentials, the router gets a token with the client at once. For oauth2_code, the
    values are a grant that the provider issued. refresh_token is optional. expires_at is a time in RFC
    3339 format. scope has the granted scopes, with the scope separator of the connector. The endpoints
    and the client of the grant come from the connector. For a bearer, api_key or none connection, the
    save also moves the connection to the latest revision of the connector, if that revision accepts the
    auth_scheme and the inputs of the connection. If the revision of such a connection is broken and the
    latest revision does not accept the connection, the response is a 400. If the caller cannot read the
    connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionCredentials): The credentials for a connection.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Connection | ErrorResponse]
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
    body: ConnectionCredentials,
) -> Connection | ErrorResponse | None:
    """Set the credentials of a connection

     Stores the credentials for the auth_scheme of the connection and connects it. expected_revision must
    be the current revision of the connection. Otherwise, the response is a 409. For
    oauth2_client_credentials, the router gets a token with the client at once. For oauth2_code, the
    values are a grant that the provider issued. refresh_token is optional. expires_at is a time in RFC
    3339 format. scope has the granted scopes, with the scope separator of the connector. The endpoints
    and the client of the grant come from the connector. For a bearer, api_key or none connection, the
    save also moves the connection to the latest revision of the connector, if that revision accepts the
    auth_scheme and the inputs of the connection. If the revision of such a connection is broken and the
    latest revision does not accept the connection, the response is a 400. If the caller cannot read the
    connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionCredentials): The credentials for a connection.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Connection | ErrorResponse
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
    body: ConnectionCredentials,
) -> Response[Connection | ErrorResponse]:
    """Set the credentials of a connection

     Stores the credentials for the auth_scheme of the connection and connects it. expected_revision must
    be the current revision of the connection. Otherwise, the response is a 409. For
    oauth2_client_credentials, the router gets a token with the client at once. For oauth2_code, the
    values are a grant that the provider issued. refresh_token is optional. expires_at is a time in RFC
    3339 format. scope has the granted scopes, with the scope separator of the connector. The endpoints
    and the client of the grant come from the connector. For a bearer, api_key or none connection, the
    save also moves the connection to the latest revision of the connector, if that revision accepts the
    auth_scheme and the inputs of the connection. If the revision of such a connection is broken and the
    latest revision does not accept the connection, the response is a 400. If the caller cannot read the
    connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionCredentials): The credentials for a connection.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Connection | ErrorResponse]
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
    body: ConnectionCredentials,
) -> Connection | ErrorResponse | None:
    """Set the credentials of a connection

     Stores the credentials for the auth_scheme of the connection and connects it. expected_revision must
    be the current revision of the connection. Otherwise, the response is a 409. For
    oauth2_client_credentials, the router gets a token with the client at once. For oauth2_code, the
    values are a grant that the provider issued. refresh_token is optional. expires_at is a time in RFC
    3339 format. scope has the granted scopes, with the scope separator of the connector. The endpoints
    and the client of the grant come from the connector. For a bearer, api_key or none connection, the
    save also moves the connection to the latest revision of the connector, if that revision accepts the
    auth_scheme and the inputs of the connection. If the revision of such a connection is broken and the
    latest revision does not accept the connection, the response is a 400. If the caller cannot read the
    connection, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionCredentials): The credentials for a connection.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Connection | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
