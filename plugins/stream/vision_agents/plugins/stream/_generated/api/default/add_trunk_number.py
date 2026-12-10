from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.add_trunk_number_request import AddTrunkNumberRequest
from ...models.error_response import ErrorResponse
from ...models.phone_number import PhoneNumber
from ...types import Response


def _get_kwargs(
    id: str,
    *,
    body: AddTrunkNumberRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/phone/trunks/{id}/numbers".format(
            id=quote(str(id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | PhoneNumber | None:
    if response.status_code == 201:
        response_201 = PhoneNumber.from_dict(response.json())

        return response_201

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
) -> Response[ErrorResponse | PhoneNumber]:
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
    body: AddTrunkNumberRequest,
) -> Response[ErrorResponse | PhoneNumber]:
    """Add a phone number to a SIP trunk

     Adds a phone number that is on your own SIP trunk. The router buys nothing. The number gets the
    vendor sip_trunk, and outbound calls from the number go through the trunk. The carrier of the trunk
    decides if the number is yours when the number places a call. To remove the number, use
    releasePhoneNumber. If another app has the number in the same Stream app, the response is a 409 with
    the code phone_number_held_elsewhere. A call or a transfer from the number gets the same 409 if
    another app in the same Stream app buys the number later. A client device cannot call it.

    Args:
        id (str):
        body (AddTrunkNumberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | PhoneNumber]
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
    body: AddTrunkNumberRequest,
) -> ErrorResponse | PhoneNumber | None:
    """Add a phone number to a SIP trunk

     Adds a phone number that is on your own SIP trunk. The router buys nothing. The number gets the
    vendor sip_trunk, and outbound calls from the number go through the trunk. The carrier of the trunk
    decides if the number is yours when the number places a call. To remove the number, use
    releasePhoneNumber. If another app has the number in the same Stream app, the response is a 409 with
    the code phone_number_held_elsewhere. A call or a transfer from the number gets the same 409 if
    another app in the same Stream app buys the number later. A client device cannot call it.

    Args:
        id (str):
        body (AddTrunkNumberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | PhoneNumber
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
    body: AddTrunkNumberRequest,
) -> Response[ErrorResponse | PhoneNumber]:
    """Add a phone number to a SIP trunk

     Adds a phone number that is on your own SIP trunk. The router buys nothing. The number gets the
    vendor sip_trunk, and outbound calls from the number go through the trunk. The carrier of the trunk
    decides if the number is yours when the number places a call. To remove the number, use
    releasePhoneNumber. If another app has the number in the same Stream app, the response is a 409 with
    the code phone_number_held_elsewhere. A call or a transfer from the number gets the same 409 if
    another app in the same Stream app buys the number later. A client device cannot call it.

    Args:
        id (str):
        body (AddTrunkNumberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | PhoneNumber]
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
    body: AddTrunkNumberRequest,
) -> ErrorResponse | PhoneNumber | None:
    """Add a phone number to a SIP trunk

     Adds a phone number that is on your own SIP trunk. The router buys nothing. The number gets the
    vendor sip_trunk, and outbound calls from the number go through the trunk. The carrier of the trunk
    decides if the number is yours when the number places a call. To remove the number, use
    releasePhoneNumber. If another app has the number in the same Stream app, the response is a 409 with
    the code phone_number_held_elsewhere. A call or a transfer from the number gets the same 409 if
    another app in the same Stream app buys the number later. A client device cannot call it.

    Args:
        id (str):
        body (AddTrunkNumberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | PhoneNumber
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
