from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.data_policy import DataPolicy
    from ..models.tts_options_overwrites import TtsOptionsOverwrites
    from ..models.tts_options_pronunciations import TtsOptionsPronunciations


T = TypeVar("T", bound="TtsOptions")


@_attrs_define
class TtsOptions:
    """Options for a text-to-speech voice. If you set an option that only some models support, the router selects only a
    model that supports it.

        Attributes:
            chunk_schedule (list[int] | Unset): A chunk schedule for a live voice, as character counts. If you set it, the
                router selects only a model that supports a chunk schedule.
            data_policy (DataPolicy | Unset): The data rules of a request. The router sends the request only to a model
                whose declared data handling meets these rules and the rules of your organization and app. Otherwise, it refuses
                the request.
            emotion (str | Unset): The emotion of the voice. If you set it, the router selects only a model that supports
                emotions.
            format_ (str | Unset): The audio format: codec, sample rate and bitrate in one name, for example pcm_16000,
                mp3_44100_128, or ulaw_8000 for a phone call. Example: pcm_16000.
            languages (list[str] | Unset):
            overwrites (TtsOptionsOverwrites | Unset): Settings for one provider that have no field here, keyed by the name
                of the provider. In a router config, each key must be a text-to-speech provider of this deployment. If you do
                not set voice and some providers have a voice_id here, the router tries only those providers, with that voice.
                If a model refuses its settings, the router tries only the other models of the same provider. Example:
                {'elevenlabs': {'voice_id': '21m00Tcm4TlvDq8ikWAM'}}.
            pronunciations (TtsOptionsPronunciations | Unset): Pronunciations of words, keyed by the word. If you set it,
                the router selects only a model that supports pronunciations.
            providers (list[str] | Unset): Models to try, in order. Each item is a provider name, a provider/model name or a
                shortcut. If the list is not empty, the router ignores target. The router moves an unavailable model to the end
                of the list. The list must have 16 items or fewer.
            similarity (float | Unset): The similarity of a cloned voice to its reference audio.
            speed (float | Unset): The speed of the speech. The value 1 is the usual speed of the voice. A provider refuses
                a speed outside its range. Example: 1.
            stability (float | Unset): The stability of the voice. With a higher value, the voice has less variation.
            style (str | Unset): The style of the speech. If you set it, the router selects only a model that supports
                emotions.
            target (str | Unset): A provider/model or a capability shortcut. For a live voice, defaults to en-low-latency.
                For a recording, defaults to en-recorded, or to multilingual-recorded if languages has a language other than
                English. Example: en-low-latency.
            voice (str | Unset): The voice: the voice ID of a provider, or the ID or name of one of your own voices. Add the
                prefix custom: to use only your own voices. With the prefix, a name that is not one of your voices causes an
                error. Example: custom:receptionist.
            volume (float | Unset): The volume of the speech. If you set it, the router selects only a model that supports
                volume.
    """

    chunk_schedule: list[int] | Unset = UNSET
    data_policy: DataPolicy | Unset = UNSET
    emotion: str | Unset = UNSET
    format_: str | Unset = UNSET
    languages: list[str] | Unset = UNSET
    overwrites: TtsOptionsOverwrites | Unset = UNSET
    pronunciations: TtsOptionsPronunciations | Unset = UNSET
    providers: list[str] | Unset = UNSET
    similarity: float | Unset = UNSET
    speed: float | Unset = UNSET
    stability: float | Unset = UNSET
    style: str | Unset = UNSET
    target: str | Unset = UNSET
    voice: str | Unset = UNSET
    volume: float | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        chunk_schedule: list[int] | Unset = UNSET
        if not isinstance(self.chunk_schedule, Unset):
            chunk_schedule = self.chunk_schedule

        data_policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.data_policy, Unset):
            data_policy = self.data_policy.to_dict()

        emotion = self.emotion

        format_ = self.format_

        languages: list[str] | Unset = UNSET
        if not isinstance(self.languages, Unset):
            languages = self.languages

        overwrites: dict[str, Any] | Unset = UNSET
        if not isinstance(self.overwrites, Unset):
            overwrites = self.overwrites.to_dict()

        pronunciations: dict[str, Any] | Unset = UNSET
        if not isinstance(self.pronunciations, Unset):
            pronunciations = self.pronunciations.to_dict()

        providers: list[str] | Unset = UNSET
        if not isinstance(self.providers, Unset):
            providers = self.providers

        similarity = self.similarity

        speed = self.speed

        stability = self.stability

        style = self.style

        target = self.target

        voice = self.voice

        volume = self.volume

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if chunk_schedule is not UNSET:
            field_dict["chunk_schedule"] = chunk_schedule
        if data_policy is not UNSET:
            field_dict["data_policy"] = data_policy
        if emotion is not UNSET:
            field_dict["emotion"] = emotion
        if format_ is not UNSET:
            field_dict["format"] = format_
        if languages is not UNSET:
            field_dict["languages"] = languages
        if overwrites is not UNSET:
            field_dict["overwrites"] = overwrites
        if pronunciations is not UNSET:
            field_dict["pronunciations"] = pronunciations
        if providers is not UNSET:
            field_dict["providers"] = providers
        if similarity is not UNSET:
            field_dict["similarity"] = similarity
        if speed is not UNSET:
            field_dict["speed"] = speed
        if stability is not UNSET:
            field_dict["stability"] = stability
        if style is not UNSET:
            field_dict["style"] = style
        if target is not UNSET:
            field_dict["target"] = target
        if voice is not UNSET:
            field_dict["voice"] = voice
        if volume is not UNSET:
            field_dict["volume"] = volume

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.data_policy import DataPolicy
        from ..models.tts_options_overwrites import TtsOptionsOverwrites
        from ..models.tts_options_pronunciations import TtsOptionsPronunciations

        d = dict(src_dict)
        chunk_schedule = cast(list[int], d.pop("chunk_schedule", UNSET))

        _data_policy = d.pop("data_policy", UNSET)
        data_policy: DataPolicy | Unset
        if isinstance(_data_policy, Unset):
            data_policy = UNSET
        else:
            data_policy = DataPolicy.from_dict(_data_policy)

        emotion = d.pop("emotion", UNSET)

        format_ = d.pop("format", UNSET)

        languages = cast(list[str], d.pop("languages", UNSET))

        _overwrites = d.pop("overwrites", UNSET)
        overwrites: TtsOptionsOverwrites | Unset
        if isinstance(_overwrites, Unset):
            overwrites = UNSET
        else:
            overwrites = TtsOptionsOverwrites.from_dict(_overwrites)

        _pronunciations = d.pop("pronunciations", UNSET)
        pronunciations: TtsOptionsPronunciations | Unset
        if isinstance(_pronunciations, Unset):
            pronunciations = UNSET
        else:
            pronunciations = TtsOptionsPronunciations.from_dict(_pronunciations)

        providers = cast(list[str], d.pop("providers", UNSET))

        similarity = d.pop("similarity", UNSET)

        speed = d.pop("speed", UNSET)

        stability = d.pop("stability", UNSET)

        style = d.pop("style", UNSET)

        target = d.pop("target", UNSET)

        voice = d.pop("voice", UNSET)

        volume = d.pop("volume", UNSET)

        tts_options = cls(
            chunk_schedule=chunk_schedule,
            data_policy=data_policy,
            emotion=emotion,
            format_=format_,
            languages=languages,
            overwrites=overwrites,
            pronunciations=pronunciations,
            providers=providers,
            similarity=similarity,
            speed=speed,
            stability=stability,
            style=style,
            target=target,
            voice=voice,
            volume=volume,
        )

        tts_options.additional_properties = d
        return tts_options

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
