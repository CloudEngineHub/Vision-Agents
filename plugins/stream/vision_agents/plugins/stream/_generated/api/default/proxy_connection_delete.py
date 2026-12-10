from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    id: str,
    path: str,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/agents/connections/{id}/proxy/{path}".format(
            id=quote(str(id), safe=""),
            path=quote(str(path), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = cast(Any, None)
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

    if response.status_code == 409:
        response_409 = ErrorResponse.from_dict(response.json())

        return response_409

    if response.status_code == 413:
        response_413 = ErrorResponse.from_dict(response.json())

        return response_413

    if response.status_code == 429:
        response_429 = ErrorResponse.from_dict(response.json())

        return response_429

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
) -> Response[Any | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    path: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Call the provider of a connection (DELETE)

     Sends the request to the api_base of the connector, with path added after it. The response is the
    response of the provider: its status, headers and body. The router removes its own headers and query
    parameters before it sends the request: the headers Authorization, Sec-WebSocket-Protocol, X-Api-
    Key, Stream-Auth-Type, X-Customer-Id, X-Stream-Server-Token, X-Stream-Server-Token-Key, X-Stream-
    User-Id, X-Stream-User-Email, X-Stream-Organization-Id, X-Stream-App-Id and X-Stream-Hook-App, and
    the query parameters api_key, token, customer_id and user_id. It also removes the hop-by-hop and
    forwarding headers. Then it adds the credential of the connection. If the provider answers 401 and
    the auth scheme can renew the credential, the router renews it and sends the request again one time.
    In a Link header of the response, each URL under api_base changes to the same URL under this
    operation. If the router has no public URL, the response has no Link header.

    If the provider answers 429 and the connector has a rate limit, the router sends no call under that
    rate limit to the provider until the Retry-After time passes. It answers each such call with a 429.
    By default, the router allows 60 direct calls a minute from one app to one connector. A deployment
    can change this limit. A call above the limit gets a 429 with Retry-After, and the router does not
    send it. The path must not have a dot segment (also escaped), an escaped slash (%2F) or a backslash
    (also escaped as %5C). A generated client escapes a slash in path to %2F, so it can call only a path
    with one segment, for example chat.postMessage. For a longer path, use the SDK of the provider or an
    HTTP client. The body must be 1 MiB or smaller.

    To use the SDK of the provider, set this URL as its base URL. Set a server-side JWT as its bearer
    token. Add the public API key of the app as the api_key query parameter. The backend of the app can
    call a connection that the app owns. For a connection that a user owns, only a backend that acts for
    that user (the user_id claim of the JWT) can call it. Each call that the router sends adds a
    proxy_call event to the audit log of the connector (listConnectorAudit). A client device cannot call
    it.

    Args:
        id (str):
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        path=path,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    id: str,
    path: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Call the provider of a connection (DELETE)

     Sends the request to the api_base of the connector, with path added after it. The response is the
    response of the provider: its status, headers and body. The router removes its own headers and query
    parameters before it sends the request: the headers Authorization, Sec-WebSocket-Protocol, X-Api-
    Key, Stream-Auth-Type, X-Customer-Id, X-Stream-Server-Token, X-Stream-Server-Token-Key, X-Stream-
    User-Id, X-Stream-User-Email, X-Stream-Organization-Id, X-Stream-App-Id and X-Stream-Hook-App, and
    the query parameters api_key, token, customer_id and user_id. It also removes the hop-by-hop and
    forwarding headers. Then it adds the credential of the connection. If the provider answers 401 and
    the auth scheme can renew the credential, the router renews it and sends the request again one time.
    In a Link header of the response, each URL under api_base changes to the same URL under this
    operation. If the router has no public URL, the response has no Link header.

    If the provider answers 429 and the connector has a rate limit, the router sends no call under that
    rate limit to the provider until the Retry-After time passes. It answers each such call with a 429.
    By default, the router allows 60 direct calls a minute from one app to one connector. A deployment
    can change this limit. A call above the limit gets a 429 with Retry-After, and the router does not
    send it. The path must not have a dot segment (also escaped), an escaped slash (%2F) or a backslash
    (also escaped as %5C). A generated client escapes a slash in path to %2F, so it can call only a path
    with one segment, for example chat.postMessage. For a longer path, use the SDK of the provider or an
    HTTP client. The body must be 1 MiB or smaller.

    To use the SDK of the provider, set this URL as its base URL. Set a server-side JWT as its bearer
    token. Add the public API key of the app as the api_key query parameter. The backend of the app can
    call a connection that the app owns. For a connection that a user owns, only a backend that acts for
    that user (the user_id claim of the JWT) can call it. Each call that the router sends adds a
    proxy_call event to the audit log of the connector (listConnectorAudit). A client device cannot call
    it.

    Args:
        id (str):
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        id=id,
        path=path,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    path: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Call the provider of a connection (DELETE)

     Sends the request to the api_base of the connector, with path added after it. The response is the
    response of the provider: its status, headers and body. The router removes its own headers and query
    parameters before it sends the request: the headers Authorization, Sec-WebSocket-Protocol, X-Api-
    Key, Stream-Auth-Type, X-Customer-Id, X-Stream-Server-Token, X-Stream-Server-Token-Key, X-Stream-
    User-Id, X-Stream-User-Email, X-Stream-Organization-Id, X-Stream-App-Id and X-Stream-Hook-App, and
    the query parameters api_key, token, customer_id and user_id. It also removes the hop-by-hop and
    forwarding headers. Then it adds the credential of the connection. If the provider answers 401 and
    the auth scheme can renew the credential, the router renews it and sends the request again one time.
    In a Link header of the response, each URL under api_base changes to the same URL under this
    operation. If the router has no public URL, the response has no Link header.

    If the provider answers 429 and the connector has a rate limit, the router sends no call under that
    rate limit to the provider until the Retry-After time passes. It answers each such call with a 429.
    By default, the router allows 60 direct calls a minute from one app to one connector. A deployment
    can change this limit. A call above the limit gets a 429 with Retry-After, and the router does not
    send it. The path must not have a dot segment (also escaped), an escaped slash (%2F) or a backslash
    (also escaped as %5C). A generated client escapes a slash in path to %2F, so it can call only a path
    with one segment, for example chat.postMessage. For a longer path, use the SDK of the provider or an
    HTTP client. The body must be 1 MiB or smaller.

    To use the SDK of the provider, set this URL as its base URL. Set a server-side JWT as its bearer
    token. Add the public API key of the app as the api_key query parameter. The backend of the app can
    call a connection that the app owns. For a connection that a user owns, only a backend that acts for
    that user (the user_id claim of the JWT) can call it. Each call that the router sends adds a
    proxy_call event to the audit log of the connector (listConnectorAudit). A client device cannot call
    it.

    Args:
        id (str):
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        id=id,
        path=path,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    id: str,
    path: str,
    *,
    client: AuthenticatedClient | Client,
) -> Any | ErrorResponse | None:
    """Call the provider of a connection (DELETE)

     Sends the request to the api_base of the connector, with path added after it. The response is the
    response of the provider: its status, headers and body. The router removes its own headers and query
    parameters before it sends the request: the headers Authorization, Sec-WebSocket-Protocol, X-Api-
    Key, Stream-Auth-Type, X-Customer-Id, X-Stream-Server-Token, X-Stream-Server-Token-Key, X-Stream-
    User-Id, X-Stream-User-Email, X-Stream-Organization-Id, X-Stream-App-Id and X-Stream-Hook-App, and
    the query parameters api_key, token, customer_id and user_id. It also removes the hop-by-hop and
    forwarding headers. Then it adds the credential of the connection. If the provider answers 401 and
    the auth scheme can renew the credential, the router renews it and sends the request again one time.
    In a Link header of the response, each URL under api_base changes to the same URL under this
    operation. If the router has no public URL, the response has no Link header.

    If the provider answers 429 and the connector has a rate limit, the router sends no call under that
    rate limit to the provider until the Retry-After time passes. It answers each such call with a 429.
    By default, the router allows 60 direct calls a minute from one app to one connector. A deployment
    can change this limit. A call above the limit gets a 429 with Retry-After, and the router does not
    send it. The path must not have a dot segment (also escaped), an escaped slash (%2F) or a backslash
    (also escaped as %5C). A generated client escapes a slash in path to %2F, so it can call only a path
    with one segment, for example chat.postMessage. For a longer path, use the SDK of the provider or an
    HTTP client. The body must be 1 MiB or smaller.

    To use the SDK of the provider, set this URL as its base URL. Set a server-side JWT as its bearer
    token. Add the public API key of the app as the api_key query parameter. The backend of the app can
    call a connection that the app owns. For a connection that a user owns, only a backend that acts for
    that user (the user_id claim of the JWT) can call it. Each call that the router sends adds a
    proxy_call event to the audit log of the connector (listConnectorAudit). A client device cannot call
    it.

    Args:
        id (str):
        path (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            path=path,
            client=client,
        )
    ).parsed
