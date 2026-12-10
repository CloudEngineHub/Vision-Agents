from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SpendBucket")


@_attrs_define
class SpendBucket:
    """
    Attributes:
        bucket (datetime.datetime):
        cost_micros_total (int): The cost, in millionths of a US dollar.
        request_count (int):
        value (str): The value of the group_by grouping for the row, for example a modality or a label value. The empty
            string is the spend with no value for the grouping. Example: support.
        other (bool | Unset): If true, the row adds up all values that have no series of their own, and its value is
            "other". It is not set for a real value that is named "other".
    """

    bucket: datetime.datetime
    cost_micros_total: int
    request_count: int
    value: str
    other: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        bucket = self.bucket.isoformat()

        cost_micros_total = self.cost_micros_total

        request_count = self.request_count

        value = self.value

        other = self.other

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "bucket": bucket,
                "cost_micros_total": cost_micros_total,
                "request_count": request_count,
                "value": value,
            }
        )
        if other is not UNSET:
            field_dict["other"] = other

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        bucket = datetime.datetime.fromisoformat(d.pop("bucket"))

        cost_micros_total = d.pop("cost_micros_total")

        request_count = d.pop("request_count")

        value = d.pop("value")

        other = d.pop("other", UNSET)

        spend_bucket = cls(
            bucket=bucket,
            cost_micros_total=cost_micros_total,
            request_count=request_count,
            value=value,
            other=other,
        )

        spend_bucket.additional_properties = d
        return spend_bucket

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
