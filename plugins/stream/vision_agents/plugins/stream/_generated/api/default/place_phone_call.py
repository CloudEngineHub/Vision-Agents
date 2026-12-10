from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.place_call_request import PlaceCallRequest
from ...models.placed_call import PlacedCall
from ...types import Response


def _get_kwargs(
    *,
    body: PlaceCallRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/phone/calls",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | PlacedCall | None:
    if response.status_code == 202:
        response_202 = PlacedCall.from_dict(response.json())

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
) -> Response[ErrorResponse | PlacedCall]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: PlaceCallRequest,
) -> Response[ErrorResponse | PlacedCall]:
    """Place a phone call

     Places an outbound call from one of your phone numbers. The vendor calls the person and connects the
    answered call to the Stream call of the session. If the router refuses to call the number, the
    response is a 403 with the code call_refused. An example is the number of a person who opted out. If
    a sandboxed app used all its call minutes for the day, the response is a 403 with the code
    sandbox_minutes_reached. If the vendor did not confirm the call, the response is a 503 with the code
    call_not_confirmed. The call can still ring. Do not place it again at once. If the call of the
    session already has other custom data, the response is a 400, and the phone does not ring. If the
    call fails after the router sets custom, the router does not remove the data from the Stream call.
    Then retry with the same custom data or with a new session. If the agent has not joined the call 10
    seconds after the answer (the default), the router ends the call. With detect_voicemail, the vendor
    can give no result 40 seconds after the answer. If the person also said nothing to the agent, the
    router handles the call as a machine. A client device cannot call it.

    Args:
        body (PlaceCallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | PlacedCall]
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
    body: PlaceCallRequest,
) -> ErrorResponse | PlacedCall | None:
    """Place a phone call

     Places an outbound call from one of your phone numbers. The vendor calls the person and connects the
    answered call to the Stream call of the session. If the router refuses to call the number, the
    response is a 403 with the code call_refused. An example is the number of a person who opted out. If
    a sandboxed app used all its call minutes for the day, the response is a 403 with the code
    sandbox_minutes_reached. If the vendor did not confirm the call, the response is a 503 with the code
    call_not_confirmed. The call can still ring. Do not place it again at once. If the call of the
    session already has other custom data, the response is a 400, and the phone does not ring. If the
    call fails after the router sets custom, the router does not remove the data from the Stream call.
    Then retry with the same custom data or with a new session. If the agent has not joined the call 10
    seconds after the answer (the default), the router ends the call. With detect_voicemail, the vendor
    can give no result 40 seconds after the answer. If the person also said nothing to the agent, the
    router handles the call as a machine. A client device cannot call it.

    Args:
        body (PlaceCallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | PlacedCall
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: PlaceCallRequest,
) -> Response[ErrorResponse | PlacedCall]:
    """Place a phone call

     Places an outbound call from one of your phone numbers. The vendor calls the person and connects the
    answered call to the Stream call of the session. If the router refuses to call the number, the
    response is a 403 with the code call_refused. An example is the number of a person who opted out. If
    a sandboxed app used all its call minutes for the day, the response is a 403 with the code
    sandbox_minutes_reached. If the vendor did not confirm the call, the response is a 503 with the code
    call_not_confirmed. The call can still ring. Do not place it again at once. If the call of the
    session already has other custom data, the response is a 400, and the phone does not ring. If the
    call fails after the router sets custom, the router does not remove the data from the Stream call.
    Then retry with the same custom data or with a new session. If the agent has not joined the call 10
    seconds after the answer (the default), the router ends the call. With detect_voicemail, the vendor
    can give no result 40 seconds after the answer. If the person also said nothing to the agent, the
    router handles the call as a machine. A client device cannot call it.

    Args:
        body (PlaceCallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | PlacedCall]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: PlaceCallRequest,
) -> ErrorResponse | PlacedCall | None:
    """Place a phone call

     Places an outbound call from one of your phone numbers. The vendor calls the person and connects the
    answered call to the Stream call of the session. If the router refuses to call the number, the
    response is a 403 with the code call_refused. An example is the number of a person who opted out. If
    a sandboxed app used all its call minutes for the day, the response is a 403 with the code
    sandbox_minutes_reached. If the vendor did not confirm the call, the response is a 503 with the code
    call_not_confirmed. The call can still ring. Do not place it again at once. If the call of the
    session already has other custom data, the response is a 400, and the phone does not ring. If the
    call fails after the router sets custom, the router does not remove the data from the Stream call.
    Then retry with the same custom data or with a new session. If the agent has not joined the call 10
    seconds after the answer (the default), the router ends the call. With detect_voicemail, the vendor
    can give no result 40 seconds after the answer. If the person also said nothing to the agent, the
    router handles the call as a machine. A client device cannot call it.

    Args:
        body (PlaceCallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | PlacedCall
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
