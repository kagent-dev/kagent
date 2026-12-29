/**
 * The data layer's public surface.
 *
 * Pages and components import from here and nowhere deeper. They never learn
 * whether the mock backend or a real cluster is answering — that decision lives
 * in `config.ts` — nor that the application API is gRPC-Web while a conversation
 * is still held over HTTP.
 */

export {
  ApiError,
  isApiError,
  isNotFound,
  isSendNotAccepted,
  mayNeedRecovery,
  SEND_NOT_ACCEPTED,
  TURN_ACTIVE,
} from "./ApiError";
export type { ApiErrorKind } from "./ApiError";

export { apiBaseUrl, apiMode, isMockMode, MOCK_API_BASE_URL } from "./config";
export type { ApiMode } from "./config";

export { apiClient, createApiClient } from "./client";
export type {
  KagentApiClient,
  McpServersApi,
  ModelsApi,
  AgentInstancesApi,
  NamespacesApi,
  PromptsApi,
  SubstrateApi,
  ReadOptions,
} from "./client";

export { invoke, operationIds } from "./operations";
export type {
  AgentInstanceRef,
  ApiOperation,
  ApiOperations,
  OperationCallOptions,
  OperationId,
  OperationInput,
  OperationMap,
  OperationOutput,
  SubstratePageInput,
  SubstrateActorPageInput,
  SubstrateWorkerPageInput,
  SubstrateScopeInput,
} from "./operations";

export {
  clearApiExtensions,
  registerApiTransform,
  registerOperationOverride,
} from "./extensionPoints";
export type {
  ApiCallId,
  ApiRequestContext,
  ApiResponseContext,
  ApiTransform,
} from "./extensionPoints";

export {
  hasLiveBackend,
  registerApiBaseUrlResolver,
  registerAuthTokenSource,
  resetApiTransport,
  setApiTransport,
} from "./transport";
export type { AuthTokenSource } from "./transport";

export * from "./domain/agentInstances";
export * from "./domain/common";
export * from "./domain/mcpServers";
export * from "./domain/models";
export * from "./domain/namespaces";
export * from "./domain/substrate";
export * from "./domain/prompts";
export * from "./domain/harnesses";
export * from "./domain/agentTemplates";
export * from "./domain/templateToolCount";
export * from "./domain/agents";
export * from "./domain/checkpoints";
export * from "./domain/catalog";
export * from "./domain/egressPolicies";
export * from "./domain/sandboxTemplates";
export {
  useEgressPolicies,
  useEgressPolicy,
  useInvalidateEgressPolicies,
  useNamespaceEgressPolicies,
  useSandboxTemplates,
} from "./hooks/useEgressPolicies";

export { useCatalogMcpServers, useCatalogModels, useInvalidateCatalog } from "./hooks/useCatalog";
export { useMcpServers, useTools } from "./hooks/useMcpServers";
export {
  useModel,
  useModels,
  useProviderModels,
  useProviders,
} from "./hooks/useModels";
export { usePrompt, usePrompts } from "./hooks/usePrompts";
export { useNamespaces } from "./hooks/useNamespaces";
export {
  useSubstrateActors,
  useSubstrateSummary,
  useSubstrateWorkers,
  useWorkerPools,
} from "./hooks/useSubstrate";
export {
  useAgentTemplate,
  useAgentTemplates,
  useAgentTemplatesAcrossNamespaces,
  useHarnesses,
  useHarnessesAcrossNamespaces,
  useAgentRuntime,
  useAgentTakesFiles,
} from "./hooks/useAgentBuildingBlocks";
export {
  useAgentConversations,
  useAgentInstance,
  useAgentInstances,
  useOwnAgentConversations,
  useSiblingConversations,
} from "./hooks/useAgentInstances";
export { useInvalidateConversations } from "./hooks/useInvalidateConversations";
export { useInvalidatePrompts } from "./hooks/useInvalidatePrompts";
export { useInvalidateHarnesses } from "./hooks/useInvalidateHarnesses";
export { useInvalidateModels } from "./hooks/useInvalidateModels";
export { useInvalidateMcpServers } from "./hooks/useInvalidateMcpServers";
export { useInvalidateAgentTemplates } from "./hooks/useInvalidateAgentTemplates";
export type {
  AgentConversations,
} from "./hooks/useAgentInstances";
export { useApiResource } from "./hooks/useApiResource";
export type { ApiResource } from "./hooks/useApiResource";

export { useConversation } from "./hooks/useConversation";
export type { ConversationController, ConversationPhase } from "./hooks/useConversation";
export type { ConversationTurnPhase } from "./conversation/turnMachine";
export type {
  HitlQuestion,
  HitlTool,
  AskUserRecord,
  PendingRequest,
  ToolApprovalDecision,
  ToolApprovalRecord,
  URLElicitationAction,
} from "./conversation/hitl";
export { HITL_EXTENSION_URI } from "./conversation/hitl";

export { getConversationClient, resetConversationClient, setConversationClientFactory } from "./conversation";
export type {
  ConversationAskUserPart,
  ConversationClient,
  ConversationDataPart,
  ConversationEvent,
  ConversationMessage,
  ConversationPart,
  ConversationRole,
  ConversationTextPart,
  ConversationFilePart,
  ConversationToolApprovalPart,
  ConversationTurnState,
} from "./conversation";

export { useAgent, useAgentsAcrossNamespaces, useInvalidateAgents } from "./hooks/useAgents";
