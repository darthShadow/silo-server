import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { LabSearchModes } from "./LabSceneSearch";
import { gapText } from "./LabTwoClues";

const mocks = vi.hoisted(() => ({ fetch: vi.fn() }));

vi.mock("@/api/client", async () => ({
  ...(await vi.importActual<typeof import("@/api/client")>("@/api/client")),
  fetchWithSession: mocks.fetch,
}));
vi.mock("@/hooks/useIsActingAdmin", () => ({ useIsActingAdmin: () => true }));
vi.mock("@/hooks/useEpisodeSpoilerPrefs", () => ({
  useEpisodeSpoilerPrefs: () => ({ hideOverviews: false }),
}));
vi.mock("@/playback/watchPlaybackContext", () => ({
  useWatchPlaybackController: () => ({ startPlayback: vi.fn() }),
}));

afterEach(cleanup);

function renderModes() {
  mocks.fetch.mockResolvedValue({ res: { ok: false, status: 404, json: async () => null } });
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <LabSearchModes
          contentId="series-1"
          titleName="Harbor Lights"
          lineQuery="yes chef"
          line={() => <p>Find a line panel</p>}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("LabSearchModes", () => {
  it("links to the Understory view in Find a line and Describe, and not in Two lines", () => {
    renderModes();
    expect(screen.getByRole("link", { name: "Search all titles" })).toHaveAttribute(
      "href",
      "/dialogue?q=yes+chef&mode=line",
    );

    fireEvent.click(screen.getByRole("button", { name: "Two lines" }));
    expect(screen.queryByRole("link", { name: "Search all titles" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Describe" }));
    expect(screen.getByRole("link", { name: "Search all titles" })).toBeInTheDocument();
  });
});

describe("gapText", () => {
  it("says how far apart the two clues are", () => {
    expect(gapText(0)).toBe("Same line");
    expect(gapText(0.4)).toBe("<1s apart");
    expect(gapText(12.4)).toBe("12s apart");
  });
});
