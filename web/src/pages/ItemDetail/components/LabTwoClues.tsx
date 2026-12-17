/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Loader2 } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { formatEpisodeCode } from "@/lib/episodeCardLabels";
import { formatClock } from "@/lib/markers";
import { cn } from "@/lib/utils";

import { CueList, PlayPill } from "./CueList";
import { labGet, labStatus, useLabPlay, type LabUserData } from "./labDialogue";
import { plainLine } from "./labMarks";
import { FoundWords } from "./LabMatchedLines";
import {
  LAB_CONTEXT,
  LAB_FOUND_LINE,
  LAB_NOTE,
  LAB_TIME_COL,
  LAB_TIME_COL_VAR,
  LAB_TIME_INDENT,
  LAB_TIMECODE,
} from "./labType";
import { ResultMeta, ResultRow } from "./LabResultRow";
import { HideableLine, useSpoilerGate } from "./LabSpoiler";
import { LabStill } from "./LabStill";

// Two lines: find where one phrase is followed by another within 30 seconds,
// in that order, in the same video. The lab-only partner of the Find a Line
// panel. It reads the administrator-only clues route.

/** The shortest and longest line the route takes, in characters. */
const MIN_CLUE_LENGTH = 2;
const MAX_CLUE_LENGTH = 100;
/** Play starts this many seconds before the first line. */
const JUMP_LEAD_SECONDS = 2;

interface ClueLine {
  start_seconds: number;
  text: string;
  mark: boolean;
}

interface CluePair {
  file_id: number;
  content_id: string;
  season?: number;
  episode?: number;
  title?: string;
  start_seconds: number;
  gap_seconds: number;
  head: ClueLine[];
  skipped: number;
  tail: ClueLine[];
  user_data?: LabUserData;
}

interface ClueAnswer {
  language: string;
  files: number;
  searched: number;
  total: number;
  pairs: CluePair[];
}

interface Clues {
  a: string;
  b: string;
}

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

function failureText(error: unknown): string {
  if (labStatus(error) === 403) return "Two lines needs an administrator.";
  return "Couldn't search for lines. Try again.";
}

export function LabTwoClues({
  contentId,
  libraryId,
  isMovie = false,
}: {
  contentId: string;
  libraryId?: number;
  /** The title is a movie, whose videos are not episodes. */
  isMovie?: boolean;
}) {
  const play = useLabPlay(libraryId);
  const [first, setFirst] = useState("");
  const [second, setSecond] = useState("");
  const [submitted, setSubmitted] = useState<Clues | null>(null);
  // What is wrong with the fields, "" when nothing is.
  const [problem, setProblem] = useState("");
  const search = useQuery({
    queryKey: ["lab-dialogue", "clues", contentId, submitted?.a, submitted?.b],
    queryFn: ({ signal }) =>
      labGet<ClueAnswer>(
        `/api/v2/lab/dialogue/titles/${encodeURIComponent(contentId)}/clues` +
          `?a=${encodeURIComponent(submitted?.a ?? "")}&b=${encodeURIComponent(submitted?.b ?? "")}`,
        signal,
      ),
    enabled: submitted !== null,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });

  const onSubmit = (event: FormEvent) => {
    event.preventDefault();
    const a = first.trim();
    const b = second.trim();
    if (a.length < MIN_CLUE_LENGTH || b.length < MIN_CLUE_LENGTH) {
      setProblem(
        a === "" || b === ""
          ? "Enter both lines."
          : `Each line needs at least ${MIN_CLUE_LENGTH} characters.`,
      );
      setSubmitted(null);
      return;
    }
    setProblem("");
    if (submitted?.a === a && submitted.b === b) {
      void search.refetch();
    } else {
      setSubmitted({ a, b });
    }
  };

  const answer = submitted !== null ? search.data : undefined;
  return (
    <section className="contents">
      <form
        onSubmit={onSubmit}
        className="grid gap-2 sm:grid-cols-[1fr_auto_1fr_auto] sm:items-end md:col-start-2 md:row-start-1"
      >
        {/* The fields are named by their placeholders and labels, with no caption above
            them, so the row is as tall as the other modes' and the switch beside it stays put. */}
        <Input
          type="text"
          value={first}
          onChange={(event) => setFirst(event.target.value)}
          maxLength={MAX_CLUE_LENGTH}
          placeholder="First line"
          aria-label="First line"
          autoComplete="off"
          enterKeyHint="search"
        />
        <span aria-hidden className="text-muted-foreground hidden pb-2 sm:block">
          →
        </span>
        <Input
          type="text"
          value={second}
          onChange={(event) => setSecond(event.target.value)}
          maxLength={MAX_CLUE_LENGTH}
          placeholder="Second line (within 30s)"
          aria-label="Second line (within 30s)"
          autoComplete="off"
          enterKeyHint="search"
        />
        <Button type="submit" disabled={search.isFetching}>
          Search
        </Button>
      </form>
      <p className={cn(LAB_NOTE, "col-span-full")}>
        Find two lines spoken within 30 seconds of each other, in order.
      </p>

      <div role="status" className={cn(LAB_NOTE, "col-span-full space-y-1 empty:hidden")}>
        {problem !== "" && <p>{problem}</p>}
        {submitted !== null && search.isFetching && (
          <p className="flex items-center gap-2">
            <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
            Searching…
          </p>
        )}
        {submitted !== null && search.isError && !search.isFetching && (
          <p>{failureText(search.error)}</p>
        )}
        {answer && !search.isFetching && answer.searched === 0 && (
          <p>This title has no subtitles yet.</p>
        )}
        {answer && !search.isFetching && answer.searched > 0 && answer.total === 0 && (
          <p>No scene has both lines within 30 seconds.</p>
        )}
        {answer && !search.isFetching && answer.total > 0 && (
          <p>
            {`${answer.total.toLocaleString()} ${answer.total === 1 ? "moment" : "moments"} · searched ${answer.searched.toLocaleString()} ${isMovie ? "videos" : "episodes"}`}
            {answer.total > answer.pairs.length ? ` (showing first ${answer.pairs.length})` : ""}.
          </p>
        )}
      </div>

      {answer && !search.isFetching && answer.pairs.length > 0 && submitted !== null && (
        <CueList glide label="Moments" className="col-span-full">
          {answer.pairs.map((pair) => (
            <PairResult
              key={`${pair.file_id}:${pair.start_seconds}`}
              pair={pair}
              clues={submitted}
              onPlay={() =>
                play(
                  { contentId: pair.content_id, fileId: pair.file_id },
                  pair.start_seconds,
                  JUMP_LEAD_SECONDS,
                )
              }
            />
          ))}
        </CueList>
      )}
    </section>
  );
}

/** "Same line", "<1s apart", "1s apart": the gap between the two clues. */
export function gapText(seconds: number): string {
  if (seconds <= 0) return "Same line";
  if (seconds < 1) return "<1s apart";
  return `${Math.round(seconds)}s apart`;
}

/** The lines around one clue; the clue's own line shows its words underlined. */
function Lines({ lines, clue }: { lines: ClueLine[]; clue: string }) {
  return (
    <>
      {lines.map((line) => {
        const text = plainLine(line.text);
        return (
          <p key={`${line.start_seconds}:${line.text}`} className="flex items-baseline gap-3">
            <span className={cn(LAB_TIME_COL, LAB_TIMECODE, "text-muted-foreground")}>
              {formatClock(line.start_seconds)}
            </span>
            <span
              dir="auto"
              className={cn("min-w-0 flex-1", line.mark ? LAB_FOUND_LINE : LAB_CONTEXT)}
            >
              {line.mark ? <FoundWords text={text} query={clue} order={0} animate={false} /> : text}
            </span>
          </p>
        );
      })}
    </>
  );
}

function PairResult({ pair, clues, onPlay }: { pair: CluePair; clues: Clues; onPlay: () => void }) {
  const episode =
    pair.season !== undefined && pair.episode !== undefined
      ? formatEpisodeCode(pair.season, pair.episode)
      : null;
  const spoiler = useSpoilerGate(pair.season !== undefined, pair.user_data);
  return (
    <ResultRow
      meta={<ResultMeta episode={episode} title={pair.title} />}
      play={<PlayPill seconds={pair.start_seconds} onClick={onPlay} />}
      still={
        spoiler.hidden ? undefined : <LabStill fileId={pair.file_id} seconds={pair.start_seconds} />
      }
    >
      <HideableLine hidden={spoiler.hidden} onReveal={spoiler.reveal}>
        <div className={cn("space-y-2", LAB_TIME_COL_VAR)}>
          <Lines lines={pair.head} clue={clues.a} />
          {/* The gap sits between the two clues, so it needs a clue on each side. */}
          {pair.head.length > 0 && pair.tail.length > 0 && (
            <p
              className={cn(
                LAB_TIMECODE,
                LAB_TIME_INDENT,
                "border-border text-muted-foreground border-s-2 ps-3",
              )}
            >
              {gapText(pair.gap_seconds)}
              {pair.skipped > 0 ? ` · ${plural(pair.skipped, "more line", "more lines")}` : ""}
            </p>
          )}
          <Lines lines={pair.tail} clue={clues.b} />
        </div>
      </HideableLine>
    </ResultRow>
  );
}
