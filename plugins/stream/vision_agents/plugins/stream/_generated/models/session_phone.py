from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.session_voicemail import SessionVoicemail


T = TypeVar("T", bound="SessionPhone")


@_attrs_define
class SessionPhone:
    """The phone number of a session. With it, the agent can transfer the call.

    Attributes:
        number (str): One of your own phone numbers, in E.164 format, for example +15551234567.
        vendor (str | Unset): The vendor that carries the outbound call.
        vendor_call_id (str | Unset): The ID of the outbound call at the vendor, for a call that the agent placed.
            Without it, the agent cannot press keys.
        voicemail (SessionVoicemail | Unset): The action of the agent when an answering machine answers.
    """

    number: str
    vendor: str | Unset = UNSET
    vendor_call_id: str | Unset = UNSET
    voicemail: SessionVoicemail | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        number = self.number

        vendor = self.vendor

        vendor_call_id = self.vendor_call_id

        voicemail: dict[str, Any] | Unset = UNSET
        if not isinstance(self.voicemail, Unset):
            voicemail = self.voicemail.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "number": number,
            }
        )
        if vendor is not UNSET:
            field_dict["vendor"] = vendor
        if vendor_call_id is not UNSET:
            field_dict["vendor_call_id"] = vendor_call_id
        if voicemail is not UNSET:
            field_dict["voicemail"] = voicemail

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.session_voicemail import SessionVoicemail

        d = dict(src_dict)
        number = d.pop("number")

        vendor = d.pop("vendor", UNSET)

        vendor_call_id = d.pop("vendor_call_id", UNSET)

        _voicemail = d.pop("voicemail", UNSET)
        voicemail: SessionVoicemail | Unset
        if isinstance(_voicemail, Unset):
            voicemail = UNSET
        else:
            voicemail = SessionVoicemail.from_dict(_voicemail)

        session_phone = cls(
            number=number,
            vendor=vendor,
            vendor_call_id=vendor_call_id,
            voicemail=voicemail,
        )

        session_phone.additional_properties = d
        return session_phone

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
