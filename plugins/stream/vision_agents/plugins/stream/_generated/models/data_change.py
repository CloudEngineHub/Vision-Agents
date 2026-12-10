from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.data_change_op import DataChangeOp
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.data_change_key import DataChangeKey
    from ..models.data_change_row import DataChangeRow


T = TypeVar("T", bound="DataChange")


@_attrs_define
class DataChange:
    """A change to one row of the data of the calling app.

    Attributes:
        at (datetime.datetime):
        key (DataChangeKey): The key columns of the row. A delete has only these columns.
        op (DataChangeOp):
        seq (int): The position of the change in the order of all changes. Set it as after to continue after this
            change.
        table (str): The table of the row. Example: agent_configs.
        row (DataChangeRow | Unset): The row after the change, with no secrets. It is absent for a delete.
    """

    at: datetime.datetime
    key: DataChangeKey
    op: DataChangeOp
    seq: int
    table: str
    row: DataChangeRow | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        at = self.at.isoformat()

        key = self.key.to_dict()

        op = self.op.value

        seq = self.seq

        table = self.table

        row: dict[str, Any] | Unset = UNSET
        if not isinstance(self.row, Unset):
            row = self.row.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "at": at,
                "key": key,
                "op": op,
                "seq": seq,
                "table": table,
            }
        )
        if row is not UNSET:
            field_dict["row"] = row

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.data_change_key import DataChangeKey
        from ..models.data_change_row import DataChangeRow

        d = dict(src_dict)
        at = datetime.datetime.fromisoformat(d.pop("at"))

        key = DataChangeKey.from_dict(d.pop("key"))

        op = DataChangeOp._decode(d.pop("op"))

        seq = d.pop("seq")

        table = d.pop("table")

        _row = d.pop("row", UNSET)
        row: DataChangeRow | Unset
        if isinstance(_row, Unset):
            row = UNSET
        else:
            row = DataChangeRow.from_dict(_row)

        data_change = cls(
            at=at,
            key=key,
            op=op,
            seq=seq,
            table=table,
            row=row,
        )

        data_change.additional_properties = d
        return data_change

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
