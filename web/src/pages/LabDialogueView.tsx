/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { Loader2, Search, X } from "lucide-react";
import { useRef, useState, type FormEvent, type ReactNode } from "react";
import { useLocation, useSearchParams } from "react-router";

import { Button } from "@/components/ui/button";
import { PosterArt } from "@/components/calm/PosterTile";
import { useDocumentTitle } from "@/hooks/useDocumentTitle";
import { fetchCatalogItemDetail } from "@/hooks/queries/catalogRead";
import { formatEpisodeCode } from "@/lib/episodeCardLabels";
import { getLanguageName } from "@/lib/languageNames";
import { cn } from "@/lib/utils";

import { CueLightGroup, CueList, PlayPill } from "./ItemDetail/components/CueList";
import { LabModeSwitch } from "./ItemDetail/components/LabModeSwitch";
import { MoreLikeThis } from "./ItemDetail/components/LabMoreLikeThis";
import { MatchedLines } from "./ItemDetail/components/LabMatchedLines";
import { ResultMeta, ResultRow } from "./ItemDetail/components/LabResultRow";
import { SceneResult } from "./ItemDetail/components/LabSceneSearch";
import { HideableLine, useIsHidden, useSpoilerGate } from "./ItemDetail/components/LabSpoiler";
import { LabStill } from "./ItemDetail/components/LabStill";
import {
  LAB_DESCRIBE_MAX,
  labStatus,
  lineMarksFor,
  useLabPlay,
  type LabDemoTitle,
} from "./ItemDetail/components/labDialogue";
import { playKey, readLabPlace, useRestoreLabPlace } from "./ItemDetail/components/labPlace";
import {
  LAB_CARD_TITLE,
  LAB_NOTE,
  LAB_PAGE_INTRO,
  LAB_PAGE_TITLE,
  LAB_TOUCH,
} from "./ItemDetail/components/labType";
import {
  queryIsLongEnough,
  useDialogueSearch,
  type DialogueHit,
} from "./ItemDetail/components/useDialogueSearch";
import { LabTimeline, type TimelineLine } from "./LabTimeline";
import { useLabTitles, useLineSearch, useSceneSearch, type LineGroup } from "./useLabViewSearch";

// The Understory view at /dialogue (administrators): Find a line and Describe
// across the demo titles, or inside one. Each title's results sit beside its
// poster, in the title's own light. The URL holds the search: /dialogue?q=&mode=
// line|describe[&content_id=]. Arriving with text runs it; changing the mode
// alone runs nothing, because Describe calls the embedding provider, and it
// hides the old mode's results until the viewer searches again.

type Mode = "line" | "describe";

const MODES: { value: Mode; label: string }[] = [
  { value: "line", label: "Find a line" },
  { value: "describe", label: "Describe" },
];
/** Hits and scenes a title's card shows before "Show all". */
const SHOWN_PER_CARD = 3;
/** Play starts this many seconds before the line. */
const JUMP_LEAD_SECONDS = 2;
const MAX_LINE_QUERY = 200;
/** Rows past this many light up with the sixth: the stagger stops growing. */
const FIRST_ROWS = 6;

function plural(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}

function typeLabel(type: string): string {
  return type === "movie" ? "Movie" : "Series";
}

export default function LabDialogueView() {
  useDocumentTitle("Understory");
  const [params, setParams] = useSearchParams();
  const location = useLocation();
  // Back from the player: the page returns to the scroll and the row it was left at.
  const [place] = useState(() => readLabPlace(`${location.pathname}${location.search}`));
  useRestoreLabPlace(place);
  const q = params.get("q")?.trim() ?? "";
  const urlMode: Mode = params.get("mode") === "describe" ? "describe" : "line";
  const scopeId = params.get("content_id") ?? "";

  // The field and the mode follow the URL when it changes (Back from the player).
  const [seen, setSeen] = useState({ q, urlMode });
  const [text, setText] = useState(q);
  const [mode, setMode] = useState<Mode>(urlMode);
  if (seen.q !== q || seen.urlMode !== urlMode) {
    setSeen({ q, urlMode });
    setText(q);
    setMode(urlMode);
  }
  const field = useRef<HTMLInputElement>(null);

  const titles = useLabTitles();
  const scope = titles.data?.titles.find((title) => title.content_id === scopeId);
  const ready = titles.data !== undefined && (scopeId === "" || scope !== undefined);
  // Results belong to the mode that was searched: switching modes hides them
  // until the viewer searches again.
  const stale = mode !== urlMode;
  const running = ready && q !== "";
  const showing = running && !stale;

  const search = (next: { q: string; mode: Mode; scopeId: string }) => {
    const out = new URLSearchParams({ q: next.q, mode: next.mode });
    if (next.scopeId) out.set("content_id", next.scopeId);
    setParams(out);
  };
  const onSubmit = (event: FormEvent) => {
    event.preventDefault();
    search({ q: text.trim(), mode, scopeId });
  };
  // Clear returns to the landing: no query, so no results, timeline or still.
  const clear = () => {
    setText("");
    const out = new URLSearchParams({ mode });
    if (scopeId) out.set("content_id", scopeId);
    setParams(out);
    field.current?.focus();
  };

  const titleCount = titles.data?.titles.length;
  const intro = scope
    ? `Find a line or describe a scene in ${scope.name}.`
    : titleCount === undefined
      ? "Find a line or describe a scene."
      : `Find a line or describe a scene across ${plural(titleCount, "title", "titles")}.`;

  return (
    <div className="page-shell max-w-6xl py-8 pb-20 sm:py-10">
      <h1 className={LAB_PAGE_TITLE}>Understory</h1>
      <p className={cn(LAB_PAGE_INTRO, "mt-2 mb-5")}>{intro}</p>
      <form role="search" onSubmit={onSubmit}>
        {/* The field is named by its input; the buttons beside it are not part of the name. */}
        <div className="border-input bg-card focus-within:border-foreground flex min-h-14 items-center gap-3 rounded-2xl border ps-4 pe-2 transition-colors">
          <Search aria-hidden className="text-muted-foreground size-5 shrink-0 max-sm:hidden" />
          <input
            ref={field}
            type="text"
            value={text}
            onChange={(event) => setText(event.target.value)}
            maxLength={mode === "line" ? MAX_LINE_QUERY : LAB_DESCRIBE_MAX}
            aria-label={mode === "line" ? "Find a line" : "Describe a scene"}
            placeholder={mode === "line" ? "A line you remember" : "Describe a scene"}
            autoComplete="off"
            spellCheck={false}
            enterKeyHint="search"
            className="placeholder:text-muted-foreground min-w-0 flex-1 bg-transparent text-lg font-medium outline-none"
          />
          {text !== "" && (
            <button
              type="button"
              aria-label="Clear search"
              onClick={clear}
              className={cn(
                "hover:bg-secondary focus-visible:ring-ring grid size-8 shrink-0 place-items-center rounded-full outline-none focus-visible:ring-2",
                LAB_TOUCH,
              )}
            >
              <X aria-hidden className="size-4" />
            </button>
          )}
          {/* Under 640 px the button is its icon, so the field keeps the row. */}
          <Button
            type="submit"
            aria-label="Search"
            className="min-h-10 shrink-0 rounded-xl px-5 font-bold max-sm:size-10 max-sm:px-0"
          >
            <Search aria-hidden className="size-5 sm:hidden" />
            <span className="max-sm:hidden">Search</span>
          </Button>
        </div>
        <div className="mt-3.5 flex flex-wrap items-center gap-3">
          <LabModeSwitch modes={MODES} value={mode} onChange={setMode} />
          {scope && (
            <span className="bg-card inline-flex min-h-9 max-w-full items-center gap-1 rounded-full ps-3.5 pe-1 text-sm font-semibold">
              <span className="truncate">In {scope.name}</span>
              <button
                type="button"
                aria-label="Search all titles"
                // The mode that was searched stays: removing the chip never runs
                // the other mode, which for Describe is a paid search nobody pressed.
                onClick={() => search({ q: text.trim(), mode: urlMode, scopeId: "" })}
                className={cn(
                  "hover:bg-secondary focus-visible:ring-ring grid size-7 place-items-center rounded-full outline-none focus-visible:ring-2",
                  LAB_TOUCH,
                )}
              >
                <X aria-hidden className="size-4" />
              </button>
            </span>
          )}
        </div>
        {!showing && (
          <p className={cn(LAB_NOTE, "mt-3")}>
            {mode === "line"
              ? "Matches words or phrases from subtitles."
              : "Finds scenes by meaning, not exact words."}
          </p>
        )}
        {/* A mode switch hides the old results; the new search waits for Search. */}
        {running && stale && text.trim() !== "" && (
          <p role="status" className={cn(LAB_NOTE, "mt-6")}>
            {mode === "line"
              ? `Press Search to find "${text.trim()}".`
              : `Press Search to describe "${text.trim()}".`}
          </p>
        )}
      </form>

      {titles.isError && <Failure error={titles.error} onRetry={() => void titles.refetch()} />}
      {showing && urlMode === "line" && !scope && (
        <LineResults
          titles={titles.data?.titles ?? []}
          q={q}
          onScope={(id) => search({ q, mode: "line", scopeId: id })}
          onDescribe={() => search({ q, mode: "describe", scopeId })}
        />
      )}
      {showing && urlMode === "line" && scope && (
        <ScopedLines
          key={`${scope.content_id}:${q}`}
          title={scope}
          q={q}
          onDescribe={() => search({ q, mode: "describe", scopeId })}
        />
      )}
      {showing && urlMode === "describe" && (
        <SceneResults
          scope={scope}
          q={q}
          onScope={(id) => search({ q, mode: "describe", scopeId: id })}
        />
      )}
    </div>
  );
}

/**
 * A failed read. A viewer who is not an administrator gets one plain message and
 * no Try again, which the server would refuse again.
 */
function Failure({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  if (labStatus(error) === 403) {
    return (
      <p role="status" className={cn(LAB_NOTE, "mt-8")}>
        Understory needs an administrator.
      </p>
    );
  }
  return (
    <p role="status" className={cn(LAB_NOTE, "mt-8 flex items-center gap-3")}>
      Couldn&apos;t load results.
      <Button size="sm" variant="outline" onClick={onRetry}>
        Try again
      </Button>
    </p>
  );
}

function Searching({ what }: { what: string }) {
  return (
    <p role="status" className={cn(LAB_NOTE, "mt-8 flex items-center gap-2")}>
      <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
      Searching {what}…
    </p>
  );
}

function Status({ children, note }: { children?: ReactNode; note?: ReactNode }) {
  // Nothing to say, no row: an empty status line would only add space.
  if (!children && !note) return null;
  return (
    <div role="status" className={cn(LAB_NOTE, "mt-7 space-y-1")}>
      {children && <p>{children}</p>}
      {note && <p>{note}</p>}
    </div>
  );
}

/** Find a line in every title: a card per title with hits, most hits first. */
function LineResults({
  titles,
  q,
  onScope,
  onDescribe,
}: {
  titles: LabDemoTitle[];
  q: string;
  onScope: (contentId: string) => void;
  onDescribe: () => void;
}) {
  const search = useLineSearch(titles, q, true);
  if (!queryIsLongEnough(q)) return <Status>Type at least 3 characters.</Status>;
  if (search.isError) return <Failure error={search.error} onRetry={() => void search.refetch()} />;
  if (!search.data) return <Searching what="all titles" />;

  const found = search.data.groups
    .filter((group) => group.items.length > 0)
    .sort(
      (a, b) =>
        b.items.length - a.items.length ||
        Number(b.hasMore) - Number(a.hasMore) ||
        a.title.name.localeCompare(b.title.name),
    );
  const reading = search.data.groups.filter(
    (group) => group.items.length === 0 && group.preparing > 0,
  );
  const lines = found.reduce((sum, group) => sum + group.items.length, 0);
  const capped = found.some((group) => group.hasMore);
  // A count the answer capped is a floor, so the headline names no number:
  // "Lines in 3 titles". The count shows when it is the whole answer.
  const headline =
    found.length === 0 ? null : capped ? (
      <>Lines in {plural(found.length, "title", "titles")}</>
    ) : (
      <>
        {plural(lines, "line", "lines")} in {plural(found.length, "title", "titles")}
      </>
    );
  return (
    <>
      <Status note={<NotSearched groups={search.data.groups} />}>
        {headline && <b className="text-foreground font-semibold">{headline}</b>}
      </Status>
      {found.length === 0 && reading.length === 0 && (
        <p className={cn(LAB_NOTE, "mt-8 flex flex-wrap items-center gap-3")}>
          No lines match &quot;{q}&quot;.
          <Button size="sm" variant="outline" onClick={onDescribe}>
            Try Describe instead
          </Button>
        </p>
      )}
      {/* One light for the page: the card the viewer last pointed at holds it. */}
      <CueLightGroup>
        {found.map((group, index) => {
          // Every line of the card shows: nothing more to search for in this title.
          const allShown = group.items.length <= SHOWN_PER_CARD && !group.hasMore;
          return (
            <TitleCard
              key={group.title.content_id}
              title={group.title}
              detail={
                group.hasMore
                  ? typeLabel(group.title.type)
                  : `${typeLabel(group.title.type)} · ${plural(group.items.length, "line", "lines")}`
              }
              compact={allShown}
              action={
                allShown ? undefined : (
                  <button
                    type="button"
                    onClick={() => onScope(group.title.content_id)}
                    className={cn(
                      "text-foreground focus-visible:ring-ring text-start text-sm font-semibold underline underline-offset-4 outline-none focus-visible:ring-2",
                      LAB_TOUCH,
                    )}
                  >
                    Search only {group.title.name}
                  </button>
                )
              }
              order={index}
            >
              <CueList glide restLight={index === 0} label={`Lines in ${group.title.name}`}>
                {group.items.slice(0, SHOWN_PER_CARD).map((hit, row) => (
                  <LineVerse
                    key={`${hit.file_id}:${hit.start_seconds}:${row}`}
                    hit={hit}
                    // The player reads every match of the search in the episode itself.
                    peers={group.items}
                    language={group.language}
                    query={q}
                    scope="all"
                    scopeName={group.title.name}
                    order={row}
                    animate
                  />
                ))}
              </CueList>
            </TitleCard>
          );
        })}
      </CueLightGroup>
      {reading.map((group, index) => (
        <TitleCard
          key={group.title.content_id}
          title={group.title}
          detail={typeLabel(group.title.type)}
          order={found.length + index}
        >
          <p className={cn(LAB_NOTE, "flex flex-wrap items-center gap-3")}>
            Still reading subtitles.
            <Button
              size="sm"
              variant="outline"
              disabled={search.isFetching}
              onClick={() => void search.refetch()}
            >
              Search again
            </Button>
          </p>
        </TitleCard>
      ))}
    </>
  );
}

/** "Not searched: 29 Example Show videos with no English subtitles." */
function NotSearched({ groups }: { groups: LineGroup[] }) {
  const missing = groups
    .filter((group) => group.noSubtitles > 0)
    .sort((a, b) => b.noSubtitles - a.noSubtitles);
  if (missing.length === 0) return null;
  const parts = missing.slice(0, 3).map((group) => {
    const language = getLanguageName(group.language ?? "en");
    const videos = group.noSubtitles === 1 ? "video" : "videos";
    return `${group.noSubtitles} ${group.title.name} ${videos} with no ${language} subtitles`;
  });
  const more = missing.length > 3 ? ` and ${missing.length - 3} more titles` : "";
  return (
    <>
      Not searched: {parts.join("; ")}
      {more}.
    </>
  );
}

/** Find a line inside one title, with the same paging as the title page. */
function ScopedLines({
  title,
  q,
  onDescribe,
}: {
  title: LabDemoTitle;
  q: string;
  onDescribe: () => void;
}) {
  const search = useDialogueSearch({ contentId: title.content_id, query: q });
  const isHidden = useIsHidden();
  // The strip and the list light each other: the key of the line under the
  // pointer or the focus, and of the line a mark last moved to.
  const [lit, setLit] = useState<string | null>(null);
  const [current, setCurrent] = useState<string | null>(null);
  const [moreShown, setMoreShown] = useState(false);
  const list = useRef<HTMLDivElement>(null);

  const rows = search.items.map((hit, row) => ({
    hit,
    key: `${hit.file_id}:${hit.start_seconds}:${row}`,
  }));
  const shown = rows.filter(({ hit }) => !isHidden(hit));
  const timeline: TimelineLine[] = shown.map(({ hit, key }) => ({
    key,
    fileId: hit.file_id,
    seconds: hit.start_seconds,
    episode:
      hit.season_number !== undefined && hit.episode_number !== undefined
        ? formatEpisodeCode(hit.season_number, hit.episode_number)
        : "Movie",
    version: hit.version_name,
    duration: hit.duration_seconds,
    text: hit.lines.find((line) => line.matched)?.text ?? "",
  }));
  // A mark brings its line into view and lights it; it never starts playback.
  const pick = (key: string) => {
    setCurrent(key);
    const row = list.current?.querySelector<HTMLElement>(`[data-line-key="${key}"]`);
    if (!row) return;
    const calm =
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    row.scrollIntoView({ block: "center", behavior: calm ? "auto" : "smooth" });
    row.querySelector<HTMLElement>("button")?.focus({ preventScroll: true });
  };

  if (!queryIsLongEnough(q)) return <Status>Type at least 3 characters.</Status>;
  if (search.failed) return <Failure error={undefined} onRetry={search.retry} />;
  if (!search.answered) return <Searching what={title.name} />;
  const noSubs = search.files?.no_subtitles ?? 0;
  return (
    <>
      <Status
        note={
          noSubs > 0
            ? `Not searched: ${plural(noSubs, "video", "videos")} with no ${getLanguageName(search.language ?? "en")} subtitles.`
            : undefined
        }
      >
        {search.items.length > 0 && (
          // More lines exist than were loaded: "First 50 lines", not a count that
          // follows the page size. A phone's card names the title already.
          <b className="text-foreground font-semibold">
            {search.hasMore
              ? `First ${plural(search.items.length, "line", "lines")}`
              : plural(search.items.length, "line", "lines")}
            <span className="max-sm:hidden"> in {title.name}</span>
          </b>
        )}
      </Status>
      {search.reading && <p className={cn(LAB_NOTE, "mt-3")}>Still reading subtitles.</p>}
      <TitleCard title={title} detail={typeLabel(title.type)} order={0}>
        {search.items.length === 0 ? (
          <p className={cn(LAB_NOTE, "flex flex-wrap items-center gap-3")}>
            No lines match &quot;{q}&quot;.
            {!search.reading && !search.hasMore && (
              <Button size="sm" variant="outline" onClick={onDescribe}>
                Try Describe instead
              </Button>
            )}
          </p>
        ) : (
          <>
            <LabTimeline
              lines={timeline}
              hasMore={search.hasMore}
              hiddenCount={rows.length - shown.length}
              lit={lit}
              current={current}
              onPick={pick}
            />
            <div ref={list}>
              <CueList glide label={`Lines in ${title.name}`}>
                {rows.map(({ hit, key }, index) => (
                  <LineVerse
                    key={key}
                    lineKey={key}
                    onLit={setLit}
                    hit={hit}
                    peers={search.items}
                    language={search.language}
                    query={q}
                    scope="title"
                    scopeName={title.name}
                    order={Math.min(index, FIRST_ROWS - 1)}
                    animate={!moreShown}
                  />
                ))}
              </CueList>
            </div>
          </>
        )}
        {search.hasMore && !search.reading && (
          <Button
            variant="outline"
            size="sm"
            className="mt-4"
            onClick={() => {
              // Rows that arrive for Show more are not a new answer: they appear at once.
              setMoreShown(true);
              search.showMore();
            }}
            disabled={search.loadingMore}
          >
            Show more
          </Button>
        )}
      </TitleCard>
    </>
  );
}

/** Describe in every title, or in one. */
function SceneResults({
  scope,
  q,
  onScope,
}: {
  scope?: LabDemoTitle;
  q: string;
  onScope: (contentId: string) => void;
}) {
  const search = useSceneSearch(scope, q, true, scope?.content_id ?? "");
  const play = useLabPlay();
  if (q.length < 3) return <Status>Type at least 3 characters.</Status>;
  if (search.isError) return <Failure error={search.error} onRetry={() => void search.refetch()} />;
  if (!search.data) return <Searching what={scope ? scope.name : "all titles"} />;
  const { titles: groups, indexed, files } = search.data;
  const scenes = groups.reduce((sum, group) => sum + group.scenes.length, 0);
  const where = scope ? scope.name : plural(groups.length, "title", "titles");
  // Coverage shows only when the title has videos the search could not read.
  const partial =
    scope && indexed < files
      ? `Scene search covers ${indexed} of ${files} ${scope.type === "movie" ? "videos" : "episodes"}.`
      : undefined;
  return (
    <>
      <Status note={partial}>
        {scenes > 0 && (
          <b className="text-foreground font-semibold">
            {plural(scenes, "scene", "scenes")} in {where}
          </b>
        )}
      </Status>
      {groups.length === 0 && (
        <p className={cn(LAB_NOTE, "mt-8")}>No scenes match that description.</p>
      )}
      {groups.map((group, index) => (
        <TitleCard
          key={group.content_id}
          title={group}
          detail={`${typeLabel(group.type)} · ${plural(group.scenes.length, "scene", "scenes")}`}
          compact={group.scenes.length <= SHOWN_PER_CARD}
          action={
            scope ? undefined : (
              <button
                type="button"
                onClick={() => onScope(group.content_id)}
                className={cn(
                  "text-foreground focus-visible:ring-ring text-start text-sm font-semibold underline underline-offset-4 outline-none focus-visible:ring-2",
                  LAB_TOUCH,
                )}
              >
                Search only {group.name}
              </button>
            )
          }
          order={index}
        >
          <CueList glide arrive label={`Scenes in ${group.name}`}>
            {group.scenes.map((scene) => (
              <SceneResult
                key={`${scene.file_id}:${scene.start_seconds}`}
                scene={scene}
                titleName={group.name}
                scope={scope ? "title" : "all"}
                onPlay={(at, lead) =>
                  play({ contentId: scene.content_id, fileId: scene.file_id }, at, lead)
                }
              />
            ))}
          </CueList>
        </TitleCard>
      ))}
    </>
  );
}

/**
 * A title's card: its poster, name and count on the left, lit by the poster's
 * own blur, and its results on the right. On a phone the poster is a small
 * thumbnail beside the name. The poster column's width is one variable, read by
 * the grid and the poster.
 */
function TitleCard({
  title,
  detail,
  action,
  order,
  compact = false,
  children,
}: {
  title: { content_id: string; name: string };
  detail: string;
  action?: ReactNode;
  order: number;
  /** A card of a few lines: its poster is smaller, so it is not mostly poster. */
  compact?: boolean;
  children: ReactNode;
}) {
  const item = useQuery({
    queryKey: ["lab-dialogue", "poster", title.content_id],
    queryFn: () => fetchCatalogItemDetail(title.content_id),
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  const poster = item.data?.poster_url;
  return (
    <section
      aria-label={title.name}
      className={cn(
        // One short fade for the card; its lines arrive inside it.
        "animate-in fade-in-0 relative isolate mt-12 grid gap-x-14 duration-200 motion-reduce:animate-none sm:mt-14 sm:grid-cols-[var(--lab-poster)_minmax(0,1fr)]",
        compact ? "[--lab-poster:8rem]" : "[--lab-poster:12.5rem]",
      )}
      style={{ animationDelay: `${Math.min(order, 6) * 60}ms`, animationFillMode: "both" }}
    >
      {poster && (
        <div
          aria-hidden
          className="pointer-events-none absolute -inset-x-24 -top-16 -z-10 hidden h-[28rem] [mask-image:radial-gradient(52%_46%_at_26%_46%,#000,transparent)] bg-cover bg-center opacity-35 blur-[46px] saturate-150 sm:block"
          style={{ backgroundImage: `url(${poster})` }}
        />
      )}
      <div className="mb-6 grid grid-cols-[4rem_minmax(0,1fr)] items-center gap-x-3.5 sm:sticky sm:top-7 sm:mb-0 sm:block sm:self-start">
        <PosterArt
          posterUrl={poster}
          thumbhash={item.data?.poster_thumbhash}
          className="row-span-3 aspect-[2/3] w-16 rounded-lg shadow-[0_30px_60px_-24px_rgb(0_0_0/0.95)] sm:w-[var(--lab-poster)] sm:rounded-2xl"
        />
        <h2 dir="auto" className={cn(LAB_CARD_TITLE, "sm:mt-4")}>
          {title.name}
        </h2>
        <p className={LAB_NOTE}>{detail}</p>
        {action && <div className="mt-1.5 sm:mt-3">{action}</div>}
      </div>
      <div className="min-w-0">{children}</div>
    </section>
  );
}

/** One hit of Find a line: its words large, its timecode as the Play pill. */
function LineVerse({
  hit,
  peers,
  language,
  query,
  scope,
  scopeName,
  lineKey,
  onLit,
  order,
  animate,
}: {
  hit: DialogueHit;
  /** The hits loaded with this one: Play passes the ones in this file to the player. */
  peers: readonly DialogueHit[];
  /** The subtitle language the search used. */
  language?: string;
  query: string;
  scope: "title" | "all";
  scopeName: string;
  /** Names this row for the timeline strip, which lights it and moves to it. */
  lineKey?: string;
  onLit?: (key: string | null) => void;
  /** The row's place among the first rows, which sets when its words light up. */
  order: number;
  /** The row arrives with a new answer: it fades in and its words light up. */
  animate: boolean;
}) {
  const play = useLabPlay();
  const isHidden = useIsHidden();
  const spoiler = useSpoilerGate(hit.episode_number !== undefined, hit.user_data);
  const episode =
    hit.season_number !== undefined && hit.episode_number !== undefined
      ? formatEpisodeCode(hit.season_number, hit.episode_number)
      : null;
  const light = (key: string | null) => {
    if (lineKey !== undefined) onLit?.(key);
  };
  return (
    <ResultRow
      // The card fades in once; a row adds no fade of its own, only its words' light.
      meta={<ResultMeta episode={episode} title={hit.title} />}
      rowProps={{
        "data-line-key": lineKey,
        "data-play-key": playKey(hit.file_id, hit.start_seconds),
        onPointerEnter: () => light(lineKey ?? null),
        onPointerLeave: () => light(null),
        onFocus: () => light(lineKey ?? null),
        onBlur: () => light(null),
      }}
      play={
        <PlayPill
          seconds={hit.start_seconds}
          onClick={() =>
            play(
              { contentId: hit.content_id, fileId: Number(hit.file_id) },
              hit.start_seconds,
              JUMP_LEAD_SECONDS,
              // A hidden line shows no ticks: they would point at lines the profile hides.
              spoiler.hidden
                ? undefined
                : lineMarksFor(
                    peers.filter((peer) => !isHidden(peer)),
                    Number(hit.file_id),
                    query,
                    language,
                  ),
            )
          }
        />
      }
      still={
        spoiler.hidden ? undefined : (
          <LabStill fileId={Number(hit.file_id)} seconds={hit.start_seconds} />
        )
      }
      actions={
        spoiler.hidden ? undefined : (
          <MoreLikeThis
            fileId={Number(hit.file_id)}
            atSeconds={hit.start_seconds}
            scope={scope}
            scopeName={scopeName}
            video={hit.episode_number === undefined}
          />
        )
      }
    >
      <HideableLine hidden={spoiler.hidden} onReveal={spoiler.reveal}>
        <MatchedLines lines={hit.lines} query={query} order={order} animate={animate} />
      </HideableLine>
    </ResultRow>
  );
}
