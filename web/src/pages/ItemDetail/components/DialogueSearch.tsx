import { useId, useState } from "react";
import { useLocation } from "react-router";
import { Loader2 } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { useEpisodeSpoilerPrefs } from "@/hooks/useEpisodeSpoilerPrefs";
import { numberText, useAppLanguage, useT } from "@/i18n";
import { formatEpisodeCode } from "@/lib/episodeCardLabels";
import { isEpisodeUnwatched } from "@/lib/episodeSpoilers";
import { getLanguageName } from "@/lib/languageNames";
import { useWatchPlaybackController } from "@/playback/watchPlaybackContext";

import { CueList, PlayPill } from "./CueList";
import { MoreLikeThis } from "./LabMoreLikeThis";
import { MatchedLines } from "./LabMatchedLines";
import { ResultMeta, ResultRow } from "./LabResultRow";
import { LabSearchModes, TryDescribe } from "./LabSceneSearch";
import { LabStill } from "./LabStill";
import { lineMarksFor } from "./labDialogue";
import { playKey, readLabPlace, saveLabPlace, useRestoreLabPlace } from "./labPlace";
import {
  useDialogueSearch,
  useDialogueSearchAvailable,
  type DialogueHit,
} from "./useDialogueSearch";

/** Play starts this many seconds before the line, so its first word is heard. */
const JUMP_LEAD_SECONDS = 2;
/** The longest query the server takes, in characters. */
const MAX_QUERY_LENGTH = 200;
/** Lines shown before Show more. */
const FIRST_ROWS = 5;

interface DialogueSearchProps {
  contentId: string;
  /** The page's ?libraryId= scope, passed on to the search and to playback. */
  libraryId?: number;
  /** The series or movie's name, which the lab's Understory section names. */
  titleName?: string;
  /** The season the viewer plays next; Quotes reads the seasons nearest it. */
  nearSeason?: number;
  /** The title is a movie. */
  isMovie?: boolean;
}

/**
 * Find a line of dialogue in one series or movie. Shown only on a server that
 * has turned dialogue search on.
 */
export default function DialogueSearch({
  contentId,
  libraryId,
  titleName,
  nearSeason,
  isMovie,
}: DialogueSearchProps) {
  const available = useDialogueSearchAvailable();
  const location = useLocation();
  // Back from the player: the page returns to the scroll and the row it was left at,
  // and the query field to what was searched.
  const [place] = useState(() => readLabPlace(`${location.pathname}${location.search}`));
  useRestoreLabPlace(place);
  const [query, setQuery] = useState(place?.query ?? "");
  if (!available) return null;
  return (
    <LabSearchModes
      contentId={contentId}
      libraryId={libraryId}
      titleName={titleName || "this title"}
      nearSeason={nearSeason}
      isMovie={isMovie}
      lineQuery={query}
      line={(onTryDescribe) => (
        <DialogueSearchPanel
          contentId={contentId}
          libraryId={libraryId}
          titleName={titleName}
          query={query}
          onQueryChange={setQuery}
          onTryDescribe={onTryDescribe}
        />
      )}
    />
  );
}

function DialogueSearchPanel({
  contentId,
  libraryId,
  titleName,
  query,
  onQueryChange: setQuery,
  onTryDescribe,
}: DialogueSearchProps & {
  query: string;
  onQueryChange: (query: string) => void;
  /** Copies the words into Describe, without searching; unset once Describe has been used. */
  onTryDescribe?: (words: string) => void;
}) {
  const t = useT();
  useAppLanguage();
  const location = useLocation();
  const playback = useWatchPlaybackController();
  const { hideOverviews } = useEpisodeSpoilerPrefs();
  const [picked, setPicked] = useState<string | undefined>();
  const search = useDialogueSearch({ contentId, libraryId, query, language: picked });

  // The picker keeps its choices while a new language loads.
  const [choices, setChoices] = useState<string[]>([]);
  if (search.languages.length > 0 && search.languages.join("\n") !== choices.join("\n")) {
    setChoices(search.languages);
  }

  const files = search.files;
  const preparing = files?.preparing ?? 0;
  const searched = search.language ?? picked ?? "";
  const nothingYet = search.answered && search.items.length === 0 && !search.loadingMore;
  const returnHref = `${location.pathname}${location.search}`;
  // A line of an episode the profile has not started stays hidden, and so does
  // its mark on the seek bar.
  const hiddenLine = (hit: DialogueHit) =>
    hideOverviews && hit.episode_number !== undefined && isEpisodeUnwatched(hit.user_data);

  // Lines past this many wait behind Show more, so Quotes is not pushed far down.
  const [visibleRows, setVisibleRows] = useState(FIRST_ROWS);
  const shownItems = search.items.slice(0, visibleRows);
  const moreLoaded = search.items.length > visibleRows;

  const play = (hit: DialogueHit) => {
    // Back from the player lands at this scroll, on this row, with this query.
    saveLabPlace({
      href: returnHref,
      y: window.scrollY,
      key: playKey(hit.file_id, hit.start_seconds),
      query,
    });
    playback.startPlayback(
      {
        contentId: hit.content_id,
        fileId: Number(hit.file_id),
        libraryId,
        // The line is in this file, so Auto must not swap in another version.
        versionPicked: true,
        startSeconds: Math.max(
          0,
          Math.round((hit.start_seconds - JUMP_LEAD_SECONDS) * 1000) / 1000,
        ),
        // Names the line itself, so the player leaves the recap or intro that
        // holds it unskipped (the start is earlier, and 0 at the clamp).
        lineSeconds: hit.start_seconds,
        // The other loaded lines of this file, as ticks on the player's seek bar.
        lineMarks: hiddenLine(hit)
          ? undefined
          : lineMarksFor(
              search.items.filter((peer) => !hiddenLine(peer)),
              Number(hit.file_id),
              query.trim(),
              searched || undefined,
            ),
        returnHref,
      },
      "viewer",
    );
  };

  return (
    <section className="contents">
      <div className="relative md:col-start-2 md:row-start-1">
        <Input
          type="text"
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          maxLength={MAX_QUERY_LENGTH}
          placeholder={t("web.detail.dialogueSearch.placeholder")}
          aria-label={t("web.detail.dialogueSearch.label")}
          autoComplete="off"
          spellCheck={false}
          enterKeyHint="search"
          className="pe-10"
        />
        {search.searching && (
          <Loader2
            aria-hidden
            className="text-muted-foreground absolute end-3 top-1/2 size-4 -translate-y-1/2 animate-spin"
          />
        )}
      </div>

      {choices.length > 1 && (
        <div className="col-span-full">
          <LanguagePicker
            languages={choices}
            value={picked ?? search.language ?? choices[0] ?? ""}
            onChange={setPicked}
          />
        </div>
      )}

      <div
        role="status"
        className="text-muted-foreground col-span-full space-y-1 text-sm empty:hidden"
      >
        {search.tooShort && <p>{t("web.detail.dialogueSearch.tooShort")}</p>}
        {search.failed && <p>{t("web.detail.dialogueSearch.error")}</p>}
        {search.reading && (
          <p>
            {t("web.detail.dialogueSearch.reading", {
              count: preparing,
              count_text: numberText(preparing),
            })}
          </p>
        )}
        {nothingYet && (
          <p className="flex flex-wrap items-center gap-x-3 gap-y-1">
            {preparing > 0 || search.hasMore
              ? t("web.detail.dialogueSearch.noHitsYet")
              : t("web.detail.dialogueSearch.noHits")}
            {onTryDescribe && preparing === 0 && !search.hasMore && (
              <TryDescribe onClick={() => onTryDescribe(query.trim())} />
            )}
          </p>
        )}
      </div>

      {search.items.length > 0 && (
        <CueList glide className="col-span-full">
          {shownItems.map((hit, index) => (
            // Cues that start together share a time, so the position tells them apart.
            <DialogueResult
              key={`${hit.file_id}:${hit.start_seconds}:${index}`}
              hit={hit}
              query={query.trim()}
              hideLine={hiddenLine(hit)}
              onPlay={() => play(hit)}
              libraryId={libraryId}
              titleName={titleName}
            />
          ))}
        </CueList>
      )}

      {(moreLoaded || (search.hasMore && !search.reading)) && (
        <Button
          variant="outline"
          size="sm"
          onClick={() => {
            // Rows already loaded show first; the next page is asked for after them.
            if (moreLoaded) setVisibleRows(search.items.length);
            else search.showMore();
          }}
          disabled={!moreLoaded && search.loadingMore}
          className="col-span-full justify-self-start"
        >
          {t("web.detail.dialogueSearch.showMore")}
        </Button>
      )}

      <div className="text-muted-foreground col-span-full space-y-1 text-sm empty:hidden">
        {files && files.busy > 0 && !search.reading && (
          <p>
            {t("web.detail.dialogueSearch.busy", {
              count: files.busy,
              count_text: numberText(files.busy),
            })}
          </p>
        )}
        {files && files.no_subtitles > 0 && (
          <p>
            {t("web.detail.dialogueSearch.noSubtitles", {
              count: files.no_subtitles,
              count_text: numberText(files.no_subtitles),
              language: getLanguageName(searched),
            })}
          </p>
        )}
        {files && files.failed > 0 && (
          <p>
            {t("web.detail.dialogueSearch.failed", {
              count: files.failed,
              count_text: numberText(files.failed),
            })}
          </p>
        )}
      </div>
    </section>
  );
}

function LanguagePicker({
  languages,
  value,
  onChange,
}: {
  languages: string[];
  value: string;
  onChange: (language: string) => void;
}) {
  const id = useId();
  // Lab branch only: plain English, never shipped (the shipped key reads "Search in").
  const label = "Subtitle language";
  return (
    <div className="flex items-center gap-3">
      <Label htmlFor={id} className="shrink-0">
        {label}
      </Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} size="sm" className="min-w-40">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {languages.map((language) => (
            <SelectItem key={language} value={language}>
              {getLanguageName(language)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}

function DialogueResult({
  hit,
  query,
  hideLine,
  onPlay,
  libraryId,
  titleName,
}: {
  hit: DialogueHit;
  /** The words searched, lit up in the matched line. */
  query: string;
  /** The profile hides lines from episodes it has not watched. */
  hideLine: boolean;
  onPlay: () => void;
  libraryId?: number;
  titleName?: string;
}) {
  const t = useT();
  const [revealed, setRevealed] = useState(false);
  const labelId = useId();
  const hidden = hideLine && !revealed;
  const episode =
    hit.season_number !== undefined && hit.episode_number !== undefined
      ? formatEpisodeCode(hit.season_number, hit.episode_number)
      : null;
  const extra = [
    hit.version_name && <span dir="auto">{hit.version_name}</span>,
    hit.presentation_part_index !== undefined && (
      <span>{t("web.detail.dialogueSearch.part", { part: hit.presentation_part_index })}</span>
    ),
  ];

  return (
    <ResultRow
      meta={<ResultMeta episode={episode} title={hit.title} extra={extra} />}
      metaId={labelId}
      rowProps={{ "data-play-key": playKey(hit.file_id, hit.start_seconds) }}
      play={<PlayPill seconds={hit.start_seconds} onClick={onPlay} describedBy={labelId} />}
      still={
        hidden ? undefined : <LabStill fileId={Number(hit.file_id)} seconds={hit.start_seconds} />
      }
      actions={
        hidden ? undefined : (
          <MoreLikeThis
            fileId={Number(hit.file_id)}
            atSeconds={hit.start_seconds}
            scope="title"
            scopeName={titleName}
            libraryId={libraryId}
            video={hit.episode_number === undefined}
          />
        )
      }
    >
      {hidden ? (
        <p className="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
          {t("web.detail.dialogueSearch.hiddenLine")}
          <Button variant="outline" size="xs" onClick={() => setRevealed(true)}>
            {t("web.detail.dialogueSearch.revealLine")}
          </Button>
        </p>
      ) : (
        <MatchedLines lines={hit.lines} query={query} />
      )}
    </ResultRow>
  );
}
