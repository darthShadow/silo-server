import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { clearLabReturn, readLabReturn, saveLabReturn } from "./labReturn";

const RECORD = {
  fileId: 7,
  toFileId: 9,
  href: "/watch/series-1?t=1980",
  label: "S9 · E3 · 33:00",
  shortLabel: "S9 · E3",
  paused: true,
  tab: "ask",
  marks: null,
} as const;

describe("labReturn", () => {
  beforeEach(() => {
    sessionStorage.clear();
    vi.useFakeTimers();
  });
  afterEach(() => vi.useRealTimers());

  it("keeps the moment a replay left until it is cleared", () => {
    saveLabReturn(RECORD);

    expect(readLabReturn()).toMatchObject({ fileId: 7, toFileId: 9, paused: true, tab: "ask" });

    clearLabReturn();
    expect(readLabReturn()).toBeNull();
  });

  it("forgets a record after three hours, which belongs to a viewing that is over", () => {
    saveLabReturn(RECORD);

    vi.setSystemTime(Date.now() + 3 * 60 * 60 * 1000 + 1000);

    expect(readLabReturn()).toBeNull();
  });
});
