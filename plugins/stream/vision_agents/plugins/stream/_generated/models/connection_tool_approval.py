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
        name (str): The name of the tool in the list of GET .../tools. For the server instructions of a custom
            connector, use (instructions).
        schema_digest (str): The schema_digest of the tool. It must be the schema_digest that GET .../tools shows now.
            For (instructions), set instructions.digest from GET .../tools.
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
