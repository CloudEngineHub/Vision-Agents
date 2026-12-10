from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.offered_tools import OfferedTools
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/sessions/{id}/tools".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | OfferedTools | None:
    if response.status_code == 200:
        response_200 = OfferedTools.from_dict(response.json())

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
) -> Response[ErrorResponse | OfferedTools]:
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
) -> Response[ErrorResponse | OfferedTools]:
    """List the tools of a session

     Lists the tools that the model gets on each request, with their descriptions, schemas and sources.
    The list has the tools of a worker only if a tool group of the agent config has them. Also, the
    worker must have been connected when the session opened. ungrouped_worker_tools has the names of the
    worker tools that no tool group has. For a session that does not run, the list is the tools from
    when it last opened. If the router recorded no tools for the session, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the session.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | OfferedTools]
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
) -> ErrorResponse | OfferedTools | None:
    """List the tools of a session

     Lists the tools that the model gets on each request, with their descriptions, schemas and sources.
    The list has the tools of a worker only if a tool group of the agent config has them. Also, the
    worker must have been connected when the session opened. ungrouped_worker_tools has the names of the
    worker tools that no tool group has. For a session that does not run, the list is the tools from
    when it last opened. If the router recorded no tools for the session, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the session.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | OfferedTools
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | OfferedTools]:
    """List the tools of a session

     Lists the tools that the model gets on each request, with their descriptions, schemas and sources.
    The list has the tools of a worker only if a tool group of the agent config has them. Also, the
    worker must have been connected when the session opened. ungrouped_worker_tools has the names of the
    worker tools that no tool group has. For a session that does not run, the list is the tools from
    when it last opened. If the router recorded no tools for the session, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the session.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | OfferedTools]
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
) -> ErrorResponse | OfferedTools | None:
    """List the tools of a session

     Lists the tools that the model gets on each request, with their descriptions, schemas and sources.
    The list has the tools of a worker only if a tool group of the agent config has them. Also, the
    worker must have been connected when the session opened. ungrouped_worker_tools has the names of the
    worker tools that no tool group has. For a session that does not run, the list is the tools from
    when it last opened. If the router recorded no tools for the session, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the session.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | OfferedTools
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
