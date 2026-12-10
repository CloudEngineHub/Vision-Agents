from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_changes import AgentChanges
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/configs/{id}/changes".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> AgentChanges | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = AgentChanges.from_dict(response.json())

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
) -> Response[AgentChanges | ErrorResponse]:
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
) -> Response[AgentChanges | ErrorResponse]:
    """List the changes after the last sync

     Lists the changes to an agent config, its skills and its knowledge after the last sync of its
    directory, newest first. A sync with check_changes fails with a 409 unsynced_changes if it would
    replace one of these changes. To continue, sync again with base_change set to last_change. If the
    agent config does not exist, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the agent config.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentChanges | ErrorResponse]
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
) -> AgentChanges | ErrorResponse | None:
    """List the changes after the last sync

     Lists the changes to an agent config, its skills and its knowledge after the last sync of its
    directory, newest first. A sync with check_changes fails with a 409 unsynced_changes if it would
    replace one of these changes. To continue, sync again with base_change set to last_change. If the
    agent config does not exist, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the agent config.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentChanges | ErrorResponse
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[AgentChanges | ErrorResponse]:
    """List the changes after the last sync

     Lists the changes to an agent config, its skills and its knowledge after the last sync of its
    directory, newest first. A sync with check_changes fails with a 409 unsynced_changes if it would
    replace one of these changes. To continue, sync again with base_change set to last_change. If the
    agent config does not exist, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the agent config.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentChanges | ErrorResponse]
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
) -> AgentChanges | ErrorResponse | None:
    """List the changes after the last sync

     Lists the changes to an agent config, its skills and its knowledge after the last sync of its
    directory, newest first. A sync with check_changes fails with a 409 unsynced_changes if it would
    replace one of these changes. To continue, sync again with base_change set to last_change. If the
    agent config does not exist, the response is a 404. A client device cannot call it.

    Args:
        id (str): The ID of the agent config.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentChanges | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
