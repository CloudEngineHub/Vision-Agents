from http import HTTPStatus
from typing import Any, cast
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    region: str | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["region"] = region

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/v1/agents/provider-keys/{provider}".format(
            provider=quote(str(provider), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Any | ErrorResponse | None:
    if response.status_code == 204:
        response_204 = cast(Any, None)
        return response_204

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
) -> Response[Any | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    provider: str,
    *,
    client: AuthenticatedClient | Client,
    region: str | Unset = UNSET,
) -> Response[Any | ErrorResponse]:
    """Delete a provider key

     Deletes the key that the customer stores for a vendor. From the next request, the router uses the
    keys of the deployment. The router refuses a knowledge base in the customer's own turbopuffer
    account until the customer stores a key for its region again. The router never reads it from the
    account of the deployment. A client device cannot call it.

    Args:
        provider (str): The provider of the key, for example anthropic.
        region (str | Unset): The region of the key. Defaults to us.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        provider=provider,
        region=region,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    provider: str,
    *,
    client: AuthenticatedClient | Client,
    region: str | Unset = UNSET,
) -> Any | ErrorResponse | None:
    """Delete a provider key

     Deletes the key that the customer stores for a vendor. From the next request, the router uses the
    keys of the deployment. The router refuses a knowledge base in the customer's own turbopuffer
    account until the customer stores a key for its region again. The router never reads it from the
    account of the deployment. A client device cannot call it.

    Args:
        provider (str): The provider of the key, for example anthropic.
        region (str | Unset): The region of the key. Defaults to us.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return sync_detailed(
        provider=provider,
        client=client,
        region=region,
    ).parsed


async def asyncio_detailed(
    provider: str,
    *,
    client: AuthenticatedClient | Client,
    region: str | Unset = UNSET,
) -> Response[Any | ErrorResponse]:
    """Delete a provider key

     Deletes the key that the customer stores for a vendor. From the next request, the router uses the
    keys of the deployment. The router refuses a knowledge base in the customer's own turbopuffer
    account until the customer stores a key for its region again. The router never reads it from the
    account of the deployment. A client device cannot call it.

    Args:
        provider (str): The provider of the key, for example anthropic.
        region (str | Unset): The region of the key. Defaults to us.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any | ErrorResponse]
    """

    kwargs = _get_kwargs(
        provider=provider,
        region=region,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    provider: str,
    *,
    client: AuthenticatedClient | Client,
    region: str | Unset = UNSET,
) -> Any | ErrorResponse | None:
    """Delete a provider key

     Deletes the key that the customer stores for a vendor. From the next request, the router uses the
    keys of the deployment. The router refuses a knowledge base in the customer's own turbopuffer
    account until the customer stores a key for its region again. The router never reads it from the
    account of the deployment. A client device cannot call it.

    Args:
        provider (str): The provider of the key, for example anthropic.
        region (str | Unset): The region of the key. Defaults to us.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Any | ErrorResponse
    """

    return (
        await asyncio_detailed(
            provider=provider,
            client=client,
            region=region,
        )
    ).parsed
