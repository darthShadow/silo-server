import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import LabDialogueView from "./LabDialogueView";

const mocks = vi.hoisted(() => ({ v2: vi.fn(), fetch: vi.fn(), startPlayback: vi.fn() }));

vi.mock("@/api/v2/request", async () => ({
  ...(await vi.importActual<typeof import("@/api/v2/request")>("@/api/v2/request")),
  v2: mocks.v2,
}));
vi.mock("@/api/client", async () => ({
  ...(await vi.importActual<typeof import("@/api/client")>("@/api/client")),
  fetchWithSession: mocks.fetch,
}));
vi.mock("@/hooks/queries/catalogRead", () => ({ fetchCatalogItemDetail: async () => ({}) }));
vi.mock("@/hooks/useIsActingAdmin", () => ({ useIsActingAdmin: () => true }));
vi.mock("@/hooks/useEpisodeSpoilerPrefs", () => ({
  useEpisodeSpoilerPrefs: () => ({ hideOverviews: false }),
}));
vi.mock("@/playback/watchPlaybackContext", () => ({
  useWatchPlaybackController: () => ({ startPlayback: mocks.startPlayback }),
}));

function hit(startSeconds: number) {
  return {
    content_id: "episode-1",
    file_id: "11",
    start_seconds: startSeconds,
    end_seconds: startSeconds + 2,
    season_number: 1,
    episode_number: 2,
    title: "Pilot",
    lines: [
      {
        start_seconds: startSeconds,
        end_seconds: startSeconds + 2,
        matched: true,
        text: "Hello there",
      },
    ],
  };
}

function answer(preparing: number, items: ReturnType<typeof hit>[]) {
  return {
    files: { ready: 1, preparing, busy: 0, no_subtitles: 0, failed: 0 },
    items,
    language: "en",
    languages: ["en"],
    page: { has_more: false },
  };
}

function json(body: unknown) {
  return { ok: true, status: 200, json: async () => body };
}

function renderView(url: string) {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter initialEntries={[url]}>
        <Routes>
          <Route path="/dialogue" element={<LabDialogueView />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("LabDialogueView", () => {
  beforeEach(() => {
    mocks.v2.mockReset();
    mocks.startPlayback.mockReset();
    mocks.fetch.mockReset();
    mocks.fetch.mockImplementation(async (path: string) => {
      if (path === "/api/v2/lab/dialogue/titles") {
        return {
          res: json({
            indexed: 2,
            titles: [{ content_id: "series-1", name: "Harbor Lights", type: "series", indexed: 2 }],
          }),
        };
      }
      return { res: { ok: false, status: 404, json: async () => null } };
    });
  });

  afterEach(cleanup);

  it("hides the old mode's results until the viewer searches again", async () => {
    mocks.v2.mockResolvedValue(answer(0, [hit(10), hit(20)]));
    renderView("/dialogue?q=hello&mode=line");
    expect((await screen.findAllByRole("button", { name: /^Play/ })).length).toBe(2);

    fireEvent.click(screen.getByRole("button", { name: "Describe" }));

    expect(screen.queryAllByRole("button", { name: /^Play/ })).toHaveLength(0);
    expect(screen.getByText("Finds scenes by meaning, not exact words.")).toBeInTheDocument();
    expect(screen.getByText('Press Search to describe "hello".')).toBeInTheDocument();
    // Switching the mode alone asks the embedding provider nothing.
    expect(mocks.fetch.mock.calls.some(([path]) => String(path).includes("/scenes"))).toBe(false);
  });

  it("returns to the landing when the field is cleared, results gone and the field empty", async () => {
    mocks.v2.mockResolvedValue(answer(0, [hit(10), hit(20)]));
    renderView("/dialogue?q=hello&mode=line");
    await screen.findAllByRole("button", { name: /^Play/ });

    fireEvent.click(screen.getByRole("button", { name: "Clear search" }));

    expect(screen.queryAllByRole("button", { name: /^Play/ })).toHaveLength(0);
    expect(screen.getByRole("textbox", { name: "Find a line" })).toHaveValue("");
    expect(screen.getByText("Matches words or phrases from subtitles.")).toBeInTheDocument();
  });

  it("does not run Describe when the title chip is removed after a switch to Describe", async () => {
    mocks.v2.mockResolvedValue(answer(0, [hit(10), hit(20)]));
    renderView("/dialogue?q=hello&mode=line&content_id=series-1");
    await screen.findAllByRole("button", { name: /^Play/ });

    fireEvent.click(screen.getByRole("button", { name: "Describe" }));
    fireEvent.click(screen.getByRole("button", { name: "Search all titles" }));

    // The mode that was searched stays; Describe waits for the Search button.
    expect(await screen.findByText('Press Search to describe "hello".')).toBeInTheDocument();
    expect(mocks.fetch.mock.calls.some(([path]) => String(path).includes("/scenes"))).toBe(false);
  });

  it("hands the player every match the list holds for the episode, not only the lines the card shows", async () => {
    mocks.v2.mockResolvedValue(answer(0, [hit(10), hit(20), hit(30), hit(40), hit(50)]));
    renderView("/dialogue?q=hello&mode=line");

    const plays = await screen.findAllByRole("button", { name: /^Play/ });
    expect(plays).toHaveLength(3);
    fireEvent.click(plays[0] as HTMLElement);

    expect(mocks.startPlayback).toHaveBeenCalledWith(
      expect.objectContaining({
        fileId: 11,
        lineMarks: expect.objectContaining({
          fileId: 11,
          contentId: "episode-1",
          query: "hello",
          times: [10, 20, 30, 40, 50],
        }),
      }),
      "viewer",
    );
  });

  it("asks again for a title whose subtitles were still being read", async () => {
    mocks.v2.mockResolvedValueOnce(answer(1, [])).mockResolvedValue(answer(0, [hit(10), hit(20)]));
    renderView("/dialogue?q=hello&mode=line");

    fireEvent.click(await screen.findByRole("button", { name: "Search again" }));

    await waitFor(() => expect(screen.getAllByRole("button", { name: /^Play/ }).length).toBe(2));
    expect(screen.queryByText("Still reading subtitles.")).toBeNull();
  });
});
