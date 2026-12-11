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
        code (str): The code of the failure, for a program. Each type has a default code: invalid_request,
            unauthenticated, forbidden, payment_required, not_found, method_not_allowed, not_acceptable, conflict, gone,
            payload_too_large, unsupported_media_type, rate_limited, internal_error, unavailable and timeout. A failure has
            the default code of its type when no other code is more specific. A 404 always has the code not_found. The
            message gives the details of each failure. The router can add more codes. A client must handle a code that is
            not in this list. The other codes are: validation_failed (400: exception_fields gives each incorrect field),
            missing_customer, missing_organization, server_side_only, permission_denied (403: the token does not give a
            permission that the request needs), not_configured (400: this deployment does not have the feature),
            unsynced_changes (a sync with a check would write over the edits of another person), name_taken (409: use a
            different name), role_taken (409: another agent config has the role), import_running (409: try again after the
            current import of the app ends), channel_connection_taken (409: another agent config binds the channel
            connection), call_unanswered (409: nobody answered the call), call_not_confirmed (503: the phone vendor did not
            confirm the call: do not place it again at once), call_refused (403: the router refused a call to the number: a
            retry does not fix this), sandbox_minutes_reached (403: the sandboxed app used its call minutes for the day),
            no_oauth_client (400: the connector has no OAuth client), scope_subset_outdated (409: the scopes that the app
            asks its users for do not cover what the request needs: set them again with PUT
            /v1/agents/connectors/{id}/scopes), invalid_config (400: the agent config cannot start a session),
            tool_not_configured (400: a function is in no tool group of the agent config), insufficient_credits (402: the
            organization has no credit), top_up_required (402: the organization has only trial credit), system_limit_reached
            (402: the organization reached its hard spend limit for the day or the month), spend_limit_reached (402: a spend
            limit is spent until its reset), user_limit_reached (429: a spend limit on the end user is spent: see Retry-
            After), spend_check_unavailable (503: the router cannot check the spend now: see Retry-After), budget_moved
            (400: use a spend limit, not a budget in a policy), limit_above_parent (400: the limit is above a limit of its
            parent), limit_exists (409: the subject already has a limit at that level and interval), no_limit (409: the
            subject has no spend limit: make one first), use_team (400: use the team field for a team), invalid_expiry (400:
            expires_at must be in the future and at most 366 days away), too_many_grants (409: the organization has the
            maximum of 20 live grants), tier_limit_reached (400: the work is above a tier limit of the organization:
            context.limit gives the limit), account_suspended (403: the organization is suspended: contact support),
            telephony_suspended (403: the telephony of the app is suspended: contact support), verification_required (403:
            verify the organization in the Stream dashboard), wrong_region (403: send the request again to the URL in the
            Stream-Region-URL header), phone_number_needs_address (400: the phone number needs a verified address: select
            another number), phone_vendor_failed (503: the phone vendor did not complete the request), phone_number_settling
            (409: release the new phone number again in a minute), phone_number_held_elsewhere (409: another app has the
            phone number), phone_taken (409: another user of the app has the phone number), concurrency_limited (429: the
            app has the maximum number of runs in progress: see Retry-After), shard_unavailable (503: no region can do the
            work now), model_failed (503: the model failed or gave no answer), prompt_injection (400: the prompt injection
            screen refused the input: a retry does not fix this), prompt_injection_unchecked (503: the prompt injection
            screen could not check the input in time), image_unavailable (400: the router could not get the image, or it is
            not a JPEG, PNG, WebP or GIF), invalid_image (400: the image is not a JPEG, PNG, WebP or GIF),
            document_too_large (413: a file has too many pages or too much text), document_unreadable (400: the router
            cannot read the file), invalid_usage_categories (400: the usage categories of the token are not valid),
            memory_unavailable (503: the memory store deleted nothing: try again later), knowledge_base_in_use (409: agent
            configs use the knowledge base), carded_session_to_native (400: a session with episode cards cannot change to a
            speech-to-speech model), provider_takes_no_key (400: the provider does not accept the key of a customer),
            campaign_locked (409: the state of the campaign does not allow the change), campaign_not_ready (400: the
            campaign does not have what it needs to call people), consent_required (400: set consent to true),
            contact_duplicate (409: another contact of the campaign has the same to_number), branch_limit_reached (409: the
            conversation has 100 edit and regenerate points: continue in a new chat), branch_too_long (409: the branch has
            more than 100 messages to send again: continue in a new chat), branch_unavailable (410: the copies of the hidden
            branch were deleted), switch_unfinished (409: a branch switch did not complete: try again). Scheduled tasks also
            have invalid_schedule, schedule_in_past, schedule_too_far, invalid_timezone, timezone_unknown, invalid_repeat,
            interval_too_short, too_many_tasks (409) and task_changed (409: read the task again and retry). The price list
            operations of Stream staff also have invalid_price, price_meters_mismatch, price_tiers_mismatch, sku_in_use and
            sku_changed (400), confirmation_required (409: set confirm to true), idempotency_key_reused,
            price_change_in_force and price_change_exists (409), and price_list_not_seeded and price_list_busy (503).
        doc_url (str): Deprecated: always empty.
        message (str): The description of the failure, for a person. The text can change. A program must use code.
        type_ (ErrorType): The kind of failure. Each type has one HTTP status: "invalid_request" 400, "authentication"
            401, "payment_required" 402, "permission" 403, "not_found" 404, "method_not_allowed" 405, "not_acceptable" 406,
            "conflict" 409, "gone" 410, "payload_too_large" 413, "unsupported_media_type" 415, "rate_limited" 429,
            "internal" 500, "unavailable" 503, "timeout" 504.
        context (ErrorContext | Unset):
        exception_fields (ErrorDetailExceptionFields | Unset): The fields of the request that caused the failure, with
            any code. Each key is the path of a field in the request JSON, with dots between the parts. An array index is a
            part, for example skills.0.name. The path of a query parameter starts with "query.", for example query.limit.
            Each value is a text to show at that field, usually a sentence for a person.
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
