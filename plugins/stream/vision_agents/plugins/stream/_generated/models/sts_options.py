from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sts_options_turn_detection import StsOptionsTurnDetection
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.data_policy import DataPolicy
    from ..models.sts_options_overwrites import StsOptionsOverwrites


T = TypeVar("T", bound="StsOptions")


@_attrs_define
class StsOptions:
    """Options for a speech-to-speech model. If you set an option that only some models support, the router selects only a
    model that supports it.

        Attributes:
            data_policy (DataPolicy | Unset): The data rules of a request. The router sends the request only to a model
                whose declared data handling meets these rules and the rules of your organization and app. Otherwise, it refuses
                the request.
            images (bool | Unset): If true, the session sends images to the model. The router selects only a model that
                accepts images.
            input_transcript (bool | Unset): If true, the model sends a transcript of the speech that it hears.
            instructions (str | Unset): The system prompt of the model. The router sends it to the model when the session
                opens. A router config must not set it.
            interrupt_response (bool | Unset): If true, the model stops its answer when it hears the caller. Only some
                providers use it. The provider sets the behavior by default.
            languages (list[str] | Unset):
            output_transcript (bool | Unset): If true, the model sends a transcript of its answer.
            overwrites (StsOptionsOverwrites | Unset): Settings for one provider that have no field here, keyed by the name
                of the provider, for example {"openai": {"eagerness": "high"}}. In a router config, each key must be a speech-
                to-speech provider of this deployment. If a model refuses its settings, the router tries only the other models
                of the same provider. Example: {'openai': {'eagerness': 'high'}}.
            prefix_padding_ms (int | Unset): The duration in milliseconds of audio before the detected speech that the turn
                includes. If you set it, turn_detection must be server_vad or not set. It must be 0 or higher.
            providers (list[str] | Unset): Models to try, in order. Each item is a provider name, a provider/model name or a
                shortcut. If the list is not empty, the router ignores target. The router moves an unavailable model to the end
                of the list. The list must have 16 items or fewer.
            silence_ms (int | Unset): The duration in milliseconds of a pause that ends the turn of the caller. If you set
                it, turn_detection must be server_vad or not set. It must be 0 or higher.
            target (str | Unset): A provider/model or a capability shortcut. Example: sts-fast.
            text (bool | Unset): If true, the session sends text turns to the model.
            tools (bool | Unset): If true, the session gives tools to the model. If a start frame has tools, the router sets
                it to true.
            turn_detection (StsOptionsTurnDetection | Unset): How the model finds the end of the turn of the caller. With
                server_vad, a pause ends the turn. With semantic, the model uses the words of the caller. With none, the model
                does not find the end of the turn. The provider sets the method by default.
            voice (str | Unset): The name of a voice of the provider, for example marin at OpenAI or Kore at Google. The
                router sends the name to the provider as it is. Example: marin.
    """

    data_policy: DataPolicy | Unset = UNSET
    images: bool | Unset = UNSET
    input_transcript: bool | Unset = UNSET
    instructions: str | Unset = UNSET
    interrupt_response: bool | Unset = UNSET
    languages: list[str] | Unset = UNSET
    output_transcript: bool | Unset = UNSET
    overwrites: StsOptionsOverwrites | Unset = UNSET
    prefix_padding_ms: int | Unset = UNSET
    providers: list[str] | Unset = UNSET
    silence_ms: int | Unset = UNSET
    target: str | Unset = UNSET
    text: bool | Unset = UNSET
    tools: bool | Unset = UNSET
    turn_detection: StsOptionsTurnDetection | Unset = UNSET
    voice: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        data_policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.data_policy, Unset):
            data_policy = self.data_policy.to_dict()

        images = self.images

        input_transcript = self.input_transcript

        instructions = self.instructions

        interrupt_response = self.interrupt_response

        languages: list[str] | Unset = UNSET
        if not isinstance(self.languages, Unset):
            languages = self.languages

        output_transcript = self.output_transcript

        overwrites: dict[str, Any] | Unset = UNSET
        if not isinstance(self.overwrites, Unset):
            overwrites = self.overwrites.to_dict()

        prefix_padding_ms = self.prefix_padding_ms

        providers: list[str] | Unset = UNSET
        if not isinstance(self.providers, Unset):
            providers = self.providers

        silence_ms = self.silence_ms

        target = self.target

        text = self.text

        tools = self.tools

        turn_detection: str | Unset = UNSET
        if not isinstance(self.turn_detection, Unset):
            turn_detection = self.turn_detection.value

        voice = self.voice

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if data_policy is not UNSET:
            field_dict["data_policy"] = data_policy
        if images is not UNSET:
            field_dict["images"] = images
        if input_transcript is not UNSET:
            field_dict["input_transcript"] = input_transcript
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if interrupt_response is not UNSET:
            field_dict["interrupt_response"] = interrupt_response
        if languages is not UNSET:
            field_dict["languages"] = languages
        if output_transcript is not UNSET:
            field_dict["output_transcript"] = output_transcript
        if overwrites is not UNSET:
            field_dict["overwrites"] = overwrites
        if prefix_padding_ms is not UNSET:
            field_dict["prefix_padding_ms"] = prefix_padding_ms
        if providers is not UNSET:
            field_dict["providers"] = providers
        if silence_ms is not UNSET:
            field_dict["silence_ms"] = silence_ms
        if target is not UNSET:
            field_dict["target"] = target
        if text is not UNSET:
            field_dict["text"] = text
        if tools is not UNSET:
            field_dict["tools"] = tools
        if turn_detection is not UNSET:
            field_dict["turn_detection"] = turn_detection
        if voice is not UNSET:
            field_dict["voice"] = voice

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.data_policy import DataPolicy
        from ..models.sts_options_overwrites import StsOptionsOverwrites

        d = dict(src_dict)
        _data_policy = d.pop("data_policy", UNSET)
        data_policy: DataPolicy | Unset
        if isinstance(_data_policy, Unset):
            data_policy = UNSET
        else:
            data_policy = DataPolicy.from_dict(_data_policy)

        images = d.pop("images", UNSET)

        input_transcript = d.pop("input_transcript", UNSET)

        instructions = d.pop("instructions", UNSET)

        interrupt_response = d.pop("interrupt_response", UNSET)

        languages = cast(list[str], d.pop("languages", UNSET))

        output_transcript = d.pop("output_transcript", UNSET)

        _overwrites = d.pop("overwrites", UNSET)
        overwrites: StsOptionsOverwrites | Unset
        if isinstance(_overwrites, Unset):
            overwrites = UNSET
        else:
            overwrites = StsOptionsOverwrites.from_dict(_overwrites)

        prefix_padding_ms = d.pop("prefix_padding_ms", UNSET)

        providers = cast(list[str], d.pop("providers", UNSET))

        silence_ms = d.pop("silence_ms", UNSET)

        target = d.pop("target", UNSET)

        text = d.pop("text", UNSET)

        tools = d.pop("tools", UNSET)

        _turn_detection = d.pop("turn_detection", UNSET)
        turn_detection: StsOptionsTurnDetection | Unset
        if isinstance(_turn_detection, Unset):
            turn_detection = UNSET
        else:
            turn_detection = StsOptionsTurnDetection._decode(_turn_detection)

        voice = d.pop("voice", UNSET)

        sts_options = cls(
            data_policy=data_policy,
            images=images,
            input_transcript=input_transcript,
            instructions=instructions,
            interrupt_response=interrupt_response,
            languages=languages,
            output_transcript=output_transcript,
            overwrites=overwrites,
            prefix_padding_ms=prefix_padding_ms,
            providers=providers,
            silence_ms=silence_ms,
            target=target,
            text=text,
            tools=tools,
            turn_detection=turn_detection,
            voice=voice,
        )

        sts_options.additional_properties = d
        return sts_options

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
