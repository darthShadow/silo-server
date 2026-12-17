/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { ChevronDown } from "lucide-react";
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";

import { useMediaQuery } from "@/hooks/useMediaQuery";
import { formatClock } from "@/lib/markers";
import { cn } from "@/lib/utils";

import { plainLine } from "./ItemDetail/components/labMarks";

// The episode strip of the Understory view scoped to one title: one lane per
// video, a mark at each loaded line the profile may see, and one time scale for
// every lane. A lane ends where its video ends when the server sent the length
// (duration_seconds), else the strip reads as time across the loaded lines. A
// mark moves the list to its line and does not play; pointing at a line lights
// its mark. It reads only the lines the list already holds and fetches nothing.
//
// Two marks closer than MERGE_PX merge into one, drawn as one wider bar that
// leads to the first of them. Each mark's button spans the stretch of the lane
// that is nearer to it than to its neighbours, up to 1.5 rem across, so buttons
// never overlap whatever the lane's width. Time runs left to right in every
// language, so positions along a lane are physical. The lane gutter is one
// variable, read by the labels, the axis and the caption.

export interface TimelineLine {
  /** The list row's key. */
  key: string;
  fileId: string;
  seconds: number;
  /** "S08E03", or "Movie". */
  episode: string;
  version?: string;
  /** The video's length in seconds, when the server knows it. */
  duration?: number;
  /** The matched line, for the mark's name. */
  text: string;
}

interface Lane {
  fileId: string;
  episode: string;
  version?: string;
  duration?: number;
  lines: TimelineLine[];
}

interface Mark {
  /** The first line of a run of lines closer than the merge distance, which the mark leads to. */
  lead: TimelineLine;
  keys: string[];
  /** The lines of the run, in order: a merged mark lists them. */
  lines: TimelineLine[];
}

/** A mark with its place along the lane and the stretch its button covers, in px. */
interface PlacedMark extends Mark {
  at: number;
  from: number;
  to: number;
}

/** The time scale ends at the next multiple of this many seconds. */
const SCALE_STEP_SECONDS = 300;
/** Axis labels every ten minutes, none within seven of the end. */
const AXIS_STEP_SECONDS = 600;
const AXIS_END_GAP_SECONDS = 420;
/**
 * Marks closer than this many measured pixels merge into one that leads to the
 * first of them: 6 px for a pointer, 32 px under a finger, so every mark's button
 * can be 32 px wide.
 */
const MERGE_PX = 6;
const MERGE_PX_TOUCH = 32;
/** A mark's button reaches at most this many rem to each side of the mark; 1 rem is 32 px across. */
const HIT_REACH_REM = 0.75;
const HIT_REACH_REM_TOUCH = 1;
const WIDE_QUERY = "(min-width: 768px)";
/** A strip with more lanes than this starts closed, so the first result stays on screen. */
const MAX_LANES_OPEN = 4;

function lanesOf(lines: TimelineLine[]): Lane[] {
  const lanes = new Map<string, Lane>();
  for (const line of lines) {
    const lane = lanes.get(line.fileId);
    if (lane) lane.lines.push(line);
    else {
      lanes.set(line.fileId, {
        fileId: line.fileId,
        episode: line.episode,
        version: line.version,
        duration: line.duration,
        lines: [line],
      });
    }
  }
  return [...lanes.values()];
}

function marksOf(lane: Lane, end: number, trackPx: number, mergePx = MERGE_PX): Mark[] {
  const marks: Mark[] = [];
  let leadPx = Number.NEGATIVE_INFINITY;
  for (const line of lane.lines) {
    const px = (line.seconds / end) * trackPx;
    const last = marks.at(-1);
    if (last && px - leadPx < mergePx) {
      last.keys.push(line.key);
      last.lines.push(line);
    } else {
      marks.push({ lead: line, keys: [line.key], lines: [line] });
      leadPx = px;
    }
  }
  return marks;
}

/** Gives each mark the stretch of the lane that is nearer to it than to a neighbour. */
function placeMarks(marks: Mark[], end: number, trackPx: number, reachPx: number): PlacedMark[] {
  const at = marks.map((mark) => (mark.lead.seconds / end) * trackPx);
  return marks.map((mark, index) => {
    const here = at[index] ?? 0;
    const before = at[index - 1];
    const after = at[index + 1];
    return {
      ...mark,
      at: here,
      from: Math.max(here - reachPx, before === undefined ? -Infinity : (before + here) / 2),
      to: Math.min(here + reachPx, after === undefined ? Infinity : (here + after) / 2),
    };
  });
}

/**
 * Whether the strip starts open: on a window wide enough to give it room, and
 * with few enough lanes that the first result stays near the top.
 */
function startsOpen(laneCount: number): boolean {
  if (laneCount > MAX_LANES_OPEN) return false;
  if (typeof window.matchMedia !== "function") return true;
  return window.matchMedia(WIDE_QUERY).matches;
}

function axisShift(index: number, count: number): string {
  if (index === 0) return "";
  return index === count - 1 ? "-translate-x-full" : "-translate-x-1/2";
}

function countText(count: number, hasMore: boolean): string {
  if (hasMore) return `First ${count} lines`;
  return `${count} ${count === 1 ? "line" : "lines"}`;
}

export function LabTimeline({
  lines,
  hasMore,
  hiddenCount,
  lit,
  current,
  onPick,
}: {
  /** The loaded lines the profile may see, in the list's order. */
  lines: TimelineLine[];
  /** The title has more matches than the list has loaded. */
  hasMore: boolean;
  /** Loaded lines left out because their episode is unwatched. */
  hiddenCount: number;
  /** The key of the line under the pointer or the focus. */
  lit: string | null;
  /** The key of the line a mark last moved to. */
  current: string | null;
  onPick: (key: string) => void;
}) {
  const bodyId = useId();
  const listId = useId();
  const lanes = useMemo(() => lanesOf(lines), [lines]);
  const coarse = useMediaQuery("(pointer: coarse)");
  const [open, setOpen] = useState(() => startsOpen(lanes.length));
  // The merged mark whose short list is open: its lead line's key.
  const [listed, setListed] = useState<string | null>(null);
  // The width of a lane's track and the size of a rem, both measured on screen.
  const [measured, setMeasured] = useState({ trackPx: 0, remPx: 16 });
  const observer = useRef<ResizeObserver | null>(null);
  // Measures the first lane's track, so marks that would touch can merge.
  const trackRef = useCallback((node: HTMLDivElement | null) => {
    observer.current?.disconnect();
    observer.current = null;
    if (!node || typeof ResizeObserver === "undefined") return;
    observer.current = new ResizeObserver(([entry]) =>
      setMeasured({
        trackPx: entry?.contentRect.width ?? 0,
        remPx: parseFloat(getComputedStyle(document.documentElement).fontSize) || 16,
      }),
    );
    observer.current.observe(node);
  }, []);

  // A press outside the open list puts it away.
  useEffect(() => {
    if (listed === null) return;
    const away = (event: PointerEvent) => {
      if (!(event.target instanceof Element) || !event.target.closest("[data-tl-mark-list]")) {
        setListed(null);
      }
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, [listed]);
  if (lanes.length === 0) return null;

  const longest = Math.max(
    ...lanes.map((lane) => Math.max(lane.duration ?? 0, lane.lines.at(-1)?.seconds ?? 0)),
  );
  const end = Math.max(
    SCALE_STEP_SECONDS,
    Math.ceil(longest / SCALE_STEP_SECONDS) * SCALE_STEP_SECONDS,
  );
  const { trackPx, remPx } = measured;
  const reachPx = (coarse ? HIT_REACH_REM_TOUCH : HIT_REACH_REM) * remPx;
  const mergePx = coarse ? MERGE_PX_TOUCH : MERGE_PX;
  const placedLanes = lanes.map((lane) =>
    placeMarks(marksOf(lane, end, trackPx, mergePx), end, trackPx, reachPx),
  );
  const listedMark = placedLanes.flat().find((mark) => mark.lead.key === listed);
  const percent = (seconds: number) => `${Math.min(100, (seconds / end) * 100)}%`;
  const ticks: number[] = [];
  for (let at = 0; at < end; at += AXIS_STEP_SECONDS) {
    if (end - at >= AXIS_END_GAP_SECONDS) ticks.push(at);
  }
  ticks.push(end);

  return (
    <section aria-label="Timeline of matches" className="mb-8 [--tl-gutter:4rem]">
      <header className="flex flex-wrap items-center gap-x-4">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={bodyId}
          onClick={() => setOpen((value) => !value)}
          className="focus-visible:ring-ring [@media(hover:hover)]:hover:bg-card -ms-2.5 inline-flex min-h-11 items-center gap-1.5 rounded-lg ps-2 pe-3 text-base font-bold outline-none focus-visible:ring-2"
        >
          <ChevronDown
            aria-hidden
            className={cn(
              "size-4 transition-transform motion-reduce:transition-none",
              !open && "-rotate-90",
            )}
          />
          Timeline
          {/* The count sits in the toggle, so a closed strip still says what it holds. */}
          <span className="text-muted-foreground text-sm font-normal">
            · {countText(lines.length, hasMore)}
          </span>
        </button>
      </header>
      <div
        id={bodyId}
        inert={!open}
        className={cn(
          "grid transition-[grid-template-rows] duration-300 motion-reduce:transition-none",
          open ? "grid-rows-[1fr]" : "grid-rows-[0fr]",
        )}
      >
        <div className="min-h-0 overflow-hidden">
          <div className="relative mt-3.5 pt-2">
            {lanes.map((lane, laneIndex) => (
              <div
                key={lane.fileId}
                className="grid h-9 grid-cols-[var(--tl-gutter)_minmax(0,1fr)] items-center pointer-coarse:h-11"
              >
                <span
                  className="text-muted-foreground truncate text-xs font-semibold tabular-nums"
                  title={lane.version ? `${lane.episode} · ${lane.version}` : undefined}
                >
                  {lane.episode}
                </span>
                <div ref={laneIndex === 0 ? trackRef : undefined} className="relative h-full">
                  <span
                    aria-hidden
                    className="bg-foreground/10 absolute inset-y-0 start-0 my-auto h-1 rounded-full"
                    style={{ width: lane.duration ? percent(lane.duration) : "100%" }}
                  />
                  {(placedLanes[laneIndex] ?? []).map((mark) => {
                    const { lead } = mark;
                    const when = `${lead.episode} at ${formatClock(lead.seconds)}`;
                    const more = mark.keys.length - 1;
                    const name = `Jump to ${when}: "${plainLine(lead.text)}"`;
                    const hot = lit !== null && mark.keys.includes(lit);
                    const here = current !== null && mark.keys.includes(current);
                    // Before the lane has been measured the button is a plain box on the mark.
                    const measuredBox = trackPx > 0;
                    const listOpen = more > 0 && listed === lead.key;
                    return (
                      <button
                        key={lead.key}
                        type="button"
                        aria-label={more > 0 ? `${name} and ${more} more nearby` : name}
                        aria-expanded={more > 0 ? listOpen : undefined}
                        aria-controls={more > 0 ? listId : undefined}
                        data-hot={hot ? "" : undefined}
                        data-current={here ? "" : undefined}
                        // A merged mark opens a short list of its lines; a single one goes to its line.
                        onClick={() =>
                          more > 0 ? setListed(listOpen ? null : lead.key) : onPick(lead.key)
                        }
                        className={cn(
                          "group/mark focus-visible:ring-ring absolute top-0 h-full rounded-md outline-none focus-visible:ring-2",
                          !measuredBox && "w-6 -translate-x-1/2",
                        )}
                        style={
                          measuredBox
                            ? { left: mark.from, width: mark.to - mark.from }
                            : { left: percent(lead.seconds) }
                        }
                      >
                        <span
                          aria-hidden
                          className="bg-foreground/60 group-hover/mark:bg-foreground group-focus-visible/mark:bg-foreground group-data-[current]/mark:bg-foreground group-data-[hot]/mark:bg-foreground absolute top-1/2 block h-3.5 -translate-x-1/2 -translate-y-1/2 rounded-[3px] transition-[height,background-color] duration-150 group-hover/mark:h-5 group-focus-visible/mark:h-5 group-data-[current]/mark:h-6 group-data-[current]/mark:shadow-[0_0_0.875rem_0.125rem_rgb(255_255_255/0.45)] group-data-[hot]/mark:h-5 motion-reduce:transition-none"
                          style={{
                            left: measuredBox ? mark.at - mark.from : "50%",
                            width: more > 0 ? "0.5rem" : "0.25rem",
                          }}
                        />
                        <span
                          aria-hidden
                          className="border-border bg-popover pointer-events-none absolute bottom-full z-10 max-w-64 -translate-x-1/2 truncate rounded-md border px-2 py-0.5 text-xs font-semibold opacity-0 shadow-md transition-opacity group-hover/mark:opacity-100 group-focus-visible/mark:opacity-100 motion-reduce:transition-none"
                          style={{ left: measuredBox ? mark.at - mark.from : "50%" }}
                        >
                          {`${lead.episode} · ${formatClock(lead.seconds)}${more > 0 ? ` (+${more})` : ""} · ${plainLine(lead.text)}`}
                        </span>
                      </button>
                    );
                  })}
                </div>
              </div>
            ))}
            {listedMark ? (
              // The lines a merged mark stands for; each goes to its line like a single mark.
              <ul
                id={listId}
                data-tl-mark-list
                aria-label="Lines at this mark"
                className="border-border bg-popover ms-[var(--tl-gutter)] mt-1 max-h-56 divide-y divide-white/10 overflow-y-auto rounded-lg border"
              >
                {listedMark.lines.map((line) => (
                  <li key={line.key}>
                    <button
                      type="button"
                      onClick={() => {
                        setListed(null);
                        onPick(line.key);
                      }}
                      className="focus-visible:ring-ring [@media(hover:hover)]:hover:bg-card flex min-h-11 w-full items-baseline gap-3 px-3 py-2 text-start text-sm outline-none focus-visible:ring-2 focus-visible:ring-inset"
                    >
                      <span className="text-muted-foreground shrink-0 text-xs font-semibold tabular-nums">
                        {line.episode} · {formatClock(line.seconds)}
                      </span>
                      <span className="line-clamp-2 min-w-0">{plainLine(line.text)}</span>
                    </button>
                  </li>
                ))}
              </ul>
            ) : null}
            <div
              className="relative ms-[var(--tl-gutter)] h-6 border-t border-white/10"
              aria-hidden
            >
              {ticks.map((at, index) => (
                <span
                  key={at}
                  className={cn(
                    "text-muted-foreground absolute top-1 text-xs tabular-nums",
                    axisShift(index, ticks.length),
                  )}
                  style={{ left: percent(at) }}
                >
                  {formatClock(at)}
                </span>
              ))}
            </div>
          </div>
          <p className="text-muted-foreground ms-[var(--tl-gutter)] mt-1 text-xs">
            Select a mark to find its line
            {hiddenCount > 0 ? " · Unwatched episodes hidden" : ""}
          </p>
        </div>
      </div>
    </section>
  );
}
