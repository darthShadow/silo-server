/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { Play } from "lucide-react";
import { useContext, useState, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";

import { useIsActingAdmin } from "@/hooks/useIsActingAdmin";
import { cn } from "@/lib/utils";
import { CueList, CueRow } from "@/pages/ItemDetail/components/CueList";
import { labGet, type LabPlayTarget } from "@/pages/ItemDetail/components/labDialogue";
import { createWatchRouteRequest, buildWatchHref } from "@/pages/watchRouteHelpers";
import { WatchPlaybackControllerContext } from "@/playback/watchPlaybackContext";
import "@/styles/player-hud.css";
import { saveLabReturn, type LabReturn } from "../labReturn";
import type { PlayerTimeRange } from "../types";
import { formatTime } from "../utils/formatTime";

// The overlays of the dialogue index proof of concept that sit outside the Story
// sheet: the "Story" chip, which opens the sheet on its first tab, and
// the recap-origin jump. They read the administrator-only lab routes, so any
// other viewer sees nothing.

/** The chip shows while playing in the first 90 s of the episode. */
const START_WINDOW_SECONDS = 90;
/** While paused, the chip waits until this much of the episode has played. */
const PAUSE_MIN_SECONDS = 30;
/** A recap line stays up this long after its last cue ends. */
const RECAP_LINGER_SECONDS = 2;
/** The recap-line card holds one line at least this long. */
const CARD_HOLD = 4;
/** A recap link plays from this many seconds before its cue. */
export const RECAP_LEAD_SECONDS = 2;

export interface LabEpisode {
  file_id: number;
  content_id: string;
  season: number;
  episode: number;
  start_seconds: number;
  text: string;
}

interface LabCue {
  start_seconds: number;
  end_seconds: number;
  text: string;
  origin?: LabEpisode;
}

export interface LabWindow {
  language: string;
  cues: LabCue[];
}

/** A bullet of the recap; a season's synopsis bullet has no file. */
export interface LabBullet {
  text: string;
  season: number;
  episode: number;
  file_id: number;
  content_id?: string;
  start_seconds: number;
  synopsis?: string;
}

export interface LabRecap {
  model: string;
  earlier: { season: number; episode: number; source: string }[];
  bullets: LabBullet[];
  /** Set by the catch-up route: the episode the recap prepares for. */
  current?: { season: number; episode: number; title?: string };
}

export interface LabSoFar {
  events: { start_seconds: number; text: string }[];
}

/** "S9 · E3", the one way the player names an episode. */
export function episodeLabel(season: number, episode: number): string {
  return `S${season} · E${episode}`;
}

/** What the player knows of the moment a replay leaves, for Back to restore it. */
export type LabLeaving = Omit<LabReturn, "href" | "toFileId" | "savedAt">;

/** The recap of the earlier episodes; the server caches it. */
export function useRecap(fileId: number, enabled: boolean) {
  return useQuery({
    queryKey: ["lab-dialogue", "recap", fileId],
    queryFn: ({ signal }) => labGet<LabRecap>(`/api/v2/lab/dialogue/${fileId}/recap`, signal),
    enabled,
    retry: false,
    staleTime: Infinity,
  });
}

/** The summary of this episode up to `upto`, which is a multiple of the route's step. */
export function useSoFar(fileId: number, upto: number, enabled: boolean) {
  return useQuery({
    queryKey: ["lab-dialogue", "so-far", fileId, upto],
    queryFn: ({ signal }) =>
      labGet<LabSoFar>(`/api/v2/lab/dialogue/${fileId}/recap?upto=${upto}`, signal),
    enabled,
    retry: false,
    staleTime: Infinity,
  });
}

/**
 * Plays a line of another file from `lead` seconds before it, and brings the
 * viewer back to this moment. Inside the app it goes through the playback
 * controller, as the title page does; with no controller it navigates.
 */
export function usePlayerLabPlay(returnHref: string, libraryId?: number, leaving?: LabLeaving) {
  const playback = useContext(WatchPlaybackControllerContext);
  const navigate = useNavigate();
  return (target: LabPlayTarget, lineSeconds: number, lead: number) => {
    const startSeconds = Math.max(0, Math.round((lineSeconds - lead) * 1000) / 1000);
    // The other video's player reads this to offer "Back to ...", and this
    // player reads it again on return.
    if (leaving) saveLabReturn({ ...leaving, href: returnHref, toFileId: target.fileId });
    if (playback) {
      playback.startPlayback(
        {
          contentId: target.contentId,
          fileId: target.fileId,
          libraryId,
          versionPicked: true,
          startSeconds,
          lineSeconds,
          returnHref,
        },
        "viewer",
      );
      return;
    }
    void navigate(
      buildWatchHref(
        createWatchRouteRequest({
          contentId: target.contentId,
          fileId: target.fileId,
          startSeconds: Math.floor(startSeconds),
        }),
      ),
    );
  };
}

/**
 * The text of the exit button in a video a replay started: where it goes back
 * to. A narrow player shows it short (see .lab-back-short in player-hud.css).
 */
export function LabBackLabel({ label, shortLabel }: { label: string; shortLabel: string }) {
  return (
    <>
      <span className="lab-back-long">Back to {label}</span>
      <span className="lab-back-short">Back to {shortLabel}</span>
    </>
  );
}

/** The watch URL of this moment, which Back from another video returns to. */
export function useReturnHref(currentTime: number): { returnHref: string; libraryId?: number } {
  const location = useLocation();
  const params = new URLSearchParams(location.search);
  params.set("t", String(Math.floor(currentTime)));
  params.delete("line");
  const library = Number(params.get("libraryId"));
  return {
    returnHref: `${location.pathname}?${params.toString()}`,
    libraryId: Number.isFinite(library) && library > 0 ? library : undefined,
  };
}

function bulletLabel(b: LabBullet): string {
  if (b.file_id === 0) return `Season ${b.season}`;
  return `${episodeLabel(b.season, b.episode)} · ${formatTime(b.start_seconds)}`;
}

/** The when line of a beat above the line, which takes the whole width. */
const BEAT_ROW =
  "grid w-full grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 rounded-lg px-2 py-1.5 text-start";

/**
 * One beat: when it happened, then what happened under it, the full width of the
 * panel. With `onClick` the whole row is the button that plays it, and a Play
 * glyph at its end says so; without, it is plain text.
 */
export function BeatRow({
  when,
  onClick,
  children,
}: {
  when: string;
  onClick?: () => void;
  children: ReactNode;
}) {
  const cells = (
    <>
      <span className="col-start-1 text-xs font-semibold text-white/70 tabular-nums">{when}</span>
      <span dir="auto" className="col-start-1 min-w-0">
        {children}
      </span>
    </>
  );
  if (!onClick) return <div className={BEAT_ROW}>{cells}</div>;
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        BEAT_ROW,
        "group/beat focus-visible:ring-ring outline-none hover:bg-white/10 focus-visible:ring-2",
      )}
    >
      {cells}
      <Play
        aria-hidden
        className="col-start-2 row-span-2 row-start-1 size-3.5 fill-current text-white/45 group-hover/beat:text-white group-focus-visible/beat:text-white"
      />
    </button>
  );
}

/**
 * The bullets of a recap. A bullet that rests on a moment is one button that
 * plays it; a season's synopsis bullet and the synopses are plain text. The
 * bullets rise in one after another when the list first shows, the first at once.
 */
export function RecapBulletList({
  bullets,
  showSynopsis = false,
  restLight = true,
  onPlay,
}: {
  bullets: LabBullet[];
  showSynopsis?: boolean;
  /** The list's light shows before the viewer points at anything; see `CueList`. */
  restLight?: boolean;
  /** Plays a bullet's moment. */
  onPlay: (bullet: LabBullet) => void;
}) {
  // An episode's description shows once, under its first beat.
  const described = new Set<string>();
  const firstOfEpisode = (b: LabBullet) => {
    const key = `${b.season}:${b.episode}`;
    if (described.has(key)) return false;
    described.add(key);
    return true;
  };
  return (
    <CueList glide dim restLight={restLight}>
      {bullets.map((b, index) => (
        <CueRow
          key={`${b.season}:${b.episode}:${b.start_seconds}:${b.text}`}
          className="py-0.5 motion-safe:animate-[lab-rise_420ms_cubic-bezier(0,0,0.2,1)_both]"
          style={{ animationDelay: `${index * 45}ms` }}
        >
          <BeatRow
            when={bulletLabel(b)}
            onClick={b.file_id !== 0 && b.content_id ? () => onPlay(b) : undefined}
          >
            {b.text}
          </BeatRow>
          {showSynopsis && b.synopsis && firstOfEpisode(b) && (
            <div className="ms-2 mb-1 line-clamp-3 border-s-2 border-white/15 ps-2 text-xs opacity-70">
              {b.synopsis}
            </div>
          )}
        </CueRow>
      ))}
    </CueList>
  );
}

interface LabDialogueOverlaysProps {
  fileId: number;
  currentTime: number;
  playing: boolean;
  recap: PlayerTimeRange | null;
  /** Only an episode has a recap; a movie never asks for one. */
  isEpisode: boolean;
  /** The Story sheet is open: the chip hides and the recap-origin jump waits. */
  sheetOpen: boolean;
  /** Opens the Story sheet on a tab. */
  onOpenSheet: (tab: "recap") => void;
  /** This moment, which Back from another video restores. */
  leaving: LabLeaving;
}

export function LabDialogueOverlays({ fileId, ...rest }: LabDialogueOverlaysProps) {
  // Keyed by file, so a new file starts with nothing open.
  return <FileOverlays key={fileId} fileId={fileId} {...rest} />;
}

/**
 * "Story": a chip with no plot text, named for the sheet it opens. It shows at
 * the start of an episode while playing and, from 30 s in, while paused with the
 * sheet closed, and never during the app's own "previously on" segment, which
 * is a recap already. Tapping it opens the Story sheet on Recap and never
 * changes play state.
 */
function FileOverlays({
  fileId,
  currentTime,
  playing,
  recap,
  isEpisode,
  sheetOpen,
  onOpenSheet,
  leaving,
}: LabDialogueOverlaysProps) {
  const admin = useIsActingAdmin();
  const { returnHref, libraryId } = useReturnHref(currentTime);
  const play = usePlayerLabPlay(returnHref, libraryId, leaving);
  const early = isEpisode && playing && currentTime < START_WINDOW_SECONDS;
  const pausedLate = isEpisode && !playing && currentTime >= PAUSE_MIN_SECONDS;
  const inRecapSegment = recap != null && currentTime >= recap.start && currentTime < recap.end;
  const chipPossible = admin && !sheetOpen && !inRecapSegment && (early || pausedLate);
  const recapQuery = useRecap(fileId, chipPossible);
  const showChip = chipPossible && (recapQuery.data?.bullets.length ?? 0) > 0;

  // One column anchored at the top: the chip and the recap-origin card stack
  // instead of laying over each other when both are due.
  return (
    <div className="pointer-events-none absolute inset-x-[max(1rem,env(safe-area-inset-left))] top-[max(5rem,calc(env(safe-area-inset-top)+4.5rem))] z-30 flex flex-col items-start gap-2 sm:inset-x-[max(2rem,env(safe-area-inset-left))]">
      {showChip && (
        <button
          type="button"
          data-own-keys
          onClick={() => onOpenSheet("recap")}
          className="hud-glass-btn hud-glass-btn--text pointer-events-auto min-h-10 px-4 text-sm"
        >
          Story
        </button>
      )}
      <RecapOrigin
        fileId={fileId}
        currentTime={currentTime}
        recap={recap}
        suppressed={sheetOpen}
        onPlayOrigin={(origin) =>
          play(
            { contentId: origin.content_id, fileId: origin.file_id },
            origin.start_seconds,
            RECAP_LEAD_SECONDS,
          )
        }
      />
    </div>
  );
}

/** "Recap-origin jump": the recap line now playing, with where it came from. */
function RecapOrigin({
  fileId,
  currentTime,
  recap,
  suppressed,
  onPlayOrigin,
}: {
  fileId: number;
  currentTime: number;
  recap: PlayerTimeRange | null;
  /** True while the sheet is up, so two recap surfaces never show at once. */
  suppressed: boolean;
  onPlayOrigin: (origin: LabEpisode) => void;
}) {
  const inRecap = recap != null && currentTime >= recap.start && currentTime < recap.end;
  const lines = useQuery({
    queryKey: ["lab-dialogue", "recap-origin", fileId, recap?.start, recap?.end],
    queryFn: ({ signal }) =>
      labGet<LabWindow>(
        `/api/v2/lab/dialogue/${fileId}/window?from=${recap?.start}&to=${recap?.end}&origins=1`,
        signal,
      ),
    enabled: inRecap,
    retry: false,
    staleTime: Infinity,
  });
  const active = !inRecap
    ? undefined
    : lines.data?.cues
        .filter(
          (c) =>
            c.origin != null &&
            c.start_seconds <= currentTime &&
            currentTime < c.end_seconds + RECAP_LINGER_SECONDS,
        )
        .at(-1);
  // A card stays up at least CARD_HOLD_SECONDS of playback, so a quick run of
  // cues does not swap it under the pointer; the next cue replaces it after that.
  const [held, setHeld] = useState<{ cue: LabCue; since: number } | null>(null);
  const holding =
    held !== null && currentTime >= held.since && currentTime - held.since < CARD_HOLD;
  if (!inRecap) {
    if (held !== null) setHeld(null);
  } else if (active && (held === null || (held.cue !== active && !holding))) {
    setHeld({ cue: active, since: currentTime });
  }
  const line = held !== null && (held.cue === active || holding) ? held.cue : null;
  if (suppressed || !inRecap || !line?.origin) return null;
  const origin = line.origin;
  return (
    <div className="hud-card pointer-events-auto w-72 max-w-full self-end rounded-lg p-3 text-sm">
      <div className="mb-1 text-xs font-semibold opacity-70">From an earlier episode</div>
      <div className="mb-1 italic">{line.text}</div>
      <button
        type="button"
        data-own-keys
        onClick={() => onPlayOrigin(origin)}
        className="focus-visible:ring-ring rounded font-semibold underline underline-offset-2 outline-none focus-visible:ring-2"
      >{`Watch ${episodeLabel(origin.season, origin.episode)} at ${formatTime(origin.start_seconds)}`}</button>
    </div>
  );
}
