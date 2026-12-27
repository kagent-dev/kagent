"""Tests for KAgentBedrockLlm."""

import json
from unittest import mock
from unittest.mock import MagicMock

import pytest
from google.genai import types

from kagent.adk.models._bedrock import (
    _EMPTY_TOOL_RESULT_TEXT,
    KAgentBedrockLlm,
    _cache_point_block,
    _convert_content_to_converse_messages,
    _convert_tools_to_converse,
    _extract_tool_result_content,
    _get_bedrock_client,
    _sanitize_tool_name,
)
from kagent.adk.types import ModelConfig


class TestSanitizeToolName:
    def test_valid_name_unchanged(self):
        name_map: dict = {}
        counter = [0]
        assert _sanitize_tool_name("get_weather", name_map, counter) == "get_weather"
        assert name_map["get_weather"] == "get_weather"

    def test_dot_replaced_with_underscore(self):
        name_map: dict = {}
        counter = [0]
        assert _sanitize_tool_name("fetch.get_url", name_map, counter) == "fetch_get_url"

    def test_colon_replaced_with_underscore(self):
        name_map: dict = {}
        counter = [0]
        assert _sanitize_tool_name("filesystem:read", name_map, counter) == "filesystem_read"

    def test_space_replaced_with_underscore(self):
        name_map: dict = {}
        counter = [0]
        assert _sanitize_tool_name("read file", name_map, counter) == "read_file"

    def test_hyphen_kept(self):
        name_map: dict = {}
        counter = [0]
        assert _sanitize_tool_name("get-weather", name_map, counter) == "get-weather"

    def test_same_original_gives_same_sanitized(self):
        name_map: dict = {}
        counter = [0]
        first = _sanitize_tool_name("fetch.get_url", name_map, counter)
        second = _sanitize_tool_name("fetch.get_url", name_map, counter)
        assert first == second == "fetch_get_url"
        assert counter[0] == 0

    def test_empty_name_gets_synthetic(self):
        name_map: dict = {}
        counter = [0]
        result = _sanitize_tool_name("", name_map, counter)
        assert result == "tool_fn_1"
        assert "" not in name_map

    def test_multiple_distinct_names(self):
        name_map: dict = {}
        counter = [0]
        a = _sanitize_tool_name("server.tool_a", name_map, counter)
        b = _sanitize_tool_name("server.tool_b", name_map, counter)
        assert a == "server_tool_a"
        assert b == "server_tool_b"
        assert a != b

    def test_mixed_invalid_chars(self):
        name_map: dict = {}
        counter = [0]
        result = _sanitize_tool_name("my.server:some tool", name_map, counter)
        assert result == "my_server_some_tool"


class TestConvertToolsToConverse:
    def _make_tool(self, name: str, description: str = "a tool"):
        tool = MagicMock()
        decl = MagicMock()
        decl.name = name
        decl.description = description
        decl.parameters = None
        tool.function_declarations = [decl]
        return tool

    def test_plain_name_unchanged(self):
        name_map: dict = {}
        counter = [0]
        tools = self._make_tool("get_weather")
        result = _convert_tools_to_converse([tools], name_map, counter)
        assert result[0]["toolSpec"]["name"] == "get_weather"
        assert name_map == {"get_weather": "get_weather"}

    def test_dot_in_name_sanitized(self):
        name_map: dict = {}
        counter = [0]
        tools = self._make_tool("fetch.get_url")
        result = _convert_tools_to_converse([tools], name_map, counter)
        assert result[0]["toolSpec"]["name"] == "fetch_get_url"
        assert name_map["fetch.get_url"] == "fetch_get_url"

    def test_colon_in_name_sanitized(self):
        name_map: dict = {}
        counter = [0]
        tools = self._make_tool("filesystem:read_file")
        result = _convert_tools_to_converse([tools], name_map, counter)
        assert result[0]["toolSpec"]["name"] == "filesystem_read_file"

    def test_multiple_tools_all_sanitized(self):
        name_map: dict = {}
        counter = [0]
        t1 = self._make_tool("server.alpha")
        t2 = self._make_tool("server.beta")
        result = _convert_tools_to_converse([t1, t2], name_map, counter)
        names = [r["toolSpec"]["name"] for r in result]
        assert names == ["server_alpha", "server_beta"]

    def test_adk2_json_schema_is_preserved(self):
        schema = {
            "type": "object",
            "properties": {"namespace": {"type": "string", "enum": ["default", "kube-system"]}},
            "required": ["namespace"],
            "additionalProperties": False,
        }
        tool = types.Tool(
            function_declarations=[types.FunctionDeclaration(name="list_pods", parameters_json_schema=schema)]
        )

        result = _convert_tools_to_converse([tool], {}, [0])

        assert result[0]["toolSpec"]["inputSchema"]["json"] == schema


class TestConvertContentWithNameMap:
    def test_function_call_name_sanitized_via_map(self):
        from google.genai import types

        name_map = {"fetch.get_url": "fetch_get_url"}
        part = types.Part.from_function_call(name="fetch.get_url", args={"url": "https://example.com"})
        if part.function_call:
            part.function_call.id = "call-1"
        content = types.Content(role="model", parts=[part])
        messages = _convert_content_to_converse_messages([content], tool_name_map=name_map)
        assert messages[0]["content"][0]["toolUse"]["name"] == "fetch_get_url"

    def test_function_call_name_unchanged_without_map(self):
        from google.genai import types

        part = types.Part.from_function_call(name="fetch.get_url", args={})
        if part.function_call:
            part.function_call.id = "call-2"
        content = types.Content(role="model", parts=[part])
        messages = _convert_content_to_converse_messages([content], tool_name_map=None)
        assert messages[0]["content"][0]["toolUse"]["name"] == "fetch.get_url"

    def test_unknown_name_falls_back_to_original(self):
        from google.genai import types

        name_map = {"other.tool": "other_tool"}
        part = types.Part.from_function_call(name="unknown.tool", args={})
        if part.function_call:
            part.function_call.id = "call-3"
        content = types.Content(role="model", parts=[part])
        messages = _convert_content_to_converse_messages([content], tool_name_map=name_map)
        assert messages[0]["content"][0]["toolUse"]["name"] == "unknown.tool"


class TestGetBedrockClient:
    def test_uses_aws_default_region_env(self):
        with mock.patch.dict("os.environ", {"AWS_DEFAULT_REGION": "eu-west-1"}):
            with mock.patch("kagent.adk.models._bedrock.boto3.client") as mock_boto:
                _get_bedrock_client()
                assert mock_boto.call_args.kwargs["region_name"] == "eu-west-1"

    def test_falls_back_to_aws_region_env(self):
        env = {k: v for k, v in __import__("os").environ.items() if k != "AWS_DEFAULT_REGION"}
        env["AWS_REGION"] = "ap-southeast-1"
        with mock.patch.dict("os.environ", env, clear=True):
            with mock.patch("kagent.adk.models._bedrock.boto3.client") as mock_boto:
                _get_bedrock_client()
                assert mock_boto.call_args.kwargs["region_name"] == "ap-southeast-1"

    def test_defaults_to_us_east_1(self):
        env = {k: v for k, v in __import__("os").environ.items() if k not in ("AWS_DEFAULT_REGION", "AWS_REGION")}
        with mock.patch.dict("os.environ", env, clear=True):
            with mock.patch("kagent.adk.models._bedrock.boto3.client") as mock_boto:
                _get_bedrock_client()
                assert mock_boto.call_args.kwargs["region_name"] == "us-east-1"

    def test_no_config_when_timeouts_unset(self):
        with mock.patch("kagent.adk.models._bedrock.boto3.client") as mock_boto:
            _get_bedrock_client()
            assert "config" not in mock_boto.call_args.kwargs

    def test_read_timeout_sets_botocore_config(self):
        from botocore.config import Config as BotocoreConfig

        with mock.patch("kagent.adk.models._bedrock.boto3.client") as mock_boto:
            _get_bedrock_client(read_timeout=1800)
            config = mock_boto.call_args.kwargs["config"]
            assert config.read_timeout == 1800
            # connect_timeout untouched -> botocore keeps its own default,
            # whatever that is for the installed version (don't hard-code it).
            assert config.connect_timeout == BotocoreConfig().connect_timeout

    def test_read_and_connect_timeout(self):
        with mock.patch("kagent.adk.models._bedrock.boto3.client") as mock_boto:
            _get_bedrock_client(read_timeout=900, connect_timeout=10)
            config = mock_boto.call_args.kwargs["config"]
            assert config.read_timeout == 900
            assert config.connect_timeout == 10


class TestKAgentBedrockLlm:
    def test_default_construction(self):
        llm = KAgentBedrockLlm(model="us.anthropic.claude-sonnet-4-20250514-v1:0")
        assert llm.model == "us.anthropic.claude-sonnet-4-20250514-v1:0"

    def test_non_anthropic_model_accepted(self):
        llm = KAgentBedrockLlm(model="meta.llama3-8b-instruct-v1:0")
        assert llm.model == "meta.llama3-8b-instruct-v1:0"

    def test_positive_timeouts_accepted(self):
        llm = KAgentBedrockLlm(model="meta.llama3-8b-instruct-v1:0", read_timeout=1800, connect_timeout=10)
        assert llm.read_timeout == 1800
        assert llm.connect_timeout == 10

    @pytest.mark.parametrize("field", ["read_timeout", "connect_timeout"])
    @pytest.mark.parametrize("value", [0, -5])
    def test_non_positive_timeouts_rejected(self, field, value):
        from pydantic import ValidationError

        with pytest.raises(ValidationError):
            KAgentBedrockLlm(model="meta.llama3-8b-instruct-v1:0", **{field: value})

    @pytest.mark.asyncio
    async def test_generate_calls_converse(self):
        fields = {"thinking": {"budget_tokens": 1024}, "large": 9007199254740993, "values": [False, None, 0.25]}
        llm = KAgentBedrockLlm(
            model="us.anthropic.claude-sonnet-4-20250514-v1:0", additional_model_request_fields=fields
        )
        converse_response = {
            "output": {"message": {"role": "assistant", "content": [{"text": "hello"}]}},
            "stopReason": "end_turn",
            "usage": {"inputTokens": 10, "outputTokens": 5, "totalTokens": 15},
        }
        mock_client = mock.MagicMock()
        mock_client.converse.return_value = converse_response

        async def fake_to_thread(fn, **kwargs):
            return fn(**kwargs)

        request = mock.MagicMock()
        request.model = "us.anthropic.claude-sonnet-4-20250514-v1:0"
        request.contents = []
        request.config = None

        with (
            mock.patch("kagent.adk.models._bedrock._get_bedrock_client", return_value=mock_client),
            mock.patch("kagent.adk.models._bedrock.asyncio.to_thread", side_effect=fake_to_thread),
        ):
            responses = [r async for r in llm.generate_content_async(request)]

        assert len(responses) == 1
        assert responses[0].content.parts[0].text == "hello"
        sent = mock_client.converse.call_args.kwargs["additionalModelRequestFields"]
        assert sent == fields
        assert type(sent["thinking"]["budget_tokens"]) is int
        assert type(sent["large"]) is int

    @pytest.mark.asyncio
    async def test_streaming_captures_usage_metadata(self):
        llm = KAgentBedrockLlm(model="us.anthropic.claude-sonnet-4-20250514-v1:0")

        stream_events = [
            {"contentBlockStart": {"start": {}}},
            {"contentBlockDelta": {"delta": {"text": "hello"}}},
            {"messageStop": {"stopReason": "end_turn"}},
            {"metadata": {"usage": {"inputTokens": 10, "outputTokens": 5, "totalTokens": 15}}},
        ]
        mock_client = mock.MagicMock()
        mock_client.converse_stream.return_value = {"stream": stream_events}

        async def fake_to_thread(fn, **kwargs):
            return fn(**kwargs)

        request = mock.MagicMock()
        request.model = "us.anthropic.claude-sonnet-4-20250514-v1:0"
        request.contents = []
        request.config = None

        with (
            mock.patch("kagent.adk.models._bedrock._get_bedrock_client", return_value=mock_client),
            mock.patch("kagent.adk.models._bedrock.asyncio.to_thread", side_effect=fake_to_thread),
        ):
            responses = [r async for r in llm.generate_content_async(request, stream=True)]

        final = responses[-1]
        assert final.usage_metadata is not None
        assert final.usage_metadata.prompt_token_count == 10
        assert final.usage_metadata.candidates_token_count == 5
        assert final.usage_metadata.total_token_count == 15

    @pytest.mark.asyncio
    async def test_dot_tool_name_sanitized_to_bedrock_and_remapped_in_response(self):
        from google.genai import types

        llm = KAgentBedrockLlm(model="us.anthropic.claude-sonnet-4-20250514-v1:0")

        converse_response = {
            "output": {
                "message": {
                    "role": "assistant",
                    "content": [
                        {
                            "toolUse": {
                                "toolUseId": "call-abc",
                                "name": "fetch_get_url",
                                "input": {"url": "https://example.com"},
                            }
                        }
                    ],
                }
            },
            "stopReason": "tool_use",
            "usage": {"inputTokens": 20, "outputTokens": 10, "totalTokens": 30},
        }
        mock_client = MagicMock()
        mock_client.converse.return_value = converse_response

        async def fake_to_thread(fn, **kwargs):
            return fn(**kwargs)

        func_decl = MagicMock()
        func_decl.name = "fetch.get_url"
        func_decl.description = "Fetch a URL"
        func_decl.parameters = None
        tool = MagicMock()
        tool.function_declarations = [func_decl]

        request = MagicMock()
        request.model = "us.anthropic.claude-sonnet-4-20250514-v1:0"
        request.contents = []
        request.config = MagicMock()
        request.config.system_instruction = None
        request.config.tools = [tool]
        request.config.temperature = None
        request.config.max_output_tokens = None
        request.config.top_p = None
        request.config.stop_sequences = None

        with (
            mock.patch("kagent.adk.models._bedrock._get_bedrock_client", return_value=mock_client),
            mock.patch("kagent.adk.models._bedrock.asyncio.to_thread", side_effect=fake_to_thread),
        ):
            responses = [r async for r in llm.generate_content_async(request)]

        assert len(responses) == 1
        fc = responses[0].content.parts[0].function_call
        assert fc.name == "fetch.get_url"
        assert fc.id == "call-abc"

        call_kwargs = mock_client.converse.call_args.kwargs
        tool_names = [t["toolSpec"]["name"] for t in call_kwargs["toolConfig"]["tools"]]
        assert tool_names == ["fetch_get_url"]

    def test_create_llm_from_bedrock_model_config(self):
        from kagent.adk.types import Bedrock, _create_llm_from_model_config

        config = ModelConfig(model="meta.llama3-8b-instruct-v1:0", bedrock=Bedrock())
        result = _create_llm_from_model_config(config)
        assert isinstance(result, KAgentBedrockLlm)
        assert result.model == "meta.llama3-8b-instruct-v1:0"

    def test_create_llm_forwards_prompt_caching_and_ttl(self):
        from kagent.adk.types import Bedrock, _create_llm_from_model_config

        config = ModelConfig(
            model="us.anthropic.claude-sonnet-4-20250514-v1:0", bedrock=Bedrock(prompt_caching=True, cache_ttl="1h")
        )
        result = _create_llm_from_model_config(config)
        assert isinstance(result, KAgentBedrockLlm)
        assert result.prompt_caching is True
        assert result.cache_ttl == "1h"


class TestCachePointBlock:
    def test_default_omits_ttl(self):
        assert _cache_point_block() == {"cachePoint": {"type": "default"}}

    def test_five_minutes_omits_ttl(self):
        # "5m" is Bedrock's default cache window; we leave ttl unset so the
        # marker stays compatible with every prompt-caching model.
        assert _cache_point_block("5m") == {"cachePoint": {"type": "default"}}

    def test_one_hour_sets_ttl(self):
        assert _cache_point_block("1h") == {"cachePoint": {"type": "default", "ttl": "1h"}}

    def test_returns_fresh_dict_each_call(self):
        first = _cache_point_block()
        second = _cache_point_block()
        assert first is not second
        first["cachePoint"]["type"] = "mutated"
        assert second["cachePoint"]["type"] == "default"


class TestPromptCachingInsertion:
    async def _run_converse(self, llm, request):
        mock_client = mock.MagicMock()
        mock_client.converse.return_value = {
            "output": {"message": {"role": "assistant", "content": [{"text": "ok"}]}},
            "stopReason": "end_turn",
            "usage": {"inputTokens": 1, "outputTokens": 1, "totalTokens": 2},
        }

        async def fake_to_thread(fn, **kwargs):
            return fn(**kwargs)

        with (
            mock.patch("kagent.adk.models._bedrock._get_bedrock_client", return_value=mock_client),
            mock.patch("kagent.adk.models._bedrock.asyncio.to_thread", side_effect=fake_to_thread),
        ):
            _ = [r async for r in llm.generate_content_async(request)]
        return mock_client.converse.call_args.kwargs

    def _request_with_system(self):
        request = mock.MagicMock()
        request.model = "us.anthropic.claude-sonnet-4-20250514-v1:0"
        request.contents = []
        request.config = mock.MagicMock()
        request.config.system_instruction = "you are a helpful agent"
        request.config.tools = None
        request.config.temperature = None
        request.config.max_output_tokens = None
        request.config.top_p = None
        request.config.stop_sequences = None
        return request

    @pytest.mark.asyncio
    async def test_no_cache_point_when_disabled(self):
        llm = KAgentBedrockLlm(model="us.anthropic.claude-sonnet-4-20250514-v1:0")
        kwargs = await self._run_converse(llm, self._request_with_system())
        assert all("cachePoint" not in block for block in kwargs["system"])

    @pytest.mark.asyncio
    async def test_system_cache_point_default_ttl(self):
        llm = KAgentBedrockLlm(model="us.anthropic.claude-sonnet-4-20250514-v1:0", prompt_caching=True)
        kwargs = await self._run_converse(llm, self._request_with_system())
        assert kwargs["system"][-1] == {"cachePoint": {"type": "default"}}

    @pytest.mark.asyncio
    async def test_system_cache_point_one_hour_ttl(self):
        llm = KAgentBedrockLlm(
            model="us.anthropic.claude-sonnet-4-20250514-v1:0",
            prompt_caching=True,
            cache_ttl="1h",
        )
        kwargs = await self._run_converse(llm, self._request_with_system())
        assert kwargs["system"][-1] == {"cachePoint": {"type": "default", "ttl": "1h"}}


class _BlankStr:
    def __str__(self) -> str:
        return "   "


class TestExtractToolResultContent:
    def test_non_empty_string_preserved(self):
        assert _extract_tool_result_content("hello") == [{"text": "hello"}]
        assert _extract_tool_result_content("  indented  ") == [{"text": "  indented  "}]

    @pytest.mark.parametrize("value", ["", "   ", "\n\t  ", None])
    def test_empty_or_blank_string_and_none_return_placeholder(self, value):
        assert _extract_tool_result_content(value) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]

    def test_mcp_text_content_joined(self):
        response = {
            "content": [
                {"type": "text", "text": "line 1"},
                {"type": "text", "text": "line 2"},
            ]
        }
        assert _extract_tool_result_content(response) == [{"text": "line 1\nline 2"}]

    def test_mcp_skips_blank_text_items_when_other_text_present(self):
        response = {
            "content": [
                {"type": "text", "text": "line 1"},
                {"type": "text", "text": ""},
                {"type": "text", "text": "   "},
                {"type": "text", "text": "line 2"},
            ]
        }
        assert _extract_tool_result_content(response) == [{"text": "line 1\nline 2"}]

    @pytest.mark.parametrize(
        "response",
        [
            {"content": []},
            {"content": [], "isError": False},
            {"content": [{"type": "text", "text": ""}]},
            {"content": [{"type": "text", "text": "  \n\t  "}]},
            {"content": [{"type": "text", "text": None}]},
        ],
    )
    def test_empty_or_blank_content_list_returns_placeholder(self, response):
        assert _extract_tool_result_content(response) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]

    def test_image_only_content_returns_omitted_note(self):
        response = {"content": [{"type": "image", "data": "iVBORw0KGgo=", "mimeType": "image/png"}]}
        assert _extract_tool_result_content(response) == [{"text": "[non-text tool result omitted: image (image/png)]"}]

    def test_multiple_omitted_non_text_items_summarized(self):
        response = {
            "content": [
                {"type": "image", "data": "a", "mimeType": "image/png"},
                {"type": "image", "data": "b", "mimeType": "image/png"},
                {"type": "audio", "data": "c", "mimeType": "audio/wav"},
            ]
        }
        assert _extract_tool_result_content(response) == [
            {"text": "[non-text tool result omitted: 2x image (image/png), audio (audio/wav)]"}
        ]

    def test_image_without_mime_type_returns_omitted_note(self):
        response = {"content": [{"type": "image", "data": "abc"}]}
        assert _extract_tool_result_content(response) == [{"text": "[non-text tool result omitted: image]"}]

    def test_mixed_text_and_image_prefers_text(self):
        response = {
            "content": [
                {"type": "text", "text": "Screenshot saved"},
                {"type": "image", "data": "abc", "mimeType": "image/png"},
            ]
        }
        assert _extract_tool_result_content(response) == [{"text": "Screenshot saved"}]

    def test_embedded_text_resource_extracted(self):
        response = {
            "content": [
                {
                    "type": "resource",
                    "resource": {
                        "uri": "repo://owner/repo/README.md",
                        "mimeType": "text/markdown",
                        "text": "# Hello",
                    },
                }
            ]
        }
        assert _extract_tool_result_content(response) == [{"text": "# Hello"}]

    def test_embedded_binary_resource_returns_omitted_note(self):
        response = {
            "content": [
                {
                    "type": "resource",
                    "resource": {
                        "uri": "repo://owner/repo/logo.png",
                        "mimeType": "image/png",
                        "blob": "AAAA",
                    },
                }
            ]
        }
        assert _extract_tool_result_content(response) == [
            {"text": "[non-text tool result omitted: resource (image/png)]"}
        ]

    def test_structured_content_used_when_content_empty(self):
        response = {"content": [], "structuredContent": {"temperature": 36, "conditions": "Rain"}}
        blocks = _extract_tool_result_content(response)
        assert len(blocks) == 1
        assert json.loads(blocks[0]["text"]) == {"temperature": 36, "conditions": "Rain"}

    def test_structured_content_only_without_content_key(self):
        response = {"structuredContent": {"issues": [{"key": "K-1"}]}}
        blocks = _extract_tool_result_content(response)
        assert len(blocks) == 1
        assert json.loads(blocks[0]["text"]) == {"issues": [{"key": "K-1"}]}

    def test_structured_content_preferred_over_omitted_note(self):
        response = {
            "content": [{"type": "image", "data": "abc", "mimeType": "image/png"}],
            "structuredContent": {"width": 800, "height": 600},
        }
        blocks = _extract_tool_result_content(response)
        assert len(blocks) == 1
        assert json.loads(blocks[0]["text"]) == {"width": 800, "height": 600}

    def test_text_content_preferred_over_structured_content(self):
        response = {
            "content": [{"type": "text", "text": "36F and raining"}],
            "structuredContent": {"temperature": 36},
        }
        assert _extract_tool_result_content(response) == [{"text": "36F and raining"}]

    def test_none_or_blank_structured_content_ignored(self):
        assert _extract_tool_result_content({"content": [], "structuredContent": None}) == [
            {"text": _EMPTY_TOOL_RESULT_TEXT}
        ]
        assert _extract_tool_result_content({"content": [], "structuredContent": "   "}) == [
            {"text": _EMPTY_TOOL_RESULT_TEXT}
        ]
        assert _extract_tool_result_content(
            {
                "content": [{"type": "image", "data": "abc", "mimeType": "image/png"}],
                "structuredContent": None,
            }
        ) == [{"text": "[non-text tool result omitted: image (image/png)]"}]

    @pytest.mark.parametrize(
        ("structured", "expected"),
        [
            ([], "[]"),
            ({}, "{}"),
            (0, "0"),
            (False, "false"),
        ],
    )
    def test_falsy_json_structured_content_preserved(self, structured, expected):
        assert _extract_tool_result_content({"content": [], "structuredContent": structured}) == [{"text": expected}]

    def test_string_content_field_not_iterated_by_char(self):
        assert _extract_tool_result_content({"content": "file deleted"}) == [{"text": "file deleted"}]
        assert _extract_tool_result_content({"content": ""}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]
        assert _extract_tool_result_content({"content": "   "}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]

    def test_none_content_field_does_not_raise_type_error(self):
        assert _extract_tool_result_content({"content": None}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]
        assert _extract_tool_result_content({"content": None, "structuredContent": {"ok": True}}) == [
            {"text": '{"ok": true}'}
        ]
        assert _extract_tool_result_content({"content": None, "result": "done"}) == [{"text": "done"}]

    def test_non_list_and_malformed_content_handled_safely(self):
        assert _extract_tool_result_content({"content": 42}) == [{"text": "42"}]
        assert _extract_tool_result_content({"content": {"status": "ok"}}) == [{"text": '{"status": "ok"}'}]
        assert _extract_tool_result_content({"content": ["plain item"]}) == [{"text": "plain item"}]
        assert _extract_tool_result_content({"content": [None, 123]}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]

    def test_result_field_handling(self):
        assert _extract_tool_result_content({"result": "pod-a"}) == [{"text": "pod-a"}]
        assert _extract_tool_result_content({"result": 0}) == [{"text": "0"}]
        assert _extract_tool_result_content({"result": False}) == [{"text": "false"}]
        assert _extract_tool_result_content({"result": ""}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]
        assert _extract_tool_result_content({"result": "  \n "}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]
        assert _extract_tool_result_content({"result": None}) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]

    def test_arbitrary_dict_and_non_dict_fallbacks(self):
        assert json.loads(_extract_tool_result_content({"status": "ok", "count": 2})[0]["text"]) == {
            "status": "ok",
            "count": 2,
        }
        assert _extract_tool_result_content({}) == [{"text": "{}"}]
        assert _extract_tool_result_content(42) == [{"text": "42"}]
        assert _extract_tool_result_content(_BlankStr()) == [{"text": _EMPTY_TOOL_RESULT_TEXT}]

    @pytest.mark.parametrize(
        "payload",
        [
            "",
            "   \n\t",
            None,
            {},
            {"content": []},
            {"content": ""},
            {"content": "   "},
            {"content": None},
            {"content": [{"type": "text", "text": ""}]},
            {"content": [{"type": "text", "text": "   "}]},
            {"content": [{"type": "image", "data": "...", "mimeType": "image/png"}]},
            {"content": [], "structuredContent": None},
            {"content": [], "structuredContent": ""},
            {"content": [], "structuredContent": {"ok": True}},
            {"structuredContent": {"ok": True}},
            {"result": ""},
            {"result": "   "},
            {"result": None},
            _BlankStr(),
        ],
    )
    def test_never_emits_blank_text_block(self, payload):
        blocks = _extract_tool_result_content(payload)
        assert len(blocks) >= 1
        for block in blocks:
            if "text" in block:
                assert isinstance(block["text"], str)
                assert block["text"].strip() != ""

    @pytest.mark.asyncio
    async def test_converse_history_replay_has_no_blank_tool_result_text_blocks(self):
        """Replaying a session with empty/image-only/None MCP results passes Converse validation."""
        llm = KAgentBedrockLlm(model="us.anthropic.claude-sonnet-4-20250514-v1:0")

        def strict_converse(**kwargs):
            for msg in kwargs.get("messages", []):
                for block in msg.get("content", []):
                    if "text" in block and not str(block["text"]).strip():
                        raise ValueError("ValidationException: text field is blank")
                    if "toolResult" in block:
                        tr_content = block["toolResult"].get("content", [])
                        assert tr_content, "toolResult.content must be non-empty"
                        for tr_block in tr_content:
                            if "text" in tr_block and not str(tr_block["text"]).strip():
                                raise ValueError("ValidationException: toolResult text field is blank")
            return {
                "output": {"message": {"role": "assistant", "content": [{"text": "done"}]}},
                "stopReason": "end_turn",
                "usage": {"inputTokens": 10, "outputTokens": 5, "totalTokens": 15},
            }

        mock_client = mock.MagicMock()
        mock_client.converse.side_effect = strict_converse

        async def fake_to_thread(fn, **kwargs):
            return fn(**kwargs)

        def _call(call_id: str, name: str) -> types.Part:
            part = types.Part.from_function_call(name=name, args={})
            assert part.function_call is not None
            part.function_call.id = call_id
            return part

        def _resp(call_id: str, name: str, response: dict) -> types.Part:
            part = types.Part.from_function_response(name=name, response=response)
            assert part.function_response is not None
            part.function_response.id = call_id
            return part

        contents = [
            types.Content(role="user", parts=[types.Part.from_text(text="run tools")]),
            types.Content(
                role="model",
                parts=[
                    _call("c1", "delete_item"),
                    _call("c2", "screenshot"),
                    _call("c3", "weather"),
                    _call("c4", "void_fn"),
                    _call("c5", "null_content"),
                ],
            ),
            types.Content(
                role="user",
                parts=[
                    _resp("c1", "delete_item", {"content": []}),
                    _resp(
                        "c2",
                        "screenshot",
                        {"content": [{"type": "image", "data": "iVBORw0KGgo=", "mimeType": "image/png"}]},
                    ),
                    _resp("c3", "weather", {"content": [], "structuredContent": {"temp": 22}}),
                    _resp("c4", "void_fn", {"result": ""}),
                    _resp("c5", "null_content", {"content": None}),
                ],
            ),
            types.Content(role="user", parts=[types.Part.from_text(text="follow up")]),
        ]

        request = mock.MagicMock()
        request.model = "us.anthropic.claude-sonnet-4-20250514-v1:0"
        request.contents = contents
        request.config = None

        with (
            mock.patch("kagent.adk.models._bedrock._get_bedrock_client", return_value=mock_client),
            mock.patch("kagent.adk.models._bedrock.asyncio.to_thread", side_effect=fake_to_thread),
        ):
            responses = [r async for r in llm.generate_content_async(request)]

        assert len(responses) == 1
        assert responses[0].error_code is None
        assert responses[0].content.parts[0].text == "done"
