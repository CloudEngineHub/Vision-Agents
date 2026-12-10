from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_opt_out_request import CreateOptOutRequest
from ...models.error_response import ErrorResponse
from ...models.opt_out import OptOut
from ...types import Response


def _get_kwargs(
    *,
    body: CreateOptOutRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/phone/opt-outs",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | OptOut | None:
    if response.status_code == 201:
        response_201 = OptOut.from_dict(response.json())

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
) -> Response[ErrorResponse | OptOut]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateOptOutRequest,
) -> Response[ErrorResponse | OptOut]:
    """Record an opt-out

     Records an opt-out. The router then sends no message and makes no call to the recipient on the
    channel. With the channel all, this applies to all channels. When a recipient sends STOP, the router
    records the opt-out. A client device cannot call it.

    Args:
        body (CreateOptOutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | OptOut]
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
    body: CreateOptOutRequest,
) -> ErrorResponse | OptOut | None:
    """Record an opt-out

     Records an opt-out. The router then sends no message and makes no call to the recipient on the
    channel. With the channel all, this applies to all channels. When a recipient sends STOP, the router
    records the opt-out. A client device cannot call it.

    Args:
        body (CreateOptOutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | OptOut
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateOptOutRequest,
) -> Response[ErrorResponse | OptOut]:
    """Record an opt-out

     Records an opt-out. The router then sends no message and makes no call to the recipient on the
    channel. With the channel all, this applies to all channels. When a recipient sends STOP, the router
    records the opt-out. A client device cannot call it.

    Args:
        body (CreateOptOutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | OptOut]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: CreateOptOutRequest,
) -> ErrorResponse | OptOut | None:
    """Record an opt-out

     Records an opt-out. The router then sends no message and makes no call to the recipient on the
    channel. With the channel all, this applies to all channels. When a recipient sends STOP, the router
    records the opt-out. A client device cannot call it.

    Args:
        body (CreateOptOutRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | OptOut
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
