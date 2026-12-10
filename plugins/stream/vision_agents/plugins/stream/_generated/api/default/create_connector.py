from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connector import Connector
from ...models.custom_connector_request import CustomConnectorRequest
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    *,
    body: CustomConnectorRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/connectors",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Connector | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = Connector.from_dict(response.json())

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
) -> Response[Connector | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CustomConnectorRequest,
) -> Response[Connector | ErrorResponse]:
    """Create a custom connector

     Stores a custom MCP server, or an HTTP API and its tools, as one of the connectors of the app. If
    the app has a connector with the ID, the router stores its next revision. If the definition is the
    same as the latest revision, nothing changes. New sessions use sensitive, read_only and
    read_only_tools of the new revision at once. The catalog uses category and description of the new
    revision at once. A connection uses the other fields when it connects again. You cannot change a
    built-in connector with this operation.

    If the latest revision has the same definition and another sync_hash, the router sets the new
    sync_hash on it. If the definition changed and sync_hash is the same as the sync_hash of the latest
    revision, the new revision has no sync hash. If check_changes is true, the latest revision has no
    sync_hash, and the definition changed, the response is a 409 unsynced_changes. The router does not
    refuse the same definition. A sync that must overwrite a change made outside a sync must not set
    check_changes.

    If you set sensitive on a connector, the router does not change the agent configs that you saved
    before. An agent config that breaks the rule of sensitive opens no session.

    If the MCP endpoint is new, in a first revision or a changed one, the router tries it first. The
    router opens an MCP session with it, with no credential. If the server does not answer as an MCP
    server, the response is a 400, and the router stores nothing. The router accepts a server that
    answers 401 or 403. If the server does not answer in time, refuses or closes the connection, or
    answers 429, 500, 502, 503 or 504, the response is a 503 unavailable. The same request can succeed
    later.

    A client device cannot call it.

    Args:
        body (CustomConnectorRequest): A custom connector: an MCP server or an HTTP API for your
            agents.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Connector | ErrorResponse]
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
    body: CustomConnectorRequest,
) -> Connector | ErrorResponse | None:
    """Create a custom connector

     Stores a custom MCP server, or an HTTP API and its tools, as one of the connectors of the app. If
    the app has a connector with the ID, the router stores its next revision. If the definition is the
    same as the latest revision, nothing changes. New sessions use sensitive, read_only and
    read_only_tools of the new revision at once. The catalog uses category and description of the new
    revision at once. A connection uses the other fields when it connects again. You cannot change a
    built-in connector with this operation.

    If the latest revision has the same definition and another sync_hash, the router sets the new
    sync_hash on it. If the definition changed and sync_hash is the same as the sync_hash of the latest
    revision, the new revision has no sync hash. If check_changes is true, the latest revision has no
    sync_hash, and the definition changed, the response is a 409 unsynced_changes. The router does not
    refuse the same definition. A sync that must overwrite a change made outside a sync must not set
    check_changes.

    If you set sensitive on a connector, the router does not change the agent configs that you saved
    before. An agent config that breaks the rule of sensitive opens no session.

    If the MCP endpoint is new, in a first revision or a changed one, the router tries it first. The
    router opens an MCP session with it, with no credential. If the server does not answer as an MCP
    server, the response is a 400, and the router stores nothing. The router accepts a server that
    answers 401 or 403. If the server does not answer in time, refuses or closes the connection, or
    answers 429, 500, 502, 503 or 504, the response is a 503 unavailable. The same request can succeed
    later.

    A client device cannot call it.

    Args:
        body (CustomConnectorRequest): A custom connector: an MCP server or an HTTP API for your
            agents.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Connector | ErrorResponse
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CustomConnectorRequest,
) -> Response[Connector | ErrorResponse]:
    """Create a custom connector

     Stores a custom MCP server, or an HTTP API and its tools, as one of the connectors of the app. If
    the app has a connector with the ID, the router stores its next revision. If the definition is the
    same as the latest revision, nothing changes. New sessions use sensitive, read_only and
    read_only_tools of the new revision at once. The catalog uses category and description of the new
    revision at once. A connection uses the other fields when it connects again. You cannot change a
    built-in connector with this operation.

    If the latest revision has the same definition and another sync_hash, the router sets the new
    sync_hash on it. If the definition changed and sync_hash is the same as the sync_hash of the latest
    revision, the new revision has no sync hash. If check_changes is true, the latest revision has no
    sync_hash, and the definition changed, the response is a 409 unsynced_changes. The router does not
    refuse the same definition. A sync that must overwrite a change made outside a sync must not set
    check_changes.

    If you set sensitive on a connector, the router does not change the agent configs that you saved
    before. An agent config that breaks the rule of sensitive opens no session.

    If the MCP endpoint is new, in a first revision or a changed one, the router tries it first. The
    router opens an MCP session with it, with no credential. If the server does not answer as an MCP
    server, the response is a 400, and the router stores nothing. The router accepts a server that
    answers 401 or 403. If the server does not answer in time, refuses or closes the connection, or
    answers 429, 500, 502, 503 or 504, the response is a 503 unavailable. The same request can succeed
    later.

    A client device cannot call it.

    Args:
        body (CustomConnectorRequest): A custom connector: an MCP server or an HTTP API for your
            agents.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Connector | ErrorResponse]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: CustomConnectorRequest,
) -> Connector | ErrorResponse | None:
    """Create a custom connector

     Stores a custom MCP server, or an HTTP API and its tools, as one of the connectors of the app. If
    the app has a connector with the ID, the router stores its next revision. If the definition is the
    same as the latest revision, nothing changes. New sessions use sensitive, read_only and
    read_only_tools of the new revision at once. The catalog uses category and description of the new
    revision at once. A connection uses the other fields when it connects again. You cannot change a
    built-in connector with this operation.

    If the latest revision has the same definition and another sync_hash, the router sets the new
    sync_hash on it. If the definition changed and sync_hash is the same as the sync_hash of the latest
    revision, the new revision has no sync hash. If check_changes is true, the latest revision has no
    sync_hash, and the definition changed, the response is a 409 unsynced_changes. The router does not
    refuse the same definition. A sync that must overwrite a change made outside a sync must not set
    check_changes.

    If you set sensitive on a connector, the router does not change the agent configs that you saved
    before. An agent config that breaks the rule of sensitive opens no session.

    If the MCP endpoint is new, in a first revision or a changed one, the router tries it first. The
    router opens an MCP session with it, with no credential. If the server does not answer as an MCP
    server, the response is a 400, and the router stores nothing. The router accepts a server that
    answers 401 or 403. If the server does not answer in time, refuses or closes the connection, or
    answers 429, 500, 502, 503 or 504, the response is a 503 unavailable. The same request can succeed
    later.

    A client device cannot call it.

    Args:
        body (CustomConnectorRequest): A custom connector: an MCP server or an HTTP API for your
            agents.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Connector | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
