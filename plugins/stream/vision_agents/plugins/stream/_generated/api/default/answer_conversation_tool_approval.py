from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.tool_approval_answer import ToolApprovalAnswer
from ...types import Response


def _get_kwargs(
    cid: str,
    *,
    body: ToolApprovalAnswer,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/conversations/{cid}/tool_approvals".format(
            cid=quote(str(cid), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 204:
        response_204 = cast(Any, None)
        return response_204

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
) -> Response[Any | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    cid: str,
    *,
    client: AuthenticatedClient | Client,
    body: ToolApprovalAnswer,
) -> Response[Any | ErrorResponse]:
    """Answer a call waiting for a person's approval

     Allows or declines a connector call whose binding sets `require_approval`. The router keeps the call
    in the `awaiting_approval` state on its `ai_tool_call` step. The step is in the channel of the
    conversation. The `tool_approval` frame on the session socket does the same.

    The `target_user_id` of the step is the person who can answer. Usually this person is the user of
    the session. A channel can be of a type in `chat_channels`. In such a channel, the person who wrote
    the message is the target. That person uses their own user token. That person must be a member of
    the channel. The backend of the app can answer each call.

    If the answer allows the call, the router sends the call. If the answer declines the call, the
    router does not send it. The router tells the model that the call was declined.

    In such a channel, the router opens a session for the message. The writer can answer for two
    minutes. After two minutes the router closes the session and stops the call.

    If the call waits for another person, the router answers 403. If no call waits for this approval,
    the router answers 409 `conflict`. The router gives the same answer for a call that is answered or
    stopped. It gives the same answer when the caller is not a member of the channel.

    Args:
        cid (str): The conversation's channel, type:id.
        body (ToolApprovalAnswer): A person's answer to a connector call waiting for their
            approval. An unknown field is refused rather than ignored.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        cid=cid,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    cid: str,
    *,
    client: AuthenticatedClient | Client,
    body: ToolApprovalAnswer,
) -> Any | ErrorResponse | None:
    """Answer a call waiting for a person's approval

     Allows or declines a connector call whose binding sets `require_approval`. The router keeps the call
    in the `awaiting_approval` state on its `ai_tool_call` step. The step is in the channel of the
    conversation. The `tool_approval` frame on the session socket does the same.

    The `target_user_id` of the step is the person who can answer. Usually this person is the user of
    the session. A channel can be of a type in `chat_channels`. In such a channel, the person who wrote
    the message is the target. That person uses their own user token. That person must be a member of
    the channel. The backend of the app can answer each call.

    If the answer allows the call, the router sends the call. If the answer declines the call, the
    router does not send it. The router tells the model that the call was declined.

    In such a channel, the router opens a session for the message. The writer can answer for two
    minutes. After two minutes the router closes the session and stops the call.

    If the call waits for another person, the router answers 403. If no call waits for this approval,
    the router answers 409 `conflict`. The router gives the same answer for a call that is answered or
    stopped. It gives the same answer when the caller is not a member of the channel.

    Args:
        cid (str): The conversation's channel, type:id.
        body (ToolApprovalAnswer): A person's answer to a connector call waiting for their
            approval. An unknown field is refused rather than ignored.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        cid=cid,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    cid: str,
    *,
    client: AuthenticatedClient | Client,
    body: ToolApprovalAnswer,
) -> Response[Any | ErrorResponse]:
    """Answer a call waiting for a person's approval

     Allows or declines a connector call whose binding sets `require_approval`. The router keeps the call
    in the `awaiting_approval` state on its `ai_tool_call` step. The step is in the channel of the
    conversation. The `tool_approval` frame on the session socket does the same.

    The `target_user_id` of the step is the person who can answer. Usually this person is the user of
    the session. A channel can be of a type in `chat_channels`. In such a channel, the person who wrote
    the message is the target. That person uses their own user token. That person must be a member of
    the channel. The backend of the app can answer each call.

    If the answer allows the call, the router sends the call. If the answer declines the call, the
    router does not send it. The router tells the model that the call was declined.

    In such a channel, the router opens a session for the message. The writer can answer for two
    minutes. After two minutes the router closes the session and stops the call.

    If the call waits for another person, the router answers 403. If no call waits for this approval,
    the router answers 409 `conflict`. The router gives the same answer for a call that is answered or
    stopped. It gives the same answer when the caller is not a member of the channel.

    Args:
        cid (str): The conversation's channel, type:id.
        body (ToolApprovalAnswer): A person's answer to a connector call waiting for their
            approval. An unknown field is refused rather than ignored.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        cid=cid,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    cid: str,
    *,
    client: AuthenticatedClient | Client,
    body: ToolApprovalAnswer,
) -> Any | ErrorResponse | None:
    """Answer a call waiting for a person's approval

     Allows or declines a connector call whose binding sets `require_approval`. The router keeps the call
    in the `awaiting_approval` state on its `ai_tool_call` step. The step is in the channel of the
    conversation. The `tool_approval` frame on the session socket does the same.

    The `target_user_id` of the step is the person who can answer. Usually this person is the user of
    the session. A channel can be of a type in `chat_channels`. In such a channel, the person who wrote
    the message is the target. That person uses their own user token. That person must be a member of
    the channel. The backend of the app can answer each call.

    If the answer allows the call, the router sends the call. If the answer declines the call, the
    router does not send it. The router tells the model that the call was declined.

    In such a channel, the router opens a session for the message. The writer can answer for two
    minutes. After two minutes the router closes the session and stops the call.

    If the call waits for another person, the router answers 403. If no call waits for this approval,
    the router answers 409 `conflict`. The router gives the same answer for a call that is answered or
    stopped. It gives the same answer when the caller is not a member of the channel.

    Args:
        cid (str): The conversation's channel, type:id.
        body (ToolApprovalAnswer): A person's answer to a connector call waiting for their
            approval. An unknown field is refused rather than ignored.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            cid=cid,
            client=client,
            body=body,
        )
    ).parsed
