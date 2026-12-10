from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    force: bool | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["force"] = force

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/agents/connectors/{id}".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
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
) -> Response[Any | ErrorResponse]:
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
    force: bool | Unset = UNSET,
) -> Response[Any | ErrorResponse]:
    """Delete a custom connector

     Deletes a custom connector of the app, with all its revisions and the OAuth client of the app for
    it. You cannot delete a built-in connector: the response is a 404. If a connection exists for the
    connector, or an agent config binds it, the response is a 409 that lists them, unless force is true.

    With force, the router deletes the connections of the connector as a forced delete of a connection
    does, and drops their credentials at once. The bindings do not change. Before the delete, bound_by
    in a get of the connector lists them. With revoke_on_delete, a forced delete first revokes the grant
    of each connection at the provider. Each forced delete first reads the grants to revoke. If that
    read fails, nothing changes and the response is a 500, also when no revision sets revoke_on_delete.
    If the router cannot read all grants in time, nothing changes and the response is a 503. Then send
    the request again. If the router cannot read the tokens of a connection, the response is a 500. Then
    delete that connection first, and then the connector. That delete revokes nothing, so the grant at
    the provider does not end. If an agent config binds the connection, delete the connection with
    force=true.

    You can create a connector with the same ID again, from revision 1. A client device cannot call it.

    Args:
        id (str): The ID of the custom connector, for example custom_crm.
        force (bool | Unset): If true, the router deletes the connector even if connections or
            agent config bindings use it. The router also deletes its connections. The bindings do not
            change. They refer to a connector that does not exist.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        force=force,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    force: bool | Unset = UNSET,
) -> Any | ErrorResponse | None:
    """Delete a custom connector

     Deletes a custom connector of the app, with all its revisions and the OAuth client of the app for
    it. You cannot delete a built-in connector: the response is a 404. If a connection exists for the
    connector, or an agent config binds it, the response is a 409 that lists them, unless force is true.

    With force, the router deletes the connections of the connector as a forced delete of a connection
    does, and drops their credentials at once. The bindings do not change. Before the delete, bound_by
    in a get of the connector lists them. With revoke_on_delete, a forced delete first revokes the grant
    of each connection at the provider. Each forced delete first reads the grants to revoke. If that
    read fails, nothing changes and the response is a 500, also when no revision sets revoke_on_delete.
    If the router cannot read all grants in time, nothing changes and the response is a 503. Then send
    the request again. If the router cannot read the tokens of a connection, the response is a 500. Then
    delete that connection first, and then the connector. That delete revokes nothing, so the grant at
    the provider does not end. If an agent config binds the connection, delete the connection with
    force=true.

    You can create a connector with the same ID again, from revision 1. A client device cannot call it.

    Args:
        id (str): The ID of the custom connector, for example custom_crm.
        force (bool | Unset): If true, the router deletes the connector even if connections or
            agent config bindings use it. The router also deletes its connections. The bindings do not
            change. They refer to a connector that does not exist.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        id=id,
        client=client,
        force=force,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    force: bool | Unset = UNSET,
) -> Response[Any | ErrorResponse]:
    """Delete a custom connector

     Deletes a custom connector of the app, with all its revisions and the OAuth client of the app for
    it. You cannot delete a built-in connector: the response is a 404. If a connection exists for the
    connector, or an agent config binds it, the response is a 409 that lists them, unless force is true.

    With force, the router deletes the connections of the connector as a forced delete of a connection
    does, and drops their credentials at once. The bindings do not change. Before the delete, bound_by
    in a get of the connector lists them. With revoke_on_delete, a forced delete first revokes the grant
    of each connection at the provider. Each forced delete first reads the grants to revoke. If that
    read fails, nothing changes and the response is a 500, also when no revision sets revoke_on_delete.
    If the router cannot read all grants in time, nothing changes and the response is a 503. Then send
    the request again. If the router cannot read the tokens of a connection, the response is a 500. Then
    delete that connection first, and then the connector. That delete revokes nothing, so the grant at
    the provider does not end. If an agent config binds the connection, delete the connection with
    force=true.

    You can create a connector with the same ID again, from revision 1. A client device cannot call it.

    Args:
        id (str): The ID of the custom connector, for example custom_crm.
        force (bool | Unset): If true, the router deletes the connector even if connections or
            agent config bindings use it. The router also deletes its connections. The bindings do not
            change. They refer to a connector that does not exist.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        force=force,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    force: bool | Unset = UNSET,
) -> Any | ErrorResponse | None:
    """Delete a custom connector

     Deletes a custom connector of the app, with all its revisions and the OAuth client of the app for
    it. You cannot delete a built-in connector: the response is a 404. If a connection exists for the
    connector, or an agent config binds it, the response is a 409 that lists them, unless force is true.

    With force, the router deletes the connections of the connector as a forced delete of a connection
    does, and drops their credentials at once. The bindings do not change. Before the delete, bound_by
    in a get of the connector lists them. With revoke_on_delete, a forced delete first revokes the grant
    of each connection at the provider. Each forced delete first reads the grants to revoke. If that
    read fails, nothing changes and the response is a 500, also when no revision sets revoke_on_delete.
    If the router cannot read all grants in time, nothing changes and the response is a 503. Then send
    the request again. If the router cannot read the tokens of a connection, the response is a 500. Then
    delete that connection first, and then the connector. That delete revokes nothing, so the grant at
    the provider does not end. If an agent config binds the connection, delete the connection with
    force=true.

    You can create a connector with the same ID again, from revision 1. A client device cannot call it.

    Args:
        id (str): The ID of the custom connector, for example custom_crm.
        force (bool | Unset): If true, the router deletes the connector even if connections or
            agent config bindings use it. The router also deletes its connections. The bindings do not
            change. They refer to a connector that does not exist.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            force=force,
        )
    ).parsed
