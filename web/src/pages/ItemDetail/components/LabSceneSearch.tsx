/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { List, Loader2 } from "lucide-react";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useIsActingAdmin } from "@/hooks/useIsActingAdmin";
import { cn } from "@/lib/utils";

import { DetailSection } from "../DetailLayout";
import { CueList, PlayPill } from "./CueList";
import { LabFamousQuotes } from "./LabFamousQuotes";
import { LabModeSwitch } from "./LabModeSwitch";
import { MoreLikeThis, sceneWhere } from "./LabMoreLikeThis";
import { ActionToggle, Excerpt, ResultMeta, ResultRow } from "./LabResultRow";
import { HideableLine, useSpoilerGate } from "./LabSpoiler";
import { LabStill } from "./LabStill";
import { LabTwoClues } from "./LabTwoClues";
import {
  LAB_DESCRIBE_MAX,
  LAB_DESCRIBE_MIN,
  labGet,
  labStatus,
  useLabPlay,
  type LabScene,
  type LabSceneLines,
} from "./labDialogue";
import { plainLine } from "./labMarks";
import { playKey } from "./labPlace";
import {
  LAB_EXCERPT,
  LAB_GLOW_BLEED,
  LAB_NOTE,
  LAB_PAGE_INTRO,
  LAB_TIME_COL_VAR,
  LAB_TOUCH,
} from "./labType";

// Understory on a title page: Find a line, Describe (find a scene by describing
// it in your own words) and Two lines, with the title's Quotes below. The
// lab-only partner of the Find a line panel. Describe reads the
// administrator-only scene route, so any other viewer gets a 403; the section's
// modes show to administrators only, and everyone else keeps Find a line.

/**
 * The lowest score a scene may have to count as a match, midway between the
 * lowest true-hit score and the highest no-match control score.
 */
const SCENE_MIN_SCORE = 0.45;
/** Play starts this many seconds before the scene's first line. */
const JUMP_LEAD_SECONDS = 2;
/** Play from a line of an opened scene starts this many seconds before it. */
const LINE_LEAD_SECONDS = 1;

interface LabSceneAnswer {
  language: string;
  files: number;
  indexed: number;
  best_score: number;
  min_score: number;
  scenes: LabScene[];
}

type SearchMode = "line" | "describe" | "clues";

const MODES: { value: SearchMode; label: string }[] = [
  { value: "line", label: "Find a line" },
  { value: "describe", label: "Describe" },
  { value: "clues", label: "Two lines" },
];

interface LabSearchModesProps {
  contentId: string;
  libraryId?: number;
  /** The series or movie, named in the intro. */
  titleName: string;
  /** The season the viewer plays next, for Quotes. */
  nearSeason?: number;
  /** The title is a movie, whose quotes warning says so. */
  isMovie?: boolean;
  /** The Find a line panel's text, which the link to the Understory view carries. */
  lineQuery: string;
  /**
   * The Find a line panel, kept mounted so its query survives a switch. It
   * calls `onTryDescribe` with its words when it finds nothing; the prop is
   * unset once Describe has been used.
   */
  line: (onTryDescribe: ((words: string) => void) | undefined) => ReactNode;
}

/** The Understory section of a title page: its heading, its modes and Quotes. */
export function LabSearchModes({
  contentId,
  libraryId,
  titleName,
  nearSeason,
  isMovie = false,
  lineQuery,
  line,
}: LabSearchModesProps) {
  const admin = useIsActingAdmin();
  const [mode, setMode] = useState<SearchMode>("line");
  const [describeText, setDescribeText] = useState("");
  // Describe has been searched: an answer is showing or on its way.
  const [describeAsked, setDescribeAsked] = useState(false);
  // Raised to put the cursor in Describe's field after "Try Describe instead".
  const [describeFocus, setDescribeFocus] = useState(0);
  const describeUntouched = describeText.trim() === "" && !describeAsked;
  const tryDescribe = (words: string) => {
    setDescribeText(words);
    setMode("describe");
    setDescribeFocus((count) => count + 1);
  };
  // The other modes read administrator-only routes: anyone else keeps Find a line.
  if (!admin) {
    return (
      <div
        className={cn(
          "grid max-w-3xl gap-3 md:grid-cols-[auto_minmax(0,1fr)] md:gap-x-0",
          LAB_GLOW_BLEED,
        )}
      >
        {line(undefined)}
      </div>
    );
  }
  const carried = mode === "describe" ? describeText.trim() : lineQuery.trim();
  const viewHref = `/dialogue?${new URLSearchParams({
    ...(carried ? { q: carried } : {}),
    mode: mode === "describe" ? "describe" : "line",
  }).toString()}`;
  return (
    <DetailSection
      title="Understory"
      className={LAB_GLOW_BLEED}
      // The link sits over the tool's own column, not at the section's far edge.
      headingClassName="max-w-3xl"
      // Two lines has no counterpart on the search page, and carries no query there.
      action={
        mode === "clues" ? undefined : (
          <Link
            to={viewHref}
            className={cn(
              "text-muted-foreground hover:text-foreground focus-visible:ring-ring inline-flex items-center text-sm font-semibold underline-offset-4 outline-none hover:underline focus-visible:ring-2",
              LAB_TOUCH,
            )}
          >
            Search all titles
          </Link>
        )
      }
    >
      <div className="max-w-3xl space-y-4">
        <p className={LAB_PAGE_INTRO}>Search dialogue or browse quotes in {titleName}.</p>
        {/* The switch and the active mode's field share the first row from md up; each
            panel is `contents`, so its field takes that row and the rest spans below. */}
        <div className="grid gap-3 md:grid-cols-[auto_minmax(0,1fr)] md:items-end md:gap-x-4">
          <LabModeSwitch
            modes={MODES}
            value={mode}
            onChange={setMode}
            className="justify-self-start md:col-start-1 md:row-start-1"
          />
          <div hidden={mode !== "line"} className="contents">
            {line(describeUntouched ? tryDescribe : undefined)}
          </div>
          <div hidden={mode !== "describe"} className="contents">
            <LabSceneSearch
              contentId={contentId}
              libraryId={libraryId}
              titleName={titleName}
              isMovie={isMovie}
              text={describeText}
              onTextChange={setDescribeText}
              onAsk={() => setDescribeAsked(true)}
              focusToken={describeFocus}
            />
          </div>
          <div hidden={mode !== "clues"} className="contents">
            <LabTwoClues contentId={contentId} libraryId={libraryId} isMovie={isMovie} />
          </div>
        </div>
        <LabFamousQuotes contentId={contentId} libraryId={libraryId} nearSeason={nearSeason} />
      </div>
    </DetailSection>
  );
}

/** Find a line's offer when it finds nothing: carry the words over to Describe. */
export function TryDescribe({ onClick }: { onClick: () => void }) {
  return (
    <Button variant="outline" size="xs" onClick={onClick}>
      Try Describe instead
    </Button>
  );
}

function LabSceneSearch({
  contentId,
  libraryId,
  titleName,
  isMovie,
  text,
  onTextChange,
  onAsk,
  focusToken,
}: {
  contentId: string;
  libraryId?: number;
  titleName: string;
  isMovie: boolean;
  text: string;
  onTextChange: (text: string) => void;
  /** Called when the viewer searches, so the page knows Describe has been used. */
  onAsk: () => void;
  /** Changes when the field should take the cursor. */
  focusToken: number;
}) {
  const play = useLabPlay(libraryId);
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (focusToken > 0) field.current?.focus();
  }, [focusToken]);
  const [submitted, setSubmitted] = useState("");
  const [tooShort, setTooShort] = useState(false);
  const search = useQuery({
    queryKey: ["lab-dialogue", "scenes", contentId, submitted],
    queryFn: ({ signal }) =>
      labGet<LabSceneAnswer>(
        `/api/v2/lab/dialogue/titles/${encodeURIComponent(contentId)}/scenes` +
          `?q=${encodeURIComponent(submitted)}&min_score=${SCENE_MIN_SCORE}`,
        signal,
      ),
    enabled: submitted !== "",
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });

  const onSubmit = (event: FormEvent) => {
    event.preventDefault();
    const query = text.trim();
    if (query.length < LAB_DESCRIBE_MIN) {
      setTooShort(true);
      setSubmitted("");
      return;
    }
    setTooShort(false);
    onAsk();
    if (query === submitted) {
      void search.refetch();
    } else {
      setSubmitted(query);
    }
  };

  const answer = submitted !== "" ? search.data : undefined;
  const settled = answer && !search.isFetching;
  return (
    <section className="contents">
      <form onSubmit={onSubmit} className="flex items-center gap-2 md:col-start-2 md:row-start-1">
        <Input
          ref={field}
          type="text"
          value={text}
          onChange={(event) => onTextChange(event.target.value)}
          maxLength={LAB_DESCRIBE_MAX}
          placeholder="Describe a scene"
          aria-label="Describe a scene"
          autoComplete="off"
          enterKeyHint="search"
        />
        <Button type="submit" disabled={search.isFetching}>
          Search
        </Button>
      </form>
      <p className={cn(LAB_NOTE, "col-span-full")}>Finds scenes by meaning, not exact words.</p>

      <div role="status" className={cn(LAB_NOTE, "col-span-full space-y-1 empty:hidden")}>
        {tooShort && <p>Type at least 3 characters.</p>}
        {submitted !== "" && search.isFetching && (
          <p className="flex items-center gap-2">
            <Loader2 aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
            Searching scenes…
          </p>
        )}
        {submitted !== "" && search.isError && !search.isFetching && (
          <p>
            {labStatus(search.error) === 403
              ? "Describe needs an administrator."
              : "Couldn't search scenes. Try again."}
          </p>
        )}
        {settled && answer.indexed === 0 && (
          <p>Describe isn&apos;t available for this title yet.</p>
        )}
        {settled && answer.indexed > 0 && answer.indexed < answer.files && (
          <p>
            Scene search covers {answer.indexed} of {answer.files} {isMovie ? "videos" : "episodes"}
            .
          </p>
        )}
        {settled && answer.indexed > 0 && answer.scenes.length === 0 && (
          <p>No scenes match that description.</p>
        )}
      </div>

      {settled && answer.scenes.length > 0 && (
        <CueList key={submitted} glide arrive label="Scenes" className="col-span-full">
          {answer.scenes.map((scene) => (
            <SceneResult
              key={`${scene.file_id}:${scene.start_seconds}`}
              scene={scene}
              titleName={titleName}
              scope="title"
              libraryId={libraryId}
              onPlay={(seconds, lead) =>
                play({ contentId: scene.content_id, fileId: scene.file_id }, seconds, lead)
              }
            />
          ))}
        </CueList>
      )}
    </section>
  );
}

/**
 * One scene found by meaning: its first lines, a Play pill at its start, its
 * timestamped lines on demand and Similar scenes. A scene of an episode the
 * profile has not watched hides behind "Show line" when it hides spoilers,
 * and its still, Show lines and Similar scenes wait for the reveal.
 */
export function SceneResult({
  scene,
  titleName,
  scope,
  libraryId,
  returnTo,
  onPlay,
}: {
  scene: LabScene;
  /** The title Similar scenes names when `scope` is "title". */
  titleName?: string;
  scope: "title" | "all";
  libraryId?: number;
  returnTo?: string;
  /** Plays from `seconds`, `lead` seconds early. */
  onPlay: (seconds: number, lead: number) => void;
}) {
  // One panel of the row is open at a time: its scene lines or its similar scenes.
  const [panel, setPanel] = useState<"lines" | "similar" | null>(null);
  const open = panel === "lines";
  const spoiler = useSpoilerGate(scene.season !== undefined, scene.user_data);
  // Keyed by file and time range, so an answer for another result never lands here.
  const lines = useQuery({
    queryKey: [
      "lab-dialogue",
      "scene-lines",
      scene.file_id,
      scene.start_seconds,
      scene.end_seconds,
    ],
    queryFn: ({ signal }) =>
      labGet<LabSceneLines>(
        `/api/v2/lab/dialogue/${scene.file_id}/window?from=${scene.start_seconds}&to=${scene.end_seconds}`,
        signal,
      ),
    enabled: open && !spoiler.hidden,
    retry: false,
    staleTime: Infinity,
  });
  const where = sceneWhere(scene);
  return (
    <ResultRow
      meta={<ResultMeta episode={where.episode} title={where.title} />}
      rowProps={{ "data-play-key": playKey(scene.file_id, scene.start_seconds) }}
      play={
        <PlayPill
          seconds={scene.start_seconds}
          onClick={() => onPlay(scene.start_seconds, JUMP_LEAD_SECONDS)}
        />
      }
      still={
        spoiler.hidden ? undefined : (
          <LabStill fileId={scene.file_id} seconds={scene.start_seconds} />
        )
      }
      actions={
        spoiler.hidden ? undefined : (
          <>
            {/* The label stays; the chevron turns. A label that changed would move the next button. */}
            <ActionToggle
              icon={<List aria-hidden className="size-4" />}
              open={open}
              onClick={() => setPanel(open ? null : "lines")}
            >
              Scene lines
            </ActionToggle>
            <MoreLikeThis
              fileId={scene.file_id}
              atSeconds={scene.start_seconds}
              scope={scope}
              scopeName={titleName}
              libraryId={libraryId}
              returnTo={returnTo}
              video={scene.season === undefined}
              open={panel === "similar"}
              onToggle={() => setPanel(panel === "similar" ? null : "similar")}
            />
            {open && (
              <SceneLines
                query={lines}
                onPlayLine={(seconds) => onPlay(seconds, LINE_LEAD_SECONDS)}
              />
            )}
          </>
        )
      }
    >
      {/* The lines panel shows the excerpt's lines itself, so the excerpt steps aside. */}
      {open ? null : (
        <HideableLine hidden={spoiler.hidden} onReveal={spoiler.reveal}>
          <Excerpt text={scene.text} className={LAB_EXCERPT} />
        </HideableLine>
      )}
    </ResultRow>
  );
}

/** The timestamped lines of an opened scene, each a button that plays from it. */
function SceneLines({
  query,
  onPlayLine,
}: {
  query: { data?: LabSceneLines; isError: boolean; isFetching: boolean };
  onPlayLine: (seconds: number) => void;
}) {
  return (
    <div className="mt-2 w-full basis-full">
      {query.isFetching && (
        <p role="status" className={cn(LAB_NOTE, "p-2")}>
          Loading lines…
        </p>
      )}
      {query.isError && !query.isFetching && (
        <p role="status" className={cn(LAB_NOTE, "p-2")}>
          Couldn&apos;t load the lines.
        </p>
      )}
      {query.data && (
        <ul role="list" aria-label="Lines of this scene" className={LAB_TIME_COL_VAR}>
          {query.data.cues.map((cue) => (
            // The same Play pill as a result's, then the line beside it.
            <li
              key={`${cue.start_seconds}:${cue.text}`}
              className="flex items-baseline gap-3 py-1 text-sm"
            >
              <PlayPill seconds={cue.start_seconds} onClick={() => onPlayLine(cue.start_seconds)} />
              <span dir="auto" className="min-w-0 flex-1">
                {plainLine(cue.text)}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
