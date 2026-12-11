package driver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolCaller executes a retained MCP operation.
type ToolCaller interface {
	Call(context.Context, string, *mcp.CallToolParams) (*mcp.CallToolResult, error)
}
