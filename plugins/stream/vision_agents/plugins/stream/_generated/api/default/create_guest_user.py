from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.guest_user import GuestUser
from ...models.guest_user_request import GuestUserRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: GuestUserRequest | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/guests",
    }

    if not isinstance(body, Unset):
        _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | GuestUser | None:
    if response.status_code == 201:
        response_201 = GuestUser.from_dict(response.json())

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
) -> Response[ErrorResponse | GuestUser]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: GuestUserRequest | Unset = UNSET,
) -> Response[ErrorResponse | GuestUser]:
    """Create a guest

     Creates a guest, so that a person can talk to an agent before they sign up. The response has a user
    ID, a Stream token with the role guest for the chat and video SDKs, and a refresh_secret to get a
    new token after this token expires. For the router, a guest is a normal end user: the sessions of a
    guest belong only to the guest. But a guest ID is not a secret: it is the author of the messages of
    the guest. So a caller cannot get the conversations of a guest with only the guest ID. The router
    gives a token for an existing guest to three callers only. These callers are the app backend, a
    caller with the valid token of the guest, and a caller with the last refresh_secret of the guest.
    For any other caller with an ID, the router creates a new guest.
    A refresh_secret works once. If a used secret comes again within 30 seconds of its use, the router
    creates a new guest, and the current secret of the guest continues to work. If a used secret comes
    again later, the router deletes all secrets of the guest. Then only the app backend can give the
    guest a new secret. After a refresh with the token of the guest, the response has no refresh_secret
    if the guest has a secret that has not expired. That secret continues to work. The response also has
    no refresh_secret if the router deleted all secrets of the guest.
    Call it from the app backend with a server-side token, or from a page with the token of the guest.
    In api_key mode, a page can also call it with only the api_key query parameter, unless the app
    turned off anonymous callers. In proxy mode, a page can call it with an anonymous token that has
    app_id. If the app turned off guests, or the organization is suspended, the response is a 403. One
    IP address can create 60 new guests of an app in an hour, and the router counts an IPv6 address by
    its /64. The router does not count the requests of the app backend. A client device can call it.

    Args:
        body (GuestUserRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | GuestUser]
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
    body: GuestUserRequest | Unset = UNSET,
) -> ErrorResponse | GuestUser | None:
    """Create a guest

     Creates a guest, so that a person can talk to an agent before they sign up. The response has a user
    ID, a Stream token with the role guest for the chat and video SDKs, and a refresh_secret to get a
    new token after this token expires. For the router, a guest is a normal end user: the sessions of a
    guest belong only to the guest. But a guest ID is not a secret: it is the author of the messages of
    the guest. So a caller cannot get the conversations of a guest with only the guest ID. The router
    gives a token for an existing guest to three callers only. These callers are the app backend, a
    caller with the valid token of the guest, and a caller with the last refresh_secret of the guest.
    For any other caller with an ID, the router creates a new guest.
    A refresh_secret works once. If a used secret comes again within 30 seconds of its use, the router
    creates a new guest, and the current secret of the guest continues to work. If a used secret comes
    again later, the router deletes all secrets of the guest. Then only the app backend can give the
    guest a new secret. After a refresh with the token of the guest, the response has no refresh_secret
    if the guest has a secret that has not expired. That secret continues to work. The response also has
    no refresh_secret if the router deleted all secrets of the guest.
    Call it from the app backend with a server-side token, or from a page with the token of the guest.
    In api_key mode, a page can also call it with only the api_key query parameter, unless the app
    turned off anonymous callers. In proxy mode, a page can call it with an anonymous token that has
    app_id. If the app turned off guests, or the organization is suspended, the response is a 403. One
    IP address can create 60 new guests of an app in an hour, and the router counts an IPv6 address by
    its /64. The router does not count the requests of the app backend. A client device can call it.

    Args:
        body (GuestUserRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | GuestUser
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: GuestUserRequest | Unset = UNSET,
) -> Response[ErrorResponse | GuestUser]:
    """Create a guest

     Creates a guest, so that a person can talk to an agent before they sign up. The response has a user
    ID, a Stream token with the role guest for the chat and video SDKs, and a refresh_secret to get a
    new token after this token expires. For the router, a guest is a normal end user: the sessions of a
    guest belong only to the guest. But a guest ID is not a secret: it is the author of the messages of
    the guest. So a caller cannot get the conversations of a guest with only the guest ID. The router
    gives a token for an existing guest to three callers only. These callers are the app backend, a
    caller with the valid token of the guest, and a caller with the last refresh_secret of the guest.
    For any other caller with an ID, the router creates a new guest.
    A refresh_secret works once. If a used secret comes again within 30 seconds of its use, the router
    creates a new guest, and the current secret of the guest continues to work. If a used secret comes
    again later, the router deletes all secrets of the guest. Then only the app backend can give the
    guest a new secret. After a refresh with the token of the guest, the response has no refresh_secret
    if the guest has a secret that has not expired. That secret continues to work. The response also has
    no refresh_secret if the router deleted all secrets of the guest.
    Call it from the app backend with a server-side token, or from a page with the token of the guest.
    In api_key mode, a page can also call it with only the api_key query parameter, unless the app
    turned off anonymous callers. In proxy mode, a page can call it with an anonymous token that has
    app_id. If the app turned off guests, or the organization is suspended, the response is a 403. One
    IP address can create 60 new guests of an app in an hour, and the router counts an IPv6 address by
    its /64. The router does not count the requests of the app backend. A client device can call it.

    Args:
        body (GuestUserRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | GuestUser]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: GuestUserRequest | Unset = UNSET,
) -> ErrorResponse | GuestUser | None:
    """Create a guest

     Creates a guest, so that a person can talk to an agent before they sign up. The response has a user
    ID, a Stream token with the role guest for the chat and video SDKs, and a refresh_secret to get a
    new token after this token expires. For the router, a guest is a normal end user: the sessions of a
    guest belong only to the guest. But a guest ID is not a secret: it is the author of the messages of
    the guest. So a caller cannot get the conversations of a guest with only the guest ID. The router
    gives a token for an existing guest to three callers only. These callers are the app backend, a
    caller with the valid token of the guest, and a caller with the last refresh_secret of the guest.
    For any other caller with an ID, the router creates a new guest.
    A refresh_secret works once. If a used secret comes again within 30 seconds of its use, the router
    creates a new guest, and the current secret of the guest continues to work. If a used secret comes
    again later, the router deletes all secrets of the guest. Then only the app backend can give the
    guest a new secret. After a refresh with the token of the guest, the response has no refresh_secret
    if the guest has a secret that has not expired. That secret continues to work. The response also has
    no refresh_secret if the router deleted all secrets of the guest.
    Call it from the app backend with a server-side token, or from a page with the token of the guest.
    In api_key mode, a page can also call it with only the api_key query parameter, unless the app
    turned off anonymous callers. In proxy mode, a page can call it with an anonymous token that has
    app_id. If the app turned off guests, or the organization is suspended, the response is a 403. One
    IP address can create 60 new guests of an app in an hour, and the router counts an IPv6 address by
    its /64. The router does not count the requests of the app backend. A client device can call it.

    Args:
        body (GuestUserRequest | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | GuestUser
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
