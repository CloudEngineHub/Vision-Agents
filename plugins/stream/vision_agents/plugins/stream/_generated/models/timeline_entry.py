from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.floor_check import FloorCheck
    from ..models.guardrail_check import GuardrailCheck
    from ..models.model_call_timing import ModelCallTiming


T = TypeVar("T", bound="TimelineEntry")


@_attrs_define
class TimelineEntry:
    """
    Attributes:
        started_at (datetime.datetime):
        turn_id (str):
        audio_out_ms (float | Unset): The speech time of the agent.
        cadence_ms (float | Unset): The time from the last change of the transcript to the complete turn that goes to
            the flow controller, the model that decides whether the agent answers the turn.
        decision_ms (float | Unset): The time from the complete turn to the request to the main model, with the decision
            of the flow controller and the wait in the queue.
        first_audible_frame_ms (float | None | Unset): The time from the last transcript revision to the first frame of
            the reply that is not silence on the outgoing track. At that time, the caller can first hear the reply.
            Different from roundtrip_ms, it does not include the wait for a long first chunk to go into the queue. It is
            absent if the edge does not send it.
        first_frame_queued_ms (float | None | Unset): The time from the last transcript revision to the first frame of
            the reply in the queue of the outgoing track. It is absent if the edge does not send it.
        heard (str | Unset): What the caller said, if the router can match it to this turn.
        interrupted (bool | Unset): If true, the caller talked over the answer.
        llm_ttft_ms (float | None | Unset): The time from the request to the model to its first token.
        model_calls (list[ModelCallTiming] | Unset): The model requests of this turn, with the flow decisions and the
            work of the subagent.
        model_to_first_text_ms (float | Unset): The time from the main model request to the first text delta in the
            voice pipeline.
        roundtrip_ms (float | Unset): The time from the last transcript revision to the first published audio. It
            includes cadence_ms.
        said (str | Unset): The answer of the agent.
        speech_end_to_audible_ms (float | None | Unset): The time from the last input audio to the first frame of the
            reply that is not silence on the outgoing track. The router estimates it as it estimates speech_end_to_audio_ms.
            It does not include network transport and playback.
        speech_end_to_audio_ms (float | None | Unset): The time from the last input audio to the first output audio. The
            router estimates it from the STT processing time of the provider and roundtrip_ms. It does not include network
            transport and playback.
        stt_latency_ms (float | None | Unset): The decode time of the provider for the transcript that completed the
            turn.
        text_to_tts_ms (float | Unset): The time from the first text delta to the first TTS request.
        tts_to_audio_ms (float | Unset): The time from the first TTS request to the first audio chunk published to the
            edge.
        tts_ttfb_ms (float | None | Unset): The time from the first sentence sent to the TTS provider to the first
            audio.
        floor_checks (list[FloorCheck] | Unset): The chorus-asr floor-control checks of this turn: the latest 40, with
            the oldest check first. It is absent for an agent without chorus-asr floor control.
        guardrail (GuardrailCheck | Unset):
    """

    started_at: datetime.datetime
    turn_id: str
    audio_out_ms: float | Unset = UNSET
    cadence_ms: float | Unset = UNSET
    decision_ms: float | Unset = UNSET
    first_audible_frame_ms: float | None | Unset = UNSET
    first_frame_queued_ms: float | None | Unset = UNSET
    heard: str | Unset = UNSET
    interrupted: bool | Unset = UNSET
    llm_ttft_ms: float | None | Unset = UNSET
    model_calls: list[ModelCallTiming] | Unset = UNSET
    model_to_first_text_ms: float | Unset = UNSET
    roundtrip_ms: float | Unset = UNSET
    said: str | Unset = UNSET
    speech_end_to_audible_ms: float | None | Unset = UNSET
    speech_end_to_audio_ms: float | None | Unset = UNSET
    stt_latency_ms: float | None | Unset = UNSET
    text_to_tts_ms: float | Unset = UNSET
    tts_to_audio_ms: float | Unset = UNSET
    tts_ttfb_ms: float | None | Unset = UNSET
    floor_checks: list[FloorCheck] | Unset = UNSET
    guardrail: GuardrailCheck | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        started_at = self.started_at.isoformat()

        turn_id = self.turn_id

        audio_out_ms = self.audio_out_ms

        cadence_ms = self.cadence_ms

        decision_ms = self.decision_ms

        first_audible_frame_ms: float | None | Unset
        if isinstance(self.first_audible_frame_ms, Unset):
            first_audible_frame_ms = UNSET
        else:
            first_audible_frame_ms = self.first_audible_frame_ms

        first_frame_queued_ms: float | None | Unset
        if isinstance(self.first_frame_queued_ms, Unset):
            first_frame_queued_ms = UNSET
        else:
            first_frame_queued_ms = self.first_frame_queued_ms

        heard = self.heard

        interrupted = self.interrupted

        llm_ttft_ms: float | None | Unset
        if isinstance(self.llm_ttft_ms, Unset):
            llm_ttft_ms = UNSET
        else:
            llm_ttft_ms = self.llm_ttft_ms

        model_calls: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.model_calls, Unset):
            model_calls = []
            for model_calls_item_data in self.model_calls:
                model_calls_item = model_calls_item_data.to_dict()
                model_calls.append(model_calls_item)

        model_to_first_text_ms = self.model_to_first_text_ms

        roundtrip_ms = self.roundtrip_ms

        said = self.said

        speech_end_to_audible_ms: float | None | Unset
        if isinstance(self.speech_end_to_audible_ms, Unset):
            speech_end_to_audible_ms = UNSET
        else:
            speech_end_to_audible_ms = self.speech_end_to_audible_ms

        speech_end_to_audio_ms: float | None | Unset
        if isinstance(self.speech_end_to_audio_ms, Unset):
            speech_end_to_audio_ms = UNSET
        else:
            speech_end_to_audio_ms = self.speech_end_to_audio_ms

        stt_latency_ms: float | None | Unset
        if isinstance(self.stt_latency_ms, Unset):
            stt_latency_ms = UNSET
        else:
            stt_latency_ms = self.stt_latency_ms

        text_to_tts_ms = self.text_to_tts_ms

        tts_to_audio_ms = self.tts_to_audio_ms

        tts_ttfb_ms: float | None | Unset
        if isinstance(self.tts_ttfb_ms, Unset):
            tts_ttfb_ms = UNSET
        else:
            tts_ttfb_ms = self.tts_ttfb_ms

        floor_checks: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.floor_checks, Unset):
            floor_checks = []
            for floor_checks_item_data in self.floor_checks:
                floor_checks_item = floor_checks_item_data.to_dict()
                floor_checks.append(floor_checks_item)

        guardrail: dict[str, Any] | Unset = UNSET
        if not isinstance(self.guardrail, Unset):
            guardrail = self.guardrail.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "started_at": started_at,
                "turn_id": turn_id,
            }
        )
        if audio_out_ms is not UNSET:
            field_dict["audio_out_ms"] = audio_out_ms
        if cadence_ms is not UNSET:
            field_dict["cadence_ms"] = cadence_ms
        if decision_ms is not UNSET:
            field_dict["decision_ms"] = decision_ms
        if first_audible_frame_ms is not UNSET:
            field_dict["first_audible_frame_ms"] = first_audible_frame_ms
        if first_frame_queued_ms is not UNSET:
            field_dict["first_frame_queued_ms"] = first_frame_queued_ms
        if heard is not UNSET:
            field_dict["heard"] = heard
        if interrupted is not UNSET:
            field_dict["interrupted"] = interrupted
        if llm_ttft_ms is not UNSET:
            field_dict["llm_ttft_ms"] = llm_ttft_ms
        if model_calls is not UNSET:
            field_dict["model_calls"] = model_calls
        if model_to_first_text_ms is not UNSET:
            field_dict["model_to_first_text_ms"] = model_to_first_text_ms
        if roundtrip_ms is not UNSET:
            field_dict["roundtrip_ms"] = roundtrip_ms
        if said is not UNSET:
            field_dict["said"] = said
        if speech_end_to_audible_ms is not UNSET:
            field_dict["speech_end_to_audible_ms"] = speech_end_to_audible_ms
        if speech_end_to_audio_ms is not UNSET:
            field_dict["speech_end_to_audio_ms"] = speech_end_to_audio_ms
        if stt_latency_ms is not UNSET:
            field_dict["stt_latency_ms"] = stt_latency_ms
        if text_to_tts_ms is not UNSET:
            field_dict["text_to_tts_ms"] = text_to_tts_ms
        if tts_to_audio_ms is not UNSET:
            field_dict["tts_to_audio_ms"] = tts_to_audio_ms
        if tts_ttfb_ms is not UNSET:
            field_dict["tts_ttfb_ms"] = tts_ttfb_ms
        if floor_checks is not UNSET:
            field_dict["floor_checks"] = floor_checks
        if guardrail is not UNSET:
            field_dict["guardrail"] = guardrail

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.floor_check import FloorCheck
        from ..models.guardrail_check import GuardrailCheck
        from ..models.model_call_timing import ModelCallTiming

        d = dict(src_dict)
        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        turn_id = d.pop("turn_id")

        audio_out_ms = d.pop("audio_out_ms", UNSET)

        cadence_ms = d.pop("cadence_ms", UNSET)

        decision_ms = d.pop("decision_ms", UNSET)

        def _parse_first_audible_frame_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        first_audible_frame_ms = _parse_first_audible_frame_ms(
            d.pop("first_audible_frame_ms", UNSET)
        )

        def _parse_first_frame_queued_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        first_frame_queued_ms = _parse_first_frame_queued_ms(
            d.pop("first_frame_queued_ms", UNSET)
        )

        heard = d.pop("heard", UNSET)

        interrupted = d.pop("interrupted", UNSET)

        def _parse_llm_ttft_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        llm_ttft_ms = _parse_llm_ttft_ms(d.pop("llm_ttft_ms", UNSET))

        _model_calls = d.pop("model_calls", UNSET)
        model_calls: list[ModelCallTiming] | Unset = UNSET
        if _model_calls is not UNSET:
            model_calls = []
            for model_calls_item_data in _model_calls:
                model_calls_item = ModelCallTiming.from_dict(model_calls_item_data)

                model_calls.append(model_calls_item)

        model_to_first_text_ms = d.pop("model_to_first_text_ms", UNSET)

        roundtrip_ms = d.pop("roundtrip_ms", UNSET)

        said = d.pop("said", UNSET)

        def _parse_speech_end_to_audible_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        speech_end_to_audible_ms = _parse_speech_end_to_audible_ms(
            d.pop("speech_end_to_audible_ms", UNSET)
        )

        def _parse_speech_end_to_audio_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        speech_end_to_audio_ms = _parse_speech_end_to_audio_ms(
            d.pop("speech_end_to_audio_ms", UNSET)
        )

        def _parse_stt_latency_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        stt_latency_ms = _parse_stt_latency_ms(d.pop("stt_latency_ms", UNSET))

        text_to_tts_ms = d.pop("text_to_tts_ms", UNSET)

        tts_to_audio_ms = d.pop("tts_to_audio_ms", UNSET)

        def _parse_tts_ttfb_ms(data: object) -> float | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(float | None | Unset, data)

        tts_ttfb_ms = _parse_tts_ttfb_ms(d.pop("tts_ttfb_ms", UNSET))

        _floor_checks = d.pop("floor_checks", UNSET)
        floor_checks: list[FloorCheck] | Unset = UNSET
        if _floor_checks is not UNSET:
            floor_checks = []
            for floor_checks_item_data in _floor_checks:
                floor_checks_item = FloorCheck.from_dict(floor_checks_item_data)

                floor_checks.append(floor_checks_item)

        _guardrail = d.pop("guardrail", UNSET)
        guardrail: GuardrailCheck | Unset
        if isinstance(_guardrail, Unset):
            guardrail = UNSET
        else:
            guardrail = GuardrailCheck.from_dict(_guardrail)

        timeline_entry = cls(
            started_at=started_at,
            turn_id=turn_id,
            audio_out_ms=audio_out_ms,
            cadence_ms=cadence_ms,
            decision_ms=decision_ms,
            first_audible_frame_ms=first_audible_frame_ms,
            first_frame_queued_ms=first_frame_queued_ms,
            heard=heard,
            interrupted=interrupted,
            llm_ttft_ms=llm_ttft_ms,
            model_calls=model_calls,
            model_to_first_text_ms=model_to_first_text_ms,
            roundtrip_ms=roundtrip_ms,
            said=said,
            speech_end_to_audible_ms=speech_end_to_audible_ms,
            speech_end_to_audio_ms=speech_end_to_audio_ms,
            stt_latency_ms=stt_latency_ms,
            text_to_tts_ms=text_to_tts_ms,
            tts_to_audio_ms=tts_to_audio_ms,
            tts_ttfb_ms=tts_ttfb_ms,
            floor_checks=floor_checks,
            guardrail=guardrail,
        )

        timeline_entry.additional_properties = d
        return timeline_entry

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
