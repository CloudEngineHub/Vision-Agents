import datetime
from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.granularity import Granularity
from ...models.modality import Modality
from ...models.stats_bucket import StatsBucket
from ...types import UNSET, Response, Unset


def _get_kwargs(
    modality: Modality,
    *,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    json_granularity: str | Unset = UNSET
    if not isinstance(granularity, Unset):
        json_granularity = granularity.value

    params["granularity"] = json_granularity

    json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to = to.isoformat()
    params["to"] = json_to

    json_tag: list[str] | Unset = UNSET
    if not isinstance(tag, Unset):
        json_tag = tag

    params["tag"] = json_tag

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/{modality}/stats".format(
            modality=quote(str(modality), safe=""),
        ),
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | list[StatsBucket] | None:
    if response.status_code == 200:
        response_200 = []
        _response_200 = response.json()
        for response_200_item_data in _response_200:
            response_200_item = StatsBucket.from_dict(response_200_item_data)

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
) -> Response[ErrorResponse | list[StatsBucket]]:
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
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
) -> Response[ErrorResponse | list[StatsBucket]]:
    """Get the usage of a modality

     Returns the usage of the calling app for the modality. A client device cannot call it.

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
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[StatsBucket]]
    """

    kwargs = _get_kwargs(
        modality=modality,
        granularity=granularity,
        from_=from_,
        to=to,
        tag=tag,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
) -> ErrorResponse | list[StatsBucket] | None:
    """Get the usage of a modality

     Returns the usage of the calling app for the modality. A client device cannot call it.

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
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[StatsBucket]
    """

    return sync_detailed(
        modality=modality,
        client=client,
        granularity=granularity,
        from_=from_,
        to=to,
        tag=tag,
    ).parsed


async def asyncio_detailed(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
) -> Response[ErrorResponse | list[StatsBucket]]:
    """Get the usage of a modality

     Returns the usage of the calling app for the modality. A client device cannot call it.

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
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | list[StatsBucket]]
    """

    kwargs = _get_kwargs(
        modality=modality,
        granularity=granularity,
        from_=from_,
        to=to,
        tag=tag,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    modality: Modality,
    *,
    client: AuthenticatedClient | Client,
    granularity: Granularity | Unset = UNSET,
    from_: datetime.datetime,
    to: datetime.datetime,
    tag: list[str] | Unset = UNSET,
) -> ErrorResponse | list[StatsBucket] | None:
    """Get the usage of a modality

     Returns the usage of the calling app for the modality. A client device cannot call it.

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
        granularity (Granularity | Unset):
        from_ (datetime.datetime): The start of the window. The window includes this time.
        to (datetime.datetime): The end of the window. The window does not include this time. With
            granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days
            or shorter. The part of the window after now does not count toward this limit. If from or
            to is not at the start of a bucket, the response can include all of that bucket.
        tag (list[str] | Unset): Cost labels, each in the format key:value. Only requests with all
            these labels count. Repeat the parameter for each label.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | list[StatsBucket]
    """

    return (
        await asyncio_detailed(
            modality=modality,
            client=client,
            granularity=granularity,
            from_=from_,
            to=to,
            tag=tag,
        )
    ).parsed
