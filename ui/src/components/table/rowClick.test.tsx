import { fireEvent, render, screen } from "@testing-library/react";
import { createPortal } from "react-dom";
import { describe, expect, it, vi } from "vitest";
import { clickableRow, linkRow } from "./rowClick";

describe("clickableRow", () => {
  it("ignores a click inside portalled content, which bubbles through React into the row", () => {
    const activate = vi.fn();
    render(
      <div onClick={clickableRow(activate).onClick}>
        {createPortal(<span data-testid="portalled">modal body</span>, document.body)}
      </div>,
    );
    fireEvent.click(screen.getByTestId("portalled"));
    expect(activate).not.toHaveBeenCalled();
  });

  it.each([
    ["a button", <button data-testid="control">go</button>],
    ["a checkbox's label", <label data-testid="control">tick</label>],
    ["the selection cell", <span className="ant-table-selection-column" data-testid="control" />],
  ])("ignores a click on %s in the row", (_, control) => {
    const activate = vi.fn();
    render(<div onClick={clickableRow(activate).onClick}>{control}</div>);
    fireEvent.click(screen.getByTestId("control"));
    expect(activate).not.toHaveBeenCalled();
  });

  it("activates on a plain click", () => {
    const activate = vi.fn();
    render(<div onClick={clickableRow(activate).onClick}><span data-testid="cell">x</span></div>);
    fireEvent.click(screen.getByTestId("cell"));
    expect(activate).toHaveBeenCalledOnce();
  });
});

describe("linkRow", () => {
  function renderRow() {
    const followed = vi.fn((event: Event) => event.preventDefault());
    render(
      <table>
        <tbody>
          <tr {...linkRow()} data-testid="row">
            <td>
              <a href="/agents/a" data-row-link="" onClick={(event) => followed(event.nativeEvent)}>a</a>
            </td>
            <td data-testid="cell">x</td>
            <td><button data-testid="actions">…</button></td>
          </tr>
        </tbody>
      </table>,
    );
    return followed;
  }

  it("follows the row's link on a plain click anywhere in the row", () => {
    const followed = renderRow();
    fireEvent.click(screen.getByTestId("cell"));
    expect(followed).toHaveBeenCalledOnce();
  });

  it.each([{ metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }])(
    "opens the link in a new tab on a modified click (%o)",
    (modifier) => {
      const open = vi.spyOn(window, "open").mockReturnValue(null);
      const followed = renderRow();
      fireEvent.click(screen.getByTestId("cell"), modifier);
      expect(open).toHaveBeenCalledWith(expect.stringMatching(/\/agents\/a$/), "_blank", "noopener");
      expect(followed).not.toHaveBeenCalled();
      open.mockRestore();
    },
  );

  it("opens the link in a new tab on a middle click", () => {
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    renderRow();
    fireEvent(screen.getByTestId("cell"), new MouseEvent("auxclick", { bubbles: true, button: 1 }));
    expect(open).toHaveBeenCalledOnce();
    open.mockRestore();
  });

  it("leaves the row's own controls alone", () => {
    const followed = renderRow();
    fireEvent.click(screen.getByTestId("actions"));
    expect(followed).not.toHaveBeenCalled();
  });
});
