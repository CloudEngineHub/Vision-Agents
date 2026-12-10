from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.voicemail_action import VoicemailAction
from ..types import UNSET, Unset

T = TypeVar("T", bound="SessionVoicemail")


@_attrs_define
class SessionVoicemail:
    """The action of the agent when an answering machine answers.

    Attributes:
        action (VoicemailAction): The action of the agent when an answering machine answers. With hang_up, the agent
            ends the call and says nothing. With leave_message, the agent says message after the greeting of the machine, or
            when the call counts as a machine. Then the agent ends the call.
        message (str | Unset): The words that the agent says after the greeting of the machine, or when the call counts
            as a machine. Then the agent ends the call. If action is leave_message, the message must not be empty or only
            spaces. The router ignores it if action is hang_up.
    """

    action: VoicemailAction
    message: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        action = self.action.value

        message = self.message

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "action": action,
            }
        )
        if message is not UNSET:
            field_dict["message"] = message

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        action = VoicemailAction._decode(d.pop("action"))

        message = d.pop("message", UNSET)

        session_voicemail = cls(
            action=action,
            message=message,
        )

        session_voicemail.additional_properties = d
        return session_voicemail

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
