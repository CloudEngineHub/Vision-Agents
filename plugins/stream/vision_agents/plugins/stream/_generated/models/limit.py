from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.limit_interval import LimitInterval
from ..models.limit_level import LimitLevel
from ..models.limit_subject import LimitSubject
from ..types import UNSET, Unset

T = TypeVar("T", bound="Limit")


@_attrs_define
class Limit:
    """A spend limit: the maximum spend of one subject in each window of its interval. The limits of all subjects that
    contain a subject also apply to it. If a subject has no room under a limit and no live grant, the router refuses its
    billable work with a 402 spend_limit_reached. For an end user, it is a 429 user_limit_reached with Retry-After.

        Attributes:
            created_at (datetime.datetime):
            effective_limit_micros (int): The lowest of limit_micros and the limits in the same interval of all subjects
                that contain this subject.
            id (int):
            interval (LimitInterval): The window of a limit, in UTC. With daily, it is the day. With weekly, it is the week
                from Monday. With biweekly, it is 14 days, counted from Monday 2024-01-01. With monthly, it is the calendar
                month.
            level (LimitLevel): The level of the IDs of a limit. With organization, a limit on api_key or user is a default
                for each key or user of the organization. With app, a limit on api_key or user is a default for each key or user
                of the app. For a default, the router counts the spend of each key or user separately. With api_key, the limit
                is for one key. With user, the limit is for one user. The most specific level applies. The subjects
                organization, category and team have only the level organization. The subjects app, app_category and app_team
                have only the level app.
            limit_micros (int): The maximum spend of the subject in each window, in millionths of a dollar.
            subject (LimitSubject): The subject of a limit: the spend that the limit counts. With organization, it is the
                spend of the organization. With app, it is the spend of one app. With api_key, it is the spend of a key. With
                user, it is the spend of an end user of an app. With category, it is the spend of a usage category in the
                organization. With app_category, it is the spend of a usage category in one app. With team, it is the spend of a
                team in the organization. With app_team, it is the spend of a team in one app. The token of a user contains the
                team.
            updated_at (datetime.datetime):
            updated_by (str): The actor of the last change, as in the audit log.
            api_key (str | Unset): The key, for a limit at the level api_key.
            app_id (str | Unset): The ID of the app, for a limit at the level app, api_key or user, and for a limit on
                app_category or app_team.
            category (str | Unset): The usage category, for a limit on category or app_category.
            note (str | Unset):
            team (str | Unset): The team, for a limit on team or app_team.
            user_id (str | Unset): The ID of the end user, for a limit at the level user.
    """

    created_at: datetime.datetime
    effective_limit_micros: int
    id: int
    interval: LimitInterval
    level: LimitLevel
    limit_micros: int
    subject: LimitSubject
    updated_at: datetime.datetime
    updated_by: str
    api_key: str | Unset = UNSET
    app_id: str | Unset = UNSET
    category: str | Unset = UNSET
    note: str | Unset = UNSET
    team: str | Unset = UNSET
    user_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        effective_limit_micros = self.effective_limit_micros

        id = self.id

        interval = self.interval.value

        level = self.level.value

        limit_micros = self.limit_micros

        subject = self.subject.value

        updated_at = self.updated_at.isoformat()

        updated_by = self.updated_by

        api_key = self.api_key

        app_id = self.app_id

        category = self.category

        note = self.note

        team = self.team

        user_id = self.user_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "effective_limit_micros": effective_limit_micros,
                "id": id,
                "interval": interval,
                "level": level,
                "limit_micros": limit_micros,
                "subject": subject,
                "updated_at": updated_at,
                "updated_by": updated_by,
            }
        )
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if app_id is not UNSET:
            field_dict["app_id"] = app_id
        if category is not UNSET:
            field_dict["category"] = category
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
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        effective_limit_micros = d.pop("effective_limit_micros")

        id = d.pop("id")

        interval = LimitInterval._decode(d.pop("interval"))

        level = LimitLevel._decode(d.pop("level"))

        limit_micros = d.pop("limit_micros")

        subject = LimitSubject._decode(d.pop("subject"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        updated_by = d.pop("updated_by")

        api_key = d.pop("api_key", UNSET)

        app_id = d.pop("app_id", UNSET)

        category = d.pop("category", UNSET)

        note = d.pop("note", UNSET)

        team = d.pop("team", UNSET)

        user_id = d.pop("user_id", UNSET)

        limit = cls(
            created_at=created_at,
            effective_limit_micros=effective_limit_micros,
            id=id,
            interval=interval,
            level=level,
            limit_micros=limit_micros,
            subject=subject,
            updated_at=updated_at,
            updated_by=updated_by,
            api_key=api_key,
            app_id=app_id,
            category=category,
            note=note,
            team=team,
            user_id=user_id,
        )

        limit.additional_properties = d
        return limit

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
