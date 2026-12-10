from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.data_import_tables import DataImportTables


T = TypeVar("T", bound="DataImport")


@_attrs_define
class DataImport:
    """
    Attributes:
        rows (int): The number of rows and changes that the import wrote.
        cursor (int | Unset): The cursor from the last line of the export. Use it as after in listDataChanges on the
            source deployment. It is null if the file has no cursor line, for example a batch of changes.
        tables (DataImportTables | Unset): The number of rows and changes that the import wrote to each table.
        skipped (list[str] | Unset): The rows that the import did not write, as table and primary key, for example
            connector_definitions:{"id":"custom_crm","revision":1}. Each skipped row is a custom connector definition with
            the scheme oauth2_client_credentials. No connection can use such a definition. The list has 100 items or fewer.
        skipped_more (int | Unset): The number of rows that the import did not write and that are not in skipped.
    """

    rows: int
    cursor: int | Unset = UNSET
    tables: DataImportTables | Unset = UNSET
    skipped: list[str] | Unset = UNSET
    skipped_more: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        rows = self.rows

        cursor = self.cursor

        tables: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tables, Unset):
            tables = self.tables.to_dict()

        skipped: list[str] | Unset = UNSET
        if not isinstance(self.skipped, Unset):
            skipped = self.skipped

        skipped_more = self.skipped_more

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "rows": rows,
            }
        )
        if cursor is not UNSET:
            field_dict["cursor"] = cursor
        if tables is not UNSET:
            field_dict["tables"] = tables
        if skipped is not UNSET:
            field_dict["skipped"] = skipped
        if skipped_more is not UNSET:
            field_dict["skipped_more"] = skipped_more

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.data_import_tables import DataImportTables

        d = dict(src_dict)
        rows = d.pop("rows")

        cursor = d.pop("cursor", UNSET)

        _tables = d.pop("tables", UNSET)
        tables: DataImportTables | Unset
        if isinstance(_tables, Unset):
            tables = UNSET
        else:
            tables = DataImportTables.from_dict(_tables)

        skipped = cast(list[str], d.pop("skipped", UNSET))

        skipped_more = d.pop("skipped_more", UNSET)

        data_import = cls(
            rows=rows,
            cursor=cursor,
            tables=tables,
            skipped=skipped,
            skipped_more=skipped_more,
        )

        data_import.additional_properties = d
        return data_import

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
