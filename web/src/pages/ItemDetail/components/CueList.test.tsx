import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";

import { CueList, CueRow, PlayPill } from "./CueList";

function renderRows() {
  render(
    <CueList glide>
      <CueRow>
        <p>First line</p>
        <button type="button">Show lines</button>
        <PlayPill seconds={62} onClick={() => {}} />
      </CueRow>
      <CueRow>
        <p>Second line</p>
      </CueRow>
    </CueList>,
  );
  return screen.getAllByRole("listitem");
}

describe("CueList picking", () => {
  afterEach(cleanup);

  it("picks a row from its body, one row at a time", () => {
    const [first, second] = renderRows();

    fireEvent.click(screen.getByText("First line"));
    expect(first).toHaveAttribute("data-picked");

    fireEvent.click(screen.getByText("Second line"));
    expect(first).not.toHaveAttribute("data-picked");
    expect(second).toHaveAttribute("data-picked");
  });

  it("puts a picked row down when the pointer presses it again", () => {
    const [first] = renderRows();
    const body = screen.getByText("First line");
    const press = () => {
      fireEvent.pointerDown(body);
      fireEvent.click(body);
    };

    press();
    expect(first).toHaveAttribute("data-picked");

    press();
    expect(first).not.toHaveAttribute("data-picked");
  });

  it("picks a row from its Play pill, which is how the keyboard picks one", () => {
    const [first] = renderRows();

    fireEvent.click(screen.getByRole("button", { name: /^Play/ }));

    expect(first).toHaveAttribute("data-picked");
  });

  it("does not pick a row when one of its own buttons is used", () => {
    const [first] = renderRows();

    fireEvent.click(screen.getByRole("button", { name: "Show lines" }));

    expect(first).not.toHaveAttribute("data-picked");
  });
});
