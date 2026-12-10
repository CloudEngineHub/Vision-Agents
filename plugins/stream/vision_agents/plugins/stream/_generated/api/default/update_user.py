from http import HTTPStatus
from typing import Any
from urllib.parse import quote

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_user import AgentUser
from ...models.agent_user_request import AgentUserRequest
from ...models.error_response import ErrorResponse
from ...types import Response


def _get_kwargs(
    user_id: str,
    *,
    body: AgentUserRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/v1/agents/users/{user_id}".format(
            user_id=quote(str(user_id), safe=""),
        ),
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> AgentUser | ErrorResponse | None:
    if response.status_code == 200:
        response_200 = AgentUser.from_dict(response.json())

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
) -> Response[AgentUser | ErrorResponse]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUserRequest,
) -> Response[AgentUser | ErrorResponse]:
    """Link a user to a phone number

     Links a user of the app and a phone number as one person. After the link, the app chat of the person
    and their texts and calls from the number share one omni-channel with each agent of the app. The app
    chat and the SMS, WhatsApp and iMessage threads of the number each have access to the episode cards
    of the other. A call from the number has access only to the episode cards of the number. The app
    chat has no access to the cards of the calls. The past of the number before the link is not part of
    the omni-channel. If the agent has episode_cards set to record or on at the time of the link, the
    earlier conversations of the number and a conversation in progress do not move from their omni-
    channel. The app chat of the user has no access to their cards. Otherwise, if the person already had
    an omni-channel for each, both use the older one. The user has no access to the earlier cards of the
    number, including after the agent turns on episode_cards. If the agent has episode_cards set to
    record or on, a session on the SMS, WhatsApp or iMessage thread of the number gets none of the
    messages of the thread from before the link. If you set include_phone_history to true, the user
    reads all of the past of the number. If you set phone_history_since, the user reads the past of the
    number from that time. The user reads this past in the cards of the number and in the sessions on
    its threads. No message moves. If you set both include_phone_history true and phone_history_since,
    the response is a 400. With include_phone_history false and phone_history_since, phone_history_since
    applies. In an app, a user has one number, and a number has one user. If another user of the app has
    the number, the response is a 409 phone_taken. The same user ID in another Stream app is another
    person. If you set the same number again with neither field, nothing changes. A new number replaces
    the old number, and the old number then has no access to the cards of the user. With null, the
    router unlinks the number. That number then has no access to the cards of the user. A client device
    cannot call it.

    Args:
        user_id (str): The Stream user ID of the user in the app chat, from the token of the app.
        body (AgentUserRequest): An end user of the app, identified by the app backend. phone is
            required: a number, or null for no number.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentUser | ErrorResponse]
    """

    kwargs = _get_kwargs(
        user_id=user_id,
        body=body,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUserRequest,
) -> AgentUser | ErrorResponse | None:
    """Link a user to a phone number

     Links a user of the app and a phone number as one person. After the link, the app chat of the person
    and their texts and calls from the number share one omni-channel with each agent of the app. The app
    chat and the SMS, WhatsApp and iMessage threads of the number each have access to the episode cards
    of the other. A call from the number has access only to the episode cards of the number. The app
    chat has no access to the cards of the calls. The past of the number before the link is not part of
    the omni-channel. If the agent has episode_cards set to record or on at the time of the link, the
    earlier conversations of the number and a conversation in progress do not move from their omni-
    channel. The app chat of the user has no access to their cards. Otherwise, if the person already had
    an omni-channel for each, both use the older one. The user has no access to the earlier cards of the
    number, including after the agent turns on episode_cards. If the agent has episode_cards set to
    record or on, a session on the SMS, WhatsApp or iMessage thread of the number gets none of the
    messages of the thread from before the link. If you set include_phone_history to true, the user
    reads all of the past of the number. If you set phone_history_since, the user reads the past of the
    number from that time. The user reads this past in the cards of the number and in the sessions on
    its threads. No message moves. If you set both include_phone_history true and phone_history_since,
    the response is a 400. With include_phone_history false and phone_history_since, phone_history_since
    applies. In an app, a user has one number, and a number has one user. If another user of the app has
    the number, the response is a 409 phone_taken. The same user ID in another Stream app is another
    person. If you set the same number again with neither field, nothing changes. A new number replaces
    the old number, and the old number then has no access to the cards of the user. With null, the
    router unlinks the number. That number then has no access to the cards of the user. A client device
    cannot call it.

    Args:
        user_id (str): The Stream user ID of the user in the app chat, from the token of the app.
        body (AgentUserRequest): An end user of the app, identified by the app backend. phone is
            required: a number, or null for no number.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentUser | ErrorResponse
    """

    return sync_detailed(
        user_id=user_id,
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUserRequest,
) -> Response[AgentUser | ErrorResponse]:
    """Link a user to a phone number

     Links a user of the app and a phone number as one person. After the link, the app chat of the person
    and their texts and calls from the number share one omni-channel with each agent of the app. The app
    chat and the SMS, WhatsApp and iMessage threads of the number each have access to the episode cards
    of the other. A call from the number has access only to the episode cards of the number. The app
    chat has no access to the cards of the calls. The past of the number before the link is not part of
    the omni-channel. If the agent has episode_cards set to record or on at the time of the link, the
    earlier conversations of the number and a conversation in progress do not move from their omni-
    channel. The app chat of the user has no access to their cards. Otherwise, if the person already had
    an omni-channel for each, both use the older one. The user has no access to the earlier cards of the
    number, including after the agent turns on episode_cards. If the agent has episode_cards set to
    record or on, a session on the SMS, WhatsApp or iMessage thread of the number gets none of the
    messages of the thread from before the link. If you set include_phone_history to true, the user
    reads all of the past of the number. If you set phone_history_since, the user reads the past of the
    number from that time. The user reads this past in the cards of the number and in the sessions on
    its threads. No message moves. If you set both include_phone_history true and phone_history_since,
    the response is a 400. With include_phone_history false and phone_history_since, phone_history_since
    applies. In an app, a user has one number, and a number has one user. If another user of the app has
    the number, the response is a 409 phone_taken. The same user ID in another Stream app is another
    person. If you set the same number again with neither field, nothing changes. A new number replaces
    the old number, and the old number then has no access to the cards of the user. With null, the
    router unlinks the number. That number then has no access to the cards of the user. A client device
    cannot call it.

    Args:
        user_id (str): The Stream user ID of the user in the app chat, from the token of the app.
        body (AgentUserRequest): An end user of the app, identified by the app backend. phone is
            required: a number, or null for no number.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[AgentUser | ErrorResponse]
    """

    kwargs = _get_kwargs(
        user_id=user_id,
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    user_id: str,
    *,
    client: AuthenticatedClient | Client,
    body: AgentUserRequest,
) -> AgentUser | ErrorResponse | None:
    """Link a user to a phone number

     Links a user of the app and a phone number as one person. After the link, the app chat of the person
    and their texts and calls from the number share one omni-channel with each agent of the app. The app
    chat and the SMS, WhatsApp and iMessage threads of the number each have access to the episode cards
    of the other. A call from the number has access only to the episode cards of the number. The app
    chat has no access to the cards of the calls. The past of the number before the link is not part of
    the omni-channel. If the agent has episode_cards set to record or on at the time of the link, the
    earlier conversations of the number and a conversation in progress do not move from their omni-
    channel. The app chat of the user has no access to their cards. Otherwise, if the person already had
    an omni-channel for each, both use the older one. The user has no access to the earlier cards of the
    number, including after the agent turns on episode_cards. If the agent has episode_cards set to
    record or on, a session on the SMS, WhatsApp or iMessage thread of the number gets none of the
    messages of the thread from before the link. If you set include_phone_history to true, the user
    reads all of the past of the number. If you set phone_history_since, the user reads the past of the
    number from that time. The user reads this past in the cards of the number and in the sessions on
    its threads. No message moves. If you set both include_phone_history true and phone_history_since,
    the response is a 400. With include_phone_history false and phone_history_since, phone_history_since
    applies. In an app, a user has one number, and a number has one user. If another user of the app has
    the number, the response is a 409 phone_taken. The same user ID in another Stream app is another
    person. If you set the same number again with neither field, nothing changes. A new number replaces
    the old number, and the old number then has no access to the cards of the user. With null, the
    router unlinks the number. That number then has no access to the cards of the user. A client device
    cannot call it.

    Args:
        user_id (str): The Stream user ID of the user in the app chat, from the token of the app.
        body (AgentUserRequest): An end user of the app, identified by the app backend. phone is
            required: a number, or null for no number.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        AgentUser | ErrorResponse
    """

    return (
        await asyncio_detailed(
            user_id=user_id,
            client=client,
            body=body,
        )
    ).parsed
