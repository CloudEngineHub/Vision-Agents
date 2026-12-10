from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.session_tool_executor import SessionToolExecutor
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.session_tool_approval import SessionToolApproval
    from ..models.session_tool_parameters import SessionToolParameters


T = TypeVar("T", bound="SessionTool")


@_attrs_define
class SessionTool:
    """A function of the caller that the model can call. The caller runs it and answers over the events socket.

    Attributes:
        description (str): The function of the tool. The model uses it to decide when to call the tool.
        name (str):
        approval (SessionToolApproval | Unset): The approval question that a person must answer before each call of the
            tool runs. In a persistent conversation, the ai_tool_call attachment of the call opens as awaiting_approval for
            the person whose command it answers. Every channel member can read the question. The caller sends the answer
            with tool_approval on the events socket. After a decline, the router shows the call as cancelled. The caller
            must still send tool_result for the call. On a voice call, the agent asks the question, with each {argument}
            filled in from the call, and the model gets confirm_tool_call. The router sends the call, with approved true,
            only if the person says yes within 15 seconds after the question ends. The timeout of the tool starts then.
        display_title (str | Unset): A short text about the call for the people in the conversation, for example
            "Checking your location". The ai_tool_call attachment of the reply shows it.
        executor (SessionToolExecutor | Unset): The side that runs the tool. A client tool runs on the device of a
            person. In a persistent conversation, the router holds the call until the device of the person whose command it
            answers responds. Every channel member can read the arguments of the call. The caller answers the call over the
            events socket. Defaults to server.
        interruptible (bool | Unset): If true, the router cancels a running call when a person interrupts the agent. The
            events socket gets tool_cancel, and the model answers the new turn without the result.
        parameters (SessionToolParameters | Unset): The arguments, as a JSON Schema object.
        timeout_ms (int | Unset): The maximum duration of one call, in milliseconds. After it, the model gets a failure
            and the events socket gets tool_cancel. By default, or with 0, the tool uses tool_timeout_ms of the session.
    """

    description: str
    name: str
    approval: SessionToolApproval | Unset = UNSET
    display_title: str | Unset = UNSET
    executor: SessionToolExecutor | Unset = UNSET
    interruptible: bool | Unset = UNSET
    parameters: SessionToolParameters | Unset = UNSET
    timeout_ms: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        description = self.description

        name = self.name

        approval: dict[str, Any] | Unset = UNSET
        if not isinstance(self.approval, Unset):
            approval = self.approval.to_dict()

        display_title = self.display_title

        executor: str | Unset = UNSET
        if not isinstance(self.executor, Unset):
            executor = self.executor.value

        interruptible = self.interruptible

        parameters: dict[str, Any] | Unset = UNSET
        if not isinstance(self.parameters, Unset):
            parameters = self.parameters.to_dict()

        timeout_ms = self.timeout_ms

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "description": description,
                "name": name,
            }
        )
        if approval is not UNSET:
            field_dict["approval"] = approval
        if display_title is not UNSET:
            field_dict["display_title"] = display_title
        if executor is not UNSET:
            field_dict["executor"] = executor
        if interruptible is not UNSET:
            field_dict["interruptible"] = interruptible
        if parameters is not UNSET:
            field_dict["parameters"] = parameters
        if timeout_ms is not UNSET:
            field_dict["timeout_ms"] = timeout_ms

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.session_tool_approval import SessionToolApproval
        from ..models.session_tool_parameters import SessionToolParameters

        d = dict(src_dict)
        description = d.pop("description")

        name = d.pop("name")

        _approval = d.pop("approval", UNSET)
        approval: SessionToolApproval | Unset
        if isinstance(_approval, Unset):
            approval = UNSET
        else:
            approval = SessionToolApproval.from_dict(_approval)

        display_title = d.pop("display_title", UNSET)

        _executor = d.pop("executor", UNSET)
        executor: SessionToolExecutor | Unset
        if isinstance(_executor, Unset):
            executor = UNSET
        else:
            executor = SessionToolExecutor._decode(_executor)

        interruptible = d.pop("interruptible", UNSET)

        _parameters = d.pop("parameters", UNSET)
        parameters: SessionToolParameters | Unset
        if isinstance(_parameters, Unset):
            parameters = UNSET
        else:
            parameters = SessionToolParameters.from_dict(_parameters)

        timeout_ms = d.pop("timeout_ms", UNSET)

        session_tool = cls(
            description=description,
            name=name,
            approval=approval,
            display_title=display_title,
            executor=executor,
            interruptible=interruptible,
            parameters=parameters,
            timeout_ms=timeout_ms,
        )

        session_tool.additional_properties = d
        return session_tool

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
