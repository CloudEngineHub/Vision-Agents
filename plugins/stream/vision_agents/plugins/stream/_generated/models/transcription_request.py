from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.recording_source import RecordingSource
    from ..models.stt_options import SttOptions
    from ..models.transcription_request_tags import TranscriptionRequestTags


T = TypeVar("T", bound="TranscriptionRequest")


@_attrs_define
class TranscriptionRequest:
    """
    Attributes:
        source (RecordingSource): The audio to transcribe. You must set url or audio.
        callback (str | Unset): The URL for the result. When the job ends, the router sends the Transcription object to
            it in a POST request. It must be a public https URL with no user information.
        config_id (str | Unset): The ID of a stored router config to take the options from. An option that you set in
            options replaces the option of the router config.
        inline (bool | Unset): If true, the router transcribes the audio during the request and returns the result in
            the response. The router stores no job and no audio. You cannot get the job later by its ID. Set the audio in
            source.audio. Default: False.
        options (SttOptions | Unset): Options for a speech-to-text model, for a live transcription or a recording. If
            you set an option that only some models support, the router selects only a model that supports it.
        tags (TranscriptionRequestTags | Unset): Cost labels of the job.
    """

    source: RecordingSource
    callback: str | Unset = UNSET
    config_id: str | Unset = UNSET
    inline: bool | Unset = False
    options: SttOptions | Unset = UNSET
    tags: TranscriptionRequestTags | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        source = self.source.to_dict()

        callback = self.callback

        config_id = self.config_id

        inline = self.inline

        options: dict[str, Any] | Unset = UNSET
        if not isinstance(self.options, Unset):
            options = self.options.to_dict()

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "source": source,
            }
        )
        if callback is not UNSET:
            field_dict["callback"] = callback
        if config_id is not UNSET:
            field_dict["config_id"] = config_id
        if inline is not UNSET:
            field_dict["inline"] = inline
        if options is not UNSET:
            field_dict["options"] = options
        if tags is not UNSET:
            field_dict["tags"] = tags

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.recording_source import RecordingSource
        from ..models.stt_options import SttOptions
        from ..models.transcription_request_tags import TranscriptionRequestTags

        d = dict(src_dict)
        source = RecordingSource.from_dict(d.pop("source"))

        callback = d.pop("callback", UNSET)

        config_id = d.pop("config_id", UNSET)

        inline = d.pop("inline", UNSET)

        _options = d.pop("options", UNSET)
        options: SttOptions | Unset
        if isinstance(_options, Unset):
            options = UNSET
        else:
            options = SttOptions.from_dict(_options)

        _tags = d.pop("tags", UNSET)
        tags: TranscriptionRequestTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = TranscriptionRequestTags.from_dict(_tags)

        transcription_request = cls(
            source=source,
            callback=callback,
            config_id=config_id,
            inline=inline,
            options=options,
            tags=tags,
        )

        transcription_request.additional_properties = d
        return transcription_request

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
