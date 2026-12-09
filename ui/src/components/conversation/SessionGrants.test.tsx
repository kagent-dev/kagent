import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ThemeProvider } from "@emotion/react";
import { SWRConfig } from "swr";
import { afterEach, expect, it } from "vitest";
import { Code, ConnectError, createRouterTransport, type ServiceImpl } from "@connectrpc/connect";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { AccessRequestService, type RevokeSessionGrantRequest } from "@/generated/kagent/api/v1/access_requests_pb";
import { setApiTransport } from "@/api/transport";
import { themeFor } from "@/theme/theme";
import { SessionGrants } from "./SessionGrants";

const SESSION = "5a3c8e17-4b92-4d05-9f61-8c2e7a03b4d9";

afterEach(() => setApiTransport(undefined));

function renderGrants(accessRequests: Partial<ServiceImpl<typeof AccessRequestService>>) {
  setApiTransport(createRouterTransport(({ service }) => service(AccessRequestService, accessRequests)));
  const { container } = render(<ThemeProvider theme={themeFor("light")}>
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      <SessionGrants sessionId={SESSION} />
    </SWRConfig>
  </ThemeProvider>);
  return container;
}

it("lists the session's grants by host, and removes one", async () => {
  let grants = [
    { key: "http://metrics.svc:9090", createdAt: timestampFromDate(new Date()) },
    { key: "https://api.hubapi.com:443", createdAt: timestampFromDate(new Date()) },
    { key: "https://pastebin.com:443", droppedReason: "The agent's egress policy already allows this origin" },
  ];
  const revoked: RevokeSessionGrantRequest[] = [];
  renderGrants({
    listSessionGrants: () => ({ grants }),
    revokeSessionGrant: (input) => {
      revoked.push(input);
      grants = grants.filter((g) => g.key !== input.key);
      return {};
    },
  });
  expect((await screen.findAllByTestId("session-grant-key")).map((el) => el.textContent))
    .toEqual(["metrics.svc", "api.hubapi.com", "pastebin.com"]);
  // Only the origin off https:443 names its scheme and port.
  expect(screen.getAllByTestId("session-grant-port").map((el) => el.textContent)).toEqual(["http, port 9090"]);
  // A grant without a time shows none.
  expect(screen.getAllByTestId("session-grant-at").map((el) => el.textContent))
    .toEqual(["less than a minute ago", "less than a minute ago"]);
  expect(screen.getByTestId("session-grant-dropped")).toHaveTextContent("No effect");
  expect(screen.getByTestId("session-grant-dropped"))
    .toHaveAccessibleName("No effect: The agent's egress policy already allows this origin");

  fireEvent.click(screen.getByRole("button", { name: "Remove access to https://api.hubapi.com:443" }));
  await waitFor(() => expect(screen.getAllByTestId("session-grant-key").map((el) => el.textContent))
    .toEqual(["metrics.svc", "pastebin.com"]));
  expect(revoked.map(({ sessionId, key }) => ({ sessionId, key })))
    .toEqual([{ sessionId: SESSION, key: "https://api.hubapi.com:443" }]);
});

it("keeps a grant whose removal did not reach the agent, and removes it on retry", async () => {
  let grants = [{ key: "https://api.hubapi.com:443", removalPending: false }];
  let fail = true;
  renderGrants({
    listSessionGrants: () => ({ grants }),
    revokeSessionGrant: (input) => {
      if (fail) {
        grants = [{ ...grants[0], removalPending: true }];
        throw new ConnectError("The session grant is removed, but its runtime did not take the change yet.", Code.Unavailable);
      }
      grants = grants.filter((g) => g.key !== input.key);
      return {};
    },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Remove access to https://api.hubapi.com:443" }));
  expect(await screen.findByTestId("session-grants-error")).toHaveTextContent("Couldn't remove access");
  expect(await screen.findByTestId("session-grant-pending")).toHaveTextContent("The agent may still reach this. Try again.");
  expect(screen.getByTestId("session-grant-key")).toHaveTextContent("api.hubapi.com");

  fail = false;
  // The row re-renders before the failed remove releases the button.
  const retry = () => screen.getByRole("button", { name: "Remove access to https://api.hubapi.com:443" });
  await waitFor(() => expect(retry()).toBeEnabled());
  fireEvent.click(retry());
  await waitFor(() => expect(screen.queryByTestId("session-grants")).toBeNull());
  expect(screen.queryByTestId("session-grants-error")).toBeNull();
});

it("shows nothing for a session the caller did not create", async () => {
  let asked = false;
  const container = renderGrants({
    listSessionGrants: () => {
      asked = true;
      throw new ConnectError("Session not found", Code.NotFound);
    },
  });
  await waitFor(() => expect(asked).toBe(true));
  await waitFor(() => expect(container).toBeEmptyDOMElement());
});

it("shows nothing when the session has no grants", async () => {
  let asked = false;
  const container = renderGrants({ listSessionGrants: () => { asked = true; return { grants: [] }; } });
  await waitFor(() => expect(asked).toBe(true));
  expect(container).toBeEmptyDOMElement();
});
