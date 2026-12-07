import { fireEvent, waitFor } from "@testing-library/react";
import { expect } from "vitest";

// antd keeps a closed Modal mounted until its leave animation ends, even with the
// motion token off, and jsdom never fires animationend. End it by hand.
export async function waitForDialogsToClose() {
  await waitFor(() => {
    for (const leaving of document.querySelectorAll("[class*='-leave-active']")) {
      fireEvent.animationEnd(leaving);
      fireEvent.transitionEnd(leaving);
    }
    expect(document.querySelector("[role=dialog]")).toBeNull();
  });
}
