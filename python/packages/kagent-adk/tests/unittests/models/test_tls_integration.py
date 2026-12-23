"""Integration tests for TLS/SSL configuration workflows.

These tests verify that model clients read TLS settings from agent config
fields and pass the resulting SSL context to their HTTP clients.
"""

import os
import ssl
from unittest import mock

from kagent.adk.models._gemini import KAgentGeminiLlm
from kagent.adk.models._openai import OpenAI


def test_e2e_backward_compatibility_no_tls_config():
    """Test that agents work without TLS configuration (backward compatibility)."""
    # Simulate agent starting without TLS environment variables
    with mock.patch.dict(
        os.environ,
        {},
        clear=False,
    ):
        # Remove TLS env vars if they exist
        for key in ["TLS_VERIFY_DISABLED"]:
            os.environ.pop(key, None)

        # Create OpenAI client without TLS config
        openai_llm = OpenAI(model="gpt-3.5-turbo", type="openai", api_key="test-key")

        # Verify client is created successfully
        assert openai_llm is not None
        assert openai_llm.model == "gpt-3.5-turbo"


def test_e2e_openai_client_reads_config_based_tls():
    """Test OpenAI client reads TLS config from instance fields (agent config)."""
    with mock.patch("kagent.adk.models._ssl.create_ssl_context") as mock_create_ssl:
        with mock.patch("httpx.AsyncClient") as mock_httpx:
            with mock.patch("kagent.adk.models._openai.AsyncOpenAI"):
                mock_create_ssl.return_value = mock.MagicMock(spec=ssl.SSLContext)
                mock_httpx.return_value = mock.MagicMock()

                # Create OpenAI client with explicit TLS params (from agent config)
                openai_llm = OpenAI(
                    model="gpt-3.5-turbo",
                    type="openai",
                    api_key="test-key",
                    tls_disable_verify=True,
                )

                # Trigger client creation
                _ = openai_llm._client

                # Verify config-based TLS fields were read (not environment variables)
                mock_create_ssl.assert_called_once()
                call_kwargs = mock_create_ssl.call_args[1]
                assert call_kwargs == {"disable_verify": True}


def test_e2e_gemini_sets_httpx_and_aiohttp_tls_options():
    """Test Gemini config passes TLS context for both GenAI async transports."""
    with mock.patch("kagent.adk.models._ssl.create_ssl_context") as mock_create_ssl:
        ssl_context = mock.MagicMock(spec=ssl.SSLContext)
        mock_create_ssl.return_value = ssl_context

        gemini_llm = KAgentGeminiLlm(
            model="gemini-2.5-flash",
            type="gemini",
            tls_disable_verify=True,
        )

        http_options = gemini_llm._http_options()

        assert http_options.client_args == {"verify": ssl_context}
        assert http_options.async_client_args == {"verify": ssl_context, "ssl": ssl_context}


def test_e2e_litellm_with_tls():
    """Test complete flow: LiteLLM base URL + TLS configuration."""
    with mock.patch("kagent.adk.models._ssl.create_ssl_context") as mock_create_ssl:
        with mock.patch("kagent.adk.models._openai.DefaultAsyncHttpxClient") as mock_httpx:
            with mock.patch("kagent.adk.models._openai.AsyncOpenAI") as mock_openai:
                mock_ssl_context = mock.MagicMock(spec=ssl.SSLContext)
                mock_create_ssl.return_value = mock_ssl_context
                mock_httpx_instance = mock.MagicMock()
                mock_httpx.return_value = mock_httpx_instance

                # Create OpenAI client pointing to LiteLLM with TLS
                openai_llm = OpenAI(
                    model="gpt-3.5-turbo",
                    type="openai",
                    api_key="test-key",
                    base_url="https://litellm.internal.corp:8080",
                    tls_disable_verify=True,
                )

                # Trigger client creation
                _ = openai_llm._client

                # Verify complete integration:
                # 1. SSL context created with verification disabled
                mock_create_ssl.assert_called_once_with(disable_verify=True)

                # 2. httpx client created with SSL context
                mock_httpx.assert_called_once()
                httpx_kwargs = mock_httpx.call_args[1]
                assert httpx_kwargs["verify"] is mock_ssl_context

                # 3. AsyncOpenAI created with custom http_client and base_url
                mock_openai.assert_called_once()
                openai_kwargs = mock_openai.call_args[1]
                assert openai_kwargs["http_client"] is mock_httpx_instance
                assert openai_kwargs["base_url"] == "https://litellm.internal.corp:8080"
