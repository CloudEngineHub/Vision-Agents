from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="AnalyzeReviewsRequest")


@_attrs_define
class AnalyzeReviewsRequest:
    """
    Attributes:
        from_ (datetime.datetime): The start of the period. The analysis includes the calls that started at this time or
            later.
        to (datetime.datetime): The end of the period. The analysis includes only the calls that started before this
            time. It must be after from.
        target (str | Unset): The model of the analysis, as a provider/model or a shortcut. Defaults to multilingual-
            high-accuracy.
    """

    from_: datetime.datetime
    to: datetime.datetime
    target: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        target = self.target

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "from": from_,
                "to": to,
            }
        )
        if target is not UNSET:
            field_dict["target"] = target

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        from_ = datetime.datetime.fromisoformat(d.pop("from"))

        to = datetime.datetime.fromisoformat(d.pop("to"))

        target = d.pop("target", UNSET)

        analyze_reviews_request = cls(
            from_=from_,
            to=to,
            target=target,
        )

        analyze_reviews_request.additional_properties = d
        return analyze_reviews_request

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
