from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.activity_step import ActivityStep
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.activity_step_day import ActivityStepDay


T = TypeVar("T", bound="OrganizationProgress")


@_attrs_define
class OrganizationProgress:
    """
    Attributes:
        furthest_step (ActivityStep): The furthest step of an organization from since on. The steps in order: none,
            dashboard_reads, agent_setup, workers, conversations, voice_video, phone_sms, steady_use. With steady_use, the
            router answered conversations or model calls of the organization on 3 UTC days or more. A step counts only
            answered requests.
        organization_id (str): The ID of the organization.
        steps (list[ActivityStepDay]): The steps where the apps of the organization had an answered request, in the
            order of furthest_step. Each step has the first day of such a request. The router reads them from all stored
            days, not from the range only. If you set app_id, the router still reads the rows of all apps.
        funded (bool | Unset): If true, the organization got credit that is not trial credit, also if it spent that
            credit. It is false for an organization with only trial credit, with no credit or with no account. The value is
            for the time of the request, not for to.
    """

    furthest_step: ActivityStep
    organization_id: str
    steps: list[ActivityStepDay]
    funded: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        furthest_step = self.furthest_step.value

        organization_id = self.organization_id

        steps = []
        for steps_item_data in self.steps:
            steps_item = steps_item_data.to_dict()
            steps.append(steps_item)

        funded = self.funded

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "furthest_step": furthest_step,
                "organization_id": organization_id,
                "steps": steps,
            }
        )
        if funded is not UNSET:
            field_dict["funded"] = funded

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.activity_step_day import ActivityStepDay

        d = dict(src_dict)
        furthest_step = ActivityStep._decode(d.pop("furthest_step"))

        organization_id = d.pop("organization_id")

        steps = []
        _steps = d.pop("steps")
        for steps_item_data in _steps:
            steps_item = ActivityStepDay.from_dict(steps_item_data)

            steps.append(steps_item)

        funded = d.pop("funded", UNSET)

        organization_progress = cls(
            furthest_step=furthest_step,
            organization_id=organization_id,
            steps=steps,
            funded=funded,
        )

        organization_progress.additional_properties = d
        return organization_progress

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
