from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    connector_id: str,
    provider_app_id: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/connectors/events/{connector_id}/{provider_app_id}".format(
            connector_id=quote(str(connector_id), safe=""),
            provider_app_id=quote(str(provider_app_id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | str | None:
    if response.status_code == 200:
        response_200 = response.text
        return response_200

    if response.status_code == 401:
        response_401 = cast(Any, None)
        return response_401

    if response.status_code == 404:
        response_404 = cast(Any, None)
        return response_404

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
) -> Response[Any | ErrorResponse | str]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    connector_id: str,
    provider_app_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse | str]:
    """Receive an event of a provider app

     Receives the events that a provider sends for the provider app of one customer, for example to the
    Request URL of the Slack app of a customer. The router checks each request with the verifier of the
    connector manifest (channel.verifier) and the signing secret of that app. An event that is signed
    for another app gets a 401 and changes nothing. The router answers a URL verification with its
    challenge as text/plain. If an event ends a grant, the connections of the customer to that provider
    account go to needs_reauthorization, except connections that connected after the event. The router
    writes each message that an agent answers into the thread channel of its external thread in Stream
    Chat, and drops a message that the provider sends again. The router also forwards each event to the
    event destinations of the customer. The body must be 256 KiB or smaller. It has no authentication.
    Only the provider calls it.

    Args:
        connector_id (str):
        provider_app_id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse | str]
    """

    kwargs = _get_kwargs(
        connector_id=connector_id,
        provider_app_id=provider_app_id,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    connector_id: str,
    provider_app_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | str | None:
    """Receive an event of a provider app

     Receives the events that a provider sends for the provider app of one customer, for example to the
    Request URL of the Slack app of a customer. The router checks each request with the verifier of the
    connector manifest (channel.verifier) and the signing secret of that app. An event that is signed
    for another app gets a 401 and changes nothing. The router answers a URL verification with its
    challenge as text/plain. If an event ends a grant, the connections of the customer to that provider
    account go to needs_reauthorization, except connections that connected after the event. The router
    writes each message that an agent answers into the thread channel of its external thread in Stream
    Chat, and drops a message that the provider sends again. The router also forwards each event to the
    event destinations of the customer. The body must be 256 KiB or smaller. It has no authentication.
    Only the provider calls it.

    Args:
        connector_id (str):
        provider_app_id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse | str
    """

    return sync_detailed(
        connector_id=connector_id,
        provider_app_id=provider_app_id,
        client=client,
    ).parsed


async def asyncio_detailed(
    connector_id: str,
    provider_app_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse | str]:
    """Receive an event of a provider app

     Receives the events that a provider sends for the provider app of one customer, for example to the
    Request URL of the Slack app of a customer. The router checks each request with the verifier of the
    connector manifest (channel.verifier) and the signing secret of that app. An event that is signed
    for another app gets a 401 and changes nothing. The router answers a URL verification with its
    challenge as text/plain. If an event ends a grant, the connections of the customer to that provider
    account go to needs_reauthorization, except connections that connected after the event. The router
    writes each message that an agent answers into the thread channel of its external thread in Stream
    Chat, and drops a message that the provider sends again. The router also forwards each event to the
    event destinations of the customer. The body must be 256 KiB or smaller. It has no authentication.
    Only the provider calls it.

    Args:
        connector_id (str):
        provider_app_id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse | str]
    """

    kwargs = _get_kwargs(
        connector_id=connector_id,
        provider_app_id=provider_app_id,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    connector_id: str,
    provider_app_id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | str | None:
    """Receive an event of a provider app

     Receives the events that a provider sends for the provider app of one customer, for example to the
    Request URL of the Slack app of a customer. The router checks each request with the verifier of the
    connector manifest (channel.verifier) and the signing secret of that app. An event that is signed
    for another app gets a 401 and changes nothing. The router answers a URL verification with its
    challenge as text/plain. If an event ends a grant, the connections of the customer to that provider
    account go to needs_reauthorization, except connections that connected after the event. The router
    writes each message that an agent answers into the thread channel of its external thread in Stream
    Chat, and drops a message that the provider sends again. The router also forwards each event to the
    event destinations of the customer. The body must be 256 KiB or smaller. It has no authentication.
    Only the provider calls it.

    Args:
        connector_id (str):
        provider_app_id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse | str
    """

    return (
        await asyncio_detailed(
            connector_id=connector_id,
            provider_app_id=provider_app_id,
            client=client,
        )
    ).parsed
