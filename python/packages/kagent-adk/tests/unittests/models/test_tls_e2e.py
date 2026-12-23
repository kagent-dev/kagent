"""End-to-end tests for ModelConfig TLS support.

This file contains E2E tests that verify TLS/SSL functionality with real HTTPS
servers and actual network connections. Tests are organized into two categories:

1. SSL Infrastructure Layer Tests (using create_ssl_context() directly):
   These tests verify SSL context creation and httpx client integration with
   real HTTPS servers. They test the SSL infrastructure layer, not BaseOpenAI
   integration. For unit tests of create_ssl_context() function logic, see
   test_ssl.py.

2. BaseOpenAI Integration Tests (using generate_content_async()):
   These tests verify the complete end-to-end flow through BaseOpenAI,
   including TLS configuration, httpx client setup, OpenAI SDK integration,
   and actual API calls via generate_content_async().
"""

import asyncio
import json
import logging
import ssl
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any

import httpx
import httpx2
import pytest
from anthropic import APIConnectionError
from google.adk.models.llm_request import LlmRequest
from google.adk.models.llm_response import LlmResponse
from google.adk.tools.mcp_tool import SseConnectionParams, StreamableHTTPConnectionParams
from google.genai.types import Content, Part

from kagent.adk.models._anthropic import FoundryAnthropic, KAgentAnthropicLlm
from kagent.adk.models._openai import BaseOpenAI
from kagent.adk.models._ssl import create_ssl_context
from kagent.adk.types import HttpMcpServerConfig, SseMcpServerConfig, _mcp_params

# Path to test certificates
CERT_DIR = Path(__file__).parent.parent.parent / "fixtures" / "certs"
SERVER_CERT = CERT_DIR / "server-cert.pem"
SERVER_KEY = CERT_DIR / "server-key.pem"


class MockLLMHandler(BaseHTTPRequestHandler):
    """Mock LLM server handler that returns OpenAI-compatible responses."""

    def log_message(self, format: str, *args: Any) -> None:
        """Suppress server logs during testing."""
        pass

    def do_POST(self) -> None:
        """Handle POST requests to /v1/chat/completions."""
        if self.path == "/v1/chat/completions":
            content_length = int(self.headers["Content-Length"])
            body = self.rfile.read(content_length)
            request_data = json.loads(body)

            # Return a mock OpenAI-compatible response
            response = {
                "id": "chatcmpl-test",
                "object": "chat.completion",
                "created": 1234567890,
                "model": request_data.get("model", "gpt-4"),
                "choices": [
                    {
                        "index": 0,
                        "message": {"role": "assistant", "content": "Hello from test server!"},
                        "finish_reason": "stop",
                    }
                ],
                "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
            }

            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(response).encode())
        else:
            self.send_response(404)
            self.end_headers()

    def do_GET(self) -> None:
        """Handle GET requests for health checks."""
        if self.path == "/health":
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.end_headers()
            self.wfile.write(b"OK")
        else:
            self.send_response(404)
            self.end_headers()


class TestHTTPSServer:
    """Context manager for running a test HTTPS server in a background thread.

    Uses port 0 by default to let the OS assign a free port, avoiding
    conflicts with other processes or parallel test runs.
    """

    def __init__(self, port: int = 0, use_ssl: bool = True):
        self.port = port
        self.use_ssl = use_ssl
        self.server: HTTPServer | None = None
        self.thread: threading.Thread | None = None

    def __enter__(self) -> "TestHTTPSServer":
        """Start the HTTPS server in a background thread."""
        try:
            self.server = HTTPServer(("localhost", self.port), MockLLMHandler)
        except OSError as e:
            raise RuntimeError(f"Failed to bind to port {self.port}. Error: {e}") from e

        # Update port to the actual bound port (important when using port 0)
        self.port = self.server.server_address[1]

        if self.use_ssl:
            # Configure SSL context for server
            ssl_context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            ssl_context.load_cert_chain(str(SERVER_CERT), str(SERVER_KEY))
            self.server.socket = ssl_context.wrap_socket(
                self.server.socket,
                server_side=True,
            )

        # Start server in background thread
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

        # Wait for server to be ready
        import time

        time.sleep(0.1)

        return self

    def __exit__(self, *args: Any) -> None:
        """Shutdown the HTTPS server."""
        if self.server:
            self.server.shutdown()
            self.server.server_close()
        if self.thread:
            self.thread.join(timeout=1.0)

    @property
    def url(self) -> str:
        """Get the base URL of the test server."""
        protocol = "https" if self.use_ssl else "http"
        return f"{protocol}://localhost:{self.port}"


# ssl context tests


@pytest.mark.asyncio
@pytest.mark.parametrize("model_cls", [KAgentAnthropicLlm, FoundryAnthropic])
@pytest.mark.parametrize(
    "tls_kwargs, trusted",
    [
        ({"tls_disable_verify": True}, True),
        ({"tls_disable_verify": False}, False),
    ],
    ids=["verification-disabled", "untrusted-ca"],
)
async def test_anthropic_tls_against_local_server(model_cls, tls_kwargs, trusted):
    with TestHTTPSServer() as server:
        llm = model_cls(
            model="claude-test",
            base_url=server.url,
            endpoint=server.url,
            deployment="claude-test",
            api_key_passthrough=True,
            **tls_kwargs,
        )
        llm.set_passthrough_key("test-key")
        async with llm._anthropic_client as client:
            client.max_retries = 0
            if trusted:
                assert await client.get(f"{server.url}/health", cast_to=str) == "OK"
            else:
                with pytest.raises(APIConnectionError):
                    await client.get(f"{server.url}/health", cast_to=str)


@pytest.mark.asyncio
async def test_e2e_with_self_signed_cert_fails_with_system_cas():
    """E2E test: Connection fails when the server's CA is not a system CA.

    This test verifies the SSL infrastructure layer (not BaseOpenAI integration):
    - Attempting to connect to a server with a self-signed certificate fails
      when the CA is not trusted
    - Tests create_ssl_context() with empty trust store and real HTTPS server

    Note: This tests SSL context creation and httpx client integration directly.
    For BaseOpenAI integration tests, see test_e2e_openai_generate_content_fails_without_custom_ca.
    """
    with TestHTTPSServer() as server:
        # Create SSL context with system CAs only (should fail verification)
        ssl_context = create_ssl_context(disable_verify=False)

        # Attempt to connect should fail with SSL verification error
        async with httpx.AsyncClient(verify=ssl_context) as client:
            with pytest.raises(httpx.ConnectError):
                await client.get(f"{server.url}/health")


@pytest.mark.asyncio
async def test_e2e_with_verification_disabled():
    """E2E test: Connect successfully with verification disabled.

    This test verifies the SSL infrastructure layer (not BaseOpenAI integration):
    1. Start test HTTPS server with self-signed certificate
    2. Create SSL context with verification disabled using create_ssl_context()
    3. Create httpx client with verification disabled
    4. Client connects successfully despite untrusted certificate
    5. Verify that False is returned (httpx special value for disabled verification)

    Note: This tests SSL context creation and httpx client integration directly.
    For BaseOpenAI integration tests, see test_e2e_openai_client_with_verification_disabled.
    """
    with TestHTTPSServer() as server:
        # Create SSL context with verification disabled
        ssl_context = create_ssl_context(disable_verify=True)

        # Verify that False is returned (httpx special value)
        assert ssl_context is False

        # Create httpx client with verification disabled
        async with httpx.AsyncClient(verify=False) as client:
            # Make request to test server - should succeed despite untrusted cert
            response = await client.get(f"{server.url}/health")

            # Verify response
            assert response.status_code == 200
            assert response.text == "OK"


@pytest.mark.asyncio
async def test_e2e_with_verification_disabled_logs_warning(caplog):
    """E2E test: Verify warning logs when verification is disabled."""
    with caplog.at_level(logging.WARNING):
        _ = create_ssl_context(disable_verify=True)

        # Verify warning was logged
        assert "SSL VERIFICATION DISABLED" in caplog.text
        assert "development/testing" in caplog.text.lower()


# baseopenai tests


@pytest.mark.asyncio
async def test_e2e_fails_with_untrusted_cert():
    """E2E test: generate_content_async() fails when the server's CA is not trusted.

    This test verifies the complete end-to-end flow including TLS verification:
    1. Start test HTTPS server with self-signed certificate
    2. Create BaseOpenAI model with verification enabled (system CAs only)
    3. Call generate_content_async() which should fail due to SSL verification
    4. Verify the error is properly handled
    """
    with TestHTTPSServer() as server:
        # Create OpenAI client with system CAs only (should fail verification)
        model = BaseOpenAI(
            model="gpt-4",
            api_key="test-key",
            base_url=f"{server.url}/v1",
            tls_disable_verify=False,
        )

        # Create a proper LlmRequest
        llm_request = LlmRequest(
            model="gpt-4",
            contents=[Content(role="user", parts=[Part.from_text(text="Hello, test!")])],
        )

        # Call generate_content_async() - should fail with SSL error
        responses = [resp async for resp in model.generate_content_async(llm_request, stream=False)]

        # Verify we got an error response
        assert len(responses) == 1
        assert isinstance(responses[0], LlmResponse)
        assert responses[0].error_code == "API_ERROR"
        assert responses[0].error_message is not None
        # The error message should indicate a connection/SSL failure
        # (exact format may vary, but should indicate the connection failed)
        error_msg_lower = responses[0].error_message.lower()
        assert any(
            keyword in error_msg_lower
            for keyword in [
                "ssl",
                "tls",
                "certificate",
                "verify",
                "handshake",
                "connect",
                "connection",
                "failed",
            ]
        )


@pytest.mark.skip(
    reason="We'll need to figure out how to properly verify the backward compatibility (all None) without being able to verify against api.openai.com (which the default client properly configures)"
)
@pytest.mark.asyncio
async def test_e2e_backward_compatibility_default_behavior():
    """E2E test: Backward compatibility - default behavior when no TLS config is provided.

    Before TLS support, clients used system CAs (default Python/httpx behavior).
    With tls_disable_verify unset, verification stays enabled with system CAs.
    """
    with TestHTTPSServer() as server:
        model = BaseOpenAI(
            model="gpt-4",
            api_key="test-key",
            base_url=f"{server.url}/v1",
            tls_disable_verify=None,  # Not set - defaults to False (verification enabled)
        )

        # Create a proper LlmRequest
        llm_request = LlmRequest(
            model="gpt-4",
            contents=[Content(role="user", parts=[Part.from_text(text="Hello, test!")])],
        )

        # Call generate_content_async() - should succeed with default behavior
        responses = [resp async for resp in model.generate_content_async(llm_request, stream=False)]

        # Verify we got a successful response
        assert len(responses) == 1
        assert isinstance(responses[0], LlmResponse)
        assert responses[0].content is not None
        assert len(responses[0].content.parts) > 0
        assert responses[0].content.parts[0].text == "Hello from test server!"


@pytest.mark.asyncio
async def test_e2e_openai_with_verification_disabled():
    """E2E test: OpenAI client with verification disabled.

    This test verifies that OpenAI client can connect to servers with
    untrusted certificates when verification is disabled.
    """
    with TestHTTPSServer() as server:
        # Create OpenAI client with verification disabled
        model = BaseOpenAI(
            model="gpt-4",
            api_key="test-key",
            base_url=f"{server.url}/v1",
            tls_disable_verify=True,
        )

        # Create a proper LlmRequest
        llm_request = LlmRequest(
            model="gpt-4",
            contents=[Content(role="user", parts=[Part.from_text(text="Hello, test!")])],
        )

        # Call generate_content_async() - should succeed despite untrusted cert
        responses = [resp async for resp in model.generate_content_async(llm_request, stream=False)]

        # Verify we got a successful response
        assert len(responses) == 1
        assert isinstance(responses[0], LlmResponse)
        assert responses[0].content is not None
        assert len(responses[0].content.parts) > 0
        assert responses[0].content.parts[0].text == "Hello from test server!"


@pytest.mark.asyncio
async def test_e2e_multiple_requests_with_connection_pooling():
    """E2E test: Verify connection pooling works with the SSL context.

    This test verifies the SSL infrastructure layer (not BaseOpenAI integration):
    - Multiple requests reuse the same connection pool and SSL context efficiently
    - Tests create_ssl_context() with real HTTPS server and connection reuse

    Note: This tests SSL context creation and httpx client integration directly.
    For BaseOpenAI integration tests, see tests that use generate_content_async().
    """
    with TestHTTPSServer() as server:
        # Disable verification so the self-signed test server is accepted
        ssl_context = create_ssl_context(disable_verify=True)

        # Create httpx client with connection pooling
        async with httpx.AsyncClient(verify=ssl_context) as client:
            # Make multiple requests
            responses = await asyncio.gather(
                client.get(f"{server.url}/health"),
                client.get(f"{server.url}/health"),
                client.get(f"{server.url}/health"),
            )

            # Verify all requests succeeded
            for response in responses:
                assert response.status_code == 200
                assert response.text == "OK"


if __name__ == "__main__":
    # Run tests with pytest
    pytest.main([__file__, "-v", "-s"])


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "config_cls, params_cls",
    [(HttpMcpServerConfig, StreamableHTTPConnectionParams), (SseMcpServerConfig, SseConnectionParams)],
    ids=["streamable-http", "sse"],
)
@pytest.mark.parametrize(
    "tls_kwargs, trusted",
    [
        ({"tls_insecure_skip_verify": True}, True),
        ({"tls_insecure_skip_verify": False}, False),
    ],
    ids=["verification-disabled", "untrusted-ca"],
)
async def test_mcp_tls_against_local_server(config_cls, params_cls, tls_kwargs, trusted):
    with TestHTTPSServer() as server:
        config = config_cls(params={"url": server.url, **tls_kwargs})
        params = _mcp_params(config.params, params_cls)
        async with params.httpx_client_factory(timeout=httpx2.Timeout(5)) as client:
            if trusted:
                response = await client.get(f"{server.url}/health")
                assert response.status_code == 200
                assert response.text == "OK"
            else:
                with pytest.raises(httpx2.ConnectError):
                    await client.get(f"{server.url}/health")
