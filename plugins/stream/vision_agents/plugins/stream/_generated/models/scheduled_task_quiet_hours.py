from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ScheduledTaskQuietHours")


@_attrs_define
class ScheduledTaskQuietHours:
    """
    Attributes:
        end (str): The local time when the quiet hours end, such as "07:00". It must be different from start. If it is
            earlier than start, the quiet hours end on the next day, for example from "22:00" to "07:00". Example: 07:00.
        start (str): The local time when the quiet hours start, such as "22:00". If start and end are both empty, the
            task has no quiet hours. Example: 22:00.
    """

    end: str
    start: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        end = self.end

        start = self.start

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "end": end,
                "start": start,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        end = d.pop("end")

        start = d.pop("start")

        scheduled_task_quiet_hours = cls(
            end=end,
            start=start,
        )

        scheduled_task_quiet_hours.additional_properties = d
        return scheduled_task_quiet_hours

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
