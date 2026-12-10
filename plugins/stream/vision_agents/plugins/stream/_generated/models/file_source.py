from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="FileSource")


@_attrs_define
class FileSource:
    """A file that you send with a question. The router reads the text of the file one time. The agent can use the text in
    this turn and in all later turns of the conversation.

        Attributes:
            url (str): The file, as a public HTTP(S) URL or a base64 data URI, for example data:application/pdf;base64,....
                It must be a PDF or a Word document (DOCX or DOC). The router detects the format from the bytes. The limit is 20
                MiB at a URL and 8 MiB in a data URI. The URL must not resolve to a private or loopback address.
            name (str | Unset): The name of the file. The router shows it on the message of the person and gives it to the
                model. By default, the router uses the last part of the URL path, or "document" for a data URI.
    """

    url: str
    name: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        url = self.url

        name = self.name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "url": url,
            }
        )
        if name is not UNSET:
            field_dict["name"] = name

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        url = d.pop("url")

        name = d.pop("name", UNSET)

        file_source = cls(
            url=url,
            name=name,
        )

        file_source.additional_properties = d
        return file_source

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
