from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.user_policy import UserPolicy
from ...models.user_policy_input import UserPolicyInput
from ...types import Response


def _get_kwargs(
    user_id: str,
    *,
    body: UserPolicyInput,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/policies/users/{user_id}".format(
            user_id=quote(str(user_id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | UserPolicy | None:
    if response.status_code == 200:
        response_200 = UserPolicy.from_dict(response.json())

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
) -> Response[ErrorResponse | UserPolicy]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UserPolicyInput,
) -> Response[ErrorResponse | UserPolicy]:
    """Replace the quota of a user

     Replaces an end user's own quota. It overrides the app quota, the organization quota and the default
    of the router, for each value separately. For this quota, the router counts the requests of the app
    backend for the user and the requests of the devices of the user. If you do not set quota, set it to
    null, or set neither value in it, the router removes the user's own quota. A user policy can have
    only a quota. The change applies at once on this router and within some seconds on the other
    routers. A client device cannot call it.

    Args:
        user_id (str): The ID of the end user, from the tokens of the app.
        body (UserPolicyInput): An end user's own policy. It has only a quota.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | UserPolicy]
    """

    kwargs = _get_kwargs(
        user_id=user_id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UserPolicyInput,
) -> ErrorResponse | UserPolicy | None:
    """Replace the quota of a user

     Replaces an end user's own quota. It overrides the app quota, the organization quota and the default
    of the router, for each value separately. For this quota, the router counts the requests of the app
    backend for the user and the requests of the devices of the user. If you do not set quota, set it to
    null, or set neither value in it, the router removes the user's own quota. A user policy can have
    only a quota. The change applies at once on this router and within some seconds on the other
    routers. A client device cannot call it.

    Args:
        user_id (str): The ID of the end user, from the tokens of the app.
        body (UserPolicyInput): An end user's own policy. It has only a quota.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | UserPolicy
    """

    return sync_detailed(
        user_id=user_id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UserPolicyInput,
) -> Response[ErrorResponse | UserPolicy]:
    """Replace the quota of a user

     Replaces an end user's own quota. It overrides the app quota, the organization quota and the default
    of the router, for each value separately. For this quota, the router counts the requests of the app
    backend for the user and the requests of the devices of the user. If you do not set quota, set it to
    null, or set neither value in it, the router removes the user's own quota. A user policy can have
    only a quota. The change applies at once on this router and within some seconds on the other
    routers. A client device cannot call it.

    Args:
        user_id (str): The ID of the end user, from the tokens of the app.
        body (UserPolicyInput): An end user's own policy. It has only a quota.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | UserPolicy]
    """

    kwargs = _get_kwargs(
        user_id=user_id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UserPolicyInput,
) -> ErrorResponse | UserPolicy | None:
    """Replace the quota of a user

     Replaces an end user's own quota. It overrides the app quota, the organization quota and the default
    of the router, for each value separately. For this quota, the router counts the requests of the app
    backend for the user and the requests of the devices of the user. If you do not set quota, set it to
    null, or set neither value in it, the router removes the user's own quota. A user policy can have
    only a quota. The change applies at once on this router and within some seconds on the other
    routers. A client device cannot call it.

    Args:
        user_id (str): The ID of the end user, from the tokens of the app.
        body (UserPolicyInput): An end user's own policy. It has only a quota.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | UserPolicy
    """

    return (
        await asyncio_detailed(
            user_id=user_id,
            client=client,
            body=body,
        )
    ).parsed
