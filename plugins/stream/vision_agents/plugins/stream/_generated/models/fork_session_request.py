from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.fork_session_request_custom import ForkSessionRequestCustom
    from ..models.model_overwrites import ModelOverwrites


T = TypeVar("T", bound="ForkSessionRequest")


@_attrs_define
class ForkSessionRequest:
    """The settings of a fork. They replace the settings of the parent.

    Attributes:
        agent (str | Unset):
        config_id (str | Unset):
        custom (ForkSessionRequestCustom | Unset):
        description (str | Unset):
        incognito (bool | Unset): If true, the router records nothing about the fork. The parent does not change.
        messages (bool | Unset): If true, the fork gets the history of the parent. If you set response_id, messages must
            be true. Default: True.
        model_overwrites (ModelOverwrites | Unset): Model settings of one session. They replace the settings of the
            agent config.
        project_id (str | Unset): The project of the fork. If a server-side caller sets it, the router also uses it as
            the cost tag "project", unless the tags of the parent or the agent config set that tag. By default, the fork
            uses the project of the parent.
        response_id (str | Unset): The ID of the response where the history of the fork stops. If you set it, messages
            must be true.
        title (str | Unset):
        tool_timeout_ms (int | Unset): The maximum time that the model waits for the result of a tool that the caller or
            a worker runs, in milliseconds. The value 0 means 30000. By default, a fork of a running session uses the value
            of the parent. For a parent that ended, the default is 30000.
    """

    agent: str | Unset = UNSET
    config_id: str | Unset = UNSET
    custom: ForkSessionRequestCustom | Unset = UNSET
    description: str | Unset = UNSET
    incognito: bool | Unset = UNSET
    messages: bool | Unset = True
    model_overwrites: ModelOverwrites | Unset = UNSET
    project_id: str | Unset = UNSET
    response_id: str | Unset = UNSET
    title: str | Unset = UNSET
    tool_timeout_ms: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        agent = self.agent

        config_id = self.config_id

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        description = self.description

        incognito = self.incognito

        messages = self.messages

        model_overwrites: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model_overwrites, Unset):
            model_overwrites = self.model_overwrites.to_dict()

        project_id = self.project_id

        response_id = self.response_id

        title = self.title

        tool_timeout_ms = self.tool_timeout_ms

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if agent is not UNSET:
            field_dict["agent"] = agent
        if config_id is not UNSET:
            field_dict["config_id"] = config_id
        if custom is not UNSET:
            field_dict["custom"] = custom
        if description is not UNSET:
            field_dict["description"] = description
        if incognito is not UNSET:
            field_dict["incognito"] = incognito
        if messages is not UNSET:
            field_dict["messages"] = messages
        if model_overwrites is not UNSET:
            field_dict["model_overwrites"] = model_overwrites
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if response_id is not UNSET:
            field_dict["response_id"] = response_id
        if title is not UNSET:
            field_dict["title"] = title
        if tool_timeout_ms is not UNSET:
            field_dict["tool_timeout_ms"] = tool_timeout_ms

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.fork_session_request_custom import ForkSessionRequestCustom
        from ..models.model_overwrites import ModelOverwrites

        d = dict(src_dict)
        agent = d.pop("agent", UNSET)

        config_id = d.pop("config_id", UNSET)

        _custom = d.pop("custom", UNSET)
        custom: ForkSessionRequestCustom | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = ForkSessionRequestCustom.from_dict(_custom)

        description = d.pop("description", UNSET)

        incognito = d.pop("incognito", UNSET)

        messages = d.pop("messages", UNSET)

        _model_overwrites = d.pop("model_overwrites", UNSET)
        model_overwrites: ModelOverwrites | Unset
        if isinstance(_model_overwrites, Unset):
            model_overwrites = UNSET
        else:
            model_overwrites = ModelOverwrites.from_dict(_model_overwrites)

        project_id = d.pop("project_id", UNSET)

        response_id = d.pop("response_id", UNSET)

        title = d.pop("title", UNSET)

        tool_timeout_ms = d.pop("tool_timeout_ms", UNSET)

        fork_session_request = cls(
            agent=agent,
            config_id=config_id,
            custom=custom,
            description=description,
            incognito=incognito,
            messages=messages,
            model_overwrites=model_overwrites,
            project_id=project_id,
            response_id=response_id,
            title=title,
            tool_timeout_ms=tool_timeout_ms,
        )

        fork_session_request.additional_properties = d
        return fork_session_request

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
