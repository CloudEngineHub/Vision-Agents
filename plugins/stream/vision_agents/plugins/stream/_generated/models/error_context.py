from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.connector_uses import ConnectorUses


T = TypeVar("T", bound="ErrorContext")


@_attrs_define
class ErrorContext:
    """
    Attributes:
        feature (str | Unset): The feature that this deployment does not have. Only a failure with the code
            not_configured has it. For example: agent_configs, sessions, memory, spend_limits, connectors, connections,
            knowledge, knowledge_urls, telephony, sip_trunks, dlc, campaigns, billing, price_list, policies,
            scheduled_tasks, voices, simulations, management or agent_call_type. The router can add more values.
        limit (str | Unset): The tier limit that caused the refusal. Only a failure with the code tier_limit_reached has
            it. For a call or a transfer: "country", "per_day", "recipients_per_day" or "concurrent". For the sandbox of an
            agent config: "sandbox_network", "sandbox_cpu", "sandbox_memory_gb" or "sandbox_disk_gb". The router can add
            more values.
        uses (ConnectorUses | Unset):
    """

    feature: str | Unset = UNSET
    limit: str | Unset = UNSET
    uses: ConnectorUses | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        feature = self.feature

        limit = self.limit

        uses: dict[str, Any] | Unset = UNSET
        if not isinstance(self.uses, Unset):
            uses = self.uses.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if feature is not UNSET:
            field_dict["feature"] = feature
        if limit is not UNSET:
            field_dict["limit"] = limit
        if uses is not UNSET:
            field_dict["uses"] = uses

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connector_uses import ConnectorUses

        d = dict(src_dict)
        feature = d.pop("feature", UNSET)

        limit = d.pop("limit", UNSET)

        _uses = d.pop("uses", UNSET)
        uses: ConnectorUses | Unset
        if isinstance(_uses, Unset):
            uses = UNSET
        else:
            uses = ConnectorUses.from_dict(_uses)

        error_context = cls(
            feature=feature,
            limit=limit,
            uses=uses,
        )

        error_context.additional_properties = d
        return error_context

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
