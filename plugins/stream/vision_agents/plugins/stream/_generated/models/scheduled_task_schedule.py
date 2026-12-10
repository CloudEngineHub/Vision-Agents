from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ScheduledTaskSchedule")


@_attrs_define
class ScheduledTaskSchedule:
    """
    Attributes:
        at (str | Unset): The local date and time of the first occurrence, in the timezone of the schedule, such as
            "2026-10-20T09:00:00". A value with an offset or Z is an exact time. A time of day alone, such as "09:00", is
            the next occurrence of that time of day. In a request, set exactly one of at and in.
        description (str | Unset): The schedule in one sentence. The router writes it, and the model gets the same
            sentence. The router ignores it in a request. Example: Every weekday at 09:00 (Europe/Amsterdam).
        in_ (str | Unset): The time from now to the first occurrence, as an ISO 8601 duration, such as "PT20M" or "P1D".
            A day is a calendar day: "P1D" is the same time tomorrow. It must be 366 days or shorter. A response does not
            include it. Example: PT20M.
        repeat (str | Unset): The repeat rule, in a subset of RRULE, such as "FREQ=WEEKLY;BYDAY=MO,WE,FR". Without it,
            the task runs once. FREQ must be "DAILY", "WEEKLY", "MONTHLY" or "YEARLY". It must not contain DTSTART or UNTIL.
            With "WEEKLY", BYDAY can have days without an ordinal. With "MONTHLY", BYDAY can have one day with an ordinal (1
            to 5, -1 or -2), or BYMONTHDAY can have days (1 to 31, -1 or -2). With "YEARLY", INTERVAL must be 1. Example:
            FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR.
        timezone (str | Unset): An IANA timezone, such as "Europe/Amsterdam". On create, the default is the stored
            timezone of the user, then the default_timezone of the agent config. On update, the default is the timezone of
            the task. Example: Europe/Amsterdam.
        until (str | Unset): The last local date of the repeat, such as "2026-12-31". The task can run on this date. You
            can set it only with repeat. Example: 2026-12-31.
    """

    at: str | Unset = UNSET
    description: str | Unset = UNSET
    in_: str | Unset = UNSET
    repeat: str | Unset = UNSET
    timezone: str | Unset = UNSET
    until: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        at = self.at

        description = self.description

        in_ = self.in_

        repeat = self.repeat

        timezone = self.timezone

        until = self.until

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if at is not UNSET:
            field_dict["at"] = at
        if description is not UNSET:
            field_dict["description"] = description
        if in_ is not UNSET:
            field_dict["in"] = in_
        if repeat is not UNSET:
            field_dict["repeat"] = repeat
        if timezone is not UNSET:
            field_dict["timezone"] = timezone
        if until is not UNSET:
            field_dict["until"] = until

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        at = d.pop("at", UNSET)

        description = d.pop("description", UNSET)

        in_ = d.pop("in", UNSET)

        repeat = d.pop("repeat", UNSET)

        timezone = d.pop("timezone", UNSET)

        until = d.pop("until", UNSET)

        scheduled_task_schedule = cls(
            at=at,
            description=description,
            in_=in_,
            repeat=repeat,
            timezone=timezone,
            until=until,
        )

        scheduled_task_schedule.additional_properties = d
        return scheduled_task_schedule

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
