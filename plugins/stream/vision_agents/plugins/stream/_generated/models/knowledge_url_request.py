from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="KnowledgeUrlRequest")


@_attrs_define
class KnowledgeUrlRequest:
    """
    Attributes:
        namespace (str): The namespace of the knowledge base. To use the knowledge base, set this value in
            knowledge_namespace of an agent config. Example: docs.
        url (str): The URL of the page. It must start with http:// or https://. Example: https://example.com/pricing.
        description (str | Unset): A description of the page, for people who read the list of pages. The router stores
            it as you set it. Example: What each plan includes and where the limits are..
        refresh_hours (int | Unset): The interval of automatic reads of the page, in hours. With 0, the router reads the
            page only when you add the page or call indexKnowledgeUrl. The page has no automatic reads by default. Example:
            24.
        title (str | Unset): The title of the page, for people who read the list of pages. By default, the router uses
            the title of the page from the last read. Example: Pricing.
    """

    namespace: str
    url: str
    description: str | Unset = UNSET
    refresh_hours: int | Unset = UNSET
    title: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        namespace = self.namespace

        url = self.url

        description = self.description

        refresh_hours = self.refresh_hours

        title = self.title

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "namespace": namespace,
                "url": url,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if refresh_hours is not UNSET:
            field_dict["refresh_hours"] = refresh_hours
        if title is not UNSET:
            field_dict["title"] = title

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        namespace = d.pop("namespace")

        url = d.pop("url")

        description = d.pop("description", UNSET)

        refresh_hours = d.pop("refresh_hours", UNSET)

        title = d.pop("title", UNSET)

        knowledge_url_request = cls(
            namespace=namespace,
            url=url,
            description=description,
            refresh_hours=refresh_hours,
            title=title,
        )

        knowledge_url_request.additional_properties = d
        return knowledge_url_request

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
