from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.activity_step_day_step import ActivityStepDayStep

T = TypeVar("T", bound="ActivityStepDay")


@_attrs_define
class ActivityStepDay:
    """
    Attributes:
        first_answered (datetime.date): The UTC day of the first answered request in the API area with the name of the
            step, as YYYY-MM-DD. It can be before since.
        step (ActivityStepDayStep): A step of the organization, one of the values of furthest_step. A step is a stage of
            the use of Agents, and each step here is the area of the API with the same name. The values none and steady_use
            do not appear here.
    """

    first_answered: datetime.date
    step: ActivityStepDayStep
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        first_answered = self.first_answered.isoformat()

        step = self.step.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "first_answered": first_answered,
                "step": step,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        first_answered = datetime.date.fromisoformat(d.pop("first_answered"))

        step = ActivityStepDayStep._decode(d.pop("step"))

        activity_step_day = cls(
            first_answered=first_answered,
            step=step,
        )

        activity_step_day.additional_properties = d
        return activity_step_day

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
