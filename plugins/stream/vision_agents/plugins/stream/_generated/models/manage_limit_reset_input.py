from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define

from ..models.limit_interval import LimitInterval
from ..models.limit_subject import LimitSubject
from ..types import UNSET, Unset

T = TypeVar("T", bound="ManageLimitResetInput")


@_attrs_define
class ManageLimitResetInput:
    """A reset that Stream staff make of the spend of one subject for its limits.

    Attributes:
        organization_id (str):
        reason (str):
        subject (LimitSubject): The subject of a limit: the spend that the limit counts. With organization, it is the
            spend of the organization. With app, it is the spend of one app. With api_key, it is the spend of a key. With
            user, it is the spend of an end user of an app. With category, it is the spend of a usage category in the
            organization. With app_category, it is the spend of a usage category in one app. With team, it is the spend of a
            team in the organization. With app_team, it is the spend of a team in one app. The token of a user contains the
            team.
        api_key (str | Unset): The key. It must have 1 to 128 characters of A-Z, a-z, 0-9, _ and -.
        app_id (str | Unset): The ID of the app. It is required at the level app, api_key or user, and for subject
            app_category or app_team.
        category (str | Unset): The usage category, for subject category or app_category. It must have 1 to 64
            characters of A-Z, a-z, 0-9, "_", ".", ":" and "-". It must not start with "team:". For a team, use subject team
            or app_team.
        intervals (list[LimitInterval] | None | Unset): The intervals of the windows to reset. By default, the router
            resets all intervals.
        team (str | Unset): The team, for subject team or app_team. It must have 1 to 59 characters of A-Z, a-z, 0-9,
            "_", "." and "-".
        user_id (str | Unset): The ID of the end user, from the tokens of the app. It must have 1 to 255 characters of
            A-Z, a-z, 0-9, @, _, ., - and space, as a Stream Chat user ID.
    """

    organization_id: str
    reason: str
    subject: LimitSubject
    api_key: str | Unset = UNSET
    app_id: str | Unset = UNSET
    category: str | Unset = UNSET
    intervals: list[LimitInterval] | None | Unset = UNSET
    team: str | Unset = UNSET
    user_id: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        organization_id = self.organization_id

        reason = self.reason

        subject = self.subject.value

        api_key = self.api_key

        app_id = self.app_id

        category = self.category

        intervals: list[str] | None | Unset
        if isinstance(self.intervals, Unset):
            intervals = UNSET
        elif isinstance(self.intervals, list):
            intervals = []
            for intervals_type_0_item_data in self.intervals:
                intervals_type_0_item = intervals_type_0_item_data.value
                intervals.append(intervals_type_0_item)

        else:
            intervals = self.intervals

        team = self.team

        user_id = self.user_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "organization_id": organization_id,
                "reason": reason,
                "subject": subject,
            }
        )
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if app_id is not UNSET:
            field_dict["app_id"] = app_id
        if category is not UNSET:
            field_dict["category"] = category
        if intervals is not UNSET:
            field_dict["intervals"] = intervals
        if team is not UNSET:
            field_dict["team"] = team
        if user_id is not UNSET:
            field_dict["user_id"] = user_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        organization_id = d.pop("organization_id")

        reason = d.pop("reason")

        subject = LimitSubject._decode(d.pop("subject"))

        api_key = d.pop("api_key", UNSET)

        app_id = d.pop("app_id", UNSET)

        category = d.pop("category", UNSET)

        def _parse_intervals(data: object) -> list[LimitInterval] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                intervals_type_0 = []
                _intervals_type_0 = data
                for intervals_type_0_item_data in _intervals_type_0:
                    intervals_type_0_item = LimitInterval._decode(
                        intervals_type_0_item_data
                    )

                    intervals_type_0.append(intervals_type_0_item)

                return intervals_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[LimitInterval] | None | Unset, data)

        intervals = _parse_intervals(d.pop("intervals", UNSET))

        team = d.pop("team", UNSET)

        user_id = d.pop("user_id", UNSET)

        manage_limit_reset_input = cls(
            organization_id=organization_id,
            reason=reason,
            subject=subject,
            api_key=api_key,
            app_id=app_id,
            category=category,
            intervals=intervals,
            team=team,
            user_id=user_id,
        )

        return manage_limit_reset_input
