import { ThemeProvider } from "@emotion/react";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ConversationDataPart } from "@/api";
import { themeFor } from "@/theme/theme";
import { DataPartCard, ToolCallCard, ToolCallGroup } from "./ToolCallCard";

const PIXEL = "iVBORw0KGgo=";

describe("ToolCallCard", () => {
  it("shows a call as one line and its arguments only after Show details", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ToolCallCard
          part={{
            kind: "data",
            dataKind: "tool_call",
            data: { name: "k8s_get_resources", args: { namespace: "default", kind: "Pod" } },
          }}
        />
      </ThemeProvider>,
    );

    expect(screen.getByTestId("conversation-tool-call")).toHaveAttribute("data-status", "running");
    expect(screen.queryByTestId("conversation-tool-args")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Show details/ }));
    expect(screen.getByTestId("conversation-tool-args")).toHaveTextContent('"namespace": "default"');
  });

  it("renders a denied legacy invocation as not run rather than failed", () => {
    render(
      <ThemeProvider theme={themeFor("dark")}>
        <ToolCallCard
          part={{
            kind: "data",
            dataKind: "tool_not_run",
            data: {
              name: "k8s_get_resources",
              response: { error: 'error tool "k8s_get_resources" call is rejected' },
            },
          }}
        />
      </ThemeProvider>,
    );

    expect(screen.getByRole("img", { name: "Not run" })).toBeTruthy();
    expect(screen.getByText("Permission was denied, so this tool was not run.")).toBeTruthy();
    expect(screen.queryByText("failed")).toBeNull();
    expect(screen.queryByText(/call is rejected/)).toBeNull();
  });
});

describe("ToolCallGroup", () => {
  const parts: ConversationDataPart[] = [
    { kind: "data", dataKind: "tool_call", data: { id: "a", name: "get_pods", args: {} } },
    { kind: "data", dataKind: "tool_call", data: { id: "b", name: "get_logs", args: {} } },
    { kind: "data", dataKind: "tool_call", data: { id: "c", name: "screenshot", args: {} } },
    { kind: "data", dataKind: "tool_result", data: { id: "a", name: "get_pods", response: { output: "3 pods" } } },
    {
      kind: "data",
      dataKind: "tool_result",
      data: { id: "b", name: "get_logs", response: { isError: true, output: "pod not found\nstack…" } },
    },
    {
      kind: "data",
      dataKind: "tool_result",
      data: { id: "c", name: "screenshot", response: { images: [{ mimeType: "image/png", data: PIXEL }] } },
    },
  ];

  it("opens several tools when one failed, and collapses them all into one line", () => {
    render(
      <ThemeProvider theme={themeFor("light")}>
        <ToolCallGroup parts={parts} />
      </ThemeProvider>,
    );

    expect(screen.getByText("Used 3 tools")).toBeTruthy();
    expect(screen.getByText("1 failed")).toBeTruthy();
    expect(screen.getByTestId("conversation-tool-error")).toHaveTextContent(/^pod not found$/);
    expect(screen.getByTestId("conversation-tool-image")).toHaveAttribute("src", `data:image/png;base64,${PIXEL}`);
    // Opens on its own for the failure; once closed, the header's counts stand in for the rows.
    expect(visibleRows()).toHaveLength(3);
    fireEvent.click(screen.getByTestId("conversation-tool-group-toggle"));
    expect(screen.queryAllByTestId("conversation-tool-call").filter((row) => !row.closest("[inert]"))).toHaveLength(0);

    fireEvent.click(screen.getByTestId("conversation-tool-group-toggle"));
    const pods = screen.getAllByTestId("conversation-tool-call")[0]!;
    expect(pods).toHaveAttribute("data-status", "done");
    fireEvent.click(within(pods).getByRole("button", { name: /Show details/ }));
    expect(within(pods).getByTestId("conversation-tool-result")).toHaveTextContent("3 pods");
    // Plain text stays one run, with nothing coloured.
    expect(within(pods).getByTestId("conversation-tool-result").querySelector("span")).toBeNull();

    // Collapsing and reopening keeps the same tool's details open.
    fireEvent.click(screen.getByTestId("conversation-tool-group-toggle"));
    fireEvent.click(screen.getByTestId("conversation-tool-group-toggle"));
    expect(within(screen.getAllByTestId("conversation-tool-call")[0]!).getByTestId("conversation-tool-result")).toBeTruthy();
  });

  it("opens the group and every row's details with Expand all, and closes only the rows with Collapse all", () => {
    render(
      <ThemeProvider theme={themeFor("light")}>
        <ToolCallGroup parts={parts} />
      </ThemeProvider>,
    );
    const groupToggle = screen.getByTestId("conversation-tool-group-toggle");
    const rowToggles = () => screen.getAllByTestId("conversation-tool-toggle");

    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    expect(groupToggle).toHaveAttribute("aria-expanded", "true");
    expect(visibleRows()).toHaveLength(3);
    expect(rowToggles().map((toggle) => toggle.getAttribute("aria-expanded"))).toEqual(["true", "true", "true"]);
    expect(screen.getAllByTestId("conversation-tool-result").filter((el) => !el.closest("[inert]"))).toHaveLength(2);

    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    expect(groupToggle).toHaveAttribute("aria-expanded", "true");
    expect(rowToggles().map((toggle) => toggle.getAttribute("aria-expanded"))).toEqual(["false", "false", "false"]);
    expect(screen.getAllByTestId("conversation-tool-result").filter((el) => !el.closest("[inert]"))).toHaveLength(0);
    expect(visibleRows()).toHaveLength(3);

    // The header still toggles on its own, leaving each row's details as they were.
    fireEvent.click(groupToggle);
    expect(groupToggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByRole("button", { name: "Expand all" })).toBeTruthy();
    expect(rowToggles().map((toggle) => toggle.getAttribute("aria-expanded"))).toEqual(["false", "false", "false"]);
  });

  it("shows no Expand all for a single tool", () => {
    render(
      <ThemeProvider theme={themeFor("light")}>
        <ToolCallGroup parts={parts.slice(0, 1)} />
      </ThemeProvider>,
    );
    expect(screen.queryByTestId("conversation-tool-group-expand-all")).toBeNull();
  });

  it.each([
    ["Claude and Codex", { result: [{ type: "text", text: "file not found\nat line 3" }], isError: true }, "file not found"],
    ["MCP", { content: [{ type: "text", text: "permission denied" }], isError: true }, "permission denied"],
    ["an untexted", { output: { code: 7 }, isError: true }, "The tool returned an error."],
  ])("shows the text of a %s structured failure inline", (_, response, note) => {
    render(
      <ThemeProvider theme={themeFor("light")}>
        <ToolCallGroup parts={[{ kind: "data", dataKind: "tool_result", data: { id: "x", name: "read", response } }]} />
      </ThemeProvider>,
    );
    expect(screen.getByTestId("conversation-tool-error")).toHaveTextContent(new RegExp(`^${note}$`));
  });
});

describe("DataPartCard", () => {
  it("shows a plain JSON data part as its payload, with no tool status", () => {
    render(
      <ThemeProvider theme={themeFor("light")}>
        <DataPartCard part={{ kind: "data", dataKind: "unknown", data: { answer: 42 } }} />
      </ThemeProvider>,
    );
    const payload = screen.getByTestId("conversation-data-payload");
    expect(payload).toHaveTextContent('"answer": 42');
    // JSON is coloured by token: the key and the number are separate spans.
    expect(within(payload).getByText('"answer"').tagName).toBe("SPAN");
    expect(within(payload).getByText("42").tagName).toBe("SPAN");
    expect(screen.queryByTestId("conversation-tool-call")).toBeNull();
  });
});

// Closed sections stay mounted but inert.
const visibleRows = () => screen.getAllByTestId("conversation-tool-call").filter((row) => !row.closest("[inert]"));
