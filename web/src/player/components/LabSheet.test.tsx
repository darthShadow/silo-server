import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState, type ReactElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { LabSheet, type LabSheetProps, type LabSheetTab } from "./LabSheet";

const mocks = vi.hoisted(() => ({ fetch: vi.fn() }));

vi.mock("@/api/client", async () => ({
  ...(await vi.importActual<typeof import("@/api/client")>("@/api/client")),
  fetchWithSession: mocks.fetch,
}));
vi.mock("@/hooks/useIsActingAdmin", () => ({ useIsActingAdmin: () => true }));
vi.mock("../hooks/useCoarsePointer", () => ({ useCoarsePointer: () => false }));

function reply(body: unknown) {
  return { res: { ok: true, status: 200, json: async () => body } };
}

const SOURCE_SECONDS = 700;

beforeEach(() => {
  sessionStorage.clear();
  mocks.fetch.mockReset();
  mocks.fetch.mockImplementation(async (path: string, init: RequestInit) => {
    if (path.endsWith("/ask")) {
      if (init.method === "POST") {
        return reply({
          // The model puts spaces between cites.
          answer: "He is the head chef [1] [2] [3].",
          sources: [1, 2, 3].map((n) => ({
            n,
            file_id: 7,
            content_id: "episode-7",
            season: 1,
            episode: 3,
            start_seconds: SOURCE_SECONDS + (n - 1) * 3,
            text: "I am the head chef.",
          })),
          through_seconds: 1381,
          episodes: 1,
        });
      }
      return reply({ available: true, episodes: 1 });
    }
    if (path.includes("/window?")) {
      return reply({
        language: "en",
        cues: [
          { start_seconds: 1370, end_seconds: 1372, text: "Table five is waiting." },
          { start_seconds: 1378, end_seconds: 1380, text: "Fire it now." },
        ],
      });
    }
    if (path.endsWith("/recap")) {
      return reply({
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
      });
    }
    if (path.includes("/recap?upto=")) {
      return reply({ events: [{ start_seconds: 30, text: "The line cooks argue." }] });
    }
    return { res: { ok: false, status: 404, json: async () => null } };
  });
});

afterEach(cleanup);

function props(over: Partial<LabSheetProps>): LabSheetProps {
  return {
    fileId: 7,
    currentTime: 1381,
    playing: false,
    isEpisode: true,
    current: { season: 1, episode: 3 },
    tab: "ask",
    onTab: () => {},
    onClose: () => {},
    onSeek: () => undefined,
    onPlay: () => {},
    dockClearance: 96,
    leaving: {
      fileId: 7,
      label: "S1 · E3 · 23:01",
      shortLabel: "S1 · E3",
      paused: true,
      tab: "ask",
      marks: null,
    },
    ...over,
  };
}

function around(node: ReactNode): ReactElement {
  return (
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>{node}</MemoryRouter>
    </QueryClientProvider>
  );
}

function sheet(over: Partial<LabSheetProps>): ReactElement {
  return around(<LabSheet {...props(over)} />);
}

/** A parent that holds the tab, as the player does. */
function Switching({ over }: { over: Partial<LabSheetProps> }) {
  const [tab, setTab] = useState<LabSheetTab>("ask");
  return <LabSheet {...props({ ...over, tab, onTab: setTab })} />;
}

async function askAQuestion() {
  const field = screen.getByRole("textbox", { name: "Ask about what happened" });
  fireEvent.change(field, { target: { value: "Who is the chef?" } });
  fireEvent.submit(field.closest("form") as HTMLFormElement);
  await screen.findByText(/AI answer/);
}

describe("LabSheet", () => {
  it("keeps the Ask answer through a seek its own source button made, not through the viewer's rewind", async () => {
    const view = render(sheet({}));
    await askAQuestion();

    // The source button seeks this video, and the playhead lands there.
    fireEvent.click(screen.getByRole("button", { name: /^Replay source 1/ }));
    view.rerender(sheet({ currentTime: SOURCE_SECONDS - 2 }));
    expect(screen.getByText(/AI answer/)).toBeInTheDocument();

    // The viewer scrubs back before the answer's pause: it goes.
    view.rerender(sheet({ currentTime: 100 }));
    await waitFor(() => expect(screen.queryByText(/AI answer/)).toBeNull());
  });

  it("plays when an Ask source of the same episode is replayed, after it has sought", async () => {
    const order: string[] = [];
    const onSeek = vi.fn(async (seconds: number) => {
      order.push(`seek ${seconds}`);
    });
    const onPlay = vi.fn(() => order.push("play"));
    render(sheet({ onSeek, onPlay }));
    await askAQuestion();

    fireEvent.click(screen.getByRole("button", { name: /^Replay source 2/ }));

    await waitFor(() => expect(onPlay).toHaveBeenCalledTimes(1));
    expect(order).toEqual([`seek ${SOURCE_SECONDS + 3 - 2}`, "play"]);
  });

  it("keeps the Ask question and answer through a switch to another tab and back", async () => {
    render(around(<Switching over={{}} />));
    await askAQuestion();

    fireEvent.mouseDown(screen.getByRole("tab", { name: "Just said" }), { button: 0 });
    await screen.findByText(/Select a line to replay/);
    expect(screen.queryByText(/AI answer/)).toBeNull();

    fireEvent.mouseDown(screen.getByRole("tab", { name: "Ask" }), { button: 0 });
    expect(await screen.findByText(/AI answer/)).toBeInTheDocument();
    expect(screen.getByText("Who is the chef?")).toBeInTheDocument();
  });

  it("keeps Just said's list when one of its own lines replays, and moves it on a seek elsewhere", async () => {
    const view = render(sheet({ tab: "said" }));
    const newest = await screen.findByRole("button", { name: /^Replay from 22:58/ });
    expect(screen.getByText(/Up to 23:01/)).toBeInTheDocument();

    // The line seeks a second before itself, and the playhead lands there.
    fireEvent.click(newest);
    view.rerender(sheet({ tab: "said", currentTime: 1377 }));
    expect(screen.getByText(/Up to 23:01/)).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: /^Replay from/ })).toHaveLength(2);

    // The viewer scrubs somewhere else: the list follows to the new moment.
    view.rerender(sheet({ tab: "said", currentTime: 1390 }));
    await waitFor(() => expect(screen.getByText(/Up to 23:10/)).toBeInTheDocument());
  });

  it("opens Recap with this episode first once the playhead is past five minutes", async () => {
    render(sheet({ tab: "recap", currentTime: 1250, playing: true }));

    await screen.findByText("A dish goes back to the kitchen.");
    const headings = screen.getAllByRole("heading", { level: 3 }).map((node) => node.textContent);
    expect(headings).toEqual(["This episode · through 20:00", "Earlier episodes"]);
  });

  it("keeps a run of citation pins, and the period after it, together on one line", async () => {
    render(sheet({}));
    await askAQuestion();

    const pins = screen.getAllByRole("button", { name: /^Show source/ });
    expect(pins).toHaveLength(3);
    const run = pins[0]?.parentElement;
    expect(pins.every((pin) => pin.parentElement === run)).toBe(true);
    expect(run).toHaveClass("whitespace-nowrap");
    expect(run?.textContent).toMatch(/\.$/);
  });

  it("keeps Recap's summary footer outside the scrolling panel, so no beat shows through it", async () => {
    render(sheet({ tab: "recap", currentTime: 1250 }));

    const footer = await screen.findByText(/AI summary/);
    expect(footer.closest(".hud-panel-scroll")).toBeNull();
  });
});
