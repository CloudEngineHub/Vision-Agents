from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="AgentConfigRequestTags")


@_attrs_define
class AgentConfigRequestTags:
    """Cost labels that the router adds to each request of a session of this agent. The team tag also sets the team of
    these sessions if the session and its token do not set one. The value of the team tag must be 1 to 59 letters,
    digits, _, . and -. Each key must have 1 to 64 characters from A-Z, a-z, 0-9, _, . and -. Each value must have 256
    bytes or fewer. A config can have 16 tags or fewer. A config with the tag draft_of is a test copy of the config with
    that ID.

    """

    additional_properties: dict[str, str] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        agent_config_request_tags = cls()

        agent_config_request_tags.additional_properties = d
        return agent_config_request_tags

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
