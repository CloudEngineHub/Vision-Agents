from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="KnowledgeFileDigest")


@_attrs_define
class KnowledgeFileDigest:
    """A file in knowledge/ of an agent directory that the client uploads for the router to read, with its source and the
    digest of its content.

        Attributes:
            sha256 (str): The SHA-256 of the content of the file, in hex.
            source (str): The path of the file in knowledge/. The upload of the file uses the same source. Example:
                manual.pdf.
    """

    sha256: str
    source: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        sha256 = self.sha256

        source = self.source

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "sha256": sha256,
                "source": source,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        sha256 = d.pop("sha256")

        source = d.pop("source")

        knowledge_file_digest = cls(
            sha256=sha256,
            source=source,
        )

        knowledge_file_digest.additional_properties = d
        return knowledge_file_digest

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
