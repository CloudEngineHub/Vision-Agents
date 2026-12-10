from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sync_change_action import SyncChangeAction
from ..models.sync_change_kind import SyncChangeKind

T = TypeVar("T", bound="SyncChange")


@_attrs_define
class SyncChange:
    """A part of an agent that a sync added, changed or removed.

    Attributes:
        action (SyncChangeAction): What the sync did to the part.
        kind (SyncChangeKind): The kind of part that the sync wrote. With setting, a field of the agent config, for
            example instructions. With skill, a skill from skills/. With knowledge, a file from knowledge/. With
            knowledge_url, a page from knowledge/urls.yaml. With simulation, a simulation from simulations/.
        name (str): The name of the part: the field of the agent config, the name of the skill or simulation, the source
            of the knowledge file, or the URL of the page.
    """

    action: SyncChangeAction
    kind: SyncChangeKind
    name: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        action = self.action.value

        kind = self.kind.value

        name = self.name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "action": action,
                "kind": kind,
                "name": name,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        action = SyncChangeAction._decode(d.pop("action"))

        kind = SyncChangeKind._decode(d.pop("kind"))

        name = d.pop("name")

        sync_change = cls(
            action=action,
            kind=kind,
            name=name,
        )

        sync_change.additional_properties = d
        return sync_change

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
