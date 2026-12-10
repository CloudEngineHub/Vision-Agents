from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.skill_request_files import SkillRequestFiles


T = TypeVar("T", bound="SkillRequest")


@_attrs_define
class SkillRequest:
    """
    Attributes:
        config_id (str): The ID of the agent config of the skill. Each agent config has its own skills.
        description (str): The description of the skill. The conversation model gets only the name and the description
            of the skill.
        instructions (str): The instructions of the skill. Only the subagent gets them.
        name (str): The name of the skill. It must be unique among the skills of the agent config. It must have 255
            characters or fewer. It must not contain /, \\ or a control character, and it must not start with . or -.
        capture_video (bool | Unset): If true, the subagent gets frames from the video of the session before it runs the
            skill.
        deadline_ms (int | Unset): The maximum time in milliseconds that the subagent can work on the skill. Defaults to
            30000. The value 0 means 30000.
        files (SkillRequestFiles | Unset): The other files of the skill: the text of each file by its relative path, for
            example scripts/fill.py. Each path must be in the skill folder. The subagent reads a file only when it needs it.
            A file that does not end in .md, .mdx or .txt is a script for the sandbox. A skill with a script needs an agent
            config with a sandbox. The map must have 64 files or fewer, of 1 MiB or smaller in total.
    """

    config_id: str
    description: str
    instructions: str
    name: str
    capture_video: bool | Unset = UNSET
    deadline_ms: int | Unset = UNSET
    files: SkillRequestFiles | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        config_id = self.config_id

        description = self.description

        instructions = self.instructions

        name = self.name

        capture_video = self.capture_video

        deadline_ms = self.deadline_ms

        files: dict[str, Any] | Unset = UNSET
        if not isinstance(self.files, Unset):
            files = self.files.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "config_id": config_id,
                "description": description,
                "instructions": instructions,
                "name": name,
            }
        )
        if capture_video is not UNSET:
            field_dict["capture_video"] = capture_video
        if deadline_ms is not UNSET:
            field_dict["deadline_ms"] = deadline_ms
        if files is not UNSET:
            field_dict["files"] = files

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.skill_request_files import SkillRequestFiles

        d = dict(src_dict)
        config_id = d.pop("config_id")

        description = d.pop("description")

        instructions = d.pop("instructions")

        name = d.pop("name")

        capture_video = d.pop("capture_video", UNSET)

        deadline_ms = d.pop("deadline_ms", UNSET)

        _files = d.pop("files", UNSET)
        files: SkillRequestFiles | Unset
        if isinstance(_files, Unset):
            files = UNSET
        else:
            files = SkillRequestFiles.from_dict(_files)

        skill_request = cls(
            config_id=config_id,
            description=description,
            instructions=instructions,
            name=name,
            capture_video=capture_video,
            deadline_ms=deadline_ms,
            files=files,
        )

        skill_request.additional_properties = d
        return skill_request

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
