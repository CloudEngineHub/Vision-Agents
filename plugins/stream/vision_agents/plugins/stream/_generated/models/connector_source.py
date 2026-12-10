from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define

from ..models.connector_source_kind import ConnectorSourceKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorSource")


@_attrs_define
class ConnectorSource:
    """A source of the tools of a connector: its kind and, for a custom connector, the tools that only read. It has no URL,
    path or credential.

        Attributes:
            kind (ConnectorSourceKind): The kind of a tool source. With mcp, an MCP server lists the tools. With http, the
                connector lists the tools of an HTTP API.
            read_only (bool | Unset): If true, the router treats each tool that the source lists, now and later, as a tool
                that only reads. It is present only for a custom connector.
            read_only_tools (list[str] | Unset): The names of the tools of the source that only read. It is present only for
                a custom connector.
    """

    kind: ConnectorSourceKind
    read_only: bool | Unset = UNSET
    read_only_tools: list[str] | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        kind = self.kind.value

        read_only = self.read_only

        read_only_tools: list[str] | Unset = UNSET
        if not isinstance(self.read_only_tools, Unset):
            read_only_tools = self.read_only_tools

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "kind": kind,
            }
        )
        if read_only is not UNSET:
            field_dict["read_only"] = read_only
        if read_only_tools is not UNSET:
            field_dict["read_only_tools"] = read_only_tools

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        kind = ConnectorSourceKind._decode(d.pop("kind"))

        read_only = d.pop("read_only", UNSET)

        read_only_tools = cast(list[str], d.pop("read_only_tools", UNSET))

        connector_source = cls(
            kind=kind,
            read_only=read_only,
            read_only_tools=read_only_tools,
        )

        return connector_source
