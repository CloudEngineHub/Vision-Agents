from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.error_type import ErrorType
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.error_context import ErrorContext
    from ..models.error_detail_exception_fields import ErrorDetailExceptionFields


T = TypeVar("T", bound="ErrorDetail")


@_attrs_define
class ErrorDetail:
    """
    Attributes:
        code (str): What went wrong, for a program to branch on. Each type has a code with the same name:
            invalid_request, unauthenticated, forbidden, payment_required, not_found, method_not_allowed, not_acceptable,
            conflict, gone, payload_too_large, unsupported_media_type, rate_limited, internal_error, unavailable and
            timeout. A failure has the code of its type when no other code is more specific. A 404 always has the code
            not_found. It is the code of each resource that does not exist, a session included. The other codes are
            validation_failed, missing_customer, missing_organization, server_side_only, permission_denied (a 403: the
            caller's token does not give the permission that the operation or a feature of the session needs. The message
            names each missing permission), not_configured (a 400: this deployment does not have the feature),
            unsynced_changes (a sync with a check would write over the edits of another person), name_taken (a 409: another
            agent config, router config or voice already has the name. For a skill, another skill of the same agent config
            has it. Use a different name), import_running (a 409: an import of the app already runs on this router. The
            router runs one import at a time. The same import can succeed after the first one ends),
            channel_connection_taken (a 409: another live agent config binds the channel connection as fixed. One agent
            answers the messages of a channel connection. The message names that config), call_unanswered (a 409: nobody
            answered the call for a phone session. The message shows how the call ended: busy, no_answer, failed or
            canceled. The router refuses to open the session. If the status came while the agent joined the call, the router
            ends the session immediately. The router keeps the session as ended), call_not_confirmed (a 503: the phone
            vendor did not confirm a call or a transfer. The call can still ring. Do not place it again at once),
            call_refused (a 403: the router refused a call or a transfer to the number. Examples are a person who opted out,
            a number that is not a sandbox recipient and a premium-rate number. The message gives the reason. A retry with
            the same number does not fix this), sandbox_minutes_reached (a 403: a sandboxed app used all its call minutes
            for the day, so the router refused a call or a transfer. The minutes are available again the next day),
            no_oauth_client (a 400: a consent found no OAuth client for the connector. The message names each way that the
            app can give the connector a client), invalid_config (a 400: an agent config that a run names does not start a
            session), tool_not_configured (a 400: a session under an agent config got a function that no tool group of the
            config names. The message names the function), insufficient_credits (a 402: the credit of the organization is
            spent. The router refuses work that costs money until the organization adds credit. The router still serves a
            model that costs nothing), system_limit_reached (a 402: the organization reached its spend hard limit for the
            day or the month. The credit does not change this. The message gives the interval, the amount and the time of
            the reset), spend_limit_reached (a 402: one of the spend limits of the organization is spent. The limit can be
            on the organization, an app, a key, a usage category or a team. The message gives the limit and the time of its
            reset. Until then, the router refuses a retry), user_limit_reached (a 429: a spend limit on the end user of the
            request is spent. This stops only that user. Retry-After contains the number of seconds until the window of the
            limit ends), spend_check_unavailable (a 503: for a short time, the router could not share the spend of the
            organization with the other routers. Until it can, the router refuses work that costs money. The router still
            serves a model that costs nothing. Retry-After contains the number of seconds to wait), budget_moved (a 400: a
            policy sent a budget. Spend limits replaced budgets), limit_above_parent (a 400: a spend limit is above a limit
            of its parent in the same interval. The message names the limit of the parent), limit_exists (a 409: the subject
            already has a limit at that level and interval. The message gives the ID of that limit), no_limit (a 409: the
            subject has no spend limit to reset or to grant past. Make a limit first), use_team (a 400: the request sent a
            category that starts with team:. Use the team field for a team), invalid_expiry (a 400: the expires_at of a
            grant is not in the future, or it is more than 366 days away), too_many_grants (a 409: the organization has 20
            live grants, which is the maximum), tier_limit_reached (a 400: the tier limits of the organization refuse the
            work. context.limit contains the name of the limit. For a call or a transfer, the limit can be a country that
            the tier does not reach. It can also be the minutes of the day, the recipients of the day or the calls at the
            same time. For an agent config, the limit can be a sandbox that is larger or more open than the sandbox limits
            of the organization. The message names the tier and the limit), account_suspended (a 403: the organization is
            suspended. The router refuses each request until Stream restores the organization. This includes a request for a
            model that costs nothing. The message says: contact support), concurrency_limited (a 429: the app has the
            maximum number of runs in progress. Retry-After contains the number of seconds to wait), model_failed (a 503:
            the model failed or gave no answer), prompt_injection (a 400: the prompt injection screen refused the input of a
            run or a tool result that it read. A retry with the same input does not fix this), prompt_injection_unchecked (a
            503: the policy fails closed on the prompt injection screen. The screen could not check the input of a run or a
            tool result in time. The router held the response. The same request can succeed later), image_unavailable (a
            400: the router could not get an image that a run received, or the image is not a JPEG, PNG, WebP or GIF. A
            retry with the same image does not fix this), invalid_image (a 400: the bytes of an image are not a JPEG, PNG,
            WebP or GIF. This applies also when the declared media type says that they are. Send the image in one of those
            formats), document_too_large (a 413: a file sent with a response has too many pages or too much text. This
            applies to the file alone, or together with the files that the conversation has. The message gives the limit),
            document_unreadable (a 400: the router could not read a file sent with a response. Examples are a file with a
            password, a damaged file and a file with no text. A retry with the same file does not fix this),
            invalid_usage_categories (a 400: the usage categories of the request are not valid. The request names them in
            the usage_categories and team claims of the token. This error occurs when there are more than 10 categories. It
            also occurs when a category is not 1 to 64 characters of A-Z, a-z, 0-9, _ . : -. It also occurs when more than
            one category names a team, or when the team has more than 59 characters), memory_unavailable (a 503: the memory
            store could not delete the data that the request named. The router deleted nothing, and the same request can
            succeed later), provider_takes_no_key (a 400: the request puts a key for a provider that never works on a
            customer's own key here. The message names the providers that take a key), campaign_locked (a 409: the state of
            the campaign does not allow the change. Examples are a change to the sequence of a launched campaign, and a
            resume of a running campaign), campaign_not_ready (a 400: a launch found that the campaign does not have what it
            needs to call people. The message shows what is missing), consent_required (a 400: a launch did not say that the
            people of the campaign agreed to get calls), branch_limit_reached (a 409: the conversation has the maximum
            number of edit and regenerate points that Stream Chat keeps, 100. The router refuses a regenerate or an edit.
            Continue the conversation in a new chat. Questions and reads continue to work), branch_too_long (a 409: the
            branch that an activation would bring back has more than 100 messages to send again. Continue the conversation
            in a new chat), branch_unavailable (a 410: an operation, such as a memory truncate, deleted the copies of a
            hidden branch. You cannot read the branch or bring it back), wrong_region (a 403: the app keeps its requests in
            one geography, and this request reached Stream through a region outside it. Send the request again to the URL in
            the Stream-Region-URL header), and switch_unfinished (a 409: a regenerate, an edit or an activation of the
            session failed after Stream Chat possibly rewound. The router cannot complete the switch because Stream Chat
            does not answer. Until it completes, the router refuses the questions, regenerates, edits and activations of the
            session. Try again: each of them first tries to complete the switch. The refusals stop when Stream Chat
            answers). A scheduled task also has invalid_schedule (the router cannot read the schedule: at and in both or
            neither, a date, time or duration that does not parse, or until without repeat), schedule_in_past,
            schedule_too_far (a one-shot, or an in, more than one year ahead), invalid_timezone, timezone_unknown (the
            request gave no zone, and the user and the config have no zone), invalid_repeat, interval_too_short (a run moved
            to less than 15 minutes from now, and earlier than the run that it replaces), too_many_tasks (a 409: the user
            has the maximum number of active tasks) and task_changed (a 409: the task changed between the read and the save
            of the request. Another edit, a pause or a delivery changed it. The router saved nothing. Read the task again
            and retry). The router can add more codes. A client must expect a code that it does not know.
        doc_url (str): Where the code is explained.
        message (str): What went wrong, for a person to read. Its wording may change; branch on code.
        type_ (ErrorType): The kind of failure, which decides the status it is answered with: invalid_request 400,
            authentication 401, payment_required 402, permission 403, not_found 404, method_not_allowed 405, not_acceptable
            406, conflict 409, gone 410, payload_too_large 413, unsupported_media_type 415, rate_limited 429, internal 500,
            unavailable 503, timeout 504.
        context (ErrorContext | Unset):
        exception_fields (ErrorDetailExceptionFields | Unset): The fields of the request that the failure is about. It
            is present with any code when the failure is about one or more fields. Each key is the path of a field in the
            JSON of the request. The path is the names of the field and of the objects that contain it, joined with dots. An
            array index is a name in the path (skills.0.name). The path of a query parameter starts with query.
            (query.limit). Each value is a text to show at that field. Most values are a sentence for a person.
    """

    code: str
    doc_url: str
    message: str
    type_: ErrorType
    context: ErrorContext | Unset = UNSET
    exception_fields: ErrorDetailExceptionFields | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        code = self.code

        doc_url = self.doc_url

        message = self.message

        type_ = self.type_.value

        context: dict[str, Any] | Unset = UNSET
        if not isinstance(self.context, Unset):
            context = self.context.to_dict()

        exception_fields: dict[str, Any] | Unset = UNSET
        if not isinstance(self.exception_fields, Unset):
            exception_fields = self.exception_fields.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "code": code,
                "doc_url": doc_url,
                "message": message,
                "type": type_,
            }
        )
        if context is not UNSET:
            field_dict["context"] = context
        if exception_fields is not UNSET:
            field_dict["exception_fields"] = exception_fields

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.error_context import ErrorContext
        from ..models.error_detail_exception_fields import ErrorDetailExceptionFields

        d = dict(src_dict)
        code = d.pop("code")

        doc_url = d.pop("doc_url")

        message = d.pop("message")

        type_ = ErrorType._decode(d.pop("type"))

        _context = d.pop("context", UNSET)
        context: ErrorContext | Unset
        if isinstance(_context, Unset):
            context = UNSET
        else:
            context = ErrorContext.from_dict(_context)

        _exception_fields = d.pop("exception_fields", UNSET)
        exception_fields: ErrorDetailExceptionFields | Unset
        if isinstance(_exception_fields, Unset):
            exception_fields = UNSET
        else:
            exception_fields = ErrorDetailExceptionFields.from_dict(_exception_fields)

        error_detail = cls(
            code=code,
            doc_url=doc_url,
            message=message,
            type_=type_,
            context=context,
            exception_fields=exception_fields,
        )

        error_detail.additional_properties = d
        return error_detail

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
