from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.custom_http_tool_method import CustomHTTPToolMethod
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.custom_http_tool_parameters import CustomHTTPToolParameters


T = TypeVar("T", bound="CustomHTTPTool")


@_attrs_define
class CustomHTTPTool:
    """A tool of an http custom connector. Each call sends one request with a fixed method and path.

    Attributes:
        description (str): The description of the tool for the model. It must not be empty. It must have 1000 bytes or
            fewer.
        method (CustomHTTPToolMethod):
        name (str): The name of the tool. The model gets the name of the binding, then __, then this name.
        path (str): The path under base_url. It must start with / and have no query or fragment. Each {name} in the path
            must be a required parameter.
        parameters (CustomHTTPToolParameters | Unset): The parameters that the model sets, by name. A parameter that is
            not in the path goes into the query of a GET, HEAD or DELETE request. For other methods, it goes into a JSON
            body. A parameter name must not be a method override, for example _method or X-HTTP-Method-Override.
        read_only (bool | Unset): If true, the tool only reads data. Only a GET or HEAD tool can be read-only.
    """

    description: str
    method: CustomHTTPToolMethod
    name: str
    path: str
    parameters: CustomHTTPToolParameters | Unset = UNSET
    read_only: bool | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        description = self.description

        method = self.method.value

        name = self.name

        path = self.path

        parameters: dict[str, Any] | Unset = UNSET
        if not isinstance(self.parameters, Unset):
            parameters = self.parameters.to_dict()

        read_only = self.read_only

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "description": description,
                "method": method,
                "name": name,
                "path": path,
            }
        )
        if parameters is not UNSET:
            field_dict["parameters"] = parameters
        if read_only is not UNSET:
            field_dict["read_only"] = read_only

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.custom_http_tool_parameters import CustomHTTPToolParameters

        d = dict(src_dict)
        description = d.pop("description")

        method = CustomHTTPToolMethod._decode(d.pop("method"))

        name = d.pop("name")

        path = d.pop("path")

        _parameters = d.pop("parameters", UNSET)
        parameters: CustomHTTPToolParameters | Unset
        if isinstance(_parameters, Unset):
            parameters = UNSET
        else:
            parameters = CustomHTTPToolParameters.from_dict(_parameters)

        read_only = d.pop("read_only", UNSET)

        custom_http_tool = cls(
            description=description,
            method=method,
            name=name,
            path=path,
            parameters=parameters,
            read_only=read_only,
        )

        return custom_http_tool
