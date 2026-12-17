/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { formatEpisodeCode } from "@/lib/episodeCardLabels";
import {
  RECAP_LEAD_SECONDS,
  RecapBulletList,
  type LabRecap,
} from "@/player/components/LabDialogueOverlays";

import { labGet, labStatus, useLabPlay } from "./labDialogue";

// Catch Me Up: the "Previously on" recap of the episode a viewer plays next,
// shown on the title page without starting playback. The lab-only partner of
// the player's Story sheet; it reads the same recap from the administrator-only
// episode route. Its title names the episode it prepares for, and its button
// plays that episode.

export function LabCatchUp({
  episodeContentId,
  open,
  onOpenChange,
  playHref,
  resuming,
}: {
  /** The content ID of the episode the play button starts. */
  episodeContentId: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Where the hero's play button goes. */
  playHref?: string;
  /** The hero resumes an episode in progress rather than starting the next one. */
  resuming: boolean;
}) {
  const play = useLabPlay();
  const recap = useQuery({
    queryKey: ["lab-dialogue", "catch-up", episodeContentId],
    queryFn: ({ signal }) =>
      labGet<LabRecap>(
        `/api/v2/lab/dialogue/episodes/${encodeURIComponent(episodeContentId)}/recap`,
        signal,
      ),
    enabled: open,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  const data = recap.data;
  const current = data?.current;
  const code = current ? formatEpisodeCode(current.season, current.episode) : "";
  const title = current
    ? [`Before ${code}`, current.title].filter(Boolean).join(" · ")
    : "Catch Me Up";

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {/* The dialog stops at the screen's height and its recap scrolls inside it; the
          title leaves room for the Close button at its corner. */}
      <DialogContent className="max-h-[85dvh] grid-rows-[auto_minmax(0,1fr)_auto]">
        <DialogHeader>
          <DialogTitle className="pe-8">{title}</DialogTitle>
          <DialogDescription>
            AI summary from earlier subtitles and episode descriptions.
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 space-y-2 overflow-y-auto text-sm">
          {recap.isError ? (
            <p role="status" className="flex items-center gap-2">
              {labStatus(recap.error) === 403
                ? "Catch me up needs an administrator."
                : "Couldn't load the recap."}
              {labStatus(recap.error) !== 403 && (
                <Button size="sm" variant="outline" onClick={() => void recap.refetch()}>
                  Try again
                </Button>
              )}
            </p>
          ) : !data ? (
            <p role="status" className="text-muted-foreground">
              Writing recap…
            </p>
          ) : data.bullets.length === 0 ? (
            <p className="text-muted-foreground">Nothing earlier to recap.</p>
          ) : (
            <RecapBulletList
              bullets={data.bullets}
              onPlay={(bullet) =>
                bullet.content_id &&
                play(
                  { contentId: bullet.content_id, fileId: bullet.file_id },
                  bullet.start_seconds,
                  RECAP_LEAD_SECONDS,
                )
              }
            />
          )}
        </div>
        {playHref && code && (
          <DialogFooter>
            <Button asChild>
              <Link to={playHref}>
                {resuming ? "Resume" : "Play"} {code}
              </Link>
            </Button>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  );
}
