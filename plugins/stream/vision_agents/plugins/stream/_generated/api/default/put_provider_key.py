from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.provider_key import ProviderKey
from ...models.provider_key_request import ProviderKeyRequest
from ...types import Response


def _get_kwargs(
    *,
    body: ProviderKeyRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/agents/provider-keys",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | ProviderKey | None:
    if response.status_code == 200:
        response_200 = ProviderKey.from_dict(response.json())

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
) -> Response[ErrorResponse | ProviderKey]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ProviderKeyRequest,
) -> Response[ErrorResponse | ProviderKey]:
    """Store a provider key

     Stores a key for the customer's own account at a vendor (bring your own key, BYOK). The key replaces
    the stored key for the provider in the region. The router stores it encrypted and never returns it.
    From the next request, the router tries each model of this provider in this region with the key of
    the customer first. If that fails, the router tries the instance of the deployment next, as any next
    candidate. The vendor bills the customer for the work on the key of the customer. The router charges
    its BYOK price, by default a fee of 20% of the cost at the vendor rates. With a turbopuffer key, the
    router stores each knowledge base that the customer writes for the first time after this in the
    turbopuffer account of the customer. With a daytona key, the router makes the sandboxes of the
    customer in their own Daytona organization. For a provider that takes no keys of customers, the
    response is a 400 provider_takes_no_key with the providers that do. The customer sets only a key.
    The router uses the endpoint of the deployment. A client device cannot call it.

    Args:
        body (ProviderKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ProviderKey]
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
    body: ProviderKeyRequest,
) -> ErrorResponse | ProviderKey | None:
    """Store a provider key

     Stores a key for the customer's own account at a vendor (bring your own key, BYOK). The key replaces
    the stored key for the provider in the region. The router stores it encrypted and never returns it.
    From the next request, the router tries each model of this provider in this region with the key of
    the customer first. If that fails, the router tries the instance of the deployment next, as any next
    candidate. The vendor bills the customer for the work on the key of the customer. The router charges
    its BYOK price, by default a fee of 20% of the cost at the vendor rates. With a turbopuffer key, the
    router stores each knowledge base that the customer writes for the first time after this in the
    turbopuffer account of the customer. With a daytona key, the router makes the sandboxes of the
    customer in their own Daytona organization. For a provider that takes no keys of customers, the
    response is a 400 provider_takes_no_key with the providers that do. The customer sets only a key.
    The router uses the endpoint of the deployment. A client device cannot call it.

    Args:
        body (ProviderKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ProviderKey
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ProviderKeyRequest,
) -> Response[ErrorResponse | ProviderKey]:
    """Store a provider key

     Stores a key for the customer's own account at a vendor (bring your own key, BYOK). The key replaces
    the stored key for the provider in the region. The router stores it encrypted and never returns it.
    From the next request, the router tries each model of this provider in this region with the key of
    the customer first. If that fails, the router tries the instance of the deployment next, as any next
    candidate. The vendor bills the customer for the work on the key of the customer. The router charges
    its BYOK price, by default a fee of 20% of the cost at the vendor rates. With a turbopuffer key, the
    router stores each knowledge base that the customer writes for the first time after this in the
    turbopuffer account of the customer. With a daytona key, the router makes the sandboxes of the
    customer in their own Daytona organization. For a provider that takes no keys of customers, the
    response is a 400 provider_takes_no_key with the providers that do. The customer sets only a key.
    The router uses the endpoint of the deployment. A client device cannot call it.

    Args:
        body (ProviderKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | ProviderKey]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: ProviderKeyRequest,
) -> ErrorResponse | ProviderKey | None:
    """Store a provider key

     Stores a key for the customer's own account at a vendor (bring your own key, BYOK). The key replaces
    the stored key for the provider in the region. The router stores it encrypted and never returns it.
    From the next request, the router tries each model of this provider in this region with the key of
    the customer first. If that fails, the router tries the instance of the deployment next, as any next
    candidate. The vendor bills the customer for the work on the key of the customer. The router charges
    its BYOK price, by default a fee of 20% of the cost at the vendor rates. With a turbopuffer key, the
    router stores each knowledge base that the customer writes for the first time after this in the
    turbopuffer account of the customer. With a daytona key, the router makes the sandboxes of the
    customer in their own Daytona organization. For a provider that takes no keys of customers, the
    response is a 400 provider_takes_no_key with the providers that do. The customer sets only a key.
    The router uses the endpoint of the deployment. A client device cannot call it.

    Args:
        body (ProviderKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | ProviderKey
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
