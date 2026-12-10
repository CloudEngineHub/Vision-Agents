from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.quota_level import QuotaLevel

T = TypeVar("T", bound="EffectiveQuota")


@_attrs_define
class EffectiveQuota:
    """The quota that applies to a user. For each value, the first level that sets it applies: the user, the app, the
    organization, then the default of the router. Both values are 0 on a router that counts nothing.

        Attributes:
            messages_per_user_per_day (int): The maximum number of responses for the user today. With 0, there is no limit.
            messages_set_by (QuotaLevel): The level that set a value of a quota. With user, the policy of the user set it.
                With app, the app policy set it. With organization, the organization policy set it. With default, it is the
                default of the router. For the default of the router, the router counts only the requests of the devices of the
                user. For the other levels, it also counts the requests of the app backend for the user.
            tokens_per_user_per_day (int): The maximum number of tokens of the responses of the user today. With 0, there is
                no limit.
            tokens_set_by (QuotaLevel): The level that set a value of a quota. With user, the policy of the user set it.
                With app, the app policy set it. With organization, the organization policy set it. With default, it is the
                default of the router. For the default of the router, the router counts only the requests of the devices of the
                user. For the other levels, it also counts the requests of the app backend for the user.
    """

    messages_per_user_per_day: int
    messages_set_by: QuotaLevel
    tokens_per_user_per_day: int
    tokens_set_by: QuotaLevel
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        messages_per_user_per_day = self.messages_per_user_per_day

        messages_set_by = self.messages_set_by.value

        tokens_per_user_per_day = self.tokens_per_user_per_day

        tokens_set_by = self.tokens_set_by.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "messages_per_user_per_day": messages_per_user_per_day,
                "messages_set_by": messages_set_by,
                "tokens_per_user_per_day": tokens_per_user_per_day,
                "tokens_set_by": tokens_set_by,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        messages_per_user_per_day = d.pop("messages_per_user_per_day")

        messages_set_by = QuotaLevel._decode(d.pop("messages_set_by"))

        tokens_per_user_per_day = d.pop("tokens_per_user_per_day")

        tokens_set_by = QuotaLevel._decode(d.pop("tokens_set_by"))

        effective_quota = cls(
            messages_per_user_per_day=messages_per_user_per_day,
            messages_set_by=messages_set_by,
            tokens_per_user_per_day=tokens_per_user_per_day,
            tokens_set_by=tokens_set_by,
        )

        effective_quota.additional_properties = d
        return effective_quota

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
