import base64
import hashlib
import hmac
import json
from dataclasses import replace
from typing import Any, AsyncIterator

import pytest
from aiohttp import web
from aiohttp.test_utils import TestServer

from vision_agents.plugins import stream
from vision_agents.plugins.stream._socket import Socket
from vision_agents.plugins.stream._backend import (
    AUTHENTICATE_ENV,
    CLIENT_HEADER,
    CUSTOMER_ENV,
    DEFAULT_URL,
    REGION_ENV,
    URL_ENV,
    Backend,
    region_url,
)


@pytest.fixture
def no_router_env(monkeypatch: pytest.MonkeyPatch) -> None:
    for name in (URL_ENV, REGION_ENV, CUSTOMER_ENV, AUTHENTICATE_ENV):
        monkeypatch.delenv(name, raising=False)


@pytest.mark.usefixtures("no_router_env")
class TestBackend:
    def test_goes_to_the_hosted_router_through_the_proxy_when_nothing_names_another(
        self,
    ):
        backend = Backend(api_key="vak_live_x", token="token-for-jim")

        assert backend.url == DEFAULT_URL
        assert backend.url == "https://accelerate.gcp.stream-io-api.com"
        assert backend.authenticate is True

    @pytest.mark.parametrize("url", [None, f"{DEFAULT_URL}/"])
    def test_the_nearest_hosted_router_is_authenticated_with_a_customer_id(
        self, url: str | None
    ):
        backend = Backend(
            url=url,
            customer_id="acme",
            api_key="vak_live_x",
            api_secret="secret",
        )

        assert backend.url == DEFAULT_URL
        assert backend.authenticate is True

    def test_leaves_the_proxy_off_for_a_router_it_was_pointed_at(self):
        backend = Backend(url="http://localhost:8080", customer_id="examples")

        assert backend.url == "http://localhost:8080"
        assert backend.authenticate is False

    def test_a_region_is_the_hosted_router_there(self):
        backend = Backend(
            region="us-east4", api_key="vak_live_x", token="token-for-jim"
        )

        assert backend.url == "https://accelerate-us-east4.gcp.stream-io-api.com"
        assert backend.authenticate is True

    def test_a_region_in_the_environment_gives_way_to_a_url_there(
        self, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv(REGION_ENV, "us-east4")
        monkeypatch.setenv(URL_ENV, "http://localhost:8080")

        assert Backend(customer_id="acme").url == "http://localhost:8080"

        monkeypatch.delenv(URL_ENV)
        backend = Backend(api_key="vak_live_x", token="token-for-jim")

        assert backend.url == "https://accelerate-us-east4.gcp.stream-io-api.com"
        assert backend.authenticate is True

    def test_a_region_passed_in_beats_a_url_in_the_environment(
        self, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv(URL_ENV, "http://localhost:8080")

        backend = Backend(
            region="europe-west4", api_key="vak_live_x", token="token-for-jim"
        )

        assert backend.url == "https://accelerate-europe-west4.gcp.stream-io-api.com"

    def test_every_request_says_it_came_from_the_sdk(self):
        keyed = Backend(url="http://router", api_key="key", api_secret="secret")
        trusted = Backend(url="http://router", customer_id="acme")

        assert keyed.headers[CLIENT_HEADER] == "sdk"
        for backend in (keyed, trusted):
            sent = backend.client().get_async_httpx_client().headers
            assert sent[CLIENT_HEADER] == "sdk"

    def test_a_url_and_a_region_together_are_refused(self):
        with pytest.raises(ValueError):
            Backend(
                url="https://acceleration.example.com",
                region="us-east4",
                customer_id="acme",
            )

    def test_a_region_survives_being_copied(self):
        backend = Backend(region="us-east4", api_key="vak_live_x", api_secret="shh")

        copied = replace(backend, acting_for="jlahey")

        assert copied.url == backend.url
        assert copied.region == "us-east4"

    @pytest.mark.parametrize(
        "name",
        [
            "US-EAST4",
            "us-east4.evil.com/x",
            "us_east4",
            "useast4",
            "us-east",
            "us-east4\n",
        ],
    )
    def test_anything_but_a_region_name_is_refused(self, name: str):
        with pytest.raises(ValueError, match="is not a region"):
            Backend(region=name, customer_id="acme")
        with pytest.raises(ValueError, match="is not a region"):
            region_url(name)

    def test_a_lookalike_of_a_regional_url_is_not_taken_for_the_hosted_router(self):
        backend = Backend(
            url="https://accelerate-us-east4.evil.com.gcp.stream-io-api.com",
            customer_id="acme",
        )

        assert backend.authenticate is False


def _claims(token: str) -> dict[str, Any]:
    payload = token.split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))


def _verified(token: str, secret: str) -> dict[str, Any]:
    signing, _, signature = token.rpartition(".")
    mac = hmac.new(secret.encode(), signing.encode(), hashlib.sha256).digest()
    assert base64.urlsafe_b64encode(mac).rstrip(b"=").decode() == signature
    return _claims(token)


@pytest.mark.usefixtures("no_router_env")
class TestTeamsAndCategories:
    def test_a_token_carries_its_team_and_categories(self):
        api = stream.Client(
            url="http://router",
            api_key="key",
            api_secret="secret",
            authenticate=True,
            team="finance",
            usage_categories=["project:onboarding", "cohort:b", "project:onboarding"],
        )
        backend = api.backend

        server = _verified(backend._request_token(), "secret")
        assert server["kind"] == "server"
        assert server["team"] == "finance"
        assert server["usage_categories"] == ["cohort:b", "project:onboarding"]

        token = api.create_user_token(
            "user-42", team="sales", usage_categories=["project:onboarding"]
        )
        claims = _verified(token, "secret")
        assert claims["kind"] == "authenticated"
        assert claims["user_id"] == "user-42"
        assert claims["team"] == "sales"
        assert claims["usage_categories"] == ["project:onboarding"]
        assert claims["exp"] - claims["iat"] == 3600

        assert "X-Stream-Usage-Categories" not in backend.headers

    def test_a_token_without_a_team_names_none(self):
        backend = Backend(url="http://router", api_key="key", api_secret="secret")

        claims = _claims(backend._request_token())
        assert "team" not in claims
        assert "usage_categories" not in claims
        assert "X-Stream-Usage-Categories" not in backend.headers

    @pytest.mark.parametrize(
        "categories",
        [
            [f"c{i}" for i in range(11)],
            [""],
            ["x" * 65],
            ["project onboarding"],
            "project:onboarding",
        ],
    )
    def test_categories_are_checked_before_anything_is_signed(self, categories):
        with pytest.raises(ValueError):
            Backend(
                url="http://router",
                api_key="key",
                api_secret="secret",
                usage_categories=categories,
            )

    @pytest.mark.parametrize(
        ("team", "categories", "match"),
        [
            ("fin ance", [], "not 1 to 59"),
            ("a:b", [], "not 1 to 59"),
            ("x" * 65, [], "not 1 to 59"),
            ("finance", ["team:sales"], "use team="),
            ("finance", ["Team:sales"], "use team="),
            ("finance", [f"c{i}" for i in range(10)], "at most 10"),
        ],
    )
    def test_a_team_is_checked_before_anything_is_signed(self, team, categories, match):
        with pytest.raises(ValueError, match=match):
            Backend(
                url="http://router",
                api_key="key",
                api_secret="secret",
                team=team,
                usage_categories=categories,
            )

    def test_without_the_proxy_the_team_and_categories_go_in_the_jwt(self):
        keyed = Backend(
            url="http://router",
            api_key="key",
            api_secret="secret",
            team="finance",
            usage_categories=["project:onboarding"],
        )
        claims = _verified(
            keyed.headers["Authorization"].removeprefix("Bearer "), "secret"
        )
        assert claims["team"] == "finance"
        assert claims["usage_categories"] == ["project:onboarding"]

        trusted = Backend(url="http://router", customer_id="acme", team="finance")
        trusted_claims = _claims(
            trusted.headers["Authorization"].removeprefix("Bearer ")
        )
        assert trusted_claims["app_id"] == "acme"
        assert trusted_claims["team"] == "finance"
        sent = trusted.client().get_async_httpx_client().headers
        assert (
            _claims(sent["Authorization"].removeprefix("Bearer "))["team"] == "finance"
        )

    def test_a_router_carries_the_clients_team(self):
        direct = stream.Client(
            url="http://router", api_key="key", api_secret="secret", team="finance"
        ).router("dentist_ai")
        for headers in (
            direct.client().get_async_httpx_client().headers,
            direct.backend.headers,
        ):
            assert "X-Stream-Usage-Categories" not in headers
            token = headers["Authorization"].removeprefix("Bearer ")
            assert _verified(token, "secret")["team"] == "finance"

        proxied = stream.Client(
            url="http://router",
            api_key="key",
            api_secret="secret",
            authenticate=True,
            team="finance",
        ).router("dentist_ai")
        for headers in (
            proxied.client().get_async_httpx_client().headers,
            proxied.backend.headers,
        ):
            assert "X-Stream-Usage-Categories" not in headers
            token = headers["Authorization"].removeprefix("Bearer ")
            assert _verified(token, "secret")["team"] == "finance"

    def test_a_user_token_cannot_be_minted_without_a_secret(self):
        device = stream.Client(url="http://router", api_key="key", token="jean-token")
        trusted = stream.Client(url="http://router", customer_id="acme")

        for client in (device, trusted):
            with pytest.raises(ValueError, match="secret"):
                client.create_user_token("user-42", team="finance")

    def test_a_token_handed_in_takes_no_team(self):
        with pytest.raises(ValueError, match="signed with"):
            Backend(url="http://router", api_key="key", token="t", team="finance")

    def test_a_token_handed_in_cannot_act_for_another_user(self):
        with pytest.raises(ValueError, match="cannot act for another user"):
            Backend(url="http://router", api_key="key", token="t", acting_for="user-42")

    @pytest.mark.parametrize("secret", [False, True])
    def test_a_backend_for_a_user_is_that_user_and_acting_for_one_is_a_server(
        self, secret: bool
    ):
        """The router hands an end user's message to the dispatch worker and answers a
        server's with the model, so the two cannot be told apart by user_id alone."""

        def claims(**options: str) -> dict[str, Any]:
            if secret:
                backend = Backend(
                    url="http://router", api_key="key", api_secret="shh", **options
                )
            else:
                backend = Backend(url="http://router", customer_id="acme", **options)
            return _claims(backend.headers["Authorization"].removeprefix("Bearer "))

        user = claims(user_id="jean")
        assert (user["kind"], user["user_id"]) == ("authenticated", "jean")
        acting = claims(acting_for="anya")
        assert (acting["kind"], acting["user_id"]) == ("server", "anya")
        both = claims(user_id="jean", acting_for="anya")
        assert (both["kind"], both["user_id"]) == ("server", "anya")
        nobody = claims()
        assert nobody["kind"] == "server"
        assert "user_id" not in nobody

    def test_the_unsigned_noauth_token_has_no_alg_and_names_the_app_and_organization(
        self,
    ):
        backend = Backend(
            url="http://router", customer_id="acme", organization_id="org-1"
        )

        token = backend.headers["Authorization"].removeprefix("Bearer ")
        header, payload, signature = token.split(".")
        assert json.loads(
            base64.urlsafe_b64decode(header + "=" * (-len(header) % 4))
        ) == {"typ": "JWT"}
        assert signature == ""
        claims = _claims(token)
        assert claims["app_id"] == "acme"
        assert claims["organization_id"] == "org-1"

    def test_the_app_and_organization_come_from_the_environment(
        self, monkeypatch: pytest.MonkeyPatch
    ):
        monkeypatch.setenv("STREAM_ACCELERATION_APP_ID", "acme")
        monkeypatch.setenv("STREAM_ACCELERATION_ORGANIZATION_ID", "org-9")

        claims = _claims(
            Backend(url="http://router")
            .headers["Authorization"]
            .removeprefix("Bearer ")
        )

        assert claims["app_id"] == "acme"
        assert claims["organization_id"] == "org-9"

    def test_for_user_keeps_the_apps_credential_and_names_the_user(self):
        api = stream.Client(
            url="http://router", api_key="key", api_secret="secret", team="ops"
        )

        with pytest.warns(DeprecationWarning, match="user_id") as caught:
            alice = api.for_user("user-42", team="finance")

        # Attributed to the caller: the default filters show a DeprecationWarning only
        # when it points at the code that called, not at the SDK.
        assert caught[0].filename == __file__

        assert alice.server_side
        headers = alice.backend.headers
        assert "X-Stream-User-Id" not in headers
        assert "Stream-Auth-Type" not in headers
        assert "X-Stream-Usage-Categories" not in headers
        claims = _claims(headers["Authorization"].removeprefix("Bearer "))
        assert claims["kind"] == "server"
        assert claims["user_id"] == "user-42"
        assert claims["team"] == "finance"
        # The parent's own team stays the parent's.
        assert api.backend.team == "ops"

        bob = api.for_user("bob")
        assert bob.backend.team is None
        assert "team" not in _claims(
            bob.backend.headers["Authorization"].removeprefix("Bearer ")
        )

    def test_agent_and_router_without_a_user_keep_the_proxy_token_user_of_the_client(
        self,
    ):
        api = stream.Client(
            url="http://router",
            api_key="key",
            api_secret="secret",
            user_id="jean",
            authenticate=True,
        )

        for backend in (api.router("clinic").backend, api.agent("docs")._backend):
            claims = _claims(backend.headers["Authorization"].removeprefix("Bearer "))
            assert claims["user_id"] == "jean"

    def test_for_user_behind_the_proxy_is_a_server_token_naming_the_user(self):
        api = stream.Client(
            url="http://router", api_key="key", api_secret="secret", authenticate=True
        )

        headers = api.for_user("user-42", team="finance").backend.headers

        assert "X-Stream-User-Id" not in headers
        claims = _claims(headers["Authorization"].removeprefix("Bearer "))
        assert claims["kind"] == "server"
        assert claims["user_id"] == "user-42"
        assert claims["team"] == "finance"

    def test_a_user_named_on_the_call_is_what_for_user_was(self):
        def client(team: str) -> stream.Client:
            return stream.Client(
                url="http://router",
                api_key="key",
                api_secret="secret",
                team=team,
                authenticate=True,
            )

        with pytest.warns(DeprecationWarning):
            before = client("ops").for_user("user-42", team="finance").backend.headers
        after = client("finance").router("clinic", user_id="user-42").backend.headers

        signed = [
            _claims(headers["Authorization"].removeprefix("Bearer "))
            for headers in (before, after)
        ]
        for claims in signed:
            claims.pop("iat")
            claims.pop("exp")
        assert (
            signed == [{"kind": "server", "user_id": "user-42", "team": "finance"}] * 2
        )

    def test_for_user_is_server_side_only(self):
        device = stream.Client(url="http://router", api_key="key", token="jean-token")

        with pytest.raises(ValueError, match="only a backend"):
            device.for_user("user-42")


@pytest.mark.usefixtures("no_router_env")
class TestSocketHandshake:
    @pytest.fixture
    async def handshakes(self) -> AsyncIterator[tuple[str, list[dict[str, str]]]]:
        seen: list[dict[str, str]] = []

        async def handler(request: web.Request) -> web.WebSocketResponse:
            seen.append(
                {
                    "path": request.path,
                    "query": request.query_string,
                    "protocol": request.headers.get("Sec-WebSocket-Protocol", ""),
                    "authorization": request.headers.get("Authorization", ""),
                }
            )
            socket = web.WebSocketResponse(protocols=("stream-agents.v1",))
            await socket.prepare(request)
            await socket.close()
            return socket

        app = web.Application()
        app.router.add_get("/v1/dispatch", handler)
        server = TestServer(app)
        await server.start_server()
        try:
            yield f"http://{server.host}:{server.port}", seen
        finally:
            await server.close()

    async def test_the_token_goes_in_the_subprotocol_and_the_key_in_the_query(
        self, handshakes: tuple[str, list[dict[str, str]]]
    ):
        url, seen = handshakes
        backend = Backend(url=url, api_key="key", api_secret="shh")
        socket = Socket(backend.socket("/v1/dispatch"), backend.headers)

        await socket.connect()
        await socket.close()

        assert seen[0]["path"] == "/v1/dispatch"
        assert seen[0]["query"] == "api_key=key"
        offered = [name.strip() for name in seen[0]["protocol"].split(",")]
        assert offered[0] == "stream-agents.v1"
        assert offered[1].startswith("stream-auth.")
        claims = _verified(offered[1].removeprefix("stream-auth."), "shh")
        assert claims["kind"] == "server"

    async def test_a_noauth_socket_has_no_api_key(
        self, handshakes: tuple[str, list[dict[str, str]]]
    ):
        url, seen = handshakes
        backend = Backend(url=url, customer_id="acme")
        socket = Socket(backend.socket("/v1/dispatch"), backend.headers)

        await socket.connect()
        await socket.close()

        assert seen[0]["query"] == ""
        offered = [name.strip() for name in seen[0]["protocol"].split(",")]
        assert offered[0] == "stream-agents.v1"
        assert offered[1].startswith("stream-auth.")
