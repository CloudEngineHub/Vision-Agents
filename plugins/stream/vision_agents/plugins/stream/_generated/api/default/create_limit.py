from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.limit import Limit
from ...models.limit_input import LimitInput
from ...types import Response


def _get_kwargs(
    *,
    body: LimitInput,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/spend/limits",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | Limit | None:
    if response.status_code == 201:
        response_201 = Limit.from_dict(response.json())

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
) -> Response[ErrorResponse | Limit]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: LimitInput,
) -> Response[ErrorResponse | Limit]:
    """Create a spend limit

     Creates a spend limit on one subject, at one level, for one interval. A subject can have one limit
    for each level and interval. If the limit exists, the response is a 409 limit_exists with the ID of
    that limit. If limit_micros is higher than the limit in the same interval of a subject that contains
    this subject, the response is a 400 limit_above_parent with that limit. The organization contains
    its apps and categories. An app contains its keys, users and categories. A category of the
    organization contains the same category in each app. A parent limit can be lower than a child limit,
    and the effective_limit_micros of the child shows it. If category starts with team:, the response is
    a 400 use_team. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        body (LimitInput): A spend limit to create. The request must not have unknown fields.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Limit]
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
    body: LimitInput,
) -> ErrorResponse | Limit | None:
    """Create a spend limit

     Creates a spend limit on one subject, at one level, for one interval. A subject can have one limit
    for each level and interval. If the limit exists, the response is a 409 limit_exists with the ID of
    that limit. If limit_micros is higher than the limit in the same interval of a subject that contains
    this subject, the response is a 400 limit_above_parent with that limit. The organization contains
    its apps and categories. An app contains its keys, users and categories. A category of the
    organization contains the same category in each app. A parent limit can be lower than a child limit,
    and the effective_limit_micros of the child shows it. If category starts with team:, the response is
    a 400 use_team. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        body (LimitInput): A spend limit to create. The request must not have unknown fields.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Limit
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: LimitInput,
) -> Response[ErrorResponse | Limit]:
    """Create a spend limit

     Creates a spend limit on one subject, at one level, for one interval. A subject can have one limit
    for each level and interval. If the limit exists, the response is a 409 limit_exists with the ID of
    that limit. If limit_micros is higher than the limit in the same interval of a subject that contains
    this subject, the response is a 400 limit_above_parent with that limit. The organization contains
    its apps and categories. An app contains its keys, users and categories. A category of the
    organization contains the same category in each app. A parent limit can be lower than a child limit,
    and the effective_limit_micros of the child shows it. If category starts with team:, the response is
    a 400 use_team. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        body (LimitInput): A spend limit to create. The request must not have unknown fields.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Limit]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: LimitInput,
) -> ErrorResponse | Limit | None:
    """Create a spend limit

     Creates a spend limit on one subject, at one level, for one interval. A subject can have one limit
    for each level and interval. If the limit exists, the response is a 409 limit_exists with the ID of
    that limit. If limit_micros is higher than the limit in the same interval of a subject that contains
    this subject, the response is a 400 limit_above_parent with that limit. The organization contains
    its apps and categories. An app contains its keys, users and categories. A category of the
    organization contains the same category in each app. A parent limit can be lower than a child limit,
    and the effective_limit_micros of the child shows it. If category starts with team:, the response is
    a 400 use_team. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        body (LimitInput): A spend limit to create. The request must not have unknown fields.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Limit
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
