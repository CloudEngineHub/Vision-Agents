from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.limit_subject import LimitSubject
from ...models.subject_usage import SubjectUsage
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    subject: LimitSubject,
    app_id: list[str] | None | Unset = UNSET,
    api_key_id: list[str] | None | Unset = UNSET,
    user_id: list[str] | None | Unset = UNSET,
    team: list[str] | None | Unset = UNSET,
    category: list[str] | None | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_subject = subject.value
    params["subject"] = json_subject

    json_app_id: list[str] | None | Unset
    if isinstance(app_id, Unset):
        json_app_id = UNSET
    elif isinstance(app_id, list):
        json_app_id = app_id

    else:
        json_app_id = app_id
    params["app_id"] = json_app_id

    json_api_key_id: list[str] | None | Unset
    if isinstance(api_key_id, Unset):
        json_api_key_id = UNSET
    elif isinstance(api_key_id, list):
        json_api_key_id = api_key_id

    else:
        json_api_key_id = api_key_id
    params["api_key_id"] = json_api_key_id

    json_user_id: list[str] | None | Unset
    if isinstance(user_id, Unset):
        json_user_id = UNSET
    elif isinstance(user_id, list):
        json_user_id = user_id

    else:
        json_user_id = user_id
    params["user_id"] = json_user_id

    json_team: list[str] | None | Unset
    if isinstance(team, Unset):
        json_team = UNSET
    elif isinstance(team, list):
        json_team = team

    else:
        json_team = team
    params["team"] = json_team

    json_category: list[str] | None | Unset
    if isinstance(category, Unset):
        json_category = UNSET
    elif isinstance(category, list):
        json_category = category

    else:
        json_category = category
    params["category"] = json_category

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/spend/limits/usage",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[SubjectUsage] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = SubjectUsage.from_dict(response_200_item_data)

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
) -> Response[ErrorResponse | list[SubjectUsage]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject,
    app_id: list[str] | None | Unset = UNSET,
    api_key_id: list[str] | None | Unset = UNSET,
    user_id: list[str] | None | Unset = UNSET,
    team: list[str] | None | Unset = UNSET,
    category: list[str] | None | Unset = UNSET,
) -> Response[ErrorResponse | list[SubjectUsage]]:
    """Get the spend of subjects against their limits

     Gets the current window of each interval for each subject: the spend, the limit that applies with
    its effective amount, the baseline after a reset and the remaining amount. It also gives the spend
    hard limit of the organization, the same for each subject. The request can have 100 subjects or
    fewer of one subject type, and the response has them in the same order. Set the ID of each subject:
    app_id for an app, api_key_id for a key, user_id, team or category. Set app_id once for subjects in
    one app, or once for each subject. Each list must have one value or one value for each subject. The
    spend comes from the usage records. It can differ for some seconds from the spend that the router
    uses to admit work. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        subject (LimitSubject): The subject of a limit: the spend that the limit counts. With
            organization, it is the spend of the organization. With app, it is the spend of one app.
            With api_key, it is the spend of a key. With user, it is the spend of an end user of an
            app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        app_id (list[str] | None | Unset): The ID of the app of each subject, for all subjects
            except organization, category and team. With one value, it applies to all subjects.
        api_key_id (list[str] | None | Unset): The key of each subject, for subject api_key. The
            name is api_key_id because api_key in the query is the credential of the caller.
        user_id (list[str] | None | Unset): The ID of the end user of each subject, for subject
            user.
        team (list[str] | None | Unset): The team of each subject, for subject team or app_team.
        category (list[str] | None | Unset): The usage category of each subject, for subject
            category or app_category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[SubjectUsage]]
    """

    kwargs = _get_kwargs(
        subject=subject,
        app_id=app_id,
        api_key_id=api_key_id,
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
    subject: LimitSubject,
    app_id: list[str] | None | Unset = UNSET,
    api_key_id: list[str] | None | Unset = UNSET,
    user_id: list[str] | None | Unset = UNSET,
    team: list[str] | None | Unset = UNSET,
    category: list[str] | None | Unset = UNSET,
) -> ErrorResponse | list[SubjectUsage] | None:
    """Get the spend of subjects against their limits

     Gets the current window of each interval for each subject: the spend, the limit that applies with
    its effective amount, the baseline after a reset and the remaining amount. It also gives the spend
    hard limit of the organization, the same for each subject. The request can have 100 subjects or
    fewer of one subject type, and the response has them in the same order. Set the ID of each subject:
    app_id for an app, api_key_id for a key, user_id, team or category. Set app_id once for subjects in
    one app, or once for each subject. Each list must have one value or one value for each subject. The
    spend comes from the usage records. It can differ for some seconds from the spend that the router
    uses to admit work. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        subject (LimitSubject): The subject of a limit: the spend that the limit counts. With
            organization, it is the spend of the organization. With app, it is the spend of one app.
            With api_key, it is the spend of a key. With user, it is the spend of an end user of an
            app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        app_id (list[str] | None | Unset): The ID of the app of each subject, for all subjects
            except organization, category and team. With one value, it applies to all subjects.
        api_key_id (list[str] | None | Unset): The key of each subject, for subject api_key. The
            name is api_key_id because api_key in the query is the credential of the caller.
        user_id (list[str] | None | Unset): The ID of the end user of each subject, for subject
            user.
        team (list[str] | None | Unset): The team of each subject, for subject team or app_team.
        category (list[str] | None | Unset): The usage category of each subject, for subject
            category or app_category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[SubjectUsage]
    """

    return sync_detailed(
        client=client,
        subject=subject,
        app_id=app_id,
        api_key_id=api_key_id,
        user_id=user_id,
        team=team,
        category=category,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject,
    app_id: list[str] | None | Unset = UNSET,
    api_key_id: list[str] | None | Unset = UNSET,
    user_id: list[str] | None | Unset = UNSET,
    team: list[str] | None | Unset = UNSET,
    category: list[str] | None | Unset = UNSET,
) -> Response[ErrorResponse | list[SubjectUsage]]:
    """Get the spend of subjects against their limits

     Gets the current window of each interval for each subject: the spend, the limit that applies with
    its effective amount, the baseline after a reset and the remaining amount. It also gives the spend
    hard limit of the organization, the same for each subject. The request can have 100 subjects or
    fewer of one subject type, and the response has them in the same order. Set the ID of each subject:
    app_id for an app, api_key_id for a key, user_id, team or category. Set app_id once for subjects in
    one app, or once for each subject. Each list must have one value or one value for each subject. The
    spend comes from the usage records. It can differ for some seconds from the spend that the router
    uses to admit work. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        subject (LimitSubject): The subject of a limit: the spend that the limit counts. With
            organization, it is the spend of the organization. With app, it is the spend of one app.
            With api_key, it is the spend of a key. With user, it is the spend of an end user of an
            app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        app_id (list[str] | None | Unset): The ID of the app of each subject, for all subjects
            except organization, category and team. With one value, it applies to all subjects.
        api_key_id (list[str] | None | Unset): The key of each subject, for subject api_key. The
            name is api_key_id because api_key in the query is the credential of the caller.
        user_id (list[str] | None | Unset): The ID of the end user of each subject, for subject
            user.
        team (list[str] | None | Unset): The team of each subject, for subject team or app_team.
        category (list[str] | None | Unset): The usage category of each subject, for subject
            category or app_category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[SubjectUsage]]
    """

    kwargs = _get_kwargs(
        subject=subject,
        app_id=app_id,
        api_key_id=api_key_id,
        user_id=user_id,
        team=team,
        category=category,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    subject: LimitSubject,
    app_id: list[str] | None | Unset = UNSET,
    api_key_id: list[str] | None | Unset = UNSET,
    user_id: list[str] | None | Unset = UNSET,
    team: list[str] | None | Unset = UNSET,
    category: list[str] | None | Unset = UNSET,
) -> ErrorResponse | list[SubjectUsage] | None:
    """Get the spend of subjects against their limits

     Gets the current window of each interval for each subject: the spend, the limit that applies with
    its effective amount, the baseline after a reset and the remaining amount. It also gives the spend
    hard limit of the organization, the same for each subject. The request can have 100 subjects or
    fewer of one subject type, and the response has them in the same order. Set the ID of each subject:
    app_id for an app, api_key_id for a key, user_id, team or category. Set app_id once for subjects in
    one app, or once for each subject. Each list must have one value or one value for each subject. The
    spend comes from the usage records. It can differ for some seconds from the spend that the router
    uses to admit work. A server-side credential of any app of the organization can read and change all
    limits of the organization. A client device cannot call it.

    Args:
        subject (LimitSubject): The subject of a limit: the spend that the limit counts. With
            organization, it is the spend of the organization. With app, it is the spend of one app.
            With api_key, it is the spend of a key. With user, it is the spend of an end user of an
            app. With category, it is the spend of a usage category in the organization. With
            app_category, it is the spend of a usage category in one app. With team, it is the spend
            of a team in the organization. With app_team, it is the spend of a team in one app. The
            token of a user contains the team.
        app_id (list[str] | None | Unset): The ID of the app of each subject, for all subjects
            except organization, category and team. With one value, it applies to all subjects.
        api_key_id (list[str] | None | Unset): The key of each subject, for subject api_key. The
            name is api_key_id because api_key in the query is the credential of the caller.
        user_id (list[str] | None | Unset): The ID of the end user of each subject, for subject
            user.
        team (list[str] | None | Unset): The team of each subject, for subject team or app_team.
        category (list[str] | None | Unset): The usage category of each subject, for subject
            category or app_category.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[SubjectUsage]
    """

    return (
        await asyncio_detailed(
            client=client,
            subject=subject,
            app_id=app_id,
            api_key_id=api_key_id,
            user_id=user_id,
            team=team,
            category=category,
        )
    ).parsed
