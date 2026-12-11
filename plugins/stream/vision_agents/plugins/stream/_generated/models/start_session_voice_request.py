from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.session_call import SessionCall


T = TypeVar("T", bound="StartSessionVoiceRequest")


@_attrs_define
class StartSessionVoiceRequest:
    """
    Attributes:
        call (SessionCall | Unset): An existing Stream call, by its type and ID.
        max_duration_seconds (int | Unset): The maximum duration of this voice call in seconds before the router ends it
            automatically. Only a server-side caller can set it. By default, the call keeps the limit of the session or
            agent config (1800 seconds). The value 0 means unlimited.
    """

    call: SessionCall | Unset = UNSET
    max_duration_seconds: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        call: dict[str, Any] | Unset = UNSET
        if not isinstance(self.call, Unset):
            call = self.call.to_dict()

        max_duration_seconds = self.max_duration_seconds

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if call is not UNSET:
            field_dict["call"] = call
        if max_duration_seconds is not UNSET:
            field_dict["max_duration_seconds"] = max_duration_seconds

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.session_call import SessionCall

        d = dict(src_dict)
        _call = d.pop("call", UNSET)
        call: SessionCall | Unset
        if isinstance(_call, Unset):
            call = UNSET
        else:
            call = SessionCall.from_dict(_call)

        max_duration_seconds = d.pop("max_duration_seconds", UNSET)

        start_session_voice_request = cls(
            call=call,
            max_duration_seconds=max_duration_seconds,
        )

        start_session_voice_request.additional_properties = d
        return start_session_voice_request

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
