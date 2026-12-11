from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="AgentConfigPatchTags")


@_attrs_define
class AgentConfigPatchTags:
    """The cost labels of the agent config. They replace the stored tags. Each key must have 1 to 64 characters from A-Z,
    a-z, 0-9, _, . and -. Each value must have 256 bytes or fewer. A config can have 16 tags or fewer. A tag that the
    config already has with the same value can stay, and so can a count over 16 that does not grow.

    """

    additional_properties: dict[str, str] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        agent_config_patch_tags = cls()

        agent_config_patch_tags.additional_properties = d
        return agent_config_patch_tags

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> str:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: str) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
