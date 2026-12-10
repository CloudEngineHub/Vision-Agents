from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.agent_connector_selection_type import AgentConnectorSelectionType
from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentConnectorSelection")


@_attrs_define
class AgentConnectorSelection:
    """The connection that the tools of a binding use.

    Attributes:
        type_ (AgentConnectorSelectionType): With fixed, the router uses the connection of the app in connection_id for
            all sessions. With session, the router uses a connection of the verified end user of the session. The end user
            selects the connection when the session starts. If the user selects none, the session uses the only connection
            of the user to the connector. A session that the router opens for an MCP event has no end user. For a WhatsApp
            or SMS message, the end user is the sender (phone:+E164) or the user that the number is linked to. A new or
            changed binding to a connector with channel true must be fixed.
        connection_id (str | Unset): The ID of the connection. If type is fixed, you must set it. If type is session,
            you must not set it.
    """

    type_: AgentConnectorSelectionType
    connection_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_.value

        connection_id = self.connection_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "type": type_,
            }
        )
        if connection_id is not UNSET:
            field_dict["connection_id"] = connection_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        type_ = AgentConnectorSelectionType._decode(d.pop("type"))

        connection_id = d.pop("connection_id", UNSET)

        agent_connector_selection = cls(
            type_=type_,
            connection_id=connection_id,
        )

        agent_connector_selection.additional_properties = d
        return agent_connector_selection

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
