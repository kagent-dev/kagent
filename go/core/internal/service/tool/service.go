package tool

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kagent-dev/kagent/go/api/v1alpha3"
	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/kubeauth"
	"github.com/kagent-dev/kagent/go/core/internal/service/secretmaterial"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/utils"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"github.com/kagent-dev/kagent/go/pkg/logging"
)

type ServerType string

const ServerTypeRemoteMCPServer ServerType = "RemoteMCPServer"

const toolServerResource = "ToolServer"

var remoteMCPServerGVK = v1alpha3.GroupVersion.WithKind(string(ServerTypeRemoteMCPServer))

type DiscoveryStore interface {
	ListTools(context.Context) ([]database.Tool, error)
	ListToolServers(context.Context) ([]database.ToolServer, error)
}

type MCPClient interface {
	ListTools(context.Context, MCPServerRef) ([]MCPAppTool, error)
	CallTool(context.Context, MCPServerRef, string, any) (*mcp.CallToolResult, error)
	ReadResource(context.Context, MCPServerRef, string) (*mcp.ReadResourceResult, error)
}

type Service struct {
	kubeClient       client.Client //nolint:forbidigo // TODO(#3235): migrate to apiclient.Client
	discoveryStore   DiscoveryStore
	authorizer       auth.CollectionAuthorizer
	defaultNamespace string
	mcpClient        MCPClient
}

type ToolServer struct {
	Ref             string
	GroupKind       string
	DiscoveredTools []*v1alpha3.MCPTool
}

type CreateToolServerRequest struct {
	Type            ServerType
	RemoteMCPServer *v1alpha3.RemoteMCPServer
	Secrets         []secretmaterial.Material
}

type MCPServerRef struct {
	Ref       types.NamespacedName
	GroupKind string
}

type MCPAppTool struct {
	Name          string
	Description   string
	InputSchema   any
	UIResourceURI string
	Meta          map[string]any
}

func NewService(
	kubeClient client.Client, //nolint:forbidigo // TODO(#3235): migrate to apiclient.Client
	discoveryStore DiscoveryStore,
	authorizer auth.CollectionAuthorizer,
	defaultNamespace string,
	mcpClient MCPClient,
) *Service {
	if mcpClient == nil && kubeClient != nil {
		mcpClient = NewRuntimeMCPClient(kubeClient)
	}
	return &Service{
		kubeClient:       kubeClient,
		discoveryStore:   discoveryStore,
		authorizer:       authorizer,
		defaultNamespace: defaultNamespace,
		mcpClient:        mcpClient,
	}
}

func (s *Service) ListTools(ctx context.Context) ([]database.Tool, error) {
	servers, err := s.visibleServers(ctx)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return []database.Tool{}, nil
	}
	tools, err := s.discoveryStore.ListTools(ctx)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to list tools", err)
	}
	visible := make(map[[2]string]struct{}, len(servers))
	for _, server := range servers {
		visible[[2]string{server.Name, server.GroupKind}] = struct{}{}
	}
	result := make([]database.Tool, 0, len(tools))
	for _, tool := range tools {
		if _, ok := visible[[2]string{tool.ServerName, tool.GroupKind}]; ok {
			result = append(result, tool)
		}
	}
	return result, nil
}

// ListToolServers lists every visible server, or with referencingNamespace set,
// only the RemoteMCPServers an agent there may bind under allowedNamespaces.
func (s *Service) ListToolServers(ctx context.Context, referencingNamespace string) ([]ToolServer, error) {
	servers, err := s.visibleServers(ctx)
	if err != nil {
		return nil, err
	}
	if referencingNamespace != "" && len(servers) > 0 {
		servers, err = s.referenceableServers(ctx, servers, referencingNamespace)
		if err != nil {
			return nil, err
		}
	}
	if len(servers) == 0 {
		return []ToolServer{}, nil
	}
	tools, err := s.discoveryStore.ListTools(ctx)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to list tools from database", err)
	}
	byServer := make(map[[2]string][]*v1alpha3.MCPTool)
	for _, tool := range tools {
		key := [2]string{tool.ServerName, tool.GroupKind}
		byServer[key] = append(byServer[key], &v1alpha3.MCPTool{Name: tool.ID, Description: tool.Description})
	}
	result := make([]ToolServer, 0, len(servers))
	for _, server := range servers {
		discovered := byServer[[2]string{server.Name, server.GroupKind}]
		if discovered == nil {
			discovered = []*v1alpha3.MCPTool{}
		}
		result = append(result, ToolServer{Ref: server.Name, GroupKind: server.GroupKind, DiscoveredTools: discovered})
	}
	return result, nil
}

// Both discovery APIs authorize the owning server before returning tool metadata.
// A tool's name alone cannot establish its parent: kind is part of the join even
// though a policy grant intentionally covers kinds at the same namespace/name.
func (s *Service) visibleServers(ctx context.Context) ([]database.ToolServer, error) {
	matcher, err := kubeauth.CollectionMatcher(ctx, s.authorizer, toolServerResource)
	if err != nil {
		return nil, err
	}
	if matcher.Empty() {
		return []database.ToolServer{}, nil
	}
	servers, err := s.discoveryStore.ListToolServers(ctx)
	if err != nil {
		return nil, serviceerrors.NewInternal("Failed to list ToolServers from database", err)
	}
	result := make([]database.ToolServer, 0, len(servers))
	for _, server := range servers {
		namespace, name, ok := strings.Cut(server.Name, "/")
		if !ok || len(utilvalidation.IsDNS1123Label(namespace)) != 0 || len(utilvalidation.IsDNS1123Subdomain(name)) != 0 {
			continue
		}
		if !supportedDiscoveryKind(server.GroupKind) {
			continue
		}
		identity := &metav1.ObjectMeta{Namespace: namespace, Name: name}
		if matcher.Matches(identity) {
			result = append(result, server)
		}
	}
	return result, nil
}

// referenceableServers applies the same allowedNamespaces check the translator
// uses when it resolves an agent's MCP server reference.
func (s *Service) referenceableServers(ctx context.Context, servers []database.ToolServer, source string) ([]database.ToolServer, error) {
	remoteServers := &v1alpha3.RemoteMCPServerList{}
	if err := s.kubeClient.List(ctx, remoteServers); err != nil {
		return nil, serviceerrors.NewInternal("Failed to list RemoteMCPServers", err)
	}
	policies := make(map[string]*v1alpha3.AllowedNamespaces, len(remoteServers.Items))
	for _, server := range remoteServers.Items {
		policies[server.Namespace+"/"+server.Name] = server.Spec.AllowedNamespaces
	}
	var sourceNamespace *corev1.Namespace
	sourceObserved := false
	result := make([]database.ToolServer, 0, len(servers))
	for _, server := range servers {
		policy, exists := policies[server.Name]
		if server.GroupKind != remoteMCPServerGVK.GroupKind().String() || !exists {
			continue
		}
		if policy != nil && policy.From == v1alpha3.NamespacesFromSelector && !sourceObserved {
			sourceObserved = true
			var err error
			if sourceNamespace, err = s.observeNamespace(ctx, source); err != nil {
				return nil, err
			}
		}
		targetNamespace, _, _ := strings.Cut(server.Name, "/")
		// A policy that cannot be evaluated denies, as it does in the translator.
		if allowed, err := policy.AllowsNamespaceMetadata(source, targetNamespace, sourceNamespace); err == nil && allowed {
			result = append(result, server)
		}
	}
	return result, nil
}

// observeNamespace returns nil when the namespace is absent or unreadable. The
// field-selected list covers RBAC that grants only list and watch by resourceNames.
func (s *Service) observeNamespace(ctx context.Context, name string) (*corev1.Namespace, error) {
	namespace := &corev1.Namespace{}
	err := s.kubeClient.Get(ctx, types.NamespacedName{Name: name}, namespace)
	if err == nil {
		return namespace, nil
	}
	if apierrors.IsForbidden(err) {
		namespaces := &corev1.NamespaceList{}
		err = s.kubeClient.List(ctx, namespaces, client.MatchingFields{metav1.ObjectNameField: name})
		if err == nil && len(namespaces.Items) > 0 {
			return &namespaces.Items[0], nil
		}
	}
	if err == nil || apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return nil, nil
	}
	return nil, serviceerrors.NewInternal("Failed to read namespace "+name, err)
}

func supportedDiscoveryKind(groupKind string) bool {
	return groupKind == remoteMCPServerGVK.GroupKind().String() || groupKind == "Service"
}

func (s *Service) CreateToolServer(ctx context.Context, request CreateToolServerRequest) (client.Object, error) {
	supportedTypes := s.supportedServerTypes()
	if !slices.Contains(supportedTypes, request.Type) {
		return nil, serviceerrors.NewInvalidArgument(
			fmt.Sprintf("Invalid tool server type. Must be one of %s", joinServerTypes(supportedTypes)),
			nil,
		)
	}

	var owner client.Object
	var gvk schema.GroupVersionKind
	switch request.Type {
	case ServerTypeRemoteMCPServer:
		if request.RemoteMCPServer == nil {
			return nil, serviceerrors.NewInvalidArgument("RemoteMCPServer data is required when type is RemoteMCPServer", nil)
		}
		owner = request.RemoteMCPServer
		gvk = remoteMCPServerGVK
	}

	ref, err := normalizeCreateRef(owner, s.defaultNamespace)
	if err != nil {
		return nil, serviceerrors.NewInvalidArgument("Invalid ToolServer metadata", err)
	}
	if err := s.authorize(ctx, auth.VerbCreate, auth.Resource{Type: toolServerResource, Namespace: ref.Namespace, Name: ref.Name}); err != nil {
		return nil, err
	}
	if err := secretmaterial.ValidateMaterials(request.Secrets); err != nil {
		return nil, err
	}

	if err := s.kubeClient.Create(ctx, owner); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil, serviceerrors.NewAlreadyExists(string(request.Type)+" already exists", err)
		}
		return nil, serviceerrors.NewInternal("Failed to create "+string(request.Type)+" in Kubernetes", err)
	}
	if err := secretmaterial.CreateCompanionSecrets(ctx, s.kubeClient, owner, gvk, request.Secrets); err != nil {
		if rollbackErr := secretmaterial.RollbackOwnerOnCreateFailure(ctx, s.kubeClient, owner); rollbackErr != nil {
			logging.FromContext(ctx).ErrorContext(ctx, "failed to roll back tool server after companion secret failure", "error", rollbackErr)
		}
		return nil, err
	}
	return owner, nil
}

func (s *Service) DeleteToolServer(ctx context.Context, ref types.NamespacedName) error {
	if ref.Namespace == "" || ref.Name == "" {
		return serviceerrors.NewInvalidArgument("ToolServer namespace and name are required", nil)
	}
	if err := s.authorize(ctx, auth.VerbDelete, auth.Resource{Type: toolServerResource, Namespace: ref.Namespace, Name: ref.Name}); err != nil {
		return err
	}

	servers, err := s.discoveryStore.ListToolServers(ctx)
	if err != nil {
		return serviceerrors.NewInternal("Failed to list tool servers from database", err)
	}
	groupKind := ""
	for _, server := range servers {
		if server.Name != ref.String() || !supportedDiscoveryKind(server.GroupKind) {
			continue
		}
		if groupKind != "" && groupKind != server.GroupKind {
			return serviceerrors.NewFailedPrecondition("ToolServer reference matches multiple resource kinds", nil)
		}
		groupKind = server.GroupKind
	}
	if groupKind == "" {
		return serviceerrors.NewNotFound("ToolServer not found", nil)
	}

	var object client.Object
	switch groupKind {
	case remoteMCPServerGVK.GroupKind().String():
		object = &v1alpha3.RemoteMCPServer{}
	case "Service":
		object = &corev1.Service{}
	default:
		return serviceerrors.NewInvalidArgument("Unknown tool server type", nil)
	}
	if err := s.kubeClient.Get(ctx, ref, object); err != nil {
		if apierrors.IsNotFound(err) {
			return serviceerrors.NewNotFound(objectKindName(object)+" not found", err)
		}
		return serviceerrors.NewInternal("Failed to get "+objectKindName(object), err)
	}
	if err := s.kubeClient.Delete(ctx, object); err != nil {
		return serviceerrors.NewInternal("Failed to delete "+objectKindName(object)+" from Kubernetes", err)
	}
	return nil
}

func (s *Service) ListToolServerTypes(ctx context.Context) ([]ServerType, error) {
	if err := requireSession(ctx); err != nil {
		return nil, err
	}
	return s.supportedServerTypes(), nil
}

func (s *Service) ListMCPAppTools(ctx context.Context, ref MCPServerRef) ([]MCPAppTool, error) {
	if err := s.authorizeMCP(ctx, auth.VerbGet, ref); err != nil {
		return nil, err
	}
	if s.mcpClient == nil {
		return nil, serviceerrors.NewFailedPrecondition("MCP client is not configured", nil)
	}
	tools, err := s.mcpClient.ListTools(ctx, ref)
	if err != nil {
		return nil, normalizeMCPError("Failed to list MCP tools", err)
	}
	return tools, nil
}

func (s *Service) CallMCPAppTool(ctx context.Context, ref MCPServerRef, toolName string, arguments any) (*mcp.CallToolResult, error) {
	if err := s.authorizeMCP(ctx, auth.VerbCreate, ref); err != nil {
		return nil, err
	}
	if strings.TrimSpace(toolName) == "" {
		return nil, serviceerrors.NewInvalidArgument("MCP tool name is required", nil)
	}
	if s.mcpClient == nil {
		return nil, serviceerrors.NewFailedPrecondition("MCP client is not configured", nil)
	}
	result, err := s.mcpClient.CallTool(ctx, ref, toolName, arguments)
	if err != nil {
		return nil, normalizeMCPError("Failed to call MCP tool", err)
	}
	return result, nil
}

func (s *Service) ReadMCPAppResource(ctx context.Context, ref MCPServerRef, uri string) (*mcp.ReadResourceResult, error) {
	if err := s.authorizeMCP(ctx, auth.VerbGet, ref); err != nil {
		return nil, err
	}
	if uri == "" {
		return nil, serviceerrors.NewInvalidArgument("Missing required uri", nil)
	}
	if !strings.HasPrefix(uri, "ui://") {
		return nil, serviceerrors.NewInvalidArgument("MCP Apps resources must use ui:// URIs", nil)
	}
	if s.mcpClient == nil {
		return nil, serviceerrors.NewFailedPrecondition("MCP client is not configured", nil)
	}
	result, err := s.mcpClient.ReadResource(ctx, ref, uri)
	if err != nil {
		return nil, normalizeMCPError("Failed to read MCP resource", err)
	}
	return result, nil
}

func (s *Service) supportedServerTypes() []ServerType {
	return []ServerType{ServerTypeRemoteMCPServer}
}

func (s *Service) authorizeMCP(ctx context.Context, verb auth.Verb, ref MCPServerRef) error {
	if ref.Ref.Namespace == "" || ref.Ref.Name == "" {
		return serviceerrors.NewInvalidArgument("ToolServer namespace and name are required", nil)
	}
	return s.authorize(ctx, verb, auth.Resource{Type: toolServerResource, Namespace: ref.Ref.Namespace, Name: ref.Ref.Name})
}

func (s *Service) authorize(ctx context.Context, verb auth.Verb, resource auth.Resource) error {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok || session == nil {
		return serviceerrors.NewUnauthenticated("Failed to get authenticated principal", fmt.Errorf("no session found"))
	}
	if err := s.authorizer.Check(ctx, session.Principal(), verb, resource); err != nil {
		return serviceerrors.NewPermissionDenied("Not authorized", err)
	}
	return nil
}

func requireSession(ctx context.Context) error {
	session, ok := auth.AuthSessionFrom(ctx)
	if !ok || session == nil {
		return serviceerrors.NewUnauthenticated("Failed to get authenticated principal", fmt.Errorf("no session found"))
	}
	return nil
}

func normalizeCreateRef(object client.Object, defaultNamespace string) (types.NamespacedName, error) {
	namespace := object.GetNamespace()
	if namespace == "" {
		namespace = defaultNamespace
	}
	ref, err := utils.ParseRefString(object.GetName(), namespace)
	if err != nil {
		return types.NamespacedName{}, err
	}
	object.SetNamespace(ref.Namespace)
	object.SetName(ref.Name)
	return ref, nil
}

func joinServerTypes(serverTypes []ServerType) string {
	values := make([]string, 0, len(serverTypes))
	for _, serverType := range serverTypes {
		values = append(values, string(serverType))
	}
	return strings.Join(values, ", ")
}

func objectKindName(object client.Object) string {
	switch object.(type) {
	case *v1alpha3.RemoteMCPServer:
		return "RemoteMCPServer"
	case *corev1.Service:
		return "Service"
	default:
		return "ToolServer"
	}
}

func normalizeMCPError(message string, err error) error {
	if serviceerrors.CodeOf(err) != "" {
		return err
	}
	return serviceerrors.NewInternal(message, err)
}
