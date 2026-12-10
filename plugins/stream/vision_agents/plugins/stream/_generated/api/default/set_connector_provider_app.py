from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connector_provider_app import ConnectorProviderApp
from ...models.connector_provider_app_request import ConnectorProviderAppRequest
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: ConnectorProviderAppRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/agents/connectors/{id}/provider-app".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ConnectorProviderApp | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = ConnectorProviderApp.from_dict(response.json())

        return response_200

    if response.status_code == 201:
        response_201 = ConnectorProviderApp.from_dict(response.json())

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

    if response.status_code == 404:
        response_404 = ErrorResponse.from_dict(response.json())

        return response_404

    if response.status_code == 409:
        response_409 = ErrorResponse.from_dict(response.json())

        return response_409

    if response.status_code == 429:
        response_429 = ErrorResponse.from_dict(response.json())

        return response_429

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
) -> Response[ConnectorProviderApp | ErrorResponse]:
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
    body: ConnectorProviderAppRequest,
) -> Response[ConnectorProviderApp | ErrorResponse]:
    """Create or update a provider app

     Creates your Slack app for the connector, or updates the manifest of the app if it exists. The app
    gets the scopes and the events of the connector, the name, and the callback URL of this deployment.
    For a connector with a channel, the app also gets the events URL of this deployment. Each later
    consent of a connection to the connector uses the OAuth client of the app. You must set
    config_refresh_token in the first request, and in the first request after a delete. If the connector
    cannot use an app that the router creates, the response is a 400. If you have an OAuth client of
    another registration for the connector, the response is a 409. A client device cannot call it.

    Args:
        id (str): The ID of the connector, for example slack_bot.
        body (ConnectorProviderAppRequest): The app that the router creates and manages in your
            workspace.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ConnectorProviderApp | ErrorResponse]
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
    body: ConnectorProviderAppRequest,
) -> ConnectorProviderApp | ErrorResponse | None:
    """Create or update a provider app

     Creates your Slack app for the connector, or updates the manifest of the app if it exists. The app
    gets the scopes and the events of the connector, the name, and the callback URL of this deployment.
    For a connector with a channel, the app also gets the events URL of this deployment. Each later
    consent of a connection to the connector uses the OAuth client of the app. You must set
    config_refresh_token in the first request, and in the first request after a delete. If the connector
    cannot use an app that the router creates, the response is a 400. If you have an OAuth client of
    another registration for the connector, the response is a 409. A client device cannot call it.

    Args:
        id (str): The ID of the connector, for example slack_bot.
        body (ConnectorProviderAppRequest): The app that the router creates and manages in your
            workspace.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ConnectorProviderApp | ErrorResponse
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
    body: ConnectorProviderAppRequest,
) -> Response[ConnectorProviderApp | ErrorResponse]:
    """Create or update a provider app

     Creates your Slack app for the connector, or updates the manifest of the app if it exists. The app
    gets the scopes and the events of the connector, the name, and the callback URL of this deployment.
    For a connector with a channel, the app also gets the events URL of this deployment. Each later
    consent of a connection to the connector uses the OAuth client of the app. You must set
    config_refresh_token in the first request, and in the first request after a delete. If the connector
    cannot use an app that the router creates, the response is a 400. If you have an OAuth client of
    another registration for the connector, the response is a 409. A client device cannot call it.

    Args:
        id (str): The ID of the connector, for example slack_bot.
        body (ConnectorProviderAppRequest): The app that the router creates and manages in your
            workspace.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ConnectorProviderApp | ErrorResponse]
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
    body: ConnectorProviderAppRequest,
) -> ConnectorProviderApp | ErrorResponse | None:
    """Create or update a provider app

     Creates your Slack app for the connector, or updates the manifest of the app if it exists. The app
    gets the scopes and the events of the connector, the name, and the callback URL of this deployment.
    For a connector with a channel, the app also gets the events URL of this deployment. Each later
    consent of a connection to the connector uses the OAuth client of the app. You must set
    config_refresh_token in the first request, and in the first request after a delete. If the connector
    cannot use an app that the router creates, the response is a 400. If you have an OAuth client of
    another registration for the connector, the response is a 409. A client device cannot call it.

    Args:
        id (str): The ID of the connector, for example slack_bot.
        body (ConnectorProviderAppRequest): The app that the router creates and manages in your
            workspace.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ConnectorProviderApp | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
