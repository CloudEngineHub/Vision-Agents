from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define

from ..models.connector_source_kind import ConnectorSourceKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorSource")


@_attrs_define
class ConnectorSource:
    """One way a connector's tools are reached: its kind, and on a custom connector which tools only read. Never a URL, a
    path or a credential.

        Attributes:
            kind (ConnectorSourceKind): mcp is an MCP server that lists the tools, http an HTTP API whose tools the manifest
                lists.
            read_only (bool | Unset): If true, the router treats every tool the source lists, now and later, as one that
                only reads. Shown only on a custom connector.
            read_only_tools (list[str] | Unset): The tools of the source that only read, by name. Shown only on a custom
                connector.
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
