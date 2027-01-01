package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/durationpb"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
	"github.com/kagent-dev/kagent/go/core/internal/service/sandbox"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
)

const sandboxToolBytes = 1 << 20

const maxSandboxPageBytes = 32 << 10

// Matches the chat attachment limit. Claude Code and Codex resize images for
// their models, so this only bounds what one read holds.
const maxSandboxImageBytes = 10 << 20

var sandboxImageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true}

const (
	defaultSandboxReadLines = 2000
	defaultSandboxLineBytes = 2000
)

type sandboxInput struct {
	SandboxID string `json:"sandbox_id" jsonschema:"Sandbox UUID"`
}

type sandboxSummary struct {
	ID        string                   `json:"id"`
	Template  *apiv1.ResourceReference `json:"sandbox_template"`
	Name      string                   `json:"name,omitempty"`
	State     string                   `json:"state"`
	Operation string                   `json:"operation"`
	ExpiresAt string                   `json:"expires_at"`
	Failure   *apiv1.Failure           `json:"failure,omitempty"`
}

type sandboxCreateInput struct {
	Namespace  string `json:"namespace"`
	Template   string `json:"template" jsonschema:"SandboxTemplate name"`
	RequestID  string `json:"request_id" jsonschema:"Stable idempotency key; reuse for retries with identical inputs"`
	Name       string `json:"name,omitempty"`
	TTLSeconds int64  `json:"ttl_seconds,omitempty" jsonschema:"Lifetime in seconds; omission uses operator policy"`
}

type sandboxListInput struct {
	PageSize  int32  `json:"page_size,omitempty"`
	PageToken string `json:"page_token,omitempty"`
}

type sandboxListOutput struct {
	Sandboxes     []sandboxSummary `json:"sandboxes"`
	NextPageToken string           `json:"next_page_token,omitempty"`
}

type sandboxProcessInput struct {
	SandboxID string `json:"sandbox_id"`
	ProcessID string `json:"process_id"`
}

type sandboxStartInput struct {
	SandboxID string            `json:"sandbox_id"`
	Command   []string          `json:"command" jsonschema:"Executable and arguments; use sh -c explicitly for shell syntax"`
	CWD       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
}

type sandboxStartOutput struct {
	ProcessID string `json:"process_id"`
}

type sandboxProcessOutput struct {
	ProcessID string `json:"process_id"`
	State     string `json:"state"`
	ExitCode  *int32 `json:"exit_code,omitempty"`
}

func summarizeProcess(process *guestpb.Process) sandboxProcessOutput {
	result := sandboxProcessOutput{ProcessID: process.GetProcessId(), State: process.GetState().String()}
	if process.GetState() == guestpb.ProcessState_PROCESS_STATE_EXITED {
		result.ExitCode = new(process.GetExitCode())
	}
	return result
}

type sandboxOutputsInput struct {
	SandboxID    string `json:"sandbox_id"`
	ProcessID    string `json:"process_id"`
	StdoutOffset int64  `json:"stdout_offset,omitempty"`
	StderrOffset int64  `json:"stderr_offset,omitempty"`
}

type sandboxOutputsOutput struct {
	StdoutBase64 string `json:"stdout_base64"`
	StderrBase64 string `json:"stderr_base64"`
	StdoutOffset int64  `json:"stdout_offset"`
	StderrOffset int64  `json:"stderr_offset"`
	Truncated    bool   `json:"truncated"`
}

type sandboxReadInput struct {
	SandboxID    string `json:"sandbox_id"`
	Path         string `json:"path"`
	Offset       int    `json:"offset,omitempty" jsonschema:"First line of a text file to read, from 1"`
	Limit        int    `json:"limit,omitempty" jsonschema:"Lines of a text file to read; defaults to 2000"`
	MaxLineBytes int    `json:"max_line_bytes,omitempty" jsonschema:"Bytes to keep per text line; defaults to 2000 and caps at 32768"`
}

type sandboxWriteInput struct {
	SandboxID  string `json:"sandbox_id"`
	Path       string `json:"path"`
	DataBase64 string `json:"data_base64" jsonschema:"Base64 file contents, up to 1 MiB decoded"`
	Mode       uint32 `json:"mode,omitempty" jsonschema:"Unix permission bits in decimal; omission uses guest defaults"`
}

type sandboxWriteOutput struct {
	BytesWritten int64 `json:"bytes_written"`
}

func textContent(format string, args ...any) []mcp.Content {
	return []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, args...)}}
}

func readFileContent(r io.Reader, in sandboxReadInput) ([]mcp.Content, error) {
	if in.MaxLineBytes <= 0 {
		in.MaxLineBytes = defaultSandboxLineBytes
	}
	in.MaxLineBytes = min(in.MaxLineBytes, maxSandboxPageBytes)
	// Keep room for MIME detection and the CRLF after an exact-fit line.
	br := bufio.NewReaderSize(r, max(512, in.MaxLineBytes+2))
	head, err := br.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	mediaType := http.DetectContentType(head)
	switch {
	case strings.HasPrefix(mediaType, "text/"):
		text, err := readLines(br, max(in.Offset, 1), in.Limit, in.MaxLineBytes)
		return textContent("%s", text), err
	case !sandboxImageTypes[mediaType]:
		return textContent("binary file, %s", mediaType), nil
	}
	data, err := io.ReadAll(io.LimitReader(br, maxSandboxImageBytes+1))
	switch {
	case err != nil:
		return nil, err
	case len(data) > maxSandboxImageBytes:
		return textContent("Image exceeds maximum allowed size (%d bytes). Write a smaller copy in the sandbox and read that instead.", maxSandboxImageBytes), nil
	}
	return []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: mediaType}}, nil
}

func readLines(r *bufio.Reader, offset, limit, maxLineBytes int) (string, error) {
	if limit <= 0 {
		limit = defaultSandboxReadLines
	}
	var page []byte
	n := 0
	for {
		line, cut, err := readLine(r, maxLineBytes)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if n++; n < offset {
			continue
		}
		if n >= offset+limit || len(page)+len(line) > maxSandboxPageBytes {
			return fmt.Sprintf("%s(lines %d–%d; continue with offset=%d)", strings.ToValidUTF8(string(page), "\uFFFD"), offset, n-1, n), nil
		}
		page = fmt.Appendf(page, "%d\t%s", n, line)
		if cut {
			if maxLineBytes == maxSandboxPageBytes {
				page = fmt.Appendf(page, " [line cut at %d bytes; maximum reached]", maxLineBytes)
			} else {
				page = fmt.Appendf(page, " [line cut at %d bytes; retry with offset=%d and a larger max_line_bytes]", maxLineBytes, n)
			}
		}
		page = append(page, '\n')
	}
	if n < offset {
		return fmt.Sprintf("(the file has %d lines)", n), nil
	}
	return strings.ToValidUTF8(string(page), "\uFFFD"), nil
}

func readLine(r *bufio.Reader, maxLineBytes int) (line []byte, cut bool, err error) {
	line, more, err := r.ReadLine()
	cut = more || len(line) > maxLineBytes
	line = bytes.Clone(line[:min(len(line), maxLineBytes)])
	for more && err == nil {
		_, more, err = r.ReadLine()
	}
	return line, cut, err
}

func summarizeSandbox(value *apiv1.Sandbox) sandboxSummary {
	return sandboxSummary{ID: value.Id, Template: value.SandboxTemplate, Name: value.Name,
		State: value.State.String(), Operation: value.Operation.String(), ExpiresAt: value.ExpiresAt.AsTime().Format(time.RFC3339Nano), Failure: value.Failure}
}

// The MCP SDK supplies schemas and JSON content. Service errors belong in tool
// results so an agent can correct its request without losing the MCP session.
func addSandboxTool[In, Out any](server *mcp.Server, name, description string, call func(context.Context, In) (Out, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		output, err := call(ctx, input)
		if err != nil {
			return toolError(errors.New(serviceerrors.MessageOf(err))), output, nil
		}
		return nil, output, nil
	})
}

// addSandboxToolContent registers a tool whose result is content for the model,
// with no structured output.
func addSandboxToolContent[In any](server *mcp.Server, name, description string, call func(context.Context, In) ([]mcp.Content, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, input In) (*mcp.CallToolResult, any, error) {
		content, err := call(ctx, input)
		if err != nil {
			return toolError(errors.New(serviceerrors.MessageOf(err))), nil, nil
		}
		return &mcp.CallToolResult{Content: content}, nil, nil
	})
}

func registerSandboxTools(server *mcp.Server, service *sandbox.Service, templates *kubecrud.Service[*v1alpha3.SandboxTemplate, *v1alpha3.SandboxTemplateList]) {
	if templates != nil {
		type input struct {
			Namespace string `json:"namespace,omitempty"`
		}
		type output struct {
			Templates []apiv1.ResourceReference `json:"templates"`
		}
		addSandboxTool(server, "list_sandbox_templates", "Discover SandboxTemplate namespace/name references visible to you. Does not report readiness or installed programs; inspect the template or verify programs after creation.", func(ctx context.Context, in input) (output, error) {
			values, err := templates.List(ctx, in.Namespace)
			result := output{Templates: make([]apiv1.ResourceReference, 0, len(values))}
			for _, value := range values {
				result.Templates = append(result.Templates, apiv1.ResourceReference{Namespace: value.Namespace, Name: value.Name})
			}
			return result, err
		})
	}
	if service == nil {
		return
	}
	addSandboxTool(server, "create_sandbox", "Create a temporary workspace from a prepared SandboxTemplate. Retain request_id and identical inputs for lifecycle retries. Check state, operation, and expires_at before guest calls. No network egress is currently allowed; files belong under /data/workspace.", func(ctx context.Context, in sandboxCreateInput) (sandboxSummary, error) {
		request := &apiv1.CreateSandboxRequest{SandboxTemplate: &apiv1.ResourceReference{Namespace: in.Namespace, Name: in.Template}, RequestId: in.RequestID, Name: in.Name}
		if in.TTLSeconds != 0 {
			request.Ttl = &durationpb.Duration{Seconds: in.TTLSeconds}
		}
		if err := protovalidate.Validate(request); err != nil {
			return sandboxSummary{}, err
		}
		value, err := service.Create(ctx, request)
		if err != nil {
			return sandboxSummary{}, err
		}
		return summarizeSandbox(value), nil
	})
	addSandboxTool(server, "list_sandboxes", "List your temporary workspaces", func(ctx context.Context, in sandboxListInput) (sandboxListOutput, error) {
		request := &apiv1.ListSandboxesRequest{Page: &apiv1.PageRequest{Limit: in.PageSize, PageToken: in.PageToken}}
		if err := protovalidate.Validate(request); err != nil {
			return sandboxListOutput{}, err
		}
		response, err := service.List(ctx, request)
		if err != nil {
			return sandboxListOutput{}, err
		}
		result := sandboxListOutput{Sandboxes: make([]sandboxSummary, 0, len(response.Sandboxes)), NextPageToken: response.GetPage().GetNextPageToken()}
		for _, value := range response.Sandboxes {
			result.Sandboxes = append(result.Sandboxes, summarizeSandbox(value))
		}
		return result, nil
	})
	for _, action := range []struct {
		name, description string
		call              func(context.Context, string) (*apiv1.Sandbox, error)
	}{
		{"get_sandbox", "Inspect state, operation, failure, and expiration. This only observes; repeat a pending lifecycle mutation to advance it.", service.Get},
		{"suspend_sandbox", "Suspend a workspace; running commands and transfers may be interrupted", service.Suspend},
		{"resume_sandbox", "Resume a workspace; previous guest process handles are no longer valid", service.Resume},
		{"delete_sandbox", "Delete a workspace and its files after retrieving needed artifacts. Retry the same deletion on transient failure; inspect state and operation to confirm completion.", service.Delete},
	} {
		addSandboxTool(server, action.name, action.description, func(ctx context.Context, in sandboxInput) (sandboxSummary, error) {
			if err := protovalidate.Validate(&apiv1.GetSandboxRequest{SandboxId: in.SandboxID}); err != nil {
				return sandboxSummary{}, err
			}
			value, err := action.call(ctx, in.SandboxID)
			if err != nil {
				return sandboxSummary{}, err
			}
			return summarizeSandbox(value), nil
		})
	}
	addSandboxTool(server, "start_sandbox_process", "Start once and retain process_id. This returns before completion; use get_sandbox_process and read_sandbox_outputs next. cwd defaults to /data/workspace; command is argv, not shell text. Retrying an uncertain start may execute the command twice.", func(ctx context.Context, in sandboxStartInput) (sandboxStartOutput, error) {
		request := &guestpb.StartProcessRequest{Command: in.Command, Cwd: in.CWD, Env: in.Env}
		result, err := service.StartProcess(ctx, in.SandboxID, request)
		return sandboxStartOutput{ProcessID: result.GetProcessId()}, err
	})
	addSandboxTool(server, "get_sandbox_process", "Inspect process state. exit_code is present only for EXITED. Read outputs and retrieve artifacts after completion.", func(ctx context.Context, in sandboxProcessInput) (sandboxProcessOutput, error) {
		result, err := service.GetProcess(ctx, in.SandboxID, &guestpb.GetProcessRequest{ProcessId: in.ProcessID})
		return summarizeProcess(result), err
	})
	addSandboxTool(server, "kill_sandbox_process", "Send SIGKILL to a sandbox process; use get_sandbox_process for its exit", func(ctx context.Context, in sandboxProcessInput) (sandboxProcessOutput, error) {
		result, err := service.SignalProcess(ctx, in.SandboxID, &guestpb.SignalProcessRequest{ProcessId: in.ProcessID, Signal: guestpb.Signal_SIGNAL_KILL})
		return summarizeProcess(result), err
	})
	addSandboxTool(server, "read_sandbox_outputs", "Read currently available stdout/stderr as base64, up to 1 MiB combined. Pass both returned byte offsets to continue. This does not wait for completion; check get_sandbox_process and read again after it finishes.", func(ctx context.Context, in sandboxOutputsInput) (sandboxOutputsOutput, error) {
		request := &guestpb.StreamProcessOutputRequest{ProcessId: in.ProcessID, StdoutOffset: in.StdoutOffset, StderrOffset: in.StderrOffset}
		result := sandboxOutputsOutput{StdoutOffset: in.StdoutOffset, StderrOffset: in.StderrOffset}
		var stdout, stderr []byte
		limit := errors.New("output limit reached")
		capOutput := func(data []byte) []byte {
			if remaining := sandboxToolBytes - len(stdout) - len(stderr); len(data) > remaining {
				result.Truncated = true
				return data[:remaining]
			}
			return data
		}
		err := service.StreamProcessOutput(ctx, in.SandboxID, request, func(output *guestpb.ProcessOutput) error {
			switch output := output.Output.(type) {
			case *guestpb.ProcessOutput_Stdout:
				data := capOutput(output.Stdout)
				stdout = append(stdout, data...)
				result.StdoutOffset += int64(len(data))
			case *guestpb.ProcessOutput_Stderr:
				data := capOutput(output.Stderr)
				stderr = append(stderr, data...)
				result.StderrOffset += int64(len(data))
			case *guestpb.ProcessOutput_Exit:
				return nil
			default:
				return fmt.Errorf("unknown guest process output %T", output)
			}
			if result.Truncated {
				return limit
			}
			return nil
		})
		if errors.Is(err, limit) {
			err = nil
		}
		result.StdoutBase64, result.StderrBase64 = base64.StdEncoding.EncodeToString(stdout), base64.StdEncoding.EncodeToString(stderr)
		return result, err
	})
	addSandboxToolContent(server, "read_sandbox_file", "Read a file. Text comes back as numbered lines from offset, up to limit lines or 32 KiB, with the offset to continue from. Lines are cut at 2000 bytes by default. To reread a cut line, set offset to its line number and increase max_line_bytes (up to 32768). PNG, JPEG and GIF images up to 10 MiB come back as images you can see. Other files are described rather than returned. Paths are absolute or relative to /data/workspace.", func(ctx context.Context, in sandboxReadInput) ([]mcp.Content, error) {
		file, sink := io.Pipe()
		defer file.Close()
		go func() {
			sink.CloseWithError(service.ReadFile(ctx, in.SandboxID, &guestpb.ReadFileRequest{Path: in.Path}, func(chunk *guestpb.ReadFileResponse) error {
				_, err := sink.Write(chunk.GetChunk())
				return err
			}))
		}()
		return readFileContent(file, in)
	})
	addSandboxTool(server, "write_sandbox_file", "Replace a file with decoded base64 data, up to 1 MiB. Paths are absolute or relative to /data/workspace. Verify bytes_written; interrupted writes may leave partial files. There is no append or offset input.", func(ctx context.Context, in sandboxWriteInput) (sandboxWriteOutput, error) {
		header := &guestpb.WriteFileRequest{Path: in.Path, Mode: in.Mode}
		if base64.StdEncoding.DecodedLen(len(in.DataBase64)) > sandboxToolBytes+2 {
			return sandboxWriteOutput{}, fmt.Errorf("file exceeds MCP 1 MiB limit")
		}
		data, err := base64.StdEncoding.DecodeString(in.DataBase64)
		if err != nil {
			return sandboxWriteOutput{}, fmt.Errorf("invalid base64: %w", err)
		}
		if len(data) > sandboxToolBytes {
			return sandboxWriteOutput{}, fmt.Errorf("file exceeds MCP 1 MiB limit")
		}
		result, err := service.WriteFile(ctx, in.SandboxID, func() (*guestpb.WriteFileRequest, error) {
			if header != nil {
				first := header
				header = nil
				return first, nil
			}
			if len(data) == 0 {
				return nil, io.EOF
			}
			n := min(len(data), 256<<10)
			chunk := &guestpb.WriteFileRequest{Chunk: data[:n]}
			data = data[n:]
			return chunk, nil
		})
		return sandboxWriteOutput{BytesWritten: result.GetBytesWritten()}, err
	})
}
