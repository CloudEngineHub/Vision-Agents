from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_overwrites_thinking import ModelOverwritesThinking
from ..models.model_overwrites_verbosity import ModelOverwritesVerbosity
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelOverwrites")


@_attrs_define
class ModelOverwrites:
    """Model settings of one session. They replace the settings of the agent config.

    Attributes:
        llm (str | Unset): The LLM, as provider/model or a capability shortcut. It replaces the llm of the agent config.
        max_output_tokens (int | Unset): The maximum number of tokens in a reply, reasoning included. By default, the
            provider sets the limit.
        search (str | Unset):
        sts (str | Unset): The speech-to-speech model. If you set it, the session is native and uses no stt, llm or tts,
            even if the agent config sets them.
        stt (str | Unset):
        temperature (float | Unset): The randomness of the answer. Lower values give more predictable answers. By
            default, the provider sets the temperature.
        thinking (ModelOverwritesThinking | Unset): The reasoning effort of the model before it answers. A model that
            does not reason ignores it.
        tts (str | Unset):
        verbosity (ModelOverwritesVerbosity | Unset): The amount of detail in the answer. A model with no verbosity
            setting ignores it.
    """

    llm: str | Unset = UNSET
    max_output_tokens: int | Unset = UNSET
    search: str | Unset = UNSET
    sts: str | Unset = UNSET
    stt: str | Unset = UNSET
    temperature: float | Unset = UNSET
    thinking: ModelOverwritesThinking | Unset = UNSET
    tts: str | Unset = UNSET
    verbosity: ModelOverwritesVerbosity | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        llm = self.llm

        max_output_tokens = self.max_output_tokens

        search = self.search

        sts = self.sts

        stt = self.stt

        temperature = self.temperature

        thinking: str | Unset = UNSET
        if not isinstance(self.thinking, Unset):
            thinking = self.thinking.value

        tts = self.tts

        verbosity: str | Unset = UNSET
        if not isinstance(self.verbosity, Unset):
            verbosity = self.verbosity.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if llm is not UNSET:
            field_dict["llm"] = llm
        if max_output_tokens is not UNSET:
            field_dict["max_output_tokens"] = max_output_tokens
        if search is not UNSET:
            field_dict["search"] = search
        if sts is not UNSET:
            field_dict["sts"] = sts
        if stt is not UNSET:
            field_dict["stt"] = stt
        if temperature is not UNSET:
            field_dict["temperature"] = temperature
        if thinking is not UNSET:
            field_dict["thinking"] = thinking
        if tts is not UNSET:
            field_dict["tts"] = tts
        if verbosity is not UNSET:
            field_dict["verbosity"] = verbosity

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        llm = d.pop("llm", UNSET)

        max_output_tokens = d.pop("max_output_tokens", UNSET)

        search = d.pop("search", UNSET)

        sts = d.pop("sts", UNSET)

        stt = d.pop("stt", UNSET)

        temperature = d.pop("temperature", UNSET)

        _thinking = d.pop("thinking", UNSET)
        thinking: ModelOverwritesThinking | Unset
        if isinstance(_thinking, Unset):
            thinking = UNSET
        else:
            thinking = ModelOverwritesThinking._decode(_thinking)

        tts = d.pop("tts", UNSET)

        _verbosity = d.pop("verbosity", UNSET)
        verbosity: ModelOverwritesVerbosity | Unset
        if isinstance(_verbosity, Unset):
            verbosity = UNSET
        else:
            verbosity = ModelOverwritesVerbosity._decode(_verbosity)

        model_overwrites = cls(
            llm=llm,
            max_output_tokens=max_output_tokens,
            search=search,
            sts=sts,
            stt=stt,
            temperature=temperature,
            thinking=thinking,
            tts=tts,
            verbosity=verbosity,
        )

        model_overwrites.additional_properties = d
        return model_overwrites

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
