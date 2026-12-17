import { useEffect } from "react";

// Lab branch only. Play opens the player over another page; Back returns to the
// page the viewer left, which starts again at the top. This keeps the viewer's
// place across that trip, in the tab's session storage: how far the page was
// scrolled, the row whose Play started it, and the title page's query. The
// restore waits for the results to lay out, then scrolls once; the viewer's own
// scroll, wheel, touch or key cancels it.

const KEY = "silo-lab-place";
/** A place older than this belongs to a visit that is over. */
const MAX_AGE_MS = 60 * 60 * 1000;
/** The restore gives up when the page has not grown tall enough by then. */
const GIVE_UP_MS = 5000;

export interface LabPlace {
  /** The page address the viewer left, which Back returns to. */
  href: string;
  /** How far the page was scrolled, in pixels. */
  y: number;
  /** The row whose Play started the video: its `data-play-key`. */
  key?: string;
  /** The title page's query, which its field starts with again. */
  query?: string;
  savedAt: number;
}

/** The key of a row whose Play starts `fileId` at `seconds`. */
export function playKey(fileId: number | string, seconds: number): string {
  return `${fileId}:${seconds}`;
}

export function saveLabPlace(place: Omit<LabPlace, "savedAt">): void {
  try {
    sessionStorage.setItem(KEY, JSON.stringify({ ...place, savedAt: Date.now() }));
  } catch {
    // A full or blocked store only costs the restore.
  }
}

/** The saved place for this page address, or null when it is for another or old. */
export function readLabPlace(href: string): LabPlace | null {
  try {
    const raw = sessionStorage.getItem(KEY);
    const place = raw ? (JSON.parse(raw) as LabPlace) : null;
    return place && place.href === href && Date.now() - place.savedAt < MAX_AGE_MS ? place : null;
  } catch {
    return null;
  }
}

export function clearLabPlace(): void {
  try {
    sessionStorage.removeItem(KEY);
  } catch {
    // Nothing to clear.
  }
}

/**
 * Scrolls back to a saved place once the page is tall enough to hold it, then
 * puts focus on the row that was played. Does nothing without a place.
 */
export function useRestoreLabPlace(place: LabPlace | null): void {
  useEffect(() => {
    if (!place) return;
    let done = false;
    const stop = () => {
      watch?.disconnect();
      window.clearTimeout(giveUp);
      for (const type of ["wheel", "touchstart", "keydown"]) {
        window.removeEventListener(type, finish);
      }
    };
    // The place is used up once it is restored, given up on or overridden by the
    // viewer. Leaving the page clears nothing: a Play there saves a newer place.
    const finish = () => {
      if (done) return;
      done = true;
      stop();
      clearLabPlace();
    };
    const restore = () => {
      if (done) return;
      const row = place.key
        ? document.querySelector<HTMLElement>(`[data-play-key="${CSS.escape(place.key)}"]`)
        : null;
      const tallEnough = document.documentElement.scrollHeight >= place.y + window.innerHeight;
      if (!row && !tallEnough) return;
      window.scrollTo({ top: place.y, behavior: "instant" });
      row?.querySelector<HTMLElement>("button")?.focus({ preventScroll: true });
      finish();
    };
    const watch = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(restore);
    watch?.observe(document.body);
    const giveUp = window.setTimeout(finish, GIVE_UP_MS);
    for (const type of ["wheel", "touchstart", "keydown"]) {
      window.addEventListener(type, finish, { passive: true });
    }
    restore();
    return () => {
      done = true;
      stop();
    };
  }, [place]);
}
