import { test, expect } from "../../fixtures/test";
import {
  SIBLING_OF_READY,
  agentConversation,
  agentNewConversation,
  agents,
  instances,
  loadPage,
} from "../../helpers/app";
import {
  beginTurn,
  expectTurnFinished,
  sendAndAwaitTurn,
  sendMessage,
  type SentTurn,
} from "../../helpers/conversation";

/**
 * Conversation — the conversation journey.
 *
 * One continuous story, because that is what a conversation is: open an agent that
 * already has history, add a turn to it, watch the turn stream in, add another, and
 * see the whole thing survive a reload. Splitting these would lose the only thing
 * worth checking — that the message you sent is the one that ended up in the
 * transcript you reload.
 *
 * ## The fixture is silent about the reader's message, because the gateway is
 *
 * `MockConversationClient` records what the reader sent and never announces it, which is
 * what the A2A gateway does: measured on 2026-08-24, a completed turn emits a
 * `WORKING` frame and a `COMPLETED` frame and no message frame at all, while
 * `ListTasks` afterwards holds the user's message and nothing else. The fixture used
 * to echo it, and that one generosity kept this file green while the reader's own
 * words were invisible on a cluster until they reloaded. Every "the message is on
 * screen" assertion below therefore checks the client put it there.
 *
 * ## There is no session to open first
 *
 * An `AgentInstance` *is* the conversation: the A2A gateway files every task under
 * the instance as its `contextId`, and `ListTasks` for the instance is the
 * transcript. So arriving at an agent is arriving at its conversation, and the rail
 * beside it lists the *other* conversations with the same agent — which are the
 * sibling instances of the same harness and template.
 */

/** The instance with a seeded conversation behind it. */
const AGENT_CONVERSATION = agentConversation(instances.ready);

const FIRST_QUESTION = "How many pods are running?";
const SECOND_QUESTION = "And which of them is the reconciler?";

/**
 * The reply to a given question, as it *renders* rather than as it is written.
 *
 * The fixture answers in Markdown, so the bold and the backticks contribute their text
 * and the list items become their own lines. Asserting the rendered text keeps this a
 * check on the transcript rather than on the renderer, which the Markdown test below
 * covers separately.
 *
 * Taking the question as an argument is not tidiness: the fixture quotes it back, so
 * the two turns below have *different* replies — and an assertion that could not tell
 * them apart would pass on a second turn that re-rendered the first one's answer.
 */
const replyTo = (question: string) =>
  [
    "There are 3 pods running in the kagent namespace:",
    "",
    "kagent-controller — the reconciler",
    "kagent-ui — this page",
    "kagent-tools — the tool server",
    "",
    `You asked: "${question}".`,
  ].join("\n");

test("conversation: history, sending, streaming, and tool rendering", async ({ page }) => {
  const messages = page.getByTestId("conversation-message");
  // Scoped by role: the agent quotes the question back in its reply, so a plain
  // text filter matches the answer as well as the question that prompted it.
  const userMessages = page.locator('[data-testid="conversation-message"][data-role="user"]');
  // Held across steps because a turn is sent in one and finishes in another.
  let turn: SentTurn;

  await test.step("1. the page opens on the conversation, ready to be typed into", async () => {
    await loadPage(page, AGENT_CONVERSATION);
    // Nothing has to be picked or clicked first: the agent is the conversation.
    await expect(page.getByTestId("conversation-input")).toBeVisible();
    await expect(page.getByTestId("rail-conversations")).toBeVisible();
  });

  await test.step("3. its history is already loaded", async () => {
    // The seeded conversation: a question, a tool call with its result, an answer.
    await expect(messages).toHaveCount(3);
    // The rail marks which conversation is open — this one.
    await expect(
      page.getByTestId(`rail-conversation-${instances.ready}`),
    ).toHaveAttribute("data-active", "true");
  });

  await test.step("4. a tool call and its result read as one line, with the JSON one click away", async () => {
    const call = page.getByTestId("conversation-tool-call");
    await expect(call).toHaveCount(1);
    await expect(call).toHaveAttribute("data-tool-name", "k8s_get_events");
    await expect(call).toHaveAttribute("data-status", "done");
    await expect(call.getByTestId("conversation-tool-args")).toHaveCount(0);
    await call.getByRole("button", { name: /Show details/ }).click();

    /*
     * Reported as a defect: the payload's properties changed places while the reader
     * was reading them, because the transcript is re-read while a turn is live and
     * these args arrive as a protobuf `Struct` — no field order at all, so a Go map
     * gave a different one every time. Printed in a fixed order instead.
     *
     * The fixture supplies `resource` before `namespace` precisely so this asserts
     * the sort rather than the order it was handed.
     */
    const payload = call.getByTestId("conversation-tool-args");
    const printed = (await payload.textContent()) ?? "";
    expect(
      printed.indexOf('"namespace"'),
      "a tool's payload should read in a fixed order, whatever order it arrived in",
    ).toBeLessThan(printed.indexOf('"resource"'));

    const result = call.getByTestId("conversation-tool-result");
    await expect(result).toHaveCount(1);
    await expect(result).toContainText("liveness probe failed");
    await call.getByRole("button", { name: /Hide details/ }).click();
  });

  await test.step("5. messages are attributed to who said them", async () => {
    await expect(messages.first()).toHaveAttribute("data-role", "user");
    await expect(messages.last()).toHaveAttribute("data-role", "agent");
  });

  await test.step("6. nothing rules the conversation off from the box it is typed into", async () => {
    // Reported as a defect: a border above the composer with a band of empty space
    // over it, riding across the transcript as the page scrolled underneath. The
    // computed style is the assertion because a rule of the page's own background
    // colour is invisible in a screenshot and still wrong.
    const borderTop = await page
      .getByTestId("conversation-composer")
      .evaluate((row) => getComputedStyle(row).borderTopWidth);
    expect(borderTop, "the composer should carry no rule above it").toBe("0px");
  });

  await test.step("7. sending a message adds it to the transcript immediately", async () => {
    turn = await sendMessage(page, FIRST_QUESTION);

    // The reader's own words, before the server has said anything. The fixture
    // does not echo them back and neither does the gateway, so this can only pass
    // if the client put them there itself.
    await expect(userMessages.filter({ hasText: FIRST_QUESTION })).toHaveCount(1);
    // Composer clears, so the next message does not start with the last one.
    await expect(page.getByTestId("conversation-input")).toHaveValue("");
  });

  await test.step("8. the turn reports itself as running, and offers a way out", async () => {
    await expect(page.getByTestId("conversation-cancel")).toBeVisible();
    // The transcript's own line, which is now the only place a turn is reported: the
    // separate lifecycle bar under the composer said the same thing twice and went.
    await expect(page.getByTestId("conversation-status")).toBeVisible();
  });

  await test.step("9. the turn's tool call and result arrive", async () => {
    const call = page.getByTestId("conversation-tool-call");
    await expect(call).toHaveCount(2);
    await expect(call.last()).toHaveAttribute("data-status", "done");
    await call.last().getByRole("button", { name: /Show details/ }).click();
    await expect(call.last().getByTestId("conversation-tool-result")).toContainText("3 pods running in kagent");
    await call.last().getByRole("button", { name: /Hide details/ }).click();
  });

  await test.step("10. the streamed reply lands exactly once", async () => {
    await expectTurnFinished(page, turn);
    // Exact text, not a substring. Streaming appends, and the failure mode that
    // actually happened here was a doubled first chunk ("There There are 3
    // pods…") — which every `toContainText` in this file would have passed.
    await expect(
      messages.last().getByTestId("conversation-message-text"),
      "the streamed reply should assemble exactly once",
    ).toHaveText(replyTo(FIRST_QUESTION));
  });

  await test.step("11. the turn finishes, the composer comes back, and the indicator settles", async () => {
    await expect(page.getByTestId("conversation-send")).toBeVisible();
    // Nothing reported once the turn is over: the status line belongs to a turn in
    // flight, so a finished one leaves it with nothing to say.
    await expect(page.getByTestId("conversation-status")).toHaveCount(0);
  });

  await test.step("12. a second question behaves exactly like the first", async () => {
    // The report was that further questions behaved the same way — only the agent's
    // replies appeared. So the second turn is driven, not assumed from the first.
    turn = await sendMessage(page, SECOND_QUESTION);

    await expect(
      userMessages.filter({ hasText: SECOND_QUESTION }),
      "the second question should be on screen as soon as it is sent, like the first",
    ).toHaveCount(1);

    await expectTurnFinished(page, turn);
    await expect(
      messages.last().getByTestId("conversation-message-text"),
      "the second reply should assemble exactly once",
    ).toHaveText(replyTo(SECOND_QUESTION));
  });

  await test.step("13. a reload shows the identical conversation, not merely a similar one", async () => {
    // The acceptance the report asked for, and the strongest form of it available:
    // the same messages, saying the same things, in the same order. A count would
    // pass on a transcript that had lost the questions and gained two replies.
    const before = await messages.allInnerTexts();
    // Nine: the seeded three, plus three for each turn driven above — the
    // question, the tool call with its result, and the reply. Stated as a number rather
    // than read from the page, so a transcript that quietly lost the questions
    // cannot define its own expectation.
    expect(before.length, "the seeded three plus three for each of two turns").toBe(9);

    await page.reload();
    await expect(page.getByTestId("conversation-input")).toBeVisible();
    await expect(messages).toHaveCount(before.length);
    // The seeded reply carries a mermaid diagram, which renders asynchronously
    // after the reload — the inner-text comparison below would otherwise catch
    // it mid-render, showing the raw source where the SVG will be.
    await expect(page.getByTestId("conversation-mermaid").locator("svg")).toBeVisible();
    expect(
      await messages.allInnerTexts(),
      "the reloaded conversation should be the one that was on screen",
    ).toEqual(before);

    // And the reader's own words are among them — which before this fix was the
    // only moment they ever appeared.
    await expect(userMessages.filter({ hasText: FIRST_QUESTION })).toHaveCount(1);
    await expect(userMessages.filter({ hasText: SECOND_QUESTION })).toHaveCount(1);
  });

  await test.step("14. and the composer does not sit on top of the conversation", async () => {
    /*
     * The other half of the same report — "a border above the prompt input which
     * overlaps the rendered conversation". Removing the rule stopped a line being
     * drawn across the transcript; this is about the box itself.
     *
     * The composer is `position: sticky; bottom: 0`, and the transcript scrolls its
     * own sentinel to the foot of the viewport after every turn — so the last
     * message lands directly under the box. Measured at 23px of overlap on a 420px
     * viewport, which is a line of text.
     *
     * The state driven here is the one the page puts *itself* in: a turn, and then
     * whatever the auto-scroll does. Scrolling manually to the very bottom would
     * measure a different position, one where the composer is at its natural place
     * and nothing overlaps whatever the transcript does — which is how an earlier
     * version of this assertion came to pass on the broken build.
     *
     * Boxes, not a screenshot: a few pixels of overlap cover a line of text and are
     * not something a glance at a still will catch.
     */
    await page.setViewportSize({ width: 1440, height: 420 });
    await sendAndAwaitTurn(page, "one more, to make the page scroll");

    /*
     * The box that scrolls must end above the box you type in.
     *
     * This used to measure the last message against the composer, which was the right
     * question while the transcript sat in the page's flow and could run underneath it.
     * The transcript owns a scroll box of its own now, so the last message is often
     * legitimately outside the visible area and its position says nothing — the
     * property that survives is that the two regions do not overlap.
     */
    const gap = await page.evaluate(() => {
      const transcript = document.querySelector('[data-testid="conversation-transcript"]');
      const composer = document.querySelector('[data-testid="conversation-composer"]');
      if (!transcript || !composer) return null;
      const box = transcript.parentElement;
      if (!box) return null;
      return composer.getBoundingClientRect().top - box.getBoundingClientRect().bottom;
    });

    expect(gap, "the transcript and the composer should both be on the page").not.toBeNull();
    expect(
      gap as number,
      "the foot of the conversation should be clear of the composer, not under it",
    ).toBeGreaterThanOrEqual(0);

    await page.setViewportSize({ width: 1440, height: 900 });
  });

  await test.step("15. switching conversations does not leak the previous one", async () => {
    // A sibling instance: the same harness and template, so the rail lists it as
    // another conversation with this agent.
    await page.getByTestId(`rail-conversation-${SIBLING_OF_READY}`).click();
    await page.waitForURL(new RegExp(`/agents/${SIBLING_OF_READY}/conversation$`));

    await expect(page.getByTestId("conversation-empty")).toBeVisible();
    await expect(
      page.getByTestId("conversation-message"),
      "the previous conversation's messages should not carry over",
    ).toHaveCount(0);
  });

  await test.step("16. an idle conversation is ready for its next message", async () => {
    await expect(page.getByTestId("conversation-input")).toBeEnabled();
    // And no alert claiming it cannot answer, because it can.
    await expect(page.getByTestId("conversation-not-ready")).toHaveCount(0);
  });
});

/**
 * Scrolling away from the foot offers a way back, and sending returns there.
 *
 * Both were broken by the same thing and neither showed up as a failure. The
 * transcript used to be scrolled by the page, so the sentinel that decides whether the
 * reader is at the bottom was observed against the viewport. Once the transcript owned
 * its own scroll box that question was about the wrong element: the sentinel stayed
 * inside the window whether or not the reader had scrolled away from it, so the
 * observer went on reporting "at the bottom", the button never appeared, and following
 * a turn scrolled whatever ancestor `scrollIntoView` happened to pick.
 *
 * Asserted by scrolling the box rather than by looking at it, because the failure is
 * invisible in a screenshot — the transcript looks the same either way.
 */
test("conversation: leaving the foot of a conversation offers a way back to it", async ({ page }) => {
  // A short window, so the conversation genuinely overflows its box rather than being
  // forced to by a style this test applied — the second measures the test's own hack.
  await page.setViewportSize({ width: 1280, height: 460 });
  await loadPage(page, AGENT_CONVERSATION);
  await expect(page.getByTestId("conversation-message").first()).toBeVisible({ timeout: 30_000 });

  const box = page.getByTestId("conversation-transcript").locator("xpath=..");
  const button = page.getByTestId("conversation-scroll-bottom");

  await test.step("1. at the foot, there is nothing to offer", async () => {
    await expect(button).toBeHidden();
  });

  await test.step("2. scrolling up offers the way back", async () => {
    await box.evaluate((node) => node.scrollTo({ top: 0 }));
    await expect(button).toBeVisible({ timeout: 10_000 });
  });

  await test.step("3. and it takes them there, ready to reply", async () => {
    await button.click();
    /*
     * The button going is the assertion, not a scroll offset.
     *
     * It is set by the same observer that decides whether the reader is at the foot,
     * so it going away *is* the transcript reporting that they are — and it is the
     * thing a reader sees. Measuring the offset instead reads a moving target: a
     * transcript that re-reads itself on a timer changes height under the assertion.
     */
    await expect(button).toBeHidden({ timeout: 10_000 });
    await expect(page.getByTestId("conversation-input")).toBeFocused();
  });

  await test.step("4. and a transcript still growing does not take it away", async () => {
    /*
     * Growth landing after the pin, with the scroll event the pin queued behind it.
     * Dispatched rather than waited for: on an idle machine the two land in the same
     * frame, which is why this only ever failed on a loaded one.
     */
    await box.evaluate((node) => {
      (node.firstElementChild as HTMLElement).style.paddingBottom = "900px";
      node.dispatchEvent(new Event("scroll"));
    });

    await expect(button).toBeHidden();
  });
});

/**
 * The composer does not move when the conversation changes under it.
 *
 * The panel was `grid-template-rows: auto 1fr auto`, which assumes exactly three
 * children — and it has a varying number, because the notices above the transcript come
 * and go with the conversation's state. A fourth child pushed the `1fr` onto a
 * different row, so the transcript stopped being the part that grows and the composer
 * moved instead: a visible flicker when clicking between conversations, worst on short
 * ones where the composer is not pinned to the foot of the viewport anyway.
 *
 * Measured rather than eyeballed, because a couple of pixels is exactly the size of the
 * problem and is invisible in a screenshot.
 */
test("conversation: the composer stays put when switching conversations", async ({ page }) => {
  await loadPage(page, AGENT_CONVERSATION);
  await expect(page.getByTestId("conversation-composer")).toBeVisible({ timeout: 30_000 });
  // After the transcript has arrived: measuring mid-read compares a loading state with a
  // loaded one, which is a different question from the one this asks.
  await expect(page.getByTestId("conversation-message").first()).toBeVisible({ timeout: 30_000 });

  const composerTop = () =>
    page.getByTestId("conversation-composer").evaluate((node) => node.getBoundingClientRect().top);
  const before = await composerTop();

  const rail = page.getByTestId("rail-conversations");
  await rail.locator(`a[data-testid="rail-conversation-${SIBLING_OF_READY}"]`).click();
  await page.waitForURL(new RegExp(`/agents/${SIBLING_OF_READY}/conversation$`));
  // Settled, not mid-transition: the sibling has no messages, so wait for its empty state.
  await expect(page.getByTestId("conversation-empty")).toBeVisible();

  expect(
    Math.abs((await composerTop()) - before),
    "switching conversations should not move the message box",
  ).toBeLessThanOrEqual(1);
});

/**
 * An agent's answer is Markdown, and this page renders it.
 *
 * Worth its own test because the failure is silent in both directions: a broken
 * renderer shows `**3 pods**` with the asterisks intact, which still reads as an
 * answer, and a renderer given raw HTML would run it. So this asserts the elements
 * exist — not the text, which is identical either way.
 */
test("conversation: an agent's Markdown renders as elements, not as characters", async ({ page }) => {
  await loadPage(page, AGENT_CONVERSATION);
  // The seeded history, before typing: sending early would race the load rather than
  // the render, and the assertion below is about the render.
  await expect(page.getByTestId("conversation-message")).toHaveCount(3);

  // Taken before the message is sent, so the wait below is about this turn.
  const turn = await beginTurn(page);
  await page.getByTestId("conversation-input").fill("How many pods are running?");
  await expect(page.getByTestId("conversation-send")).toBeEnabled();
  await page.getByTestId("conversation-send").click();

  // The turn runs, then finishes. Both waits matter: without the first this can read the
  // transcript before the reply exists, and without the second it can read a half-streamed
  // list whose item count is whatever had arrived.
  await expect(page.getByTestId("conversation-cancel")).toBeVisible();
  await expectTurnFinished(page, turn);

  const answer = page.getByTestId("conversation-message").last().getByTestId("conversation-message-text");

  // Emphasis and code became elements rather than surviving as punctuation.
  await expect(answer.locator("strong")).toHaveText("3 pods");
  await expect(answer.locator("code").first()).toHaveText("kagent");

  // The list is a list, so it reads as one to anything that is not a pair of eyes.
  await expect(answer.locator("ul li")).toHaveCount(3);

  // And the source characters are gone: this is what fails when the renderer is
  // bypassed and the raw Markdown is printed instead.
  await expect(answer).not.toContainText("**");
});

/**
 * A fenced ` ```mermaid ` block is a diagram, not a listing.
 *
 * The seeded conversation's reply carries one, so this opens the page and waits
 * for the real renderer (mermaid runs in the browser, not in jsdom) to turn it
 * into an SVG. The failure mode this guards is the one the page had: the block
 * printed as raw text, which reads as an answer and passes any text assertion.
 */
test("conversation: a mermaid block renders as a diagram, not as source text", async ({ page }) => {
  await loadPage(page, AGENT_CONVERSATION);
  await expect(page.getByTestId("conversation-message")).toHaveCount(3);

  // The seeded reply's diagram, rendered to an SVG by mermaid.
  const diagram = page.getByTestId("conversation-mermaid");
  await expect(diagram).toHaveCount(1);
  await expect(diagram.locator("svg")).toBeVisible();

  // The diagram is a diagram: the source text is gone, and the nodes it drew
  // are in the SVG's own text rather than in a code frame.
  await expect(diagram).not.toContainText("flowchart TD");
  await expect(diagram).toContainText("Container starts");
  await expect(diagram).toContainText("Kubelet restarts container");
});

test("conversation: opening a conversation puts the caret in its box", async ({ page }) => {
  /*
   * Both ways in, because they reach the composer differently and only one of them
   * could be done declaratively.
   *
   * The new-conversation page is two lines of text and one box, so `autoFocus` on
   * mount is the whole of it. An existing conversation mounts its composer *disabled* —
   * `canSend` is read from an instance still being fetched — so a focus on mount is a
   * focus that never happens, and the page waits for the state that enables the box.
   * That difference is why the second step is not a duplicate of the first.
   */
  await test.step("1. a conversation that does not exist yet", async () => {
    await loadPage(page, agentNewConversation(agents.k8s));
    await expect(page.getByTestId("new-conversation-composer")).toBeVisible();
    await expect(page.getByTestId("conversation-input")).toBeFocused();
  });

  await test.step("2. and one opened from the rail, whose box starts disabled", async () => {
    await loadPage(page, AGENT_CONVERSATION);
    // Waited for rather than assumed: this is the transition the effect exists for,
    // and asserting focus before it would pass on the wrong thing.
    await expect(page.getByTestId("conversation-input")).toBeEnabled({ timeout: 30_000 });
    await expect(page.getByTestId("conversation-input")).toBeFocused();
  });
});

test("conversation: messages show when they were sent, grouped by day", async ({ page }) => {
  await loadPage(page, AGENT_CONVERSATION);
  const separators = page.getByTestId("conversation-day-separator");
  const userMessages = page.locator('[data-testid="conversation-message"][data-role="user"]');
  const agentMessages = page.locator('[data-testid="conversation-message"][data-role="agent"]');

  await test.step("1. the seeded history opens under yesterday, its time beside the sender", async () => {
    await expect(separators).toHaveText(["Yesterday"], { timeout: 30_000 });
    await expect(userMessages.first().getByTestId("conversation-message-time")).toHaveText(/^\d{1,2}:\d{2}/);
  });

  await test.step("2. a reply continuing under the agent's label shows no time of its own", async () => {
    await expect(agentMessages.first().getByTestId("conversation-message-time")).toHaveCount(1);
    await expect(agentMessages.last().getByTestId("conversation-message-time")).toHaveCount(0);
  });

  await test.step("3. a new turn opens today, and the question sent shows its time", async () => {
    await sendAndAwaitTurn(page, FIRST_QUESTION);
    await expect(separators).toHaveText(["Yesterday", "Today"]);
    await expect(userMessages.last().getByTestId("conversation-message-time")).toHaveText(/^\d{1,2}:\d{2}/);
  });
});
