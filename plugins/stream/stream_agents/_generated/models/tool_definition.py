from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.session_tool_approval import SessionToolApproval
    from ..models.tool_definition_parameters import ToolDefinitionParameters


T = TypeVar("T", bound="ToolDefinition")


@_attrs_define
class ToolDefinition:
    """The description, arguments and approval of one function in a tool group.

    Attributes:
        description (str): A text that says what the function does.
        name (str): The name of the function, as the group's tools names it.
        approval (SessionToolApproval | Unset): Says a person must allow each call before it runs. In a persistent
            conversation the call's ai_tool_call attachment opens as awaiting_approval, addressed to the person whose
            command it answers (and, for a client tool, their install), and carries this question for their client to ask.
            The caller collects the answer and reports it over the events socket with tool_approval: allowed, the call goes
            on as it would have (awaiting_client for a client tool, running otherwise); declined, it is cancelled. The
            caller still answers the call with tool_result either way. Every channel member can read the question. On a
            voice call the router asks instead: it does not send the call, answers the model at once with the title, each
            {argument} in it filled in from the call, and offers the model confirm_tool_call. A cascade says the question as
            written; a speech-to-speech model is told to ask it in those words. Only a yes within 15 seconds of the question
            finishing sends the call, under its own id and with approved true, and the tool's timeout starts then. A no, or
            silence, declines it, and the call is never sent.
        display_title (str | Unset): A short title for a call of the function, such as "Checking your location". If you
            do not send it, the function has no title.
        parameters (ToolDefinitionParameters | Unset): A JSON Schema object that describes the arguments of the
            function, at most 64 KiB as JSON and 32 levels deep. Leave it out for a function that takes no arguments.
    """

    description: str
    name: str
    approval: SessionToolApproval | Unset = UNSET
    display_title: str | Unset = UNSET
    parameters: ToolDefinitionParameters | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        description = self.description

        name = self.name

        approval: dict[str, Any] | Unset = UNSET
        if not isinstance(self.approval, Unset):
            approval = self.approval.to_dict()

        display_title = self.display_title

        parameters: dict[str, Any] | Unset = UNSET
        if not isinstance(self.parameters, Unset):
            parameters = self.parameters.to_dict()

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
        if parameters is not UNSET:
            field_dict["parameters"] = parameters

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.session_tool_approval import SessionToolApproval
        from ..models.tool_definition_parameters import ToolDefinitionParameters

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

        _parameters = d.pop("parameters", UNSET)
        parameters: ToolDefinitionParameters | Unset
        if isinstance(_parameters, Unset):
            parameters = UNSET
        else:
            parameters = ToolDefinitionParameters.from_dict(_parameters)

        tool_definition = cls(
            description=description,
            name=name,
            approval=approval,
            display_title=display_title,
            parameters=parameters,
        )

        tool_definition.additional_properties = d
        return tool_definition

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
