/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { ChevronDown, Loader2, Quote } from "lucide-react";

import { Button } from "@/components/ui/button";
import { formatEpisodeCode } from "@/lib/episodeCardLabels";
import { cn } from "@/lib/utils";

import { CueList, PlayPill } from "./CueList";
import { labGet, labStatus, useLabPlay, type LabUserData } from "./labDialogue";
import { plainLine } from "./labMarks";
import { LAB_CONTEXT, LAB_FOUND_LINE, LAB_NOTE, LAB_SPEAKER, LAB_TOUCH } from "./labType";
import { ResultMeta, ResultRow } from "./LabResultRow";
import { HideableLine, useSpoilerGate } from "./LabSpoiler";
import { LabStill } from "./LabStill";

// Quotes: the quotes Wikiquote lists for a title that its subtitles confirm,
// each with its episode and time. The lab-only partner of the Find a Line panel.
// It reads the administrator-only quotes route, which fetches the page from
// Wikiquote the first time a title asks.

/** The quotes listed before "Show all". */
const FIRST_QUOTES = 30;
/** Play starts this many seconds before the quote's anchor line. */
const JUMP_LEAD_SECONDS = 2;

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

interface QuoteLine {
  speaker?: string;
  text: string;
}

interface FamousQuote {
  lines: QuoteLine[];
  anchor: number;
  file_id: number;
  content_id: string;
  season?: number;
  episode?: number;
  title?: string;
  start_seconds: number;
  user_data?: LabUserData;
}

interface FamousQuotes {
  state: "ok" | "no_page" | "no_transcripts";
  page_title?: string;
  page_url?: string;
  total: number;
  quotes: FamousQuote[];
}

export function LabFamousQuotes({
  contentId,
  libraryId,
  nearSeason,
}: {
  contentId: string;
  libraryId?: number;
  /** The season the viewer plays next: the route reads the seasons nearest it. */
  nearSeason?: number;
}) {
  const play = useLabPlay(libraryId);
  const [open, setOpen] = useState(false);
  const [showAll, setShowAll] = useState(false);
  const quotes = useQuery({
    queryKey: ["lab-dialogue", "quotes", contentId, nearSeason ?? null],
    queryFn: ({ signal }) =>
      labGet<FamousQuotes>(
        `/api/v2/lab/dialogue/titles/${encodeURIComponent(contentId)}/quotes` +
          (nearSeason ? `?near_season=${nearSeason}` : ""),
        signal,
      ),
    enabled: open,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  const answer = quotes.data;
  const shown = answer ? (showAll ? answer.quotes : answer.quotes.slice(0, FIRST_QUOTES)) : [];

  return (
    <section className="max-w-3xl space-y-2">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
        className="border-border bg-card hover:bg-secondary/60 focus-visible:ring-ring flex w-full items-center gap-2 rounded-xl border px-3.5 py-2.5 text-start text-base font-semibold transition-colors outline-none focus-visible:ring-2 motion-reduce:transition-none"
      >
        <Quote aria-hidden className="size-4" />
        Quotes
        {/* Quotes can name scenes the viewer has not seen: said before they open it. */}
        {!open && (
          <span className="text-muted-foreground text-xs font-medium">May contain spoilers</span>
        )}
        {answer?.state === "ok" && (
          <span className="text-muted-foreground ms-auto text-xs font-medium">
            {plural(answer.quotes.length, "quote", "quotes")}
          </span>
        )}
        <ChevronDown
          aria-hidden
          className={cn("size-4", answer?.state !== "ok" && "ms-auto", open && "rotate-180")}
        />
      </button>

      {open && (
        <div role="status" className={cn(LAB_NOTE, "space-y-1 empty:hidden")}>
          {quotes.isFetching && (
            <p className="flex items-center gap-2">
              <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
              Finding quotes in the subtitles…
            </p>
          )}
          {quotes.isError && !quotes.isFetching && (
            <p className="flex items-center gap-2">
              {labStatus(quotes.error) === 403
                ? "Quotes needs an administrator."
                : "Couldn't load quotes."}
              {labStatus(quotes.error) !== 403 && (
                <Button size="sm" variant="outline" onClick={() => void quotes.refetch()}>
                  Try again
                </Button>
              )}
            </p>
          )}
          {answer?.state === "no_page" && !quotes.isFetching && (
            <p className="border-border rounded-xl border border-dashed px-3.5 py-3">
              Wikiquote has no page for this title.
            </p>
          )}
          {answer?.state === "no_transcripts" && !quotes.isFetching && (
            <p>This title has no subtitles to check quotes against.</p>
          )}
        </div>
      )}

      {open && answer?.state === "ok" && !quotes.isFetching && (
        <>
          {answer.quotes.length > 0 && (
            <CueList label="Quotes">
              {shown.map((quote) => (
                <QuoteResult
                  key={`${quote.file_id}:${quote.start_seconds}`}
                  quote={quote}
                  onPlay={() =>
                    play(
                      { contentId: quote.content_id, fileId: quote.file_id },
                      quote.start_seconds,
                      JUMP_LEAD_SECONDS,
                    )
                  }
                />
              ))}
            </CueList>
          )}
          {!showAll && answer.quotes.length > FIRST_QUOTES && (
            <Button size="sm" variant="outline" onClick={() => setShowAll(true)}>
              Show all {answer.quotes.length}
            </Button>
          )}
          {answer.page_title && answer.page_url && (
            <p className="text-muted-foreground text-xs">
              From Wikiquote&apos;s{" "}
              <a
                href={answer.page_url}
                target="_blank"
                rel="noreferrer"
                className="text-foreground underline underline-offset-2"
              >
                <em>{answer.page_title}</em>
              </a>{" "}
              (CC BY-SA 4.0). Play starts just before the highlighted line.
            </p>
          )}
        </>
      )}
    </section>
  );
}

/** An anchor line longer than this can be clamped, so it offers the full quote. */
const LONG_ANCHOR_CHARS = 140;

/**
 * One quote: its anchor line, the line the subtitles confirm, clamped to three
 * lines; "Show full quote" opens the whole exchange around it.
 */
function QuoteResult({ quote, onPlay }: { quote: FamousQuote; onPlay: () => void }) {
  const spoiler = useSpoilerGate(quote.season !== undefined, quote.user_data);
  const [full, setFull] = useState(false);
  const episode =
    quote.season !== undefined && quote.episode !== undefined
      ? formatEpisodeCode(quote.season, quote.episode)
      : null;
  const anchor = quote.lines[quote.anchor] ? quote.anchor : 0;
  const anchorText = quote.lines[anchor]?.text ?? "";
  const hasMore = quote.lines.length > 1 || anchorText.length > LONG_ANCHOR_CHARS;
  const entries = quote.lines
    .map((line, index) => ({ line, index }))
    .filter(({ index }) => full || index === anchor);
  return (
    <ResultRow
      meta={<ResultMeta episode={episode} title={quote.title} />}
      // A tall quote keeps Play on its first row, beside its anchor line.
      playAtTop
      play={<PlayPill seconds={quote.start_seconds} onClick={onPlay} />}
      still={
        spoiler.hidden ? undefined : (
          <LabStill fileId={quote.file_id} seconds={quote.start_seconds} />
        )
      }
    >
      <HideableLine hidden={spoiler.hidden} onReveal={spoiler.reveal}>
        <div className="space-y-1">
          {entries.map(({ line, index }) => (
            <p
              key={`${line.speaker ?? ""}:${line.text}`}
              dir="auto"
              className={
                index === anchor ? cn(LAB_FOUND_LINE, !full && "line-clamp-3") : LAB_CONTEXT
              }
            >
              {line.speaker && <span className={LAB_SPEAKER}>{line.speaker}</span>}
              {plainLine(line.text)}
            </p>
          ))}
          {hasMore && (
            <button
              type="button"
              aria-expanded={full}
              onClick={() => setFull((value) => !value)}
              className={cn(
                "text-muted-foreground hover:text-foreground focus-visible:ring-ring -ms-1 inline-flex min-h-8 items-center rounded-md px-1 text-sm font-semibold underline underline-offset-4 outline-none focus-visible:ring-2",
                LAB_TOUCH,
              )}
            >
              {full ? "Hide full quote" : "Show full quote"}
            </button>
          )}
        </div>
      </HideableLine>
    </ResultRow>
  );
}
