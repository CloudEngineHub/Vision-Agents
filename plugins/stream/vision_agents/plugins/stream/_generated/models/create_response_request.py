from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.audio_source import AudioSource
    from ..models.create_response_request_ui_action import CreateResponseRequestUiAction
    from ..models.file_source import FileSource
    from ..models.image_source import ImageSource
    from ..models.video_source import VideoSource


T = TypeVar("T", bound="CreateResponseRequest")


@_attrs_define
class CreateResponseRequest:
    """
    Attributes:
        text (str): The text of the question. The agent answers it as if the person said it. It can be empty if you set
            audio, images, files or replaces.
        audio (AudioSource | Unset):
        images (list[ImageSource] | Unset):
        max_output_tokens (int | Unset): The maximum number of output tokens for this answer, reasoning included, and
            for the replies after its tool calls. By default, the session value applies. If a client device does not have
            the turn.settings permission, the response is a 403.
        reasoning_effort (str | Unset): The reasoning effort for this answer and for the replies after its tool calls.
            It must be an effort that the LLM of the session accepts, for example "none", "minimal", "low", "medium", "high"
            or "max". By default, the session value applies. If a client device does not have the turn.settings permission,
            the response is a 403.
        request_id (str | Unset): A unique ID for each question. The SDKs make it. A retry with the same ID and content
            starts no new turn. You must set it in a conversation of an end user in Stream Chat. A session that is not
            stored in Stream Chat ignores it.
        ui_action (CreateResponseRequestUiAction | Unset): The action of the person in the generated UI of an earlier
            reply, for example a tap or a form submit. It is an object with the reply (message_id), the format of the UI
            (format), the action (name) and its data (payload). It must be 8 KB or smaller as JSON. The message of the
            person has it in custom.ai_ui_action. The model gets it after the text.
        videos (list[VideoSource] | Unset): Video clips for the agent. The router takes frames at equal intervals from
            each clip and gives them to the vision skill with their timestamps. If a client device does not have the
            session.video permission, the response is a 403.
        files (list[FileSource] | Unset): A file for the agent to read: a PDF or a Word document. The router reads the
            text of the file before the turn starts. The agent can use the file in this turn and in later turns of the
            conversation. You cannot set both files and audio.
        replaces (str | Unset): The ID of an earlier response to regenerate or edit, in a conversation in Stream Chat.
            With an empty text, the agent answers the question of that response again. With text, the text replaces the
            question. If you set replaces, you must set request_id. You cannot set replaces with images, audio, videos,
            files or ui_action.
    """

    text: str
    audio: AudioSource | Unset = UNSET
    images: list[ImageSource] | Unset = UNSET
    max_output_tokens: int | Unset = UNSET
    reasoning_effort: str | Unset = UNSET
    request_id: str | Unset = UNSET
    ui_action: CreateResponseRequestUiAction | Unset = UNSET
    videos: list[VideoSource] | Unset = UNSET
    files: list[FileSource] | Unset = UNSET
    replaces: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        text = self.text

        audio: dict[str, Any] | Unset = UNSET
        if not isinstance(self.audio, Unset):
            audio = self.audio.to_dict()

        images: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.images, Unset):
            images = []
            for images_item_data in self.images:
                images_item = images_item_data.to_dict()
                images.append(images_item)

        max_output_tokens = self.max_output_tokens

        reasoning_effort = self.reasoning_effort

        request_id = self.request_id

        ui_action: dict[str, Any] | Unset = UNSET
        if not isinstance(self.ui_action, Unset):
            ui_action = self.ui_action.to_dict()

        videos: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.videos, Unset):
            videos = []
            for videos_item_data in self.videos:
                videos_item = videos_item_data.to_dict()
                videos.append(videos_item)

        files: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.files, Unset):
            files = []
            for files_item_data in self.files:
                files_item = files_item_data.to_dict()
                files.append(files_item)

        replaces = self.replaces

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "text": text,
            }
        )
        if audio is not UNSET:
            field_dict["audio"] = audio
        if images is not UNSET:
            field_dict["images"] = images
        if max_output_tokens is not UNSET:
            field_dict["max_output_tokens"] = max_output_tokens
        if reasoning_effort is not UNSET:
            field_dict["reasoning_effort"] = reasoning_effort
        if request_id is not UNSET:
            field_dict["request_id"] = request_id
        if ui_action is not UNSET:
            field_dict["ui_action"] = ui_action
        if videos is not UNSET:
            field_dict["videos"] = videos
        if files is not UNSET:
            field_dict["files"] = files
        if replaces is not UNSET:
            field_dict["replaces"] = replaces

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.audio_source import AudioSource
        from ..models.create_response_request_ui_action import (
            CreateResponseRequestUiAction,
        )
        from ..models.file_source import FileSource
        from ..models.image_source import ImageSource
        from ..models.video_source import VideoSource

        d = dict(src_dict)
        text = d.pop("text")

        _audio = d.pop("audio", UNSET)
        audio: AudioSource | Unset
        if isinstance(_audio, Unset):
            audio = UNSET
        else:
            audio = AudioSource.from_dict(_audio)

        _images = d.pop("images", UNSET)
        images: list[ImageSource] | Unset = UNSET
        if _images is not UNSET:
            images = []
            for images_item_data in _images:
                images_item = ImageSource.from_dict(images_item_data)

                images.append(images_item)

        max_output_tokens = d.pop("max_output_tokens", UNSET)

        reasoning_effort = d.pop("reasoning_effort", UNSET)

        request_id = d.pop("request_id", UNSET)

        _ui_action = d.pop("ui_action", UNSET)
        ui_action: CreateResponseRequestUiAction | Unset
        if isinstance(_ui_action, Unset):
            ui_action = UNSET
        else:
            ui_action = CreateResponseRequestUiAction.from_dict(_ui_action)

        _videos = d.pop("videos", UNSET)
        videos: list[VideoSource] | Unset = UNSET
        if _videos is not UNSET:
            videos = []
            for videos_item_data in _videos:
                videos_item = VideoSource.from_dict(videos_item_data)

                videos.append(videos_item)

        _files = d.pop("files", UNSET)
        files: list[FileSource] | Unset = UNSET
        if _files is not UNSET:
            files = []
            for files_item_data in _files:
                files_item = FileSource.from_dict(files_item_data)

                files.append(files_item)

        replaces = d.pop("replaces", UNSET)

        create_response_request = cls(
            text=text,
            audio=audio,
            images=images,
            max_output_tokens=max_output_tokens,
            reasoning_effort=reasoning_effort,
            request_id=request_id,
            ui_action=ui_action,
            videos=videos,
            files=files,
            replaces=replaces,
        )

        create_response_request.additional_properties = d
        return create_response_request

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
