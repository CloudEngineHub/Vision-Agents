from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.call_usage import CallUsage
    from ..models.run_children import RunChildren


T = TypeVar("T", bound="Run")


@_attrs_define
class Run:
    """
    Attributes:
        final_text (str): The last text of the agent.
        model_route (str): The provider and model that answered, as provider/model.
        session_id (str): The ID of the session of the run. The session ended with the run. It is incognito, so you
            cannot read it.
        usage (CallUsage): The usage of all requests of a call, failed requests included. It is absent while the call
            runs.
        children (RunChildren | Unset): The usage of each child agent, by the name of the tool that called it. It is
            absent if the run called no child agent.
    """

    final_text: str
    model_route: str
    session_id: str
    usage: CallUsage
    children: RunChildren | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        final_text = self.final_text

        model_route = self.model_route

        session_id = self.session_id

        usage = self.usage.to_dict()

        children: dict[str, Any] | Unset = UNSET
        if not isinstance(self.children, Unset):
            children = self.children.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "final_text": final_text,
                "model_route": model_route,
                "session_id": session_id,
                "usage": usage,
            }
        )
        if children is not UNSET:
            field_dict["children"] = children

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.call_usage import CallUsage
        from ..models.run_children import RunChildren

        d = dict(src_dict)
        final_text = d.pop("final_text")

        model_route = d.pop("model_route")

        session_id = d.pop("session_id")

        usage = CallUsage.from_dict(d.pop("usage"))

        _children = d.pop("children", UNSET)
        children: RunChildren | Unset
        if isinstance(_children, Unset):
            children = UNSET
        else:
            children = RunChildren.from_dict(_children)

        run = cls(
            final_text=final_text,
            model_route=model_route,
            session_id=session_id,
            usage=usage,
            children=children,
        )

        run.additional_properties = d
        return run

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
