import datetime
from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.activity_bucket import ActivityBucket
from ...models.activity_granularity import ActivityGranularity
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    granularity: ActivityGranularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_granularity: str | Unset = UNSET
    if not isinstance(granularity, Unset):
        json_granularity = granularity.value

    params["granularity"] = json_granularity

    json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to = to.isoformat()
    params["to"] = json_to

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/stats/activity",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[ActivityBucket] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = ActivityBucket.from_dict(response_200_item_data)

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
) -> Response[ErrorResponse | list[ActivityBucket]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    granularity: ActivityGranularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
) -> Response[ErrorResponse | list[ActivityBucket]]:
    """Get the activity

     Returns the activity of the agents of the calling app for each bucket: the sessions, the responses,
    the calls and the active users. The active users of a month are the distinct users in the month, so
    they are not the sum of the days. A client device cannot call it.

    Args:
        granularity (ActivityGranularity | Unset): The length of an activity bucket. With daily, a
            bucket is one day. With monthly, a bucket is one month.
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[ActivityBucket]]
    """

    kwargs = _get_kwargs(
        granularity=granularity,
        from_=from_,
        to=to,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    granularity: ActivityGranularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
) -> ErrorResponse | list[ActivityBucket] | None:
    """Get the activity

     Returns the activity of the agents of the calling app for each bucket: the sessions, the responses,
    the calls and the active users. The active users of a month are the distinct users in the month, so
    they are not the sum of the days. A client device cannot call it.

    Args:
        granularity (ActivityGranularity | Unset): The length of an activity bucket. With daily, a
            bucket is one day. With monthly, a bucket is one month.
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[ActivityBucket]
    """

    return sync_detailed(
        client=client,
        granularity=granularity,
        from_=from_,
        to=to,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    granularity: ActivityGranularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
) -> Response[ErrorResponse | list[ActivityBucket]]:
    """Get the activity

     Returns the activity of the agents of the calling app for each bucket: the sessions, the responses,
    the calls and the active users. The active users of a month are the distinct users in the month, so
    they are not the sum of the days. A client device cannot call it.

    Args:
        granularity (ActivityGranularity | Unset): The length of an activity bucket. With daily, a
            bucket is one day. With monthly, a bucket is one month.
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[ActivityBucket]]
    """

    kwargs = _get_kwargs(
        granularity=granularity,
        from_=from_,
        to=to,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    granularity: ActivityGranularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
) -> ErrorResponse | list[ActivityBucket] | None:
    """Get the activity

     Returns the activity of the agents of the calling app for each bucket: the sessions, the responses,
    the calls and the active users. The active users of a month are the distinct users in the month, so
    they are not the sum of the days. A client device cannot call it.

    Args:
        granularity (ActivityGranularity | Unset): The length of an activity bucket. With daily, a
            bucket is one day. With monthly, a bucket is one month.
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[ActivityBucket]
    """

    return (
        await asyncio_detailed(
            client=client,
            granularity=granularity,
            from_=from_,
            to=to,
        )
    ).parsed
