/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { Layers } from "lucide-react";
import { useId, useState } from "react";

import { Button } from "@/components/ui/button";
import { formatEpisodeCode } from "@/lib/episodeCardLabels";

import { CueList, PlayPill } from "./CueList";
import { labGet, labStatus, useLabPlay, type LabScene } from "./labDialogue";
import { LAB_NOTE, LAB_SIMILAR_EXCERPT } from "./labType";
import { ActionToggle, Excerpt, ResultMeta, ResultRow } from "./LabResultRow";
import { HideableLine, useSpoilerGate } from "./LabSpoiler";
import { LabStill } from "./LabStill";

// Similar scenes: the scenes whose stored vectors lie nearest the one at a
// moment. It reads the stored vector, so it calls no AI provider and costs
// nothing. The list shows after its button in the document, so focus moves from
// the button into it. Its rows are the Understory row, and a picked row glides
// its still open like any other.

/** Play starts this many seconds before the scene's first line. */
const JUMP_LEAD_SECONDS = 2;

interface LabSimilar {
  source: { file_id: number; season?: number; episode?: number; at_seconds: number };
  scope: "title" | "all";
  scenes: LabScene[];
}

export function MoreLikeThis({
  fileId,
  atSeconds,
  scope,
  scopeName,
  libraryId,
  returnTo,
  video = false,
  open: controlledOpen,
  onToggle,
}: {
  fileId: number;
  /** The moment the scenes are compared to. */
  atSeconds: number;
  scope: "title" | "all";
  /** The title the list is in, named in its heading when `scope` is "title". */
  scopeName?: string;
  libraryId?: number;
  returnTo?: string;
  /** The source is a movie's video, not an episode, for the unavailable note. */
  video?: boolean;
  /** Set with `onToggle` when the row decides which panel is open. */
  open?: boolean;
  onToggle?: () => void;
}) {
  const [ownOpen, setOwnOpen] = useState(false);
  const open = controlledOpen ?? ownOpen;
  const panelId = useId();
  const at = Math.floor(atSeconds);
  const similar = useQuery({
    queryKey: ["lab-dialogue", "similar", fileId, at, scope],
    queryFn: ({ signal }) =>
      labGet<LabSimilar>(`/api/v2/lab/dialogue/${fileId}/similar?at=${at}&scope=${scope}`, signal),
    enabled: open,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  // A file with no vectors has none to compare: not a failure.
  const unavailable = similar.isError && !similar.isFetching && labStatus(similar.error) === 404;

  return (
    // `contents`: in a wrapping row of actions the button stays with them and the
    // panel takes a full line of its own below the row.
    <div className="contents">
      <ActionToggle
        icon={<Layers aria-hidden className="size-4" />}
        open={open}
        controls={panelId}
        onClick={onToggle ?? (() => setOwnOpen((value) => !value))}
      >
        Similar scenes
      </ActionToggle>
      {open && (
        <section id={panelId} className="mt-2 w-full basis-full ps-1">
          {!unavailable && (
            <h3 className="text-muted-foreground text-xs font-semibold">
              {scope === "all" || !scopeName ? "Across all titles" : `In ${scopeName}`}
            </h3>
          )}
          <Body
            query={similar}
            libraryId={libraryId}
            returnTo={returnTo}
            video={video}
            scope={scope}
            source={{ fileId, at: atSeconds }}
            onRetry={() => void similar.refetch()}
          />
        </section>
      )}
    </div>
  );
}

function Body({
  query,
  libraryId,
  returnTo,
  video,
  scope,
  source,
  onRetry,
}: {
  query: {
    data?: LabSimilar;
    isError: boolean;
    error: unknown;
    isFetching: boolean;
  };
  libraryId?: number;
  returnTo?: string;
  video: boolean;
  scope: "title" | "all";
  /** The moment compared: a scene around it is the result itself, not a similar one. */
  source: { fileId: number; at: number };
  onRetry: () => void;
}) {
  const play = useLabPlay(libraryId, returnTo);
  if (query.isError && !query.isFetching) {
    if (labStatus(query.error) === 404) {
      return (
        <p role="status" className={`${LAB_NOTE} mt-1`}>
          Similar scenes aren&apos;t available for this {video ? "video" : "episode"} yet.
        </p>
      );
    }
    return (
      <p role="status" className={`${LAB_NOTE} mt-1 flex items-center gap-2`}>
        Couldn&apos;t find similar scenes.
        <Button size="sm" variant="outline" onClick={onRetry}>
          Try again
        </Button>
      </p>
    );
  }
  const data = query.data;
  if (!data) {
    return (
      <p role="status" className={`${LAB_NOTE} mt-1`}>
        Finding similar scenes…
      </p>
    );
  }
  // The scene the moment sits in is on the page already; it is not "similar".
  const scenes = data.scenes.filter(
    (scene) =>
      !(
        scene.file_id === source.fileId &&
        scene.start_seconds <= source.at &&
        source.at <= scene.end_seconds
      ),
  );
  return scenes.length === 0 ? (
    <p role="status" className={LAB_NOTE}>
      No other scenes to compare.
    </p>
  ) : (
    // The quieter rail and smaller text: this is an aside to the result, not more results.
    <CueList glide dim arrive label="Similar scenes">
      {scenes.map((scene) => (
        <SimilarRow
          key={`${scene.file_id}:${scene.start_seconds}`}
          scene={scene}
          // Within the title the series name would repeat on every row.
          named={scope === "all"}
          onPlay={() =>
            play(
              { contentId: scene.content_id, fileId: scene.file_id },
              scene.start_seconds,
              JUMP_LEAD_SECONDS,
            )
          }
        />
      ))}
    </CueList>
  );
}

/** Where a scene sits: its title, then the episode. */
export function sceneWhere(scene: {
  title_name?: string;
  season?: number;
  episode?: number;
  title?: string;
}): { name?: string; episode: string | null; title?: string } {
  const episode =
    scene.season !== undefined && scene.episode !== undefined
      ? formatEpisodeCode(scene.season, scene.episode)
      : null;
  return { name: scene.title_name, episode, title: scene.title };
}

function SimilarRow({
  scene,
  named,
  onPlay,
}: {
  scene: LabScene;
  /** The row names its series or movie. */
  named: boolean;
  onPlay: () => void;
}) {
  const spoiler = useSpoilerGate(scene.season !== undefined, scene.user_data);
  const where = sceneWhere(scene);
  return (
    <ResultRow
      meta={
        <ResultMeta
          name={named ? where.name : undefined}
          episode={where.episode}
          title={where.title}
        />
      }
      play={<PlayPill seconds={scene.start_seconds} onClick={onPlay} />}
      still={
        spoiler.hidden ? undefined : (
          <LabStill fileId={scene.file_id} seconds={scene.start_seconds} />
        )
      }
    >
      <HideableLine hidden={spoiler.hidden} onReveal={spoiler.reveal}>
        <Excerpt text={scene.text} className={LAB_SIMILAR_EXCERPT} />
      </HideableLine>
    </ResultRow>
  );
}
