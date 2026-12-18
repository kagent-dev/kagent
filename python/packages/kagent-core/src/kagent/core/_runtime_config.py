"""Load the generated ADK contract using protobuf JSON and shared validation."""

import logging
from typing import TypeVar

from google.protobuf.json_format import Parse, ParseDict, ParseError
from google.protobuf.message import Message
from kagent.config.v1.adk_pb2 import ADKRuntimeConfig as RuntimeConfig
from kagent.config.v1.config_pb2 import OTLPConfig, TelemetryConfig, TokenPropagationConfig
from protovalidate import validate

logger = logging.getLogger(__name__)

_ContractMessage = TypeVar("_ContractMessage", bound=Message)


def parse_contract(value: dict | str, message: _ContractMessage) -> _ContractMessage:
    """Parse compiled configuration, ignoring unknown fields with a warning.

    A newer controller can add configuration that this runtime predates, so
    unknown fields must not stop the runtime. Known fields are still validated.
    """

    def parse(ignore_unknown_fields: bool) -> _ContractMessage:
        parsed = type(message)()
        if isinstance(value, str):
            return Parse(value, parsed, ignore_unknown_fields=ignore_unknown_fields)
        return ParseDict(value, parsed, ignore_unknown_fields=ignore_unknown_fields)

    try:
        parsed = parse(ignore_unknown_fields=False)
    except ParseError as strict_error:
        parsed = parse(ignore_unknown_fields=True)
        logger.warning("ignoring unknown %s fields: %s", message.DESCRIPTOR.name, strict_error)
    validate(parsed)
    message.CopyFrom(parsed)
    return message


def parse_runtime_config(value: dict | str) -> RuntimeConfig:
    return parse_contract(value, RuntimeConfig())


def optional_field(message: Message, name: str):
    """Preserve protobuf field presence when calling SDKs which use None for defaults."""
    return getattr(message, name) if message.HasField(name) else None
