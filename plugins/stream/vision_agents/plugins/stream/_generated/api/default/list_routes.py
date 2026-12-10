from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.modality import Modality
from ...models.route import Route
from ...types import Response


def _get_kwargs(
    modality: Modality,
) -> dict[str, Any]:

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/{modality}/routes".format(
            modality=quote(str(modality), safe=""),
        ),
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[Route] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = Route.from_dict(response_200_item_data)

            response_200.append(response_200_item)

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
) -> Response[ErrorResponse | list[Route]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | list[Route]]:
    """List the capability shortcuts

     Lists the capability shortcuts that have a title, in the order that the deployment sets. Each
    shortcut has the models that it resolves to now. A shortcut with no title is not in the list, but
    you can use it as a target. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[Route]]
    """

    kwargs = _get_kwargs(
        modality=modality,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | list[Route] | None:
    """List the capability shortcuts

     Lists the capability shortcuts that have a title, in the order that the deployment sets. Each
    shortcut has the models that it resolves to now. A shortcut with no title is not in the list, but
    you can use it as a target. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[Route]
    """

    return sync_detailed(
        modality=modality,
        client=client,
    ).parsed


async def asyncio_detailed(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> Response[ErrorResponse | list[Route]]:
    """List the capability shortcuts

     Lists the capability shortcuts that have a title, in the order that the deployment sets. Each
    shortcut has the models that it resolves to now. A shortcut with no title is not in the list, but
    you can use it as a target. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[Route]]
    """

    kwargs = _get_kwargs(
        modality=modality,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
) -> ErrorResponse | list[Route] | None:
    """List the capability shortcuts

     Lists the capability shortcuts that have a title, in the order that the deployment sets. Each
    shortcut has the models that it resolves to now. A shortcut with no title is not in the list, but
    you can use it as a target. A client device cannot call it.

    Args:
        modality (Modality): The kind of model or work. With stt, a model changes speech into
            text. With tts, a model changes text into speech. With llm, a language model writes text.
            With sts, one speech-to-speech model hears the user and answers with speech. With search,
            a provider searches the web. With decision_model, a model answers named questions about a
            text with a typed value and a probability. With image, a model makes an image from a
            prompt. With detection, a model finds objects in an image and gives their boxes. With ocr,
            a model gets the text from an image of a page. With memory, the work is the memory store
            of the agent. With knowledge, the work is the knowledge base. With phone, the work is
            phone calls, text messages and 10DLC registration. Only the statistics operations accept
            memory, knowledge and phone.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[Route]
    """

    return (
        await asyncio_detailed(
            modality=modality,
            client=client,
        )
    ).parsed
