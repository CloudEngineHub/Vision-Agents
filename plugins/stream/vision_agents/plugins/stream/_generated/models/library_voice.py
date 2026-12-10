from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="LibraryVoice")


@_attrs_define
class LibraryVoice:
    """A voice from the voice library of a provider.

    Attributes:
        id (str): The ID that the provider uses for the voice. Use it as the value of the voice field.
        name (str):
        provider (str):
        accent (str | Unset):
        description (str | Unset):
        gender (str | Unset):
        language (str | Unset):
        own (bool | Unset): If true, the voice is one of your own voices.
        preview (bool | Unset): If true, the voice has a sample that you can hear.
        tags (list[str] | Unset):
    """

    id: str
    name: str
    provider: str
    accent: str | Unset = UNSET
    description: str | Unset = UNSET
    gender: str | Unset = UNSET
    language: str | Unset = UNSET
    own: bool | Unset = UNSET
    preview: bool | Unset = UNSET
    tags: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        provider = self.provider

        accent = self.accent

        description = self.description

        gender = self.gender

        language = self.language

        own = self.own

        preview = self.preview

        tags: list[str] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "name": name,
                "provider": provider,
            }
        )
        if accent is not UNSET:
            field_dict["accent"] = accent
        if description is not UNSET:
            field_dict["description"] = description
        if gender is not UNSET:
            field_dict["gender"] = gender
        if language is not UNSET:
            field_dict["language"] = language
        if own is not UNSET:
            field_dict["own"] = own
        if preview is not UNSET:
            field_dict["preview"] = preview
        if tags is not UNSET:
            field_dict["tags"] = tags

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        provider = d.pop("provider")

        accent = d.pop("accent", UNSET)

        description = d.pop("description", UNSET)

        gender = d.pop("gender", UNSET)

        language = d.pop("language", UNSET)

        own = d.pop("own", UNSET)

        preview = d.pop("preview", UNSET)

        tags = cast(list[str], d.pop("tags", UNSET))

        library_voice = cls(
            id=id,
            name=name,
            provider=provider,
            accent=accent,
            description=description,
            gender=gender,
            language=language,
            own=own,
            preview=preview,
            tags=tags,
        )

        library_voice.additional_properties = d
        return library_voice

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
