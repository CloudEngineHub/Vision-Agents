from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ConnectionToolApproval")


@_attrs_define
class ConnectionToolApproval:
    """
    Attributes:
        name (str): The tool's name at the provider, as GET .../tools lists it, or (instructions) for a custom
            connector's server instructions.
        schema_digest (str): The schema_digest GET .../tools shows for this tool now. Sending it approves the tool at
            that schema. For (instructions), send the instructions.digest from GET .../tools.
    """

    name: str
    schema_digest: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        schema_digest = self.schema_digest

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "schema_digest": schema_digest,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        name = d.pop("name")

        schema_digest = d.pop("schema_digest")

        connection_tool_approval = cls(
            name=name,
            schema_digest=schema_digest,
        )

        connection_tool_approval.additional_properties = d
        return connection_tool_approval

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
