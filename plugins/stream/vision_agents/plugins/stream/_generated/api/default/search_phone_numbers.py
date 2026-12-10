from http import HTTPStatus
from typing import Any

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_response import ErrorResponse
from ...models.number_search_result import NumberSearchResult
from ...models.phone_capability import PhoneCapability
from ...models.phone_number_type import PhoneNumberType
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    limit: int | Unset = 10,
    vendor: str | Unset = UNSET,
    country: str,
    area_code: str | Unset = UNSET,
    contains: str | Unset = UNSET,
    prefix: str | Unset = UNSET,
    locality: str | Unset = UNSET,
    administrative_area: str | Unset = UNSET,
    number_type: PhoneNumberType | Unset = UNSET,
    features: list[PhoneCapability] | Unset = UNSET,
) -> dict[str, Any]:

    params: dict[str, Any] = {}

    params["limit"] = limit

    params["vendor"] = vendor

    params["country"] = country

    params["area_code"] = area_code

    params["contains"] = contains

    params["prefix"] = prefix

    params["locality"] = locality

    params["administrative_area"] = administrative_area

    json_number_type: str | Unset = UNSET
    if not isinstance(number_type, Unset):
        json_number_type = number_type.value

    params["number_type"] = json_number_type

    json_features: list[str] | Unset = UNSET
    if not isinstance(features, Unset):
        json_features = []
        for features_item_data in features:
            features_item = features_item_data.value
            json_features.append(features_item)

    params["features"] = json_features

    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/v1/phone/numbers/available",
        "params": params,
    }

    return _kwargs


def _parse_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> ErrorResponse | NumberSearchResult | None:
    if response.status_code == 200:
        response_200 = NumberSearchResult.from_dict(response.json())

        return response_200

    if response.status_code == 400:
        response_400 = ErrorResponse.from_dict(response.json())

        return response_400

    if response.status_code == 401:
        response_401 = ErrorResponse.from_dict(response.json())

        return response_401

    if response.status_code == 402:
        response_402 = ErrorResponse.from_dict(response.json())

        return response_402

    if response.status_code == 403:
        response_403 = ErrorResponse.from_dict(response.json())

        return response_403

    if response.status_code == 500:
        response_500 = ErrorResponse.from_dict(response.json())

        return response_500

    if response.status_code == 503:
        response_503 = ErrorResponse.from_dict(response.json())

        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(
    *, client: AuthenticatedClient | Client, response: httpx.Response
) -> Response[ErrorResponse | NumberSearchResult]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = 10,
    vendor: str | Unset = UNSET,
    country: str,
    area_code: str | Unset = UNSET,
    contains: str | Unset = UNSET,
    prefix: str | Unset = UNSET,
    locality: str | Unset = UNSET,
    administrative_area: str | Unset = UNSET,
    number_type: PhoneNumberType | Unset = UNSET,
    features: list[PhoneCapability] | Unset = UNSET,
) -> Response[ErrorResponse | NumberSearchResult]:
    """Search phone numbers

     Searches the phone numbers that the vendors sell. If you set vendor, the router searches only that
    vendor. Otherwise, the router searches all vendors that have credentials, and the cheapest number is
    first. In a search of all vendors, skipped has each vendor that cannot apply a filter or that
    failed. A client device cannot call it.

    Args:
        limit (int | Unset):  Default: 10.
        vendor (str | Unset): The vendor to search. By default, the router searches all vendors
            that have credentials.
        country (str): The ISO 3166-1 alpha-2 code of the country. Available countries: "US",
            "CA".
        area_code (str | Unset):
        contains (str | Unset): Digits that the number must contain at any position.
        prefix (str | Unset): Digits that the number must start with, after the country calling
            code.
        locality (str | Unset): A city, a region or a rate center.
        administrative_area (str | Unset): A US state or a Canadian province.
        number_type (PhoneNumberType | Unset): The type of a phone number.
        features (list[PhoneCapability] | Unset): The capabilities that each number must have. To
            set more than one, repeat the parameter. Each number always has voice.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | NumberSearchResult]
    """

    kwargs = _get_kwargs(
        limit=limit,
        vendor=vendor,
        country=country,
        area_code=area_code,
        contains=contains,
        prefix=prefix,
        locality=locality,
        administrative_area=administrative_area,
        number_type=number_type,
        features=features,
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


def sync(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = 10,
    vendor: str | Unset = UNSET,
    country: str,
    area_code: str | Unset = UNSET,
    contains: str | Unset = UNSET,
    prefix: str | Unset = UNSET,
    locality: str | Unset = UNSET,
    administrative_area: str | Unset = UNSET,
    number_type: PhoneNumberType | Unset = UNSET,
    features: list[PhoneCapability] | Unset = UNSET,
) -> ErrorResponse | NumberSearchResult | None:
    """Search phone numbers

     Searches the phone numbers that the vendors sell. If you set vendor, the router searches only that
    vendor. Otherwise, the router searches all vendors that have credentials, and the cheapest number is
    first. In a search of all vendors, skipped has each vendor that cannot apply a filter or that
    failed. A client device cannot call it.

    Args:
        limit (int | Unset):  Default: 10.
        vendor (str | Unset): The vendor to search. By default, the router searches all vendors
            that have credentials.
        country (str): The ISO 3166-1 alpha-2 code of the country. Available countries: "US",
            "CA".
        area_code (str | Unset):
        contains (str | Unset): Digits that the number must contain at any position.
        prefix (str | Unset): Digits that the number must start with, after the country calling
            code.
        locality (str | Unset): A city, a region or a rate center.
        administrative_area (str | Unset): A US state or a Canadian province.
        number_type (PhoneNumberType | Unset): The type of a phone number.
        features (list[PhoneCapability] | Unset): The capabilities that each number must have. To
            set more than one, repeat the parameter. Each number always has voice.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | NumberSearchResult
    """

    return sync_detailed(
        client=client,
        limit=limit,
        vendor=vendor,
        country=country,
        area_code=area_code,
        contains=contains,
        prefix=prefix,
        locality=locality,
        administrative_area=administrative_area,
        number_type=number_type,
        features=features,
    ).parsed


async def asyncio_detailed(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = 10,
    vendor: str | Unset = UNSET,
    country: str,
    area_code: str | Unset = UNSET,
    contains: str | Unset = UNSET,
    prefix: str | Unset = UNSET,
    locality: str | Unset = UNSET,
    administrative_area: str | Unset = UNSET,
    number_type: PhoneNumberType | Unset = UNSET,
    features: list[PhoneCapability] | Unset = UNSET,
) -> Response[ErrorResponse | NumberSearchResult]:
    """Search phone numbers

     Searches the phone numbers that the vendors sell. If you set vendor, the router searches only that
    vendor. Otherwise, the router searches all vendors that have credentials, and the cheapest number is
    first. In a search of all vendors, skipped has each vendor that cannot apply a filter or that
    failed. A client device cannot call it.

    Args:
        limit (int | Unset):  Default: 10.
        vendor (str | Unset): The vendor to search. By default, the router searches all vendors
            that have credentials.
        country (str): The ISO 3166-1 alpha-2 code of the country. Available countries: "US",
            "CA".
        area_code (str | Unset):
        contains (str | Unset): Digits that the number must contain at any position.
        prefix (str | Unset): Digits that the number must start with, after the country calling
            code.
        locality (str | Unset): A city, a region or a rate center.
        administrative_area (str | Unset): A US state or a Canadian province.
        number_type (PhoneNumberType | Unset): The type of a phone number.
        features (list[PhoneCapability] | Unset): The capabilities that each number must have. To
            set more than one, repeat the parameter. Each number always has voice.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorResponse | NumberSearchResult]
    """

    kwargs = _get_kwargs(
        limit=limit,
        vendor=vendor,
        country=country,
        area_code=area_code,
        contains=contains,
        prefix=prefix,
        locality=locality,
        administrative_area=administrative_area,
        number_type=number_type,
        features=features,
    )

    response = await client.get_async_httpx_client().request(**kwargs)

    return _build_response(client=client, response=response)


async def asyncio(
    *,
    client: AuthenticatedClient | Client,
    limit: int | Unset = 10,
    vendor: str | Unset = UNSET,
    country: str,
    area_code: str | Unset = UNSET,
    contains: str | Unset = UNSET,
    prefix: str | Unset = UNSET,
    locality: str | Unset = UNSET,
    administrative_area: str | Unset = UNSET,
    number_type: PhoneNumberType | Unset = UNSET,
    features: list[PhoneCapability] | Unset = UNSET,
) -> ErrorResponse | NumberSearchResult | None:
    """Search phone numbers

     Searches the phone numbers that the vendors sell. If you set vendor, the router searches only that
    vendor. Otherwise, the router searches all vendors that have credentials, and the cheapest number is
    first. In a search of all vendors, skipped has each vendor that cannot apply a filter or that
    failed. A client device cannot call it.

    Args:
        limit (int | Unset):  Default: 10.
        vendor (str | Unset): The vendor to search. By default, the router searches all vendors
            that have credentials.
        country (str): The ISO 3166-1 alpha-2 code of the country. Available countries: "US",
            "CA".
        area_code (str | Unset):
        contains (str | Unset): Digits that the number must contain at any position.
        prefix (str | Unset): Digits that the number must start with, after the country calling
            code.
        locality (str | Unset): A city, a region or a rate center.
        administrative_area (str | Unset): A US state or a Canadian province.
        number_type (PhoneNumberType | Unset): The type of a phone number.
        features (list[PhoneCapability] | Unset): The capabilities that each number must have. To
            set more than one, repeat the parameter. Each number always has voice.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorResponse | NumberSearchResult
    """

    return (
        await asyncio_detailed(
            client=client,
            limit=limit,
            vendor=vendor,
            country=country,
            area_code=area_code,
            contains=contains,
            prefix=prefix,
            locality=locality,
            administrative_area=administrative_area,
            number_type=number_type,
            features=features,
        )
    ).parsed
