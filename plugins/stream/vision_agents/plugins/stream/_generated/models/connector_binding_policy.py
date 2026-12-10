from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connector_on_interrupt import ConnectorOnInterrupt
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorBindingPolicy")


@_attrs_define
class ConnectorBindingPolicy:
    """How the tool calls of a binding behave during speech and interruptions.

    Attributes:
        cancellable (bool | Unset): If true, the router tells the provider to stop a call that the session no longer
            waits for. Set it to false for a tool that is not safe to stop, for example a payment. It has no effect if
            on_interrupt is wait. Defaults to true.
        on_interrupt (ConnectorOnInterrupt | Unset): With cancel, the router stops the wait for the call when the turn
            is interrupted. It tells the provider to stop the call if cancellable is true. With wait, the router lets the
            call finish, up to the timeout of the binding, and adds its result to the conversation for the next turn.
        pre_speech (str | Unset): The text that the agent says while a tool of the binding runs, for example "Let me
            pull up your calendar.". It replaces the phrase that the agent selects when the model calls the tool with no
            words. A voice session that uses tts says it. Each session sends it in tool_started.
    """

    cancellable: bool | Unset = UNSET
    on_interrupt: ConnectorOnInterrupt | Unset = UNSET
    pre_speech: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cancellable = self.cancellable

        on_interrupt: str | Unset = UNSET
        if not isinstance(self.on_interrupt, Unset):
            on_interrupt = self.on_interrupt.value

        pre_speech = self.pre_speech

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if cancellable is not UNSET:
            field_dict["cancellable"] = cancellable
        if on_interrupt is not UNSET:
            field_dict["on_interrupt"] = on_interrupt
        if pre_speech is not UNSET:
            field_dict["pre_speech"] = pre_speech

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        cancellable = d.pop("cancellable", UNSET)

        _on_interrupt = d.pop("on_interrupt", UNSET)
        on_interrupt: ConnectorOnInterrupt | Unset
        if isinstance(_on_interrupt, Unset):
            on_interrupt = UNSET
        else:
            on_interrupt = ConnectorOnInterrupt._decode(_on_interrupt)

        pre_speech = d.pop("pre_speech", UNSET)

        connector_binding_policy = cls(
            cancellable=cancellable,
            on_interrupt=on_interrupt,
            pre_speech=pre_speech,
        )

        connector_binding_policy.additional_properties = d
        return connector_binding_policy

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
