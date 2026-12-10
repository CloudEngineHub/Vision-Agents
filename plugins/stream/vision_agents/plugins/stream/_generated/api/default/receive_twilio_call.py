from http import HTTPStatus
from typing import Any, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs() -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/phone/hooks/twilio",
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 400:
        response_400 = cast(Any, None)
        return response_400

    if response.status_code == 401:
        response_401 = cast(Any, None)
        return response_401

    if response.status_code == 413:
        response_413 = cast(Any, None)
        return response_413

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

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
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Receive a Twilio call

     Receives each call to a Twilio number of this router, and answers with the TwiML for the call. The
    operation has no authentication. The router checks the X-Twilio-Signature header on each call.
    Twilio makes this signature with the Auth Token of the account, over the full URL and the form
    fields.

    The TwiML contains an instruction to dial the Stream SIP trunk of the number, to reject the call, or
    to hang up. The router rejects the call if the telephony of the app is suspended or if the
    organization cannot pay for the call. In other cases where the router cannot dial the trunk, it
    hangs up. Examples: a call for another Twilio account, a call that is not inbound, a call to an
    unknown number, and a copy of a call that the router already answered. The router sends the trunk
    credentials only in the answer to a signed call. Only Twilio calls it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs()

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Receive a Twilio call

     Receives each call to a Twilio number of this router, and answers with the TwiML for the call. The
    operation has no authentication. The router checks the X-Twilio-Signature header on each call.
    Twilio makes this signature with the Auth Token of the account, over the full URL and the form
    fields.

    The TwiML contains an instruction to dial the Stream SIP trunk of the number, to reject the call, or
    to hang up. The router rejects the call if the telephony of the app is suspended or if the
    organization cannot pay for the call. In other cases where the router cannot dial the trunk, it
    hangs up. Examples: a call for another Twilio account, a call that is not inbound, a call to an
    unknown number, and a copy of a call that the router already answered. The router sends the trunk
    credentials only in the answer to a signed call. Only Twilio calls it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        client=client,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Receive a Twilio call

     Receives each call to a Twilio number of this router, and answers with the TwiML for the call. The
    operation has no authentication. The router checks the X-Twilio-Signature header on each call.
    Twilio makes this signature with the Auth Token of the account, over the full URL and the form
    fields.

    The TwiML contains an instruction to dial the Stream SIP trunk of the number, to reject the call, or
    to hang up. The router rejects the call if the telephony of the app is suspended or if the
    organization cannot pay for the call. In other cases where the router cannot dial the trunk, it
    hangs up. Examples: a call for another Twilio account, a call that is not inbound, a call to an
    unknown number, and a copy of a call that the router already answered. The router sends the trunk
    credentials only in the answer to a signed call. Only Twilio calls it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs()

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Receive a Twilio call

     Receives each call to a Twilio number of this router, and answers with the TwiML for the call. The
    operation has no authentication. The router checks the X-Twilio-Signature header on each call.
    Twilio makes this signature with the Auth Token of the account, over the full URL and the form
    fields.

    The TwiML contains an instruction to dial the Stream SIP trunk of the number, to reject the call, or
    to hang up. The router rejects the call if the telephony of the app is suspended or if the
    organization cannot pay for the call. In other cases where the router cannot dial the trunk, it
    hangs up. Examples: a call for another Twilio account, a call that is not inbound, a call to an
    unknown number, and a copy of a call that the router already answered. The router sends the trunk
    credentials only in the answer to a signed call. Only Twilio calls it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
        )
    ).parsed
