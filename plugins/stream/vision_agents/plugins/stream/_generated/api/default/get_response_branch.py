from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.branch_message_page import BranchMessagePage
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    response_id: str,
    *,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["limit"] = limit

    params["cursor"] = cursor

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/sessions/{id}/responses/{response_id}/branch".format(
            id=quote(str(id), safe=""),
            response_id=quote(str(response_id), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> BranchMessagePage | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = BranchMessagePage.from_dict(response.json())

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

    if response.status_code == 410:
        response_410 = ErrorResponse.from_dict(response.json())

        return response_410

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
) -> Response[BranchMessagePage | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    response_id: str,
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[BranchMessagePage | ErrorResponse]:
    """Get the messages of a hidden branch

     Gets the messages of a hidden branch, oldest first, in the format of Stream Chat messages. A
    regenerate or an edit hides the later part of the conversation in Stream Chat. The router stores
    this part as a branch. This operation does not change the conversation. If the response is on the
    conversation, active is true and the list is empty. If the messages of the branch were deleted, the
    response is a 410 branch_unavailable. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str): The ID of a response of the branch, from listResponseSiblings.
        limit (int | Unset): The maximum number of messages on the page. Defaults to 100.
        cursor (str | Unset): The next_cursor value of the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[BranchMessagePage | ErrorResponse]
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
    response_id: str,
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> BranchMessagePage | ErrorResponse | None:
    """Get the messages of a hidden branch

     Gets the messages of a hidden branch, oldest first, in the format of Stream Chat messages. A
    regenerate or an edit hides the later part of the conversation in Stream Chat. The router stores
    this part as a branch. This operation does not change the conversation. If the response is on the
    conversation, active is true and the list is empty. If the messages of the branch were deleted, the
    response is a 410 branch_unavailable. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str): The ID of a response of the branch, from listResponseSiblings.
        limit (int | Unset): The maximum number of messages on the page. Defaults to 100.
        cursor (str | Unset): The next_cursor value of the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        BranchMessagePage | ErrorResponse
    """

    return sync_detailed(
        id=id,
        response_id=response_id,
        client=client,
        limit=limit,
        cursor=cursor,
    ).parsed


async def asyncio_detailed(
    id: str,
    response_id: str,
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[BranchMessagePage | ErrorResponse]:
    """Get the messages of a hidden branch

     Gets the messages of a hidden branch, oldest first, in the format of Stream Chat messages. A
    regenerate or an edit hides the later part of the conversation in Stream Chat. The router stores
    this part as a branch. This operation does not change the conversation. If the response is on the
    conversation, active is true and the list is empty. If the messages of the branch were deleted, the
    response is a 410 branch_unavailable. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str): The ID of a response of the branch, from listResponseSiblings.
        limit (int | Unset): The maximum number of messages on the page. Defaults to 100.
        cursor (str | Unset): The next_cursor value of the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[BranchMessagePage | ErrorResponse]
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
    response_id: str,
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> BranchMessagePage | ErrorResponse | None:
    """Get the messages of a hidden branch

     Gets the messages of a hidden branch, oldest first, in the format of Stream Chat messages. A
    regenerate or an edit hides the later part of the conversation in Stream Chat. The router stores
    this part as a branch. This operation does not change the conversation. If the response is on the
    conversation, active is true and the list is empty. If the messages of the branch were deleted, the
    response is a 410 branch_unavailable. A client device can call it.

    Args:
        id (str): The ID of the session.
        response_id (str): The ID of a response of the branch, from listResponseSiblings.
        limit (int | Unset): The maximum number of messages on the page. Defaults to 100.
        cursor (str | Unset): The next_cursor value of the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        BranchMessagePage | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            response_id=response_id,
            client=client,
            limit=limit,
            cursor=cursor,
        )
    ).parsed
