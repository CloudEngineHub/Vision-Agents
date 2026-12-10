from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.simulation_request_mode import SimulationRequestMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.simulation_request_tags import SimulationRequestTags


T = TypeVar("T", bound="SimulationRequest")


@_attrs_define
class SimulationRequest:
    """
    Attributes:
        assertion (str): A statement that must be true at the end of a conversation for the conversation to pass. The
            judge model checks it.
        config_id (str): The ID of the agent config to test.
        name (str): The name of the simulation.
        scenario (str): The goal of the simulated caller, in your own words. The caller model uses it as a brief and
            replies to what the agent says.
        caller_stt (str | Unset): The routing target of the transcriber that the simulated caller uses to hear the
            agent. Defaults to en-low-latency. Only an audio simulation uses it.
        caller_target (str | Unset): The routing target of the model that plays the caller. Defaults to llm-scenario-
            runner.
        caller_tts (str | Unset): The routing target of the voice model of the simulated caller. Defaults to en-low-
            latency. Only an audio simulation uses it.
        caller_voice (str | Unset): The voice of the simulated caller. Only an audio simulation uses it.
        judge_target (str | Unset): The routing target of the judge model, which decides if each conversation passed.
            Defaults to llm-judge.
        max_turns (int | Unset): The maximum number of times that the simulated caller speaks in a conversation.
            Defaults to 12. The value 0 means 12.
        mode (SimulationRequestMode | Unset): How the simulated caller talks to the agent. With text, the caller sends
            text. With audio, the caller speaks, and the agent uses its full audio pipeline. Defaults to text.
        tags (SimulationRequestTags | Unset):
        variations (int | Unset): The number of wordings of the scenario that one run tries, each in its own
            conversation. The first wording is the scenario as written. Defaults to 1. The value 0 means 1.
    """

    assertion: str
    config_id: str
    name: str
    scenario: str
    caller_stt: str | Unset = UNSET
    caller_target: str | Unset = UNSET
    caller_tts: str | Unset = UNSET
    caller_voice: str | Unset = UNSET
    judge_target: str | Unset = UNSET
    max_turns: int | Unset = UNSET
    mode: SimulationRequestMode | Unset = UNSET
    tags: SimulationRequestTags | Unset = UNSET
    variations: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        assertion = self.assertion

        config_id = self.config_id

        name = self.name

        scenario = self.scenario

        caller_stt = self.caller_stt

        caller_target = self.caller_target

        caller_tts = self.caller_tts

        caller_voice = self.caller_voice

        judge_target = self.judge_target

        max_turns = self.max_turns

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        variations = self.variations

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "assertion": assertion,
                "config_id": config_id,
                "name": name,
                "scenario": scenario,
            }
        )
        if caller_stt is not UNSET:
            field_dict["caller_stt"] = caller_stt
        if caller_target is not UNSET:
            field_dict["caller_target"] = caller_target
        if caller_tts is not UNSET:
            field_dict["caller_tts"] = caller_tts
        if caller_voice is not UNSET:
            field_dict["caller_voice"] = caller_voice
        if judge_target is not UNSET:
            field_dict["judge_target"] = judge_target
        if max_turns is not UNSET:
            field_dict["max_turns"] = max_turns
        if mode is not UNSET:
            field_dict["mode"] = mode
        if tags is not UNSET:
            field_dict["tags"] = tags
        if variations is not UNSET:
            field_dict["variations"] = variations

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.simulation_request_tags import SimulationRequestTags

        d = dict(src_dict)
        assertion = d.pop("assertion")

        config_id = d.pop("config_id")

        name = d.pop("name")

        scenario = d.pop("scenario")

        caller_stt = d.pop("caller_stt", UNSET)

        caller_target = d.pop("caller_target", UNSET)

        caller_tts = d.pop("caller_tts", UNSET)

        caller_voice = d.pop("caller_voice", UNSET)

        judge_target = d.pop("judge_target", UNSET)

        max_turns = d.pop("max_turns", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: SimulationRequestMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = SimulationRequestMode._decode(_mode)

        _tags = d.pop("tags", UNSET)
        tags: SimulationRequestTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = SimulationRequestTags.from_dict(_tags)

        variations = d.pop("variations", UNSET)

        simulation_request = cls(
            assertion=assertion,
            config_id=config_id,
            name=name,
            scenario=scenario,
            caller_stt=caller_stt,
            caller_target=caller_target,
            caller_tts=caller_tts,
            caller_voice=caller_voice,
            judge_target=judge_target,
            max_turns=max_turns,
            mode=mode,
            tags=tags,
            variations=variations,
        )

        simulation_request.additional_properties = d
        return simulation_request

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
