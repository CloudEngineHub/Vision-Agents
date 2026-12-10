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
    """Receive a message Stream Chat delivers

     Stream Chat delivers each message that a person writes in an agent channel to this path. The body is
    the message.new event with the app_id of the app where the person wrote the message. The router puts
    the message in a queue. It answers 200 when the message is in the queue. Then a worker answers the
    message, as for the message webhook. The router does not queue a message again if the webhook or an
    earlier delivery brought it.

    The router does not queue a message.deleted event. It deletes its copies of the message and the
    copies in hidden branches. Then it answers 200. If it cannot delete them, it answers 503. Then
    Stream delivers the event again.

    The operation has no authentication because Stream is not a customer. Stream signs each delivery
    with a private key, as the Standard Webhooks specification says. The router checks the signature
    with the public key. The headers are webhook-id, webhook-timestamp (within 5 minutes) and webhook-
    signature v1a. The signature is ed25519 over id.timestamp.body. Only Stream has the private key.

    The API secret, a token or the key of an app is not sufficient. On a deployment without a delivery
    key, the router answers 400.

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
    """Receive a message Stream Chat delivers

     Stream Chat delivers each message that a person writes in an agent channel to this path. The body is
    the message.new event with the app_id of the app where the person wrote the message. The router puts
    the message in a queue. It answers 200 when the message is in the queue. Then a worker answers the
    message, as for the message webhook. The router does not queue a message again if the webhook or an
    earlier delivery brought it.

    The router does not queue a message.deleted event. It deletes its copies of the message and the
    copies in hidden branches. Then it answers 200. If it cannot delete them, it answers 503. Then
    Stream delivers the event again.

    The operation has no authentication because Stream is not a customer. Stream signs each delivery
    with a private key, as the Standard Webhooks specification says. The router checks the signature
    with the public key. The headers are webhook-id, webhook-timestamp (within 5 minutes) and webhook-
    signature v1a. The signature is ed25519 over id.timestamp.body. Only Stream has the private key.

    The API secret, a token or the key of an app is not sufficient. On a deployment without a delivery
    key, the router answers 400.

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
    """Receive a message Stream Chat delivers

     Stream Chat delivers each message that a person writes in an agent channel to this path. The body is
    the message.new event with the app_id of the app where the person wrote the message. The router puts
    the message in a queue. It answers 200 when the message is in the queue. Then a worker answers the
    message, as for the message webhook. The router does not queue a message again if the webhook or an
    earlier delivery brought it.

    The router does not queue a message.deleted event. It deletes its copies of the message and the
    copies in hidden branches. Then it answers 200. If it cannot delete them, it answers 503. Then
    Stream delivers the event again.

    The operation has no authentication because Stream is not a customer. Stream signs each delivery
    with a private key, as the Standard Webhooks specification says. The router checks the signature
    with the public key. The headers are webhook-id, webhook-timestamp (within 5 minutes) and webhook-
    signature v1a. The signature is ed25519 over id.timestamp.body. Only Stream has the private key.

    The API secret, a token or the key of an app is not sufficient. On a deployment without a delivery
    key, the router answers 400.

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
    """Receive a message Stream Chat delivers

     Stream Chat delivers each message that a person writes in an agent channel to this path. The body is
    the message.new event with the app_id of the app where the person wrote the message. The router puts
    the message in a queue. It answers 200 when the message is in the queue. Then a worker answers the
    message, as for the message webhook. The router does not queue a message again if the webhook or an
    earlier delivery brought it.

    The router does not queue a message.deleted event. It deletes its copies of the message and the
    copies in hidden branches. Then it answers 200. If it cannot delete them, it answers 503. Then
    Stream delivers the event again.

    The operation has no authentication because Stream is not a customer. Stream signs each delivery
    with a private key, as the Standard Webhooks specification says. The router checks the signature
    with the public key. The headers are webhook-id, webhook-timestamp (within 5 minutes) and webhook-
    signature v1a. The signature is ed25519 over id.timestamp.body. Only Stream has the private key.

    The API secret, a token or the key of an app is not sufficient. On a deployment without a delivery
    key, the router answers 400.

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
