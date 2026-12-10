from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

T = TypeVar("T", bound="SessionConnectorBinding")


@_attrs_define
class SessionConnectorBinding:
    """The connection that a session uses for a session connector binding of its agent config.

    Attributes:
        connection_id (str): The ID of a connection of the caller to the connector of the binding.
        name (str): The alias of the binding in the agent config. It must be the alias of a session binding of the
            config.
    """

    connection_id: str
    name: str

    def to_dict(self) -> dict[str, Any]:
        connection_id = self.connection_id

        name = self.name

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "connection_id": connection_id,
                "name": name,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        connection_id = d.pop("connection_id")

        name = d.pop("name")

        session_connector_binding = cls(
            connection_id=connection_id,
            name=name,
        )

        return session_connector_binding
