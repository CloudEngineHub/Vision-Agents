import datetime
from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.granularity import Granularity
from ...models.spend_bucket import SpendBucket
from ...models.spend_scope import SpendScope
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    group_by: str | Unset = "modality",
    limit: int | Unset = 6,
    scope: SpendScope | Unset = UNSET,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: list[str] | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["group_by"] = group_by

    params["limit"] = limit

    json_scope: str | Unset = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    json_granularity: str | Unset = UNSET
    if not isinstance(granularity, Unset):
        json_granularity = granularity.value

    params["granularity"] = json_granularity

    json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to = to.isoformat()
    params["to"] = json_to

    json_tag: list[str] | Unset = UNSET
    if not isinstance(tag, Unset):
        json_tag = tag

    params["tag"] = json_tag

    params["origin"] = origin

    params["user_id"] = user_id

    params["team"] = team

    json_category: list[str] | Unset = UNSET
    if not isinstance(category, Unset):
        json_category = category

    params["category"] = json_category

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/stats/spend",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[SpendBucket] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = SpendBucket.from_dict(response_200_item_data)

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
) -> Response[ErrorResponse | list[SpendBucket]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    group_by: str | Unset = "modality",
    limit: int | Unset = 6,
    scope: SpendScope | Unset = UNSET,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: list[str] | Unset = UNSET,
) -> Response[ErrorResponse | list[SpendBucket]]:
    """Get the spend

     Returns the spend of the calling app across all modalities, grouped by group_by. With "modality",
    each modality has a series. With "who:app", "who:origin", "who:user", "who:team" or "who:category",
    each app, origin, user, team or usage category has a series. With a cost label key, each value of
    the label has a series. The origin is the API key that started the work, or the source of work that
    no key started, for example hook:chat. Work with no team has the empty value under "who:team". Under
    "who:category", a request with several usage categories counts once in each, so the rows add up to
    more than the total.
    With scope=organization, the spend includes all apps of the organization. Then each value under
    "who:user" is <app_id>/<user_id>.
    Only the largest values have their own series. The other values are summed into one row with other
    set to true and the value "other". Spend with no value of the label is in the row with the empty
    value. Because of this, the rows add up to the total.
    The response includes the spend of today before a rollup runs. A client device cannot call it.

    Args:
        group_by (str | Unset):  Default: 'modality'.
        limit (int | Unset):  Default: 6.
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.
        origin (str | Unset): An origin: a public API key, or the source of work that no key
            started, for example hook:chat. Only usage of this origin counts.
        user_id (str | Unset): The ID of an end user of the app. Only usage of this user counts.
        team (str | Unset): The team. The team claim of the user tokens sets it. Only usage of
            this team counts.
        category (list[str] | Unset): The usage categories that the tokens set. Only usage with
            all these categories counts. Repeat the parameter for each category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[SpendBucket]]
    """

    kwargs = _get_kwargs(
        group_by=group_by,
        limit=limit,
        scope=scope,
        granularity=granularity,
        from_=from_,
        to=to,
        tag=tag,
        origin=origin,
        user_id=user_id,
        team=team,
        category=category,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    group_by: str | Unset = "modality",
    limit: int | Unset = 6,
    scope: SpendScope | Unset = UNSET,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: list[str] | Unset = UNSET,
) -> ErrorResponse | list[SpendBucket] | None:
    """Get the spend

     Returns the spend of the calling app across all modalities, grouped by group_by. With "modality",
    each modality has a series. With "who:app", "who:origin", "who:user", "who:team" or "who:category",
    each app, origin, user, team or usage category has a series. With a cost label key, each value of
    the label has a series. The origin is the API key that started the work, or the source of work that
    no key started, for example hook:chat. Work with no team has the empty value under "who:team". Under
    "who:category", a request with several usage categories counts once in each, so the rows add up to
    more than the total.
    With scope=organization, the spend includes all apps of the organization. Then each value under
    "who:user" is <app_id>/<user_id>.
    Only the largest values have their own series. The other values are summed into one row with other
    set to true and the value "other". Spend with no value of the label is in the row with the empty
    value. Because of this, the rows add up to the total.
    The response includes the spend of today before a rollup runs. A client device cannot call it.

    Args:
        group_by (str | Unset):  Default: 'modality'.
        limit (int | Unset):  Default: 6.
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.
        origin (str | Unset): An origin: a public API key, or the source of work that no key
            started, for example hook:chat. Only usage of this origin counts.
        user_id (str | Unset): The ID of an end user of the app. Only usage of this user counts.
        team (str | Unset): The team. The team claim of the user tokens sets it. Only usage of
            this team counts.
        category (list[str] | Unset): The usage categories that the tokens set. Only usage with
            all these categories counts. Repeat the parameter for each category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[SpendBucket]
    """

    return sync_detailed(
        client=client,
        group_by=group_by,
        limit=limit,
        scope=scope,
        granularity=granularity,
        from_=from_,
        to=to,
        tag=tag,
        origin=origin,
        user_id=user_id,
        team=team,
        category=category,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    group_by: str | Unset = "modality",
    limit: int | Unset = 6,
    scope: SpendScope | Unset = UNSET,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: list[str] | Unset = UNSET,
) -> Response[ErrorResponse | list[SpendBucket]]:
    """Get the spend

     Returns the spend of the calling app across all modalities, grouped by group_by. With "modality",
    each modality has a series. With "who:app", "who:origin", "who:user", "who:team" or "who:category",
    each app, origin, user, team or usage category has a series. With a cost label key, each value of
    the label has a series. The origin is the API key that started the work, or the source of work that
    no key started, for example hook:chat. Work with no team has the empty value under "who:team". Under
    "who:category", a request with several usage categories counts once in each, so the rows add up to
    more than the total.
    With scope=organization, the spend includes all apps of the organization. Then each value under
    "who:user" is <app_id>/<user_id>.
    Only the largest values have their own series. The other values are summed into one row with other
    set to true and the value "other". Spend with no value of the label is in the row with the empty
    value. Because of this, the rows add up to the total.
    The response includes the spend of today before a rollup runs. A client device cannot call it.

    Args:
        group_by (str | Unset):  Default: 'modality'.
        limit (int | Unset):  Default: 6.
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.
        origin (str | Unset): An origin: a public API key, or the source of work that no key
            started, for example hook:chat. Only usage of this origin counts.
        user_id (str | Unset): The ID of an end user of the app. Only usage of this user counts.
        team (str | Unset): The team. The team claim of the user tokens sets it. Only usage of
            this team counts.
        category (list[str] | Unset): The usage categories that the tokens set. Only usage with
            all these categories counts. Repeat the parameter for each category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[SpendBucket]]
    """

    kwargs = _get_kwargs(
        group_by=group_by,
        limit=limit,
        scope=scope,
        granularity=granularity,
        from_=from_,
        to=to,
        tag=tag,
        origin=origin,
        user_id=user_id,
        team=team,
        category=category,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    group_by: str | Unset = "modality",
    limit: int | Unset = 6,
    scope: SpendScope | Unset = UNSET,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
    origin: str | Unset = UNSET,
    user_id: str | Unset = UNSET,
    team: str | Unset = UNSET,
    category: list[str] | Unset = UNSET,
) -> ErrorResponse | list[SpendBucket] | None:
    """Get the spend

     Returns the spend of the calling app across all modalities, grouped by group_by. With "modality",
    each modality has a series. With "who:app", "who:origin", "who:user", "who:team" or "who:category",
    each app, origin, user, team or usage category has a series. With a cost label key, each value of
    the label has a series. The origin is the API key that started the work, or the source of work that
    no key started, for example hook:chat. Work with no team has the empty value under "who:team". Under
    "who:category", a request with several usage categories counts once in each, so the rows add up to
    more than the total.
    With scope=organization, the spend includes all apps of the organization. Then each value under
    "who:user" is <app_id>/<user_id>.
    Only the largest values have their own series. The other values are summed into one row with other
    set to true and the value "other". Spend with no value of the label is in the row with the empty
    value. Because of this, the rows add up to the total.
    The response includes the spend of today before a rollup runs. A client device cannot call it.

    Args:
        group_by (str | Unset):  Default: 'modality'.
        limit (int | Unset):  Default: 6.
        scope (SpendScope | Unset): The apps that the result covers. With app, the result covers
            only the calling app. With organization, it covers all apps of the organization of the
            calling app.
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.
        origin (str | Unset): An origin: a public API key, or the source of work that no key
            started, for example hook:chat. Only usage of this origin counts.
        user_id (str | Unset): The ID of an end user of the app. Only usage of this user counts.
        team (str | Unset): The team. The team claim of the user tokens sets it. Only usage of
            this team counts.
        category (list[str] | Unset): The usage categories that the tokens set. Only usage with
            all these categories counts. Repeat the parameter for each category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[SpendBucket]
    """

    return (
        await asyncio_detailed(
            client=client,
            group_by=group_by,
            limit=limit,
            scope=scope,
            granularity=granularity,
            from_=from_,
            to=to,
            tag=tag,
            origin=origin,
            user_id=user_id,
            team=team,
            category=category,
        )
    ).parsed
