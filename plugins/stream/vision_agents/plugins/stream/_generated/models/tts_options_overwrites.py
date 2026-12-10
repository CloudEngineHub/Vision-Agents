from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="TtsOptionsOverwrites")


@_attrs_define
class TtsOptionsOverwrites:
    """Settings for one provider that have no field here, keyed by the name of the provider. In a router config, each key
    must be a text-to-speech provider of this deployment. If you do not set voice and some providers have a voice_id
    here, the router tries only those providers, with that voice. If a model refuses its settings, the router tries only
    the other models of the same provider.

        Example:
            {'elevenlabs': {'voice_id': '21m00Tcm4TlvDq8ikWAM'}}

    """

    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        tts_options_overwrites = cls()

        tts_options_overwrites.additional_properties = d
        return tts_options_overwrites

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
