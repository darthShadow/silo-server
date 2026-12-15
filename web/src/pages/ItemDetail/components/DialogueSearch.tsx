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
import { formatClock } from "@/lib/markers";
import { useWatchPlaybackController } from "@/playback/watchPlaybackContext";

import {
  useDialogueSearch,
  useDialogueSearchAvailable,
  type DialogueHit,
} from "./useDialogueSearch";

/** Play starts this many seconds before the line, so its first word is heard. */
const JUMP_LEAD_SECONDS = 2;
/** The longest query the server takes, in characters. */
const MAX_QUERY_LENGTH = 200;

interface DialogueSearchProps {
  contentId: string;
  /** The page's ?libraryId= scope, passed on to the search and to playback. */
  libraryId?: number;
}

/**
 * Find a line of dialogue in one series or movie. Shown only on a server that
 * has turned dialogue search on.
 */
export default function DialogueSearch({ contentId, libraryId }: DialogueSearchProps) {
  const available = useDialogueSearchAvailable();
  if (!available) return null;
  return <DialogueSearchPanel contentId={contentId} libraryId={libraryId} />;
}

function DialogueSearchPanel({ contentId, libraryId }: DialogueSearchProps) {
  const t = useT();
  useAppLanguage();
  const location = useLocation();
  const playback = useWatchPlaybackController();
  const { hideOverviews } = useEpisodeSpoilerPrefs();
  const [query, setQuery] = useState("");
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

  const play = (hit: DialogueHit) =>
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
        returnHref,
      },
      "viewer",
    );

  return (
    <section className="max-w-3xl space-y-3">
      <div className="relative">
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
        <LanguagePicker
          languages={choices}
          value={picked ?? search.language ?? choices[0] ?? ""}
          onChange={setPicked}
        />
      )}

      <div role="status" className="text-muted-foreground space-y-1 text-sm">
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
          <p>
            {preparing > 0 || search.hasMore
              ? t("web.detail.dialogueSearch.noHitsYet")
              : t("web.detail.dialogueSearch.noHits")}
          </p>
        )}
      </div>

      {search.items.length > 0 && (
        <ul role="list" className="divide-border divide-y">
          {search.items.map((hit, index) => (
            // Cues that start together share a time, so the position tells them apart.
            <DialogueResult
              key={`${hit.file_id}:${hit.start_seconds}:${index}`}
              hit={hit}
              hideLine={
                hideOverviews &&
                hit.episode_number !== undefined &&
                isEpisodeUnwatched(hit.user_data)
              }
              onPlay={() => play(hit)}
            />
          ))}
        </ul>
      )}

      {search.hasMore && !search.reading && (
        <Button variant="outline" size="sm" onClick={search.showMore} disabled={search.loadingMore}>
          {t("web.detail.dialogueSearch.showMore")}
        </Button>
      )}

      <div className="text-muted-foreground space-y-1 text-sm">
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
  const t = useT();
  const id = useId();
  return (
    <div className="flex items-center gap-3">
      <Label htmlFor={id} className="shrink-0">
        {t("web.detail.dialogueSearch.languagePicker")}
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
  hideLine,
  onPlay,
}: {
  hit: DialogueHit;
  /** The profile hides lines from episodes it has not watched. */
  hideLine: boolean;
  onPlay: () => void;
}) {
  const t = useT();
  const [revealed, setRevealed] = useState(false);
  const labelId = useId();
  const hidden = hideLine && !revealed;
  const episode =
    hit.season_number !== undefined && hit.episode_number !== undefined
      ? formatEpisodeCode(hit.season_number, hit.episode_number)
      : null;

  return (
    <li className="flex items-start gap-3 py-3">
      <div className="min-w-0 flex-1 space-y-1">
        <p id={labelId} className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm">
          {episode && <span className="font-medium tabular-nums">{episode}</span>}
          {hit.title && (
            <span dir="auto" className="bidi-text min-w-0 truncate">
              {hit.title}
            </span>
          )}
          {hit.version_name && (
            <span dir="auto" className="text-muted-foreground text-xs">
              {hit.version_name}
            </span>
          )}
          {hit.presentation_part_index !== undefined && (
            <span className="text-muted-foreground text-xs">
              {t("web.detail.dialogueSearch.part", { part: hit.presentation_part_index })}
            </span>
          )}
        </p>
        {hidden ? (
          <p className="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
            {t("web.detail.dialogueSearch.hiddenLine")}
            <Button variant="outline" size="xs" onClick={() => setRevealed(true)}>
              {t("web.detail.dialogueSearch.revealLine")}
            </Button>
          </p>
        ) : (
          <div className="space-y-0.5 text-sm">
            {hit.lines.map((line, index) =>
              line.matched ? (
                <p key={`${line.start_seconds}:${index}`} dir="auto">
                  <strong>{line.text}</strong>
                </p>
              ) : (
                <p
                  key={`${line.start_seconds}:${index}`}
                  dir="auto"
                  className="text-muted-foreground"
                >
                  {line.text}
                </p>
              ),
            )}
          </div>
        )}
      </div>
      <span className="text-muted-foreground pt-1.5 text-sm tabular-nums">
        {numberText(formatClock(hit.start_seconds))}
      </span>
      <Button variant="secondary" size="sm" onClick={onPlay} aria-describedby={labelId}>
        {t("web.detail.actions.play")}
      </Button>
    </li>
  );
}
