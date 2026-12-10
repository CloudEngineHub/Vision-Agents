from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define

T = TypeVar("T", bound="ConnectorSandbox")


@_attrs_define
class ConnectorSandbox:
    """Access to the API of the provider from the sandbox of an agent, with the credential of a connection.

    Attributes:
        env (str): The environment variable for the code in the sandbox, for example GITHUB_TOKEN. Its value is a
            placeholder. The egress of the sandbox replaces the placeholder with the credential of the connection. It does
            this only in a request header and only in a request to one of the hosts.
        hosts (list[str]): The hosts that can get the credential. Each item is a host, or *. followed by a domain. The
            second form matches the domain and all names under it.
    """

    env: str
    hosts: list[str]

    def to_dict(self) -> dict[str, Any]:
        env = self.env

        hosts = self.hosts

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "env": env,
                "hosts": hosts,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        env = d.pop("env")

        hosts = cast(list[str], d.pop("hosts"))

        connector_sandbox = cls(
            env=env,
            hosts=hosts,
        )

        return connector_sandbox
