from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.review_decision import ReviewDecision
from ..types import UNSET, Unset

T = TypeVar("T", bound="ReviewUseCaseRequest")


@_attrs_define
class ReviewUseCaseRequest:
    """
    Attributes:
        decision (ReviewDecision): The decision of the reviewer. With approve, the router sends the use case to the
            vendor. If this deployment has no vendor, the use case is approved. With request_changes, the app can edit the
            use case and submit it again. With reject, the use case cannot be edited or submitted.
        notes (str | Unset): The changes that the app must make, or the reason why the use case is rejected. If decision
            is not "approve", notes must not be empty.
        reviewer (str | Unset): The name of the reviewer. The app sees it in the review history of the use case.
    """

    decision: ReviewDecision
    notes: str | Unset = UNSET
    reviewer: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        decision = self.decision.value

        notes = self.notes

        reviewer = self.reviewer

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "decision": decision,
            }
        )
        if notes is not UNSET:
            field_dict["notes"] = notes
        if reviewer is not UNSET:
            field_dict["reviewer"] = reviewer

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        decision = ReviewDecision._decode(d.pop("decision"))

        notes = d.pop("notes", UNSET)

        reviewer = d.pop("reviewer", UNSET)

        review_use_case_request = cls(
            decision=decision,
            notes=notes,
            reviewer=reviewer,
        )

        review_use_case_request.additional_properties = d
        return review_use_case_request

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
