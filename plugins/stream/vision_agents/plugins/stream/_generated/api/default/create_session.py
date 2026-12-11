from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_session_request import CreateSessionRequest
from ...models.error_response import ErrorResponse
from ...models.session import Session
from ...types import Response


def _get_kwargs(
    *,
    body: CreateSessionRequest,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/sessions",
    }

    _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | Session | None:
    if response.status_code == 201:
        response_201 = Session.from_dict(response.json())

        return response_201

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

    if response.status_code == 409:
        response_409 = ErrorResponse.from_dict(response.json())

        return response_409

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
) -> Response[ErrorResponse | Session]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateSessionRequest,
) -> Response[ErrorResponse | Session]:
    """Create a session

     Creates a session of an agent. If start_voice is true, the operation returns when the agent is on
    the call. The router sends each call of a tool that you declare in the request to the events socket.
    The caller answers each call.
    If the Stream call in call does not exist, the agent creates it when it joins. If that call is in a
    different Stream app from the session, the response is a 400 invalid_request. If the Stream app of
    the session is shared with other customers, the session cannot set call: the response is a 403
    forbidden.
    For a server-side caller, each connection in connector_bindings must be a connection of the user in
    the user_id claim of the token. You cannot set a connection for a binding that has a fixed
    connection. If the caller has no connection or more than one for a required binding, the session
    fails. For an optional binding, the session leaves the binding out and sends a connector_unavailable
    event (no_selection).
    The router stores instructions only for the running session. A fork that sets config_id and a fork
    of a session that does not run now use the instructions of the agent config. So does a text session
    that continues in another router process.
    If the session starts with a floor_control model, it uses that model again when it opens again.
    Otherwise, it uses the floor_control of the agent config at that time.
    The session stores return_url, also for a continued session and a fork.
    With the prefix "custom:" in voice, the router refuses a name that is not one of your voices.
    Without the prefix, the router passes such a name to the voice library of the provider.
    For phone.voicemail: if the vendor gives no verdict and nobody speaks to the agent for 40 seconds
    after the answer, the call counts as a machine. The agent ends a call to a fax. A speech-to-speech
    session must not set the action leave_message.
    A client device can call it.

    Args:
        body (CreateSessionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Session]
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
    body: CreateSessionRequest,
) -> ErrorResponse | Session | None:
    """Create a session

     Creates a session of an agent. If start_voice is true, the operation returns when the agent is on
    the call. The router sends each call of a tool that you declare in the request to the events socket.
    The caller answers each call.
    If the Stream call in call does not exist, the agent creates it when it joins. If that call is in a
    different Stream app from the session, the response is a 400 invalid_request. If the Stream app of
    the session is shared with other customers, the session cannot set call: the response is a 403
    forbidden.
    For a server-side caller, each connection in connector_bindings must be a connection of the user in
    the user_id claim of the token. You cannot set a connection for a binding that has a fixed
    connection. If the caller has no connection or more than one for a required binding, the session
    fails. For an optional binding, the session leaves the binding out and sends a connector_unavailable
    event (no_selection).
    The router stores instructions only for the running session. A fork that sets config_id and a fork
    of a session that does not run now use the instructions of the agent config. So does a text session
    that continues in another router process.
    If the session starts with a floor_control model, it uses that model again when it opens again.
    Otherwise, it uses the floor_control of the agent config at that time.
    The session stores return_url, also for a continued session and a fork.
    With the prefix "custom:" in voice, the router refuses a name that is not one of your voices.
    Without the prefix, the router passes such a name to the voice library of the provider.
    For phone.voicemail: if the vendor gives no verdict and nobody speaks to the agent for 40 seconds
    after the answer, the call counts as a machine. The agent ends a call to a fax. A speech-to-speech
    session must not set the action leave_message.
    A client device can call it.

    Args:
        body (CreateSessionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Session
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: CreateSessionRequest,
) -> Response[ErrorResponse | Session]:
    """Create a session

     Creates a session of an agent. If start_voice is true, the operation returns when the agent is on
    the call. The router sends each call of a tool that you declare in the request to the events socket.
    The caller answers each call.
    If the Stream call in call does not exist, the agent creates it when it joins. If that call is in a
    different Stream app from the session, the response is a 400 invalid_request. If the Stream app of
    the session is shared with other customers, the session cannot set call: the response is a 403
    forbidden.
    For a server-side caller, each connection in connector_bindings must be a connection of the user in
    the user_id claim of the token. You cannot set a connection for a binding that has a fixed
    connection. If the caller has no connection or more than one for a required binding, the session
    fails. For an optional binding, the session leaves the binding out and sends a connector_unavailable
    event (no_selection).
    The router stores instructions only for the running session. A fork that sets config_id and a fork
    of a session that does not run now use the instructions of the agent config. So does a text session
    that continues in another router process.
    If the session starts with a floor_control model, it uses that model again when it opens again.
    Otherwise, it uses the floor_control of the agent config at that time.
    The session stores return_url, also for a continued session and a fork.
    With the prefix "custom:" in voice, the router refuses a name that is not one of your voices.
    Without the prefix, the router passes such a name to the voice library of the provider.
    For phone.voicemail: if the vendor gives no verdict and nobody speaks to the agent for 40 seconds
    after the answer, the call counts as a machine. The agent ends a call to a fax. A speech-to-speech
    session must not set the action leave_message.
    A client device can call it.

    Args:
        body (CreateSessionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | Session]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: CreateSessionRequest,
) -> ErrorResponse | Session | None:
    """Create a session

     Creates a session of an agent. If start_voice is true, the operation returns when the agent is on
    the call. The router sends each call of a tool that you declare in the request to the events socket.
    The caller answers each call.
    If the Stream call in call does not exist, the agent creates it when it joins. If that call is in a
    different Stream app from the session, the response is a 400 invalid_request. If the Stream app of
    the session is shared with other customers, the session cannot set call: the response is a 403
    forbidden.
    For a server-side caller, each connection in connector_bindings must be a connection of the user in
    the user_id claim of the token. You cannot set a connection for a binding that has a fixed
    connection. If the caller has no connection or more than one for a required binding, the session
    fails. For an optional binding, the session leaves the binding out and sends a connector_unavailable
    event (no_selection).
    The router stores instructions only for the running session. A fork that sets config_id and a fork
    of a session that does not run now use the instructions of the agent config. So does a text session
    that continues in another router process.
    If the session starts with a floor_control model, it uses that model again when it opens again.
    Otherwise, it uses the floor_control of the agent config at that time.
    The session stores return_url, also for a continued session and a fork.
    With the prefix "custom:" in voice, the router refuses a name that is not one of your voices.
    Without the prefix, the router passes such a name to the voice library of the provider.
    For phone.voicemail: if the vendor gives no verdict and nobody speaks to the agent for 40 seconds
    after the answer, the call counts as a machine. The agent ends a call to a fax. A speech-to-speech
    session must not set the action leave_message.
    A client device can call it.

    Args:
        body (CreateSessionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | Session
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
