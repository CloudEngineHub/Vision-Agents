"""Behaviour of ``generate.py --check`` and of a run without the generator.

Each test runs the script on a copy of the repository files it reads, so an edit to the spec
or to the generated client stays in ``tmp_path``. Run from the repository root:
``uv run --no-project --with pytest --with pyyaml pytest sdks/swift/test_generate.py``.
"""

import importlib.util
import json
import shutil
import subprocess
import sys
from collections.abc import Callable
from pathlib import Path

import pytest
import yaml

REPO = Path(__file__).parents[2]
GENERATED = Path("sdks/swift/core/Sources/StreamAgentsCore/Generated")
FINGERPRINT = Path("sdks/swift/core/generated.json")
SPEC = Path("acceleration/api/openapi.yaml")
SESSION_MODEL = GENERATED / "Models" / "SessionPayload.swift"


def load_generate_module():
    spec = importlib.util.spec_from_file_location(
        "swift_generate", REPO / "sdks/swift/generate.py"
    )
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class Checkout:
    """A copy of the files ``generate.py`` reads, laid out as in the repository."""

    def __init__(self, root: Path):
        self.root = root

    def run(self, *args: str) -> subprocess.CompletedProcess:
        return subprocess.run(
            [sys.executable, str(self.root / "sdks/swift/generate.py"), *args],
            capture_output=True,
            text=True,
            check=False,
        )

    def check(self) -> subprocess.CompletedProcess:
        return self.run("--check")

    def edit_spec(self, edit: Callable[[dict], None]) -> None:
        spec = yaml.safe_load((self.root / SPEC).read_text())
        edit(spec)
        (self.root / SPEC).write_text(yaml.dump(spec, sort_keys=False))

    def edit_fingerprint(self, edit: Callable[[dict], None]) -> None:
        path = self.root / FINGERPRINT
        committed = json.loads(path.read_text())
        edit(committed)
        path.write_text(json.dumps(committed))


def add_session_field(spec: dict) -> None:
    spec["components"]["schemas"]["Session"]["properties"]["probe_field"] = {
        "type": "string"
    }


def mark_operation(spec: dict, operation_id: str) -> None:
    for operations in spec["paths"].values():
        for operation in operations.values():
            if operation.get("operationId") == operation_id:
                operation["x-probe"] = True


@pytest.fixture
def checkout(tmp_path: Path) -> Checkout:
    root = tmp_path / "repo"
    (root / SPEC).parent.mkdir(parents=True)
    (root / "sdks/swift").mkdir(parents=True)
    shutil.copy(REPO / SPEC, root / SPEC)
    shutil.copy(REPO / "sdks/swift/generate.py", root / "sdks/swift/generate.py")
    (root / FINGERPRINT).parent.mkdir(parents=True)
    shutil.copy(REPO / FINGERPRINT, root / FINGERPRINT)
    shutil.copytree(REPO / GENERATED, root / GENERATED)
    return Checkout(root)


class TestCheck:
    def test_committed_client_is_up_to_date(self, checkout: Checkout) -> None:
        assert checkout.check().returncode == 0

    def test_spec_rewritten_without_edits_is_up_to_date(
        self, checkout: Checkout
    ) -> None:
        checkout.edit_spec(lambda spec: None)
        assert checkout.check().returncode == 0

    def test_new_field_on_a_client_model_is_stale(self, checkout: Checkout) -> None:
        checkout.edit_spec(add_session_field)
        result = checkout.check()
        assert result.returncode == 1
        assert "stale" in result.stderr

    def test_changed_client_operation_is_stale(self, checkout: Checkout) -> None:
        checkout.edit_spec(lambda spec: mark_operation(spec, "getSession"))
        assert checkout.check().returncode == 1

    def test_server_only_schema_change_is_up_to_date(self, checkout: Checkout) -> None:
        def change(spec: dict) -> None:
            spec["components"]["schemas"]["HealthStatus"]["description"] = "changed"

        checkout.edit_spec(change)
        assert checkout.check().returncode == 0

    def test_server_only_operation_change_is_up_to_date(
        self, checkout: Checkout
    ) -> None:
        checkout.edit_spec(lambda spec: mark_operation(spec, "getHealth"))
        assert checkout.check().returncode == 0

    def test_info_and_servers_change_is_up_to_date(self, checkout: Checkout) -> None:
        def change(spec: dict) -> None:
            spec["info"]["description"] = "changed"
            spec["info"]["title"] = "changed"
            spec["servers"] = [{"url": "http://example.invalid"}]

        checkout.edit_spec(change)
        assert checkout.check().returncode == 0

    def test_missing_fingerprint_is_stale(self, checkout: Checkout) -> None:
        (checkout.root / FINGERPRINT).unlink()
        assert checkout.check().returncode == 1

    def test_fingerprint_of_other_options_is_stale(self, checkout: Checkout) -> None:
        checkout.edit_fingerprint(lambda committed: committed["options"].pop())
        assert checkout.check().returncode == 1

    def test_fingerprint_without_client_hash_is_stale(self, checkout: Checkout) -> None:
        checkout.edit_fingerprint(lambda committed: committed.pop("client_sha256"))
        assert checkout.check().returncode == 1

    def test_hand_edited_generated_file_is_stale(self, checkout: Checkout) -> None:
        path = checkout.root / SESSION_MODEL
        path.write_text(path.read_text() + "\n// hand edit\n")
        result = checkout.check()
        assert result.returncode == 1
        assert "stale" in result.stderr

    def test_generated_file_from_an_older_run_is_stale(
        self, checkout: Checkout
    ) -> None:
        (checkout.root / SESSION_MODEL).write_text("// older run\n")
        assert checkout.check().returncode == 1

    def test_untracked_finder_metadata_is_up_to_date(self, checkout: Checkout) -> None:
        (checkout.root / GENERATED / ".DS_Store").write_bytes(b"\x00finder")
        assert checkout.check().returncode == 0

    def test_removed_generated_file_is_stale(self, checkout: Checkout) -> None:
        (checkout.root / SESSION_MODEL).unlink()
        assert checkout.check().returncode == 1

    def test_operation_closed_to_clients_fails(self, checkout: Checkout) -> None:
        def close(spec: dict) -> None:
            for operations in spec["paths"].values():
                for operation in operations.values():
                    if operation.get("operationId") == "getSession":
                        del operation["x-client-accessible"]

        checkout.edit_spec(close)
        result = checkout.check()
        assert result.returncode == 1
        assert "getSession is server-side only" in result.stderr


class TestRegenerate:
    def test_without_the_generator_nothing_is_rewritten(
        self, checkout: Checkout
    ) -> None:
        checkout.edit_spec(add_session_field)
        before = (checkout.root / FINGERPRINT).read_text()
        client = (checkout.root / SESSION_MODEL).read_text()

        result = checkout.run()

        assert result.returncode == 1
        assert "no generator" in result.stderr
        assert (checkout.root / FINGERPRINT).read_text() == before
        assert (checkout.root / SESSION_MODEL).read_text() == client
        assert checkout.check().returncode == 1


class TestSlimGenerated:
    def test_slims_api_and_models_by_direction(self, tmp_path: Path) -> None:
        module = load_generate_module()
        gen = tmp_path / "Generated"
        models = gen / "Models"
        models.mkdir(parents=True)

        (gen / "DefaultAPI.swift").write_text(
            "class DefaultAPI: DefaultAPIEndpoints, @unchecked Sendable {\n"
            "    func send<Response: Codable>(request: Request) async throws -> Response { fatalError() }\n"
            "    func createItem(body: CreateItemRequest) async throws -> ItemResponse { fatalError() }\n"
            "}\n\n"
            "protocol DefaultAPIEndpoints {\n"
            "    func createItem(body: CreateItemRequest) async throws -> ItemResponse\n"
            "}\n"
        )
        (models / "CreateItemRequest.swift").write_text(
            "final class CreateItemRequest: Sendable, Codable, JSONEncodable {\n"
            "    let shared: SharedPayload?\n"
            "    let kind: ItemKind?\n"
            "    init(from decoder: Decoder) throws {\n"
            "        self.shared = nil\n"
            "        self.kind = nil\n"
            "    }\n"
            "    func encode(to encoder: Encoder) throws {\n"
            "        _ = encoder\n"
            "    }\n"
            "}\n\n"
            "extension CreateItemRequest: Hashable {\n"
            "    static func == (lhs: CreateItemRequest, rhs: CreateItemRequest) -> Bool { true }\n"
            "    func hash(into hasher: inout Hasher) {}\n"
            "}\n"
        )
        (models / "ItemResponse.swift").write_text(
            "final class ItemResponse: Sendable, Codable, JSONEncodable {\n"
            "    let shared: SharedPayload?\n"
            "    init(from decoder: Decoder) throws {\n"
            "        self.shared = nil\n"
            "    }\n"
            "    func encode(to encoder: Encoder) throws {\n"
            "        _ = encoder\n"
            "    }\n"
            "}\n\n"
            "extension ItemResponse: Hashable {\n"
            "    static func == (lhs: ItemResponse, rhs: ItemResponse) -> Bool { true }\n"
            "    func hash(into hasher: inout Hasher) {}\n"
            "}\n"
        )
        (models / "SharedPayload.swift").write_text(
            "final class SharedPayload: Sendable, Codable, JSONEncodable {\n"
            "    let id: String\n"
            '    init(from decoder: Decoder) throws { self.id = "" }\n'
            "    func encode(to encoder: Encoder) throws { _ = encoder }\n"
            "}\n"
        )
        (models / "ItemKind.swift").write_text(
            "final class ItemKind: RawRepresentable, Codable, Hashable, Sendable {\n"
            "    let rawValue: String\n"
            "    init(rawValue: String) { self.rawValue = rawValue }\n"
            "}\n"
        )

        module.slim_generated(gen)

        api = (gen / "DefaultAPI.swift").read_text()
        assert "final class DefaultAPI: @unchecked Sendable {" in api
        assert "func send<Response: Decodable>(" in api
        assert "protocol DefaultAPIEndpoints" not in api

        req = (models / "CreateItemRequest.swift").read_text()
        assert "final class CreateItemRequest: Sendable, Encodable {" in req
        assert "JSONEncodable" not in req
        assert "Hashable" not in req
        assert "init(from decoder:" not in req
        assert "func encode(to encoder:" in req

        resp = (models / "ItemResponse.swift").read_text()
        assert "final class ItemResponse: Sendable, Decodable {" in resp
        assert "JSONEncodable" not in resp
        assert "Hashable" not in resp
        assert "init(from decoder:" in resp
        assert "func encode(to encoder:" not in resp

        shared = (models / "SharedPayload.swift").read_text()
        assert "final class SharedPayload: Sendable, Codable {" in shared
        assert "init(from decoder:" in shared
        assert "func encode(to encoder:" in shared

        kind = (models / "ItemKind.swift").read_text()
        assert (
            "struct ItemKind: RawRepresentable, Encodable, Hashable, Sendable {" in kind
        )
