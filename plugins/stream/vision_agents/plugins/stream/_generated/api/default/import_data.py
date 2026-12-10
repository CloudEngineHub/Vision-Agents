from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.data_import import DataImport
from ...models.error_response import ErrorResponse
from ...types import UNSET, File, Response, Unset


def _get_kwargs(
    *,
    body: File,
    full: bool | Unset = False,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    params: dict[str, Any] = {}

    params["full"] = full

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/data/import",
        "params": params,
    }

    _kwargs["content"] = body.payload
    headers["Content-Type"] = "application/octet-stream"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> DataImport | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = DataImport.from_dict(response.json())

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

    if response.status_code == 413:
        response_413 = ErrorResponse.from_dict(response.json())

        return response_413

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if response.status_code == 503:
        response_503 = ErrorResponse.from_dict(response.json())

        return response_503

    if response.status_code == 504:
        response_504 = ErrorResponse.from_dict(response.json())

        return response_504

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[DataImport | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    full: bool | Unset = False,
) -> Response[DataImport | ErrorResponse]:
    """Import data

     Writes an export, or the changes from listDataChanges, into this deployment. The body is newline-
    delimited JSON. Each line must be 64 MiB or smaller. A line of changes has the field change and no
    field row. The router writes each row under the calling app, for any app in the file. If a row
    refers to a row that the file and the app do not have here, the response is a 400.
    If the app already has data in this deployment, the router refuses the rows of an export with a 409
    conflict, before it writes them. With full=true, the router writes the rows over the stored data.
    With full=true, an import of the same export two times gives the same result as one import. To
    continue an import that stopped, run it again with full=true. The router applies changes with any
    data that the app has.
    If another app on this deployment already has a number of the SIP trunk of this app, the router does
    not write the number. The import continues. The number is not in rows. Add it to a trunk with
    addTrunkNumber after the move.
    An app can run one import at a time on a router. A router runs four imports or fewer at a time. If
    the router runs without authentication, the response is a 403. A client device cannot call it.

    Args:
        full (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DataImport | ErrorResponse]
    """

    kwargs = _get_kwargs(
        body=body,
        full=full,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    full: bool | Unset = False,
) -> DataImport | ErrorResponse | None:
    """Import data

     Writes an export, or the changes from listDataChanges, into this deployment. The body is newline-
    delimited JSON. Each line must be 64 MiB or smaller. A line of changes has the field change and no
    field row. The router writes each row under the calling app, for any app in the file. If a row
    refers to a row that the file and the app do not have here, the response is a 400.
    If the app already has data in this deployment, the router refuses the rows of an export with a 409
    conflict, before it writes them. With full=true, the router writes the rows over the stored data.
    With full=true, an import of the same export two times gives the same result as one import. To
    continue an import that stopped, run it again with full=true. The router applies changes with any
    data that the app has.
    If another app on this deployment already has a number of the SIP trunk of this app, the router does
    not write the number. The import continues. The number is not in rows. Add it to a trunk with
    addTrunkNumber after the move.
    An app can run one import at a time on a router. A router runs four imports or fewer at a time. If
    the router runs without authentication, the response is a 403. A client device cannot call it.

    Args:
        full (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DataImport | ErrorResponse
    """

    return sync_detailed(
        client=client,
        body=body,
        full=full,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    full: bool | Unset = False,
) -> Response[DataImport | ErrorResponse]:
    """Import data

     Writes an export, or the changes from listDataChanges, into this deployment. The body is newline-
    delimited JSON. Each line must be 64 MiB or smaller. A line of changes has the field change and no
    field row. The router writes each row under the calling app, for any app in the file. If a row
    refers to a row that the file and the app do not have here, the response is a 400.
    If the app already has data in this deployment, the router refuses the rows of an export with a 409
    conflict, before it writes them. With full=true, the router writes the rows over the stored data.
    With full=true, an import of the same export two times gives the same result as one import. To
    continue an import that stopped, run it again with full=true. The router applies changes with any
    data that the app has.
    If another app on this deployment already has a number of the SIP trunk of this app, the router does
    not write the number. The import continues. The number is not in rows. Add it to a trunk with
    addTrunkNumber after the move.
    An app can run one import at a time on a router. A router runs four imports or fewer at a time. If
    the router runs without authentication, the response is a 403. A client device cannot call it.

    Args:
        full (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DataImport | ErrorResponse]
    """

    kwargs = _get_kwargs(
        body=body,
        full=full,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: File,
    full: bool | Unset = False,
) -> DataImport | ErrorResponse | None:
    """Import data

     Writes an export, or the changes from listDataChanges, into this deployment. The body is newline-
    delimited JSON. Each line must be 64 MiB or smaller. A line of changes has the field change and no
    field row. The router writes each row under the calling app, for any app in the file. If a row
    refers to a row that the file and the app do not have here, the response is a 400.
    If the app already has data in this deployment, the router refuses the rows of an export with a 409
    conflict, before it writes them. With full=true, the router writes the rows over the stored data.
    With full=true, an import of the same export two times gives the same result as one import. To
    continue an import that stopped, run it again with full=true. The router applies changes with any
    data that the app has.
    If another app on this deployment already has a number of the SIP trunk of this app, the router does
    not write the number. The import continues. The number is not in rows. Add it to a trunk with
    addTrunkNumber after the move.
    An app can run one import at a time on a router. A router runs four imports or fewer at a time. If
    the router runs without authentication, the response is a 403. A client device cannot call it.

    Args:
        full (bool | Unset):  Default: False.
        body (File):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DataImport | ErrorResponse
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            full=full,
        )
    ).parsed
