from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.claim_guest_request import ClaimGuestRequest
from ...models.claim_guest_result import ClaimGuestResult
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    *,
    body: ClaimGuestRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/guests/claim",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ClaimGuestResult | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = ClaimGuestResult.from_dict(response.json())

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
) -> Response[ClaimGuestResult | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ClaimGuestRequest,
) -> Response[ClaimGuestResult | ErrorResponse]:
    """Claim a guest

     Moves the conversations of a guest to the account of the user, after the person signs up. In one
    transaction, the router changes the owner of the sessions to the user and marks the guest as
    claimed. Only the backend of the customer can call it, because only the backend knows that a guest
    is a given account. If a page could call it, the page could claim the conversations of any guest
    with a guessed guest ID. If another account already claimed the guest, the response is a 409. If you
    send the same claim again, the router finishes the steps that the first claim did not finish and
    moves nothing twice. With more than one shard, each shard moves its sessions after the claim, and
    sessions_moved counts only the sessions of this shard. A client device cannot call it.

    Args:
        body (ClaimGuestRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ClaimGuestResult | ErrorResponse]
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
    body: ClaimGuestRequest,
) -> ClaimGuestResult | ErrorResponse | None:
    """Claim a guest

     Moves the conversations of a guest to the account of the user, after the person signs up. In one
    transaction, the router changes the owner of the sessions to the user and marks the guest as
    claimed. Only the backend of the customer can call it, because only the backend knows that a guest
    is a given account. If a page could call it, the page could claim the conversations of any guest
    with a guessed guest ID. If another account already claimed the guest, the response is a 409. If you
    send the same claim again, the router finishes the steps that the first claim did not finish and
    moves nothing twice. With more than one shard, each shard moves its sessions after the claim, and
    sessions_moved counts only the sessions of this shard. A client device cannot call it.

    Args:
        body (ClaimGuestRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ClaimGuestResult | ErrorResponse
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ClaimGuestRequest,
) -> Response[ClaimGuestResult | ErrorResponse]:
    """Claim a guest

     Moves the conversations of a guest to the account of the user, after the person signs up. In one
    transaction, the router changes the owner of the sessions to the user and marks the guest as
    claimed. Only the backend of the customer can call it, because only the backend knows that a guest
    is a given account. If a page could call it, the page could claim the conversations of any guest
    with a guessed guest ID. If another account already claimed the guest, the response is a 409. If you
    send the same claim again, the router finishes the steps that the first claim did not finish and
    moves nothing twice. With more than one shard, each shard moves its sessions after the claim, and
    sessions_moved counts only the sessions of this shard. A client device cannot call it.

    Args:
        body (ClaimGuestRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ClaimGuestResult | ErrorResponse]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: ClaimGuestRequest,
) -> ClaimGuestResult | ErrorResponse | None:
    """Claim a guest

     Moves the conversations of a guest to the account of the user, after the person signs up. In one
    transaction, the router changes the owner of the sessions to the user and marks the guest as
    claimed. Only the backend of the customer can call it, because only the backend knows that a guest
    is a given account. If a page could call it, the page could claim the conversations of any guest
    with a guessed guest ID. If another account already claimed the guest, the response is a 409. If you
    send the same claim again, the router finishes the steps that the first claim did not finish and
    moves nothing twice. With more than one shard, each shard moves its sessions after the claim, and
    sessions_moved counts only the sessions of this shard. A client device cannot call it.

    Args:
        body (ClaimGuestRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ClaimGuestResult | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
