from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.limit_interval import LimitInterval
from ..models.limit_level import LimitLevel
from ..models.limit_subject import LimitSubject
from ..types import UNSET, Unset

T = TypeVar("T", bound="ManageLimitInput")


@_attrs_define
class ManageLimitInput:
    """A spend limit that Stream staff create for an organization. The organization changes it with the same operations as
    for its own limits.

        Attributes:
            interval (LimitInterval): The window of a limit, in UTC. With daily, it is the day. With weekly, it is the week
                from Monday. With biweekly, it is 14 days, counted from Monday 2024-01-01. With monthly, it is the calendar
                month.
            limit_micros (int): The maximum spend of the subject in each window, in millionths of a dollar. With 0, the
                router refuses all billable requests of the subject.
            organization_id (str): The ID of the organization of the limit.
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
            level (LimitLevel | Unset): The level of the IDs of a limit. With organization, a limit on api_key or user is a
                default for each key or user of the organization. With app, a limit on api_key or user is a default for each key
                or user of the app. For a default, the router counts the spend of each key or user separately. With api_key, the
                limit is for one key. With user, the limit is for one user. The most specific level applies. The subjects
                organization, category and team have only the level organization. The subjects app, app_category and app_team
                have only the level app.
            note (str | Unset):
            team (str | Unset): The team, for subject team or app_team. It must have 1 to 59 characters of A-Z, a-z, 0-9,
                "_", "." and "-".
            user_id (str | Unset): The ID of the end user, from the tokens of the app. It must have 1 to 255 characters of
                A-Z, a-z, 0-9, @, _, ., - and space, as a Stream Chat user ID.
    """

    interval: LimitInterval
    limit_micros: int
    organization_id: str
    subject: LimitSubject
    api_key: str | Unset = UNSET
    app_id: str | Unset = UNSET
    category: str | Unset = UNSET
    level: LimitLevel | Unset = UNSET
    note: str | Unset = UNSET
    team: str | Unset = UNSET
    user_id: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        interval = self.interval.value

        limit_micros = self.limit_micros

        organization_id = self.organization_id

        subject = self.subject.value

        api_key = self.api_key

        app_id = self.app_id

        category = self.category

        level: str | Unset = UNSET
        if not isinstance(self.level, Unset):
            level = self.level.value

        note = self.note

        team = self.team

        user_id = self.user_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "interval": interval,
                "limit_micros": limit_micros,
                "organization_id": organization_id,
                "subject": subject,
            }
        )
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if app_id is not UNSET:
            field_dict["app_id"] = app_id
        if category is not UNSET:
            field_dict["category"] = category
        if level is not UNSET:
            field_dict["level"] = level
        if note is not UNSET:
            field_dict["note"] = note
        if team is not UNSET:
            field_dict["team"] = team
        if user_id is not UNSET:
            field_dict["user_id"] = user_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        interval = LimitInterval._decode(d.pop("interval"))

        limit_micros = d.pop("limit_micros")

        organization_id = d.pop("organization_id")

        subject = LimitSubject._decode(d.pop("subject"))

        api_key = d.pop("api_key", UNSET)

        app_id = d.pop("app_id", UNSET)

        category = d.pop("category", UNSET)

        _level = d.pop("level", UNSET)
        level: LimitLevel | Unset
        if isinstance(_level, Unset):
            level = UNSET
        else:
            level = LimitLevel._decode(_level)

        note = d.pop("note", UNSET)

        team = d.pop("team", UNSET)

        user_id = d.pop("user_id", UNSET)

        manage_limit_input = cls(
            interval=interval,
            limit_micros=limit_micros,
            organization_id=organization_id,
            subject=subject,
            api_key=api_key,
            app_id=app_id,
            category=category,
            level=level,
            note=note,
            team=team,
            user_id=user_id,
        )

        return manage_limit_input
