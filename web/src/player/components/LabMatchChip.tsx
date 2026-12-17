/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { ChevronLeft, ChevronRight, X } from "lucide-react";
import type { CSSProperties } from "react";

import "@/pages/labMotion.css";
import type { LineMarks } from "../types";

// The chip above the seek bar after Play from a Find a line result: what was
// searched, where the playhead is among the matches of that search in this
// video, and previous, next and clear. The matches are the video's own, read by
// the player (see useEpisodeMatches); the chip fetches nothing. The ticks
// themselves are drawn by the seek bar.

/** A jump starts this many seconds before its line, as Play does. */
const JUMP_LEAD_SECONDS = 2;
/** The playhead counts as at a line until this long after it. */
const AT_AFTER_SECONDS = 8;
/** Lines this close to the playhead's read position are the line it is at. */
const SAME_LINE_SECONDS = 0.25;

export interface ChipPosition {
  /** The line the playhead is at, or -1 between lines. */
  at: number;
  /** The line Previous goes to, or -1 when there is none. */
  prev: number;
  /** The line Next goes to, or -1 when there is none. */
  next: number;
}

/**
 * Where the playhead is among the lines, by index. A jump lands a lead before
 * its line, so the playhead is read a lead ahead: the line a jump landed on is
 * the line the playhead is at, and Previous and Next step to its neighbours.
 * Between lines (before the first, or long after one) Previous goes to the last
 * line passed and Next to the first one ahead.
 */
export function chipPosition(times: readonly number[], currentTime: number): ChipPosition {
  const ahead = currentTime + JUMP_LEAD_SECONDS;
  let last = -1;
  for (let i = 0; i < times.length; i += 1) {
    if ((times[i] ?? 0) <= ahead + SAME_LINE_SECONDS) last = i;
  }
  const onLine = last >= 0 && ahead - (times[last] ?? 0) <= AT_AFTER_SECONDS;
  const prev = onLine ? last - 1 : last;
  const next = last + 1 < times.length ? last + 1 : -1;
  return { at: onLine ? last : -1, prev, next };
}

export function LabMatchChip({
  marks,
  currentTime,
  dockClearance,
  where,
  onSeek,
  onClear,
}: {
  /** The matches in this video; the query is shown as typed. */
  marks: LineMarks;
  currentTime: number;
  dockClearance: number;
  /** What the video is, for the count's wording. */
  where: "episode" | "movie";
  onSeek: (seconds: number) => void;
  onClear: () => void;
}) {
  const { times } = marks;
  const { at, prev, next } = chipPosition(times, currentTime);
  const jump = (index: number) => {
    const time = times[index];
    if (time !== undefined) onSeek(Math.max(0, time - JUMP_LEAD_SECONDS));
  };
  const place = <span className="lab-chip-place"> in this {where}</span>;
  return (
    <div
      role="group"
      aria-label="Lines your search found in this video"
      className="lab-match-chip hud-card absolute z-30 flex max-w-[calc(100%-2rem)] items-center gap-0.5 rounded-full py-1 ps-4 pe-1 text-sm motion-safe:animate-[lab-rise_200ms_cubic-bezier(0,0,0.2,1)_both]"
      style={
        {
          "--lab-dock": `${dockClearance}px`,
          insetInlineStart: "max(1rem, env(safe-area-inset-left))",
        } as CSSProperties
      }
      onClick={(event) => event.stopPropagation()}
      // The chip is not a menu, so the player still hides its controls while it
      // shows. Its keys stay its own: a key pressed on its buttons does not reach
      // the player's shortcuts. Escape goes on to whatever menu is open.
      onKeyDown={(event) => {
        if (event.key !== "Escape") event.stopPropagation();
      }}
    >
      <span dir="auto" className="min-w-0 truncate font-semibold">
        &ldquo;{marks.query}&rdquo;
      </span>
      {/* Both wordings sit in one grid cell, the other one unseen, so the text is
          as wide as the wider of the two and Previous, Next and Clear stay under
          the pointer. The slack falls after the sentence, not inside it. A narrow
          player hides the place (see .lab-chip-place in player-hud.css). */}
      <span
        className="ms-1.5 grid shrink-0 text-[var(--hud-ash)] tabular-nums *:col-start-1 *:row-start-1"
        aria-live="polite"
      >
        <span>
          {at >= 0 ? `· ${at + 1} of ${times.length}` : `· ${times.length} matches`}
          {place}
        </span>
        <span aria-hidden className="invisible">
          · {times.length} of {times.length}
          {place}
        </span>
        <span aria-hidden className="invisible">
          · {times.length} matches
          {place}
        </span>
      </span>
      <button
        type="button"
        className="hud-icon-btn ms-1 disabled:opacity-40"
        aria-label="Previous line"
        disabled={prev < 0}
        onClick={() => jump(prev)}
      >
        <ChevronLeft aria-hidden className="size-4" />
      </button>
      <button
        type="button"
        className="hud-icon-btn disabled:opacity-40"
        aria-label="Next line"
        disabled={next < 0}
        onClick={() => jump(next)}
      >
        <ChevronRight aria-hidden className="size-4" />
      </button>
      <button type="button" className="hud-icon-btn" aria-label="Clear marks" onClick={onClear}>
        <X aria-hidden className="size-4" />
      </button>
    </div>
  );
}
