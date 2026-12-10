from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs() -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/data/export",
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | str | None:
    if response.status_code == 200:
        response_200 = response.text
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

    if response.status_code == 409:
        response_409 = ErrorResponse.from_dict(response.json())

        return response_409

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
) -> Response[ErrorResponse | str]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | str]:
    """Export the data of an app

     Exports the data of the calling app as newline-delimited JSON. Each line is one row: `{"table": ...,
    "row": {...}}`. The last line is `{"cursor": ..., "customer": ..., "at": ...}`. If the export has no
    cursor line, it is not complete: run it again.
    The rows are a snapshot of one moment. The export starts to record the changes of the app, so
    listDataChanges can continue from the cursor.
    The export does not contain API keys, provider keys, custom models, OAuth clients or other secrets:
    add them again on the new deployment. After an import, each connection must be authorized again. The
    export does not contain audio files, for example call recordings. A voice has no recording after an
    import: add a recording and prepare the voice again.
    An app can run one export at a time on a router. A router runs four exports or fewer at a time. An
    export stops after one hour, or when the client does not read a line for one minute. On a deployment
    with regions, the response is a 400 not_configured. If the router runs without authentication, the
    response is a 403. A client device cannot call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | str]
    """

    kwargs = _get_kwargs()

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | str | None:
    """Export the data of an app

     Exports the data of the calling app as newline-delimited JSON. Each line is one row: `{"table": ...,
    "row": {...}}`. The last line is `{"cursor": ..., "customer": ..., "at": ...}`. If the export has no
    cursor line, it is not complete: run it again.
    The rows are a snapshot of one moment. The export starts to record the changes of the app, so
    listDataChanges can continue from the cursor.
    The export does not contain API keys, provider keys, custom models, OAuth clients or other secrets:
    add them again on the new deployment. After an import, each connection must be authorized again. The
    export does not contain audio files, for example call recordings. A voice has no recording after an
    import: add a recording and prepare the voice again.
    An app can run one export at a time on a router. A router runs four exports or fewer at a time. An
    export stops after one hour, or when the client does not read a line for one minute. On a deployment
    with regions, the response is a 400 not_configured. If the router runs without authentication, the
    response is a 403. A client device cannot call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | str
    """

    return sync_detailed(
        client=client,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | str]:
    """Export the data of an app

     Exports the data of the calling app as newline-delimited JSON. Each line is one row: `{"table": ...,
    "row": {...}}`. The last line is `{"cursor": ..., "customer": ..., "at": ...}`. If the export has no
    cursor line, it is not complete: run it again.
    The rows are a snapshot of one moment. The export starts to record the changes of the app, so
    listDataChanges can continue from the cursor.
    The export does not contain API keys, provider keys, custom models, OAuth clients or other secrets:
    add them again on the new deployment. After an import, each connection must be authorized again. The
    export does not contain audio files, for example call recordings. A voice has no recording after an
    import: add a recording and prepare the voice again.
    An app can run one export at a time on a router. A router runs four exports or fewer at a time. An
    export stops after one hour, or when the client does not read a line for one minute. On a deployment
    with regions, the response is a 400 not_configured. If the router runs without authentication, the
    response is a 403. A client device cannot call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | str]
    """

    kwargs = _get_kwargs()

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | str | None:
    """Export the data of an app

     Exports the data of the calling app as newline-delimited JSON. Each line is one row: `{"table": ...,
    "row": {...}}`. The last line is `{"cursor": ..., "customer": ..., "at": ...}`. If the export has no
    cursor line, it is not complete: run it again.
    The rows are a snapshot of one moment. The export starts to record the changes of the app, so
    listDataChanges can continue from the cursor.
    The export does not contain API keys, provider keys, custom models, OAuth clients or other secrets:
    add them again on the new deployment. After an import, each connection must be authorized again. The
    export does not contain audio files, for example call recordings. A voice has no recording after an
    import: add a recording and prepare the voice again.
    An app can run one export at a time on a router. A router runs four exports or fewer at a time. An
    export stops after one hour, or when the client does not read a line for one minute. On a deployment
    with regions, the response is a 400 not_configured. If the router runs without authentication, the
    response is a 403. A client device cannot call it.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | str
    """

    return (
        await asyncio_detailed(
            client=client,
        )
    ).parsed
