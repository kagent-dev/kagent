package mcp

import (
	"context"

	"buf.build/go/protovalidate"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/types"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubecrud"
)

type listAgentsInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"Agent namespace; omit to list all visible namespaces"`
	PageSize  int32  `json:"page_size,omitempty" jsonschema:"Maximum number of Agents to return (1-100); omit or use 0 for all"`
	PageToken string `json:"page_token,omitempty" jsonschema:"Token returned by a previous call; keep the same namespace filter"`
}

type listAgentsOutput struct {
	Agents        []agentReference `json:"agents"`
	NextPageToken string           `json:"next_page_token,omitempty"`
}

func (h *Handler) listAgents(ctx context.Context, _ *mcp.CallToolRequest, input listAgentsInput) (*mcp.CallToolResult, listAgentsOutput, error) {
	request := &apiv1.ListAgentsRequest{
		Namespace: input.Namespace,
		Page:      &apiv1.PageRequest{Limit: input.PageSize, PageToken: input.PageToken},
	}
	if err := protovalidate.Validate(request); err != nil {
		return toolError(err), listAgentsOutput{}, nil
	}
	items, err := h.agents.List(ctx, request.GetNamespace())
	if err != nil {
		return toolError(err), listAgentsOutput{}, nil
	}
	items, next, err := kubecrud.Page(items, int(request.GetPage().GetLimit()), request.GetPage().GetPageToken())
	if err != nil {
		return toolError(err), listAgentsOutput{}, nil
	}
	templates, err := h.referencedTemplateDescriptions(ctx, items)
	if err != nil {
		return toolError(err), listAgentsOutput{}, nil
	}
	output := listAgentsOutput{Agents: make([]agentReference, 0, len(items)), NextPageToken: next}
	for _, item := range items {
		output.Agents = append(output.Agents, agentReference{Namespace: item.Namespace, Name: item.Name, Description: agentDescription(item, templates)})
	}
	// Let the SDK include the references and continuation token in text content too.
	return nil, output, nil
}

func (h *Handler) referencedTemplateDescriptions(ctx context.Context, agents []*v1alpha3.Agent) (map[types.NamespacedName]string, error) {
	descriptions := map[types.NamespacedName]string{}
	listed := map[string]bool{}
	for _, agent := range agents {
		if agent.Spec.Template.Ref == nil || listed[agent.Namespace] {
			continue
		}
		listed[agent.Namespace] = true
		templates, err := h.agentTemplates.List(ctx, agent.Namespace)
		if err != nil {
			return nil, err
		}
		for _, template := range templates {
			descriptions[types.NamespacedName{Namespace: template.Namespace, Name: template.Name}] = template.Spec.Description
		}
	}
	return descriptions, nil
}

func agentDescription(agent *v1alpha3.Agent, templates map[types.NamespacedName]string) string {
	if inline := agent.Spec.Template.Inline; inline != nil {
		return inline.Description
	}
	if ref := agent.Spec.Template.Ref; ref != nil {
		return templates[types.NamespacedName{Namespace: agent.Namespace, Name: ref.Name}]
	}
	return ""
}
