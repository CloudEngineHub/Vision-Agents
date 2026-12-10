from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.place_call_request_custom import PlaceCallRequestCustom
    from ..models.place_call_request_headers import PlaceCallRequestHeaders
    from ..models.place_call_request_tags import PlaceCallRequestTags


T = TypeVar("T", bound="PlaceCallRequest")


@_attrs_define
class PlaceCallRequest:
    """
    Attributes:
        from_ (str): One of your phone numbers. The person sees this number.
        to (str):
        custom (PlaceCallRequestCustom | Unset): Custom data for the Stream call. The agent in the call can read it. It
            must not have the key phone_number. If the call of the session has no custom data, for example a call that an
            agent made, the call gets this custom data.
        detect_voicemail (bool | Unset): If true, the vendor of the number reports whether an answering machine answers
            the call. For a machine, the agent does the action in the phone.voicemail field of the session. A vendor that
            cannot detect machines ignores it.
        headers (PlaceCallRequestHeaders | Unset): Custom SIP headers for the call to the person. If the vendor cannot
            send SIP headers, the response is a 400.
        initial_digits (str | Unset): Digits to press after the person answers, for example "ww1234#" to get to an
            extension. w is a short pause and W is a long pause. It must have 32 characters or fewer. If the vendor cannot
            press digits at the answer, the response is a 400.
        ring_timeout_seconds (int | Unset): The time in seconds that the phone rings before the vendor stops the call.
            It must be 0 or higher. By default, the phone rings for the default time of the vendor. If the vendor cannot set
            a ring time, the response is a 400.
        session_id (str | Unset): The ID of the session for the call. The router routes the answered call into the
            Stream call agent:<session_id>. Start the session with this ID and start_voice. It must have only letters,
            digits, _ and -, and 64 characters or fewer. By default, the router makes a new ID.
        tags (PlaceCallRequestTags | Unset):
    """

    from_: str
    to: str
    custom: PlaceCallRequestCustom | Unset = UNSET
    detect_voicemail: bool | Unset = UNSET
    headers: PlaceCallRequestHeaders | Unset = UNSET
    initial_digits: str | Unset = UNSET
    ring_timeout_seconds: int | Unset = UNSET
    session_id: str | Unset = UNSET
    tags: PlaceCallRequestTags | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        from_ = self.from_

        to = self.to

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        detect_voicemail = self.detect_voicemail

        headers: dict[str, Any] | Unset = UNSET
        if not isinstance(self.headers, Unset):
            headers = self.headers.to_dict()

        initial_digits = self.initial_digits

        ring_timeout_seconds = self.ring_timeout_seconds

        session_id = self.session_id

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "from": from_,
                "to": to,
            }
        )
        if custom is not UNSET:
            field_dict["custom"] = custom
        if detect_voicemail is not UNSET:
            field_dict["detect_voicemail"] = detect_voicemail
        if headers is not UNSET:
            field_dict["headers"] = headers
        if initial_digits is not UNSET:
            field_dict["initial_digits"] = initial_digits
        if ring_timeout_seconds is not UNSET:
            field_dict["ring_timeout_seconds"] = ring_timeout_seconds
        if session_id is not UNSET:
            field_dict["session_id"] = session_id
        if tags is not UNSET:
            field_dict["tags"] = tags

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.place_call_request_custom import PlaceCallRequestCustom
        from ..models.place_call_request_headers import PlaceCallRequestHeaders
        from ..models.place_call_request_tags import PlaceCallRequestTags

        d = dict(src_dict)
        from_ = d.pop("from")

        to = d.pop("to")

        _custom = d.pop("custom", UNSET)
        custom: PlaceCallRequestCustom | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = PlaceCallRequestCustom.from_dict(_custom)

        detect_voicemail = d.pop("detect_voicemail", UNSET)

        _headers = d.pop("headers", UNSET)
        headers: PlaceCallRequestHeaders | Unset
        if isinstance(_headers, Unset):
            headers = UNSET
        else:
            headers = PlaceCallRequestHeaders.from_dict(_headers)

        initial_digits = d.pop("initial_digits", UNSET)

        ring_timeout_seconds = d.pop("ring_timeout_seconds", UNSET)

        session_id = d.pop("session_id", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: PlaceCallRequestTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = PlaceCallRequestTags.from_dict(_tags)

        place_call_request = cls(
            from_=from_,
            to=to,
            custom=custom,
            detect_voicemail=detect_voicemail,
            headers=headers,
            initial_digits=initial_digits,
            ring_timeout_seconds=ring_timeout_seconds,
            session_id=session_id,
            tags=tags,
        )

        place_call_request.additional_properties = d
        return place_call_request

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
