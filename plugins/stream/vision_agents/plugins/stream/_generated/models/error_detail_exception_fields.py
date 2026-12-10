from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ErrorDetailExceptionFields")


@_attrs_define
class ErrorDetailExceptionFields:
    """The fields of the request that the failure is about. It is present with any code when the failure is about one or
    more fields. Each key is the path of a field in the JSON of the request. The path is the names of the field and of
    the objects that contain it, joined with dots. An array index is a name in the path (skills.0.name). The path of a
    query parameter starts with query. (query.limit). Each value is a text to show at that field. Most values are a
    sentence for a person.

    """

    additional_properties: dict[str, str] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        error_detail_exception_fields = cls()

        error_detail_exception_fields.additional_properties = d
        return error_detail_exception_fields

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> str:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: str) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
