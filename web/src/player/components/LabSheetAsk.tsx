/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { useQuery } from "@tanstack/react-query";
import { ArrowUp, RotateCcw } from "lucide-react";
import { useEffect, useRef, useState, type CSSProperties, type FormEvent } from "react";
import { cn } from "@/lib/utils";
import { labGet, labPost, type LabPlayTarget } from "@/pages/ItemDetail/components/labDialogue";
import { plainLine } from "@/pages/ItemDetail/components/labMarks";
import { LAB_BADGE } from "@/pages/ItemDetail/components/labType";
import { formatTime } from "../utils/formatTime";
import { useReturnHref, usePlayerLabPlay, episodeLabel } from "./LabDialogueOverlays";
import { RetryButton, SEEK_JUMP_SECONDS, Status, type LabSheetProps } from "./LabSheetShared";

// The Ask tab of the Story sheet: a question answered from the dialogue up to the pause.

/** An Ask source plays from this many seconds before its line. */
const SOURCE_LEAD_SECONDS = 2;
const ASK_MIN = 3;
const ASK_MAX = 300;

interface AskSource {
  n: number;
  file_id: number;
  content_id: string;
  season?: number;
  episode?: number;
  start_seconds: number;
  text: string;
}

interface AskAnswer {
  answer: string | null;
  sources: AskSource[];
  through_seconds: number;
  episodes: number;
}

/** What Ask holds: the question, the pause it is bound to, and how it fared. */
interface Asked {
  question: string;
  at: number;
  phase: "pending" | "done" | "error";
  data?: AskAnswer;
}

/** What survives the sheet closing: the typed draft and the last answer. */
interface SavedAsk {
  question: string;
  asked: Asked | null;
  followed: number | null;
}

const askKey = (fileId: number) => `silo-lab-ask:${fileId}`;

function readSavedAsk(fileId: number): SavedAsk | null {
  try {
    const raw = sessionStorage.getItem(askKey(fileId));
    return raw ? (JSON.parse(raw) as SavedAsk) : null;
  } catch {
    return null;
  }
}

function writeSavedAsk(fileId: number, saved: SavedAsk): void {
  try {
    sessionStorage.setItem(askKey(fileId), JSON.stringify(saved));
  } catch {
    // A full or blocked store only costs the restore.
  }
}

/**
 * Ask's state: the draft, the question asked and its answer. It lives above the
 * tabs, so a tab switch keeps it; the last answer and the draft are also kept
 * for this video when the sheet closes. The answer is bound to its pause: a seek
 * back before it clears the answer and its sources, and an answer still on its
 * way is dropped. A seek the sheet itself made, to one of the answer's sources,
 * keeps the answer; the viewer moving the playhead anywhere else ends that.
 */
export function useAsk(fileId: number, currentTime: number) {
  const [saved] = useState(() => readSavedAsk(fileId));
  const [question, setQuestion] = useState(saved?.question ?? "");
  const [tooShort, setTooShort] = useState(false);
  const [asked, setAsked] = useState<Asked | null>(saved?.asked ?? null);
  // Where the sheet's own source button last seeked this video to, while the
  // viewer has not moved the playhead anywhere else.
  const [followed, setFollowed] = useState<number | null>(
    saved?.followed != null && currentTime >= saved.followed - 1 ? saved.followed : null,
  );
  const [lastTime, setLastTime] = useState(currentTime);
  const request = useRef<AbortController | null>(null);

  if (lastTime !== currentTime) {
    setLastTime(currentTime);
    const jumped = Math.abs(currentTime - lastTime) > SEEK_JUMP_SECONDS;
    if (followed !== null && jumped && Math.abs(currentTime - followed) > SEEK_JUMP_SECONDS) {
      setFollowed(null);
    }
  }
  if (asked && followed === null && currentTime < asked.at - 1) setAsked(null);
  const dropped = asked === null;
  useEffect(() => {
    if (dropped) request.current?.abort();
  }, [dropped]);
  useEffect(() => () => request.current?.abort(), []);
  useEffect(() => {
    writeSavedAsk(fileId, {
      question,
      asked: asked?.phase === "done" ? asked : null,
      followed,
    });
  }, [fileId, question, asked, followed]);

  const ask = async (text: string) => {
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    const at = currentTime;
    setFollowed(null);
    setAsked({ question: text, at, phase: "pending" });
    try {
      const data = await labPost<AskAnswer>(
        `/api/v2/lab/dialogue/${fileId}/ask`,
        { question: text, at },
        controller.signal,
      );
      if (!controller.signal.aborted) setAsked({ question: text, at, phase: "done", data });
    } catch {
      if (!controller.signal.aborted) setAsked({ question: text, at, phase: "error" });
    }
  };
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const text = question.trim();
    if (text.length < ASK_MIN) {
      setTooShort(true);
      return;
    }
    setTooShort(false);
    // The question moves into the answer's view; the field is ready for the next.
    setQuestion("");
    void ask(text);
  };
  return { question, setQuestion, tooShort, asked, submit, retry: ask, follow: setFollowed };
}

export type AskState = ReturnType<typeof useAsk>;

/**
 * Ask: a question answered from the dialogue up to the pause, with cited lines.
 * The answer grows above the field, which stays at the foot of the sheet.
 */
export function AskTab({
  fileId,
  currentTime,
  isEpisode,
  leaving,
  ask,
  focusField,
  onReplay,
}: LabSheetProps & {
  ask: AskState;
  /** The tab was picked with a pointer: the field takes focus. */
  focusField: boolean;
  /** Seeks this video and plays it. */
  onReplay: (seconds: number) => Promise<void>;
}) {
  const { returnHref, libraryId } = useReturnHref(currentTime);
  const play = usePlayerLabPlay(returnHref, libraryId, leaving);
  const field = useRef<HTMLInputElement>(null);
  const [focusOnOpen] = useState(focusField);
  useEffect(() => {
    if (focusOnOpen) field.current?.focus();
  }, [focusOnOpen]);
  const { asked } = ask;

  const available = useQuery({
    queryKey: ["lab-dialogue", "ask-available", fileId],
    queryFn: ({ signal }) =>
      labGet<{ available: boolean; episodes: number }>(
        `/api/v2/lab/dialogue/${fileId}/ask`,
        signal,
      ),
    retry: false,
    staleTime: 60_000,
  });

  if (available.data && !available.data.available) {
    return <Status>Ask isn&apos;t available for this title yet.</Status>;
  }
  const upTo = formatTime(Math.floor(currentTime));
  return (
    <div className="space-y-3">
      {asked && (
        <p dir="auto" className="text-sm font-semibold">
          {asked.question}
        </p>
      )}
      {asked?.phase === "pending" && <Reading />}
      {asked?.phase === "error" && (
        <Status>
          Couldn&apos;t get an answer.{" "}
          <RetryButton onClick={() => void ask.retry(asked.question)} />
        </Status>
      )}
      {asked?.phase === "done" && asked.data && (
        <AskResult
          asked={asked}
          data={asked.data}
          fileId={fileId}
          isEpisode={isEpisode}
          onSource={(source) => {
            // A line of this video seeks and plays; another video plays and Back
            // returns here.
            if (source.file_id === fileId) {
              const target = Math.max(0, source.start_seconds - SOURCE_LEAD_SECONDS);
              ask.follow(target);
              void onReplay(target);
              return;
            }
            play(
              { contentId: source.content_id, fileId: source.file_id } satisfies LabPlayTarget,
              source.start_seconds,
              SOURCE_LEAD_SECONDS,
            );
          }}
        />
      )}
      {ask.tooShort && <Status>Ask a longer question.</Status>}
      {!asked && (
        <p className="text-xs text-white/70">
          {isEpisode
            ? `Uses earlier episodes and this episode through ${upTo}.`
            : `Uses dialogue through ${upTo}.`}
        </p>
      )}
      <form
        onSubmit={ask.submit}
        className="flex gap-1.5 rounded-full border border-white/15 bg-white/10 p-1 ps-3.5 focus-within:ring-2 focus-within:ring-[var(--hud-lamp)]"
      >
        <input
          ref={field}
          type="text"
          value={ask.question}
          onChange={(event) => ask.setQuestion(event.target.value)}
          maxLength={ASK_MAX}
          placeholder="Ask about what happened"
          aria-label="Ask about what happened"
          autoComplete="off"
          enterKeyHint="send"
          className="lab-ask-input min-w-0 flex-1 bg-transparent text-sm text-white outline-none placeholder:text-white/50"
        />
        <button
          type="submit"
          aria-label="Send question"
          disabled={asked?.phase === "pending"}
          className="grid size-8 shrink-0 place-items-center self-center rounded-full bg-white text-[var(--hud-ink)] disabled:opacity-60 pointer-coarse:size-10"
        >
          <ArrowUp aria-hidden className="size-4" />
        </button>
      </form>
    </div>
  );
}

/**
 * The answer's text with its cites as small numbered pins. A pin whose source
 * the answer lists is a button that lights that source; it never seeks. A run of
 * pins stays together on one line, whatever separates them in the answer.
 */
function CitedText({
  text,
  known,
  onPin,
}: {
  text: string;
  /** The numbers of the sources the answer lists. */
  known: Set<number>;
  onPin: (n: number) => void;
}) {
  const pin = cn(LAB_BADGE, "mx-0.5 align-baseline");
  return (
    <>
      {text.split(CITE_GROUP).map((part, index) => {
        const cites = [...part.matchAll(/\[(\d+)\]/g)];
        // Odd parts are the groups the split captured.
        if (index % 2 === 0 || cites.length === 0) return part;
        // The punctuation that closes the sentence goes with the pins, so it never
        // starts a line of its own.
        const tail = /[^\]]*$/.exec(part)?.[0] ?? "";
        return (
          <span key={index} className="whitespace-nowrap">
            {cites.map((cite) => {
              const n = Number(cite[1]);
              if (!known.has(n)) {
                return (
                  <span key={cite.index} className={pin}>
                    {n}
                  </span>
                );
              }
              return (
                <button
                  key={cite.index}
                  type="button"
                  data-own-keys
                  aria-label={`Show source ${n}`}
                  onClick={() => onPin(n)}
                  // Under a finger the pin's hit area grows to 44 px around it.
                  className={cn(
                    pin,
                    "focus-visible:ring-ring relative cursor-pointer outline-none focus-visible:ring-2 pointer-coarse:after:absolute pointer-coarse:after:-inset-3 pointer-coarse:after:content-[''] [@media(hover:hover)]:hover:bg-white/35",
                  )}
                >
                  {n}
                </button>
              );
            })}
            {tail}
          </span>
        );
      })}
    </>
  );
}

/**
 * A run of cites, "[1] [2] [3]." or "[1][2]", with the punctuation after it. The
 * model separates cites with spaces or commas, so those join the run.
 */
const CITE_GROUP = /(\[\d+\](?:[\s,]*\[\d+\])*[.,;:!?…]*)/;

/**
 * An answer arrives in two beats: the answer itself at once, its sources 70 ms
 * after, each rising over 200 ms.
 */
const ASK_RISE = "motion-safe:animate-[lab-rise_200ms_cubic-bezier(0,0,0.2,1)_both]";
const ASK_SOURCES_DELAY: CSSProperties = { animationDelay: "70ms" };

/** The waiting state: the words sweep with light while the dialogue is read. */
function Reading() {
  return (
    <p
      role="status"
      className="bg-[linear-gradient(90deg,var(--hud-ash)_35%,#fff_50%,var(--hud-ash)_65%)] bg-[length:250%_100%] bg-clip-text py-1 font-semibold text-transparent motion-safe:animate-[lab-sweep_1.3s_linear_infinite]"
    >
      Reading dialogue…
    </p>
  );
}

function AskResult({
  asked,
  data,
  fileId,
  isEpisode,
  onSource,
}: {
  asked: Asked;
  data: AskAnswer;
  fileId: number;
  isEpisode: boolean;
  onSource: (source: AskSource) => void;
}) {
  const upTo = formatTime(Math.floor(asked.at));
  // The source a pin lit, and the rows a pin focuses.
  const [lit, setLit] = useState<number | null>(null);
  const rows = useRef(new Map<number, HTMLLIElement>());
  if (data.answer === null) {
    return (
      <Status>
        Nothing in the dialogue through {upTo} answers that. Ask about something that has already
        happened.
      </Status>
    );
  }
  // The answer says what it read: this episode alone, or the earlier ones too.
  const provenance = !isEpisode
    ? `dialogue through ${upTo}`
    : data.episodes > 1
      ? `earlier episodes and this episode through ${upTo}`
      : `this episode through ${upTo}`;
  // Sources that all sit in this video need no place; a mix says which is which.
  const allHere = data.sources.every((source) => source.file_id === fileId);
  // The pin lights its source row and moves focus there; it seeks nothing.
  const showSource = (n: number) => {
    const row = rows.current.get(n);
    if (!row) return;
    setLit(n);
    row.focus();
    row.scrollIntoView?.({ block: "nearest" });
  };
  return (
    <div className="space-y-3">
      <div className={cn("space-y-2", ASK_RISE)}>
        <p className="text-xs text-white/70">AI answer · {provenance}</p>
        <p dir="auto" className="text-sm leading-relaxed">
          <CitedText
            text={data.answer}
            known={new Set(data.sources.map((source) => source.n))}
            onPin={showSource}
          />
        </p>
      </div>
      <section className={ASK_RISE} style={ASK_SOURCES_DELAY}>
        <h3 className="mb-1.5 text-xs font-semibold text-white/70">Sources</h3>
        <ul>
          {data.sources.map((source) => (
            <li
              key={source.n}
              ref={(row) => {
                if (row) rows.current.set(source.n, row);
                else rows.current.delete(source.n);
              }}
              tabIndex={-1}
              data-lit={lit === source.n ? "" : undefined}
              onBlur={(event) => {
                if (!event.currentTarget.contains(event.relatedTarget)) setLit(null);
              }}
              className="flex items-start gap-2.5 rounded-xl px-2 py-2 outline-none data-[lit]:bg-white/15"
            >
              <span className={cn(LAB_BADGE, "mt-px")}>{source.n}</span>
              <span className="min-w-0 flex-1 text-xs">
                <span className="font-semibold text-white tabular-nums">
                  {sourceLabel(source, fileId, allHere)}
                </span>
                <span dir="auto" className="line-clamp-2 text-white/80">
                  {plainLine(source.text)}
                </span>
              </span>
              <button
                type="button"
                data-own-keys
                aria-label={`Replay source ${source.n} from ${sourceLabel(source, fileId, allHere)}`}
                onClick={() => onSource(source)}
                className="focus-visible:ring-ring -my-0.5 grid size-8 shrink-0 place-items-center rounded-full text-white/60 outline-none focus-visible:ring-2 pointer-coarse:size-11 [@media(hover:hover)]:hover:bg-white/10 [@media(hover:hover)]:hover:text-white"
              >
                <RotateCcw aria-hidden className="size-4" />
              </button>
            </li>
          ))}
        </ul>
      </section>
    </div>
  );
}

/**
 * "4:24" when every source is in this video, "This episode · 4:24" next to
 * sources from elsewhere, "S9 · E1 · 21:09" for those, or "8:12" in a movie.
 */
function sourceLabel(source: AskSource, fileId: number, allHere: boolean): string {
  const time = formatTime(source.start_seconds);
  if (source.file_id === fileId) return allHere ? time : `This episode · ${time}`;
  if (source.season === undefined || source.episode === undefined) return time;
  return `${episodeLabel(source.season, source.episode)} · ${time}`;
}
