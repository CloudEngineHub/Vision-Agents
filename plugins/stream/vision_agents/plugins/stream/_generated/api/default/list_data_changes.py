from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.data_change_page import DataChangePage
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    after: int | Unset = UNSET,
    limit: int | Unset = 500,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["after"] = after

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/data/changes",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> DataChangePage | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = DataChangePage.from_dict(response.json())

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
) -> Response[DataChangePage | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    after: int | Unset = UNSET,
    limit: int | Unset = 500,
) -> Response[DataChangePage | ErrorResponse]:
    """List the data changes

     Lists the changes to the data of the calling app after a cursor, oldest first. Apply them on the
    deployment that imported the export. A change has the full row as it is now, so a change that you
    apply two times gives the same result as one time. The list has a change only after all older
    transactions end, so the cursor does not skip a change.
    The router records the changes of an app after an export or a call of this operation, for 7 days by
    default. Each call extends this time. The router deletes changes that are older than this time. If
    the changes after the cursor are not stored, the response is a 410: export again.
    On a deployment with regions, the response is a 400 not_configured. If the router runs without
    authentication, the response is a 403. A client device cannot call it.

    Args:
        after (int | Unset):
        limit (int | Unset):  Default: 500.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DataChangePage | ErrorResponse]
    """

    kwargs = _get_kwargs(
        after=after,
        limit=limit,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    after: int | Unset = UNSET,
    limit: int | Unset = 500,
) -> DataChangePage | ErrorResponse | None:
    """List the data changes

     Lists the changes to the data of the calling app after a cursor, oldest first. Apply them on the
    deployment that imported the export. A change has the full row as it is now, so a change that you
    apply two times gives the same result as one time. The list has a change only after all older
    transactions end, so the cursor does not skip a change.
    The router records the changes of an app after an export or a call of this operation, for 7 days by
    default. Each call extends this time. The router deletes changes that are older than this time. If
    the changes after the cursor are not stored, the response is a 410: export again.
    On a deployment with regions, the response is a 400 not_configured. If the router runs without
    authentication, the response is a 403. A client device cannot call it.

    Args:
        after (int | Unset):
        limit (int | Unset):  Default: 500.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DataChangePage | ErrorResponse
    """

    return sync_detailed(
        client=client,
        after=after,
        limit=limit,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    after: int | Unset = UNSET,
    limit: int | Unset = 500,
) -> Response[DataChangePage | ErrorResponse]:
    """List the data changes

     Lists the changes to the data of the calling app after a cursor, oldest first. Apply them on the
    deployment that imported the export. A change has the full row as it is now, so a change that you
    apply two times gives the same result as one time. The list has a change only after all older
    transactions end, so the cursor does not skip a change.
    The router records the changes of an app after an export or a call of this operation, for 7 days by
    default. Each call extends this time. The router deletes changes that are older than this time. If
    the changes after the cursor are not stored, the response is a 410: export again.
    On a deployment with regions, the response is a 400 not_configured. If the router runs without
    authentication, the response is a 403. A client device cannot call it.

    Args:
        after (int | Unset):
        limit (int | Unset):  Default: 500.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DataChangePage | ErrorResponse]
    """

    kwargs = _get_kwargs(
        after=after,
        limit=limit,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    after: int | Unset = UNSET,
    limit: int | Unset = 500,
) -> DataChangePage | ErrorResponse | None:
    """List the data changes

     Lists the changes to the data of the calling app after a cursor, oldest first. Apply them on the
    deployment that imported the export. A change has the full row as it is now, so a change that you
    apply two times gives the same result as one time. The list has a change only after all older
    transactions end, so the cursor does not skip a change.
    The router records the changes of an app after an export or a call of this operation, for 7 days by
    default. Each call extends this time. The router deletes changes that are older than this time. If
    the changes after the cursor are not stored, the response is a 410: export again.
    On a deployment with regions, the response is a 400 not_configured. If the router runs without
    authentication, the response is a 403. A client device cannot call it.

    Args:
        after (int | Unset):
        limit (int | Unset):  Default: 500.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DataChangePage | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            after=after,
            limit=limit,
        )
    ).parsed
