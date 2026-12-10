from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_scheduled_task_request import CreateScheduledTaskRequest
from ...models.error_response import ErrorResponse
from ...models.scheduled_task import ScheduledTask
from ...types import Response


def _get_kwargs(
    *,
    body: CreateScheduledTaskRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/scheduled-tasks",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | ScheduledTask | None:
    if response.status_code == 201:
        response_201 = ScheduledTask.from_dict(response.json())

        return response_201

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
) -> Response[ErrorResponse | ScheduledTask]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateScheduledTaskRequest,
) -> Response[ErrorResponse | ScheduledTask]:
    """Create a scheduled task

     Creates a scheduled task for the user in the user_id claim of the token. If the token has no user_id
    claim, the response is a 400. The agent config does not need scheduling.enabled. If a task with the
    same id exists, or the user has the maximum number of active tasks, the response is a 409. A client
    device cannot call it.

    Args:
        body (CreateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTask]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: CreateScheduledTaskRequest,
) -> ErrorResponse | ScheduledTask | None:
    """Create a scheduled task

     Creates a scheduled task for the user in the user_id claim of the token. If the token has no user_id
    claim, the response is a 400. The agent config does not need scheduling.enabled. If a task with the
    same id exists, or the user has the maximum number of active tasks, the response is a 409. A client
    device cannot call it.

    Args:
        body (CreateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTask
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateScheduledTaskRequest,
) -> Response[ErrorResponse | ScheduledTask]:
    """Create a scheduled task

     Creates a scheduled task for the user in the user_id claim of the token. If the token has no user_id
    claim, the response is a 400. The agent config does not need scheduling.enabled. If a task with the
    same id exists, or the user has the maximum number of active tasks, the response is a 409. A client
    device cannot call it.

    Args:
        body (CreateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ScheduledTask]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: CreateScheduledTaskRequest,
) -> ErrorResponse | ScheduledTask | None:
    """Create a scheduled task

     Creates a scheduled task for the user in the user_id claim of the token. If the token has no user_id
    claim, the response is a 400. The agent config does not need scheduling.enabled. If a task with the
    same id exists, or the user has the maximum number of active tasks, the response is a 409. A client
    device cannot call it.

    Args:
        body (CreateScheduledTaskRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ScheduledTask
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
