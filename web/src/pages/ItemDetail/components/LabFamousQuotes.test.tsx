import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { LabFamousQuotes } from "./LabFamousQuotes";

const mocks = vi.hoisted(() => ({ fetch: vi.fn() }));

vi.mock("@/api/client", async () => ({
  ...(await vi.importActual<typeof import("@/api/client")>("@/api/client")),
  fetchWithSession: mocks.fetch,
}));
vi.mock("@/hooks/useEpisodeSpoilerPrefs", () => ({
  useEpisodeSpoilerPrefs: () => ({ hideOverviews: false }),
}));
vi.mock("@/playback/watchPlaybackContext", () => ({
  useWatchPlaybackController: () => ({ startPlayback: vi.fn() }),
}));

afterEach(cleanup);

describe("LabFamousQuotes", () => {
  it("says it may contain spoilers while closed, and shows a quote's anchor line first", async () => {
    mocks.fetch.mockResolvedValue({
      res: {
        ok: true,
        status: 200,
        json: async () => ({
          state: "ok",
          total: 1,
          page_title: "Harbor Lights",
          page_url: "https://en.wikiquote.org/wiki/Harbor_Lights",
          quotes: [
            {
              lines: [{ text: "Table four." }, { text: "Yes, chef!" }, { text: "Go." }],
              anchor: 1,
              file_id: 11,
              content_id: "episode-1",
              season: 1,
              episode: 2,
              start_seconds: 62,
            },
          ],
        }),
      },
    });
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <LabFamousQuotes contentId="series-1" />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(screen.getByText("May contain spoilers")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /^Quotes/ }));

    expect(await screen.findByText("Yes, chef!")).toBeInTheDocument();
    expect(screen.queryByText("Table four.")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Show full quote" }));
    expect(screen.getByText("Table four.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Hide full quote" })).toBeInTheDocument();
  });
});
