from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.knowledge_document_state import KnowledgeDocumentState
from ..types import UNSET, Unset

T = TypeVar("T", bound="IndexedKnowledgeDocument")


@_attrs_define
class IndexedKnowledgeDocument:
    """
    Attributes:
        bytes_ (int): The size of the uploaded file or of the added text, in bytes. It is 0 for old documents.
        content_type (str): The content type of the uploaded file, or text/markdown for added text. It is empty for old
            documents. Example: application/pdf.
        created_at (datetime.datetime):
        id (str):
        namespace (str):
        pages (int): The number of pages in the uploaded file. It is 0 for text and for a file with no pages, for
            example a spreadsheet.
        passages (int): The number of passages from the last split. While the router reads a new upload of the file, the
            agent can still find the old passages. For a pending or failed document, it can include the passages of the
            previous version. A delete removes all of them. If newer text or a newer file replaced the document during a
            read, it can be too high until the next write.
        source (str): The source of the document. The router uses it to identify the passages of the document. Example:
            pricing.md.
        state (KnowledgeDocumentState): The state of a knowledge document. With pending, the router waits to read the
            uploaded file, reads it, or writes the passages of added text. If added text does not leave pending, the write
            stopped: add the text again. With indexed, the agent can find the passages of the document. With failed, error
            has the reason. The agent can still find the stored passages. To fix a failed document, add or upload it again,
            or delete it.
        updated_at (datetime.datetime): The time of the last write.
        error (str | Unset): The reason why the document failed. It is for the person who added the document. The router
            could not read the file, write all passages or finish a delete, or an older version of the document wrote over
            some passages. The router sets it during the retries and after the last attempt.
        text (str | Unset): The text of the document in Markdown, from the last request that added it or the last read
            of its file. Each page of a file starts with a <!-- page N --> comment. Only getKnowledgeDocument returns it. It
            is absent for old documents.
        error_code (str | Unset): The code of the error, so that a caller can select an action. It is a code of the
            error envelope, for example document_unreadable, document_too_large, insufficient_credits or unavailable. With
            unavailable, the router could not read the document and reads it again. It is absent when error is absent. An
            older document can have error and no error_code.
    """

    bytes_: int
    content_type: str
    created_at: datetime.datetime
    id: str
    namespace: str
    pages: int
    passages: int
    source: str
    state: KnowledgeDocumentState
    updated_at: datetime.datetime
    error: str | Unset = UNSET
    text: str | Unset = UNSET
    error_code: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        bytes_ = self.bytes_

        content_type = self.content_type

        created_at = self.created_at.isoformat()

        id = self.id

        namespace = self.namespace

        pages = self.pages

        passages = self.passages

        source = self.source

        state = self.state.value

        updated_at = self.updated_at.isoformat()

        error = self.error

        text = self.text

        error_code = self.error_code

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "bytes": bytes_,
                "content_type": content_type,
                "created_at": created_at,
                "id": id,
                "namespace": namespace,
                "pages": pages,
                "passages": passages,
                "source": source,
                "state": state,
                "updated_at": updated_at,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if text is not UNSET:
            field_dict["text"] = text
        if error_code is not UNSET:
            field_dict["error_code"] = error_code

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        bytes_ = d.pop("bytes")

        content_type = d.pop("content_type")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        namespace = d.pop("namespace")

        pages = d.pop("pages")

        passages = d.pop("passages")

        source = d.pop("source")

        state = KnowledgeDocumentState._decode(d.pop("state"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        error = d.pop("error", UNSET)

        text = d.pop("text", UNSET)

        error_code = d.pop("error_code", UNSET)

        indexed_knowledge_document = cls(
            bytes_=bytes_,
            content_type=content_type,
            created_at=created_at,
            id=id,
            namespace=namespace,
            pages=pages,
            passages=passages,
            source=source,
            state=state,
            updated_at=updated_at,
            error=error,
            text=text,
            error_code=error_code,
        )

        indexed_knowledge_document.additional_properties = d
        return indexed_knowledge_document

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
