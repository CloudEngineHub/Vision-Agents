from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.llm_options import LlmOptions
    from ..models.search_options import SearchOptions
    from ..models.sts_options import StsOptions
    from ..models.stt_options import SttOptions
    from ..models.tts_options import TtsOptions


T = TypeVar("T", bound="RouterConfigRequest")


@_attrs_define
class RouterConfigRequest:
    """
    Attributes:
        name (str): The name of the router config. It must be unique among your router configs.
        llm (LlmOptions | Unset): Options for the responses of an LLM.
        search (SearchOptions | Unset): The options of a web search.
        sts (StsOptions | Unset): Options for a speech-to-speech model. If you set an option that only some models
            support, the router selects only a model that supports it.
        stt (SttOptions | Unset): Options for a speech-to-text model, for a live transcription or a recording. If you
            set an option that only some models support, the router selects only a model that supports it.
        tts (TtsOptions | Unset): Options for a text-to-speech voice. If you set an option that only some models
            support, the router selects only a model that supports it.
        sync_hash (str | Unset): The hash of the file that a sync wrote to this config. If you do not set it, the router
            clears the stored hash. A replace with the stored hash and the same content changes nothing.
        check_changes (bool | Unset): If true, a replace fails with a 409 unsynced_changes when the config has no
            sync_hash and its content is different from the body. Use it for a sync that must not write over a change from
            outside the sync, for example from the dashboard.
    """

    name: str
    llm: LlmOptions | Unset = UNSET
    search: SearchOptions | Unset = UNSET
    sts: StsOptions | Unset = UNSET
    stt: SttOptions | Unset = UNSET
    tts: TtsOptions | Unset = UNSET
    sync_hash: str | Unset = UNSET
    check_changes: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        llm: dict[str, Any] | Unset = UNSET
        if not isinstance(self.llm, Unset):
            llm = self.llm.to_dict()

        search: dict[str, Any] | Unset = UNSET
        if not isinstance(self.search, Unset):
            search = self.search.to_dict()

        sts: dict[str, Any] | Unset = UNSET
        if not isinstance(self.sts, Unset):
            sts = self.sts.to_dict()

        stt: dict[str, Any] | Unset = UNSET
        if not isinstance(self.stt, Unset):
            stt = self.stt.to_dict()

        tts: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tts, Unset):
            tts = self.tts.to_dict()

        sync_hash = self.sync_hash

        check_changes = self.check_changes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
            }
        )
        if llm is not UNSET:
            field_dict["llm"] = llm
        if search is not UNSET:
            field_dict["search"] = search
        if sts is not UNSET:
            field_dict["sts"] = sts
        if stt is not UNSET:
            field_dict["stt"] = stt
        if tts is not UNSET:
            field_dict["tts"] = tts
        if sync_hash is not UNSET:
            field_dict["sync_hash"] = sync_hash
        if check_changes is not UNSET:
            field_dict["check_changes"] = check_changes

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.llm_options import LlmOptions
        from ..models.search_options import SearchOptions
        from ..models.sts_options import StsOptions
        from ..models.stt_options import SttOptions
        from ..models.tts_options import TtsOptions

        d = dict(src_dict)
        name = d.pop("name")

        _llm = d.pop("llm", UNSET)
        llm: LlmOptions | Unset
        if isinstance(_llm, Unset):
            llm = UNSET
        else:
            llm = LlmOptions.from_dict(_llm)

        _search = d.pop("search", UNSET)
        search: SearchOptions | Unset
        if isinstance(_search, Unset):
            search = UNSET
        else:
            search = SearchOptions.from_dict(_search)

        _sts = d.pop("sts", UNSET)
        sts: StsOptions | Unset
        if isinstance(_sts, Unset):
            sts = UNSET
        else:
            sts = StsOptions.from_dict(_sts)

        _stt = d.pop("stt", UNSET)
        stt: SttOptions | Unset
        if isinstance(_stt, Unset):
            stt = UNSET
        else:
            stt = SttOptions.from_dict(_stt)

        _tts = d.pop("tts", UNSET)
        tts: TtsOptions | Unset
        if isinstance(_tts, Unset):
            tts = UNSET
        else:
            tts = TtsOptions.from_dict(_tts)

        sync_hash = d.pop("sync_hash", UNSET)

        check_changes = d.pop("check_changes", UNSET)

        router_config_request = cls(
            name=name,
            llm=llm,
            search=search,
            sts=sts,
            stt=stt,
            tts=tts,
            sync_hash=sync_hash,
            check_changes=check_changes,
        )

        router_config_request.additional_properties = d
        return router_config_request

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
