from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="InputParts")


@_attrs_define
class InputParts:
    """The parts of the prompts, in tokens. The router estimates the parts of each request and scales them to the input
    tokens that the provider counted. The parts are an estimate, but their sum is equal to the input tokens. A request
    with no recorded parts has 0 for each part.

        Attributes:
            images (int): Images, attached or returned by a tool.
            instructions (int): The system prompt: the instructions, skills and connector guidance of the agent.
            messages (int): The messages of the conversation, from both sides.
            tool_definitions (int): The tools that the model got: their names, descriptions and schemas.
            tool_use (int): The tool calls of the model and their results.
            video (int): Video frames, from the camera of the call or an attached video.
    """

    images: int
    instructions: int
    messages: int
    tool_definitions: int
    tool_use: int
    video: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        images = self.images

        instructions = self.instructions

        messages = self.messages

        tool_definitions = self.tool_definitions

        tool_use = self.tool_use

        video = self.video

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "images": images,
                "instructions": instructions,
                "messages": messages,
                "tool_definitions": tool_definitions,
                "tool_use": tool_use,
                "video": video,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        images = d.pop("images")

        instructions = d.pop("instructions")

        messages = d.pop("messages")

        tool_definitions = d.pop("tool_definitions")

        tool_use = d.pop("tool_use")

        video = d.pop("video")

        input_parts = cls(
            images=images,
            instructions=instructions,
            messages=messages,
            tool_definitions=tool_definitions,
            tool_use=tool_use,
            video=video,
        )

        input_parts.additional_properties = d
        return input_parts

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
