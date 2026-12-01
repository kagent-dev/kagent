import { Code, ConnectError, type Interceptor } from "@connectrpc/connect";
import { reauthenticationLooping } from "@/auth/reauthenticate";
import { SystemService } from "@/generated/kagent/api/v1/system_pb";

export type ControllerSessionStatus = "rejected" | "accepted";
const listeners = new Set<(status: ControllerSessionStatus) => void>();
// Responses from calls already in flight cannot supersede a newer session observation.
let generation = 0;
let rejected = false;

export function onSessionAuthentication(listener: (status: ControllerSessionStatus) => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

function reportSession(status: ControllerSessionStatus): void {
  generation++;
  rejected = status === "rejected";
  for (const listener of listeners) listener(status);
}

function propagateError(error: unknown, startedIn: number): never {
  if (startedIn === generation && error instanceof ConnectError && error.code === Code.Unauthenticated) {
    reportSession("rejected");
  }
  throw error;
}

// A gRPC-Web stream can report its final status after the response headers.
async function* observeSession<T>(messages: AsyncIterable<T>, startedIn: number): AsyncGenerator<T> {
  try {
    yield* messages;
  } catch (error) {
    propagateError(error, startedIn);
  }
}

export const sessionAuthenticationInterceptor: Interceptor = (next) => async (request) => {
  if (request.header.has("Authorization") || request.header.has("X-Share-Token")) {
    return next(request);
  }

  const startedIn = generation;
  try {
    const response = await next(request);
    if (response.stream) return { ...response, message: observeSession(response.message, startedIn) };

    // ListNamespaces requires a user session. A public RPC such as GetVersion can succeed anonymously.
    if (
      startedIn === generation &&
      request.method === SystemService.method.listNamespaces &&
      (rejected || reauthenticationLooping())
    ) {
      reportSession("accepted");
    }
    return response;
  } catch (error) {
    propagateError(error, startedIn);
  }
};
