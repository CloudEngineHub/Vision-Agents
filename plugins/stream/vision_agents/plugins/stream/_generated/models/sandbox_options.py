from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxOptions")


@_attrs_define
class SandboxOptions:
    """The image, resources, network access and run time of the sandbox. They apply only if sandbox is set.

    Attributes:
        allowed_domains (list[str] | Unset): The domains that code in the sandbox can connect to, for example
            api.example.com. If you set it, the sandbox blocks all other domains, even if network is true. It also allows
            the hosts of a connector binding with sandbox true. You cannot set both allowed_domains and network_allow_list.
            A domain must not be an IP address or contain a comma, a space or a slash.
        cpu (int | Unset): The number of CPUs of the sandbox. The value 0 means the default of the provider.
        disk_gb (int | Unset): The disk size of the sandbox, in GiB. The value 0 means the default of the provider.
        image (str | Unset): The container image of the sandbox, for example python:3.13-slim-bookworm. It must have
            Python. If you set setup, cpu, memory_gb or disk_gb and no image, the sandbox uses a slim Python 3.13 image.
        memory_gb (int | Unset): The memory of the sandbox, in GiB. The value 0 means the default of the provider.
        network (bool | Unset): If true, code in the sandbox can connect to any host, unless you set allowed_domains or
            network_allow_list. By default, code can connect only to allowed_domains, network_allow_list and the hosts of
            connector bindings with sandbox true. If you set network_allow_list, the hosts of connector bindings are not
            added.
        network_allow_list (list[str] | Unset): The CIDR ranges that code in the sandbox can connect to, for example
            10.0.0.0/8. If you set it, the sandbox blocks all other addresses, even if network is true. You cannot set both
            allowed_domains and network_allow_list. Each item must be a CIDR range.
        setup (list[str] | Unset): Shell commands that run once on the image when the provider builds it, for example to
            install packages. The provider stores the built image, so only the first sandbox with the same setup waits for
            the build. Each command must contain a character that is not white space.
        timeout_ms (int | Unset): The maximum time of one run of code, in milliseconds. Defaults to 30000. The value 0
            means 30000. For code that a skill runs, the deadline of the skill also applies.
    """

    allowed_domains: list[str] | Unset = UNSET
    cpu: int | Unset = UNSET
    disk_gb: int | Unset = UNSET
    image: str | Unset = UNSET
    memory_gb: int | Unset = UNSET
    network: bool | Unset = UNSET
    network_allow_list: list[str] | Unset = UNSET
    setup: list[str] | Unset = UNSET
    timeout_ms: int | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        allowed_domains: list[str] | Unset = UNSET
        if not isinstance(self.allowed_domains, Unset):
            allowed_domains = self.allowed_domains

        cpu = self.cpu

        disk_gb = self.disk_gb

        image = self.image

        memory_gb = self.memory_gb

        network = self.network

        network_allow_list: list[str] | Unset = UNSET
        if not isinstance(self.network_allow_list, Unset):
            network_allow_list = self.network_allow_list

        setup: list[str] | Unset = UNSET
        if not isinstance(self.setup, Unset):
            setup = self.setup

        timeout_ms = self.timeout_ms

        field_dict: dict[str, Any] = {}

        field_dict.update({})
        if allowed_domains is not UNSET:
            field_dict["allowed_domains"] = allowed_domains
        if cpu is not UNSET:
            field_dict["cpu"] = cpu
        if disk_gb is not UNSET:
            field_dict["disk_gb"] = disk_gb
        if image is not UNSET:
            field_dict["image"] = image
        if memory_gb is not UNSET:
            field_dict["memory_gb"] = memory_gb
        if network is not UNSET:
            field_dict["network"] = network
        if network_allow_list is not UNSET:
            field_dict["network_allow_list"] = network_allow_list
        if setup is not UNSET:
            field_dict["setup"] = setup
        if timeout_ms is not UNSET:
            field_dict["timeout_ms"] = timeout_ms

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        allowed_domains = cast(list[str], d.pop("allowed_domains", UNSET))

        cpu = d.pop("cpu", UNSET)

        disk_gb = d.pop("disk_gb", UNSET)

        image = d.pop("image", UNSET)

        memory_gb = d.pop("memory_gb", UNSET)

        network = d.pop("network", UNSET)

        network_allow_list = cast(list[str], d.pop("network_allow_list", UNSET))

        setup = cast(list[str], d.pop("setup", UNSET))

        timeout_ms = d.pop("timeout_ms", UNSET)

        sandbox_options = cls(
            allowed_domains=allowed_domains,
            cpu=cpu,
            disk_gb=disk_gb,
            image=image,
            memory_gb=memory_gb,
            network=network,
            network_allow_list=network_allow_list,
            setup=setup,
            timeout_ms=timeout_ms,
        )

        return sandbox_options
