import { useQuery } from "@tanstack/react-query";

import { v2 } from "@/api/v2/request";

import {
  labGet,
  type LabDemoTitle,
  type LabDemoTitles,
  type LabScene,
} from "./ItemDetail/components/labDialogue";
import {
  queryIsLongEnough,
  type DialogueSearchPage,
} from "./ItemDetail/components/useDialogueSearch";

// The Understory view's reads. Find a line across titles calls the
// title search route once per title, a few at a time, so every row has its
// spoiler state and rules. Describe across titles is one lab route. A read is
// timed in the browser, from its first request to its last answer.

/** Hits asked of each title; a title with more shows "50+". */
export const LINES_PER_TITLE = 50;
/** Titles searched at once. */
const TITLES_AT_ONCE = 4;
/** The lowest score a scene may have to count as a match. */
const SCENE_MIN_SCORE = 0.45;

export function useLabTitles() {
  return useQuery({
    queryKey: ["lab-dialogue", "titles"],
    queryFn: ({ signal }) => labGet<LabDemoTitles>("/api/v2/lab/dialogue/titles", signal),
    retry: false,
    staleTime: 5 * 60 * 1000,
    refetchOnWindowFocus: false,
  });
}

/** One title's answer to a Find a line search. */
export interface LineGroup {
  title: LabDemoTitle;
  items: DialogueSearchPage["items"];
  /** The title has more hits than it was asked for. */
  hasMore: boolean;
  /** Files whose subtitles are still being read. */
  preparing: number;
  noSubtitles: number;
  language?: string;
  failed: boolean;
}

export interface LineAnswer {
  groups: LineGroup[];
  elapsedMs: number;
}

async function searchLines(
  titles: LabDemoTitle[],
  q: string,
  signal: AbortSignal,
): Promise<LineAnswer> {
  const started = performance.now();
  const groups: LineGroup[] = [];
  let next = 0;
  const work = async () => {
    for (;;) {
      const title = titles[next++];
      if (!title) return;
      try {
        const page = await v2("GET /api/v2/catalog/items/{id}/dialogue", {
          path: { id: title.content_id },
          query: { q, limit: LINES_PER_TITLE },
          signal,
        });
        groups.push({
          title,
          items: page.items,
          hasMore: page.page?.has_more === true,
          preparing: page.files.preparing,
          noSubtitles: page.files.no_subtitles,
          language: page.language,
          failed: false,
        });
      } catch (error) {
        if (signal.aborted) throw error;
        // One title failing leaves the others' answers standing.
        groups.push({
          title,
          items: [],
          hasMore: false,
          preparing: 0,
          noSubtitles: 0,
          failed: true,
        });
      }
    }
  };
  await Promise.all(Array.from({ length: TITLES_AT_ONCE }, work));
  if (groups.length > 0 && groups.every((group) => group.failed)) {
    throw new Error("every title failed");
  }
  return { groups, elapsedMs: performance.now() - started };
}

/** Find a line in every demo title. */
export function useLineSearch(titles: LabDemoTitle[] | undefined, q: string, enabled: boolean) {
  return useQuery({
    queryKey: ["lab-dialogue", "view-lines", q, titles?.length ?? 0],
    queryFn: ({ signal }) => searchLines(titles ?? [], q, signal),
    enabled: enabled && titles !== undefined && queryIsLongEnough(q),
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
}

export interface LabTitleScenes {
  content_id: string;
  name: string;
  type: string;
  scenes: LabScene[];
}

export interface SceneAnswer {
  /** Videos with scene vectors that the search read. */
  indexed: number;
  /** Videos the scoped title has; 0 for the all-titles search. */
  files: number;
  titles: LabTitleScenes[];
  elapsedMs: number;
}

interface AllScenes {
  indexed: number;
  titles: LabTitleScenes[];
}

interface TitleScenes {
  indexed: number;
  files: number;
  scenes: LabScene[];
}

/** Describe in every demo title, or in one when `scope` is a title's content ID. */
export function useSceneSearch(
  scope: LabDemoTitle | undefined,
  q: string,
  enabled: boolean,
  scopeKey: string,
) {
  return useQuery({
    queryKey: ["lab-dialogue", "view-scenes", q, scopeKey],
    queryFn: async ({ signal }): Promise<SceneAnswer> => {
      const started = performance.now();
      if (scope) {
        const answer = await labGet<TitleScenes>(
          `/api/v2/lab/dialogue/titles/${encodeURIComponent(scope.content_id)}/scenes` +
            `?q=${encodeURIComponent(q)}&min_score=${SCENE_MIN_SCORE}`,
          signal,
        );
        return {
          indexed: answer.indexed,
          files: answer.files,
          titles: answer.scenes.length
            ? [
                {
                  content_id: scope.content_id,
                  name: scope.name,
                  type: scope.type,
                  scenes: answer.scenes,
                },
              ]
            : [],
          elapsedMs: performance.now() - started,
        };
      }
      const answer = await labGet<AllScenes>(
        `/api/v2/lab/dialogue/scenes?q=${encodeURIComponent(q)}`,
        signal,
      );
      return {
        indexed: answer.indexed,
        files: 0,
        titles: answer.titles,
        elapsedMs: performance.now() - started,
      };
    },
    enabled: enabled && q.length >= 3,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
}
