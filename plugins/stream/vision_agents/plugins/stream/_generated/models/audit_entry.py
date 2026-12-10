from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.audit_action import AuditAction
from ..models.audit_resource_type import AuditResourceType
from ..models.audit_source import AuditSource
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.audit_change import AuditChange


T = TypeVar("T", bound="AuditEntry")


@_attrs_define
class AuditEntry:
    """A change to the configuration of the app: what changed, who changed it, from which client, and the values before and
    after the change.

        Attributes:
            action (AuditAction): What happened to the resource. With created, updated or deleted, one request changed the
                resource. With synced, POST /v1/agents/sync wrote an agent directory. A later sync with check_changes compares
                the changes after this entry with the directory.
            changes (list[AuditChange]): The fields that changed. A synced entry can have no changes.
            created_at (datetime.datetime):
            id (str):
            resource_id (str): The ID of the resource. The resource can be deleted after the change.
            resource_type (AuditResourceType): The kind of resource that changed. With price_list or organization, the price
                list or an organization of the deployment changed. An app never gets entries of these kinds. With end_user, the
                router removed the ID of an end user from the usage records. The resource ID is the new ID. With limit, a spend
                limit of the organization changed. The resource ID is the ID of the limit, reset:<id> for a reset or grant:<id>
                for a grant. With provider_key, a key of the app for its own account at a vendor changed. The resource ID is
                <provider>/<region>. The changes show only the last four characters of the key.
            source (AuditSource): The client that made the change, from the X-Stream-Client header of a server-side request.
                With api, the request set api, or did not set a known client. With manage, the change came from the management
                API. A header cannot set manage.
            actor_id (str | Unset): The ID of the person who made the change, from the X-Stream-Actor-Id header of a server-
                side request. For a change through the management API, it is the actor_id claim of the management JWT. It is
                absent if the request did not set it.
            actor_name (str | Unset): The name of the person who made the change, from the X-Stream-Actor-Name header of a
                server-side request. For a change through the management API, it is the actor_name claim of the management JWT.
            agent_id (str | Unset): The ID of the agent config that the change applies to, or that the resource belongs to.
                It is absent for a resource that belongs to no agent, for example a router config.
            request_id (str | Unset): The X-Request-Id of the request that made the change.
            resource_name (str | Unset): The name of the resource at the time of the change, for a resource that has a name.
    """

    action: AuditAction
    changes: list[AuditChange]
    created_at: datetime.datetime
    id: str
    resource_id: str
    resource_type: AuditResourceType
    source: AuditSource
    actor_id: str | Unset = UNSET
    actor_name: str | Unset = UNSET
    agent_id: str | Unset = UNSET
    request_id: str | Unset = UNSET
    resource_name: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        action = self.action.value

        changes = []
        for changes_item_data in self.changes:
            changes_item = changes_item_data.to_dict()
            changes.append(changes_item)

        created_at = self.created_at.isoformat()

        id = self.id

        resource_id = self.resource_id

        resource_type = self.resource_type.value

        source = self.source.value

        actor_id = self.actor_id

        actor_name = self.actor_name

        agent_id = self.agent_id

        request_id = self.request_id

        resource_name = self.resource_name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "action": action,
                "changes": changes,
                "created_at": created_at,
                "id": id,
                "resource_id": resource_id,
                "resource_type": resource_type,
                "source": source,
            }
        )
        if actor_id is not UNSET:
            field_dict["actor_id"] = actor_id
        if actor_name is not UNSET:
            field_dict["actor_name"] = actor_name
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if request_id is not UNSET:
            field_dict["request_id"] = request_id
        if resource_name is not UNSET:
            field_dict["resource_name"] = resource_name

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.audit_change import AuditChange

        d = dict(src_dict)
        action = AuditAction._decode(d.pop("action"))

        changes = []
        _changes = d.pop("changes")
        for changes_item_data in _changes:
            changes_item = AuditChange.from_dict(changes_item_data)

            changes.append(changes_item)

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        resource_id = d.pop("resource_id")

        resource_type = AuditResourceType._decode(d.pop("resource_type"))

        source = AuditSource._decode(d.pop("source"))

        actor_id = d.pop("actor_id", UNSET)

        actor_name = d.pop("actor_name", UNSET)

        agent_id = d.pop("agent_id", UNSET)

        request_id = d.pop("request_id", UNSET)

        resource_name = d.pop("resource_name", UNSET)

        audit_entry = cls(
            action=action,
            changes=changes,
            created_at=created_at,
            id=id,
            resource_id=resource_id,
            resource_type=resource_type,
            source=source,
            actor_id=actor_id,
            actor_name=actor_name,
            agent_id=agent_id,
            request_id=request_id,
            resource_name=resource_name,
        )

        audit_entry.additional_properties = d
        return audit_entry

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
