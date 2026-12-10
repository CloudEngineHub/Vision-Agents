from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.authorization import Authorization
from ...models.authorization_request import AuthorizationRequest
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    body: AuthorizationRequest | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/connections/{id}/authorizations".format(
            id=quote(str(id), safe=""),
        ),
    }

    if not isinstance(body, Unset):
        _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Authorization | ErrorResponse | None:
    if response.status_code == 201:
        response_201 = Authorization.from_dict(response.json())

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
) -> Response[Authorization | ErrorResponse]:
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
    body: AuthorizationRequest | Unset = UNSET,
) -> Response[Authorization | ErrorResponse]:
    """Start a consent

     Starts the consent of the provider for a connection. Open launch_url in a popup from a page with the
    origin of return_url, or of the dashboard if you do not set return_url. When the launch page is
    ready, send handoff_token to it with postMessage. The page accepts handoff_token only from that
    origin. The browser goes to the provider and then back to the router. The router stores the grant
    and sends the browser to return_url or to the dashboard, with connection_id and status in the query.
    Available statuses: "connected", "denied", "failed", "account_mismatch". The router replaces a
    connection_id or status that the query of return_url has. It also encodes the query again with
    sorted keys: ?a=1&a=2&b becomes ?a=1&a=2&b=&connection_id=...&status=.... For a return_url with the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token> in its web
    authentication sheet. The return_url must have 2048 bytes or fewer. An http return_url is allowed
    only for localhost, 127.0.0.0/8 or [::1]. Its host must be ASCII, with punycode (xn--) for other
    characters. The host must not be an IPv4-mapped IPv6 address. The return_url must not have a user
    name, a password or a fragment. Its query must be key=value pairs. If return_url breaks one of these
    rules, the response is a 400. If a reconnect returns a different provider account, the old grant
    does not change. Some connectors check the email of the owner. For them, the first consent of a
    user-owned connection ends with account_mismatch. It ends with connected only if the email of the
    provider account is the email of the request and the provider did not mark that email as unverified.
    If the request has no email, the router uses the last email that the backend set for the user. The
    consent uses the latest revision of the connector. After the consent connects the connection, the
    connection uses that revision. If the caller cannot read the connection, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (AuthorizationRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Authorization | ErrorResponse]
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
    body: AuthorizationRequest | Unset = UNSET,
) -> Authorization | ErrorResponse | None:
    """Start a consent

     Starts the consent of the provider for a connection. Open launch_url in a popup from a page with the
    origin of return_url, or of the dashboard if you do not set return_url. When the launch page is
    ready, send handoff_token to it with postMessage. The page accepts handoff_token only from that
    origin. The browser goes to the provider and then back to the router. The router stores the grant
    and sends the browser to return_url or to the dashboard, with connection_id and status in the query.
    Available statuses: "connected", "denied", "failed", "account_mismatch". The router replaces a
    connection_id or status that the query of return_url has. It also encodes the query again with
    sorted keys: ?a=1&a=2&b becomes ?a=1&a=2&b=&connection_id=...&status=.... For a return_url with the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token> in its web
    authentication sheet. The return_url must have 2048 bytes or fewer. An http return_url is allowed
    only for localhost, 127.0.0.0/8 or [::1]. Its host must be ASCII, with punycode (xn--) for other
    characters. The host must not be an IPv4-mapped IPv6 address. The return_url must not have a user
    name, a password or a fragment. Its query must be key=value pairs. If return_url breaks one of these
    rules, the response is a 400. If a reconnect returns a different provider account, the old grant
    does not change. Some connectors check the email of the owner. For them, the first consent of a
    user-owned connection ends with account_mismatch. It ends with connected only if the email of the
    provider account is the email of the request and the provider did not mark that email as unverified.
    If the request has no email, the router uses the last email that the backend set for the user. The
    consent uses the latest revision of the connector. After the consent connects the connection, the
    connection uses that revision. If the caller cannot read the connection, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (AuthorizationRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Authorization | ErrorResponse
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
    body: AuthorizationRequest | Unset = UNSET,
) -> Response[Authorization | ErrorResponse]:
    """Start a consent

     Starts the consent of the provider for a connection. Open launch_url in a popup from a page with the
    origin of return_url, or of the dashboard if you do not set return_url. When the launch page is
    ready, send handoff_token to it with postMessage. The page accepts handoff_token only from that
    origin. The browser goes to the provider and then back to the router. The router stores the grant
    and sends the browser to return_url or to the dashboard, with connection_id and status in the query.
    Available statuses: "connected", "denied", "failed", "account_mismatch". The router replaces a
    connection_id or status that the query of return_url has. It also encodes the query again with
    sorted keys: ?a=1&a=2&b becomes ?a=1&a=2&b=&connection_id=...&status=.... For a return_url with the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token> in its web
    authentication sheet. The return_url must have 2048 bytes or fewer. An http return_url is allowed
    only for localhost, 127.0.0.0/8 or [::1]. Its host must be ASCII, with punycode (xn--) for other
    characters. The host must not be an IPv4-mapped IPv6 address. The return_url must not have a user
    name, a password or a fragment. Its query must be key=value pairs. If return_url breaks one of these
    rules, the response is a 400. If a reconnect returns a different provider account, the old grant
    does not change. Some connectors check the email of the owner. For them, the first consent of a
    user-owned connection ends with account_mismatch. It ends with connected only if the email of the
    provider account is the email of the request and the provider did not mark that email as unverified.
    If the request has no email, the router uses the last email that the backend set for the user. The
    consent uses the latest revision of the connector. After the consent connects the connection, the
    connection uses that revision. If the caller cannot read the connection, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (AuthorizationRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Authorization | ErrorResponse]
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
    body: AuthorizationRequest | Unset = UNSET,
) -> Authorization | ErrorResponse | None:
    """Start a consent

     Starts the consent of the provider for a connection. Open launch_url in a popup from a page with the
    origin of return_url, or of the dashboard if you do not set return_url. When the launch page is
    ready, send handoff_token to it with postMessage. The page accepts handoff_token only from that
    origin. The browser goes to the provider and then back to the router. The router stores the grant
    and sends the browser to return_url or to the dashboard, with connection_id and status in the query.
    Available statuses: "connected", "denied", "failed", "account_mismatch". The router replaces a
    connection_id or status that the query of return_url has. It also encodes the query again with
    sorted keys: ?a=1&a=2&b becomes ?a=1&a=2&b=&connection_id=...&status=.... For a return_url with the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token> in its web
    authentication sheet. The return_url must have 2048 bytes or fewer. An http return_url is allowed
    only for localhost, 127.0.0.0/8 or [::1]. Its host must be ASCII, with punycode (xn--) for other
    characters. The host must not be an IPv4-mapped IPv6 address. The return_url must not have a user
    name, a password or a fragment. Its query must be key=value pairs. If return_url breaks one of these
    rules, the response is a 400. If a reconnect returns a different provider account, the old grant
    does not change. Some connectors check the email of the owner. For them, the first consent of a
    user-owned connection ends with account_mismatch. It ends with connected only if the email of the
    provider account is the email of the request and the provider did not mark that email as unverified.
    If the request has no email, the router uses the last email that the backend set for the user. The
    consent uses the latest revision of the connector. After the consent connects the connection, the
    connection uses that revision. If the caller cannot read the connection, the response is a 404. A
    client device cannot call it.

    Args:
        id (str): The ID of the connection.
        body (AuthorizationRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Authorization | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
            body=body,
        )
    ).parsed
