# /// script
# requires-python = ">=3.11"
# dependencies = ["pyyaml"]
# ///
"""Fails when an operation a client SDK in another repository calls is gone from the spec or is
no longer x-client-accessible. Usage: uv run check.py <list> [spec]"""

import sys
from pathlib import Path

import yaml

listed = Path(sys.argv[1])
spec_path = (
    Path(sys.argv[2])
    if len(sys.argv) > 2
    else Path(__file__).parents[1] / "openapi.yaml"
)
spec = yaml.safe_load(spec_path.read_text())

found = {
    operation["operationId"]: operation
    for methods in spec["paths"].values()
    for operation in methods.values()
    if isinstance(operation, dict) and "operationId" in operation
}
names = [
    line.strip()
    for line in listed.read_text().splitlines()
    if line.strip() and not line.startswith("#")
]
complaints = []
for name in names:
    operation = found.get(name)
    if operation is None:
        complaints.append(f"{name} is not in the spec")
    elif not operation.get("x-client-accessible"):
        complaints.append(f"{name} is no longer x-client-accessible")
for complaint in complaints:
    print(f"::error::{listed.name}: {complaint}")
print(
    f"{len(names) - len(complaints)} of {len(names)} operations in {listed.name} are client-accessible"
)
sys.exit(1 if complaints else 0)
