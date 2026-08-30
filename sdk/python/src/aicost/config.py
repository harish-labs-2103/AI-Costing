"""SDK configuration.

Read once at ``aicost.init()``. Nothing in this package reads the environment
at the point of use: a missing endpoint discovered lazily inside a request path
is a customer-visible failure in code that had nothing to do with cost.
"""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from typing import Dict, Optional

DEFAULT_ENDPOINT = "http://localhost:8080"
DEFAULT_QUEUE_SIZE = 10_000
DEFAULT_EXPORT_TIMEOUT_MS = 10_000
DEFAULT_SCHEDULE_DELAY_MS = 2_000


class ConfigError(ValueError):
    """Raised for a configuration that cannot work."""


@dataclass
class Config:
    """Everything the SDK needs to run."""

    endpoint: str = DEFAULT_ENDPOINT
    api_key: str = ""
    service_name: str = "unknown_service"
    environment: str = "development"

    # tenant_id is optional and mostly ignored: the server takes the tenant
    # from the API key, never from the payload. It is accepted so that
    # self-hosted deployments can label spans locally, and it is documented as
    # non-authoritative so nobody builds isolation on top of it.
    tenant_id: str = ""

    # Redaction mode: metadata | hashed | full. See aicost.redaction.
    redaction_mode: str = "metadata"

    queue_size: int = DEFAULT_QUEUE_SIZE
    schedule_delay_ms: int = DEFAULT_SCHEDULE_DELAY_MS
    export_timeout_ms: int = DEFAULT_EXPORT_TIMEOUT_MS

    # disabled turns the SDK into a no-op without removing the calls. Customers
    # need a kill switch that does not require a code change and a deploy.
    disabled: bool = False

    labels: Dict[str, str] = field(default_factory=dict)

    @classmethod
    def from_env(cls, **overrides: object) -> "Config":
        """Build from environment variables, with explicit overrides winning."""
        cfg = cls(
            endpoint=os.getenv("AICOST_ENDPOINT", DEFAULT_ENDPOINT),
            api_key=os.getenv("AICOST_API_KEY", ""),
            service_name=os.getenv("OTEL_SERVICE_NAME", "") or os.getenv("AICOST_SERVICE_NAME", "unknown_service"),
            environment=os.getenv("AICOST_ENVIRONMENT", "development"),
            tenant_id=os.getenv("AICOST_TENANT_ID", ""),
            redaction_mode=os.getenv("AICOST_REDACTION_MODE", "metadata"),
            queue_size=_int_env("AICOST_QUEUE_SIZE", DEFAULT_QUEUE_SIZE),
            schedule_delay_ms=_int_env("AICOST_SCHEDULE_DELAY_MS", DEFAULT_SCHEDULE_DELAY_MS),
            export_timeout_ms=_int_env("AICOST_EXPORT_TIMEOUT_MS", DEFAULT_EXPORT_TIMEOUT_MS),
            disabled=_bool_env("AICOST_DISABLED", False),
        )
        for key, value in overrides.items():
            if value is None:
                continue
            if not hasattr(cfg, key):
                raise ConfigError(f"unknown configuration option {key!r}")
            setattr(cfg, key, value)
        cfg.validate()
        return cfg

    def validate(self) -> None:
        if self.disabled:
            return
        if not self.endpoint:
            raise ConfigError("endpoint is required; set AICOST_ENDPOINT or pass endpoint=")
        if self.redaction_mode not in ("metadata", "hashed", "full"):
            raise ConfigError(
                f"redaction_mode must be metadata, hashed or full, got {self.redaction_mode!r}"
            )
        if self.queue_size <= 0:
            raise ConfigError("queue_size must be positive")

    @property
    def traces_endpoint(self) -> str:
        """The OTLP traces URL."""
        base = self.endpoint.rstrip("/")
        if base.endswith("/v1/traces"):
            return base
        return f"{base}/v1/traces"

    def headers(self) -> Dict[str, str]:
        if not self.api_key:
            return {}
        return {"Authorization": f"Bearer {self.api_key}"}


def _int_env(name: str, default: int) -> int:
    raw: Optional[str] = os.getenv(name)
    if not raw:
        return default
    try:
        return int(raw)
    except ValueError as exc:
        raise ConfigError(f"{name} must be an integer, got {raw!r}") from exc


def _bool_env(name: str, default: bool) -> bool:
    raw = os.getenv(name)
    if raw is None:
        return default
    return raw.strip().lower() in ("1", "true", "yes", "on")
