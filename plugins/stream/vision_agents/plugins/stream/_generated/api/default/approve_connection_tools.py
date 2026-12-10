from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.approved_connection_tools import ApprovedConnectionTools
from ...models.connection_tools_approval import ConnectionToolsApproval
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: ConnectionToolsApproval,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/connections/{id}/tools/approve".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ApprovedConnectionTools | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = ApprovedConnectionTools.from_dict(response.json())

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
) -> Response[ApprovedConnectionTools | ErrorResponse]:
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
    body: ConnectionToolsApproval,
) -> Response[ApprovedConnectionTools | ErrorResponse]:
    """Approve the tools of a connection again

     Pins tools of the connection at their current schema, for the current grant of the connection. A
    session pins a tool when it first offers the tool to the model. If the provider later lists the tool
    with a different schema, sessions do not use the tool, and a validate gives needs_reapproval. This
    operation gives the tools back to sessions. An OAuth connection can also connect again, which starts
    a new grant.

    Each tool must be in the list of GET .../tools, with the schema_digest of that list. If a tool is
    not in the list, the response is a 400. If a schema_digest is different, the response is a 409. If a
    pin or the grant changes during the approval, the response is a 409. If the router refuses the
    approval, it approves no tools. The next session uses the approved tools. last_validation does not
    change until the next validate. The router records one tool_reapproved audit row with the tools and
    their digests. To change a schema_digest that an agent config grants, update the agent config.

    To approve the server instructions of a custom connector, use the name (instructions) and the
    instructions.digest from GET .../tools. If the caller cannot read the connection, the response is a
    404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionToolsApproval): The tools of a connection to approve at their current
            schema.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ApprovedConnectionTools | ErrorResponse]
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
    body: ConnectionToolsApproval,
) -> ApprovedConnectionTools | ErrorResponse | None:
    """Approve the tools of a connection again

     Pins tools of the connection at their current schema, for the current grant of the connection. A
    session pins a tool when it first offers the tool to the model. If the provider later lists the tool
    with a different schema, sessions do not use the tool, and a validate gives needs_reapproval. This
    operation gives the tools back to sessions. An OAuth connection can also connect again, which starts
    a new grant.

    Each tool must be in the list of GET .../tools, with the schema_digest of that list. If a tool is
    not in the list, the response is a 400. If a schema_digest is different, the response is a 409. If a
    pin or the grant changes during the approval, the response is a 409. If the router refuses the
    approval, it approves no tools. The next session uses the approved tools. last_validation does not
    change until the next validate. The router records one tool_reapproved audit row with the tools and
    their digests. To change a schema_digest that an agent config grants, update the agent config.

    To approve the server instructions of a custom connector, use the name (instructions) and the
    instructions.digest from GET .../tools. If the caller cannot read the connection, the response is a
    404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionToolsApproval): The tools of a connection to approve at their current
            schema.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ApprovedConnectionTools | ErrorResponse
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
    body: ConnectionToolsApproval,
) -> Response[ApprovedConnectionTools | ErrorResponse]:
    """Approve the tools of a connection again

     Pins tools of the connection at their current schema, for the current grant of the connection. A
    session pins a tool when it first offers the tool to the model. If the provider later lists the tool
    with a different schema, sessions do not use the tool, and a validate gives needs_reapproval. This
    operation gives the tools back to sessions. An OAuth connection can also connect again, which starts
    a new grant.

    Each tool must be in the list of GET .../tools, with the schema_digest of that list. If a tool is
    not in the list, the response is a 400. If a schema_digest is different, the response is a 409. If a
    pin or the grant changes during the approval, the response is a 409. If the router refuses the
    approval, it approves no tools. The next session uses the approved tools. last_validation does not
    change until the next validate. The router records one tool_reapproved audit row with the tools and
    their digests. To change a schema_digest that an agent config grants, update the agent config.

    To approve the server instructions of a custom connector, use the name (instructions) and the
    instructions.digest from GET .../tools. If the caller cannot read the connection, the response is a
    404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionToolsApproval): The tools of a connection to approve at their current
            schema.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ApprovedConnectionTools | ErrorResponse]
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
    body: ConnectionToolsApproval,
) -> ApprovedConnectionTools | ErrorResponse | None:
    """Approve the tools of a connection again

     Pins tools of the connection at their current schema, for the current grant of the connection. A
    session pins a tool when it first offers the tool to the model. If the provider later lists the tool
    with a different schema, sessions do not use the tool, and a validate gives needs_reapproval. This
    operation gives the tools back to sessions. An OAuth connection can also connect again, which starts
    a new grant.

    Each tool must be in the list of GET .../tools, with the schema_digest of that list. If a tool is
    not in the list, the response is a 400. If a schema_digest is different, the response is a 409. If a
    pin or the grant changes during the approval, the response is a 409. If the router refuses the
    approval, it approves no tools. The next session uses the approved tools. last_validation does not
    change until the next validate. The router records one tool_reapproved audit row with the tools and
    their digests. To change a schema_digest that an agent config grants, update the agent config.

    To approve the server instructions of a custom connector, use the name (instructions) and the
    instructions.digest from GET .../tools. If the caller cannot read the connection, the response is a
    404. A client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (ConnectionToolsApproval): The tools of a connection to approve at their current
            schema.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ApprovedConnectionTools | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
