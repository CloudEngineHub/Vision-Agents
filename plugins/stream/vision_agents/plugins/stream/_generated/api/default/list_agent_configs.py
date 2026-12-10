from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_config import AgentConfig
from ...models.agent_role import AgentRole
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    name: str | Unset = UNSET,
    role: AgentRole | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["name"] = name

    json_role: str | Unset = UNSET
    if not isinstance(role, Unset):
        json_role = role.value

    params["role"] = json_role

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/configs",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[AgentConfig] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = AgentConfig.from_dict(response_200_item_data)

            response_200.append(response_200_item)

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

    if response.status_code == 503:
        response_503 = ErrorResponse.from_dict(response.json())

        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ErrorResponse | list[AgentConfig]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    name: str | Unset = UNSET,
    role: AgentRole | Unset = UNSET,
) -> Response[ErrorResponse | list[AgentConfig]]:
    """List the agent configs

     Lists your agent configs, newest first. Use name or role to find one config. A client device cannot
    call it.

    Args:
        name (str | Unset): The name of the agent config to find. If you set it, the list has one
            config or none.
        role (AgentRole | Unset): The role of the agent in the app. agent_moderator is the
            moderator agent of the app, which reviews flagged messages. An app can have only one live
            agent with a given role. A test copy (tagged draft_of) can have the role of the agent that
            it copies. If you do not set it in an update or a sync, the stored role does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[AgentConfig]]
    """

    kwargs = _get_kwargs(
        name=name,
        role=role,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    name: str | Unset = UNSET,
    role: AgentRole | Unset = UNSET,
) -> ErrorResponse | list[AgentConfig] | None:
    """List the agent configs

     Lists your agent configs, newest first. Use name or role to find one config. A client device cannot
    call it.

    Args:
        name (str | Unset): The name of the agent config to find. If you set it, the list has one
            config or none.
        role (AgentRole | Unset): The role of the agent in the app. agent_moderator is the
            moderator agent of the app, which reviews flagged messages. An app can have only one live
            agent with a given role. A test copy (tagged draft_of) can have the role of the agent that
            it copies. If you do not set it in an update or a sync, the stored role does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[AgentConfig]
    """

    return sync_detailed(
        client=client,
        name=name,
        role=role,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    name: str | Unset = UNSET,
    role: AgentRole | Unset = UNSET,
) -> Response[ErrorResponse | list[AgentConfig]]:
    """List the agent configs

     Lists your agent configs, newest first. Use name or role to find one config. A client device cannot
    call it.

    Args:
        name (str | Unset): The name of the agent config to find. If you set it, the list has one
            config or none.
        role (AgentRole | Unset): The role of the agent in the app. agent_moderator is the
            moderator agent of the app, which reviews flagged messages. An app can have only one live
            agent with a given role. A test copy (tagged draft_of) can have the role of the agent that
            it copies. If you do not set it in an update or a sync, the stored role does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[AgentConfig]]
    """

    kwargs = _get_kwargs(
        name=name,
        role=role,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    name: str | Unset = UNSET,
    role: AgentRole | Unset = UNSET,
) -> ErrorResponse | list[AgentConfig] | None:
    """List the agent configs

     Lists your agent configs, newest first. Use name or role to find one config. A client device cannot
    call it.

    Args:
        name (str | Unset): The name of the agent config to find. If you set it, the list has one
            config or none.
        role (AgentRole | Unset): The role of the agent in the app. agent_moderator is the
            moderator agent of the app, which reviews flagged messages. An app can have only one live
            agent with a given role. A test copy (tagged draft_of) can have the role of the agent that
            it copies. If you do not set it in an update or a sync, the stored role does not change.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[AgentConfig]
    """

    return (
        await asyncio_detailed(
            client=client,
            name=name,
            role=role,
        )
    ).parsed
