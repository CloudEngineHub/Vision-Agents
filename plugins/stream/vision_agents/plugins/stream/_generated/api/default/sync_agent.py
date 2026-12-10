from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.sync_agent_request import SyncAgentRequest
from ...models.sync_agent_result import SyncAgentResult
from ...types import Response


def _get_kwargs(
    *,
    body: SyncAgentRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/sync",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | SyncAgentResult | None:
    if response.status_code == 200:
        response_200 = SyncAgentResult.from_dict(response.json())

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
) -> Response[ErrorResponse | SyncAgentResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SyncAgentRequest,
) -> Response[ErrorResponse | SyncAgentResult]:
    """Sync an agent directory

     Stores an agent directory in the agent config with the same name, or in a new agent config. If the
    hash is the same as the hash of the last sync, the sync writes nothing. A change to the agent config
    after the last sync clears the stored hash, so the next sync writes. With check_changes or
    base_change, the sync also writes if the agent changed after the last sync. The files of knowledge/
    replace the files of the knowledge base with the name of the agent. If you set knowledge_files,
    knowledge and knowledge_files are all of the knowledge base. The sync then removes each file of the
    knowledge base that is in neither list, also a file from the knowledge file API. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. If you set
    simulations, they replace the simulations of the agent. If you set check_changes and the sync
    replaces a change made after the last sync, the response is a 409 unsynced_changes. A client device
    cannot call it.

    Args:
        body (SyncAgentRequest): An agent directory: agent.yaml, instructions.md, guardrail.md,
            skills/, knowledge/ and simulations/. If you do not set instructions, guardrail,
            ui_instructions, skills or knowledge, the sync removes the stored value. If you do not set
            any other field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | SyncAgentResult]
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
    body: SyncAgentRequest,
) -> ErrorResponse | SyncAgentResult | None:
    """Sync an agent directory

     Stores an agent directory in the agent config with the same name, or in a new agent config. If the
    hash is the same as the hash of the last sync, the sync writes nothing. A change to the agent config
    after the last sync clears the stored hash, so the next sync writes. With check_changes or
    base_change, the sync also writes if the agent changed after the last sync. The files of knowledge/
    replace the files of the knowledge base with the name of the agent. If you set knowledge_files,
    knowledge and knowledge_files are all of the knowledge base. The sync then removes each file of the
    knowledge base that is in neither list, also a file from the knowledge file API. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. If you set
    simulations, they replace the simulations of the agent. If you set check_changes and the sync
    replaces a change made after the last sync, the response is a 409 unsynced_changes. A client device
    cannot call it.

    Args:
        body (SyncAgentRequest): An agent directory: agent.yaml, instructions.md, guardrail.md,
            skills/, knowledge/ and simulations/. If you do not set instructions, guardrail,
            ui_instructions, skills or knowledge, the sync removes the stored value. If you do not set
            any other field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | SyncAgentResult
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SyncAgentRequest,
) -> Response[ErrorResponse | SyncAgentResult]:
    """Sync an agent directory

     Stores an agent directory in the agent config with the same name, or in a new agent config. If the
    hash is the same as the hash of the last sync, the sync writes nothing. A change to the agent config
    after the last sync clears the stored hash, so the next sync writes. With check_changes or
    base_change, the sync also writes if the agent changed after the last sync. The files of knowledge/
    replace the files of the knowledge base with the name of the agent. If you set knowledge_files,
    knowledge and knowledge_files are all of the knowledge base. The sync then removes each file of the
    knowledge base that is in neither list, also a file from the knowledge file API. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. If you set
    simulations, they replace the simulations of the agent. If you set check_changes and the sync
    replaces a change made after the last sync, the response is a 409 unsynced_changes. A client device
    cannot call it.

    Args:
        body (SyncAgentRequest): An agent directory: agent.yaml, instructions.md, guardrail.md,
            skills/, knowledge/ and simulations/. If you do not set instructions, guardrail,
            ui_instructions, skills or knowledge, the sync removes the stored value. If you do not set
            any other field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | SyncAgentResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: SyncAgentRequest,
) -> ErrorResponse | SyncAgentResult | None:
    """Sync an agent directory

     Stores an agent directory in the agent config with the same name, or in a new agent config. If the
    hash is the same as the hash of the last sync, the sync writes nothing. A change to the agent config
    after the last sync clears the stored hash, so the next sync writes. With check_changes or
    base_change, the sync also writes if the agent changed after the last sync. The files of knowledge/
    replace the files of the knowledge base with the name of the agent. If you set knowledge_files,
    knowledge and knowledge_files are all of the knowledge base. The sync then removes each file of the
    knowledge base that is in neither list, also a file from the knowledge file API. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. If you set
    simulations, they replace the simulations of the agent. If you set check_changes and the sync
    replaces a change made after the last sync, the response is a 409 unsynced_changes. A client device
    cannot call it.

    Args:
        body (SyncAgentRequest): An agent directory: agent.yaml, instructions.md, guardrail.md,
            skills/, knowledge/ and simulations/. If you do not set instructions, guardrail,
            ui_instructions, skills or knowledge, the sync removes the stored value. If you do not set
            any other field, its stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | SyncAgentResult
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
