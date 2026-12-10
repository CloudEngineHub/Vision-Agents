from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.quota import Quota


T = TypeVar("T", bound="UserPolicyInput")


@_attrs_define
class UserPolicyInput:
    """An end user's own policy. It has only a quota.

    Attributes:
        quota (Quota | Unset): The maximum use of one end user in a UTC day. For each value, the first level with a
            value applies: the user policy (/v1/policies/users/{user_id}), the app policy, the organization policy, then the
            default of the router. A quota in a policy counts only by user, and counts all use of the user: from their
            devices and from the app backend for the user. The default of the router counts only the requests of devices. It
            also counts by device IP address, and an IPv6 address by its /64. In a session that the app backend opened, a
            turn counts toward the quota of its sender, on the UTC day of the turn. A request over the quota gets a 429
            rate_limited with Retry-After, and its message gives the quota. A counted request has the headers X-Quota-Limit,
            X-Quota-Remaining and X-Quota-Reset.
    """

    quota: Quota | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        quota: dict[str, Any] | Unset = UNSET
        if not isinstance(self.quota, Unset):
            quota = self.quota.to_dict()

        field_dict: dict[str, Any] = {}

        field_dict.update({})
        if quota is not UNSET:
            field_dict["quota"] = quota

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.quota import Quota

        d = dict(src_dict)
        _quota = d.pop("quota", UNSET)
        quota: Quota | Unset
        if isinstance(_quota, Unset):
            quota = UNSET
        else:
            quota = Quota.from_dict(_quota)

        user_policy_input = cls(
            quota=quota,
        )

        return user_policy_input
