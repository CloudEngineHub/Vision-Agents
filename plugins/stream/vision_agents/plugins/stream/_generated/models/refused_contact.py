from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.refused_reason import RefusedReason

T = TypeVar("T", bound="RefusedContact")


@_attrs_define
class RefusedContact:
    """
    Attributes:
        index (int): The index of the contact in the contacts of the request. The first index is 0.
        reason (RefusedReason): Why the router did not add a contact. With invalid_number, the router cannot read the
            number. With duplicate, the campaign or the request already has the number. With invalid_variable, the contact
            has more than 50 variables, a variable name with an incorrect format, or a value that is too long or has a line
            break. With invalid_time_zone, the time zone is not an IANA time zone.
        to_number (str): The number from the request. The router does not change its format.
    """

    index: int
    reason: RefusedReason
    to_number: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        index = self.index

        reason = self.reason.value

        to_number = self.to_number

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "index": index,
                "reason": reason,
                "to_number": to_number,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        index = d.pop("index")

        reason = RefusedReason._decode(d.pop("reason"))

        to_number = d.pop("to_number")

        refused_contact = cls(
            index=index,
            reason=reason,
            to_number=to_number,
        )

        refused_contact.additional_properties = d
        return refused_contact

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
