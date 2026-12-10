from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorInput")


@_attrs_define
class ConnectorInput:
    """
    Attributes:
        name (str):
        default (str | Unset): The value for a connection that does not set the input. If an input has no default and
            optional is false, you must set it.
        enum (list[str] | None | Unset): The allowed values.
        pattern (str | Unset): A regular expression. The full value must match it.
        optional (bool | Unset): If true, you can create a connection without this input. Then the connection has no
            value for the input.
        description (str | Unset): Where a person finds the value at the provider. It is absent if the manifest does not
            give it.
        label (str | Unset): The name of the input to show in a form, for example Phone number ID. It is absent if the
            manifest does not give it. If it is absent, show name.
    """

    name: str
    default: str | Unset = UNSET
    enum: list[str] | None | Unset = UNSET
    pattern: str | Unset = UNSET
    optional: bool | Unset = UNSET
    description: str | Unset = UNSET
    label: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        default = self.default

        enum: list[str] | None | Unset
        if isinstance(self.enum, Unset):
            enum = UNSET
        elif isinstance(self.enum, list):
            enum = self.enum

        else:
            enum = self.enum

        pattern = self.pattern

        optional = self.optional

        description = self.description

        label = self.label

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
            }
        )
        if default is not UNSET:
            field_dict["default"] = default
        if enum is not UNSET:
            field_dict["enum"] = enum
        if pattern is not UNSET:
            field_dict["pattern"] = pattern
        if optional is not UNSET:
            field_dict["optional"] = optional
        if description is not UNSET:
            field_dict["description"] = description
        if label is not UNSET:
            field_dict["label"] = label

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        name = d.pop("name")

        default = d.pop("default", UNSET)

        def _parse_enum(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                enum_type_0 = cast(list[str], data)

                return enum_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        enum = _parse_enum(d.pop("enum", UNSET))

        pattern = d.pop("pattern", UNSET)

        optional = d.pop("optional", UNSET)

        description = d.pop("description", UNSET)

        label = d.pop("label", UNSET)

        connector_input = cls(
            name=name,
            default=default,
            enum=enum,
            pattern=pattern,
            optional=optional,
            description=description,
            label=label,
        )

        connector_input.additional_properties = d
        return connector_input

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
