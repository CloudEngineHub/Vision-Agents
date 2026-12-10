from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.limit_grant import LimitGrant
from ...models.limit_grant_input import LimitGrantInput
from ...types import Response


def _get_kwargs(
    *,
    body: LimitGrantInput,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/spend/limits/grants",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | LimitGrant | None:
    if response.status_code == 201:
        response_201 = LimitGrant.from_dict(response.json())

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
) -> Response[ErrorResponse | LimitGrant]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: LimitGrantInput,
) -> Response[ErrorResponse | LimitGrant]:
    """Grant a subject a one-time amount past its limits

     When one of the subject's own limits is spent, in any interval, the router admits its work on the
    grant. The router uses the grant until it has no amount left, expires, or somebody revokes it. Work
    that fits under each limit does not use the grant. The grant lifts only the subject's own limits. A
    limit of a parent, the credit and the spend hard limit of the operator still refuse work.

    If the subject has no limit, the router answers 409 no_limit. expires_at must be in the future and
    at most 366 days away (400 invalid_expiry). An organization has at most 20 live grants (409
    too_many_grants). A grant that has no amount left does not count. The router that made the grant
    uses it immediately. The other routers use it within 5 s.

    Server-side only: one server-side credential of any app grants for any subject of its organization.

    Args:
        body (LimitGrantInput): A one-time grant to one subject, which names the subject's own
            ids, never a default's.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | LimitGrant]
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
    body: LimitGrantInput,
) -> ErrorResponse | LimitGrant | None:
    """Grant a subject a one-time amount past its limits

     When one of the subject's own limits is spent, in any interval, the router admits its work on the
    grant. The router uses the grant until it has no amount left, expires, or somebody revokes it. Work
    that fits under each limit does not use the grant. The grant lifts only the subject's own limits. A
    limit of a parent, the credit and the spend hard limit of the operator still refuse work.

    If the subject has no limit, the router answers 409 no_limit. expires_at must be in the future and
    at most 366 days away (400 invalid_expiry). An organization has at most 20 live grants (409
    too_many_grants). A grant that has no amount left does not count. The router that made the grant
    uses it immediately. The other routers use it within 5 s.

    Server-side only: one server-side credential of any app grants for any subject of its organization.

    Args:
        body (LimitGrantInput): A one-time grant to one subject, which names the subject's own
            ids, never a default's.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | LimitGrant
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: LimitGrantInput,
) -> Response[ErrorResponse | LimitGrant]:
    """Grant a subject a one-time amount past its limits

     When one of the subject's own limits is spent, in any interval, the router admits its work on the
    grant. The router uses the grant until it has no amount left, expires, or somebody revokes it. Work
    that fits under each limit does not use the grant. The grant lifts only the subject's own limits. A
    limit of a parent, the credit and the spend hard limit of the operator still refuse work.

    If the subject has no limit, the router answers 409 no_limit. expires_at must be in the future and
    at most 366 days away (400 invalid_expiry). An organization has at most 20 live grants (409
    too_many_grants). A grant that has no amount left does not count. The router that made the grant
    uses it immediately. The other routers use it within 5 s.

    Server-side only: one server-side credential of any app grants for any subject of its organization.

    Args:
        body (LimitGrantInput): A one-time grant to one subject, which names the subject's own
            ids, never a default's.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | LimitGrant]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: LimitGrantInput,
) -> ErrorResponse | LimitGrant | None:
    """Grant a subject a one-time amount past its limits

     When one of the subject's own limits is spent, in any interval, the router admits its work on the
    grant. The router uses the grant until it has no amount left, expires, or somebody revokes it. Work
    that fits under each limit does not use the grant. The grant lifts only the subject's own limits. A
    limit of a parent, the credit and the spend hard limit of the operator still refuse work.

    If the subject has no limit, the router answers 409 no_limit. expires_at must be in the future and
    at most 366 days away (400 invalid_expiry). An organization has at most 20 live grants (409
    too_many_grants). A grant that has no amount left does not count. The router that made the grant
    uses it immediately. The other routers use it within 5 s.

    Server-side only: one server-side credential of any app grants for any subject of its organization.

    Args:
        body (LimitGrantInput): A one-time grant to one subject, which names the subject's own
            ids, never a default's.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | LimitGrant
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
