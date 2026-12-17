import { useState, type ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { useEpisodeSpoilerPrefs } from "@/hooks/useEpisodeSpoilerPrefs";
import { useT } from "@/i18n";
import { isEpisodeUnwatched } from "@/lib/episodeSpoilers";

import type { LabUserData } from "./labDialogue";

// The spoiler rule of the Find a line search, for the lab's results: a line of an
// episode the profile has not started hides behind "Show line" while the
// profile hides episode overviews.

/** Whether the profile hides this result: an unwatched episode, overviews hidden. */
export function useHideUnwatched(isEpisode: boolean, userData?: LabUserData): boolean {
  const { hideOverviews } = useEpisodeSpoilerPrefs();
  return hideOverviews && isEpisode && isEpisodeUnwatched(userData);
}

/**
 * A result's spoiler state: `hidden` while the profile hides it and the viewer has
 * not revealed it. A result's still, Show lines and Similar scenes wait for
 * `hidden` to end, so none of them shows what the hidden line hides.
 */
export function useSpoilerGate(
  isEpisode: boolean,
  userData?: LabUserData,
): { hidden: boolean; reveal: () => void } {
  const rule = useHideUnwatched(isEpisode, userData);
  const [revealed, setRevealed] = useState(false);
  return { hidden: rule && !revealed, reveal: () => setRevealed(true) };
}

/**
 * The same rule for a list: whether a hit is hidden. Hits of one episode share
 * one answer, so the seek-bar ticks of a played file are all shown or none.
 */
export function useIsHidden(): (hit: {
  episode_number?: number;
  user_data?: LabUserData;
}) => boolean {
  const { hideOverviews } = useEpisodeSpoilerPrefs();
  return (hit) =>
    hideOverviews && hit.episode_number !== undefined && isEpisodeUnwatched(hit.user_data);
}

/** A hidden line, with its own reveal. `children` shows once revealed. */
export function HideableLine({
  hidden,
  onReveal,
  className,
  children,
}: {
  hidden: boolean;
  /** Called when the viewer reveals the line, for a row that waits on it. */
  onReveal?: () => void;
  className?: string;
  children: ReactNode;
}) {
  const t = useT();
  const [revealed, setRevealed] = useState(false);
  if (!hidden || revealed) return <>{children}</>;
  return (
    <p
      className={`text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-sm italic ${className ?? ""}`}
    >
      {t("web.detail.dialogueSearch.hiddenLine")}
      <Button
        variant="outline"
        size="xs"
        onClick={() => {
          setRevealed(true);
          onReveal?.();
        }}
      >
        {t("web.detail.dialogueSearch.revealLine")}
      </Button>
    </p>
  );
}
