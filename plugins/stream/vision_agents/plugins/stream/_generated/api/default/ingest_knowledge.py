from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.ingest_knowledge_request import IngestKnowledgeRequest
from ...models.ingested_knowledge import IngestedKnowledge
from ...types import Response


def _get_kwargs(
    *,
    body: IngestKnowledgeRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/knowledge",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | IngestedKnowledge | None:
    if response.status_code == 200:
        response_200 = IngestedKnowledge.from_dict(response.json())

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
) -> Response[ErrorResponse | IngestedKnowledge]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: IngestKnowledgeRequest,
) -> Response[ErrorResponse | IngestedKnowledge]:
    """Add documents to a knowledge base

     Adds documents to a knowledge base. An agent that has this namespace in knowledge_namespace of its
    config can look up the passages. The router splits each document into passages. If you add a
    document with the same source again, its new passages replace its old passages. The router skips a
    document that has only whitespace. If a document is deleted during the write, the response is a 409:
    send the request again. A client device cannot call it.

    Args:
        body (IngestKnowledgeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | IngestedKnowledge]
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
    body: IngestKnowledgeRequest,
) -> ErrorResponse | IngestedKnowledge | None:
    """Add documents to a knowledge base

     Adds documents to a knowledge base. An agent that has this namespace in knowledge_namespace of its
    config can look up the passages. The router splits each document into passages. If you add a
    document with the same source again, its new passages replace its old passages. The router skips a
    document that has only whitespace. If a document is deleted during the write, the response is a 409:
    send the request again. A client device cannot call it.

    Args:
        body (IngestKnowledgeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | IngestedKnowledge
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: IngestKnowledgeRequest,
) -> Response[ErrorResponse | IngestedKnowledge]:
    """Add documents to a knowledge base

     Adds documents to a knowledge base. An agent that has this namespace in knowledge_namespace of its
    config can look up the passages. The router splits each document into passages. If you add a
    document with the same source again, its new passages replace its old passages. The router skips a
    document that has only whitespace. If a document is deleted during the write, the response is a 409:
    send the request again. A client device cannot call it.

    Args:
        body (IngestKnowledgeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | IngestedKnowledge]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: IngestKnowledgeRequest,
) -> ErrorResponse | IngestedKnowledge | None:
    """Add documents to a knowledge base

     Adds documents to a knowledge base. An agent that has this namespace in knowledge_namespace of its
    config can look up the passages. The router splits each document into passages. If you add a
    document with the same source again, its new passages replace its old passages. The router skips a
    document that has only whitespace. If a document is deleted during the write, the response is a 409:
    send the request again. A client device cannot call it.

    Args:
        body (IngestKnowledgeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | IngestedKnowledge
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
