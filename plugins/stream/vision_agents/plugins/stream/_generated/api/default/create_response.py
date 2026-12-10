from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_response import AgentResponse
from ...models.create_response_request import CreateResponseRequest
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: CreateResponseRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/sessions/{id}/responses".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> AgentResponse | ErrorResponse | None:
    if response.status_code == 202:
        response_202 = AgentResponse.from_dict(response.json())

        return response_202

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
) -> Response[AgentResponse | ErrorResponse]:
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
    body: CreateResponseRequest,
) -> Response[AgentResponse | ErrorResponse]:
    """Create a response

     Sends a question to the agent and starts a turn. The response returns when the turn starts. Use its
    ID to get the items of the turn. The ID is empty if the request is a retry of a request_id. In a
    session in Stream Chat, images must be data URIs if you set request_id or if text is empty. The list
    of images must then have 8 items or fewer. If you set audio, the router transcribes the voice note
    before the turn starts. A file in files must have 100 pages or fewer. All files of a conversation
    must have 120,000 characters of text or fewer. For an LLM with a small context window, the limit is
    lower. A speech-to-speech session, a session in a thread and a session that a dispatch worker opened
    cannot read files: the response is a 400 invalid_request. If a client device sets files and does not
    have the turn.files permission, the response is a 403. If you set replaces, the operation
    regenerates or edits an earlier response of a conversation in Stream Chat. Stream Chat then hides
    the later messages, and the router stores them as a branch. If the conversation has the maximum
    number of branches, the response is a 409 branch_limit_reached. A client device can call it.

    Args:
        id (str): The ID of the session.
        body (CreateResponseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentResponse | ErrorResponse]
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
    body: CreateResponseRequest,
) -> AgentResponse | ErrorResponse | None:
    """Create a response

     Sends a question to the agent and starts a turn. The response returns when the turn starts. Use its
    ID to get the items of the turn. The ID is empty if the request is a retry of a request_id. In a
    session in Stream Chat, images must be data URIs if you set request_id or if text is empty. The list
    of images must then have 8 items or fewer. If you set audio, the router transcribes the voice note
    before the turn starts. A file in files must have 100 pages or fewer. All files of a conversation
    must have 120,000 characters of text or fewer. For an LLM with a small context window, the limit is
    lower. A speech-to-speech session, a session in a thread and a session that a dispatch worker opened
    cannot read files: the response is a 400 invalid_request. If a client device sets files and does not
    have the turn.files permission, the response is a 403. If you set replaces, the operation
    regenerates or edits an earlier response of a conversation in Stream Chat. Stream Chat then hides
    the later messages, and the router stores them as a branch. If the conversation has the maximum
    number of branches, the response is a 409 branch_limit_reached. A client device can call it.

    Args:
        id (str): The ID of the session.
        body (CreateResponseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentResponse | ErrorResponse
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
    body: CreateResponseRequest,
) -> Response[AgentResponse | ErrorResponse]:
    """Create a response

     Sends a question to the agent and starts a turn. The response returns when the turn starts. Use its
    ID to get the items of the turn. The ID is empty if the request is a retry of a request_id. In a
    session in Stream Chat, images must be data URIs if you set request_id or if text is empty. The list
    of images must then have 8 items or fewer. If you set audio, the router transcribes the voice note
    before the turn starts. A file in files must have 100 pages or fewer. All files of a conversation
    must have 120,000 characters of text or fewer. For an LLM with a small context window, the limit is
    lower. A speech-to-speech session, a session in a thread and a session that a dispatch worker opened
    cannot read files: the response is a 400 invalid_request. If a client device sets files and does not
    have the turn.files permission, the response is a 403. If you set replaces, the operation
    regenerates or edits an earlier response of a conversation in Stream Chat. Stream Chat then hides
    the later messages, and the router stores them as a branch. If the conversation has the maximum
    number of branches, the response is a 409 branch_limit_reached. A client device can call it.

    Args:
        id (str): The ID of the session.
        body (CreateResponseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentResponse | ErrorResponse]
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
    body: CreateResponseRequest,
) -> AgentResponse | ErrorResponse | None:
    """Create a response

     Sends a question to the agent and starts a turn. The response returns when the turn starts. Use its
    ID to get the items of the turn. The ID is empty if the request is a retry of a request_id. In a
    session in Stream Chat, images must be data URIs if you set request_id or if text is empty. The list
    of images must then have 8 items or fewer. If you set audio, the router transcribes the voice note
    before the turn starts. A file in files must have 100 pages or fewer. All files of a conversation
    must have 120,000 characters of text or fewer. For an LLM with a small context window, the limit is
    lower. A speech-to-speech session, a session in a thread and a session that a dispatch worker opened
    cannot read files: the response is a 400 invalid_request. If a client device sets files and does not
    have the turn.files permission, the response is a 403. If you set replaces, the operation
    regenerates or edits an earlier response of a conversation in Stream Chat. Stream Chat then hides
    the later messages, and the router stores them as a branch. If the conversation has the maximum
    number of branches, the response is a 409 branch_limit_reached. A client device can call it.

    Args:
        id (str): The ID of the session.
        body (CreateResponseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentResponse | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
