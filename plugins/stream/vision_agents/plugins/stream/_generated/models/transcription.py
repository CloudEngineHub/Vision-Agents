from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.recording_status import RecordingStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.transcript_entity import TranscriptEntity
    from ..models.transcript_word import TranscriptWord


T = TypeVar("T", bound="Transcription")


@_attrs_define
class Transcription:
    """
    Attributes:
        created_at (datetime.datetime):
        id (str):
        status (RecordingStatus): The status of a job. With queued, the job waits or runs. With completed, the job has
            its result. With failed, error has the reason.
        updated_at (datetime.datetime):
        audio_duration_ms (int | Unset): The duration of the recording, in milliseconds. The router bills by this
            duration.
        completed_at (datetime.datetime | Unset):
        entities (list[TranscriptEntity] | Unset):
        error (str | Unset): Why the job failed.
        language (str | Unset): The language of the speech, from the request or detected by the provider.
        model (str | Unset):
        provider (str | Unset):
        speakers (list[str] | Unset): The speakers that diarization found, in the order of their first speech.
        subtitles (str | Unset): The transcript as an SRT or VTT file, if options.output is srt or vtt.
        summary (str | Unset):
        text (str | Unset): The full transcript as plain text.
        words (list[TranscriptWord] | Unset): The words with their times, if options.words is true or options.output is
            srt or vtt.
        error_code (str | Unset): The code of the error. A caller can use it to select an action. It is a code of the
            error envelope, for example invalid_request, model_failed or insufficient_credits. invalid_request means that
            the request has an error. The caller can correct the request. The field is absent when error is absent. An older
            job can have error and no error_code.
    """

    created_at: datetime.datetime
    id: str
    status: RecordingStatus
    updated_at: datetime.datetime
    audio_duration_ms: int | Unset = UNSET
    completed_at: datetime.datetime | Unset = UNSET
    entities: list[TranscriptEntity] | Unset = UNSET
    error: str | Unset = UNSET
    language: str | Unset = UNSET
    model: str | Unset = UNSET
    provider: str | Unset = UNSET
    speakers: list[str] | Unset = UNSET
    subtitles: str | Unset = UNSET
    summary: str | Unset = UNSET
    text: str | Unset = UNSET
    words: list[TranscriptWord] | Unset = UNSET
    error_code: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        id = self.id

        status = self.status.value

        updated_at = self.updated_at.isoformat()

        audio_duration_ms = self.audio_duration_ms

        completed_at: str | Unset = UNSET
        if not isinstance(self.completed_at, Unset):
            completed_at = self.completed_at.isoformat()

        entities: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.entities, Unset):
            entities = []
            for entities_item_data in self.entities:
                entities_item = entities_item_data.to_dict()
                entities.append(entities_item)

        error = self.error

        language = self.language

        model = self.model

        provider = self.provider

        speakers: list[str] | Unset = UNSET
        if not isinstance(self.speakers, Unset):
            speakers = self.speakers

        subtitles = self.subtitles

        summary = self.summary

        text = self.text

        words: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.words, Unset):
            words = []
            for words_item_data in self.words:
                words_item = words_item_data.to_dict()
                words.append(words_item)

        error_code = self.error_code

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "id": id,
                "status": status,
                "updated_at": updated_at,
            }
        )
        if audio_duration_ms is not UNSET:
            field_dict["audio_duration_ms"] = audio_duration_ms
        if completed_at is not UNSET:
            field_dict["completed_at"] = completed_at
        if entities is not UNSET:
            field_dict["entities"] = entities
        if error is not UNSET:
            field_dict["error"] = error
        if language is not UNSET:
            field_dict["language"] = language
        if model is not UNSET:
            field_dict["model"] = model
        if provider is not UNSET:
            field_dict["provider"] = provider
        if speakers is not UNSET:
            field_dict["speakers"] = speakers
        if subtitles is not UNSET:
            field_dict["subtitles"] = subtitles
        if summary is not UNSET:
            field_dict["summary"] = summary
        if text is not UNSET:
            field_dict["text"] = text
        if words is not UNSET:
            field_dict["words"] = words
        if error_code is not UNSET:
            field_dict["error_code"] = error_code

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.transcript_entity import TranscriptEntity
        from ..models.transcript_word import TranscriptWord

        d = dict(src_dict)
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        status = RecordingStatus._decode(d.pop("status"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        audio_duration_ms = d.pop("audio_duration_ms", UNSET)

        _completed_at = d.pop("completed_at", UNSET)
        completed_at: datetime.datetime | Unset
        if isinstance(_completed_at, Unset):
            completed_at = UNSET
        else:
            completed_at = datetime.datetime.fromisoformat(_completed_at)

        _entities = d.pop("entities", UNSET)
        entities: list[TranscriptEntity] | Unset = UNSET
        if _entities is not UNSET:
            entities = []
            for entities_item_data in _entities:
                entities_item = TranscriptEntity.from_dict(entities_item_data)

                entities.append(entities_item)

        error = d.pop("error", UNSET)

        language = d.pop("language", UNSET)

        model = d.pop("model", UNSET)

        provider = d.pop("provider", UNSET)

        speakers = cast(list[str], d.pop("speakers", UNSET))

        subtitles = d.pop("subtitles", UNSET)

        summary = d.pop("summary", UNSET)

        text = d.pop("text", UNSET)

        _words = d.pop("words", UNSET)
        words: list[TranscriptWord] | Unset = UNSET
        if _words is not UNSET:
            words = []
            for words_item_data in _words:
                words_item = TranscriptWord.from_dict(words_item_data)

                words.append(words_item)

        error_code = d.pop("error_code", UNSET)

        transcription = cls(
            created_at=created_at,
            id=id,
            status=status,
            updated_at=updated_at,
            audio_duration_ms=audio_duration_ms,
            completed_at=completed_at,
            entities=entities,
            error=error,
            language=language,
            model=model,
            provider=provider,
            speakers=speakers,
            subtitles=subtitles,
            summary=summary,
            text=text,
            words=words,
            error_code=error_code,
        )

        transcription.additional_properties = d
        return transcription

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
