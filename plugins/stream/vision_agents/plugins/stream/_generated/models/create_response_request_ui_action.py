from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="CreateResponseRequestUiAction")


@_attrs_define
class CreateResponseRequestUiAction:
    """The action of the person in the generated UI of an earlier reply, for example a tap or a form submit. It is an
    object with the reply (message_id), the format of the UI (format), the action (name) and its data (payload). It must
    be 8 KB or smaller as JSON. The message of the person has it in custom.ai_ui_action. The model gets it after the
    text.

    """

    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        create_response_request_ui_action = cls()

        create_response_request_ui_action.additional_properties = d
        return create_response_request_ui_action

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
