import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { getPeopleSearchCapabilities } from "@/api/v2/people";
import { v2, type V2Result } from "@/api/v2/request";
import { personKeys } from "@/hooks/queries/keys";
import { useDebounce } from "@/hooks/useDebounce";

export type DialogueSearchPage = V2Result<"GET /api/v2/catalog/items/{id}/dialogue">;
export type DialogueHit = DialogueSearchPage["items"][number];

/** How long typing pauses before a search is sent. */
const DEBOUNCE_MS = 300;
/** How often a search asks again while the server reads subtitles, and for how long. */
const POLL_MS = 3000;
const POLL_LIMIT_MS = 2 * 60 * 1000;

const LETTER_OR_DIGIT = /[\p{L}\p{N}]/gu;
// The prolonged sound mark (U+30FC) and the voicing marks (U+3099, U+309A) belong
// to no kana script, but the server counts them as kana (isKanaOrHan in
// internal/dialogue/normalize.go), so a word such as カー passes. The combining
// marks are a class of their own: in one class with a base character they are
// a misleading character sequence to the linter.
const HAN_OR_KANA = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\u30fc]|[\u3099\u309a]/gu;

/**
 * The server's floor for a query: three letters or digits, or two Han,
 * Hiragana or Katakana characters, once case, accents and punctuation are set
 * aside (docs/architecture/dialogue-search.md). A shorter query is never sent.
 */
export function queryIsLongEnough(query: string): boolean {
  const text = query.normalize("NFKC");
  return (
    (text.match(LETTER_OR_DIGIT)?.length ?? 0) >= 3 || (text.match(HAN_OR_KANA)?.length ?? 0) >= 2
  );
}

/**
 * Whether this server turned dialogue search on. False until the capability
 * answers, and against a server that predates it.
 */
export function useDialogueSearchAvailable(): boolean {
  // The same capability document the people search reads, so one request
  // serves both.
  const { data } = useQuery({
    queryKey: personKeys.searchCapabilities(),
    queryFn: ({ signal }) => getPeopleSearchCapabilities({ signal }),
    staleTime: 5 * 60 * 1000,
  });
  return data?.dialogue_search === true;
}

interface DialogueSearchInput {
  contentId: string;
  libraryId?: number;
  /** What the viewer typed; the hook trims it and waits for typing to pause. */
  query: string;
  /** A BCP 47 tag the viewer picked; absent lets the server choose. */
  language?: string;
}

/**
 * Whether the panel is asking the first page again: exactly one page is loaded
 * and it reports files preparing. A later page's preparing count is shown but
 * not polled, so it neither polls nor hides Show more.
 */
function pollsFirstPage(pages: DialogueSearchPage[]): boolean {
  return pages.length === 1 && (pages[0]?.files.preparing ?? 0) > 0;
}

/**
 * Finds lines of dialogue in one series or movie. While the server reads
 * subtitles it has not read yet (`files.preparing`), the first page is asked
 * for again every few seconds, for up to two minutes; `reading` is true while
 * the first page is being asked again.
 */
export function useDialogueSearch({ contentId, libraryId, query, language }: DialogueSearchInput) {
  const typed = useDebounce(query.trim(), DEBOUNCE_MS);
  const searchable = queryIsLongEnough(typed);
  const queryKey = ["dialogue-search", contentId, libraryId ?? null, language ?? null, typed];
  const key = JSON.stringify(queryKey);
  // When polling this query began; a new query starts its own two minutes.
  const polling = useRef<{ key: string; since: number } | null>(null);
  // The query whose two minutes ran out with files still preparing.
  const [gaveUp, setGaveUp] = useState<string | null>(null);

  const search = useInfiniteQuery({
    queryKey,
    enabled: searchable,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam, signal }) =>
      v2("GET /api/v2/catalog/items/{id}/dialogue", {
        path: { id: contentId },
        query: {
          q: typed,
          language,
          library_id: libraryId === undefined ? undefined : String(libraryId),
          cursor: pageParam,
        },
        signal,
      }),
    getNextPageParam: (last) => (last.page?.has_more ? last.page.next_cursor : undefined),
    // A 409 (feature off), 422 or 503 will not change by asking again at once.
    retry: false,
    refetchOnWindowFocus: false,
    refetchInterval: (current) => {
      // Only the first page is polled: Show more is hidden while reading.
      if (!pollsFirstPage(current.state.data?.pages ?? [])) {
        polling.current = null;
        return false;
      }
      if (polling.current?.key !== key) polling.current = { key, since: Date.now() };
      if (Date.now() - polling.current.since < POLL_LIMIT_MS) return POLL_MS;
      setGaveUp(key);
      return false;
    },
  });

  const pages = search.data?.pages ?? [];
  const first = pages[0];
  const last = pages.at(-1);
  return {
    /** The typed text is not empty but too short to send. */
    tooShort: typed !== "" && !searchable,
    searching: searchable && search.isFetching,
    failed: searchable && search.isError,
    /** Asks again after a failure. */
    retry: () => void search.refetch(),
    items: pages.flatMap((page) => page.items),
    files: last?.files,
    /**
     * The server is still reading subtitles and the panel is still asking the
     * first page. It ends when nothing is preparing, when the viewer has
     * loaded a later page, or when the two minutes run out and the panel
     * offers Show more with what the server has read.
     */
    reading: pollsFirstPage(pages) && gaveUp !== key,
    language: first?.language,
    languages: first?.languages ?? [],
    hasMore: last?.page?.has_more === true,
    showMore: () => void search.fetchNextPage(),
    loadingMore: search.isFetchingNextPage,
    /** A page has come back for the current query. */
    answered: searchable && first !== undefined,
  };
}
