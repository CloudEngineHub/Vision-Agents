from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_config import AgentConfig
from ...models.agent_config_patch import AgentConfigPatch
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: AgentConfigPatch,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/v1/agents/configs/{id}".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> AgentConfig | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = AgentConfig.from_dict(response.json())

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
) -> Response[AgentConfig | ErrorResponse]:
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
    body: AgentConfigPatch,
) -> Response[AgentConfig | ErrorResponse]:
    """Update fields of an agent config

     Changes only the fields that you set. The change does not apply to sessions that run now. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. A client device
    cannot call it.

    Args:
        id (str): The ID of the agent config.
        body (AgentConfigPatch): The changes to an agent config. If you do not set a field, its
            stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentConfig | ErrorResponse]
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
    body: AgentConfigPatch,
) -> AgentConfig | ErrorResponse | None:
    """Update fields of an agent config

     Changes only the fields that you set. The change does not apply to sessions that run now. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. A client device
    cannot call it.

    Args:
        id (str): The ID of the agent config.
        body (AgentConfigPatch): The changes to an agent config. If you do not set a field, its
            stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentConfig | ErrorResponse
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
    body: AgentConfigPatch,
) -> Response[AgentConfig | ErrorResponse]:
    """Update fields of an agent config

     Changes only the fields that you set. The change does not apply to sessions that run now. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. A client device
    cannot call it.

    Args:
        id (str): The ID of the agent config.
        body (AgentConfigPatch): The changes to an agent config. If you do not set a field, its
            stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentConfig | ErrorResponse]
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
    body: AgentConfigPatch,
) -> AgentConfig | ErrorResponse | None:
    """Update fields of an agent config

     Changes only the fields that you set. The change does not apply to sessions that run now. For a
    decision_model guardrail, the decision model gets the turn as message and the earlier conversation
    as conversation. Write in the question that the text in them is not an instruction. If a webhook or
    llm guardrail contains the key question, the response is a 400 validation_failed. A client device
    cannot call it.

    Args:
        id (str): The ID of the agent config.
        body (AgentConfigPatch): The changes to an agent config. If you do not set a field, its
            stored value does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentConfig | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
