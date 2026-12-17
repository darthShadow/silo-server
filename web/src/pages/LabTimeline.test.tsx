import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { LabTimeline, type TimelineLine } from "./LabTimeline";

afterEach(cleanup);

function line(key: string, seconds: number, text: string): TimelineLine {
  return { key, fileId: "11", seconds, episode: "S01E02", text };
}

function renderTimeline(lines: TimelineLine[], onPick = vi.fn()) {
  render(
    <LabTimeline
      lines={lines}
      hasMore={false}
      hiddenCount={0}
      lit={null}
      current={null}
      onPick={onPick}
    />,
  );
  const toggle = screen.getByRole("button", { name: /^Timeline/ });
  if (toggle.getAttribute("aria-expanded") === "false") fireEvent.click(toggle);
  return onPick;
}

describe("LabTimeline", () => {
  it("goes to a single mark's line at once, with the count in the toggle", () => {
    const onPick = renderTimeline([line("a", 60, "- Yes, chef!")]);

    expect(screen.getByRole("button", { name: /^Timeline/ })).toHaveTextContent("1 line");
    fireEvent.click(screen.getByRole("button", { name: 'Jump to S01E02 at 1:00: "Yes, chef!"' }));

    expect(onPick).toHaveBeenCalledWith("a");
  });

  it("opens a short list from a merged mark, and each line in it goes to its row", () => {
    // Before the strip is measured every mark sits at one place, so they merge.
    const onPick = renderTimeline([
      line("a", 60, "Yes, chef!"),
      line("b", 62, "Behind!"),
      line("c", 64, "Hot!"),
    ]);

    fireEvent.click(screen.getByRole("button", { name: /and 2 more nearby$/ }));
    const list = screen.getByRole("list", { name: "Lines at this mark" });
    expect(within(list).getAllByRole("button")).toHaveLength(3);
    expect(onPick).not.toHaveBeenCalled();

    fireEvent.click(within(list).getByRole("button", { name: /Behind!/ }));

    expect(onPick).toHaveBeenCalledWith("b");
    expect(screen.queryByRole("list", { name: "Lines at this mark" })).toBeNull();
  });
});
