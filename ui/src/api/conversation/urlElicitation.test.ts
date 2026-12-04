import { describe, expect, it } from "vitest";
import { HITL_EXTENSION_URI, readHitlRequest, readURLElicitationResponse, safeElicitationURL, urlElicitationAnswer } from "./hitl";

const extensions = [HITL_EXTENSION_URI];
const request = { type: "url_elicitation_request", id: "confirmation-1", server: "calendar", url: "https://login.example/connect?state=opaque", message: "Connect your account" };

describe("URL elicitation contract", () => {
  it("keeps the confirmation ID and nested origin", () => {
    expect(readHitlRequest("task-1", { [HITL_EXTENSION_URI]: { ...request, nested: { subagent_name: "planner" } } }, extensions)).toEqual({
      kind: "url_elicitation", taskId: "task-1", requestId: request.id, server: request.server, url: request.url, message: request.message, askedBy: "planner",
    });
    expect(readHitlRequest("task-1", { [HITL_EXTENSION_URI]: request }, [])).toBeUndefined();
  });

  it.each(["accept", "decline", "cancel"] as const)("encodes and reads a correlated %s response", (action) => {
    const metadata = urlElicitationAnswer(request.id, action);
    expect(metadata).toEqual({ [HITL_EXTENSION_URI]: { type: "url_elicitation_response", id: request.id, action } });
    expect(readURLElicitationResponse(metadata, extensions)).toEqual({ requestId: request.id, action });
    expect(readURLElicitationResponse(metadata, [])).toBeUndefined();
  });

  it.each([
    "javascript:alert(1)", "data:text/html,test", "/relative", "//login.example/", "http://remote.example/", "https://user:password@login.example/", "https://@login.example/", "https://", "https://login.example\\@evil.example/", "https://login.example/\nnext", "http://127.1/", "http://2130706433/", "http://0x7f000001/", "http://localhost.evil/", "http://[::ffff:192.168.1.1]/",
  ])("rejects unsafe destination %s", (url) => {
    expect(safeElicitationURL(url)).toBeUndefined();
    expect(readHitlRequest("task-1", { [HITL_EXTENSION_URI]: { ...request, url } }, extensions)).toEqual({ kind: "unknown", taskId: "task-1" });
  });

  it.each(["https://login.example/path?state=a%2Fb#step", "http://localhost:3000/connect", "http://127.0.0.1:8080/", "http://127.42.0.2/", "http://[::1]:8080/", "http://[0:0:0:0:0:0:0:1]/", "http://[::ffff:127.0.0.1]/"])("preserves allowed destination %s", (url) => {
    expect(safeElicitationURL(url)).toBe(url);
  });

  it.each([{ id: "" }, { server: "" }, { url: 7 }])("leaves malformed requests non-actionable: %j", (invalid) => {
    expect(readHitlRequest("task-1", { [HITL_EXTENSION_URI]: { ...request, ...invalid } }, extensions)).toEqual({ kind: "unknown", taskId: "task-1" });
  });

  it("reads embedded URL details in a mixed nested approval and refuses an unsafe batch", () => {
    const tools = [{ id: "url-1", name: "connect", url_elicitation: request }, { id: "read-1", name: "read", args: {} }];
    const payload = { type: "tool_approval_request", nested: { subagent_name: "planner", tools } };
    const parsed = readHitlRequest("task-1", { [HITL_EXTENSION_URI]: payload }, extensions);
    expect(parsed).toMatchObject({ kind: "tool_approval", askedBy: "planner", tools: [{ id: "url-1", urlElicitation: { url: request.url } }, { id: "read-1" }] });
    tools[0].url_elicitation = { ...request, url: "javascript:alert(1)" };
    expect(readHitlRequest("task-1", { [HITL_EXTENSION_URI]: payload }, extensions)).toEqual({ kind: "unknown", taskId: "task-1" });
  });

  it.each([{ id: "", action: "accept" }, { id: "request", action: "complete" }])("rejects malformed responses %j", (response) => {
    expect(readURLElicitationResponse({ [HITL_EXTENSION_URI]: { type: "url_elicitation_response", ...response } }, extensions)).toBeUndefined();
  });
});
