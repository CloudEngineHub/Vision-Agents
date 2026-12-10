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
        "url": "/v1/chat/internal/messages",
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = cast(Any, None)
        return response_200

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

    if response.status_code == 503:
        response_503 = cast(Any, None)
        return response_503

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
    """Receive a Stream Chat delivery

     Receives each new message that a person writes in an agent channel. Stream Chat sends it. The body
    is a message.new event with the app_id of the app of the message. The router puts the message in a
    queue and answers 200. Then a worker answers the message, as for the message webhook. If the webhook
    or an earlier delivery brought the same message, the router does not queue it again.

    For a message.deleted event, the router deletes its copies of the message, also in hidden branches,
    and answers 200. If it cannot delete them, the response is a 503, and Stream sends the event again.
    The router answers 200 to other events and does nothing.

    The operation has no authentication. Stream signs each delivery with a private key, as in the
    Standard Webhooks specification. The router checks the signature with the public key. The headers
    are webhook-id, webhook-timestamp and webhook-signature. The timestamp must be 5 minutes or less
    from the time of the router. The signature is a v1a Ed25519 signature of id.timestamp.body. Only
    Stream has the private key: the API secret, a token or the API key of an app cannot sign a delivery.
    On a deployment without a delivery key, the response is a 400. Only Stream calls it.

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
    """Receive a Stream Chat delivery

     Receives each new message that a person writes in an agent channel. Stream Chat sends it. The body
    is a message.new event with the app_id of the app of the message. The router puts the message in a
    queue and answers 200. Then a worker answers the message, as for the message webhook. If the webhook
    or an earlier delivery brought the same message, the router does not queue it again.

    For a message.deleted event, the router deletes its copies of the message, also in hidden branches,
    and answers 200. If it cannot delete them, the response is a 503, and Stream sends the event again.
    The router answers 200 to other events and does nothing.

    The operation has no authentication. Stream signs each delivery with a private key, as in the
    Standard Webhooks specification. The router checks the signature with the public key. The headers
    are webhook-id, webhook-timestamp and webhook-signature. The timestamp must be 5 minutes or less
    from the time of the router. The signature is a v1a Ed25519 signature of id.timestamp.body. Only
    Stream has the private key: the API secret, a token or the API key of an app cannot sign a delivery.
    On a deployment without a delivery key, the response is a 400. Only Stream calls it.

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
    """Receive a Stream Chat delivery

     Receives each new message that a person writes in an agent channel. Stream Chat sends it. The body
    is a message.new event with the app_id of the app of the message. The router puts the message in a
    queue and answers 200. Then a worker answers the message, as for the message webhook. If the webhook
    or an earlier delivery brought the same message, the router does not queue it again.

    For a message.deleted event, the router deletes its copies of the message, also in hidden branches,
    and answers 200. If it cannot delete them, the response is a 503, and Stream sends the event again.
    The router answers 200 to other events and does nothing.

    The operation has no authentication. Stream signs each delivery with a private key, as in the
    Standard Webhooks specification. The router checks the signature with the public key. The headers
    are webhook-id, webhook-timestamp and webhook-signature. The timestamp must be 5 minutes or less
    from the time of the router. The signature is a v1a Ed25519 signature of id.timestamp.body. Only
    Stream has the private key: the API secret, a token or the API key of an app cannot sign a delivery.
    On a deployment without a delivery key, the response is a 400. Only Stream calls it.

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
    """Receive a Stream Chat delivery

     Receives each new message that a person writes in an agent channel. Stream Chat sends it. The body
    is a message.new event with the app_id of the app of the message. The router puts the message in a
    queue and answers 200. Then a worker answers the message, as for the message webhook. If the webhook
    or an earlier delivery brought the same message, the router does not queue it again.

    For a message.deleted event, the router deletes its copies of the message, also in hidden branches,
    and answers 200. If it cannot delete them, the response is a 503, and Stream sends the event again.
    The router answers 200 to other events and does nothing.

    The operation has no authentication. Stream signs each delivery with a private key, as in the
    Standard Webhooks specification. The router checks the signature with the public key. The headers
    are webhook-id, webhook-timestamp and webhook-signature. The timestamp must be 5 minutes or less
    from the time of the router. The signature is a v1a Ed25519 signature of id.timestamp.body. Only
    Stream has the private key: the API secret, a token or the API key of an app cannot sign a delivery.
    On a deployment without a delivery key, the response is a 400. Only Stream calls it.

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
