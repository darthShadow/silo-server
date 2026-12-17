import type { LineMarks } from "./types";

// Lab branch only. A replay from the Story sheet or the recap card can play a
// line of another episode. The viewer must be able to go back to the moment they
// left, as it was: paused or playing, with the sheet open on the same tab and
// the search's marks on the seek bar. The origin writes this record just before
// it starts the other file; the other file's player shows "Back to ..." from it,
// and the origin's player restores from it once it is playing again.

const KEY = "silo-lab-return";
/** A record older than this belongs to a viewing that is over. */
const MAX_AGE_MS = 3 * 60 * 60 * 1000;

export interface LabReturn {
  /** The file the viewer left. */
  fileId: number;
  /** The file the replay started; only its player offers Back. */
  toFileId: number;
  /** The watch address Back returns to, as the player's exit navigates to it. */
  href: string;
  /** "S9 · E3 · 33:00" for the button; "S9 · E3" where it is short of room. */
  label: string;
  shortLabel: string;
  /** The viewer had paused. */
  paused: boolean;
  /** The tab the Story sheet was open on, or null when it was closed. */
  tab: "recap" | "said" | "ask" | null;
  /** The search's marks, when the file was started by one. */
  marks: LineMarks | null;
  /** When it was written, in milliseconds since the epoch. */
  savedAt: number;
}

export function saveLabReturn(record: Omit<LabReturn, "savedAt">): void {
  try {
    sessionStorage.setItem(KEY, JSON.stringify({ ...record, savedAt: Date.now() }));
  } catch {
    // A full or blocked store only costs the restore; Back still returns.
  }
}

export function readLabReturn(): LabReturn | null {
  try {
    const raw = sessionStorage.getItem(KEY);
    const record = raw ? (JSON.parse(raw) as LabReturn) : null;
    return record && Date.now() - record.savedAt < MAX_AGE_MS ? record : null;
  } catch {
    return null;
  }
}

export function clearLabReturn(): void {
  try {
    sessionStorage.removeItem(KEY);
  } catch {
    // Nothing to clear.
  }
}
