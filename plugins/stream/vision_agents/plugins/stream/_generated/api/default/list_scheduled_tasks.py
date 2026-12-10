from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.list_scheduled_tasks_state import ListScheduledTasksState
from ...models.scheduled_task_page import ScheduledTaskPage
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    state: ListScheduledTasksState | Unset = UNSET,
    config_id: str | Unset = UNSET,
    session_id: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["limit"] = limit

    params["cursor"] = cursor

    json_state: str | Unset = UNSET
    if not isinstance(state, Unset):
        json_state = state.value

    params["state"] = json_state

    params["config_id"] = config_id

    params["session_id"] = session_id

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/scheduled-tasks",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | ScheduledTaskPage | None:
    if response.status_code == 200:
        response_200 = ScheduledTaskPage.from_dict(response.json())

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

    if response.status_code == 501:
        response_501 = ErrorResponse.from_dict(response.json())

        return response_501

    if response.status_code == 503:
        response_503 = ErrorResponse.from_dict(response.json())

        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ErrorResponse | ScheduledTaskPage]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    state: ListScheduledTasksState | Unset = UNSET,
    config_id: str | Unset = UNSET,
    session_id: str | Unset = UNSET,
) -> Response[ErrorResponse | ScheduledTaskPage]:
    """List the scheduled tasks

     Lists scheduled tasks with their instructions. The newest task is first. A client device gets the
    tasks of its user, also the tasks that your backend made for the user. It does not get the tasks of
    an agent config of a team that the user is not in. A server-side caller with a user_id claim in its
    token gets the tasks of that user. A server-side caller without a user_id claim gets all tasks of
    your app. A client device can call it.

    Args:
        limit (int | Unset): The maximum number of items on the page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. By default, the response is
            the first page.
        state (ListScheduledTasksState | Unset): A filter: only the tasks in this state.
        config_id (str | Unset): A filter: only the tasks of the agent config with this ID.
        session_id (str | Unset): A filter: only the tasks that follow up in the session with this
            ID.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTaskPage]
    """

    kwargs = _get_kwargs(
        limit=limit,
        cursor=cursor,
        state=state,
        config_id=config_id,
        session_id=session_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    state: ListScheduledTasksState | Unset = UNSET,
    config_id: str | Unset = UNSET,
    session_id: str | Unset = UNSET,
) -> ErrorResponse | ScheduledTaskPage | None:
    """List the scheduled tasks

     Lists scheduled tasks with their instructions. The newest task is first. A client device gets the
    tasks of its user, also the tasks that your backend made for the user. It does not get the tasks of
    an agent config of a team that the user is not in. A server-side caller with a user_id claim in its
    token gets the tasks of that user. A server-side caller without a user_id claim gets all tasks of
    your app. A client device can call it.

    Args:
        limit (int | Unset): The maximum number of items on the page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. By default, the response is
            the first page.
        state (ListScheduledTasksState | Unset): A filter: only the tasks in this state.
        config_id (str | Unset): A filter: only the tasks of the agent config with this ID.
        session_id (str | Unset): A filter: only the tasks that follow up in the session with this
            ID.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTaskPage
    """

    return sync_detailed(
        client=client,
        limit=limit,
        cursor=cursor,
        state=state,
        config_id=config_id,
        session_id=session_id,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    state: ListScheduledTasksState | Unset = UNSET,
    config_id: str | Unset = UNSET,
    session_id: str | Unset = UNSET,
) -> Response[ErrorResponse | ScheduledTaskPage]:
    """List the scheduled tasks

     Lists scheduled tasks with their instructions. The newest task is first. A client device gets the
    tasks of its user, also the tasks that your backend made for the user. It does not get the tasks of
    an agent config of a team that the user is not in. A server-side caller with a user_id claim in its
    token gets the tasks of that user. A server-side caller without a user_id claim gets all tasks of
    your app. A client device can call it.

    Args:
        limit (int | Unset): The maximum number of items on the page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. By default, the response is
            the first page.
        state (ListScheduledTasksState | Unset): A filter: only the tasks in this state.
        config_id (str | Unset): A filter: only the tasks of the agent config with this ID.
        session_id (str | Unset): A filter: only the tasks that follow up in the session with this
            ID.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTaskPage]
    """

    kwargs = _get_kwargs(
        limit=limit,
        cursor=cursor,
        state=state,
        config_id=config_id,
        session_id=session_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = UNSET,
    cursor: str | Unset = UNSET,
    state: ListScheduledTasksState | Unset = UNSET,
    config_id: str | Unset = UNSET,
    session_id: str | Unset = UNSET,
) -> ErrorResponse | ScheduledTaskPage | None:
    """List the scheduled tasks

     Lists scheduled tasks with their instructions. The newest task is first. A client device gets the
    tasks of its user, also the tasks that your backend made for the user. It does not get the tasks of
    an agent config of a team that the user is not in. A server-side caller with a user_id claim in its
    token gets the tasks of that user. A server-side caller without a user_id claim gets all tasks of
    your app. A client device can call it.

    Args:
        limit (int | Unset): The maximum number of items on the page. Defaults to 25.
        cursor (str | Unset): The next_cursor of the previous page. By default, the response is
            the first page.
        state (ListScheduledTasksState | Unset): A filter: only the tasks in this state.
        config_id (str | Unset): A filter: only the tasks of the agent config with this ID.
        session_id (str | Unset): A filter: only the tasks that follow up in the session with this
            ID.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTaskPage
    """

    return (
        await asyncio_detailed(
            client=client,
            limit=limit,
            cursor=cursor,
            state=state,
            config_id=config_id,
            session_id=session_id,
        )
    ).parsed
