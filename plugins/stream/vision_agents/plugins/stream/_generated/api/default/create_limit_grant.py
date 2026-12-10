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
    """Create a grant

     Creates a one-time grant for a subject. When a limit of the subject is spent in any interval, the
    router admits the work of the subject on the grant. It does this until the grant is used up, expires
    or is revoked. Work that fits under all limits does not use the grant. The grant applies only to the
    limits of its subject. The balance, the spend hard limit and the limits of a parent subject still
    apply. If the subject has no limit, the response is a 409 no_limit. If expires_at is in the past or
    more than 366 days from now, the response is a 400 invalid_expiry. If the organization already has
    20 live grants, the response is a 409 too_many_grants. A used-up grant is not live. The router that
    created the grant uses it immediately. The other routers use it after approximately 5 seconds. A
    server-side caller of any app of the organization can manage the grants of all subjects of the
    organization. A client device cannot call it.

    Args:
        body (LimitGrantInput): A one-time grant to create for one subject. Set all IDs of the
            subject.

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
    """Create a grant

     Creates a one-time grant for a subject. When a limit of the subject is spent in any interval, the
    router admits the work of the subject on the grant. It does this until the grant is used up, expires
    or is revoked. Work that fits under all limits does not use the grant. The grant applies only to the
    limits of its subject. The balance, the spend hard limit and the limits of a parent subject still
    apply. If the subject has no limit, the response is a 409 no_limit. If expires_at is in the past or
    more than 366 days from now, the response is a 400 invalid_expiry. If the organization already has
    20 live grants, the response is a 409 too_many_grants. A used-up grant is not live. The router that
    created the grant uses it immediately. The other routers use it after approximately 5 seconds. A
    server-side caller of any app of the organization can manage the grants of all subjects of the
    organization. A client device cannot call it.

    Args:
        body (LimitGrantInput): A one-time grant to create for one subject. Set all IDs of the
            subject.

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
    """Create a grant

     Creates a one-time grant for a subject. When a limit of the subject is spent in any interval, the
    router admits the work of the subject on the grant. It does this until the grant is used up, expires
    or is revoked. Work that fits under all limits does not use the grant. The grant applies only to the
    limits of its subject. The balance, the spend hard limit and the limits of a parent subject still
    apply. If the subject has no limit, the response is a 409 no_limit. If expires_at is in the past or
    more than 366 days from now, the response is a 400 invalid_expiry. If the organization already has
    20 live grants, the response is a 409 too_many_grants. A used-up grant is not live. The router that
    created the grant uses it immediately. The other routers use it after approximately 5 seconds. A
    server-side caller of any app of the organization can manage the grants of all subjects of the
    organization. A client device cannot call it.

    Args:
        body (LimitGrantInput): A one-time grant to create for one subject. Set all IDs of the
            subject.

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
    """Create a grant

     Creates a one-time grant for a subject. When a limit of the subject is spent in any interval, the
    router admits the work of the subject on the grant. It does this until the grant is used up, expires
    or is revoked. Work that fits under all limits does not use the grant. The grant applies only to the
    limits of its subject. The balance, the spend hard limit and the limits of a parent subject still
    apply. If the subject has no limit, the response is a 409 no_limit. If expires_at is in the past or
    more than 366 days from now, the response is a 400 invalid_expiry. If the organization already has
    20 live grants, the response is a 409 too_many_grants. A used-up grant is not live. The router that
    created the grant uses it immediately. The other routers use it after approximately 5 seconds. A
    server-side caller of any app of the organization can manage the grants of all subjects of the
    organization. A client device cannot call it.

    Args:
        body (LimitGrantInput): A one-time grant to create for one subject. Set all IDs of the
            subject.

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
