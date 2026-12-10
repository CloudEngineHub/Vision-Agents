from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.classify_request import ClassifyRequest
from ...models.classify_result import ClassifyResult
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    *,
    body: ClassifyRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/classify",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ClassifyResult | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = ClassifyResult.from_dict(response.json())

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

    if response.status_code == 404:
        response_404 = ErrorResponse.from_dict(response.json())

        return response_404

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
) -> Response[ClassifyResult | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ClassifyRequest,
) -> Response[ClassifyResult | ErrorResponse]:
    """Classify text

     Sends questions about state to a classifier model and returns a typed answer for each question, with
    its probabilities. The model gets all questions in one request, and the questions use the tokens of
    state together. If target is not a known model or shortcut, the response is a 404. If the provider
    gets too many requests, the response is a 429. If the provider is overloaded or cannot be reached,
    the response is a 503. After a 429 or a 503, try again later. A client device cannot call it.

    Args:
        body (ClassifyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ClassifyResult | ErrorResponse]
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
    body: ClassifyRequest,
) -> ClassifyResult | ErrorResponse | None:
    """Classify text

     Sends questions about state to a classifier model and returns a typed answer for each question, with
    its probabilities. The model gets all questions in one request, and the questions use the tokens of
    state together. If target is not a known model or shortcut, the response is a 404. If the provider
    gets too many requests, the response is a 429. If the provider is overloaded or cannot be reached,
    the response is a 503. After a 429 or a 503, try again later. A client device cannot call it.

    Args:
        body (ClassifyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ClassifyResult | ErrorResponse
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: ClassifyRequest,
) -> Response[ClassifyResult | ErrorResponse]:
    """Classify text

     Sends questions about state to a classifier model and returns a typed answer for each question, with
    its probabilities. The model gets all questions in one request, and the questions use the tokens of
    state together. If target is not a known model or shortcut, the response is a 404. If the provider
    gets too many requests, the response is a 429. If the provider is overloaded or cannot be reached,
    the response is a 503. After a 429 or a 503, try again later. A client device cannot call it.

    Args:
        body (ClassifyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ClassifyResult | ErrorResponse]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: ClassifyRequest,
) -> ClassifyResult | ErrorResponse | None:
    """Classify text

     Sends questions about state to a classifier model and returns a typed answer for each question, with
    its probabilities. The model gets all questions in one request, and the questions use the tokens of
    state together. If target is not a known model or shortcut, the response is a 404. If the provider
    gets too many requests, the response is a 429. If the provider is overloaded or cannot be reached,
    the response is a 503. After a 429 or a 503, try again later. A client device cannot call it.

    Args:
        body (ClassifyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ClassifyResult | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
