from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.phone_capability import PhoneCapability
from ..models.phone_operation import PhoneOperation
from ..types import UNSET, Unset

T = TypeVar("T", bound="PhoneVendor")


@_attrs_define
class PhoneVendor:
    """
    Attributes:
        capabilities (list[PhoneCapability]):
        implemented (bool): If true, the router has an implementation for the vendor.
        ready (bool): If true, the vendor is implemented and has all the credentials that it needs.
        vendor (str):  Example: twilio.
        missing_credentials (list[str] | Unset): The environment variables of the vendor that this deployment does not
            set.
        operations (list[PhoneOperation] | Unset): The operations that the router can do with the vendor.
    """

    capabilities: list[PhoneCapability]
    implemented: bool
    ready: bool
    vendor: str
    missing_credentials: list[str] | Unset = UNSET
    operations: list[PhoneOperation] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        capabilities = []
        for capabilities_item_data in self.capabilities:
            capabilities_item = capabilities_item_data.value
            capabilities.append(capabilities_item)

        implemented = self.implemented

        ready = self.ready

        vendor = self.vendor

        missing_credentials: list[str] | Unset = UNSET
        if not isinstance(self.missing_credentials, Unset):
            missing_credentials = self.missing_credentials

        operations: list[str] | Unset = UNSET
        if not isinstance(self.operations, Unset):
            operations = []
            for operations_item_data in self.operations:
                operations_item = operations_item_data.value
                operations.append(operations_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "capabilities": capabilities,
                "implemented": implemented,
                "ready": ready,
                "vendor": vendor,
            }
        )
        if missing_credentials is not UNSET:
            field_dict["missing_credentials"] = missing_credentials
        if operations is not UNSET:
            field_dict["operations"] = operations

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        capabilities = []
        _capabilities = d.pop("capabilities")
        for capabilities_item_data in _capabilities:
            capabilities_item = PhoneCapability._decode(capabilities_item_data)

            capabilities.append(capabilities_item)

        implemented = d.pop("implemented")

        ready = d.pop("ready")

        vendor = d.pop("vendor")

        missing_credentials = cast(list[str], d.pop("missing_credentials", UNSET))

        _operations = d.pop("operations", UNSET)
        operations: list[PhoneOperation] | Unset = UNSET
        if _operations is not UNSET:
            operations = []
            for operations_item_data in _operations:
                operations_item = PhoneOperation._decode(operations_item_data)

                operations.append(operations_item)

        phone_vendor = cls(
            capabilities=capabilities,
            implemented=implemented,
            ready=ready,
            vendor=vendor,
            missing_credentials=missing_credentials,
            operations=operations,
        )

        phone_vendor.additional_properties = d
        return phone_vendor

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
