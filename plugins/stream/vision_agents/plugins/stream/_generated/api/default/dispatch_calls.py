from http import HTTPStatus
from typing import Any, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    capacity: int | Unset = 4,
    active: int | Unset = UNSET,
    handles: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["capacity"] = capacity

    params["active"] = active

    params["handles"] = handles

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/dispatch",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 101:
        response_101 = cast(Any, None)
        return response_101

    if response.status_code == 400:
        response_400 = ErrorResponse.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ErrorResponse.from_dict(response.json())

        return response_401

    if response.status_code == 403:
        response_403 = ErrorResponse.from_dict(response.json())

        return response_403

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[Any | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    capacity: int | Unset = 4,
    active: int | Unset = UNSET,
    handles: str | Unset = UNSET,
) -> Response[Any | ErrorResponse]:
    """Connect a dispatch worker

     Opens a WebSocket for a worker that answers the calls and messages of the app. OpenAPI cannot
    describe the socket after the upgrade. The worker connects to the router, because the agent runs in
    the process of the customer.
    The first frame from the router is `ready`, with the `worker_id`. For each piece of work, the router
    sends a `call` or a `message` frame with a `work_id`. When the work ends, the worker sends `done`
    with that `work_id`. If the work failed, `done` also has `error`. If the worker sets active, even to
    0, it must send `done` for each piece of work. The router then limits the work of the worker to its
    capacity. It frees capacity for the next piece of work after each `done`.
    The router gives each piece of work to the worker that uses the smallest part of its capacity. The
    worker can send `load` with `active_agents`, `cpu_percent`, `memory_percent` and `latency_ms`. If
    the last load report of a worker is from the last 45 seconds and shows a CPU or memory use of 90
    percent or higher, the worker gets work only if no other worker can take it. The worker can send
    `ping` with `at`, and the router answers `pong` with the same `at`.
    When a client device writes to a running session whose agent sets `dispatch.text`, the `message`
    frame has the `session_id`, and the `request_id` if the message is a durable command. The model does
    not answer this message. The worker answers it: it creates a response on that session with a server-
    side credential, the same `request_id` and the same text.
    Only a server-side caller can open the socket, because a worker gets the callers of the whole app. A
    client device cannot call it.

    Args:
        capacity (int | Unset):  Default: 4.
        active (int | Unset):
        handles (str | Unset):  Example: call,message.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        capacity=capacity,
        active=active,
        handles=handles,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    capacity: int | Unset = 4,
    active: int | Unset = UNSET,
    handles: str | Unset = UNSET,
) -> Any | ErrorResponse | None:
    """Connect a dispatch worker

     Opens a WebSocket for a worker that answers the calls and messages of the app. OpenAPI cannot
    describe the socket after the upgrade. The worker connects to the router, because the agent runs in
    the process of the customer.
    The first frame from the router is `ready`, with the `worker_id`. For each piece of work, the router
    sends a `call` or a `message` frame with a `work_id`. When the work ends, the worker sends `done`
    with that `work_id`. If the work failed, `done` also has `error`. If the worker sets active, even to
    0, it must send `done` for each piece of work. The router then limits the work of the worker to its
    capacity. It frees capacity for the next piece of work after each `done`.
    The router gives each piece of work to the worker that uses the smallest part of its capacity. The
    worker can send `load` with `active_agents`, `cpu_percent`, `memory_percent` and `latency_ms`. If
    the last load report of a worker is from the last 45 seconds and shows a CPU or memory use of 90
    percent or higher, the worker gets work only if no other worker can take it. The worker can send
    `ping` with `at`, and the router answers `pong` with the same `at`.
    When a client device writes to a running session whose agent sets `dispatch.text`, the `message`
    frame has the `session_id`, and the `request_id` if the message is a durable command. The model does
    not answer this message. The worker answers it: it creates a response on that session with a server-
    side credential, the same `request_id` and the same text.
    Only a server-side caller can open the socket, because a worker gets the callers of the whole app. A
    client device cannot call it.

    Args:
        capacity (int | Unset):  Default: 4.
        active (int | Unset):
        handles (str | Unset):  Example: call,message.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        client=client,
        capacity=capacity,
        active=active,
        handles=handles,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    capacity: int | Unset = 4,
    active: int | Unset = UNSET,
    handles: str | Unset = UNSET,
) -> Response[Any | ErrorResponse]:
    """Connect a dispatch worker

     Opens a WebSocket for a worker that answers the calls and messages of the app. OpenAPI cannot
    describe the socket after the upgrade. The worker connects to the router, because the agent runs in
    the process of the customer.
    The first frame from the router is `ready`, with the `worker_id`. For each piece of work, the router
    sends a `call` or a `message` frame with a `work_id`. When the work ends, the worker sends `done`
    with that `work_id`. If the work failed, `done` also has `error`. If the worker sets active, even to
    0, it must send `done` for each piece of work. The router then limits the work of the worker to its
    capacity. It frees capacity for the next piece of work after each `done`.
    The router gives each piece of work to the worker that uses the smallest part of its capacity. The
    worker can send `load` with `active_agents`, `cpu_percent`, `memory_percent` and `latency_ms`. If
    the last load report of a worker is from the last 45 seconds and shows a CPU or memory use of 90
    percent or higher, the worker gets work only if no other worker can take it. The worker can send
    `ping` with `at`, and the router answers `pong` with the same `at`.
    When a client device writes to a running session whose agent sets `dispatch.text`, the `message`
    frame has the `session_id`, and the `request_id` if the message is a durable command. The model does
    not answer this message. The worker answers it: it creates a response on that session with a server-
    side credential, the same `request_id` and the same text.
    Only a server-side caller can open the socket, because a worker gets the callers of the whole app. A
    client device cannot call it.

    Args:
        capacity (int | Unset):  Default: 4.
        active (int | Unset):
        handles (str | Unset):  Example: call,message.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        capacity=capacity,
        active=active,
        handles=handles,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    capacity: int | Unset = 4,
    active: int | Unset = UNSET,
    handles: str | Unset = UNSET,
) -> Any | ErrorResponse | None:
    """Connect a dispatch worker

     Opens a WebSocket for a worker that answers the calls and messages of the app. OpenAPI cannot
    describe the socket after the upgrade. The worker connects to the router, because the agent runs in
    the process of the customer.
    The first frame from the router is `ready`, with the `worker_id`. For each piece of work, the router
    sends a `call` or a `message` frame with a `work_id`. When the work ends, the worker sends `done`
    with that `work_id`. If the work failed, `done` also has `error`. If the worker sets active, even to
    0, it must send `done` for each piece of work. The router then limits the work of the worker to its
    capacity. It frees capacity for the next piece of work after each `done`.
    The router gives each piece of work to the worker that uses the smallest part of its capacity. The
    worker can send `load` with `active_agents`, `cpu_percent`, `memory_percent` and `latency_ms`. If
    the last load report of a worker is from the last 45 seconds and shows a CPU or memory use of 90
    percent or higher, the worker gets work only if no other worker can take it. The worker can send
    `ping` with `at`, and the router answers `pong` with the same `at`.
    When a client device writes to a running session whose agent sets `dispatch.text`, the `message`
    frame has the `session_id`, and the `request_id` if the message is a durable command. The model does
    not answer this message. The worker answers it: it creates a response on that session with a server-
    side credential, the same `request_id` and the same text.
    Only a server-side caller can open the socket, because a worker gets the callers of the whole app. A
    client device cannot call it.

    Args:
        capacity (int | Unset):  Default: 4.
        active (int | Unset):
        handles (str | Unset):  Example: call,message.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            capacity=capacity,
            active=active,
            handles=handles,
        )
    ).parsed
