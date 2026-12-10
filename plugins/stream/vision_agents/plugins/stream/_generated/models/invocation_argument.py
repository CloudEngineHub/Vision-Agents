from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.invocation_argument_type import InvocationArgumentType
from ..types import UNSET, Unset

T = TypeVar("T", bound="InvocationArgument")


@_attrs_define
class InvocationArgument:
    """An argument of a connector tool call, without its value.

    Attributes:
        name (str): The name of the argument, if the input schema of the tool declares it in properties. All arguments
            that the schema does not declare are one item with the name "(undeclared)", the type object and their count as
            length.
        type_ (InvocationArgumentType): The JSON type of the argument.
        length (int | Unset): For a string, the number of characters (Unicode code points). For an array, the number of
            items. For "(undeclared)", the number of undeclared arguments. It is absent for other types.
    """

    name: str
    type_: InvocationArgumentType
    length: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        type_ = self.type_.value

        length = self.length

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "type": type_,
            }
        )
        if length is not UNSET:
            field_dict["length"] = length

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        name = d.pop("name")

        type_ = InvocationArgumentType._decode(d.pop("type"))

        length = d.pop("length", UNSET)

        invocation_argument = cls(
            name=name,
            type_=type_,
            length=length,
        )

        invocation_argument.additional_properties = d
        return invocation_argument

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
