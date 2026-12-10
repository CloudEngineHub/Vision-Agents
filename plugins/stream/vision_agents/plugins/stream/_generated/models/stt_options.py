from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.endpointing import Endpointing
from ..models.transcript_format import TranscriptFormat
from ..models.transcription_mode import TranscriptionMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.data_policy import DataPolicy
    from ..models.stt_options_overwrites import SttOptionsOverwrites


T = TypeVar("T", bound="SttOptions")


@_attrs_define
class SttOptions:
    """Options for a speech-to-text model, for a live transcription or a recording. If you set an option that only some
    models support, the router selects only a model that supports it.

        Attributes:
            channels (int | Unset): The number of audio channels in a recording. With 2 or more, the provider transcribes
                each channel separately.
            data_policy (DataPolicy | Unset): The data rules of a request. The router sends the request only to a model
                whose declared data handling meets these rules and the rules of your organization and app. Otherwise, it refuses
                the request.
            detect_language (bool | Unset): If true, the provider detects the language of the speech.
            diarize (bool | Unset): If true, the transcript shows which speaker said each part. You cannot set it to true if
                mode is smart.
            eager_end_of_turn (bool | Unset): If true, the model sends a transcript when it detects the probable end of the
                turn, before the end is certain. It applies only to a live transcription. A model without this feature
                transcribes as usual. Defaults to true if target is not set or is en-low-latency or multilingual-low-latency.
            endpointing (Endpointing | Unset): How the end of a turn is found. With silence, a pause ends the turn. With
                semantic, a model checks the words and decides if the sentence is complete.
            entities (bool | Unset): If true, the provider finds named entities in the recording. It applies only to a
                recording.
            events (bool | Unset): Tags for sounds that are not speech, for example laughter or music. If true, the router
                selects only a model that supports these tags.
            format_ (bool | Unset): If true, the provider adds punctuation and capital letters, and formats numbers and
                dates.
            interim (bool | Unset): If true, the transcriber sends partial transcripts before each final transcript. The
                router selects only a model that supports them. It applies only to a live transcription.
            keyterms (list[str] | Unset): Words that the transcriber can get wrong, for example product or company names.
                The list must have 100 items or fewer.
            languages (list[str] | Unset): The languages of the speech, as ISO codes. The router selects only a model that
                supports all of these languages.
            max_speakers (int | Unset): The maximum number of speakers for diarization. If you set it, the router selects
                only a model that supports diarization with a maximum number of speakers. You cannot set it if mode is smart.
            mode (TranscriptionMode | Unset): How exactly the transcript follows the speech. With verbatim, the transcript
                has the filler words, repetitions and false starts. With smart, the provider removes them, corrects the grammar
                and formats the text. With smart, diarize and words must not be true, and you cannot set max_speakers. Few
                providers support both modes.
            output (TranscriptFormat | Unset): The format of a finished transcript. With json, the transcript has the words
                and the speakers. With srt or vtt, the transcript is a subtitle file. It applies only to a recording.
            overwrites (SttOptionsOverwrites | Unset): Settings for one provider that have no field here, keyed by the name
                of the provider, for example {"deepgram": {"eot_threshold": 0.6}}. In a router config, each key must be a
                speech-to-text provider of this deployment. If a model refuses its settings, the router tries only the other
                models of the same provider. Example: {'deepgram': {'eot_threshold': 0.6}}.
            profanity_filter (bool | Unset): If true, the provider masks offensive words in the transcript.
            providers (list[str] | Unset): Models to try, in order. Each item is a provider name, a provider/model name or a
                shortcut. If the list is not empty, the router ignores target. The router moves an unavailable model to the end
                of the list. The list must have 16 items or fewer.
            redact (bool | Unset): If true, the provider removes personal information from the transcript.
            sample_rate (int | Unset): The sample rate in Hz of the PCM audio on the socket. Defaults to 16000. The value 0
                means 16000. It applies only to a live transcription. Example: 16000.
            silence_ms (int | Unset): The duration in milliseconds of a pause that ends a turn. It applies only to a live
                transcription. Example: 300.
            summary (bool | Unset): If true, the provider summarizes the recording. It applies only to a recording.
            target (str | Unset): A provider/model or a capability shortcut, for example en-low-latency for a live
                transcription or en-recorded for a recording. For a live transcription, defaults to en-low-latency. For a
                recording, defaults to en-recorded, or to multilingual-recorded if languages has a language other than English.
                Example: en-low-latency.
            utterance_end_ms (int | Unset): A time in milliseconds after the last word. If you set it, the router selects
                only a model that supports endpointing. It applies only to a live transcription.
            words (bool | Unset): If true, the transcript has a timestamp for each word. It applies only to a recording. You
                cannot set it to true if mode is smart.
    """

    channels: int | Unset = UNSET
    data_policy: DataPolicy | Unset = UNSET
    detect_language: bool | Unset = UNSET
    diarize: bool | Unset = UNSET
    eager_end_of_turn: bool | Unset = UNSET
    endpointing: Endpointing | Unset = UNSET
    entities: bool | Unset = UNSET
    events: bool | Unset = UNSET
    format_: bool | Unset = UNSET
    interim: bool | Unset = UNSET
    keyterms: list[str] | Unset = UNSET
    languages: list[str] | Unset = UNSET
    max_speakers: int | Unset = UNSET
    mode: TranscriptionMode | Unset = UNSET
    output: TranscriptFormat | Unset = UNSET
    overwrites: SttOptionsOverwrites | Unset = UNSET
    profanity_filter: bool | Unset = UNSET
    providers: list[str] | Unset = UNSET
    redact: bool | Unset = UNSET
    sample_rate: int | Unset = UNSET
    silence_ms: int | Unset = UNSET
    summary: bool | Unset = UNSET
    target: str | Unset = UNSET
    utterance_end_ms: int | Unset = UNSET
    words: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        channels = self.channels

        data_policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.data_policy, Unset):
            data_policy = self.data_policy.to_dict()

        detect_language = self.detect_language

        diarize = self.diarize

        eager_end_of_turn = self.eager_end_of_turn

        endpointing: str | Unset = UNSET
        if not isinstance(self.endpointing, Unset):
            endpointing = self.endpointing.value

        entities = self.entities

        events = self.events

        format_ = self.format_

        interim = self.interim

        keyterms: list[str] | Unset = UNSET
        if not isinstance(self.keyterms, Unset):
            keyterms = self.keyterms

        languages: list[str] | Unset = UNSET
        if not isinstance(self.languages, Unset):
            languages = self.languages

        max_speakers = self.max_speakers

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        output: str | Unset = UNSET
        if not isinstance(self.output, Unset):
            output = self.output.value

        overwrites: dict[str, Any] | Unset = UNSET
        if not isinstance(self.overwrites, Unset):
            overwrites = self.overwrites.to_dict()

        profanity_filter = self.profanity_filter

        providers: list[str] | Unset = UNSET
        if not isinstance(self.providers, Unset):
            providers = self.providers

        redact = self.redact

        sample_rate = self.sample_rate

        silence_ms = self.silence_ms

        summary = self.summary

        target = self.target

        utterance_end_ms = self.utterance_end_ms

        words = self.words

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if channels is not UNSET:
            field_dict["channels"] = channels
        if data_policy is not UNSET:
            field_dict["data_policy"] = data_policy
        if detect_language is not UNSET:
            field_dict["detect_language"] = detect_language
        if diarize is not UNSET:
            field_dict["diarize"] = diarize
        if eager_end_of_turn is not UNSET:
            field_dict["eager_end_of_turn"] = eager_end_of_turn
        if endpointing is not UNSET:
            field_dict["endpointing"] = endpointing
        if entities is not UNSET:
            field_dict["entities"] = entities
        if events is not UNSET:
            field_dict["events"] = events
        if format_ is not UNSET:
            field_dict["format"] = format_
        if interim is not UNSET:
            field_dict["interim"] = interim
        if keyterms is not UNSET:
            field_dict["keyterms"] = keyterms
        if languages is not UNSET:
            field_dict["languages"] = languages
        if max_speakers is not UNSET:
            field_dict["max_speakers"] = max_speakers
        if mode is not UNSET:
            field_dict["mode"] = mode
        if output is not UNSET:
            field_dict["output"] = output
        if overwrites is not UNSET:
            field_dict["overwrites"] = overwrites
        if profanity_filter is not UNSET:
            field_dict["profanity_filter"] = profanity_filter
        if providers is not UNSET:
            field_dict["providers"] = providers
        if redact is not UNSET:
            field_dict["redact"] = redact
        if sample_rate is not UNSET:
            field_dict["sample_rate"] = sample_rate
        if silence_ms is not UNSET:
            field_dict["silence_ms"] = silence_ms
        if summary is not UNSET:
            field_dict["summary"] = summary
        if target is not UNSET:
            field_dict["target"] = target
        if utterance_end_ms is not UNSET:
            field_dict["utterance_end_ms"] = utterance_end_ms
        if words is not UNSET:
            field_dict["words"] = words

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.data_policy import DataPolicy
        from ..models.stt_options_overwrites import SttOptionsOverwrites

        d = dict(src_dict)
        channels = d.pop("channels", UNSET)

        _data_policy = d.pop("data_policy", UNSET)
        data_policy: DataPolicy | Unset
        if isinstance(_data_policy, Unset):
            data_policy = UNSET
        else:
            data_policy = DataPolicy.from_dict(_data_policy)

        detect_language = d.pop("detect_language", UNSET)

        diarize = d.pop("diarize", UNSET)

        eager_end_of_turn = d.pop("eager_end_of_turn", UNSET)

        _endpointing = d.pop("endpointing", UNSET)
        endpointing: Endpointing | Unset
        if isinstance(_endpointing, Unset):
            endpointing = UNSET
        else:
            endpointing = Endpointing._decode(_endpointing)

        entities = d.pop("entities", UNSET)

        events = d.pop("events", UNSET)

        format_ = d.pop("format", UNSET)

        interim = d.pop("interim", UNSET)

        keyterms = cast(list[str], d.pop("keyterms", UNSET))

        languages = cast(list[str], d.pop("languages", UNSET))

        max_speakers = d.pop("max_speakers", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: TranscriptionMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = TranscriptionMode._decode(_mode)

        _output = d.pop("output", UNSET)
        output: TranscriptFormat | Unset
        if isinstance(_output, Unset):
            output = UNSET
        else:
            output = TranscriptFormat._decode(_output)

        _overwrites = d.pop("overwrites", UNSET)
        overwrites: SttOptionsOverwrites | Unset
        if isinstance(_overwrites, Unset):
            overwrites = UNSET
        else:
            overwrites = SttOptionsOverwrites.from_dict(_overwrites)

        profanity_filter = d.pop("profanity_filter", UNSET)

        providers = cast(list[str], d.pop("providers", UNSET))

        redact = d.pop("redact", UNSET)

        sample_rate = d.pop("sample_rate", UNSET)

        silence_ms = d.pop("silence_ms", UNSET)

        summary = d.pop("summary", UNSET)

        target = d.pop("target", UNSET)

        utterance_end_ms = d.pop("utterance_end_ms", UNSET)

        words = d.pop("words", UNSET)

        stt_options = cls(
            channels=channels,
            data_policy=data_policy,
            detect_language=detect_language,
            diarize=diarize,
            eager_end_of_turn=eager_end_of_turn,
            endpointing=endpointing,
            entities=entities,
            events=events,
            format_=format_,
            interim=interim,
            keyterms=keyterms,
            languages=languages,
            max_speakers=max_speakers,
            mode=mode,
            output=output,
            overwrites=overwrites,
            profanity_filter=profanity_filter,
            providers=providers,
            redact=redact,
            sample_rate=sample_rate,
            silence_ms=silence_ms,
            summary=summary,
            target=target,
            utterance_end_ms=utterance_end_ms,
            words=words,
        )

        stt_options.additional_properties = d
        return stt_options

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
