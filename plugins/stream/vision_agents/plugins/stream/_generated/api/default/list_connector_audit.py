from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connector_audit_page import ConnectorAuditPage
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    connection_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["connection_id"] = connection_id

    params["limit"] = limit

    params["cursor"] = cursor

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/connector-audit",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ConnectorAuditPage | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = ConnectorAuditPage.from_dict(response.json())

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
) -> Response[ConnectorAuditPage | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    connection_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[ConnectorAuditPage | ErrorResponse]:
    """List the connector audit

     Lists the connector audit events of the app, newest first: grants, token exports, direct calls to
    providers and tool approvals. The router does not delete the events of a deleted connection from the
    audit. A client device cannot call it.

    Args:
        connection_id (str | Unset): The ID of a connection. If you set it, the response has only
            the events of this connection, even if it is deleted.
        limit (int | Unset): The maximum number of events on a page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. Use the same connection_id as
            in the previous request. By default, the response is the first page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ConnectorAuditPage | ErrorResponse]
    """

    kwargs = _get_kwargs(
        connection_id=connection_id,
        limit=limit,
        cursor=cursor,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    connection_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> ConnectorAuditPage | ErrorResponse | None:
    """List the connector audit

     Lists the connector audit events of the app, newest first: grants, token exports, direct calls to
    providers and tool approvals. The router does not delete the events of a deleted connection from the
    audit. A client device cannot call it.

    Args:
        connection_id (str | Unset): The ID of a connection. If you set it, the response has only
            the events of this connection, even if it is deleted.
        limit (int | Unset): The maximum number of events on a page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. Use the same connection_id as
            in the previous request. By default, the response is the first page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ConnectorAuditPage | ErrorResponse
    """

    return sync_detailed(
        client=client,
        connection_id=connection_id,
        limit=limit,
        cursor=cursor,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    connection_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[ConnectorAuditPage | ErrorResponse]:
    """List the connector audit

     Lists the connector audit events of the app, newest first: grants, token exports, direct calls to
    providers and tool approvals. The router does not delete the events of a deleted connection from the
    audit. A client device cannot call it.

    Args:
        connection_id (str | Unset): The ID of a connection. If you set it, the response has only
            the events of this connection, even if it is deleted.
        limit (int | Unset): The maximum number of events on a page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. Use the same connection_id as
            in the previous request. By default, the response is the first page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ConnectorAuditPage | ErrorResponse]
    """

    kwargs = _get_kwargs(
        connection_id=connection_id,
        limit=limit,
        cursor=cursor,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    connection_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> ConnectorAuditPage | ErrorResponse | None:
    """List the connector audit

     Lists the connector audit events of the app, newest first: grants, token exports, direct calls to
    providers and tool approvals. The router does not delete the events of a deleted connection from the
    audit. A client device cannot call it.

    Args:
        connection_id (str | Unset): The ID of a connection. If you set it, the response has only
            the events of this connection, even if it is deleted.
        limit (int | Unset): The maximum number of events on a page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. Use the same connection_id as
            in the previous request. By default, the response is the first page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ConnectorAuditPage | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            connection_id=connection_id,
            limit=limit,
            cursor=cursor,
        )
    ).parsed
