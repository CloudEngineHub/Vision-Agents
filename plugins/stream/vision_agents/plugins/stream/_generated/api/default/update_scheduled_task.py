from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.scheduled_task import ScheduledTask
from ...models.update_scheduled_task_request import UpdateScheduledTaskRequest
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: UpdateScheduledTaskRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/agents/scheduled-tasks/{id}".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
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
    body: UpdateScheduledTaskRequest,
) -> Response[ErrorResponse | ScheduledTask]:
    """Update a scheduled task

     Changes the fields of the scheduled task that you set. If you do not set a field, its stored value
    does not change. From a client device, the first occurrence of schedule must also be at or after the
    next occurrence that is still to come. If the next occurrence is due now and the stored schedule has
    no occurrence after it, a client device gets a 400 interval_too_short. This rule does not apply to a
    paused task whose due occurrence did not run. From a client device, next must be at or after the
    next occurrence that is still to come. If the task has no such occurrence, the response is a 400
    interval_too_short. If the task changes during the request, the response is a 409. A client device
    can call it.

    Args:
        id (str): The ID of the scheduled task.
        body (UpdateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTask]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UpdateScheduledTaskRequest,
) -> ErrorResponse | ScheduledTask | None:
    """Update a scheduled task

     Changes the fields of the scheduled task that you set. If you do not set a field, its stored value
    does not change. From a client device, the first occurrence of schedule must also be at or after the
    next occurrence that is still to come. If the next occurrence is due now and the stored schedule has
    no occurrence after it, a client device gets a 400 interval_too_short. This rule does not apply to a
    paused task whose due occurrence did not run. From a client device, next must be at or after the
    next occurrence that is still to come. If the task has no such occurrence, the response is a 400
    interval_too_short. If the task changes during the request, the response is a 409. A client device
    can call it.

    Args:
        id (str): The ID of the scheduled task.
        body (UpdateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTask
    """

    return sync_detailed(
        id=id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UpdateScheduledTaskRequest,
) -> Response[ErrorResponse | ScheduledTask]:
    """Update a scheduled task

     Changes the fields of the scheduled task that you set. If you do not set a field, its stored value
    does not change. From a client device, the first occurrence of schedule must also be at or after the
    next occurrence that is still to come. If the next occurrence is due now and the stored schedule has
    no occurrence after it, a client device gets a 400 interval_too_short. This rule does not apply to a
    paused task whose due occurrence did not run. From a client device, next must be at or after the
    next occurrence that is still to come. If the task has no such occurrence, the response is a 400
    interval_too_short. If the task changes during the request, the response is a 409. A client device
    can call it.

    Args:
        id (str): The ID of the scheduled task.
        body (UpdateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTask]
    """

    kwargs = _get_kwargs(
        id=id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    *,
    client: AuthenticatedClient | Client,
    body: UpdateScheduledTaskRequest,
) -> ErrorResponse | ScheduledTask | None:
    """Update a scheduled task

     Changes the fields of the scheduled task that you set. If you do not set a field, its stored value
    does not change. From a client device, the first occurrence of schedule must also be at or after the
    next occurrence that is still to come. If the next occurrence is due now and the stored schedule has
    no occurrence after it, a client device gets a 400 interval_too_short. This rule does not apply to a
    paused task whose due occurrence did not run. From a client device, next must be at or after the
    next occurrence that is still to come. If the task has no such occurrence, the response is a 400
    interval_too_short. If the task changes during the request, the response is a 409. A client device
    can call it.

    Args:
        id (str): The ID of the scheduled task.
        body (UpdateScheduledTaskRequest):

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
            body=body,
        )
    ).parsed
