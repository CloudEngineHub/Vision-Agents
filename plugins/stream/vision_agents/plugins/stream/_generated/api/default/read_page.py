from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.ocr_request import OcrRequest
from ...models.ocr_result import OcrResult
from ...types import Response


def _get_kwargs(
    *,
    body: OcrRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/ocr",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | OcrResult | None:
    if response.status_code == 200:
        response_200 = OcrResult.from_dict(response.json())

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
) -> Response[ErrorResponse | OcrResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: OcrRequest,
) -> Response[ErrorResponse | OcrResult]:
    """Read a page

     Reads the text of one page and returns it as Markdown. The router selects the model from
    options.target or options.providers. If a model fails or takes more than 45 seconds, the router
    tries the next model. With ocr-default, an OCR model reads the page, with vision language models as
    fallbacks. With ocr-vision, only vision language models read the page. With ocr-figures, the models
    that summarize figures best read the page. If the reading fails, the response is a 200 with the
    status failed. The router does not store the result. A client device cannot call it.

    Args:
        body (OcrRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | OcrResult]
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
    body: OcrRequest,
) -> ErrorResponse | OcrResult | None:
    """Read a page

     Reads the text of one page and returns it as Markdown. The router selects the model from
    options.target or options.providers. If a model fails or takes more than 45 seconds, the router
    tries the next model. With ocr-default, an OCR model reads the page, with vision language models as
    fallbacks. With ocr-vision, only vision language models read the page. With ocr-figures, the models
    that summarize figures best read the page. If the reading fails, the response is a 200 with the
    status failed. The router does not store the result. A client device cannot call it.

    Args:
        body (OcrRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | OcrResult
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: OcrRequest,
) -> Response[ErrorResponse | OcrResult]:
    """Read a page

     Reads the text of one page and returns it as Markdown. The router selects the model from
    options.target or options.providers. If a model fails or takes more than 45 seconds, the router
    tries the next model. With ocr-default, an OCR model reads the page, with vision language models as
    fallbacks. With ocr-vision, only vision language models read the page. With ocr-figures, the models
    that summarize figures best read the page. If the reading fails, the response is a 200 with the
    status failed. The router does not store the result. A client device cannot call it.

    Args:
        body (OcrRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | OcrResult]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: OcrRequest,
) -> ErrorResponse | OcrResult | None:
    """Read a page

     Reads the text of one page and returns it as Markdown. The router selects the model from
    options.target or options.providers. If a model fails or takes more than 45 seconds, the router
    tries the next model. With ocr-default, an OCR model reads the page, with vision language models as
    fallbacks. With ocr-vision, only vision language models read the page. With ocr-figures, the models
    that summarize figures best read the page. If the reading fails, the response is a 200 with the
    status failed. The router does not store the result. A client device cannot call it.

    Args:
        body (OcrRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | OcrResult
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
