from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_run_request import CreateRunRequest
from ...models.error_response import ErrorResponse
from ...models.run import Run
from ...types import Response


def _get_kwargs(
    *,
    body: CreateRunRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/runs",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | Run | None:
    if response.status_code == 200:
        response_200 = Run.from_dict(response.json())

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

    if response.status_code == 429:
        response_429 = ErrorResponse.from_dict(response.json())

        return response_429

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if response.status_code == 503:
        response_503 = ErrorResponse.from_dict(response.json())

        return response_503

    if response.status_code == 504:
        response_504 = ErrorResponse.from_dict(response.json())

        return response_504

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ErrorResponse | Run]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateRunRequest,
) -> Response[ErrorResponse | Run]:
    """Run an agent on one input

     Runs an agent config on one input as an incognito text session and waits until the agent has nothing
    more to do. The response is the last text of the agent. The session ends with the request. The
    router gives the input to the agent as JSON data. An agent config with the role agent_moderator also
    gets the answer format of the chat review. The router downloads each image URL before the run
    starts. If the router cannot use an image, the response is a 400 image_unavailable. If the agent
    config cannot start a session or cannot use the images, the response is a 400 invalid_config. If the
    prompt_injection screen finds a prompt injection, the response is a 400 prompt_injection. If the app
    has the maximum number of runs in progress, the response is a 429 concurrency_limited with Retry-
    After. If the model fails or does not answer, the response is a 503 model_failed. If the run does
    not end before its timeout, the response is a 504. A client device cannot call it.

    Args:
        body (CreateRunRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Run]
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
    body: CreateRunRequest,
) -> ErrorResponse | Run | None:
    """Run an agent on one input

     Runs an agent config on one input as an incognito text session and waits until the agent has nothing
    more to do. The response is the last text of the agent. The session ends with the request. The
    router gives the input to the agent as JSON data. An agent config with the role agent_moderator also
    gets the answer format of the chat review. The router downloads each image URL before the run
    starts. If the router cannot use an image, the response is a 400 image_unavailable. If the agent
    config cannot start a session or cannot use the images, the response is a 400 invalid_config. If the
    prompt_injection screen finds a prompt injection, the response is a 400 prompt_injection. If the app
    has the maximum number of runs in progress, the response is a 429 concurrency_limited with Retry-
    After. If the model fails or does not answer, the response is a 503 model_failed. If the run does
    not end before its timeout, the response is a 504. A client device cannot call it.

    Args:
        body (CreateRunRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Run
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateRunRequest,
) -> Response[ErrorResponse | Run]:
    """Run an agent on one input

     Runs an agent config on one input as an incognito text session and waits until the agent has nothing
    more to do. The response is the last text of the agent. The session ends with the request. The
    router gives the input to the agent as JSON data. An agent config with the role agent_moderator also
    gets the answer format of the chat review. The router downloads each image URL before the run
    starts. If the router cannot use an image, the response is a 400 image_unavailable. If the agent
    config cannot start a session or cannot use the images, the response is a 400 invalid_config. If the
    prompt_injection screen finds a prompt injection, the response is a 400 prompt_injection. If the app
    has the maximum number of runs in progress, the response is a 429 concurrency_limited with Retry-
    After. If the model fails or does not answer, the response is a 503 model_failed. If the run does
    not end before its timeout, the response is a 504. A client device cannot call it.

    Args:
        body (CreateRunRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Run]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: CreateRunRequest,
) -> ErrorResponse | Run | None:
    """Run an agent on one input

     Runs an agent config on one input as an incognito text session and waits until the agent has nothing
    more to do. The response is the last text of the agent. The session ends with the request. The
    router gives the input to the agent as JSON data. An agent config with the role agent_moderator also
    gets the answer format of the chat review. The router downloads each image URL before the run
    starts. If the router cannot use an image, the response is a 400 image_unavailable. If the agent
    config cannot start a session or cannot use the images, the response is a 400 invalid_config. If the
    prompt_injection screen finds a prompt injection, the response is a 400 prompt_injection. If the app
    has the maximum number of runs in progress, the response is a 429 concurrency_limited with Retry-
    After. If the model fails or does not answer, the response is a 503 model_failed. If the run does
    not end before its timeout, the response is a 504. A client device cannot call it.

    Args:
        body (CreateRunRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Run
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
