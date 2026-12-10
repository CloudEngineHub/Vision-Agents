from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.scheduled_task import ScheduledTask
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/scheduled-tasks/{id}/resume".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | ScheduledTask | None:
    if response.status_code == 200:
        response_200 = ScheduledTask.from_dict(response.json())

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
) -> Response[ErrorResponse | ScheduledTask]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | ScheduledTask]:
    """Resume a scheduled task

     Makes a paused or failed scheduled task active. The next occurrence is the first occurrence after
    now. The task does not run the occurrences that it missed. The count of failures in a row goes back
    to 0. If a one-time task was paused at its time, the task becomes completed, and its runs show a
    missed run with the error task_paused. In other cases, if the task has no occurrence in the future,
    the response is a 400 schedule_in_past. The task does not change. If the task is completed, the
    response is a 409. A client device can call it.

    Args:
        id (str): The ID of the scheduled task.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTask]
    """

    kwargs = _get_kwargs(
        id=id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | ScheduledTask | None:
    """Resume a scheduled task

     Makes a paused or failed scheduled task active. The next occurrence is the first occurrence after
    now. The task does not run the occurrences that it missed. The count of failures in a row goes back
    to 0. If a one-time task was paused at its time, the task becomes completed, and its runs show a
    missed run with the error task_paused. In other cases, if the task has no occurrence in the future,
    the response is a 400 schedule_in_past. The task does not change. If the task is completed, the
    response is a 409. A client device can call it.

    Args:
        id (str): The ID of the scheduled task.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTask
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | ScheduledTask]:
    """Resume a scheduled task

     Makes a paused or failed scheduled task active. The next occurrence is the first occurrence after
    now. The task does not run the occurrences that it missed. The count of failures in a row goes back
    to 0. If a one-time task was paused at its time, the task becomes completed, and its runs show a
    missed run with the error task_paused. In other cases, if the task has no occurrence in the future,
    the response is a 400 schedule_in_past. The task does not change. If the task is completed, the
    response is a 409. A client device can call it.

    Args:
        id (str): The ID of the scheduled task.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTask]
    """

    kwargs = _get_kwargs(
        id=id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | ScheduledTask | None:
    """Resume a scheduled task

     Makes a paused or failed scheduled task active. The next occurrence is the first occurrence after
    now. The task does not run the occurrences that it missed. The count of failures in a row goes back
    to 0. If a one-time task was paused at its time, the task becomes completed, and its runs show a
    missed run with the error task_paused. In other cases, if the task has no occurrence in the future,
    the response is a 400 schedule_in_past. The task does not change. If the task is completed, the
    response is a 409. A client device can call it.

    Args:
        id (str): The ID of the scheduled task.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTask
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
