package driver

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/internal/mcpclient"
	"github.com/kagent-dev/kagent/go/harness/runtime"
)

type ToolCaller interface {
	Call(context.Context, string, *mcp.CallToolParams) (*mcp.CallToolResult, error)
}

func (p *deferredTurn) ensureResultModule(ctx context.Context, sink runtime.EventSink) error {
	if p.record.Tool.Name == "AskUserQuestion" {
		return nil
	}
	broker := p.driver.config.ToolBroker
	broker.mu.Lock()
	ready := broker.readySessions[p.record.SessionID]
	record, err := p.current()
	broker.mu.Unlock()
	if err != nil {
		return err
	}
	if ready || record.Result != nil || record.Canceling {
		return nil
	}
	if record.Phase != phaseWaiting {
		return fmt.Errorf("Claude MCP call has no safe deferred boundary")
	}
	outcome, err := p.driver.run(ctx, runtime.Turn{TaskID: record.TaskID, ContextID: record.ContextID, ContinuationID: record.SessionID, Origin: record.Origin}, sink, &record.Tool)
	if err != nil {
		return err
	}
	if outcome.Pending == nil {
		return fmt.Errorf("Claude did not retain the deferred MCP call")
	}
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if !broker.readySessions[record.SessionID] {
		return fmt.Errorf("Claude MCP result module has not loaded")
	}
	return nil
}

func (p *deferredTurn) recordResponse(record *deferredRecord) runtime.InputResponse {
	if record.Action != nil {
		return record.Action
	}
	if record.Answer != nil {
		return record.Answer
	}
	return record.Decision
}

func (p *deferredTurn) executeMCP(ctx context.Context, record *deferredRecord, sink runtime.EventSink) (runtime.Outcome, error, bool) {
	broker := p.driver.config.ToolBroker
	if record.Result == nil {
		server, tool, resolveErr := broker.mcpTool(record.Tool.Name)
		if resolveErr != nil {
			return runtime.Outcome{}, resolveErr, true
		}
		switch {
		case record.Decision != nil && !record.Decision.Approved:
			record.Result = &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Tool call denied: " + record.Decision.RejectionReason}}}
		case record.Action != nil && record.Action.Action != a2a.URLElicitationAccept:
			text := "The person declined the MCP URL elicitation."
			if record.Action.Action == a2a.URLElicitationCancel {
				text = "The person canceled the MCP URL elicitation."
			}
			record.Result = &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
		default:
			broker.mu.Lock()
			ready := broker.readySessions[record.SessionID]
			record.Phase = phaseExecuting
			err := saveDeferred(broker.directory, p.driver.config.MaxEventBytes, record)
			broker.mu.Unlock()
			if err != nil {
				return runtime.Outcome{}, err, true
			}
			if !ready || p.driver.config.Tools == nil {
				return runtime.Outcome{}, fmt.Errorf("Claude MCP result module is unavailable"), true
			}
			params := &mcp.CallToolParams{Name: tool, Arguments: record.Tool.Input}
			if record.InputContinuation != nil {
				params.RequestState = record.InputContinuation.RequestState
				params.InputResponses = record.InputContinuation.InputResponses
			}
			telemetry, observed := sink.(runtime.ToolExecutionSink)
			if observed {
				telemetry.ToolExecutionStarted(runtime.ToolCall{ID: record.Tool.ID, Name: record.Tool.Name, Arguments: record.Tool.Input, MCPServer: server, MCPTool: tool})
			}
			record.Result, err = p.driver.config.Tools.Call(ctx, server, params)
			var notExecuted *mcpclient.NotExecutedError
			if observed {
				status := runtime.ToolRan
				if errors.As(err, &notExecuted) {
					status = runtime.ToolDeclined
				}
				telemetry.ToolExecutionFinished(runtime.ToolResult{ID: record.Tool.ID, Name: record.Tool.Name, Result: record.Result, IsError: err != nil || record.Result != nil && record.Result.IsError, Status: status})
			}
			var required *mcpclient.InputRequiredError
			if errors.As(err, &required) {
				if required.Elicitation == nil {
					return runtime.Outcome{}, fmt.Errorf("MCP input request has no URL elicitation"), true
				}
				record.RequestID = uuid.NewString()
				record.Elicitation = &runtime.URLElicitationRequest{ID: record.RequestID, Server: server, Message: required.Elicitation.Message, URL: required.Elicitation.URL, ElicitationID: required.Elicitation.ElicitationID}
				record.InputContinuation, record.PolicyApproved = required.Continuation, false
				record.Phase, record.Decision, record.Answer, record.Action, record.Result = phaseWaiting, nil, nil, nil, nil
				return p.saveWaiting(record)
			}
			if errors.As(err, &notExecuted) {
				record.Phase, record.Decision, record.Answer, record.Action, record.Result = phaseWaiting, nil, nil, nil, nil
				return p.saveWaiting(record)
			}
			if err != nil {
				return runtime.Outcome{}, fmt.Errorf("execute deferred Claude tool (outcome may be uncertain): %w", err), true
			}
			if record.Result == nil {
				return runtime.Outcome{}, fmt.Errorf("MCP tool returned no result"), true
			}
		}
		record.Phase = phaseResult
		broker.mu.Lock()
		err := saveDeferred(broker.directory, p.driver.config.MaxEventBytes, record)
		broker.mu.Unlock()
		if err != nil {
			return runtime.Outcome{}, err, true
		}
	}
	record.Phase = phaseResuming
	broker.mu.Lock()
	err := saveDeferred(broker.directory, p.driver.config.MaxEventBytes, record)
	broker.mu.Unlock()
	return runtime.Outcome{}, err, err != nil
}

func (p *deferredTurn) saveWaiting(record *deferredRecord) (runtime.Outcome, error, bool) {
	broker := p.driver.config.ToolBroker
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if err := saveDeferred(broker.directory, p.driver.config.MaxEventBytes, record); err != nil {
		return runtime.Outcome{}, err, true
	}
	request, err := record.request()
	if err != nil {
		return runtime.Outcome{}, err, true
	}
	return runtime.Outcome{Pending: &deferredTurn{driver: p.driver, record: *record, request: request}}, nil, true
}

func (d *ProcessDriver) resumeAutomaticCalls(ctx context.Context, outcome runtime.Outcome, err error, sink runtime.EventSink) (runtime.Outcome, error) {
	for err == nil && outcome.Pending != nil {
		pending, ok := outcome.Pending.(*deferredTurn)
		if !ok || !pending.record.PolicyApproved {
			break
		}
		identifier := pending.record.RequestID
		outcome, err = pending.resume(ctx, &runtime.ApprovalDecision{ID: identifier, Approved: true}, sink)
		if next, ok := outcome.Pending.(*deferredTurn); ok && next.record.PolicyApproved && next.record.RequestID == identifier {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancellationCleanupTimeout)
			cancelErr := next.Cancel(cleanupCtx, sink)
			cancel()
			if cancelErr != nil {
				return runtime.Outcome{}, cancelErr
			}
			return runtime.Outcome{}, fmt.Errorf("Claude could not execute the configured MCP tool")
		}
	}
	return outcome, err
}
