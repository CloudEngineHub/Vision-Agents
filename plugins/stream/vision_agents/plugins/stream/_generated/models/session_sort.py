from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.session_sort_direction import SessionSortDirection
from ..models.session_sort_field import SessionSortField
from ..types import UNSET, Unset

T = TypeVar("T", bound="SessionSort")


@_attrs_define
class SessionSort:
    """
    Attributes:
        field (SessionSortField): The sort field. With last_message_at, the sessions sort by the time of the last answer
            of the agent, or by the start of the session if the agent has not answered. With pinned, the pinned sessions
            come first, then the sessions sort by last_message_at. The pinned sort must be descending and must be the first
            sort. With review_score, the sessions sort by the review score, and the sessions with no review come last. Only
            a server-side caller can use review_score. With relevance, the best match comes first. It is the only sort of a
            text search.
        direction (SessionSortDirection | Unset): The direction of the sort: -1 for descending and 1 for ascending. For
            pinned and relevance, it must be -1. Default: SessionSortDirection.VALUE_NEGATIVE_1.
    """

    field: SessionSortField
    direction: SessionSortDirection | Unset = SessionSortDirection.VALUE_NEGATIVE_1

    def to_dict(self) -> dict[str, Any]:
        field = self.field.value

        direction: int | Unset = UNSET
        if not isinstance(self.direction, Unset):
            direction = self.direction.value

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "field": field,
            }
        )
        if direction is not UNSET:
            field_dict["direction"] = direction

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        field = SessionSortField._decode(d.pop("field"))

        _direction = d.pop("direction", UNSET)
        direction: SessionSortDirection | Unset
        if isinstance(_direction, Unset):
            direction = UNSET
        else:
            direction = SessionSortDirection(_direction)

        session_sort = cls(
            field=field,
            direction=direction,
        )

        return session_sort
