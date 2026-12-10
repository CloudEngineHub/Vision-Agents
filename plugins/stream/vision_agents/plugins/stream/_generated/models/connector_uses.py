from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.connector_use_binding import ConnectorUseBinding
    from ..models.connector_use_connection import ConnectorUseConnection


T = TypeVar("T", bound="ConnectorUses")


@_attrs_define
class ConnectorUses:
    """
    Attributes:
        bindings (list[ConnectorUseBinding]): The bindings of live agent configs that name the connector.
        connections (list[ConnectorUseConnection]): The live connections to the connector.
    """

    bindings: list[ConnectorUseBinding]
    connections: list[ConnectorUseConnection]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        bindings = []
        for bindings_item_data in self.bindings:
            bindings_item = bindings_item_data.to_dict()
            bindings.append(bindings_item)

        connections = []
        for connections_item_data in self.connections:
            connections_item = connections_item_data.to_dict()
            connections.append(connections_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "bindings": bindings,
                "connections": connections,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connector_use_binding import ConnectorUseBinding
        from ..models.connector_use_connection import ConnectorUseConnection

        d = dict(src_dict)
        bindings = []
        _bindings = d.pop("bindings")
        for bindings_item_data in _bindings:
            bindings_item = ConnectorUseBinding.from_dict(bindings_item_data)

            bindings.append(bindings_item)

        connections = []
        _connections = d.pop("connections")
        for connections_item_data in _connections:
            connections_item = ConnectorUseConnection.from_dict(connections_item_data)

            connections.append(connections_item)

        connector_uses = cls(
            bindings=bindings,
            connections=connections,
        )

        connector_uses.additional_properties = d
        return connector_uses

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
