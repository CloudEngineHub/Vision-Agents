import datetime
from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.spend_scope import SpendScope
from ...models.usage_event_page import UsageEventPage
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    scope: SpendScope | Unset = UNSET,
    app_id: str | Unset = UNSET,
    from_: datetime.datetime | Unset = UNSET,
    to: datetime.datetime | Unset = UNSET,
    meter: str | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    limit: int | Unset = 50,
    cursor: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_scope: str | Unset = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    params["app_id"] = app_id

    json_from_: str | Unset = UNSET
    if not isinstance(from_, Unset):
        json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to: str | Unset = UNSET
    if not isinstance(to, Unset):
        json_to = to.isoformat()
    params["to"] = json_to

    params["meter"] = meter

    params["origin"] = origin

    params["user_id"] = user_id

    params["team"] = team

    params["category"] = category

    params["limit"] = limit

    params["cursor"] = cursor

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/usage/events",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | UsageEventPage | None:
    if response.status_code == 200:
        response_200 = UsageEventPage.from_dict(response.json())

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
) -> Response[ErrorResponse | UsageEventPage]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    scope: SpendScope | Unset = UNSET,
    app_id: str | Unset = UNSET,
    from_: datetime.datetime | Unset = UNSET,
    to: datetime.datetime | Unset = UNSET,
    meter: str | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    limit: int | Unset = 50,
    cursor: str | Unset = UNSET,
) -> Response[ErrorResponse | UsageEventPage]:
    """List the usage events

     Lists the usage events of the calling app, newest first by the time of the work, then by usage_id.
    With scope=organization, the list has the events of all apps of the organization. For the next page,
    set cursor and the same filters again. The newest events can appear after a short delay. If the
    deployment has no usage service, or the app is in no organization, the response is a 400. A
    suspended organization can also call it. A client device cannot call it.

    Args:
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        app_id (str | Unset): The ID of an app. With scope=organization, the list has only the
            events of this app. With scope=app, it must be the ID of the calling app.
        from_ (datetime.datetime | Unset): The start of the time range, inclusive.
        to (datetime.datetime | Unset): The end of the time range, exclusive. It must be after
            from.
        meter (str | Unset): Only the events of this type of work, for example llm or runtime.
        origin (str | Unset): Only the events of this origin: a public API key, or an origin such
            as hook:chat for work that no key started.
        user_id (str | Unset): Only the events of this end user of the app. With
            scope=organization, you must also set app_id.
        team (str | Unset): Only the events of this team, from the team claim of the user tokens.
            You cannot set both team and category.
        category (str | Unset): Only the events with this usage category, from the user tokens.
            You cannot set both team and category.
        limit (int | Unset): The maximum number of events on a page. Default: 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | UsageEventPage]
    """

    kwargs = _get_kwargs(
        scope=scope,
        app_id=app_id,
        from_=from_,
        to=to,
        meter=meter,
        origin=origin,
        user_id=user_id,
        team=team,
        category=category,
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
    scope: SpendScope | Unset = UNSET,
    app_id: str | Unset = UNSET,
    from_: datetime.datetime | Unset = UNSET,
    to: datetime.datetime | Unset = UNSET,
    meter: str | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    limit: int | Unset = 50,
    cursor: str | Unset = UNSET,
) -> ErrorResponse | UsageEventPage | None:
    """List the usage events

     Lists the usage events of the calling app, newest first by the time of the work, then by usage_id.
    With scope=organization, the list has the events of all apps of the organization. For the next page,
    set cursor and the same filters again. The newest events can appear after a short delay. If the
    deployment has no usage service, or the app is in no organization, the response is a 400. A
    suspended organization can also call it. A client device cannot call it.

    Args:
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        app_id (str | Unset): The ID of an app. With scope=organization, the list has only the
            events of this app. With scope=app, it must be the ID of the calling app.
        from_ (datetime.datetime | Unset): The start of the time range, inclusive.
        to (datetime.datetime | Unset): The end of the time range, exclusive. It must be after
            from.
        meter (str | Unset): Only the events of this type of work, for example llm or runtime.
        origin (str | Unset): Only the events of this origin: a public API key, or an origin such
            as hook:chat for work that no key started.
        user_id (str | Unset): Only the events of this end user of the app. With
            scope=organization, you must also set app_id.
        team (str | Unset): Only the events of this team, from the team claim of the user tokens.
            You cannot set both team and category.
        category (str | Unset): Only the events with this usage category, from the user tokens.
            You cannot set both team and category.
        limit (int | Unset): The maximum number of events on a page. Default: 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | UsageEventPage
    """

    return sync_detailed(
        client=client,
        scope=scope,
        app_id=app_id,
        from_=from_,
        to=to,
        meter=meter,
        origin=origin,
        user_id=user_id,
        team=team,
        category=category,
        limit=limit,
        cursor=cursor,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    scope: SpendScope | Unset = UNSET,
    app_id: str | Unset = UNSET,
    from_: datetime.datetime | Unset = UNSET,
    to: datetime.datetime | Unset = UNSET,
    meter: str | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    limit: int | Unset = 50,
    cursor: str | Unset = UNSET,
) -> Response[ErrorResponse | UsageEventPage]:
    """List the usage events

     Lists the usage events of the calling app, newest first by the time of the work, then by usage_id.
    With scope=organization, the list has the events of all apps of the organization. For the next page,
    set cursor and the same filters again. The newest events can appear after a short delay. If the
    deployment has no usage service, or the app is in no organization, the response is a 400. A
    suspended organization can also call it. A client device cannot call it.

    Args:
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        app_id (str | Unset): The ID of an app. With scope=organization, the list has only the
            events of this app. With scope=app, it must be the ID of the calling app.
        from_ (datetime.datetime | Unset): The start of the time range, inclusive.
        to (datetime.datetime | Unset): The end of the time range, exclusive. It must be after
            from.
        meter (str | Unset): Only the events of this type of work, for example llm or runtime.
        origin (str | Unset): Only the events of this origin: a public API key, or an origin such
            as hook:chat for work that no key started.
        user_id (str | Unset): Only the events of this end user of the app. With
            scope=organization, you must also set app_id.
        team (str | Unset): Only the events of this team, from the team claim of the user tokens.
            You cannot set both team and category.
        category (str | Unset): Only the events with this usage category, from the user tokens.
            You cannot set both team and category.
        limit (int | Unset): The maximum number of events on a page. Default: 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | UsageEventPage]
    """

    kwargs = _get_kwargs(
        scope=scope,
        app_id=app_id,
        from_=from_,
        to=to,
        meter=meter,
        origin=origin,
        user_id=user_id,
        team=team,
        category=category,
        limit=limit,
        cursor=cursor,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    scope: SpendScope | Unset = UNSET,
    app_id: str | Unset = UNSET,
    from_: datetime.datetime | Unset = UNSET,
    to: datetime.datetime | Unset = UNSET,
    meter: str | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: str | Unset = UNSET,
    limit: int | Unset = 50,
    cursor: str | Unset = UNSET,
) -> ErrorResponse | UsageEventPage | None:
    """List the usage events

     Lists the usage events of the calling app, newest first by the time of the work, then by usage_id.
    With scope=organization, the list has the events of all apps of the organization. For the next page,
    set cursor and the same filters again. The newest events can appear after a short delay. If the
    deployment has no usage service, or the app is in no organization, the response is a 400. A
    suspended organization can also call it. A client device cannot call it.

    Args:
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        app_id (str | Unset): The ID of an app. With scope=organization, the list has only the
            events of this app. With scope=app, it must be the ID of the calling app.
        from_ (datetime.datetime | Unset): The start of the time range, inclusive.
        to (datetime.datetime | Unset): The end of the time range, exclusive. It must be after
            from.
        meter (str | Unset): Only the events of this type of work, for example llm or runtime.
        origin (str | Unset): Only the events of this origin: a public API key, or an origin such
            as hook:chat for work that no key started.
        user_id (str | Unset): Only the events of this end user of the app. With
            scope=organization, you must also set app_id.
        team (str | Unset): Only the events of this team, from the team claim of the user tokens.
            You cannot set both team and category.
        category (str | Unset): Only the events with this usage category, from the user tokens.
            You cannot set both team and category.
        limit (int | Unset): The maximum number of events on a page. Default: 50.
        cursor (str | Unset): The next_cursor of the previous page. Set the same filters as for
            the previous page.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | UsageEventPage
    """

    return (
        await asyncio_detailed(
            client=client,
            scope=scope,
            app_id=app_id,
            from_=from_,
            to=to,
            meter=meter,
            origin=origin,
            user_id=user_id,
            team=team,
            category=category,
            limit=limit,
            cursor=cursor,
        )
    ).parsed
