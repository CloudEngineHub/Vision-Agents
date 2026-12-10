from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.session_page import SessionPage
from ...models.session_query import SessionQuery
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: SessionQuery | Unset = UNSET,
) -> dict[str, Any]:
    headers: dict[str, Any] = {}

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/v1/agents/sessions/query",
    }

    if not isinstance(body, Unset):
        _kwargs["json"] = body.to_dict()

    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | SessionPage | None:
    if response.status_code == 200:
        response_200 = SessionPage.from_dict(response.json())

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
) -> Response[ErrorResponse | SessionPage]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SessionQuery | Unset = UNSET,
) -> Response[ErrorResponse | SessionPage]:
    """Query the sessions

     Lists the running and ended sessions of the caller, with a filter and a sort.

    A filter is an object of fields. All keys of one object must match. `$and` and `$or` each have a
    list of filters, so you can combine and nest conditions:

    - `project_id`: a value, `{"$eq": value}` or `{"$in": [values]}`
    - `agent`: a value or `{"$eq": value}`, the name of the agent config when the session started
    - `text`: `{"$q": "words"}`, a full-text search in the title, description, project and agent name
    - `review_score`: a number from 1 to 5, or `$eq`, `$gt`, `$gte`, `$lt` and `$lte`. Only a server-
    side caller can use it.
    - `user_id`: a value or `{"$eq": value}`. Only a server-side caller can use it.
    - `config_id`: a value or `{"$eq": value}`, the ID of the agent config of the session
    - `state`: `live` or `ended`, as a value or `{"$eq": value}`
    - `created_at`: `{"$gte": time, "$lt": time}`, with one or both bounds, as RFC 3339 times
    - `custom`: an object of string labels that the `custom` of the session must have

    If a filter has another key or operator, the response is a 400. `$and` and `$or` must have 1 to 10
    filters and must nest 3 levels or fewer. `$in` must have 50 values or fewer. A filter must have 30
    field conditions or fewer. `text` and `user_id` must be at the top level or in a top-level `$and`.
    `text` must be in the filter only one time.

    All sessions, pinned first:

    ```json
    {"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": -1}]}
    ```

    The sessions of one agent in one of two projects:

    ```json
    {"filter": {"agent": "support", "$or": [{"project_id": "health"}, {"project_id": "billing"}]}}
    ```

    A search in one project:

    ```json
    {"filter": {"text": {"$q": "refund"}, "project_id": "billing"}}
    ```

    For a server-side caller, the sessions with a low review score and all sessions of two projects,
    lowest score first:

    ```json
    {"filter": {"$or": [{"review_score": {"$lte": 2}}, {"project_id": {"$in": ["vip", "pilot"]}}]},
    "sort": [{"field": "review_score", "direction": 1}]}
    ```

    `sort` is `last_message_at`, `pinned` then `last_message_at`, `review_score` or `relevance`. The
    default is `last_message_at`, descending: the time of the last answer of the agent, or the start of
    the session. Only a server-side caller can use `review_score`. With `review_score`, the sessions
    with no review are last. `relevance` is the only sort of a `text` search. To pin or unpin a session,
    update it.

    A server-side caller gets all sessions of its customer. An end user gets only their own sessions.
    With an `$or`, a session that the caller cannot see is never in the result. An anonymous caller with
    no user gets no sessions.

    The search does not look in the messages of the conversation. To get the next page, set
    `next_cursor` as `cursor` with the same filter and sort. The response has no total count. A client
    device can call it.

    Args:
        body (SessionQuery | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | SessionPage]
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
    body: SessionQuery | Unset = UNSET,
) -> ErrorResponse | SessionPage | None:
    """Query the sessions

     Lists the running and ended sessions of the caller, with a filter and a sort.

    A filter is an object of fields. All keys of one object must match. `$and` and `$or` each have a
    list of filters, so you can combine and nest conditions:

    - `project_id`: a value, `{"$eq": value}` or `{"$in": [values]}`
    - `agent`: a value or `{"$eq": value}`, the name of the agent config when the session started
    - `text`: `{"$q": "words"}`, a full-text search in the title, description, project and agent name
    - `review_score`: a number from 1 to 5, or `$eq`, `$gt`, `$gte`, `$lt` and `$lte`. Only a server-
    side caller can use it.
    - `user_id`: a value or `{"$eq": value}`. Only a server-side caller can use it.
    - `config_id`: a value or `{"$eq": value}`, the ID of the agent config of the session
    - `state`: `live` or `ended`, as a value or `{"$eq": value}`
    - `created_at`: `{"$gte": time, "$lt": time}`, with one or both bounds, as RFC 3339 times
    - `custom`: an object of string labels that the `custom` of the session must have

    If a filter has another key or operator, the response is a 400. `$and` and `$or` must have 1 to 10
    filters and must nest 3 levels or fewer. `$in` must have 50 values or fewer. A filter must have 30
    field conditions or fewer. `text` and `user_id` must be at the top level or in a top-level `$and`.
    `text` must be in the filter only one time.

    All sessions, pinned first:

    ```json
    {"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": -1}]}
    ```

    The sessions of one agent in one of two projects:

    ```json
    {"filter": {"agent": "support", "$or": [{"project_id": "health"}, {"project_id": "billing"}]}}
    ```

    A search in one project:

    ```json
    {"filter": {"text": {"$q": "refund"}, "project_id": "billing"}}
    ```

    For a server-side caller, the sessions with a low review score and all sessions of two projects,
    lowest score first:

    ```json
    {"filter": {"$or": [{"review_score": {"$lte": 2}}, {"project_id": {"$in": ["vip", "pilot"]}}]},
    "sort": [{"field": "review_score", "direction": 1}]}
    ```

    `sort` is `last_message_at`, `pinned` then `last_message_at`, `review_score` or `relevance`. The
    default is `last_message_at`, descending: the time of the last answer of the agent, or the start of
    the session. Only a server-side caller can use `review_score`. With `review_score`, the sessions
    with no review are last. `relevance` is the only sort of a `text` search. To pin or unpin a session,
    update it.

    A server-side caller gets all sessions of its customer. An end user gets only their own sessions.
    With an `$or`, a session that the caller cannot see is never in the result. An anonymous caller with
    no user gets no sessions.

    The search does not look in the messages of the conversation. To get the next page, set
    `next_cursor` as `cursor` with the same filter and sort. The response has no total count. A client
    device can call it.

    Args:
        body (SessionQuery | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | SessionPage
    """

    return sync_detailed(
        client=client,
        body=body,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    body: SessionQuery | Unset = UNSET,
) -> Response[ErrorResponse | SessionPage]:
    """Query the sessions

     Lists the running and ended sessions of the caller, with a filter and a sort.

    A filter is an object of fields. All keys of one object must match. `$and` and `$or` each have a
    list of filters, so you can combine and nest conditions:

    - `project_id`: a value, `{"$eq": value}` or `{"$in": [values]}`
    - `agent`: a value or `{"$eq": value}`, the name of the agent config when the session started
    - `text`: `{"$q": "words"}`, a full-text search in the title, description, project and agent name
    - `review_score`: a number from 1 to 5, or `$eq`, `$gt`, `$gte`, `$lt` and `$lte`. Only a server-
    side caller can use it.
    - `user_id`: a value or `{"$eq": value}`. Only a server-side caller can use it.
    - `config_id`: a value or `{"$eq": value}`, the ID of the agent config of the session
    - `state`: `live` or `ended`, as a value or `{"$eq": value}`
    - `created_at`: `{"$gte": time, "$lt": time}`, with one or both bounds, as RFC 3339 times
    - `custom`: an object of string labels that the `custom` of the session must have

    If a filter has another key or operator, the response is a 400. `$and` and `$or` must have 1 to 10
    filters and must nest 3 levels or fewer. `$in` must have 50 values or fewer. A filter must have 30
    field conditions or fewer. `text` and `user_id` must be at the top level or in a top-level `$and`.
    `text` must be in the filter only one time.

    All sessions, pinned first:

    ```json
    {"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": -1}]}
    ```

    The sessions of one agent in one of two projects:

    ```json
    {"filter": {"agent": "support", "$or": [{"project_id": "health"}, {"project_id": "billing"}]}}
    ```

    A search in one project:

    ```json
    {"filter": {"text": {"$q": "refund"}, "project_id": "billing"}}
    ```

    For a server-side caller, the sessions with a low review score and all sessions of two projects,
    lowest score first:

    ```json
    {"filter": {"$or": [{"review_score": {"$lte": 2}}, {"project_id": {"$in": ["vip", "pilot"]}}]},
    "sort": [{"field": "review_score", "direction": 1}]}
    ```

    `sort` is `last_message_at`, `pinned` then `last_message_at`, `review_score` or `relevance`. The
    default is `last_message_at`, descending: the time of the last answer of the agent, or the start of
    the session. Only a server-side caller can use `review_score`. With `review_score`, the sessions
    with no review are last. `relevance` is the only sort of a `text` search. To pin or unpin a session,
    update it.

    A server-side caller gets all sessions of its customer. An end user gets only their own sessions.
    With an `$or`, a session that the caller cannot see is never in the result. An anonymous caller with
    no user gets no sessions.

    The search does not look in the messages of the conversation. To get the next page, set
    `next_cursor` as `cursor` with the same filter and sort. The response has no total count. A client
    device can call it.

    Args:
        body (SessionQuery | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | SessionPage]
    """

    kwargs = _get_kwargs(
        body=body,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    body: SessionQuery | Unset = UNSET,
) -> ErrorResponse | SessionPage | None:
    """Query the sessions

     Lists the running and ended sessions of the caller, with a filter and a sort.

    A filter is an object of fields. All keys of one object must match. `$and` and `$or` each have a
    list of filters, so you can combine and nest conditions:

    - `project_id`: a value, `{"$eq": value}` or `{"$in": [values]}`
    - `agent`: a value or `{"$eq": value}`, the name of the agent config when the session started
    - `text`: `{"$q": "words"}`, a full-text search in the title, description, project and agent name
    - `review_score`: a number from 1 to 5, or `$eq`, `$gt`, `$gte`, `$lt` and `$lte`. Only a server-
    side caller can use it.
    - `user_id`: a value or `{"$eq": value}`. Only a server-side caller can use it.
    - `config_id`: a value or `{"$eq": value}`, the ID of the agent config of the session
    - `state`: `live` or `ended`, as a value or `{"$eq": value}`
    - `created_at`: `{"$gte": time, "$lt": time}`, with one or both bounds, as RFC 3339 times
    - `custom`: an object of string labels that the `custom` of the session must have

    If a filter has another key or operator, the response is a 400. `$and` and `$or` must have 1 to 10
    filters and must nest 3 levels or fewer. `$in` must have 50 values or fewer. A filter must have 30
    field conditions or fewer. `text` and `user_id` must be at the top level or in a top-level `$and`.
    `text` must be in the filter only one time.

    All sessions, pinned first:

    ```json
    {"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": -1}]}
    ```

    The sessions of one agent in one of two projects:

    ```json
    {"filter": {"agent": "support", "$or": [{"project_id": "health"}, {"project_id": "billing"}]}}
    ```

    A search in one project:

    ```json
    {"filter": {"text": {"$q": "refund"}, "project_id": "billing"}}
    ```

    For a server-side caller, the sessions with a low review score and all sessions of two projects,
    lowest score first:

    ```json
    {"filter": {"$or": [{"review_score": {"$lte": 2}}, {"project_id": {"$in": ["vip", "pilot"]}}]},
    "sort": [{"field": "review_score", "direction": 1}]}
    ```

    `sort` is `last_message_at`, `pinned` then `last_message_at`, `review_score` or `relevance`. The
    default is `last_message_at`, descending: the time of the last answer of the agent, or the start of
    the session. Only a server-side caller can use `review_score`. With `review_score`, the sessions
    with no review are last. `relevance` is the only sort of a `text` search. To pin or unpin a session,
    update it.

    A server-side caller gets all sessions of its customer. An end user gets only their own sessions.
    With an `$or`, a session that the caller cannot see is never in the result. An anonymous caller with
    no user gets no sessions.

    The search does not look in the messages of the conversation. To get the next page, set
    `next_cursor` as `cursor` with the same filter and sort. The response has no total count. A client
    device can call it.

    Args:
        body (SessionQuery | Unset):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | SessionPage
    """

    return (
        await asyncio_detailed(
            client=client,
            body=body,
        )
    ).parsed
