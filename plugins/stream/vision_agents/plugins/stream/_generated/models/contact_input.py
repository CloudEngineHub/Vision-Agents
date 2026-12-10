from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.contact_input_variables import ContactInputVariables


T = TypeVar("T", bound="ContactInput")


@_attrs_define
class ContactInput:
    """
    Attributes:
        to_number (str): The phone number of the contact, with or without a country code.
        instructions (str | Unset): Instructions for the agent for this contact, added to the instructions of the agent
            config. If one value has more than 2000 characters, the response is a 400. The router adds no contacts.
        time_zone (str | Unset): The IANA time zone of the contact. With the time zone mode contact, the router uses it
            before the time zone of the phone number.
        variables (ContactInputVariables | Unset): The values for the {{variable}} placeholders. A name must start with
            a lowercase letter, have only lowercase letters, digits and underscores, and have 64 characters or fewer. The
            map must have 50 items or fewer. Each value must have 1000 characters or fewer and no line breaks.
    """

    to_number: str
    instructions: str | Unset = UNSET
    time_zone: str | Unset = UNSET
    variables: ContactInputVariables | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        to_number = self.to_number

        instructions = self.instructions

        time_zone = self.time_zone

        variables: dict[str, Any] | Unset = UNSET
        if not isinstance(self.variables, Unset):
            variables = self.variables.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "to_number": to_number,
            }
        )
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if time_zone is not UNSET:
            field_dict["time_zone"] = time_zone
        if variables is not UNSET:
            field_dict["variables"] = variables

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.contact_input_variables import ContactInputVariables

        d = dict(src_dict)
        to_number = d.pop("to_number")

        instructions = d.pop("instructions", UNSET)

        time_zone = d.pop("time_zone", UNSET)

        _variables = d.pop("variables", UNSET)
        variables: ContactInputVariables | Unset
        if isinstance(_variables, Unset):
            variables = UNSET
        else:
            variables = ContactInputVariables.from_dict(_variables)

        contact_input = cls(
            to_number=to_number,
            instructions=instructions,
            time_zone=time_zone,
            variables=variables,
        )

        contact_input.additional_properties = d
        return contact_input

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
