from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ConnectorBindingUse")


@_attrs_define
class ConnectorBindingUse:
    """A connector binding of an agent config that uses the connector.

    Attributes:
        config_id (str): The ID of the agent config.
        config_name (str): The name of the agent config.
        name (str): The alias of the connector binding in the agent config.
    """

    config_id: str
    config_name: str
    name: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        config_id = self.config_id

        config_name = self.config_name

        name = self.name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "config_id": config_id,
                "config_name": config_name,
                "name": name,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        config_id = d.pop("config_id")

        config_name = d.pop("config_name")

        name = d.pop("name")

        connector_binding_use = cls(
            config_id=config_id,
            config_name=config_name,
            name=name,
        )

        connector_binding_use.additional_properties = d
        return connector_binding_use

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
