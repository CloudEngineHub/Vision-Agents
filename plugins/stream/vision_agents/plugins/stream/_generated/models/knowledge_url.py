from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.knowledge_url_state import KnowledgeUrlState
from ..types import UNSET, Unset

T = TypeVar("T", bound="KnowledgeUrl")


@_attrs_define
class KnowledgeUrl:
    """
    Attributes:
        created_at (datetime.datetime):
        id (str):
        namespace (str):
        passages (int): The number of passages from the last read.
        state (KnowledgeUrlState): The state of a knowledge URL. With pending, the router waits for a read of the page
            or tries the read again. With indexed, the agent can find the passages of the page. With failed, all attempts of
            the last read failed.
        updated_at (datetime.datetime):
        url (str):
        description (str | Unset): The description of the page from the request.
        error (str | Unset): Why the last read failed. It is absent after a successful read.
        last_indexed_at (datetime.datetime | None | Unset): The time of the last successful read. It is absent if no
            read was successful.
        refresh_hours (int | Unset): The interval of automatic reads of the page, in hours. After a read that fails with
            unavailable, the router tries again. After the last try, it reads the page at the next automatic read. It is
            absent if the page has no automatic reads.
        title (str | Unset): The title of the page: the title from the request, or else the title of the page from the
            last read.
        error_code (str | Unset): The code of the error, so that a caller can select an action. It is a code of the
            error envelope, for example document_unreadable or insufficient_credits. With invalid_request, the router cannot
            reach the URL of the page. With unavailable, the router could not read the page. It is absent when error is
            absent. An older page can have error and no error_code.
    """

    created_at: datetime.datetime
    id: str
    namespace: str
    passages: int
    state: KnowledgeUrlState
    updated_at: datetime.datetime
    url: str
    description: str | Unset = UNSET
    error: str | Unset = UNSET
    last_indexed_at: datetime.datetime | None | Unset = UNSET
    refresh_hours: int | Unset = UNSET
    title: str | Unset = UNSET
    error_code: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        id = self.id

        namespace = self.namespace

        passages = self.passages

        state = self.state.value

        updated_at = self.updated_at.isoformat()

        url = self.url

        description = self.description

        error = self.error

        last_indexed_at: None | str | Unset
        if isinstance(self.last_indexed_at, Unset):
            last_indexed_at = UNSET
        elif isinstance(self.last_indexed_at, datetime.datetime):
            last_indexed_at = self.last_indexed_at.isoformat()
        else:
            last_indexed_at = self.last_indexed_at

        refresh_hours = self.refresh_hours

        title = self.title

        error_code = self.error_code

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "id": id,
                "namespace": namespace,
                "passages": passages,
                "state": state,
                "updated_at": updated_at,
                "url": url,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if error is not UNSET:
            field_dict["error"] = error
        if last_indexed_at is not UNSET:
            field_dict["last_indexed_at"] = last_indexed_at
        if refresh_hours is not UNSET:
            field_dict["refresh_hours"] = refresh_hours
        if title is not UNSET:
            field_dict["title"] = title
        if error_code is not UNSET:
            field_dict["error_code"] = error_code

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        namespace = d.pop("namespace")

        passages = d.pop("passages")

        state = KnowledgeUrlState._decode(d.pop("state"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        url = d.pop("url")

        description = d.pop("description", UNSET)

        error = d.pop("error", UNSET)

        def _parse_last_indexed_at(data: object) -> datetime.datetime | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                last_indexed_at_type_0 = datetime.datetime.fromisoformat(data)

                return last_indexed_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None | Unset, data)

        last_indexed_at = _parse_last_indexed_at(d.pop("last_indexed_at", UNSET))

        refresh_hours = d.pop("refresh_hours", UNSET)

        title = d.pop("title", UNSET)

        error_code = d.pop("error_code", UNSET)

        knowledge_url = cls(
            created_at=created_at,
            id=id,
            namespace=namespace,
            passages=passages,
            state=state,
            updated_at=updated_at,
            url=url,
            description=description,
            error=error,
            last_indexed_at=last_indexed_at,
            refresh_hours=refresh_hours,
            title=title,
            error_code=error_code,
        )

        knowledge_url.additional_properties = d
        return knowledge_url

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
