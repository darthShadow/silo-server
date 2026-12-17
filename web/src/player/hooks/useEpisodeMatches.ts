import { useQuery } from "@tanstack/react-query";

import { v2 } from "@/api/v2/request";

import type { LineMarks, MatchTick } from "../types";

// Lab branch only. Play from a Find a line result hands the player the lines its
// own list had loaded, which differ by list: three on an all-titles card, fifty
// on a title's list. The chip and the seek bar must name the episode's matches,
// so the player asks the title dialogue route for every match of the query in the
// episode it plays, whatever list launched Play.

/** The route's largest page. */
const PAGE_SIZE = 50;
/** A safety stop: 20 pages is 1,000 matches in one episode. */
const MAX_PAGES = 20;

/**
 * Every match of the search in the marked file, ascending, with its line. Until
 * the read answers, and when it fails or finds nothing, the marks' own times
 * stand in.
 */
export function useEpisodeMatches(marks: LineMarks | null): MatchTick[] | null {
  const query = useQuery({
    queryKey: [
      "lab-dialogue",
      "episode-matches",
      marks?.contentId,
      marks?.fileId,
      marks?.query,
      marks?.language,
    ],
    queryFn: async ({ signal }): Promise<MatchTick[]> => {
      if (!marks) return [];
      const found = new Map<number, MatchTick>();
      let cursor: string | undefined;
      for (let page = 0; page < MAX_PAGES; page += 1) {
        const answer = await v2("GET /api/v2/catalog/items/{id}/dialogue", {
          path: { id: marks.contentId },
          query: { q: marks.query, language: marks.language, limit: PAGE_SIZE, cursor },
          signal,
        });
        for (const hit of answer.items) {
          if (Number(hit.file_id) !== marks.fileId || found.has(hit.start_seconds)) continue;
          const line = hit.lines.find((candidate) => candidate.matched);
          found.set(hit.start_seconds, { time: hit.start_seconds, text: line?.text });
        }
        cursor = answer.page?.next_cursor;
        if (!answer.page?.has_more || !cursor) break;
      }
      return [...found.values()].sort((a, b) => a.time - b.time);
    },
    enabled: marks !== null,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  // An answer that found nothing (the lines changed since the list loaded) never
  // replaces the lines the viewer was just shown.
  return query.data && query.data.length > 0 ? query.data : null;
}
