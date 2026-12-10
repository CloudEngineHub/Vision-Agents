from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_config import AgentConfig
    from ..models.sync_change import SyncChange


T = TypeVar("T", bound="SyncAgentResult")


@_attrs_define
class SyncAgentResult:
    """
    Attributes:
        config (AgentConfig):
        unchanged (bool): If true, the sync wrote nothing.
        warnings (list[str] | None | Unset): Problems with the stored settings. Each sync lists each session connector
            binding that no user can use and each declared knowledge file that the router could not read. A sync that writes
            also lists other problems, for example a channel line that the app did not connect.
        changes (list[SyncChange] | Unset): The parts of the agent that the sync added, changed or removed, sorted by
            kind and then by name. The first sync adds each part of the directory. It is empty if unchanged is true.
        knowledge_files_to_upload (list[str] | Unset): The sources of the knowledge_files that the knowledge base does
            not have with the same content. Upload each file with POST /v1/agents/knowledge/files, with the same source. It
            is present only if the sync sets knowledge_files. Until you upload the files, a sync with the same hash does not
            get unchanged true.
    """

    config: AgentConfig
    unchanged: bool
    warnings: list[str] | None | Unset = UNSET
    changes: list[SyncChange] | Unset = UNSET
    knowledge_files_to_upload: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        config = self.config.to_dict()

        unchanged = self.unchanged

        warnings: list[str] | None | Unset
        if isinstance(self.warnings, Unset):
            warnings = UNSET
        elif isinstance(self.warnings, list):
            warnings = self.warnings

        else:
            warnings = self.warnings

        changes: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.changes, Unset):
            changes = []
            for changes_item_data in self.changes:
                changes_item = changes_item_data.to_dict()
                changes.append(changes_item)

        knowledge_files_to_upload: list[str] | Unset = UNSET
        if not isinstance(self.knowledge_files_to_upload, Unset):
            knowledge_files_to_upload = self.knowledge_files_to_upload

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "config": config,
                "unchanged": unchanged,
            }
        )
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if changes is not UNSET:
            field_dict["changes"] = changes
        if knowledge_files_to_upload is not UNSET:
            field_dict["knowledge_files_to_upload"] = knowledge_files_to_upload

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.agent_config import AgentConfig
        from ..models.sync_change import SyncChange

        d = dict(src_dict)
        config = AgentConfig.from_dict(d.pop("config"))

        unchanged = d.pop("unchanged")

        def _parse_warnings(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                warnings_type_0 = cast(list[str], data)

                return warnings_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        warnings = _parse_warnings(d.pop("warnings", UNSET))

        _changes = d.pop("changes", UNSET)
        changes: list[SyncChange] | Unset = UNSET
        if _changes is not UNSET:
            changes = []
            for changes_item_data in _changes:
                changes_item = SyncChange.from_dict(changes_item_data)

                changes.append(changes_item)

        knowledge_files_to_upload = cast(
            list[str], d.pop("knowledge_files_to_upload", UNSET)
        )

        sync_agent_result = cls(
            config=config,
            unchanged=unchanged,
            warnings=warnings,
            changes=changes,
            knowledge_files_to_upload=knowledge_files_to_upload,
        )

        sync_agent_result.additional_properties = d
        return sync_agent_result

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
