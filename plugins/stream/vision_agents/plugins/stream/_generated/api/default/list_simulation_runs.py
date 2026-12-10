from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.list_simulation_runs_state import ListSimulationRunsState
from ...models.simulation_run import SimulationRun
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    simulation_id: str | Unset = UNSET,
    state: ListSimulationRunsState | Unset = UNSET,
    limit: int | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["simulation_id"] = simulation_id

    json_state: str | Unset = UNSET
    if not isinstance(state, Unset):
        json_state = state.value

    params["state"] = json_state

    params["limit"] = limit

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/simulation-runs",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[SimulationRun] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = SimulationRun.from_dict(response_200_item_data)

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
) -> Response[ErrorResponse | list[SimulationRun]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    simulation_id: str | Unset = UNSET,
    state: ListSimulationRunsState | Unset = UNSET,
    limit: int | Unset = UNSET,
) -> Response[ErrorResponse | list[SimulationRun]]:
    """List the simulation runs

     Lists the simulation runs of the customer, the newest first, without their conversations. A client
    device cannot call it.

    Args:
        simulation_id (str | Unset): The ID of a simulation. If you set it, the list has only the
            runs of this simulation.
        state (ListSimulationRunsState | Unset): If you set it, the list has only the runs in this
            state.
        limit (int | Unset): The maximum number of runs in the list. Defaults to 50.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[SimulationRun]]
    """

    kwargs = _get_kwargs(
        simulation_id=simulation_id,
        state=state,
        limit=limit,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    simulation_id: str | Unset = UNSET,
    state: ListSimulationRunsState | Unset = UNSET,
    limit: int | Unset = UNSET,
) -> ErrorResponse | list[SimulationRun] | None:
    """List the simulation runs

     Lists the simulation runs of the customer, the newest first, without their conversations. A client
    device cannot call it.

    Args:
        simulation_id (str | Unset): The ID of a simulation. If you set it, the list has only the
            runs of this simulation.
        state (ListSimulationRunsState | Unset): If you set it, the list has only the runs in this
            state.
        limit (int | Unset): The maximum number of runs in the list. Defaults to 50.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[SimulationRun]
    """

    return sync_detailed(
        client=client,
        simulation_id=simulation_id,
        state=state,
        limit=limit,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    simulation_id: str | Unset = UNSET,
    state: ListSimulationRunsState | Unset = UNSET,
    limit: int | Unset = UNSET,
) -> Response[ErrorResponse | list[SimulationRun]]:
    """List the simulation runs

     Lists the simulation runs of the customer, the newest first, without their conversations. A client
    device cannot call it.

    Args:
        simulation_id (str | Unset): The ID of a simulation. If you set it, the list has only the
            runs of this simulation.
        state (ListSimulationRunsState | Unset): If you set it, the list has only the runs in this
            state.
        limit (int | Unset): The maximum number of runs in the list. Defaults to 50.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[SimulationRun]]
    """

    kwargs = _get_kwargs(
        simulation_id=simulation_id,
        state=state,
        limit=limit,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    simulation_id: str | Unset = UNSET,
    state: ListSimulationRunsState | Unset = UNSET,
    limit: int | Unset = UNSET,
) -> ErrorResponse | list[SimulationRun] | None:
    """List the simulation runs

     Lists the simulation runs of the customer, the newest first, without their conversations. A client
    device cannot call it.

    Args:
        simulation_id (str | Unset): The ID of a simulation. If you set it, the list has only the
            runs of this simulation.
        state (ListSimulationRunsState | Unset): If you set it, the list has only the runs in this
            state.
        limit (int | Unset): The maximum number of runs in the list. Defaults to 50.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[SimulationRun]
    """

    return (
        await asyncio_detailed(
            client=client,
            simulation_id=simulation_id,
            state=state,
            limit=limit,
        )
    ).parsed
