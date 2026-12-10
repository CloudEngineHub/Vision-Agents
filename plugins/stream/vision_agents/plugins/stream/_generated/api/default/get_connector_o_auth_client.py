from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.stored_connector_o_auth_client import StoredConnectorOAuthClient
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/connectors/{id}/oauth-client".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | StoredConnectorOAuthClient | None:
    if response.status_code == 200:
        response_200 = StoredConnectorOAuthClient.from_dict(response.json())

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
) -> Response[ErrorResponse | StoredConnectorOAuthClient]:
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
) -> Response[ErrorResponse | StoredConnectorOAuthClient]:
    """Get the OAuth client of a connector

     Returns the OAuth client and the provider app that the router stores for your app and the connector.
    It can be your own client, a client that the router created for your app, or a client of this
    deployment. The response has a flag for each of the client secret and the signing secret:
    has_client_secret and has_signing_secret. The flag is true if the router stores the secret. The
    response does not contain the secrets. If the router stores no client, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connector, for example github or custom_crm.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | StoredConnectorOAuthClient]
    """

    kwargs = _get_kwargs(
        id=id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | StoredConnectorOAuthClient | None:
    """Get the OAuth client of a connector

     Returns the OAuth client and the provider app that the router stores for your app and the connector.
    It can be your own client, a client that the router created for your app, or a client of this
    deployment. The response has a flag for each of the client secret and the signing secret:
    has_client_secret and has_signing_secret. The flag is true if the router stores the secret. The
    response does not contain the secrets. If the router stores no client, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connector, for example github or custom_crm.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | StoredConnectorOAuthClient
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | StoredConnectorOAuthClient]:
    """Get the OAuth client of a connector

     Returns the OAuth client and the provider app that the router stores for your app and the connector.
    It can be your own client, a client that the router created for your app, or a client of this
    deployment. The response has a flag for each of the client secret and the signing secret:
    has_client_secret and has_signing_secret. The flag is true if the router stores the secret. The
    response does not contain the secrets. If the router stores no client, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connector, for example github or custom_crm.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | StoredConnectorOAuthClient]
    """

    kwargs = _get_kwargs(
        id=id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | StoredConnectorOAuthClient | None:
    """Get the OAuth client of a connector

     Returns the OAuth client and the provider app that the router stores for your app and the connector.
    It can be your own client, a client that the router created for your app, or a client of this
    deployment. The response has a flag for each of the client secret and the signing secret:
    has_client_secret and has_signing_secret. The flag is true if the router stores the secret. The
    response does not contain the secrets. If the router stores no client, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connector, for example github or custom_crm.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | StoredConnectorOAuthClient
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
