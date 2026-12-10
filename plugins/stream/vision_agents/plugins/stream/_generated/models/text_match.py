from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

T = TypeVar("T", bound="TextMatch")


@_attrs_define
class TextMatch:
    """A full-text match, as with $q in Stream.

    Attributes:
        q (str): The words to find. You can use quoted phrases, words and punctuation.
    """

    q: str

    def to_dict(self) -> dict[str, Any]:
        q = self.q

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "$q": q,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        q = d.pop("$q")

        text_match = cls(
            q=q,
        )

        return text_match
