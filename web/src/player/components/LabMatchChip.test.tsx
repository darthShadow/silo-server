import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { chipPosition, LabMatchChip } from "./LabMatchChip";

afterEach(cleanup);

const TIMES = [10, 100, 200];

describe("chipPosition", () => {
  it("counts a line the jump landed on as the line the playhead is at, and steps by index", () => {
    // A jump to the second line lands two seconds before it.
    expect(chipPosition(TIMES, 98)).toEqual({ at: 1, prev: 0, next: 2 });
  });

  it("between lines, Previous is the last line passed and Next the first one ahead", () => {
    expect(chipPosition(TIMES, 150)).toEqual({ at: -1, prev: 1, next: 2 });
    expect(chipPosition(TIMES, 0)).toEqual({ at: -1, prev: -1, next: 0 });
  });

  it("has no Next on the last line", () => {
    expect(chipPosition(TIMES, 198)).toEqual({ at: 2, prev: 1, next: -1 });
  });
});

describe("LabMatchChip", () => {
  function chip(currentTime: number, onSeek = vi.fn()) {
    render(
      <LabMatchChip
        marks={{ fileId: 1, contentId: "c", query: "yes chef", times: TIMES }}
        currentTime={currentTime}
        dockClearance={96}
        where="episode"
        onSeek={onSeek}
        onClear={() => {}}
      />,
    );
    return onSeek;
  }

  it("counts the line it is at among all the episode's matches", () => {
    chip(98);

    expect(screen.getByText(/· 2 of 3/)).toBeInTheDocument();
  });

  it("steps to the neighbouring line, from two seconds before it", () => {
    const onSeek = chip(98);

    fireEvent.click(screen.getByRole("button", { name: "Next line" }));
    fireEvent.click(screen.getByRole("button", { name: "Previous line" }));

    expect(onSeek.mock.calls).toEqual([[198], [8]]);
  });

  it("is not an open menu, so the player still hides its controls", () => {
    chip(98);

    // VideoPlayer's hasOpenPlayerMenu holds the controls up while it finds this
    // selector in the player.
    expect(document.body.querySelector('[role="menu"], [data-player-menu]')).toBeNull();
  });

  it("keeps the keys pressed on its buttons from the player's shortcuts, except Escape", () => {
    chip(98);
    const onKey = vi.fn();
    document.addEventListener("keydown", onKey);
    try {
      const next = screen.getByRole("button", { name: "Next line" });
      fireEvent.keyDown(next, { key: "f" });
      fireEvent.keyDown(next, { key: " " });
      expect(onKey).not.toHaveBeenCalled();

      fireEvent.keyDown(next, { key: "Escape" });
      expect(onKey).toHaveBeenCalledTimes(1);
    } finally {
      document.removeEventListener("keydown", onKey);
    }
  });
});
