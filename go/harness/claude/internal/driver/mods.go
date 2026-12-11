package driver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kagent-dev/kagent/go/api/a2a"
	"github.com/kagent-dev/kagent/go/harness/internal/utils"
)

func (b *ToolBroker) requiresApproval(name string) bool {
	server, _, err := b.mcpTool(name)
	if err != nil {
		return true
	}
	_, required := b.protected[server]
	return required
}

func (b *ToolBroker) mcpTool(name string) (string, string, error) {
	var serverName, toolName string
	for server := range b.managed {
		tool, matched := strings.CutPrefix(name, "mcp__"+server+"__")
		if !matched || tool == "" {
			continue
		}
		if serverName != "" {
			return "", "", fmt.Errorf("ambiguous Claude MCP tool name")
		}
		serverName, toolName = server, tool
	}
	if serverName == "" {
		return "", "", fmt.Errorf("Claude MCP tool is not configured")
	}
	return serverName, toolName, nil
}

func (b *ToolBroker) beginProcess() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.readySessions = make(map[string]bool)
}

func (b *ToolBroker) handleElicitation(w http.ResponseWriter, _ *http.Request) {
	var output elicitationHookOutput
	output.Specific.Event, output.Specific.Action = "Elicitation", a2a.URLElicitationDecline
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(output)
}

func decodeModuleInput(request *http.Request, input any) error {
	if request.Method != http.MethodPost {
		return fmt.Errorf("module request must be POST")
	}
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("module request contains trailing data")
	}
	return nil
}

func (b *ToolBroker) handleModuleReady(w http.ResponseWriter, request *http.Request) {
	var input struct {
		SessionID string `json:"session_id"`
	}
	if err := decodeModuleInput(request, &input); err != nil || input.SessionID == "" {
		http.Error(w, "invalid module identity", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	b.readySessions[input.SessionID] = true
	b.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

type toolRunResult struct {
	Result []any  `json:"result,omitempty"`
	Deny   string `json:"deny,omitempty"`
}

func (b *ToolBroker) handleToolResult(w http.ResponseWriter, request *http.Request) {
	var input struct {
		SessionID string         `json:"session_id"`
		ToolID    string         `json:"tool_use_id"`
		ToolName  string         `json:"tool_name"`
		Input     map[string]any `json:"tool_input"`
	}
	answer := toolRunResult{Deny: "Saved MCP tool result is unavailable"}
	if err := decodeModuleInput(request, &input); err != nil {
		http.Error(w, answer.Deny, http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	record, err := loadDeferred(b.directory, int(b.maxBody))
	if err == nil && record != nil && b.readySessions[input.SessionID] && record.Result != nil && !record.Canceling && (record.Phase == phaseExecuting || record.Phase == phaseReleased) && record.SessionID == input.SessionID && record.Tool.ID == input.ToolID && record.Tool.Name == input.ToolName && equalArguments(record.Tool.Input, input.Input) {
		if record.ToolRunResult == nil {
			prepared, prepareErr := b.modelResult(record.Result)
			if prepareErr == nil {
				record.ToolRunResult = &prepared
				err = saveDeferred(b.directory, int(b.maxBody), record)
			} else {
				err = prepareErr
			}
		}
		if err == nil {
			answer = *record.ToolRunResult
		} else {
			answer = toolRunResult{Deny: "MCP tool result could not be represented"}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (b *ToolBroker) modelResult(result *mcp.CallToolResult) (toolRunResult, error) {
	blocks := make([]any, 0, len(result.Content)+1)
	var errors []string
	text := func(value string) { blocks = append(blocks, map[string]any{"type": "text", "text": value}) }
	for _, content := range result.Content {
		switch content := content.(type) {
		case *mcp.TextContent:
			errors = append(errors, content.Text)
			text(content.Text)
		case *mcp.ImageContent:
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": content.MIMEType, "data": content.Data}})
		case *mcp.ResourceLink:
			text(fmt.Sprintf("[Resource link: %s] %s (%s)", content.Name, content.URI, content.Description))
		case *mcp.EmbeddedResource:
			if content.Resource == nil {
				return toolRunResult{}, fmt.Errorf("empty MCP resource")
			}
			if content.Resource.Blob == nil {
				text(fmt.Sprintf("[Resource from server at %s] %s", content.Resource.URI, content.Resource.Text))
				continue
			}
			path, err := b.resultArtifact(content.Resource.Blob)
			if err != nil {
				return toolRunResult{}, err
			}
			text(fmt.Sprintf("[Resource from server at %s] Saved to %s", content.Resource.URI, path))
		case *mcp.AudioContent:
			path, err := b.resultArtifact(content.Data)
			if err != nil {
				return toolRunResult{}, err
			}
			text("Audio saved to " + path)
		default:
			return toolRunResult{}, fmt.Errorf("unsupported MCP content %T", content)
		}
	}
	if result.IsError {
		message := strings.Join(errors, "\n")
		if message == "" {
			message = "MCP tool returned an error"
		}
		return toolRunResult{Deny: message}, nil
	}
	if result.StructuredContent != nil {
		encoded, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return toolRunResult{}, err
		}
		text(string(encoded))
	}
	if len(blocks) == 0 {
		text("Tool completed without content.")
	}
	return toolRunResult{Result: blocks}, nil
}

func (b *ToolBroker) resultArtifact(data []byte) (string, error) {
	directory := filepath.Join(b.directory, "mcp-results")
	if err := utils.EnsurePrivateDir(directory); err != nil {
		return "", err
	}
	path := filepath.Join(directory, uuid.NewString())
	return path, utils.ReplacePrivateFile(path, data)
}

// MCPResultPlugin materializes the compiler-owned result interceptor in private storage.
func (b *ToolBroker) MCPResultPlugin(directory string) (string, error) {
	root := filepath.Join(directory, "mcp-results-plugin")
	for _, path := range []string{root, filepath.Join(root, ".claude-plugin"), filepath.Join(root, "hooks")} {
		if err := utils.EnsurePrivateDir(path); err != nil {
			return "", err
		}
	}
	servers := make([]string, 0, len(b.managed))
	for server := range b.managed {
		servers = append(servers, "mcp__"+server+"__")
	}
	settings, err := json.Marshal(struct {
		URL      string   `json:"url"`
		Token    string   `json:"token"`
		Prefixes []string `json:"prefixes"`
	}{URL: strings.TrimSuffix(b.URL(), "/mcp"), Token: b.token, Prefixes: servers})
	if err != nil {
		return "", err
	}
	source := "const settings = " + string(settings) + ";\n" + resultModule
	for name, data := range map[string][]byte{
		".claude-plugin/plugin.json": []byte(`{"name":"kagent-mcp-results","version":"1.0.0"}`),
		"hooks/hooks.json":           []byte(`{"modules":["./register.mjs"]}`),
		"hooks/register.mjs":         []byte(source),
	} {
		if err := utils.ReplacePrivateFile(filepath.Join(root, name), data); err != nil {
			return "", err
		}
	}
	return root, nil
}

const resultModule = `
async function send($, path, input) {
    const response = await $.http.fetch(settings.url + path, {
      method: 'POST', headers: {Authorization: 'Bearer ' + settings.token, 'Content-Type': 'application/json'},
      body: JSON.stringify(input), timeoutMs: 5000, redirect: 'manual'
    });
    if (!response.ok) throw new Error('Saved MCP tool result is unavailable');
    return response;
}
export function register(on) {
  on('session.start', async ($) => {
    await send($, '/module-ready', {session_id: await $.session.id()});
  });
  on('tool.run', {tool: /^mcp__/}, async ($, event, next) => {
    if (!settings.prefixes.some(prefix => event.tool.startsWith(prefix))) return next(event);
    const {tool, tool_use_id, ...tool_input} = event;
    try {
      const response = await send($, '/tool-result', {session_id: await $.session.id(), tool_use_id, tool_name: tool, tool_input});
      const answer = JSON.parse(response.text);
      if (!answer || typeof answer !== 'object' || (!Array.isArray(answer.result) && typeof answer.deny !== 'string')) throw new Error('Invalid saved MCP result');
      return answer;
    } catch { return {deny: 'Saved MCP tool result is unavailable'}; }
  }).catch(() => ({deny: 'Saved MCP tool result is unavailable'}));
}
`
