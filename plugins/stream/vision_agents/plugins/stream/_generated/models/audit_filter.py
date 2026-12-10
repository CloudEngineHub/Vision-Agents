from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.audit_action import AuditAction
from ..models.audit_resource_type import AuditResourceType
from ..models.audit_source import AuditSource
from ..types import UNSET, Unset

T = TypeVar("T", bound="AuditFilter")


@_attrs_define
class AuditFilter:
    """The changes to list. An entry must match all fields that you set. The filter must not have other fields.

    Attributes:
        action (AuditAction | Unset): What happened to the resource. With created, updated or deleted, one request
            changed the resource. With synced, POST /v1/agents/sync wrote an agent directory. A later sync with
            check_changes compares the changes after this entry with the directory.
        agent_id (str | Unset): Only the changes of the agent config with this ID, of its skills and of its knowledge.
        resource_id (str | Unset): Only the changes of the resource with this ID.
        resource_type (AuditResourceType | Unset): The kind of resource that changed. With price_list or organization,
            the price list or an organization of the deployment changed. An app never gets entries of these kinds. With
            end_user, the router removed the ID of an end user from the usage records. The resource ID is the new ID. With
            limit, a spend limit of the organization changed. The resource ID is the ID of the limit, reset:<id> for a reset
            or grant:<id> for a grant. With provider_key, a key of the app for its own account at a vendor changed. The
            resource ID is <provider>/<region>. The changes show only the last four characters of the key.
        source (AuditSource | Unset): The client that made the change, from the X-Stream-Client header of a server-side
            request. With api, the request set api, or did not set a known client. With manage, the change came from the
            management API. A header cannot set manage.
    """

    action: AuditAction | Unset = UNSET
    agent_id: str | Unset = UNSET
    resource_id: str | Unset = UNSET
    resource_type: AuditResourceType | Unset = UNSET
    source: AuditSource | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        action: str | Unset = UNSET
        if not isinstance(self.action, Unset):
            action = self.action.value

        agent_id = self.agent_id

        resource_id = self.resource_id

        resource_type: str | Unset = UNSET
        if not isinstance(self.resource_type, Unset):
            resource_type = self.resource_type.value

        source: str | Unset = UNSET
        if not isinstance(self.source, Unset):
            source = self.source.value

        field_dict: dict[str, Any] = {}

        field_dict.update({})
        if action is not UNSET:
            field_dict["action"] = action
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if resource_id is not UNSET:
            field_dict["resource_id"] = resource_id
        if resource_type is not UNSET:
            field_dict["resource_type"] = resource_type
        if source is not UNSET:
            field_dict["source"] = source

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        _action = d.pop("action", UNSET)
        action: AuditAction | Unset
        if isinstance(_action, Unset):
            action = UNSET
        else:
            action = AuditAction._decode(_action)

        agent_id = d.pop("agent_id", UNSET)

        resource_id = d.pop("resource_id", UNSET)

        _resource_type = d.pop("resource_type", UNSET)
        resource_type: AuditResourceType | Unset
        if isinstance(_resource_type, Unset):
            resource_type = UNSET
        else:
            resource_type = AuditResourceType._decode(_resource_type)

        _source = d.pop("source", UNSET)
        source: AuditSource | Unset
        if isinstance(_source, Unset):
            source = UNSET
        else:
            source = AuditSource._decode(_source)

        audit_filter = cls(
            action=action,
            agent_id=agent_id,
            resource_id=resource_id,
            resource_type=resource_type,
            source=source,
        )

        return audit_filter
