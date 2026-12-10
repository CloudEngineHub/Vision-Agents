import base64
import hashlib
import hmac
import json
import os
import re
import time
from dataclasses import dataclass, field, replace
from typing import Optional, Sequence, Union
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

from ._errors import raise_refusal
from ._generated import AuthenticatedClient

URL_ENV = "STREAM_ACCELERATION_URL"
# Holds this client to the hosted router in one region, such as us-east4.
REGION_ENV = "STREAM_ACCELERATION_REGION"
APP_ENV = "STREAM_ACCELERATION_APP_ID"
ORGANIZATION_ENV = "STREAM_ACCELERATION_ORGANIZATION_ID"
CUSTOMER_ENV = "STREAM_ACCELERATION_CUSTOMER_ID"
API_KEY_ENV = "STREAM_API_KEY"
API_SECRET_ENV = "STREAM_API_SECRET"
AUTHENTICATE_ENV = "STREAM_ACCELERATION_AUTHENTICATE"

API_KEY_PARAM = "api_key"
WS_PROTOCOL = "stream-agents.v1"
WS_AUTH_PROTOCOL_PREFIX = "stream-auth."

# Which client a request came from, which the router's audit log records as the change's
# source.
CLIENT_HEADER = "X-Stream-Client"
CLIENT_SDK = "sdk"

# The rule the router holds usage categories to. A team is a category of its own,
# team:<name>, which is why its name is shorter and has no ':'.
TEAM_PREFIX = "team:"
MAX_CATEGORIES = 10
_CATEGORY = re.compile(r"[A-Za-z0-9_.:-]{1,64}")
_TEAM = re.compile(r"[A-Za-z0-9_.-]{1,59}")
# Stream's hosted router in the nearest healthy region, which is where a client goes when
# nothing says otherwise.
DEFAULT_URL = "https://accelerate.gcp.stream-io-api.com"

# How long a token minted here lasts. Short, because it is minted per request and a stolen
# one should stop working sooner than the credential behind it.
TOKEN_VALIDITY_SECONDS = 60 * 60

# The shape of a region name, such as us-east4 or europe-west4. Only the shape is checked:
# which regions are served is the hosted router's to say, so offering another needs no
# release of this plugin.
_REGION = re.compile(r"[a-z]+-[a-z]+[0-9]+")
_REGION_PREFIX = "https://accelerate-"
_REGION_SUFFIX = ".gcp.stream-io-api.com"


def region_url(name: str) -> str:
    """The hosted router held to one region.

    Requests to it are served there and nowhere else, even when that region is full or down.
    """
    if not _REGION.fullmatch(name):
        raise ValueError(f"{name!r} is not a region, such as us-east4")
    return _REGION_PREFIX + name + _REGION_SUFFIX


def check_team(team: str) -> str:
    """The team, or ValueError naming why the router would refuse it."""
    if not isinstance(team, str) or not _TEAM.fullmatch(team):
        raise ValueError(
            f"team {team!r} is not 1 to 59 characters of A-Z, a-z, 0-9, _ . and -"
        )
    return team


def check_category(category: str) -> str:
    """The usage category, or ValueError naming why the router would refuse it."""
    if not isinstance(category, str) or not _CATEGORY.fullmatch(category):
        raise ValueError(
            f"usage category {category!r} is not 1 to 64 characters of "
            "A-Z, a-z, 0-9, _ . : and -"
        )
    if category[: len(TEAM_PREFIX)].lower() == TEAM_PREFIX:
        raise ValueError(
            f"usage category {category!r} names a team: use team= for a team"
        )
    return category


def checked_categories(
    team: Optional[str], categories: Sequence[str]
) -> tuple[str, ...]:
    """The categories each once and sorted, or ValueError naming the entry the router would refuse."""
    if isinstance(categories, str):
        raise ValueError(
            f"usage_categories is a list of categories, not the one string {categories!r}"
        )
    kept = tuple(sorted({check_category(category) for category in categories}))
    if team is not None:
        check_team(team)
    if len(kept) + (team is not None) > MAX_CATEGORIES:
        raise ValueError(
            f"at most {MAX_CATEGORIES} usage categories, the team included; "
            f"these are {len(kept) + (team is not None)}"
        )
    return kept


def _hosted(url: str) -> bool:
    """Whether url is the hosted router, nearest or in some region."""
    if url == DEFAULT_URL:
        return True
    if not url.startswith(_REGION_PREFIX) or not url.endswith(_REGION_SUFFIX):
        return False
    name = url[len(_REGION_PREFIX) : -len(_REGION_SUFFIX)]
    return bool(_REGION.fullmatch(name))


@dataclass
class Backend:
    """Where the acceleration router is, and who is calling it."""

    url: Optional[str] = None
    customer_id: Optional[str] = None
    api_key: Optional[str] = None
    api_secret: Optional[str] = None
    token: str = ""
    user_id: str = ""
    authenticate: Optional[bool] = None
    user: dict[str, object] = field(default_factory=dict)
    acting_for: str = ""
    region: Optional[str] = None
    team: Optional[str] = None
    usage_categories: Sequence[str] = ()
    app_id: Optional[str] = None
    organization_id: Optional[str] = None

    def __post_init__(self):
        self.team = self.team or None
        self.usage_categories = checked_categories(self.team, self.usage_categories)
        if self.token and (self.team or self.usage_categories):
            raise ValueError(
                "a token handed in carries the team and usage categories it was signed "
                "with; mint it with create_user_token(..., team=..., usage_categories=...)"
            )
        if self.url and self.region and self.url.rstrip("/") != region_url(self.region):
            raise ValueError("pass a url or a region, not both")
        if not self.url and not self.region:
            self.url = os.environ.get(URL_ENV) or None
        if not self.url and not self.region:
            self.region = os.environ.get(REGION_ENV) or None
        if not self.url and self.region:
            self.url = region_url(self.region)
        self.url = (self.url or DEFAULT_URL).rstrip("/")

        resolved_app = (
            self.app_id
            or self.customer_id
            or os.environ.get(APP_ENV, "")
            or os.environ.get(CUSTOMER_ENV, "")
        )
        self.app_id = resolved_app
        self.customer_id = resolved_app
        self.organization_id = self.organization_id or os.environ.get(
            ORGANIZATION_ENV, ""
        )

        key_unread = self.api_key is None and bool(self.app_id)
        if self.api_key is None:
            self.api_key = "" if self.app_id else os.environ.get(API_KEY_ENV, "")
        if self.api_secret is None:
            self.api_secret = (
                ""
                if (self.token or not self.api_key)
                else os.environ.get(API_SECRET_ENV, "")
            )
        if self.authenticate is None:
            self.authenticate = _flag(os.environ.get(AUTHENTICATE_ENV)) or _hosted(
                self.url
            )

        if self.user and not self.user_id:
            self.user_id = str(self.user.get("id", ""))

        if self.authenticate and not self.api_key:
            if key_unread and os.environ.get(API_KEY_ENV):
                raise ValueError(
                    f"{API_KEY_ENV} is not read when an app id is set: pass api_key"
                )
            raise ValueError(
                f"{API_KEY_ENV} is not set: pass api_key or set the {API_KEY_ENV} "
                "environment variable"
            )
        if not self.api_key and not self.app_id:
            raise ValueError(
                f"who is calling is not set; pass app_id/customer_id or set {APP_ENV} "
                "for a local noauth router, or api_key with either api_secret or token"
            )
        if self.api_key and not self.api_secret and not self.token:
            raise ValueError(
                f"{API_SECRET_ENV} is not set: pass api_secret or set the "
                f"{API_SECRET_ENV} environment variable, or pass a token minted with "
                "api_key"
            )
        if self.api_key and self.token and self.acting_for:
            raise ValueError(
                "a token handed in is sent as it is, so it cannot act for another user; "
                "mint the token for that user with create_user_token, or hold the secret "
                "and leave token off"
            )

    @property
    def server_side(self) -> bool:
        """Whether this speaks for a process the customer runs rather than for a device."""
        return bool(self.api_secret) or (not self.api_key and bool(self.app_id))

    def as_user(self, user: Union[str, dict[str, object]], token: str) -> "Backend":
        """A backend acting for one end user, holding the token that proves it."""
        named: dict[str, object] = {"id": user} if isinstance(user, str) else dict(user)
        if not named.get("id"):
            raise ValueError("a user needs an id")
        if not token:
            raise ValueError(f"there is no token for {named['id']} to hold")

        return Backend(
            url=self.url,
            app_id=self.app_id,
            organization_id=self.organization_id,
            customer_id=self.customer_id,
            api_key=self.api_key,
            api_secret="",
            token=token,
            user_id=str(named["id"]),
            authenticate=self.authenticate,
            user=named,
        )

    @property
    def headers(self) -> dict[str, str]:
        """What every request to the router carries: Authorization: Bearer <jwt> and X-Stream-Client."""
        return {
            "Authorization": f"Bearer {self._request_token()}",
            CLIENT_HEADER: CLIENT_SDK,
        }

    def _category_claims(self) -> dict[str, object]:
        """The team and categories as claims on a token signed here."""
        return category_claims(self.team, self.usage_categories)

    def user_token(
        self,
        user_id: str,
        team: Optional[str] = None,
        usage_categories: Sequence[str] = (),
        validity_seconds: int = TOKEN_VALIDITY_SECONDS,
    ) -> str:
        """A token for one end user to hold, naming their team and usage categories."""
        if not self.api_secret:
            raise ValueError(
                "a user token is signed with the app's secret, which only a backend holds"
            )
        if not user_id:
            raise ValueError("a user token needs the user's id")
        if validity_seconds <= 0:
            raise ValueError("a user token has to be valid for some seconds")
        team = team or None
        categories = checked_categories(team, usage_categories)
        return _sign(
            {
                "kind": "authenticated",
                "user_id": user_id,
                **category_claims(team, categories),
            },
            self.api_secret,
            validity_seconds,
        )

    @property
    def params(self) -> dict[str, str]:
        """Query parameters attached to every request and socket."""
        return {API_KEY_PARAM: str(self.api_key)} if self.api_key else {}

    def _request_token(self) -> str:
        """The JWT placed in Authorization: Bearer <jwt> (HTTP) and Sec-WebSocket-Protocol (WS)."""
        if not self.api_key:
            claims: dict[str, object] = {
                "app_id": str(self.app_id),
                **self._category_claims(),
            }
            if self.organization_id:
                claims["organization_id"] = str(self.organization_id)
            claims.update(self._user_claims())
            return _unsigned(claims)

        if self.token:
            return self.token

        claims = {**self._user_claims(), **self._category_claims()}
        return _sign(claims, str(self.api_secret))

    def _user_claims(self) -> dict[str, object]:
        """The kind and user a request is made as: the app acting for a user is a server
        naming the user, a backend built for a user is that user, and neither is the app."""
        if self.acting_for:
            return {"kind": "server", "user_id": self.acting_for}
        if self.user_id:
            return {"kind": "authenticated", "user_id": self.user_id}
        return {"kind": "server"}

    def client(self) -> AuthenticatedClient:
        """An HTTP client for the generated API, carrying Authorization: Bearer <jwt> and ?api_key=."""
        httpx_args: dict[str, object] = {"event_hooks": {"response": [raise_refusal]}}
        if self.api_key:
            httpx_args["params"] = {API_KEY_PARAM: str(self.api_key)}
        return AuthenticatedClient(
            base_url=str(self.url),
            token=self._request_token(),
            auth_header_name="Authorization",
            prefix="Bearer",
            headers={CLIENT_HEADER: CLIENT_SDK},
            httpx_args=httpx_args,
        )

    def socket(self, path: str) -> str:
        """The WebSocket URL for a path on the router, including ?api_key= when using an API key."""
        base = str(self.url)
        if base.startswith("https://"):
            raw = "wss://" + base[len("https://") :] + path
        elif base.startswith("http://"):
            raw = "ws://" + base[len("http://") :] + path
        else:
            raw = base + path
        if self.api_key:
            parts = urlsplit(raw)
            query = dict(parse_qsl(parts.query, keep_blank_values=True))
            query[API_KEY_PARAM] = str(self.api_key)
            return urlunsplit(
                (
                    parts.scheme,
                    parts.netloc,
                    parts.path,
                    urlencode(query),
                    parts.fragment,
                )
            )
        return raw

    def stream_credentials(self) -> Optional[dict[str, object]]:
        """What Stream's own chat and video clients need to connect, or None."""
        if not self.api_key or not self.user_id:
            return None

        user = self.user or {"id": self.user_id}
        if self.token:
            return {"api_key": self.api_key, "user": user, "token": self.token}
        if not self.api_secret:
            return None
        return {
            "api_key": self.api_key,
            "user": user,
            "token": _sign(
                {"user_id": self.user_id, **self._category_claims()},
                str(self.api_secret),
            ),
        }


def acting_for(backend: Backend, user_id: str) -> Backend:
    """A copy of ``backend`` acting for ``user_id``, or for nobody when it is empty."""
    return replace(backend, user_id="", user={}, acting_for=user_id)


def category_claims(
    team: Optional[str], categories: Sequence[str]
) -> dict[str, object]:
    """The ``team`` and ``usage_categories`` claims, each only when there is one."""
    claims: dict[str, object] = {}
    if team:
        claims["team"] = team
    if categories:
        claims["usage_categories"] = list(categories)
    return claims


def _unsigned(claims: dict[str, object]) -> str:
    """Build an unsigned noauth JWT with alg unset ({"typ":"JWT"}) and empty signature."""
    header = _b64(json.dumps({"typ": "JWT"}, separators=(",", ":")).encode())
    payload = _b64(json.dumps(claims, separators=(",", ":")).encode())
    return f"{header}.{payload}."


def _sign(
    claims: dict[str, object],
    secret: str,
    validity_seconds: int = TOKEN_VALIDITY_SECONDS,
) -> str:
    """Sign an HS256 JWT with the shared API secret."""
    if not secret:
        raise ValueError("a token cannot be signed without a secret")

    issued = int(time.time())
    payload = {"iat": issued, "exp": issued + validity_seconds, **claims}

    signing = (
        _b64(json.dumps({"alg": "HS256", "typ": "JWT"}, separators=(",", ":")).encode())
        + "."
        + _b64(json.dumps(payload, separators=(",", ":")).encode())
    )
    mac = hmac.new(secret.encode(), signing.encode(), hashlib.sha256).digest()
    return signing + "." + _b64(mac)


def _b64(raw: bytes) -> str:
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()


def _flag(value: Optional[str]) -> bool:
    """Read a variable written as a flag, the way the Go and JS clients read the same one."""
    return value is not None and value.lower() in ("1", "true", "yes", "on")
