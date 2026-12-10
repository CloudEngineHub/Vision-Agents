from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorToolGrant")


@_attrs_define
class ConnectorToolGrant:
    """A tool that a binding allows.

    Attributes:
        name (str): The name of the tool in the connector.
        schema_digest (str | Unset): The SHA-256 of the name, description and input schema of the tool. If the schema
            changes, the agent no longer gets the tool. You must set it in a fixed binding. In a session binding, by
            default, the first session of each connection pins the current digest.
    """

    name: str
    schema_digest: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        schema_digest = self.schema_digest

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
            }
        )
        if schema_digest is not UNSET:
            field_dict["schema_digest"] = schema_digest

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        name = d.pop("name")

        schema_digest = d.pop("schema_digest", UNSET)

        connector_tool_grant = cls(
            name=name,
            schema_digest=schema_digest,
        )

        connector_tool_grant.additional_properties = d
        return connector_tool_grant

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
