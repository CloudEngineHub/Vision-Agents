from http import HTTPStatus
from typing import Any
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
        "method": "get",
        "url": "/v1/agents/connectors/oauth/launch/{id}".format(
            id=quote(str(id), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | str | None:
    if response.status_code == 200:
        response_200 = response.text
        return response_200

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ErrorResponse | str]:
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
) -> Response[ErrorResponse | str]:
    """Get the launch page of a consent

     Returns the page at the launch_url of an authorization. A page of the origin of the return_url opens
    it in a popup. If the consent has no return_url, the dashboard opens it. If the return_url uses the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token>. The page waits for
    the handoff token from that origin, sends it to the router, and opens the authorize URL of the
    provider. If the authorization does not exist, or if it expired or ended, the page is the dashboard
    page. It has no authentication. The browser of the person opens it.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | str]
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
) -> ErrorResponse | str | None:
    """Get the launch page of a consent

     Returns the page at the launch_url of an authorization. A page of the origin of the return_url opens
    it in a popup. If the consent has no return_url, the dashboard opens it. If the return_url uses the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token>. The page waits for
    the handoff token from that origin, sends it to the router, and opens the authorize URL of the
    provider. If the authorization does not exist, or if it expired or ended, the page is the dashboard
    page. It has no authentication. The browser of the person opens it.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | str
    """

    return sync_detailed(
        id=id,
        client=client,
    ).parsed


async def asyncio_detailed(
    id: str,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | str]:
    """Get the launch page of a consent

     Returns the page at the launch_url of an authorization. A page of the origin of the return_url opens
    it in a popup. If the consent has no return_url, the dashboard opens it. If the return_url uses the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token>. The page waits for
    the handoff token from that origin, sends it to the router, and opens the authorize URL of the
    provider. If the authorization does not exist, or if it expired or ended, the page is the dashboard
    page. It has no authentication. The browser of the person opens it.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | str]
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
) -> ErrorResponse | str | None:
    """Get the launch page of a consent

     Returns the page at the launch_url of an authorization. A page of the origin of the return_url opens
    it in a popup. If the consent has no return_url, the dashboard opens it. If the return_url uses the
    scheme of a native app, the app opens launch_url#handoff_token=<handoff_token>. The page waits for
    the handoff token from that origin, sends it to the router, and opens the authorize URL of the
    provider. If the authorization does not exist, or if it expired or ended, the page is the dashboard
    page. It has no authentication. The browser of the person opens it.

    Args:
        id (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | str
    """

    return (
        await asyncio_detailed(
            id=id,
            client=client,
        )
    ).parsed
