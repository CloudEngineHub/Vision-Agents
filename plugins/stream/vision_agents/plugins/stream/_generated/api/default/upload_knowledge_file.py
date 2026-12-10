from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.indexed_knowledge_document import IndexedKnowledgeDocument
from ...models.upload_knowledge_file_body import UploadKnowledgeFileBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: UploadKnowledgeFileBody,
    namespace: str,
    source: str | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    params: dict[str, Any] = {}

    params["namespace"] = namespace

    params["source"] = source

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/knowledge/files",
        "params": params,
    }

    _kwargs["files"] = body.to_multipart()

    headers["Content-Type"] = "multipart/form-data; boundary=+++"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | IndexedKnowledgeDocument | None:
    if response.status_code == 202:
        response_202 = IndexedKnowledgeDocument.from_dict(response.json())

        return response_202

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

    if response.status_code == 413:
        response_413 = ErrorResponse.from_dict(response.json())

        return response_413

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
) -> Response[ErrorResponse | IndexedKnowledgeDocument]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: UploadKnowledgeFileBody,
    namespace: str,
    source: str | Unset = UNSET,
) -> Response[ErrorResponse | IndexedKnowledgeDocument]:
    """Upload a knowledge file

     Uploads a file to a knowledge base. Send the file as multipart/form-data, in a part named file.
    Available formats: PDF, DOCX, DOC, XLSX, RTF, ODT, Markdown and plain text. The router finds the
    format from the first bytes of the file. If these bytes show another format, for example an image,
    the response is a 400. If the account cannot pay for the reading, the router refuses the upload
    before it receives the file.
    The response is a 202 with the document in the pending state. The router reads the file in the
    background, and reads scanned pages, figures and pictures with an OCR model. The router bills this
    work. Get the document with getKnowledgeDocument until its state is indexed or failed. A failed
    document has an error with the reason.
    The source identifies the document. An upload with the same source replaces the document. Until the
    router reads the new file, the old passages are still available. The router deletes the file after
    it reads it. A client device cannot call it.

    Args:
        namespace (str):
        source (str | Unset):
        body (UploadKnowledgeFileBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | IndexedKnowledgeDocument]
    """

    kwargs = _get_kwargs(
        body=body,
        namespace=namespace,
        source=source,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    body: UploadKnowledgeFileBody,
    namespace: str,
    source: str | Unset = UNSET,
) -> ErrorResponse | IndexedKnowledgeDocument | None:
    """Upload a knowledge file

     Uploads a file to a knowledge base. Send the file as multipart/form-data, in a part named file.
    Available formats: PDF, DOCX, DOC, XLSX, RTF, ODT, Markdown and plain text. The router finds the
    format from the first bytes of the file. If these bytes show another format, for example an image,
    the response is a 400. If the account cannot pay for the reading, the router refuses the upload
    before it receives the file.
    The response is a 202 with the document in the pending state. The router reads the file in the
    background, and reads scanned pages, figures and pictures with an OCR model. The router bills this
    work. Get the document with getKnowledgeDocument until its state is indexed or failed. A failed
    document has an error with the reason.
    The source identifies the document. An upload with the same source replaces the document. Until the
    router reads the new file, the old passages are still available. The router deletes the file after
    it reads it. A client device cannot call it.

    Args:
        namespace (str):
        source (str | Unset):
        body (UploadKnowledgeFileBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | IndexedKnowledgeDocument
    """

    return sync_detailed(
        client=client,
        body=body,
        namespace=namespace,
        source=source,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: UploadKnowledgeFileBody,
    namespace: str,
    source: str | Unset = UNSET,
) -> Response[ErrorResponse | IndexedKnowledgeDocument]:
    """Upload a knowledge file

     Uploads a file to a knowledge base. Send the file as multipart/form-data, in a part named file.
    Available formats: PDF, DOCX, DOC, XLSX, RTF, ODT, Markdown and plain text. The router finds the
    format from the first bytes of the file. If these bytes show another format, for example an image,
    the response is a 400. If the account cannot pay for the reading, the router refuses the upload
    before it receives the file.
    The response is a 202 with the document in the pending state. The router reads the file in the
    background, and reads scanned pages, figures and pictures with an OCR model. The router bills this
    work. Get the document with getKnowledgeDocument until its state is indexed or failed. A failed
    document has an error with the reason.
    The source identifies the document. An upload with the same source replaces the document. Until the
    router reads the new file, the old passages are still available. The router deletes the file after
    it reads it. A client device cannot call it.

    Args:
        namespace (str):
        source (str | Unset):
        body (UploadKnowledgeFileBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | IndexedKnowledgeDocument]
    """

    kwargs = _get_kwargs(
        body=body,
        namespace=namespace,
        source=source,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: UploadKnowledgeFileBody,
    namespace: str,
    source: str | Unset = UNSET,
) -> ErrorResponse | IndexedKnowledgeDocument | None:
    """Upload a knowledge file

     Uploads a file to a knowledge base. Send the file as multipart/form-data, in a part named file.
    Available formats: PDF, DOCX, DOC, XLSX, RTF, ODT, Markdown and plain text. The router finds the
    format from the first bytes of the file. If these bytes show another format, for example an image,
    the response is a 400. If the account cannot pay for the reading, the router refuses the upload
    before it receives the file.
    The response is a 202 with the document in the pending state. The router reads the file in the
    background, and reads scanned pages, figures and pictures with an OCR model. The router bills this
    work. Get the document with getKnowledgeDocument until its state is indexed or failed. A failed
    document has an error with the reason.
    The source identifies the document. An upload with the same source replaces the document. Until the
    router reads the new file, the old passages are still available. The router deletes the file after
    it reads it. A client device cannot call it.

    Args:
        namespace (str):
        source (str | Unset):
        body (UploadKnowledgeFileBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | IndexedKnowledgeDocument
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
            namespace=namespace,
            source=source,
        )
    ).parsed
