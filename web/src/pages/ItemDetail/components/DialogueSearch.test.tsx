import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import DialogueSearch from "./DialogueSearch";

const mocks = vi.hoisted(() => ({ v2: vi.fn(), startPlayback: vi.fn(), admin: false }));

vi.mock("@/hooks/useIsActingAdmin", () => ({ useIsActingAdmin: () => mocks.admin }));

vi.mock("@/api/v2/request", async () => ({
  ...(await vi.importActual<typeof import("@/api/v2/request")>("@/api/v2/request")),
  v2: mocks.v2,
}));
vi.mock("@/api/v2/people", () => ({
  getPeopleSearchCapabilities: async () => ({ dialogue_search: true }),
}));
vi.mock("@/hooks/useEpisodeSpoilerPrefs", () => ({
  useEpisodeSpoilerPrefs: () => ({ hideOverviews: false }),
}));
vi.mock("@/playback/watchPlaybackContext", () => ({
  useWatchPlaybackController: () => ({ startPlayback: mocks.startPlayback }),
}));

const POLL_MS = 3000;
const POLL_LIMIT_MS = 2 * 60 * 1000;

function line(start: number, text: string, matched = false) {
  return { start_seconds: start, end_seconds: start + 2, matched, text };
}

function hit(startSeconds: number, text: string) {
  return {
    content_id: "episode-1",
    file_id: "11",
    start_seconds: startSeconds,
    end_seconds: startSeconds + 2,
    season_number: 1,
    episode_number: 2,
    title: "Pilot",
    lines: [line(startSeconds, text, true)],
  };
}

function answer(
  counts: Partial<Record<"ready" | "preparing" | "busy", number>>,
  items = [hit(62, "Hello there")],
) {
  return {
    files: { ready: 0, preparing: 0, busy: 0, no_subtitles: 0, failed: 0, ...counts },
    items,
    language: "en",
    languages: ["en"],
    page: { has_more: true, next_cursor: "next-1" },
  };
}

async function search(query: string) {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <DialogueSearch contentId="series-1" />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  fireEvent.change(await screen.findByRole("textbox"), { target: { value: query } });
}

// The panel asks again on an interval and counts its two minutes on the clock;
// both are faked. Timeouts stay real: the typing pause and the query's own
// notifications run on them.
describe("DialogueSearch", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    mocks.v2.mockReset();
    mocks.startPlayback.mockReset();
    mocks.admin = false;
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it("stops reading and offers more once the server has kept reading for two minutes", async () => {
    mocks.v2.mockResolvedValue(answer({ ready: 1, preparing: 2, busy: 1 }));
    await search("hello there");

    expect(await screen.findByText(/Reading subtitles for/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
    expect(screen.queryByText(/Silo is busy/)).toBeNull();

    // Two minutes on, the next answer still has files preparing.
    vi.setSystemTime(Date.now() + POLL_LIMIT_MS);
    await act(async () => {
      vi.advanceTimersByTime(POLL_MS);
    });

    expect(await screen.findByRole("button", { name: "Show more" })).toBeInTheDocument();
    expect(screen.queryByText(/Reading subtitles for/)).toBeNull();
    expect(screen.getByText(/Silo is busy/)).toBeInTheDocument();
    // The cap holds: the panel stops asking, it does not ask for ever.
    const asked = mocks.v2.mock.calls.length;
    await act(async () => {
      vi.advanceTimersByTime(10 * POLL_MS);
    });
    expect(mocks.v2.mock.calls.length).toBe(asked);
  });

  it("keeps Show more when a later page reports files preparing", async () => {
    mocks.v2
      .mockResolvedValueOnce(answer({ ready: 1 }))
      .mockResolvedValueOnce(answer({ ready: 1, preparing: 1 }, [hit(90, "Hello there again")]));
    await search("hello there");

    fireEvent.click(await screen.findByRole("button", { name: "Show more" }));

    // The panel asks only the first page again, so a later page's preparing
    // count neither polls nor hides Show more. The found words are marked, so the
    // line's text is split across elements.
    expect(
      await screen.findByText(
        (_, node) => node?.tagName === "P" && node.textContent === "Hello there again",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Show more" })).toBeInTheDocument();
    expect(screen.queryByText(/Reading subtitles for/)).toBeNull();
  });

  it("plays a hit from two seconds before its line and says which line it is", async () => {
    mocks.v2.mockResolvedValue(answer({ ready: 1 }));
    await search("hello there");

    fireEvent.click(await screen.findByRole("button", { name: /^Play/ }));

    expect(mocks.startPlayback).toHaveBeenCalledWith(
      expect.objectContaining({
        contentId: "episode-1",
        fileId: 11,
        versionPicked: true,
        startSeconds: 60,
        lineSeconds: 62,
        // One line is enough: the player reads the rest of the episode's matches.
        lineMarks: expect.objectContaining({ fileId: 11, contentId: "episode-1", times: [62] }),
      }),
      "viewer",
    );
  });

  it("shows five lines first and the loaded rest behind Show more", async () => {
    const lines = [1, 2, 3, 4, 5, 6, 7].map((n) => hit(n * 100, `Hello there ${n}`));
    mocks.v2.mockResolvedValue(answer({ ready: 1 }, lines));
    await search("hello there");

    expect(await screen.findAllByRole("button", { name: /^Play/ })).toHaveLength(5);

    fireEvent.click(screen.getByRole("button", { name: "Show more" }));

    expect(screen.getAllByRole("button", { name: /^Play/ })).toHaveLength(7);
  });

  it("offers the lab's other modes to an administrator only", async () => {
    mocks.v2.mockResolvedValue(answer({ ready: 1 }));
    await search("hello there");
    expect(screen.queryByRole("button", { name: "Describe" })).toBeNull();
    cleanup();

    mocks.admin = true;
    await search("hello there");
    expect(await screen.findByRole("button", { name: "Describe" })).toBeInTheDocument();
  });

  it("lists two lines that start together without a key clash", async () => {
    const together = hit(62, "Hello there");
    together.lines = [line(62, "Hello there", true), line(62, "Hello there, again")];
    mocks.v2.mockResolvedValue(answer({ ready: 2 }, [together, hit(62, "Hello there")]));
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});

    await search("hello there");

    expect(await screen.findAllByRole("button", { name: /^Play/ })).toHaveLength(2);
    expect(errors.mock.calls.flat().join(" ")).not.toMatch(/same key/);
    errors.mockRestore();
  });
});
