/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { Loader2 } from "lucide-react";
import { type ReactNode } from "react";
import { cn } from "@/lib/utils";
import { type LabLeaving } from "./LabDialogueOverlays";

// What the Story sheet and its Ask tab share.

export type LabSheetTab = "recap" | "said" | "ask";

/** A playhead step bigger than this between two updates is a seek or a scrub. */
export const SEEK_JUMP_SECONDS = 2.5;

/** A button of the sheet's own: 44 px to hit under a finger, as small as the text otherwise. */
export const COARSE_TARGET = "pointer-coarse:min-h-11";

export interface LabSheetProps {
  fileId: number;
  currentTime: number;
  playing: boolean;
  /** Only an episode has a Recap. */
  isEpisode: boolean;
  /** The episode's season and number; null for a movie. */
  current: { season: number; episode: number } | null;
  tab: LabSheetTab;
  onTab: (tab: LabSheetTab) => void;
  onClose: () => void;
  /** Seeks the player as a viewer's own seek does; resolves once it has. */
  onSeek: (seconds: number) => unknown;
  onPlay: () => void;
  /** How far the dock's top sits above the player's bottom edge, in pixels. */
  dockClearance: number;
  /** This moment, which Back from another video restores. */
  leaving: LabLeaving;
}

export function Status({ children, busy = false }: { children: ReactNode; busy?: boolean }) {
  return (
    <p role="status" className="flex items-center gap-2 py-1 text-white/70">
      {busy && <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />}
      {children}
    </p>
  );
}

export function RetryButton({ onClick }: { onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        "rounded-full border border-white/20 px-2.5 py-0.5 text-xs text-white",
        COARSE_TARGET,
      )}
    >
      Try again
    </button>
  );
}
