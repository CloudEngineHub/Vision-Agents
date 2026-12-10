from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.limit_interval import LimitInterval
from ...models.limit_level import LimitLevel
from ...models.limit_page import LimitPage
from ...models.limit_subject import LimitSubject
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    subject: LimitSubject | Unset = UNSET,
    level: LimitLevel | Unset = UNSET,
    app_id: str | Unset = UNSET,
    api_key_id: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    interval: LimitInterval | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_subject: str | Unset = UNSET
    if not isinstance(subject, Unset):
        json_subject = subject.value

    params["subject"] = json_subject

    json_level: str | Unset = UNSET
    if not isinstance(level, Unset):
        json_level = level.value

    params["level"] = json_level

    params["app_id"] = app_id

    params["api_key_id"] = api_key_id

    params["user_id"] = user_id

    params["team"] = team

    params["category"] = category

    json_interval: str | Unset = UNSET
    if not isinstance(interval, Unset):
        json_interval = interval.value

    params["interval"] = json_interval

    params["limit"] = limit

    params["cursor"] = cursor

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/spend/limits",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | LimitPage | None:
    if response.status_code == 200:
        response_200 = LimitPage.from_dict(response.json())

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
) -> Response[ErrorResponse | LimitPage]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject | Unset = UNSET,
    level: LimitLevel | Unset = UNSET,
    app_id: str | Unset = UNSET,
    api_key_id: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    interval: LimitInterval | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[ErrorResponse | LimitPage]:
    """List the spend limits

     Lists the spend limits of the organization of the caller by ID, each with its effective limit. A
    server-side credential of any app of the organization can read and change all limits of the
    organization. A client device cannot call it.

    Args:
        subject (LimitSubject | Unset): The subject of a limit: the spend that the limit counts.
            With organization, it is the spend of the organization. With app, it is the spend of one
            app. With api_key, it is the spend of a key. With user, it is the spend of an end user of
            an app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        level (LimitLevel | Unset): The level of the IDs of a limit. With organization, a limit on
            api_key or user is a default for each key or user of the organization. With app, a limit
            on api_key or user is a default for each key or user of the app. For a default, the router
            counts the spend of each key or user separately. With api_key, the limit is for one key.
            With user, the limit is for one user. The most specific level applies. The subjects
            organization, category and team have only the level organization. The subjects app,
            app_category and app_team have only the level app.
        app_id (str | Unset):
        api_key_id (str | Unset): Only the limits on this key. The name is api_key_id because
            api_key in the query is the credential of the caller.
        user_id (str | Unset):
        team (str | Unset):
        category (str | Unset):
        interval (LimitInterval | Unset): The window of a limit, in UTC. With daily, it is the
            day. With weekly, it is the week from Monday. With biweekly, it is 14 days, counted from
            Monday 2024-01-01. With monthly, it is the calendar month.
        limit (int | Unset): The maximum number of limits on a page. Defaults to 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | LimitPage]
    """

    kwargs = _get_kwargs(
        subject=subject,
        level=level,
        app_id=app_id,
        api_key_id=api_key_id,
        user_id=user_id,
        team=team,
        category=category,
        interval=interval,
        limit=limit,
        cursor=cursor,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject | Unset = UNSET,
    level: LimitLevel | Unset = UNSET,
    app_id: str | Unset = UNSET,
    api_key_id: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    interval: LimitInterval | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> ErrorResponse | LimitPage | None:
    """List the spend limits

     Lists the spend limits of the organization of the caller by ID, each with its effective limit. A
    server-side credential of any app of the organization can read and change all limits of the
    organization. A client device cannot call it.

    Args:
        subject (LimitSubject | Unset): The subject of a limit: the spend that the limit counts.
            With organization, it is the spend of the organization. With app, it is the spend of one
            app. With api_key, it is the spend of a key. With user, it is the spend of an end user of
            an app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        level (LimitLevel | Unset): The level of the IDs of a limit. With organization, a limit on
            api_key or user is a default for each key or user of the organization. With app, a limit
            on api_key or user is a default for each key or user of the app. For a default, the router
            counts the spend of each key or user separately. With api_key, the limit is for one key.
            With user, the limit is for one user. The most specific level applies. The subjects
            organization, category and team have only the level organization. The subjects app,
            app_category and app_team have only the level app.
        app_id (str | Unset):
        api_key_id (str | Unset): Only the limits on this key. The name is api_key_id because
            api_key in the query is the credential of the caller.
        user_id (str | Unset):
        team (str | Unset):
        category (str | Unset):
        interval (LimitInterval | Unset): The window of a limit, in UTC. With daily, it is the
            day. With weekly, it is the week from Monday. With biweekly, it is 14 days, counted from
            Monday 2024-01-01. With monthly, it is the calendar month.
        limit (int | Unset): The maximum number of limits on a page. Defaults to 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | LimitPage
    """

    return sync_detailed(
        client=client,
        subject=subject,
        level=level,
        app_id=app_id,
        api_key_id=api_key_id,
        user_id=user_id,
        team=team,
        category=category,
        interval=interval,
        limit=limit,
        cursor=cursor,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject | Unset = UNSET,
    level: LimitLevel | Unset = UNSET,
    app_id: str | Unset = UNSET,
    api_key_id: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    interval: LimitInterval | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> Response[ErrorResponse | LimitPage]:
    """List the spend limits

     Lists the spend limits of the organization of the caller by ID, each with its effective limit. A
    server-side credential of any app of the organization can read and change all limits of the
    organization. A client device cannot call it.

    Args:
        subject (LimitSubject | Unset): The subject of a limit: the spend that the limit counts.
            With organization, it is the spend of the organization. With app, it is the spend of one
            app. With api_key, it is the spend of a key. With user, it is the spend of an end user of
            an app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        level (LimitLevel | Unset): The level of the IDs of a limit. With organization, a limit on
            api_key or user is a default for each key or user of the organization. With app, a limit
            on api_key or user is a default for each key or user of the app. For a default, the router
            counts the spend of each key or user separately. With api_key, the limit is for one key.
            With user, the limit is for one user. The most specific level applies. The subjects
            organization, category and team have only the level organization. The subjects app,
            app_category and app_team have only the level app.
        app_id (str | Unset):
        api_key_id (str | Unset): Only the limits on this key. The name is api_key_id because
            api_key in the query is the credential of the caller.
        user_id (str | Unset):
        team (str | Unset):
        category (str | Unset):
        interval (LimitInterval | Unset): The window of a limit, in UTC. With daily, it is the
            day. With weekly, it is the week from Monday. With biweekly, it is 14 days, counted from
            Monday 2024-01-01. With monthly, it is the calendar month.
        limit (int | Unset): The maximum number of limits on a page. Defaults to 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | LimitPage]
    """

    kwargs = _get_kwargs(
        subject=subject,
        level=level,
        app_id=app_id,
        api_key_id=api_key_id,
        user_id=user_id,
        team=team,
        category=category,
        interval=interval,
        limit=limit,
        cursor=cursor,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject | Unset = UNSET,
    level: LimitLevel | Unset = UNSET,
    app_id: str | Unset = UNSET,
    api_key_id: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    interval: LimitInterval | Unset = UNSET,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
) -> ErrorResponse | LimitPage | None:
    """List the spend limits

     Lists the spend limits of the organization of the caller by ID, each with its effective limit. A
    server-side credential of any app of the organization can read and change all limits of the
    organization. A client device cannot call it.

    Args:
        subject (LimitSubject | Unset): The subject of a limit: the spend that the limit counts.
            With organization, it is the spend of the organization. With app, it is the spend of one
            app. With api_key, it is the spend of a key. With user, it is the spend of an end user of
            an app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        level (LimitLevel | Unset): The level of the IDs of a limit. With organization, a limit on
            api_key or user is a default for each key or user of the organization. With app, a limit
            on api_key or user is a default for each key or user of the app. For a default, the router
            counts the spend of each key or user separately. With api_key, the limit is for one key.
            With user, the limit is for one user. The most specific level applies. The subjects
            organization, category and team have only the level organization. The subjects app,
            app_category and app_team have only the level app.
        app_id (str | Unset):
        api_key_id (str | Unset): Only the limits on this key. The name is api_key_id because
            api_key in the query is the credential of the caller.
        user_id (str | Unset):
        team (str | Unset):
        category (str | Unset):
        interval (LimitInterval | Unset): The window of a limit, in UTC. With daily, it is the
            day. With weekly, it is the week from Monday. With biweekly, it is 14 days, counted from
            Monday 2024-01-01. With monthly, it is the calendar month.
        limit (int | Unset): The maximum number of limits on a page. Defaults to 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | LimitPage
    """

    return (
        await asyncio_detailed(
            client=client,
            subject=subject,
            level=level,
            app_id=app_id,
            api_key_id=api_key_id,
            user_id=user_id,
            team=team,
            category=category,
            interval=interval,
            limit=limit,
            cursor=cursor,
        )
    ).parsed
