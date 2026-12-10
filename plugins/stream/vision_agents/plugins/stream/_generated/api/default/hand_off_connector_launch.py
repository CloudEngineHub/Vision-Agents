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
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/connectors/oauth/launch/{id}".format(
            id=quote(str(id), safe=""),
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

    if response.status_code == 403:
        response_403 = cast(Any, None)
        return response_403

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
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Bind a consent to the browser

     The launch page sends `{"handoff_token": ...}` to this operation. The request must come from the
    origin of the router. The router sets an HttpOnly cookie that the callback needs, so only this
    browser can finish the consent. The response is `{"authorization_url": ...}`, the authorize URL of
    the provider. The router accepts a handoff token one time: a second handoff for the same consent
    gets a 400. It has no authentication. The handoff token is the secret.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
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
) -> Any | ErrorResponse | None:
    """Bind a consent to the browser

     The launch page sends `{"handoff_token": ...}` to this operation. The request must come from the
    origin of the router. The router sets an HttpOnly cookie that the callback needs, so only this
    browser can finish the consent. The response is `{"authorization_url": ...}`, the authorize URL of
    the provider. The router accepts a handoff token one time: a second handoff for the same consent
    gets a 400. It has no authentication. The handoff token is the secret.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[Any | ErrorResponse]:
    """Bind a consent to the browser

     The launch page sends `{"handoff_token": ...}` to this operation. The request must come from the
    origin of the router. The router sets an HttpOnly cookie that the callback needs, so only this
    browser can finish the consent. The response is `{"authorization_url": ...}`, the authorize URL of
    the provider. The router accepts a handoff token one time: a second handoff for the same consent
    gets a 400. It has no authentication. The handoff token is the secret.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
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
) -> Any | ErrorResponse | None:
    """Bind a consent to the browser

     The launch page sends `{"handoff_token": ...}` to this operation. The request must come from the
    origin of the router. The router sets an HttpOnly cookie that the callback needs, so only this
    browser can finish the consent. The response is `{"authorization_url": ...}`, the authorize URL of
    the provider. The router accepts a handoff token one time: a second handoff for the same consent
    gets a 400. It has no authentication. The handoff token is the secret.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
