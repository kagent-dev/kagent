# KAgent LangGraph Integration

This package provides LangGraph integration for KAgent with A2A (Agent-to-Agent) server support.

## Features

- **A2A Server Integration**: Compatible with KAgent's Agent-to-Agent protocol
- **Event Streaming**: Real-time streaming of graph execution events

## Quick Start

```python
import json
from pathlib import Path

from kagent.core import KAgentConfig, materialize_from_bootstrap
from kagent.langgraph import KAgentApp
import os
import sqlite3
from langgraph.checkpoint.sqlite import SqliteSaver
from langgraph.graph import StateGraph
from langchain_core.messages import BaseMessage
from typing import TypedDict, Annotated, Sequence


class State(TypedDict):
    messages: Annotated[Sequence[BaseMessage], "The conversation history"]


materialize_from_bootstrap("/config")
config = KAgentConfig.from_file()

# Define and compile your graph
builder = StateGraph(State)
# Add nodes and edges...
checkpointer = SqliteSaver(
    sqlite3.connect(
        os.getenv("KAGENT_CHECKPOINT_DB", "/tmp/langgraph-checkpoints.sqlite"),
        check_same_thread=False,
    )
)
graph = builder.compile(checkpointer=checkpointer)

# Create KAgent app
app = KAgentApp(
    graph=graph,
    agent_card=json.loads(Path("/config/agent-card.json").read_text()),
    config=config,
)

app.build().run()
```

## LangChain v1 agents

A graph built with LangChain's `create_agent` runs unchanged:

- **Human-in-the-loop**: `HumanInTheLoopMiddleware` pauses become hitl/v1 tool approval requests. Its
  action requests carry no ids, so each gets `lc-hitl:<interrupt id>:<index>`, and the middleware's
  `description` becomes the request's hint. Approvals resume the middleware with its `decisions`
  (`approve`, or `reject` with the rejection reason). kagent has no equivalent of `edit` or `respond`,
  so configure `allowed_decisions=["approve", "reject"]`.
- **Content blocks**: the text of AI messages whose content is a list of blocks (reasoning models,
  `output_version="v1"`) is forwarded.
- **Runtime context**: pass `context_factory=` to `KAgentApp` to build the graph's `context_schema`
  value from each A2A request (for example from message metadata).
- **Tracing**: LangChain tracers (LangSmith) are flushed before a turn ends, because Substrate
  suspends the Actor at the turn boundary. Disable with `LangGraphAgentExecutorConfig(flush_traces=False)`.

## Architecture

The package mirrors the structure of `kagent-adk` but uses LangGraph instead of Google's ADK:

- **LangGraphAgentExecutor**: Executes LangGraph workflows within A2A protocol
- **KAgentApp**: gRPC server builder with A2A integration
- **Task Management**: Automatic A2A task persistence through one shared authenticated gRPC channel

## Deployment

`app.build().run()` starts A2A gRPC on `runtime.port` (default `80`), then serves `GET /readyz` on port `8081` for Substrate.

Use the same deployment pattern as kagent-adk samples with Docker and Kubernetes.

### Substrate startup

The image materializes the controller's revision into `/config` before building
the app. Clients discover and invoke the Agent through the
[controller gateway](../../../docs/architecture/a2a-transports.md).
