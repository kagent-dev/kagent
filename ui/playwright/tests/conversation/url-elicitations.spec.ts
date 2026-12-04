import { test, expect } from "../../fixtures/test";
import { agentConversation, instances } from "../../helpers/app";

for (const [label, result] of [["I've completed this", "Completed"], ["Decline", "Declined"], ["Cancel", "Canceled"]]) {
  test(`conversation: ${result.toLowerCase()} URL interaction survives reload`, async ({ page, context }) => {
    await context.route("https://login.example/**", (route) => route.fulfill({ contentType: "text/html", body: "Account connected" }));
    await page.addInitScript(({ conversationId }) => {
      if (sessionStorage.getItem("url-elicitation-seeded")) return;
      sessionStorage.setItem("url-elicitation-seeded", "true");
      sessionStorage.setItem(`kagent.mockConversation.parked.${conversationId}`, JSON.stringify({
        kind: "url_elicitation", taskId: "url-task", requestId: "confirmation-1",
        server: "calendar", url: "https://login.example/connect?state=opaque", message: "Connect your account", askedBy: "planner",
      }));
    }, { conversationId: instances.ready });
    await page.goto(`${agentConversation(instances.ready)}?mock=ok`);
    await expect(page.getByTestId("conversation-awaiting-reply")).toHaveAttribute("data-kind", "url_elicitation");
    await page.reload();
    await expect(page.getByText("Destination: https://login.example")).toBeVisible();
    const popupPromise = page.waitForEvent("popup");
    await page.getByRole("link", { name: "Open link" }).click();
    const popup = await popupPromise;
    await expect(popup).toHaveURL("https://login.example/connect?state=opaque");
    await popup.close();
    await expect(page.getByTestId("conversation-awaiting-reply")).toBeVisible();
    await expect(page.getByTestId("conversation-url-elicitation-record")).toHaveCount(0);
    await page.getByRole("button", { name: label, exact: true }).click();
    await expect(page.getByTestId("conversation-awaiting-reply")).toHaveCount(0);
    await expect(page.getByTestId("conversation-url-elicitation-record")).toHaveText(`${result} external interaction for calendar.Requested by planner`);
    await page.reload();
    await expect(page.getByTestId("conversation-url-elicitation-record")).toContainText(`${result} external interaction for calendar.`);
    await expect(page.getByRole("link", { name: "Open link" })).toHaveCount(0);
    await expect(page.getByTestId("conversation-input")).toBeEnabled();
  });
}
