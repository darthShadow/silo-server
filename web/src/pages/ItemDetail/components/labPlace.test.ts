import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { playKey, readLabPlace, saveLabPlace } from "./labPlace";

describe("labPlace", () => {
  beforeEach(() => {
    sessionStorage.clear();
    vi.useFakeTimers();
  });
  afterEach(() => vi.useRealTimers());

  it("gives back the place saved for this page address, with the row that was played", () => {
    saveLabPlace({ href: "/dialogue?q=hello", y: 640, key: playKey(11, 62) });

    expect(readLabPlace("/dialogue?q=hello")).toMatchObject({ y: 640, key: "11:62" });
    expect(readLabPlace("/dialogue?q=other")).toBeNull();
  });

  it("forgets a place after an hour, which belongs to a visit that is over", () => {
    saveLabPlace({ href: "/dialogue?q=hello", y: 640 });

    vi.setSystemTime(Date.now() + 61 * 60 * 1000);

    expect(readLabPlace("/dialogue?q=hello")).toBeNull();
  });
});
