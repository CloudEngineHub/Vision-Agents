#!/usr/bin/env bash
# Install the Python quickstart's packages into an empty project, as a new user would, and check
# that its worker imports, registers its tool and has run_dispatch.
#
#   quickstart-smoke.sh X.Y.Z [find-links dir]
#
# Why: release.yml's install check used to install only `vision-agents`, so it stayed green
# while PyPI had no `stream` extra and the quickstart failed for every Python user (AI-4911).
# The worker below has the quickstart's shape (content/docs/agents/quickstart.md in
# GetStream/getstream.io): the same import, client, decorator and tool signature. It skips the
# last line, run_dispatch, which needs live credentials.
#
# The optional second argument points uv at locally built files, so Release check can run this
# on a pull request without anything on PyPI.
set -euo pipefail

version=${1:?usage: quickstart-smoke.sh X.Y.Z [find-links dir]}
links=${2:-}
if [ -n "$links" ]; then
  links=$(cd -- "$links" >/dev/null && pwd)
fi

# Why: setup-uv exports UV_PYTHON (3.13.9 in CI), which wins over `uv init --python`, so the
# check would otherwise never run on the oldest Python we tell users works. 3.11 is that
# oldest: the packages still declare >=3.10, but import typing.Self and StrEnum (3.11+).
export UV_PYTHON=3.11

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cd "$dir"

uv init --bare --no-workspace --quiet

# --refresh: PyPI's simple pages are cached for 10 minutes, so a retry without it would read
# the same stale page. The plugin is pinned too: the `stream` extra is unpinned, so while its
# upload lags uv would settle for an older plugin and the install would not be retried.
add=(uv add --quiet --refresh "vision-agents[stream]==$version" "vision-agents-plugins-stream==$version")
if [ -n "$links" ]; then
  add+=(--find-links "$links")
fi

# Why: PyPI's index can lag an upload by a few minutes, and release.yml runs this right after
# the upload, so a miss is retried before it counts as a failure. Local files cannot lag.
attempts=6
if [ -n "$links" ]; then
  attempts=1
fi
for attempt in $(seq "$attempts"); do
  if "${add[@]}"; then
    break
  fi
  if [ "$attempt" = "$attempts" ]; then
    printf "\n::error::vision-agents[stream]==%s does not install into an empty project\n" "$version"
    exit 1
  fi
  sleep 30
done

cat > worker.py <<'EOF'
import asyncio
import inspect
import sys
from importlib.metadata import version

from vision_agents.plugins import stream

client = stream.Client()


@client.tools.register()
async def weather_lookup(location: str) -> str:
    """Look up the current weather for a location.

    Args:
        location: a city or region.
    """
    return f"no forecast for {location}"


# The `stream` extra is unpinned, so an older plugin could satisfy it after a partial upload.
expected = sys.argv[1]
for package in ("vision-agents", "vision-agents-plugins-stream"):
    assert version(package) == expected, f"{package} is {version(package)}, not {expected}"
assert client.tools.list_functions() == ["weather_lookup"], client.tools.list_functions()
assert inspect.iscoroutinefunction(client.run_dispatch), "Client.run_dispatch is missing"
assert asyncio.run(weather_lookup("Amsterdam")) == "no forecast for Amsterdam"
print(f"quickstart worker on Python {sys.version.split()[0]}: imports and registers weather_lookup")
EOF

STREAM_API_KEY=smoke STREAM_API_SECRET=smoke uv run --quiet python worker.py "$version"
