import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { LineMarks } from "../types";
import { useEpisodeMatches } from "./useEpisodeMatches";

const mocks = vi.hoisted(() => ({ v2: vi.fn() }));

vi.mock("@/api/v2/request", async () => ({
  ...(await vi.importActual<typeof import("@/api/v2/request")>("@/api/v2/request")),
  v2: mocks.v2,
}));

function hit(file: number, start: number, text: string) {
  return {
    content_id: "series-1",
    file_id: String(file),
    start_seconds: start,
    lines: [{ start_seconds: start, end_seconds: start + 2, matched: true, text }],
  };
}

const MARKS: LineMarks = { fileId: 5, contentId: "series-1", query: "yes chef", times: [50] };

// One client per test: a client made in the wrapper would be new on every render.
let client = new QueryClient();

function wrapper({ children }: { children: ReactNode }) {
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

describe("useEpisodeMatches", () => {
  beforeEach(() => {
    mocks.v2.mockReset();
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  it("reads every page of the episode's matches and keeps only that file's, in order", async () => {
    mocks.v2
      .mockResolvedValueOnce({
        items: [hit(5, 50, "Yes, chef!"), hit(6, 20, "Yes chef, other episode")],
        page: { has_more: true, next_cursor: "c2" },
      })
      .mockResolvedValueOnce({
        items: [hit(5, 10, "Yes chef."), hit(5, 50, "Yes, chef!")],
        page: { has_more: false },
      });

    const { result } = renderHook(() => useEpisodeMatches(MARKS), { wrapper });

    await waitFor(() => expect(result.current).not.toBeNull());
    expect(result.current).toEqual([
      { time: 10, text: "Yes chef." },
      { time: 50, text: "Yes, chef!" },
    ]);
    expect(mocks.v2).toHaveBeenCalledTimes(2);
    expect(mocks.v2.mock.calls[1]?.[1]).toMatchObject({
      path: { id: "series-1" },
      query: { q: "yes chef", cursor: "c2" },
    });
  });

  it("answers null, so the launcher's own times stand, when the read fails or finds nothing", async () => {
    // An async throw makes the rejection when the read asks, not when the test sets up.
    mocks.v2.mockImplementation(async () => {
      throw new Error("down");
    });

    const { result } = renderHook(() => useEpisodeMatches(MARKS), { wrapper });

    await waitFor(() => expect(mocks.v2).toHaveBeenCalled());
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(client.getQueryCache().getAll()[0]?.state.status).toBe("error");
    expect(result.current).toBeNull();
  });

  it("reads nothing without marks", () => {
    const { result } = renderHook(() => useEpisodeMatches(null), { wrapper });

    expect(result.current).toBeNull();
    expect(mocks.v2).not.toHaveBeenCalled();
  });
});
