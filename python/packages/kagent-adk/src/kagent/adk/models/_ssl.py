"""SSL/TLS utilities for configuring httpx clients."""

import logging
import ssl
from typing import Optional

import httpx

logger = logging.getLogger(__name__)


def create_ssl_context(disable_verify: bool) -> ssl.SSLContext | bool:
    """Create the httpx verify value for a TLS configuration.

    Args:
        disable_verify: If True, SSL verification is disabled (development/testing only).
            When True, a prominent warning is logged.

    Returns:
        - False if disable_verify=True (httpx special value to disable verification)
        - ssl.SSLContext that trusts the system CAs otherwise
    """
    if disable_verify:
        logger.warning(
            "\n"
            "=" * 60 + "\n"
            "⚠️  SSL VERIFICATION DISABLED ⚠️\n"
            "=" * 60 + "\n"
            "SSL certificate verification is disabled.\n"
            "This should ONLY be used in development/testing.\n"
            "Production deployments MUST use proper certificates.\n"
            "=" * 60
        )
        logger.info("TLS Mode: Disabled (disable_verify=True)")
        return False  # httpx accepts False to disable verification

    logger.info("TLS Mode: System CAs only (default)")
    return ssl.create_default_context()


class KAgentTLSMixin:
    """Mixin for model wrappers that accept kagent TLS configuration."""

    tls_disable_verify: Optional[bool] = None

    def _has_tls_config(self) -> bool:
        """Return True if the model has any TLS config."""
        return bool(self.tls_disable_verify)

    def _tls_verify(self) -> ssl.SSLContext | bool:
        """Return the SSL context for the model."""
        if not self._has_tls_config():
            return None
        return create_ssl_context(disable_verify=self.tls_disable_verify or False)

    def _tls_httpx_kwargs(self) -> dict[str, object]:
        """Return the HTTPX kwargs for the model."""
        verify = self._tls_verify()
        if verify is None:
            return {}
        return {"verify": verify}

    def _httpx_async_client_if_tls(self, client_cls=httpx.AsyncClient, **kwargs) -> httpx.AsyncClient | None:
        """
        Return the HTTPX client for the model. If no TLS config is present, return None.
        If client_cls is provided, use it to create the client. Otherwise, use httpx.AsyncClient.
        """
        tls_kwargs = self._tls_httpx_kwargs()
        if not tls_kwargs:
            return None
        return client_cls(**tls_kwargs, **kwargs)
