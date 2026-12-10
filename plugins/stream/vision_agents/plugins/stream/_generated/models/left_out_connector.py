from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.left_out_reason import LeftOutReason
from ..types import UNSET, Unset

T = TypeVar("T", bound="LeftOutConnector")


@_attrs_define
class LeftOutConnector:
    """A connector in agent.yaml that the client did not add to the sync. The app has no connector with its ID
    (connector_not_found), or no connection with its ID or label (connection_not_found).

        Attributes:
            connector_id (str): The ID of the connector in agent.yaml. If agent.yaml has no connector ID, it is the alias.
            name (str): The alias of the connector in agent.yaml.
            connection (str | Unset): The connection ID or label in agent.yaml. No connection of the app has this ID or
                label. It is absent only if reason is connector_not_found and the binding in agent.yaml names no connection.
            reason (LeftOutReason | Unset): The reason why the client did not add a connector to the sync. With
                connector_not_found, the app has no connector with the ID in agent.yaml, for example because someone deleted it.
                With connection_not_found, the app has the connector but no connection of it with the ID or label in agent.yaml.
    """

    connector_id: str
    name: str
    connection: str | Unset = UNSET
    reason: LeftOutReason | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        connector_id = self.connector_id

        name = self.name

        connection = self.connection

        reason: str | Unset = UNSET
        if not isinstance(self.reason, Unset):
            reason = self.reason.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "connector_id": connector_id,
                "name": name,
            }
        )
        if connection is not UNSET:
            field_dict["connection"] = connection
        if reason is not UNSET:
            field_dict["reason"] = reason

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        connector_id = d.pop("connector_id")

        name = d.pop("name")

        connection = d.pop("connection", UNSET)

        _reason = d.pop("reason", UNSET)
        reason: LeftOutReason | Unset
        if isinstance(_reason, Unset):
            reason = UNSET
        else:
            reason = LeftOutReason._decode(_reason)

        left_out_connector = cls(
            connector_id=connector_id,
            name=name,
            connection=connection,
            reason=reason,
        )

        left_out_connector.additional_properties = d
        return left_out_connector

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
