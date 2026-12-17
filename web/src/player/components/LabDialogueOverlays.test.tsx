import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { readLabReturn } from "../labReturn";
import { LabDialogueOverlays } from "./LabDialogueOverlays";

const mocks = vi.hoisted(() => ({ fetch: vi.fn() }));

vi.mock("@/api/client", async () => ({
  ...(await vi.importActual<typeof import("@/api/client")>("@/api/client")),
  fetchWithSession: mocks.fetch,
}));
vi.mock("@/hooks/useIsActingAdmin", () => ({ useIsActingAdmin: () => true }));

function reply(body: unknown) {
  return { res: { ok: true, status: 200, json: async () => body } };
}

const RECAP = {
  model: "m",
  earlier: [],
  bullets: [
    {
      text: "A dish goes back to the kitchen.",
      season: 1,
      episode: 1,
      file_id: 5,
      content_id: "episode-5",
      start_seconds: 60,
    },
  ],
};

const LEAVING = {
  fileId: 7,
  label: "S1 · E3 · 0:20",
  shortLabel: "S1 · E3",
  paused: false,
  tab: null,
  marks: null,
} as const;

beforeEach(() => {
  sessionStorage.clear();
  mocks.fetch.mockReset();
  mocks.fetch.mockImplementation(async (path: string) => {
    if (path.includes("/window?")) {
      return reply({
        language: "en",
        cues: [
          {
            start_seconds: 10,
            end_seconds: 14,
            text: "He never came back.",
            origin: {
              file_id: 9,
              content_id: "episode-9",
              season: 9,
              episode: 2,
              start_seconds: 1848,
              text: "He never came back.",
            },
          },
        ],
      });
    }
    return reply(RECAP);
  });
});

afterEach(cleanup);

function overlays(over: Partial<ComponentProps<typeof LabDialogueOverlays>>) {
  return (
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <LabDialogueOverlays
          fileId={7}
          currentTime={10}
          playing
          recap={null}
          isEpisode
          sheetOpen={false}
          onOpenSheet={() => {}}
          leaving={LEAVING}
          {...over}
        />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

describe("LabDialogueOverlays", () => {
  it("names the episode-start chip Story and opens the Recap tab with it", async () => {
    const onOpenSheet = vi.fn();
    render(overlays({ onOpenSheet }));

    fireEvent.click(await screen.findByRole("button", { name: "Story" }));

    expect(onOpenSheet).toHaveBeenCalledWith("recap");
  });

  it("shows no chip during the app's own recap segment", async () => {
    render(overlays({ recap: { start: 0, end: 60 }, currentTime: 11 }));

    // The recap line's card is up, so the segment's own reads have answered. The
    // chip is not there, and the summary behind it was never asked for.
    await screen.findByText("From an earlier episode");
    expect(screen.queryByRole("button", { name: "Story" })).toBeNull();
    expect(mocks.fetch.mock.calls.some(([path]) => String(path).endsWith("/recap"))).toBe(false);
  });

  it("offers the recap line's origin as Watch S9 · E2 at 30:48 and records where to come back to", async () => {
    render(overlays({ recap: { start: 0, end: 60 }, currentTime: 11, leaving: LEAVING }));

    fireEvent.click(await screen.findByRole("button", { name: "Watch S9 · E2 at 30:48" }));

    expect(screen.queryByText("From an earlier episode")).not.toBeNull();
    expect(readLabReturn()).toMatchObject({
      fileId: 7,
      toFileId: 9,
      label: "S1 · E3 · 0:20",
      shortLabel: "S1 · E3",
      paused: false,
    });
  });
});
