"""One connection profile for both Octo and legacy MCP launchers."""

import logging
import os
from collections.abc import Mapping
from dataclasses import dataclass, field

VERSION = "1.1.1"
DISPLAY_NAME = "业问 Octo MCP Server · 秒针"
DEFAULT_BASE_URL = "http://localhost:8080/api/v1"
_OCTO = "OCTO_MCP_"
_LEGACY = "WEKNORA_"
_KEYS = ("BASE_URL", "API_KEY", "CHAT_TIMEOUT", "API_TIMEOUT", "VERIFY_SSL")


@dataclass(frozen=True)
class Connection:
    prefix: str
    base_url: str = field(repr=False)
    api_key: str = field(repr=False)
    chat_timeout: int
    api_timeout: int
    verify_ssl: bool


def read_connection(env: Mapping[str, str] | None = None) -> Connection:
    """Use a single prefix even if only part of a profile is configured.

    Changing the Octo destination must not reuse the key or TLS preferences
    from a legacy deployment. Explicit empty values also select that profile.
    """
    if env is None:
        env = os.environ
    prefix = _OCTO
    if not any(_OCTO + key in env for key in _KEYS) and any(
        _LEGACY + key in env for key in _KEYS
    ):
        prefix = _LEGACY

    def timeout(key: str) -> int:
        try:
            return int(env.get(prefix + key, "300"))
        except ValueError:
            logging.getLogger(__name__).warning(
                "%s is not a valid integer, falling back to 300s.", prefix + key
            )
            return 300

    return Connection(
        prefix=prefix,
        base_url=env.get(prefix + "BASE_URL", DEFAULT_BASE_URL),
        api_key=env.get(prefix + "API_KEY", ""),
        chat_timeout=timeout("CHAT_TIMEOUT"),
        api_timeout=timeout("API_TIMEOUT"),
        verify_ssl=env.get(prefix + "VERIFY_SSL", "true").lower() != "false",
    )
