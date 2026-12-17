import { METADATA_TEXT } from "@/lib/design-system";

// The type of the Understory lab: one class string per role, each a step on the
// app's type scale (pattern: SECTION_HEADER and METADATA_TEXT in
// lib/design-system.ts). Every size is a Tailwind step, so the Text size setting
// scales the whole feature and no feature file picks a size of its own.
// Colors that depend on the surface (the player's panel is always dark) stay
// with the caller.

/** The word or phrase a Find a line search found: full contrast and underlined. */
export const LAB_FOUND_WORD =
  "text-foreground underline decoration-1 decoration-foreground underline-offset-4";

/** A matched line: one step down on a phone. */
export const LAB_FOUND_LINE =
  "text-lg leading-snug font-semibold tracking-tight text-foreground/80 sm:text-xl";

/** The speaker of a matched line, small above it. */
export const LAB_SPEAKER =
  "block text-xs font-semibold tracking-wide text-muted-foreground uppercase";

/** The lines around a match. */
export const LAB_CONTEXT = "text-sm text-muted-foreground";

/** A Describe excerpt, the first lines of a scene. */
export const LAB_EXCERPT = "line-clamp-3 text-base leading-relaxed font-medium text-foreground/85";

/** A Similar scenes excerpt: smaller and quieter than a result's, two lines at most. */
export const LAB_SIMILAR_EXCERPT = "line-clamp-2 text-sm leading-relaxed text-foreground/75";

/** Where a result sits: episode and title above its line. */
export const LAB_META = METADATA_TEXT;

/** The episode code inside the meta line. */
export const LAB_META_STRONG = "font-semibold text-foreground tabular-nums";

/** A note under a result list or a section: counts, coverage, a hint. */
export const LAB_NOTE = "text-sm text-muted-foreground";

/** A timecode in a column of timecodes. */
export const LAB_TIMECODE = "text-xs tabular-nums";

/**
 * Sets the width of a timecode column on the container, in `ch` so it follows the
 * text, wide enough for 1:23:45. A timecode takes `LAB_TIME_COL`; whatever lines up
 * under the text beside it indents by `LAB_TIME_INDENT`, which is derived from it.
 */
export const LAB_TIME_COL_VAR = "[--lab-time-col:7ch]";
export const LAB_TIME_COL = "w-[var(--lab-time-col)] shrink-0";
export const LAB_TIME_INDENT = "ms-[calc(var(--lab-time-col)+0.75rem)]";

/** A numbered pin on the player's dark panel: a cite in an answer, a source's number. */
export const LAB_BADGE =
  "inline-grid min-h-5 min-w-5 place-items-center rounded-full bg-white/20 px-1 text-xs font-bold tabular-nums";

/** A result's secondary button: Show lines, Similar scenes. 44 px under a finger. */
export const LAB_ACTION =
  "-ms-2.5 inline-flex min-h-8 items-center gap-1.5 rounded-lg px-2.5 text-sm font-semibold text-muted-foreground outline-none hover:bg-card hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring aria-expanded:bg-card aria-expanded:text-foreground pointer-coarse:min-h-11";

/** A small button of the lab's own (Clear, a mode, a link): 44 px under a finger. */
export const LAB_TOUCH = "pointer-coarse:min-h-11 pointer-coarse:min-w-11";

/**
 * For the title page's Understory section, which sits directly in
 * `.detail-supporting-content`: that rule gives each section `content-visibility:
 * auto`, which clips painting to the section's box, and the picked row's light
 * glows past the list's left edge. The section's box reaches this far (the width
 * of the glow) beyond its content on each side, taken back by an equal margin, so
 * nothing moves and the glow is not cut off.
 */
export const LAB_GLOW_BLEED = "-mx-4 px-4 sm:-mx-8 sm:px-8";

/** The page's heading and the line under it. */
export const LAB_PAGE_TITLE = "text-3xl font-bold tracking-tight sm:text-4xl";
export const LAB_PAGE_INTRO = "text-base text-muted-foreground";

/** A title's name beside its results. */
export const LAB_CARD_TITLE = "bidi-text text-xl font-bold tracking-tight sm:text-2xl";
