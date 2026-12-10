from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.timeline_entry import TimelineEntry
from ...types import Response


def _get_kwargs(
    id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/agents/calls/{id}/timeline".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[TimelineEntry] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = TimelineEntry.from_dict(response_200_item_data)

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
) -> Response[ErrorResponse | list[TimelineEntry]]:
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
) -> Response[ErrorResponse | list[TimelineEntry]]:
    """Get the timeline of a call

     Returns each turn of the call with what was said and its latencies: the time to the start of the
    answer, the speech time of the agent, and whether the caller talked over the answer. The router
    stores the turns for one hour. GET /v1/turns/stats has their percentiles. A floor check made while
    the agent talked is in the turn of the reply that the agent said. A floor check made with the floor
    free is in the turn that it selects. If it selects none, it is in the first turn that started after
    it. The router drops the ruling of a floor check about words that changed, and its acted is false.
    While the agent talks, the router also drops a ruling on only the echo of the agent or a quiet
    sound. Then acted is false, and the agent continues to talk. The options of a floor check are absent
    if the server of the model does not send the probabilities. A model request that ends with cancelled
    is not a failure of the provider, and its tokens are billed. A superseded flow decision and the
    slower attempt of a hedged request also end with cancelled. If the first attempt of a hedged request
    sent no output before the other attempt answered, it ends with timeout. A client device cannot call
    it.

    Args:
        id (str): The ID of the call.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[TimelineEntry]]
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
) -> ErrorResponse | list[TimelineEntry] | None:
    """Get the timeline of a call

     Returns each turn of the call with what was said and its latencies: the time to the start of the
    answer, the speech time of the agent, and whether the caller talked over the answer. The router
    stores the turns for one hour. GET /v1/turns/stats has their percentiles. A floor check made while
    the agent talked is in the turn of the reply that the agent said. A floor check made with the floor
    free is in the turn that it selects. If it selects none, it is in the first turn that started after
    it. The router drops the ruling of a floor check about words that changed, and its acted is false.
    While the agent talks, the router also drops a ruling on only the echo of the agent or a quiet
    sound. Then acted is false, and the agent continues to talk. The options of a floor check are absent
    if the server of the model does not send the probabilities. A model request that ends with cancelled
    is not a failure of the provider, and its tokens are billed. A superseded flow decision and the
    slower attempt of a hedged request also end with cancelled. If the first attempt of a hedged request
    sent no output before the other attempt answered, it ends with timeout. A client device cannot call
    it.

    Args:
        id (str): The ID of the call.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[TimelineEntry]
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | list[TimelineEntry]]:
    """Get the timeline of a call

     Returns each turn of the call with what was said and its latencies: the time to the start of the
    answer, the speech time of the agent, and whether the caller talked over the answer. The router
    stores the turns for one hour. GET /v1/turns/stats has their percentiles. A floor check made while
    the agent talked is in the turn of the reply that the agent said. A floor check made with the floor
    free is in the turn that it selects. If it selects none, it is in the first turn that started after
    it. The router drops the ruling of a floor check about words that changed, and its acted is false.
    While the agent talks, the router also drops a ruling on only the echo of the agent or a quiet
    sound. Then acted is false, and the agent continues to talk. The options of a floor check are absent
    if the server of the model does not send the probabilities. A model request that ends with cancelled
    is not a failure of the provider, and its tokens are billed. A superseded flow decision and the
    slower attempt of a hedged request also end with cancelled. If the first attempt of a hedged request
    sent no output before the other attempt answered, it ends with timeout. A client device cannot call
    it.

    Args:
        id (str): The ID of the call.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[TimelineEntry]]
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
) -> ErrorResponse | list[TimelineEntry] | None:
    """Get the timeline of a call

     Returns each turn of the call with what was said and its latencies: the time to the start of the
    answer, the speech time of the agent, and whether the caller talked over the answer. The router
    stores the turns for one hour. GET /v1/turns/stats has their percentiles. A floor check made while
    the agent talked is in the turn of the reply that the agent said. A floor check made with the floor
    free is in the turn that it selects. If it selects none, it is in the first turn that started after
    it. The router drops the ruling of a floor check about words that changed, and its acted is false.
    While the agent talks, the router also drops a ruling on only the echo of the agent or a quiet
    sound. Then acted is false, and the agent continues to talk. The options of a floor check are absent
    if the server of the model does not send the probabilities. A model request that ends with cancelled
    is not a failure of the provider, and its tokens are billed. A superseded flow decision and the
    slower attempt of a hedged request also end with cancelled. If the first attempt of a hedged request
    sent no output before the other attempt answered, it ends with timeout. A client device cannot call
    it.

    Args:
        id (str): The ID of the call.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[TimelineEntry]
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
