"""Unit tests for SSL/TLS context creation.

These tests verify the create_ssl_context() function behavior in isolation:
- Function logic and return values
- Logging behavior
"""

import logging
import ssl

from kagent.adk.models._ssl import create_ssl_context


def test_ssl_context_verification_disabled():
    """Test SSL context with verification disabled returns False."""
    ssl_context = create_ssl_context(disable_verify=True)
    assert ssl_context is False


def test_ssl_context_with_system_cas_only():
    """Test SSL context with system CAs only."""
    ctx = create_ssl_context(disable_verify=False)
    assert isinstance(ctx, ssl.SSLContext)
    assert ctx.check_hostname is True
    assert ctx.verify_mode == ssl.CERT_REQUIRED


def test_ssl_context_disabled_logs_warning(caplog):
    """Test that disabling SSL verification logs a prominent warning."""
    with caplog.at_level(logging.WARNING):
        ssl_context = create_ssl_context(disable_verify=True)
        assert ssl_context is False
        assert "SSL VERIFICATION DISABLED" in caplog.text
        assert "development/testing" in caplog.text.lower()
