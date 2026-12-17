/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { MessageSquareQuote, RotateCcw, X } from "lucide-react";
import { useEffect, useId, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { useIsActingAdmin } from "@/hooks/useIsActingAdmin";
import { useAppLanguage } from "@/i18n";
import { getLanguageName } from "@/lib/languageNames";
import { cn } from "@/lib/utils";
import { CueLightGroup, CueList, CueRow } from "@/pages/ItemDetail/components/CueList";
import { labGet, labStatus } from "@/pages/ItemDetail/components/labDialogue";
import { plainLine } from "@/pages/ItemDetail/components/labMarks";
import { LAB_TIME_COL, LAB_TIME_COL_VAR } from "@/pages/ItemDetail/components/labType";
import { useCoarsePointer } from "../hooks/useCoarsePointer";
import { formatTime } from "../utils/formatTime";
import {
  BeatRow,
  RECAP_LEAD_SECONDS,
  RecapBulletList,
  useRecap,
  useReturnHref,
  useSoFar,
  usePlayerLabPlay,
  type LabWindow,
} from "./LabDialogueOverlays";
import { PlayerMenuSurface } from "./PlayerMenuSurface";
import {
  COARSE_TARGET,
  RetryButton,
  SEEK_JUMP_SECONDS,
  Status,
  type LabSheetProps,
  type LabSheetTab,
} from "./LabSheetShared";
import { AskTab, useAsk } from "./LabSheetAsk";
import "@/pages/labMotion.css";

export type { LabSheetProps, LabSheetTab } from "./LabSheetShared";

// The Story sheet of the dialogue index proof of concept: one sheet with three
// tabs, Recap, Just said and Ask. Opening, closing or switching it never pauses
// or plays, a seek never closes it, and nothing closes it on a timer. Pointer
// devices get a non-modal panel that stays open while the viewer clicks the
// video; touch gets the player's own menu sheet.

/** The So far summary rounds the pause down to this, as the route does. */
const SO_FAR_STEP_SECONDS = 300;
/** Recap shows this episode's own summary once the playhead is past this. */
const SO_FAR_MIN_SECONDS = 300;
/** Just said reads this far back and lists this many lines. */
const SAID_LOOKBACK_SECONDS = 30;
const SAID_LINES = 3;
/** Tapping a line seeks to this many seconds before it. */
const SAID_LEAD_SECONDS = 1;
/** A pane that arrives after the first tab switch: it fades in and settles up. */
const PANE_IN = "motion-safe:animate-[lab-pane-in_380ms_cubic-bezier(0.22,1,0.36,1)_both]";
/** The sheet opens at once: a 200 ms slide on a pointer device, a rise on touch. */
const SHEET_IN = "motion-safe:animate-[lab-sheet-in_200ms_cubic-bezier(0.22,1,0.36,1)_both]";
const SHEET_UP = "motion-safe:animate-[lab-sheet-up_200ms_cubic-bezier(0.22,1,0.36,1)_both]";
/** The dock button that opens the sheet. */
export function LabSheetButton({ open, onClick }: { open: boolean; onClick: () => void }) {
  const admin = useIsActingAdmin();
  if (!admin) return null;
  return (
    <button
      type="button"
      data-own-keys
      data-lab-sheet-button
      className="hud-icon-btn hud-rail-btn"
      aria-label="Story"
      title="Story"
      aria-expanded={open}
      aria-haspopup="dialog"
      onClick={onClick}
    >
      <MessageSquareQuote />
      <span className="hud-rail-label">Story</span>
    </button>
  );
}

export function LabSheet(props: LabSheetProps) {
  const admin = useIsActingAdmin();
  const coarse = useCoarsePointer();
  const titleId = useId();
  const section = useRef<HTMLElement>(null);
  // The sheet takes focus as it opens, so Escape closes it from the first key.
  useEffect(() => {
    if (!coarse) section.current?.focus({ preventScroll: true });
  }, [coarse]);
  if (!admin) return null;
  // Closing hands focus back to the Story button that opened the sheet.
  const close = () => {
    props.onClose();
    document.querySelector<HTMLElement>("[data-lab-sheet-button]")?.focus();
  };
  const body = <SheetBody {...props} onClose={close} showHeader={!coarse} titleId={titleId} />;
  if (coarse) {
    return (
      <PlayerMenuSurface title="Story" role="dialog" onClose={close} contained>
        {body}
      </PlayerMenuSurface>
    );
  }
  return (
    <section
      ref={section}
      tabIndex={-1}
      data-player-menu
      role="dialog"
      aria-labelledby={titleId}
      className={cn(
        "lab-sheet hud-card pointer-events-auto rounded-[1.375rem] text-sm outline-none",
        SHEET_IN,
      )}
      style={{ "--lab-dock": `${props.dockClearance}px` } as CSSProperties}
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => {
        if (event.key !== "Escape") return;
        event.stopPropagation();
        close();
      }}
    >
      {body}
    </section>
  );
}

function SheetBody({
  showHeader,
  titleId,
  ...props
}: LabSheetProps & {
  /** The touch sheet has its own header. */
  showHeader: boolean;
  /** The id of the visible "Story" heading the dialog is named by. */
  titleId: string;
}) {
  const { tab, onTab, isEpisode, onSeek, onPlay, onClose } = props;
  // A movie has no Recap: its sheet opens on Just said.
  const shown = !isEpisode && tab === "recap" ? "said" : tab;
  // Pointer devices get the tabs in a band at the foot, under the panel, which
  // keeps the sheet's bottom edge where it was, and Close in the header beside
  // the title. The tabs come first in the document, so they come first in the
  // tab order. Touch keeps its tabs on top, under the surface's own header.
  const foot = showHeader;
  const coarse = !showHeader;
  // The first pane fills in with the sheet; a later switch fades its new pane in.
  const [switched, setSwitched] = useState(false);
  // Recap's descriptions switch lives with its footer, outside the scrolling panel.
  const [compare, setCompare] = useState(false);
  // A tab picked with a pointer sends focus into Ask's field; a key keeps it on the tab.
  const [byPointer, setByPointer] = useState(false);
  // Ask lives above its tab, so a question, its answer and its sources survive a
  // switch to another tab.
  const ask = useAsk(props.fileId, props.currentTime);
  // A replay seeks, then plays; on touch it closes the sheet, which would
  // otherwise cover the video it plays. Ask and Recap survive the close.
  const replay = async (seconds: number) => {
    await onSeek(seconds);
    onPlay();
    if (coarse) onClose();
  };
  const order: LabSheetTab[] = isEpisode ? ["recap", "said", "ask"] : ["said", "ask"];
  const paneIn = switched ? PANE_IN : undefined;
  return (
    <div className={cn("flex min-h-0 flex-1 flex-col", !foot && SHEET_UP)}>
      {foot && (
        <div className="flex items-center justify-between gap-2 ps-4 pe-2 pt-2">
          <h2 id={titleId} className="text-base font-semibold">
            Story
          </h2>
          <button type="button" aria-label="Close" onClick={onClose} className="hud-icon-btn">
            <X />
          </button>
        </div>
      )}
      <Tabs
        value={shown}
        onValueChange={(value) => {
          setSwitched(true);
          onTab(value as LabSheetTab);
        }}
        className="min-h-0 flex-1 gap-0"
      >
        <div
          className={cn(
            "flex items-center gap-2",
            foot ? "order-2 border-t border-white/10 px-3 py-2.5" : "mx-4 mt-3 mb-3",
          )}
        >
          <TabsList
            onPointerDown={() => setByPointer(true)}
            onKeyDown={() => setByPointer(false)}
            className="relative grid min-h-9 min-w-0 flex-1 auto-cols-fr grid-flow-col rounded-full bg-white/10 p-[var(--seg-inset)] [--seg-inset:0.1875rem] pointer-coarse:min-h-11"
          >
            <span
              aria-hidden
              className="absolute inset-y-[var(--seg-inset)] rounded-full bg-white transition-[inset-inline-start] duration-[250ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-reduce:transition-none"
              style={{
                width: `calc((100% - 2 * var(--seg-inset)) / ${order.length})`,
                insetInlineStart: `calc(var(--seg-inset) + ${Math.max(0, order.indexOf(shown))} * (100% - 2 * var(--seg-inset)) / ${order.length})`,
              }}
            />
            {isEpisode && <SheetTab value="recap">Recap</SheetTab>}
            <SheetTab value="said">Just said</SheetTab>
            <SheetTab value="ask">Ask</SheetTab>
          </TabsList>
        </div>
        <GlidingPanel
          // Ask grows above its field, which sits at the foot: its height follows
          // the answer at once, so the field never moves.
          glide={shown !== "ask"}
          // Each tab starts at its top, whatever the last one was scrolled to.
          resetKey={shown}
          // On touch the sheet has a set height: the list takes what the tabs and footer leave.
          className={foot ? "order-1" : "grow"}
          innerClassName={foot ? "px-4 pt-2 pb-3" : "px-4 pb-4"}
        >
          {isEpisode && (
            <TabsContent value="recap">
              <div className={paneIn}>
                <RecapTab {...props} compare={compare} onReplay={replay} />
              </div>
            </TabsContent>
          )}
          <TabsContent value="said">
            <div className={paneIn}>
              <SaidTab {...props} onReplay={replay} />
            </div>
          </TabsContent>
          <TabsContent value="ask">
            <div className={paneIn}>
              <AskTab {...props} ask={ask} focusField={switched && byPointer} onReplay={replay} />
            </div>
          </TabsContent>
        </GlidingPanel>
        {isEpisode && shown === "recap" && (
          <RecapFooter
            fileId={props.fileId}
            compare={compare}
            onToggle={() => setCompare((value) => !value)}
            className={foot ? "order-1" : undefined}
          />
        )}
      </Tabs>
    </div>
  );
}

/**
 * The sheet's scrolling panel. Its height follows its content: a tab with less
 * to show lets the sheet glide shorter, one with more lets it glide taller.
 */
function GlidingPanel({
  children,
  className,
  innerClassName,
  glide,
  resetKey,
}: {
  children: ReactNode;
  className?: string;
  innerClassName?: string;
  /** False follows the content at once, with no glide. */
  glide: boolean;
  /** A new key scrolls the panel back to its top. */
  resetKey: string;
}) {
  const scroller = useRef<HTMLDivElement>(null);
  const inner = useRef<HTMLDivElement>(null);
  const [height, setHeight] = useState<number | null>(null);
  useEffect(() => {
    const content = inner.current;
    if (!content || typeof ResizeObserver === "undefined") return;
    const watch = new ResizeObserver(() => setHeight(content.getBoundingClientRect().height));
    watch.observe(content);
    return () => watch.disconnect();
  }, []);
  useEffect(() => {
    if (scroller.current) scroller.current.scrollTop = 0;
  }, [resetKey]);
  return (
    <div
      ref={scroller}
      className={cn(
        "hud-panel-scroll min-h-0 shrink grow-0 basis-auto",
        glide &&
          "transition-[height] duration-[250ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-reduce:transition-none",
        className,
      )}
      // A panel that does not glide takes its height from its content, so a late
      // measure can never hold it short of an answer that has arrived.
      style={height === null || !glide ? undefined : { height }}
    >
      <div ref={inner} className={innerClassName}>
        {children}
      </div>
    </div>
  );
}

function SheetTab({ value, children }: { value: LabSheetTab; children: string }) {
  return (
    <TabsTrigger
      value={value}
      className="relative z-10 h-full rounded-full px-3 text-xs font-semibold text-white/70 hover:text-white data-[state=active]:border-transparent data-[state=active]:bg-transparent data-[state=active]:text-[var(--hud-ink)] group-data-[variant=default]/tabs-list:data-[state=active]:shadow-none"
    >
      {children}
    </TabsTrigger>
  );
}

/** A small heading over a group of a pane's rows. */
function GroupHeading({ children }: { children: ReactNode }) {
  return <h3 className="mb-1 px-2 text-xs font-semibold text-white/70">{children}</h3>;
}

/**
 * Recap: past 5:00, this episode so far comes first, then the earlier episodes.
 * Before that it is the earlier episodes alone.
 */
function RecapTab({
  fileId,
  currentTime,
  compare,
  leaving,
  onReplay,
}: LabSheetProps & {
  /** Show each earlier episode's description under its first beat. */
  compare: boolean;
  /** Seeks this video and plays it. */
  onReplay: (seconds: number) => Promise<void>;
}) {
  const { returnHref, libraryId } = useReturnHref(currentTime);
  const play = usePlayerLabPlay(returnHref, libraryId, leaving);
  const upto = Math.floor(currentTime / SO_FAR_STEP_SECONDS) * SO_FAR_STEP_SECONDS;
  const showSoFar = upto >= SO_FAR_MIN_SECONDS;
  const recap = useRecap(fileId, true);
  const soFar = useSoFar(fileId, upto, showSoFar);
  const bullets = recap.data?.bullets ?? [];
  // A first episode has nothing earlier: the route answers 404.
  const nothingEarlier = labStatus(recap.error) === 404 || (recap.data && bullets.length === 0);
  const soFarShown = showSoFar && labStatus(soFar.error) !== 404;

  const thisEpisode = soFarShown && (
    // Held at a height while it loads, so the earlier episodes under it do not
    // jump down when it arrives.
    <section className={soFar.data ? undefined : "min-h-28"}>
      <GroupHeading>This episode · through {formatTime(upto)}</GroupHeading>
      {soFar.isError ? (
        <Status>
          Couldn&apos;t load the summary. <RetryButton onClick={() => void soFar.refetch()} />
        </Status>
      ) : !soFar.data ? (
        <Status busy>Summarizing…</Status>
      ) : soFar.data.events.length === 0 ? (
        <Status>Nothing to summarize yet.</Status>
      ) : (
        <CueList glide dim restLight>
          {soFar.data.events.map((event) => (
            <CueRow key={`${event.start_seconds}:${event.text}`} className="py-0.5">
              <BeatRow
                when={formatTime(event.start_seconds)}
                onClick={() => void onReplay(Math.max(0, event.start_seconds - RECAP_LEAD_SECONDS))}
              >
                {event.text}
              </BeatRow>
            </CueRow>
          ))}
        </CueList>
      )}
    </section>
  );

  const earlier =
    recap.isError && !nothingEarlier ? (
      <Status>
        Couldn&apos;t load the recap. <RetryButton onClick={() => void recap.refetch()} />
      </Status>
    ) : nothingEarlier ? (
      soFarShown ? null : (
        <Status>Nothing earlier to recap.</Status>
      )
    ) : !recap.data ? (
      <Status busy>Writing recap…</Status>
    ) : (
      <section>
        {soFarShown && <GroupHeading>Earlier episodes</GroupHeading>}
        <RecapBulletList
          bullets={bullets}
          showSynopsis={compare}
          // The light rests on the first list only: this episode's, when it shows.
          restLight={!soFarShown}
          onPlay={(bullet) =>
            bullet.content_id &&
            play(
              { contentId: bullet.content_id, fileId: bullet.file_id },
              bullet.start_seconds,
              RECAP_LEAD_SECONDS,
            )
          }
        />
      </section>
    );

  return (
    <CueLightGroup>
      <div className="space-y-3">
        {thisEpisode}
        {earlier}
      </div>
    </CueLightGroup>
  );
}

/**
 * What Recap's summary is made of, with the switch that shows the episodes'
 * descriptions. It sits under the scrolling panel, not inside it, so no scrolled
 * beat can show through it or below it.
 */
function RecapFooter({
  fileId,
  compare,
  onToggle,
  className,
}: {
  fileId: number;
  compare: boolean;
  onToggle: () => void;
  className?: string;
}) {
  // The same query as the tab's, so this reads the tab's answer.
  const recap = useRecap(fileId, true);
  if (!recap.data || recap.data.bullets.length === 0) return null;
  return (
    <footer
      className={cn(
        "flex shrink-0 items-center justify-between gap-3 border-t border-white/10 px-4 py-2 text-xs text-white/70",
        className,
      )}
    >
      <span>AI summary · subtitles &amp; descriptions</span>
      <button
        type="button"
        aria-pressed={compare}
        onClick={onToggle}
        className={cn(
          "min-h-8 shrink-0 rounded-full border px-3",
          COARSE_TARGET,
          compare ? "border-white bg-white/25 font-semibold text-white" : "border-white/20",
        )}
      >
        {compare ? "Hide descriptions" : "Show descriptions"}
      </button>
    </footer>
  );
}

/** Just said: the last lines before the moment the tab opened, each replayable. */
function SaidTab({
  fileId,
  currentTime,
  onReplay,
}: LabSheetProps & {
  /** Seeks this video and plays it. */
  onReplay: (seconds: number) => Promise<void>;
}) {
  const appLanguage = useAppLanguage();
  // The playhead when the tab opened; a seek or scrub records a new one. The
  // lines do not follow playback, so the header names the moment.
  const [at, setAt] = useState(currentTime);
  const [lastTime, setLastTime] = useState(currentTime);
  // Where a line of this list last sent the playhead: landing there is the
  // viewer replaying, which keeps the list, not a seek to a new moment.
  const [replayed, setReplayed] = useState<number | null>(null);
  if (lastTime !== currentTime) {
    setLastTime(currentTime);
    if (Math.abs(currentTime - lastTime) > SEEK_JUMP_SECONDS) {
      const landedOnReplay =
        replayed !== null && Math.abs(currentTime - replayed) <= SEEK_JUMP_SECONDS;
      if (!landedOnReplay) {
        setAt(currentTime);
        setReplayed(null);
      }
    }
  }
  const to = Math.floor(at) + 1;
  const from = Math.max(0, to - 1 - SAID_LOOKBACK_SECONDS);
  // Keyed by file and time range, so an answer for another moment never lands here.
  const lines = useQuery({
    queryKey: ["lab-dialogue", "window", fileId, from, to],
    queryFn: ({ signal }) =>
      labGet<LabWindow>(`/api/v2/lab/dialogue/${fileId}/window?from=${from}&to=${to}`, signal),
    retry: false,
    staleTime: Infinity,
  });
  const last = (lines.data?.cues ?? []).filter((c) => c.start_seconds <= at).slice(-SAID_LINES);

  if (lines.isError) {
    return (
      <Status>
        Couldn&apos;t load recent lines. <RetryButton onClick={() => void lines.refetch()} />
      </Status>
    );
  }
  if (!lines.data) return <Status busy>Loading lines…</Status>;
  if (last.length === 0) return <Status>Nothing said in the last 30 seconds.</Status>;
  // The language shows only when it is not the app's own.
  const language = getLanguageName(lines.data.language);
  const showLanguage = language !== getLanguageName(appLanguage);
  return (
    <div className="space-y-2">
      <p className="px-2 text-xs text-white/70">
        Up to {formatTime(at)} · {showLanguage ? `${language} · ` : ""}Select a line to replay.
      </p>
      <ul className={LAB_TIME_COL_VAR}>
        {last.map((cue, index) => {
          const start = Math.max(0, cue.start_seconds - SAID_LEAD_SECONDS);
          const newest = index === last.length - 1;
          const text = plainLine(cue.text);
          return (
            <li key={`${cue.start_seconds}:${cue.text}`}>
              <button
                type="button"
                data-own-keys
                // The time the row shows, which the replay starts a second before.
                aria-label={`Replay from ${formatTime(cue.start_seconds)}: "${text.slice(0, 40)}${text.length > 40 ? "…" : ""}"`}
                onClick={() => {
                  setReplayed(start);
                  void onReplay(start);
                }}
                className="focus-visible:ring-ring group flex w-full items-baseline gap-3 rounded-xl px-2 py-2 text-start outline-none focus-visible:ring-2 pointer-coarse:min-h-11 [@media(hover:hover)]:hover:bg-white/10"
              >
                <span className={cn(LAB_TIME_COL, "text-xs text-white/70 tabular-nums")}>
                  {formatTime(cue.start_seconds)}
                </span>
                <span
                  dir="auto"
                  className={cn(
                    "min-w-0 flex-1",
                    newest ? "text-lg leading-snug font-semibold" : "text-base text-white/85",
                  )}
                >
                  {text}
                </span>
                <RotateCcw
                  aria-hidden
                  className="size-4 shrink-0 self-center text-white/40 group-focus-visible:text-white [@media(hover:hover)]:group-hover:text-white"
                />
              </button>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
