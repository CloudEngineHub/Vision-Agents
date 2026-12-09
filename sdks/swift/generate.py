#!/usr/bin/env python
# /// script
# requires-python = ">=3.10"
# dependencies = ["pyyaml"]
# ///
"""Regenerate the Swift client from the acceleration OpenAPI spec.

The spec at ``acceleration/api/openapi.yaml`` is the source of truth. The client is written by
the generator Stream Chat and Stream Video use, from the ``chat`` repository checked out beside
this one (``tools/openapi``), so the models and ``DefaultAPI`` lean on the same StreamCore
runtime as theirs. The output is committed, so building the package needs no code generation
and no Go.

Only the operations a phone is allowed to call are generated. The filter is the point: an
endpoint the spec does not mark ``x-client-accessible`` is server-side only, and a client
SDK that had a method for one would only be offering callers a 403.

``--check`` runs without the generator, which CI does not have: it fails if the filter names an
operation the spec does not open to a client, or if the committed client is not the one generated
from the current spec. Each run writes ``core/generated.json``: the sha256 of the copy it handed
the generator (less ``info`` and ``servers``, which the generated Swift does not depend on), the
sha256 of the ``Generated`` files it wrote, the options it ran with and, to reproduce the run,
the generator's ``chat`` commit. ``--check`` builds the copy again, hashes the committed files
and compares. A spec change that reaches no client operation leaves the copy as it was, and the
check passes; a hand edit of a generated file fails it.

The generator is handed a copy of the spec holding those operations, their successes and the
schemas they reach, and nothing else: ``FailureMiddleware`` throws every other status before the
client reads it. The copy is also put in terms the generator reads. It reads only string enums,
so an integer enum is a plain integer, and it drops a field that is a string-or-object union,
so such a field is sent as its string shorthand. It ignores ``nullable``, so a required field
that may be null is not required, or a null would fail to decode. A model whose name a
hand-written type already has is renamed, as ``RENAMED`` says.

WebSockets are not generated. OpenAPI cannot describe a socket past the upgrade, so the
session events socket is hand-written in ``SessionSocket.swift``.

Usage:
    uv run sdks/swift/generate.py
    uv run sdks/swift/generate.py --check
"""

import hashlib
import json
import re
import shutil
import subprocess
import sys
from pathlib import Path

import yaml

SWIFT = Path(__file__).parent
ROOT = SWIFT.parents[1]
SPEC = ROOT / "acceleration" / "api" / "openapi.yaml"
TARGET = SWIFT / "core" / "Sources" / "StreamAgentsCore"
GENERATED = TARGET / "Generated"
GENERATOR = ROOT.parent / "chat" / "tools" / "openapi"
FINGERPRINT = SWIFT / "core" / "generated.json"
STALE = "Swift client is stale: run uv run sdks/swift/generate.py"

# What a client is allowed to reach: opening a conversation, finding and ending one, a guest
# to do it as, looking something up, and the user's own scheduled tasks. Everything else about
# an agent — what it is configured as, what it has said before, a token to join a call with, and the routed modalities on their own — is
# the app's own backend to ask for and to hand down. Holding the conversation is driven over
# the session socket, which is hand-written rather than generated.
OPERATIONS = [
    "addSessionTools",
    "createGuestUser",
    "createResponse",
    "createSession",
    "deleteScheduledTask",
    "deleteSession",
    "forkSession",
    "getScheduledTask",
    "getSession",
    "listResponseItems",
    "listResponses",
    "listScheduledTaskRuns",
    "listScheduledTasks",
    "pauseScheduledTask",
    "querySessions",
    "removeSessionTool",
    "resumeScheduledTask",
    "rewindSession",
    "search",
    "startSessionVoice",
    "stopSession",
    "stopSessionVoice",
    "updateScheduledTask",
    "updateSession",
]

# The generator puts every model at the top level of the module, beside the hand-written types
# that wrap them, so a model sharing a name with one is renamed.
RENAMED = {
    "Greeting": "GreetingPayload",
    "ImageSource": "ImageSourcePayload",
    "ModelOverwrites": "ModelOverwritesPayload",
    "ScheduledTask": "ScheduledTaskPayload",
    "ScheduledTaskRun": "ScheduledTaskRunPayload",
    "SearchAnswer": "SearchAnswerPayload",
    "SearchOptions": "SearchOptionsPayload",
    "Session": "SessionPayload",
    "SessionFilter": "SessionFilterPayload",
    "SessionQuery": "SessionQueryPayload",
    "SessionSort": "SessionSortPayload",
}

# What Stream Chat's SDK asks of the generator too: internal, immutable models, enums that
# keep a value the router added later, and one shared set of coding keys.
OPTIONS = [
    "access_modifier=internal",
    "immutable_models=true",
    "raw_representable_over_enum=true",
    "string_coding_keys=true",
]

# Top-level keys of the spec copy that no generated file reads (a regeneration with any of
# them changed wrote the same Swift), so an edit to one does not make the client stale.
IGNORED = ["info", "servers"]


def audit(spec: dict) -> list[str]:
    """Report the named operations the spec does not open to a client, or does not have."""
    found: dict[str, dict] = {}
    for operations in spec["paths"].values():
        for operation in operations.values():
            if isinstance(operation, dict) and "operationId" in operation:
                found[operation["operationId"]] = operation

    complaints = []
    for name in OPERATIONS:
        operation = found.get(name)
        if operation is None:
            complaints.append(f"{name} is not in the spec")
        elif not operation.get("x-client-accessible"):
            complaints.append(
                f"{name} is server-side only and cannot be in a client SDK"
            )
    return complaints


def references(node: object) -> set[str]:
    """Every ``$ref`` under ``node``."""
    if isinstance(node, list):
        return set().union(set(), *map(references, node))
    if not isinstance(node, dict):
        return set()
    found = {node["$ref"]} if isinstance(node.get("$ref"), str) else set()
    return found.union(*map(references, node.values()))


def client(spec: dict) -> dict:
    """The spec as the generator should see it: the client operations with their 2xx
    responses, and the components they reach."""
    paths: dict[str, dict] = {}
    for path, operations in spec["paths"].items():
        for method, operation in operations.items():
            if (
                isinstance(operation, dict)
                and operation.get("operationId") in OPERATIONS
            ):
                operation["responses"] = {
                    status: response
                    for status, response in operation["responses"].items()
                    if status.startswith("2")
                }
                paths.setdefault(path, {})[method] = operation

    reached: set[str] = set()
    pending = references(paths)
    while pending:
        ref = pending.pop()
        reached.add(ref)
        _, _, kind, name = ref.split("/")
        pending |= references(spec["components"][kind][name]) - reached

    components: dict[str, dict] = {}
    for ref in sorted(reached):
        _, _, kind, name = ref.split("/")
        components.setdefault(kind, {})[name] = spec["components"][kind][name]
    spec["paths"] = paths
    spec["components"] = components
    return spec


def readable(node: object, schemas: dict) -> object:
    """``node`` in terms the generator reads: no integer enums, no required field that may be
    null, and a reference to a string-or-object union written out as a string where it is
    used."""
    if isinstance(node, list):
        return [readable(value, schemas) for value in node]
    if not isinstance(node, dict):
        return node
    union = schemas.get(node.get("$ref", "").removeprefix("#/components/schemas/"), {})
    if {"type": "string"} in union.get("oneOf", []):
        node = {key: value for key, value in node.items() if key != "$ref"}
        node["type"] = "string"
    node = {key: readable(value, schemas) for key, value in node.items()}
    if node.get("type") == "integer":
        node.pop("enum", None)
    # A parameter's or a body's required is a flag; only a schema's is a list of fields.
    if isinstance(node.get("required"), list):
        properties = node.get("properties", {})
        node["required"] = [
            name
            for name in node["required"]
            if not properties.get(name, {}).get("nullable")
        ]
    return node


def renamed(spec: dict) -> dict:
    """``spec`` with the models in ``RENAMED`` under their new names."""
    text = json.dumps(spec)
    for old, new in RENAMED.items():
        text = text.replace(
            f'"#/components/schemas/{old}"', f'"#/components/schemas/{new}"'
        )
    spec = json.loads(text)
    schemas = spec["components"]["schemas"]
    spec["components"]["schemas"] = {
        RENAMED.get(name, name): schema for name, schema in schemas.items()
    }
    return spec


def trimmed(spec: dict) -> str:
    """The copy of ``spec`` the generator is handed, as the text it reads."""
    return json.dumps(renamed(client(readable(spec, spec["components"]["schemas"]))))


def spec_hash(text: str) -> str:
    """The sha256 of the copy handed the generator, without ``info`` and ``servers``: a
    regeneration with either changed writes the same Swift."""
    copy = json.loads(text)
    for key in IGNORED:
        copy.pop(key, None)
    return hashlib.sha256(json.dumps(copy).encode()).hexdigest()


def client_hash() -> str:
    """The sha256 of the committed Swift in ``Generated``, by relative path and bytes."""
    digest = hashlib.sha256()
    for path in sorted(GENERATED.rglob("*.swift")):
        if path.is_file():
            digest.update(path.relative_to(GENERATED).as_posix().encode() + b"\0")
            digest.update(path.read_bytes() + b"\0")
    return digest.hexdigest()


def fingerprint(text: str) -> dict:
    """What the committed client is checked against."""
    return {
        "spec_sha256": spec_hash(text),
        "client_sha256": client_hash(),
        "options": OPTIONS,
    }


def generator_commit() -> str | None:
    """The ``chat`` commit the generator was run from, or None when git cannot say."""
    result = subprocess.run(
        ["git", "rev-parse", "HEAD"],
        check=False,
        cwd=GENERATOR,
        capture_output=True,
        text=True,
    )
    return result.stdout.strip() if result.returncode == 0 else None


def _remove_swift_block(text: str, start_pattern: str) -> str:
    """Remove a balanced-brace Swift declaration/block starting at ``start_pattern``."""
    match = re.search(start_pattern, text, re.MULTILINE)
    if not match:
        return text
    brace = text.find("{", match.start())
    if brace == -1:
        return text
    depth = 0
    end = brace
    for idx in range(brace, len(text)):
        ch = text[idx]
        if ch == "{":
            depth += 1
        elif ch == "}":
            depth -= 1
            if depth == 0:
                end = idx + 1
                break
    start = match.start()
    while start > 0 and text[start - 1] == "\n":
        start -= 1
    while end < len(text) and text[end] == "\n":
        end += 1
    prefix = text[:start]
    suffix = text[end:]
    if prefix and suffix:
        return prefix + "\n\n" + suffix
    return prefix + suffix


def _type_names_in_file(text: str) -> list[str]:
    return re.findall(r"^(?:final class|struct)\s+(\w+)\s*:", text, re.MULTILINE)


def _split_top_level_types(text: str) -> list[tuple[str, str]]:
    """Return ``(type_name, body_text)`` for each top-level type declared in ``text``."""
    matches = list(
        re.finditer(r"^(?:final class|struct)\s+(\w+)\s*:", text, re.MULTILINE)
    )
    sections: list[tuple[str, str]] = []
    for idx, match in enumerate(matches):
        end = matches[idx + 1].start() if idx + 1 < len(matches) else len(text)
        sections.append((match.group(1), text[match.start() : end]))
    return sections


def slim_generated(generated: Path) -> None:
    """Strip dead conformances and unused Codable directions from generated Swift.

    Every generated type is ``internal`` to ``StreamAgentsCore``. Removing
    ``JSONEncodable`` (unused), manual ``Hashable`` extensions on object models
    (unused), ``protocol DefaultAPIEndpoints`` (keeps every endpoint unstrippable
    via witness tables), and the unused ``Encodable``/``Decodable`` half on
    single-direction models cuts live Release arm64 binary size without changing
    any public API.
    """
    api_path = generated / "DefaultAPI.swift"
    api_text = api_path.read_text()

    # Collect request and response root types from DefaultAPI signatures.
    models_dir = generated / "Models"
    model_files = sorted(models_dir.glob("*.swift"))
    type_to_body: dict[str, str] = {}
    for path in model_files:
        for name, body in _split_top_level_types(path.read_text()):
            type_to_body[name] = body

    all_types = set(type_to_body)
    req_roots: set[str] = set()
    resp_roots: set[str] = set()
    for match in re.finditer(
        r"func \w+\(([^)]*)\)\s+async throws\s*->\s*(\w+)", api_text
    ):
        params, ret = match.group(1), match.group(2)
        for name in all_types:
            if re.search(rf"\b{name}\b", params):
                req_roots.add(name)
            if ret == name:
                resp_roots.add(name)

    def closure(roots: set[str]) -> set[str]:
        seen = set(roots)
        stack = list(roots)
        while stack:
            current = stack.pop()
            body = type_to_body.get(current, "")
            for line in body.splitlines():
                prop = re.match(r"\s*let \w+:\s*(.*)", line)
                if not prop:
                    continue
                for name in all_types:
                    if name != current and re.search(rf"\b{name}\b", prop.group(1)):
                        if name not in seen:
                            seen.add(name)
                            stack.append(name)
        return seen

    encodable = closure(req_roots)
    decodable = closure(resp_roots)

    # Slim DefaultAPI: make final, drop unused protocol witness table, narrow send<Response>.
    api_text = api_text.replace(
        "class DefaultAPI: DefaultAPIEndpoints, @unchecked Sendable {",
        "final class DefaultAPI: @unchecked Sendable {",
    )
    api_text = api_text.replace(
        "func send<Response: Codable>(",
        "func send<Response: Decodable>(",
    )
    api_text = _remove_swift_block(api_text, r"^protocol DefaultAPIEndpoints\s*\{")
    api_path.write_text(api_text.rstrip() + "\n")

    for path in model_files:
        text = path.read_text()
        # Strip JSONEncodable conformance and manual Hashable extensions on object models.
        # Keep `final class` on multi-field models (smaller than large structs' value witness
        # tables) while using `struct` on single-field RawRepresentable wrappers.
        text = text.replace(", JSONEncodable {", " {")
        text = re.sub(
            r"^final class (\w+): RawRepresentable,",
            r"struct \1: RawRepresentable,",
            text,
            flags=re.MULTILINE,
        )
        for name in _type_names_in_file(text):
            text = _remove_swift_block(text, rf"^extension {name}: Hashable\s*\{{")

        # Narrow Codable -> Encodable / Decodable for single-direction types.
        parts: list[str] = []
        matches = list(
            re.finditer(r"^(?:final class|struct)\s+(\w+)\s*:", text, re.MULTILINE)
        )
        cursor = 0
        for idx, match in enumerate(matches):
            parts.append(text[cursor : match.start()])
            end = matches[idx + 1].start() if idx + 1 < len(matches) else len(text)
            chunk = text[match.start() : end]
            name = match.group(1)
            needs_enc = name in encodable
            needs_dec = name in decodable
            if needs_enc and not needs_dec:
                chunk = chunk.replace("Codable", "Encodable", 1)
                chunk = _remove_swift_block(
                    chunk, r"^    init\(from decoder: Decoder\) throws\s*\{"
                )
            elif needs_dec and not needs_enc:
                chunk = chunk.replace("Codable", "Decodable", 1)
                chunk = _remove_swift_block(
                    chunk, r"^    func encode\(to encoder: Encoder\) throws\s*\{"
                )
            parts.append(chunk)
            cursor = end
        parts.append(text[cursor:])
        path.write_text("".join(parts).rstrip() + "\n")


def main(argv: list[str]) -> int:
    if not SPEC.exists():
        print(f"no spec at {SPEC}", file=sys.stderr)
        return 1

    spec = yaml.safe_load(SPEC.read_text())
    complaints = audit(spec)
    if complaints:
        for complaint in complaints:
            print(complaint, file=sys.stderr)
        return 1

    text = trimmed(spec)
    if "--check" in argv:
        committed = json.loads(FINGERPRINT.read_text()) if FINGERPRINT.exists() else {}
        want = fingerprint(text)
        if any(committed.get(key) != value for key, value in want.items()):
            print(STALE, file=sys.stderr)
            return 1
        print(
            f"{len(OPERATIONS)} client operations, none server-side only, client up to date"
        )
        return 0

    if not GENERATOR.exists():
        print(
            f"no generator at {GENERATOR}; see sdks/swift/DEVELOPMENT.md",
            file=sys.stderr,
        )
        return 1

    work = SWIFT / ".codegen"
    shutil.rmtree(work, ignore_errors=True)
    (work / "out").mkdir(parents=True)

    copy = work / "openapi.json"
    copy.write_text(text)

    command = ["go", "run", ".", "generate-client", "--language", "swift"]
    for option in OPTIONS:
        command += ["--opt", option]
    command += ["--spec", str(copy), "--output", str(work / "out")]
    result = subprocess.run(command, cwd=GENERATOR)
    if result.returncode != 0:
        shutil.rmtree(work, ignore_errors=True)
        return result.returncode

    # The endpoint factories are Stream Chat's own request path, written against its internals.
    # This SDK calls DefaultAPI.
    shutil.rmtree(GENERATED, ignore_errors=True)
    (GENERATED / "Models").mkdir(parents=True)
    shutil.move(
        str(work / "out" / "APIs" / "DefaultAPI.swift"),
        str(GENERATED / "DefaultAPI.swift"),
    )
    shutil.move(
        str(work / "out" / "StringCodingKey.swift"),
        str(GENERATED / "StringCodingKey.swift"),
    )
    for generated in sorted((work / "out" / "models").glob("*.swift")):
        shutil.move(str(generated), str(GENERATED / "Models" / generated.name))
    shutil.rmtree(work, ignore_errors=True)
    slim_generated(GENERATED)
    FINGERPRINT.write_text(
        json.dumps(fingerprint(text) | {"generator": generator_commit()}, indent=2)
        + "\n"
    )

    print(f"regenerated {GENERATED.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
