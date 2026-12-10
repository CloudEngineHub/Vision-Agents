from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.team import Team
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    app_id: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["app_id"] = app_id

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/teams",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[Team] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = Team.from_dict(response_200_item_data)

            response_200.append(response_200_item)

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
) -> Response[ErrorResponse | list[Team]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    app_id: str | Unset = UNSET,
) -> Response[ErrorResponse | list[Team]]:
    """List the teams of the organization

     Lists the teams of the organization by name: each team that has a spend limit or work in this month.
    For each team, the list gives the apps with its work in this month, its spend in each current window
    and its spend limits. A team has no members: the token of a user contains the team. A client device
    cannot call it.

    Args:
        app_id (str | Unset): The ID of an app. If you set it, the list has only the teams with
            work or limits in this app, with their spend and limits in this app.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[Team]]
    """

    kwargs = _get_kwargs(
        app_id=app_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    app_id: str | Unset = UNSET,
) -> ErrorResponse | list[Team] | None:
    """List the teams of the organization

     Lists the teams of the organization by name: each team that has a spend limit or work in this month.
    For each team, the list gives the apps with its work in this month, its spend in each current window
    and its spend limits. A team has no members: the token of a user contains the team. A client device
    cannot call it.

    Args:
        app_id (str | Unset): The ID of an app. If you set it, the list has only the teams with
            work or limits in this app, with their spend and limits in this app.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[Team]
    """

    return sync_detailed(
        client=client,
        app_id=app_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    app_id: str | Unset = UNSET,
) -> Response[ErrorResponse | list[Team]]:
    """List the teams of the organization

     Lists the teams of the organization by name: each team that has a spend limit or work in this month.
    For each team, the list gives the apps with its work in this month, its spend in each current window
    and its spend limits. A team has no members: the token of a user contains the team. A client device
    cannot call it.

    Args:
        app_id (str | Unset): The ID of an app. If you set it, the list has only the teams with
            work or limits in this app, with their spend and limits in this app.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[Team]]
    """

    kwargs = _get_kwargs(
        app_id=app_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    app_id: str | Unset = UNSET,
) -> ErrorResponse | list[Team] | None:
    """List the teams of the organization

     Lists the teams of the organization by name: each team that has a spend limit or work in this month.
    For each team, the list gives the apps with its work in this month, its spend in each current window
    and its spend limits. A team has no members: the token of a user contains the team. A client device
    cannot call it.

    Args:
        app_id (str | Unset): The ID of an app. If you set it, the list has only the teams with
            work or limits in this app, with their spend and limits in this app.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[Team]
    """

    return (
        await asyncio_detailed(
            client=client,
            app_id=app_id,
        )
    ).parsed
