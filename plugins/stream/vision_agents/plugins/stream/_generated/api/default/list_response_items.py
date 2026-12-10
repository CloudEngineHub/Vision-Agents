from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_response_item_page import AgentResponseItemPage
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    response_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["response_id"] = response_id

    params["limit"] = limit

    params["cursor"] = cursor

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/sessions/{id}/responses/items".format(
            id=quote(str(id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> AgentResponseItemPage | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = AgentResponseItemPage.from_dict(response.json())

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
) -> Response[AgentResponseItemPage | ErrorResponse]:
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
    response_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[AgentResponseItemPage | ErrorResponse]:
    """List the response items of a session

     Lists the items of all responses of the session, in order, for example the questions, thoughts, tool
    calls, tool results and answers. Set response_id to get the items of one response. The list has no
    deltas: to see a turn while it runs, use the events socket. For an incognito session, the list is
    empty. If a tool output retention removed the output of a tool item, the item has no text. Its
    payload has redacted: true and no arguments. If the tool of that item failed, the payload has error:
    redacted. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str | Unset): The ID of a response. If you set it, the list has only the
            items of this response.
        limit (int | Unset): The maximum number of items on the page. Defaults to 200.
        cursor (str | Unset): The next_cursor value of the previous page. Set the same filters as
            for the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentResponseItemPage | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        response_id=response_id,
        limit=limit,
        cursor=cursor,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    response_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> AgentResponseItemPage | ErrorResponse | None:
    """List the response items of a session

     Lists the items of all responses of the session, in order, for example the questions, thoughts, tool
    calls, tool results and answers. Set response_id to get the items of one response. The list has no
    deltas: to see a turn while it runs, use the events socket. For an incognito session, the list is
    empty. If a tool output retention removed the output of a tool item, the item has no text. Its
    payload has redacted: true and no arguments. If the tool of that item failed, the payload has error:
    redacted. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str | Unset): The ID of a response. If you set it, the list has only the
            items of this response.
        limit (int | Unset): The maximum number of items on the page. Defaults to 200.
        cursor (str | Unset): The next_cursor value of the previous page. Set the same filters as
            for the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentResponseItemPage | ErrorResponse
    """

    return sync_detailed(
        id=id,
        client=client,
        response_id=response_id,
        limit=limit,
        cursor=cursor,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    response_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[AgentResponseItemPage | ErrorResponse]:
    """List the response items of a session

     Lists the items of all responses of the session, in order, for example the questions, thoughts, tool
    calls, tool results and answers. Set response_id to get the items of one response. The list has no
    deltas: to see a turn while it runs, use the events socket. For an incognito session, the list is
    empty. If a tool output retention removed the output of a tool item, the item has no text. Its
    payload has redacted: true and no arguments. If the tool of that item failed, the payload has error:
    redacted. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str | Unset): The ID of a response. If you set it, the list has only the
            items of this response.
        limit (int | Unset): The maximum number of items on the page. Defaults to 200.
        cursor (str | Unset): The next_cursor value of the previous page. Set the same filters as
            for the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentResponseItemPage | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        response_id=response_id,
        limit=limit,
        cursor=cursor,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    response_id: str | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> AgentResponseItemPage | ErrorResponse | None:
    """List the response items of a session

     Lists the items of all responses of the session, in order, for example the questions, thoughts, tool
    calls, tool results and answers. Set response_id to get the items of one response. The list has no
    deltas: to see a turn while it runs, use the events socket. For an incognito session, the list is
    empty. If a tool output retention removed the output of a tool item, the item has no text. Its
    payload has redacted: true and no arguments. If the tool of that item failed, the payload has error:
    redacted. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str | Unset): The ID of a response. If you set it, the list has only the
            items of this response.
        limit (int | Unset): The maximum number of items on the page. Defaults to 200.
        cursor (str | Unset): The next_cursor value of the previous page. Set the same filters as
            for the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentResponseItemPage | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            response_id=response_id,
            limit=limit,
            cursor=cursor,
        )
    ).parsed
