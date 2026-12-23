package grpcserver

import (
	"maps"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	guestpb "github.com/agent-substrate/env/proto/ateenv/v1alpha"
	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	runtimev1 "github.com/kagent-dev/kagent/go/api/gen/kagent/runtime/v1"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

type MethodPolicies map[string]auth.AccessMode

func DefaultMethodPolicies() MethodPolicies {
	policies := MethodPolicies{
		runtimev1.BootstrapService_GetBootstrapConfig_FullMethodName:    auth.AccessRead,
		apiv1.AgentIdentityService_ResolveAgentIdentity_FullMethodName:  auth.AccessRead,
		apiv1.SystemService_GetVersion_FullMethodName:                   auth.AccessPublic,
		apiv1.SystemService_GetCurrentUser_FullMethodName:               auth.AccessRead,
		apiv1.SystemService_ListNamespaces_FullMethodName:               auth.AccessRead,
		apiv1.SystemService_GetSubstrateSummary_FullMethodName:          auth.AccessRead,
		apiv1.SystemService_ListSubstrateActors_FullMethodName:          auth.AccessRead,
		apiv1.SystemService_ListSubstrateWorkers_FullMethodName:         auth.AccessRead,
		apiv1.SystemService_ListWorkerPools_FullMethodName:              auth.AccessRead,
		apiv1.ModelService_ListModelConfigs_FullMethodName:              auth.AccessRead,
		apiv1.ModelService_GetModelConfig_FullMethodName:                auth.AccessRead,
		apiv1.ModelService_CreateModelConfig_FullMethodName:             auth.AccessCreate,
		apiv1.ModelService_UpdateModelConfig_FullMethodName:             auth.AccessUpdate,
		apiv1.ModelService_DeleteModelConfig_FullMethodName:             auth.AccessDelete,
		apiv1.ModelService_ListSupportedModelProviders_FullMethodName:   auth.AccessRead,
		apiv1.ModelService_ListConfiguredProviders_FullMethodName:       auth.AccessRead,
		apiv1.ModelService_ListProviderModels_FullMethodName:            auth.AccessRead,
		apiv1.ModelService_ListSupportedModels_FullMethodName:           auth.AccessRead,
		apiv1.ToolService_ListTools_FullMethodName:                      auth.AccessRead,
		apiv1.ToolService_ListToolServers_FullMethodName:                auth.AccessRead,
		apiv1.ToolService_CreateToolServer_FullMethodName:               auth.AccessCreate,
		apiv1.ToolService_DeleteToolServer_FullMethodName:               auth.AccessDelete,
		apiv1.ToolService_ListToolServerTypes_FullMethodName:            auth.AccessRead,
		apiv1.ToolService_ListMCPAppTools_FullMethodName:                auth.AccessRead,
		apiv1.ToolService_CallMCPAppTool_FullMethodName:                 auth.AccessCreate,
		apiv1.ToolService_ReadMCPAppResource_FullMethodName:             auth.AccessRead,
		apiv1.PromptTemplateService_ListPromptTemplates_FullMethodName:  auth.AccessRead,
		apiv1.PromptTemplateService_GetPromptTemplate_FullMethodName:    auth.AccessRead,
		apiv1.PromptTemplateService_CreatePromptTemplate_FullMethodName: auth.AccessCreate,
		apiv1.PromptTemplateService_UpdatePromptTemplate_FullMethodName: auth.AccessUpdate,
		apiv1.PromptTemplateService_DeletePromptTemplate_FullMethodName: auth.AccessDelete,
		grpc_health_v1.Health_Check_FullMethodName:                      auth.AccessPublic,
		grpc_health_v1.Health_List_FullMethodName:                       auth.AccessPublic,
		grpc_health_v1.Health_Watch_FullMethodName:                      auth.AccessPublic,
		// Reflection describes every registered service, including consumer
		// extensions, so it follows the configured authentication. Insecure mode
		// still answers anonymous callers.
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo":      auth.AccessRead,
		"/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo": auth.AccessRead,
		apiv1.AgentService_ListAgents_FullMethodName:                     auth.AccessRead,
		apiv1.AgentService_GetAgent_FullMethodName:                       auth.AccessRead,
		apiv1.AgentService_CreateAgent_FullMethodName:                    auth.AccessCreate,
		apiv1.AgentService_UpdateAgent_FullMethodName:                    auth.AccessUpdate,
		apiv1.AgentService_DeleteAgent_FullMethodName:                    auth.AccessDelete,
		apiv1.AgentTemplateService_ListAgentTemplates_FullMethodName:     auth.AccessRead,
		apiv1.AgentTemplateService_GetAgentTemplate_FullMethodName:       auth.AccessRead,
		apiv1.AgentTemplateService_CreateAgentTemplate_FullMethodName:    auth.AccessCreate,
		apiv1.AgentTemplateService_UpdateAgentTemplate_FullMethodName:    auth.AccessUpdate,
		apiv1.AgentTemplateService_DeleteAgentTemplate_FullMethodName:    auth.AccessDelete,
		apiv1.HarnessService_ListHarnesses_FullMethodName:                auth.AccessRead,
		apiv1.HarnessService_CreateHarness_FullMethodName:                auth.AccessCreate,
		apiv1.HarnessService_UpdateHarness_FullMethodName:                auth.AccessUpdate,
		apiv1.HarnessService_DeleteHarness_FullMethodName:                auth.AccessDelete,

		apiv1.SandboxTemplateService_ListSandboxTemplates_FullMethodName:  auth.AccessRead,
		apiv1.SandboxTemplateService_CreateSandboxTemplate_FullMethodName: auth.AccessCreate,
		apiv1.SandboxTemplateService_DeleteSandboxTemplate_FullMethodName: auth.AccessDelete,

		apiv1.EgressPolicyService_ListEgressPolicies_FullMethodName: auth.AccessRead,
		apiv1.EgressPolicyService_GetEgressPolicy_FullMethodName:    auth.AccessRead,
		apiv1.EgressPolicyService_CreateEgressPolicy_FullMethodName: auth.AccessCreate,
		apiv1.EgressPolicyService_UpdateEgressPolicy_FullMethodName: auth.AccessUpdate,
		apiv1.EgressPolicyService_DeleteEgressPolicy_FullMethodName: auth.AccessDelete,

		// Apply creates an entry or replaces it, and is classed as an update.
		apiv1.CatalogService_ListModels_FullMethodName:            auth.AccessRead,
		apiv1.CatalogService_ApplyModel_FullMethodName:            auth.AccessUpdate,
		apiv1.CatalogService_DeleteModel_FullMethodName:           auth.AccessDelete,
		apiv1.CatalogService_ListMCPServers_FullMethodName:        auth.AccessRead,
		apiv1.CatalogService_ApplyMCPServer_FullMethodName:        auth.AccessUpdate,
		apiv1.CatalogService_DeleteMCPServer_FullMethodName:       auth.AccessDelete,
		apiv1.CatalogService_ListCatalogResources_FullMethodName:  auth.AccessRead,
		apiv1.CatalogService_ApplyCatalogResource_FullMethodName:  auth.AccessUpdate,
		apiv1.CatalogService_DeleteCatalogResource_FullMethodName: auth.AccessDelete,
	}
	policies[apiv1.SessionService_CreateSession_FullMethodName] = auth.AccessCreate
	policies[apiv1.SessionService_GetSession_FullMethodName] = auth.AccessRead
	policies[apiv1.SessionService_ListSessions_FullMethodName] = auth.AccessRead
	// A rename is the only write on this service that is not a lifecycle
	// operation, and it must not inherit the read mode its neighbours carry.
	policies[apiv1.SessionService_UpdateSessionName_FullMethodName] = auth.AccessUpdate
	policies[apiv1.SessionService_RevertSession_FullMethodName] = auth.AccessUpdate
	policies[apiv1.SessionService_UpgradeSession_FullMethodName] = auth.AccessUpdate
	policies[apiv1.SessionService_DeleteSession_FullMethodName] = auth.AccessDelete
	policies[apiv1.SessionService_CreateSessionShare_FullMethodName] = auth.AccessCreate
	policies[apiv1.SessionService_ListSessionShares_FullMethodName] = auth.AccessRead
	policies[apiv1.SessionService_RevokeSessionShare_FullMethodName] = auth.AccessDelete
	policies[apiv1.CheckpointService_CreateCheckpoint_FullMethodName] = auth.AccessCreate
	policies[apiv1.CheckpointService_GetCheckpoint_FullMethodName] = auth.AccessRead
	policies[apiv1.CheckpointService_ListCheckpoints_FullMethodName] = auth.AccessRead
	policies[apiv1.CheckpointService_DeleteCheckpoint_FullMethodName] = auth.AccessDelete
	policies[apiv1.CheckpointService_ForkSession_FullMethodName] = auth.AccessCreate
	policies[apiv1.CheckpointService_UpdateCheckpointName_FullMethodName] = auth.AccessUpdate
	policies[a2apb.A2AService_SendMessage_FullMethodName] = auth.AccessCreate
	policies[a2apb.A2AService_SendStreamingMessage_FullMethodName] = auth.AccessCreate
	policies[a2apb.A2AService_GetTask_FullMethodName] = auth.AccessRead
	policies[a2apb.A2AService_ListTasks_FullMethodName] = auth.AccessRead
	policies[a2apb.A2AService_CancelTask_FullMethodName] = auth.AccessUpdate
	policies[a2apb.A2AService_SubscribeToTask_FullMethodName] = auth.AccessRead
	policies[a2apb.A2AService_CreateTaskPushNotificationConfig_FullMethodName] = auth.AccessCreate
	policies[a2apb.A2AService_GetTaskPushNotificationConfig_FullMethodName] = auth.AccessRead
	policies[a2apb.A2AService_ListTaskPushNotificationConfigs_FullMethodName] = auth.AccessRead
	policies[a2apb.A2AService_DeleteTaskPushNotificationConfig_FullMethodName] = auth.AccessDelete
	policies[a2apb.A2AService_GetExtendedAgentCard_FullMethodName] = auth.AccessRead
	policies[apiv1.ScheduledRunService_CreateScheduledRun_FullMethodName] = auth.AccessCreate
	policies[apiv1.ScheduledRunService_GetScheduledRun_FullMethodName] = auth.AccessRead
	policies[apiv1.ScheduledRunService_UpdateScheduledRun_FullMethodName] = auth.AccessUpdate
	policies[apiv1.ScheduledRunService_DeleteScheduledRun_FullMethodName] = auth.AccessDelete
	policies[apiv1.ScheduledRunService_TriggerScheduledRun_FullMethodName] = auth.AccessCreate
	policies[apiv1.ScheduledRunService_ListScheduledRuns_FullMethodName] = auth.AccessRead
	policies[apiv1.ScheduledRunService_GetScheduledRunExecution_FullMethodName] = auth.AccessRead
	policies[apiv1.ScheduledRunService_ListScheduledRunExecutions_FullMethodName] = auth.AccessRead
	policies[apiv1.SandboxService_CreateSandbox_FullMethodName] = auth.AccessCreate
	policies[apiv1.SandboxService_GetSandbox_FullMethodName] = auth.AccessRead
	policies[apiv1.SandboxService_ListSandboxes_FullMethodName] = auth.AccessRead
	policies[apiv1.SandboxService_SuspendSandbox_FullMethodName] = auth.AccessUpdate
	policies[apiv1.SandboxService_ResumeSandbox_FullMethodName] = auth.AccessUpdate
	policies[apiv1.SandboxService_DeleteSandbox_FullMethodName] = auth.AccessDelete
	policies[guestpb.ProcessService_StartProcess_FullMethodName] = auth.AccessCreate
	policies[guestpb.ProcessService_GetProcess_FullMethodName] = auth.AccessRead
	policies[guestpb.ProcessService_StreamProcessOutput_FullMethodName] = auth.AccessRead
	policies[guestpb.ProcessService_SignalProcess_FullMethodName] = auth.AccessUpdate
	policies[guestpb.FileSystemService_ReadFile_FullMethodName] = auth.AccessRead
	policies[guestpb.FileSystemService_WriteFile_FullMethodName] = auth.AccessUpdate
	maps.Copy(policies, runtimeMethodPolicies())
	policies[runtimev1.MemoryService_List_FullMethodName] = auth.AccessRead
	policies[runtimev1.MemoryService_Delete_FullMethodName] = auth.AccessDelete
	return policies
}

// runtimeMethodPolicies marks storage methods that require a verified actor.
// Shared APIs accept either caller identity and authorize in their services.
func runtimeMethodPolicies() MethodPolicies {
	return MethodPolicies{
		runtimev1.TaskStoreService_CreateTask_FullMethodName:   auth.AccessRuntime,
		runtimev1.TaskStoreService_GetTask_FullMethodName:      auth.AccessRuntime,
		runtimev1.TaskStoreService_UpdateTask_FullMethodName:   auth.AccessRuntime,
		runtimev1.TaskStoreService_SettleTask_FullMethodName:   auth.AccessRuntime,
		runtimev1.TaskStoreService_ReportIdle_FullMethodName:   auth.AccessRuntime,
		runtimev1.TaskStoreService_ListTasks_FullMethodName:    auth.AccessRuntime,
		runtimev1.MemoryService_AddSession_FullMethodName:      auth.AccessRuntime,
		runtimev1.MemoryService_AddSessionBatch_FullMethodName: auth.AccessRuntime,
		runtimev1.MemoryService_Search_FullMethodName:          auth.AccessRuntime,
	}
}
