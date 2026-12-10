from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.account_balance_state import AccountBalanceState
from ..models.account_balance_warning_source import AccountBalanceWarningSource
from ..models.account_status import AccountStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.limits import Limits
    from ..models.spend_hard_limit_usage import SpendHardLimitUsage


T = TypeVar("T", bound="Account")


@_attrs_define
class Account:
    """The account of an organization: balance, credit, spend, status, tier, warning threshold and limits.

    Attributes:
        balance_micros (int): The amount that the organization can spend now, in millionths of a dollar. It is the
            credit, less the spend and the amount reserved for work in progress. The X-Stream-Balance-Micros response header
            shows the same balance.
        balance_state (AccountBalanceState): The state of balance_micros. With exhausted, it is 0 or lower. With low, it
            is at or below balance_warning_micros. With ok, it is above both.
        balance_warning_micros (int): The warning threshold of the balance, in millionths of a dollar. At or below it,
            the X-Stream-Balance-Warning header is low, and the stream event destinations of the organization get
            account.balance_low. It is 0 if no threshold is set.
        balance_warning_source (AccountBalanceWarningSource): The source of balance_warning_micros. With tier, it is the
            threshold of the tier. With account, Stream set it for this organization. With organization_policy, it is the
            balance_warning_micros of the organization policy. The organization policy overrides the other two sources.
        funded (bool): If true, the organization has credit that is not trial credit: a top-up, less its refunds and
            disputes, or credit from Stream staff. If the organization has only trial credit, a purchase of a phone number
            or a 10DLC registration fails with top_up_required.
        granted_micros (int): The sum of all credit entries, in millionths of a dollar.
        limits (Limits):
        organization_id (str):
        spent_micros (int): The sum of all recorded billable work, in millionths of a dollar.
        status (AccountStatus): The status of the account. With suspended, the router refuses all work of the
            organization, including free work, until Stream restores the account.
        tier (str): The billing tier of the organization.
        trial_micros (int): The part of granted_micros that is trial credit from Stream, in millionths of a dollar.
        own_limits (list[str] | None | Unset): The settings in limits that Stream set for this organization. Each one
            replaces the tier value. Each setting is a dotted path such as channels.voice.concurrent.
        spend_hard_limit (SpendHardLimitUsage | Unset): The maximum spend of the organization in the UTC day and in the
            calendar month. It applies in addition to the credit and the limits of the organization. Only Stream sets it. An
            absent interval has no limit.
    """

    balance_micros: int
    balance_state: AccountBalanceState
    balance_warning_micros: int
    balance_warning_source: AccountBalanceWarningSource
    funded: bool
    granted_micros: int
    limits: Limits
    organization_id: str
    spent_micros: int
    status: AccountStatus
    tier: str
    trial_micros: int
    own_limits: list[str] | None | Unset = UNSET
    spend_hard_limit: SpendHardLimitUsage | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        balance_micros = self.balance_micros

        balance_state = self.balance_state.value

        balance_warning_micros = self.balance_warning_micros

        balance_warning_source = self.balance_warning_source.value

        funded = self.funded

        granted_micros = self.granted_micros

        limits = self.limits.to_dict()

        organization_id = self.organization_id

        spent_micros = self.spent_micros

        status = self.status.value

        tier = self.tier

        trial_micros = self.trial_micros

        own_limits: list[str] | None | Unset
        if isinstance(self.own_limits, Unset):
            own_limits = UNSET
        elif isinstance(self.own_limits, list):
            own_limits = self.own_limits

        else:
            own_limits = self.own_limits

        spend_hard_limit: dict[str, Any] | Unset = UNSET
        if not isinstance(self.spend_hard_limit, Unset):
            spend_hard_limit = self.spend_hard_limit.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "balance_micros": balance_micros,
                "balance_state": balance_state,
                "balance_warning_micros": balance_warning_micros,
                "balance_warning_source": balance_warning_source,
                "funded": funded,
                "granted_micros": granted_micros,
                "limits": limits,
                "organization_id": organization_id,
                "spent_micros": spent_micros,
                "status": status,
                "tier": tier,
                "trial_micros": trial_micros,
            }
        )
        if own_limits is not UNSET:
            field_dict["own_limits"] = own_limits
        if spend_hard_limit is not UNSET:
            field_dict["spend_hard_limit"] = spend_hard_limit

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.limits import Limits
        from ..models.spend_hard_limit_usage import SpendHardLimitUsage

        d = dict(src_dict)
        balance_micros = d.pop("balance_micros")

        balance_state = AccountBalanceState._decode(d.pop("balance_state"))

        balance_warning_micros = d.pop("balance_warning_micros")

        balance_warning_source = AccountBalanceWarningSource._decode(
            d.pop("balance_warning_source")
        )

        funded = d.pop("funded")

        granted_micros = d.pop("granted_micros")

        limits = Limits.from_dict(d.pop("limits"))

        organization_id = d.pop("organization_id")

        spent_micros = d.pop("spent_micros")

        status = AccountStatus._decode(d.pop("status"))

        tier = d.pop("tier")

        trial_micros = d.pop("trial_micros")

        def _parse_own_limits(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                own_limits_type_0 = cast(list[str], data)

                return own_limits_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        own_limits = _parse_own_limits(d.pop("own_limits", UNSET))

        _spend_hard_limit = d.pop("spend_hard_limit", UNSET)
        spend_hard_limit: SpendHardLimitUsage | Unset
        if isinstance(_spend_hard_limit, Unset):
            spend_hard_limit = UNSET
        else:
            spend_hard_limit = SpendHardLimitUsage.from_dict(_spend_hard_limit)

        account = cls(
            balance_micros=balance_micros,
            balance_state=balance_state,
            balance_warning_micros=balance_warning_micros,
            balance_warning_source=balance_warning_source,
            funded=funded,
            granted_micros=granted_micros,
            limits=limits,
            organization_id=organization_id,
            spent_micros=spent_micros,
            status=status,
            tier=tier,
            trial_micros=trial_micros,
            own_limits=own_limits,
            spend_hard_limit=spend_hard_limit,
        )

        account.additional_properties = d
        return account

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
